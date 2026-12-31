import 'dart:convert';
import 'dart:io';

import '../ai/provider_config.dart';
import '../data/proxy_config.dart';
import '../data/settings.dart';
import 'work_crypto.dart';
import 'work_models.dart';
import 'work_transport.dart';

/// Matches header names that commonly carry authentication credentials or secrets.
final sensitiveHeaderRegex = RegExp(
  r'(authorization|api[-_]?key|x[-_]?api[-_]?key|token|secret|cookie|password|credential|cf-access-client)',
  caseSensitive: false,
);

/// Returns true if HTTP header [name] should be treated as secret material.
bool isSensitiveHeaderName(String name) => sensitiveHeaderRegex.hasMatch(name.trim());

/// Splits a list of [KeyValue] headers into non-secret Config Plane headers and
/// Secret Plane headers using [isSensitiveHeaderName].
({Map<String, String> safeHeaders, Map<String, String> secretHeaders}) splitSensitiveHeaders(List<KeyValue> headers) {
  final safe = <String, String>{};
  final secret = <String, String>{};
  for (final kv in headers) {
    final key = kv.key.trim();
    if (key.isEmpty) continue;
    if (isSensitiveHeaderName(key)) {
      secret[key] = kv.value;
    } else {
      safe[key] = kv.value;
    }
  }
  return (safeHeaders: safe, secretHeaders: secret);
}

/// Returns true if [proxyUrl] points to loopback, `localhost`, or an RFC1918 /
/// link-local / ULA private address that only exists on the phone and must be
/// marked `local_only` rather than uploaded to a remote server.
bool isLocalOnlyProxy(String proxyUrl) {
  final trimmed = proxyUrl.trim();
  if (trimmed.isEmpty) return false;
  String host;
  try {
    host = ProxyEndpoint.parse(trimmed).host.trim().toLowerCase();
  } catch (_) {
    final uri = Uri.tryParse(trimmed.contains('://') ? trimmed : 'http://$trimmed');
    host = (uri?.host ?? trimmed).trim().toLowerCase();
  }
  if (host.startsWith('[') && host.endsWith(']')) {
    host = host.substring(1, host.length - 1);
  }
  if (host.isEmpty) return false;
  if (host == 'localhost' || host.endsWith('.localhost') || host.endsWith('.local')) {
    return true;
  }

  final addr = InternetAddress.tryParse(host);
  if (addr == null) return false;

  if (addr.isLoopback || addr.isLinkLocal) return true;

  final raw = addr.rawAddress;
  if (addr.type == InternetAddressType.IPv4 && raw.length == 4) {
    final a = raw[0];
    final b = raw[1];
    if (a == 0 || a == 10 || a == 127) return true;
    if (a == 172 && b >= 16 && b <= 31) return true;
    if (a == 192 && b == 168) return true;
    if (a == 169 && b == 254) return true;
    if (a == 100 && b >= 64 && b <= 127) return true; // CGNAT / Tailscale local interface
  } else if (addr.type == InternetAddressType.IPv6 && raw.length == 16) {
    // ::, ::1, fc00::/7 (ULA), fe80::/10 (link-local).
    final allZero = raw.every((b) => b == 0);
    if (allZero) return true;
    if ((raw[0] & 0xfe) == 0xfc) return true;
    if (raw[0] == 0xfe && (raw[1] & 0xc0) == 0x80) return true;
  }
  return false;
}

/// Atomic entity serialized inside an E2EE sync envelope, matching Go `vault.SyncEntity`.
class WorkSyncEntity {
  const WorkSyncEntity({
    required this.entityId,
    required this.kind,
    required this.hlc,
    this.baseHash = '',
    required this.contentHash,
    required this.writerDevice,
    this.deleted = false,
    this.payload = const {},
  });

  final String entityId;
  final String kind;
  final String hlc;
  final String baseHash;
  final String contentHash;
  final String writerDevice;
  final bool deleted;
  final Map<String, dynamic> payload;

  Map<String, dynamic> toJson() => {
    'entity_id': entityId,
    'kind': kind,
    'hlc': hlc,
    if (baseHash.isNotEmpty) 'base_hash': baseHash,
    'content_hash': contentHash,
    'writer_device': writerDevice,
    if (deleted) 'deleted': true,
    if (!deleted) 'payload': payload,
  };
}

/// Computes the non-secret 16-hex-char fingerprint for an API key, matching
/// Go `vault.KeyFingerprint` byte-for-byte.
String workKeyFingerprint(String key) {
  final trimmed = key.trim();
  if (trimmed.isEmpty) return '';
  return sha256HexSync(utf8.encode('mewhub-key-fp-v1:$trimmed')).substring(0, 16);
}

/// Computes non-secret key overlap between local authorized providers on [node]
/// and the remote vault's [remoteProviders] fingerprint inventory.
WorkCloudKeyOverlapSummary computeCloudKeyOverlap({
  required WorkNode node,
  required AppSettings settings,
  required List<WorkVaultProviderInventory> remoteProviders,
  int cloudDeviceCount = 0,
}) {
  final allowedProviderIds = settings.work.syncedProvidersFor(node.id).toSet();
  final localFingerprints = <String>{};
  var localDuplicateKeys = 0;

  for (final provider in settings.providers) {
    if (!allowedProviderIds.contains(provider.id)) continue;
    final override = node.providerOverrides[provider.id];
    if (override != null && !override.enabled) continue;
    localDuplicateKeys += provider.duplicateKeyCount;
    for (final key in provider.keys) {
      final fp = workKeyFingerprint(key);
      if (fp.isNotEmpty) localFingerprints.add(fp);
    }
  }

  final cloudFingerprints = <String>{};
  for (final remote in remoteProviders) {
    for (final rawFp in remote.keyFingerprints) {
      final fp = rawFp.trim().toLowerCase();
      if (fp.isNotEmpty) cloudFingerprints.add(fp);
    }
  }

  final duplicateOnCloud = localFingerprints.where(cloudFingerprints.contains).length;
  final newKeysToAdd = localFingerprints.length - duplicateOnCloud;
  final otherDeviceOnly = cloudFingerprints.length - duplicateOnCloud;
  final projectedTotal = cloudFingerprints.length + newKeysToAdd;

  return WorkCloudKeyOverlapSummary(
    localUniqueKeys: localFingerprints.length,
    localDuplicateKeys: localDuplicateKeys,
    cloudUniqueKeys: cloudFingerprints.length,
    duplicateOnCloudKeys: duplicateOnCloud,
    newKeysToAdd: newKeysToAdd,
    otherDeviceOnlyKeys: otherDeviceOnly,
    projectedTotalKeys: projectedTotal,
    cloudDeviceCount: cloudDeviceCount,
  );
}

/// Extracted Config Plane (clear metadata), Secret Plane (E2EE-only credentials),
/// local-only proxy classifications, and Go-compatible [WorkSyncEntity] payloads.
class WorkSyncExtraction {
  const WorkSyncExtraction({
    required this.configPlane,
    required this.secretPlane,
    required this.entities,
    required this.localOnlyProxies,
    required this.entityHashes,
    this.localDuplicateKeysRemoved = 0,
  });

  /// Strictly non-sensitive configuration metadata. Never contains API keys,
  /// sensitive headers, MCP headers, search keys, or WebDAV passwords.
  final Map<String, dynamic> configPlane;

  /// Extracted credentials and sensitive headers (transmitted only inside E2EE).
  final Map<String, dynamic> secretPlane;

  /// Atomic entities formatted for Go `vault.Store.ApplySnapshot` / `ApplyDelta`.
  final List<WorkSyncEntity> entities;

  /// Proxy IDs/labels skipped from upload because they point to local-only addresses.
  final Map<String, String> localOnlyProxies;

  /// Content hash per `entity_id` for incremental delta detection.
  final Map<String, String> entityHashes;

  /// Total duplicate non-empty API keys deduplicated across authorized local providers.
  final int localDuplicateKeysRemoved;
}

/// Outcome of pushing local configuration to a single remote node.
class WorkSyncResult {
  const WorkSyncResult({
    required this.nodeId,
    required this.revision,
    required this.pushedEntityCount,
    required this.isDelta,
    this.conflicts = const [],
    this.localOnlyProxies = const {},
    this.mergeReport,
    this.localDuplicateKeysRemoved = 0,
  });

  final String nodeId;
  final int revision;
  final int pushedEntityCount;
  final bool isDelta;
  final List<WorkSyncConflict> conflicts;
  final Map<String, String> localOnlyProxies;
  final WorkSyncMergeReport? mergeReport;
  final int localDuplicateKeysRemoved;
}

/// Extracts, classifies, encrypts, and synchronizes MewHub local settings
/// (providers, MCP servers, search service, prompt skills) to remote Work nodes.
class WorkSyncService {
  final Map<String, Map<String, String>> _lastSyncedHashesByNode = {};
  int _hlcCounter = 0;

  /// Returns the cached entity hashes last acknowledged by [nodeId].
  Map<String, String> lastSyncedHashes(String nodeId) =>
      Map<String, String>.unmodifiable(_lastSyncedHashesByNode[nodeId] ?? const {});

  /// Returns true if [nodeId] has previously completed a sync (even if empty).
  bool hasSyncedState(String nodeId) => _lastSyncedHashesByNode.containsKey(nodeId);

  /// Clears incremental sync state for [nodeId] so the next sync sends a full snapshot.
  void resetNodeSyncState(String nodeId) => _lastSyncedHashesByNode.remove(nodeId);

  /// Extracts Config Plane, Secret Plane, local-only proxy classifications, and
  /// E2EE sync entities from [settings] filtered by [node]'s explicit allowlists.
  WorkSyncExtraction extractForNode({
    required WorkNode node,
    required AppSettings settings,
    required String deviceId,
    Map<String, String>? previousHashes,
    String? githubToken,
  }) {
    final prev = previousHashes ?? _lastSyncedHashesByNode[node.id] ?? const <String, String>{};
    final allowedProviderIds = settings.work.syncedProvidersFor(node.id).toSet();
    final allowedMcpIds = settings.work.syncedMcpFor(node.id).toSet();
    final syncSearch = settings.work.syncSearchFor(node.id);
    final syncPrompts = settings.work.syncPromptsFor(node.id);

    final proxyById = {for (final p in settings.proxies) p.id: p};
    final localOnlyProxies = <String, String>{};
    for (final proxy in settings.proxies) {
      if (isLocalOnlyProxy(proxy.url)) {
        localOnlyProxies[proxy.id] = 'local_only';
      }
    }
    if (settings.proxy.trim().isNotEmpty && isLocalOnlyProxy(settings.proxy)) {
      localOnlyProxies['legacy'] = 'local_only';
    }

    final configProviders = <Map<String, dynamic>>[];
    final secretProviders = <String, Map<String, dynamic>>{};
    final secretAssistants = <String, Map<String, String>>{};
    final configAssistants = <Map<String, dynamic>>[];
    final entities = <WorkSyncEntity>[];
    final entityHashes = <String, String>{};
    var localDuplicateKeysRemoved = 0;

    // Inspect Assistant headers too so sensitive assistant headers are always
    // classified strictly into the Secret Plane.
    for (final assistant in settings.assistants) {
      final split = splitSensitiveHeaders(assistant.headers);
      if (split.secretHeaders.isNotEmpty) {
        secretAssistants[assistant.id] = split.secretHeaders;
      }
      if (syncPrompts) {
        configAssistants.add({
          'id': assistant.id,
          'name': assistant.name,
          'headers': split.safeHeaders,
          'tool_approval': assistant.toolApproval,
        });
      }
    }

    // 1. Authorized Providers
    for (final provider in settings.providers) {
      if (!allowedProviderIds.contains(provider.id)) continue;
      final override = node.providerOverrides[provider.id];
      if (override != null && !override.enabled) continue;
      localDuplicateKeysRemoved += provider.duplicateKeyCount;

      final providerSplit = splitSensitiveHeaders(provider.headers);
      final providerSecretHeaders = <String, String>{...providerSplit.secretHeaders};
      final modelSecretHeaders = <String, Map<String, String>>{};

      final vaultModels = <Map<String, dynamic>>[];
      final configModels = <Map<String, dynamic>>[];
      for (final model in provider.models) {
        final modelSplit = splitSensitiveHeaders(model.headers);
        if (modelSplit.secretHeaders.isNotEmpty) {
          modelSecretHeaders[model.modelId] = Map<String, String>.from(modelSplit.secretHeaders);
        }
        final customBodies = _bodiesToMap(model.bodies);
        final configModelMap = <String, dynamic>{
          'id': model.modelId,
          'local_id': model.id,
          'display_name': model.displayName,
          'context_length': model.contextLength,
          'reasoning': model.reasoning,
          'vision': model.vision,
          'tools': model.tools,
          'reasoning_levels': model.effectiveReasoningLevels.map((e) => e.name).toList(),
          if (modelSplit.safeHeaders.isNotEmpty) 'headers': modelSplit.safeHeaders,
          if (customBodies.isNotEmpty) 'custom_bodies': customBodies,
        };
        final combinedModelHeaders = <String, String>{...modelSplit.safeHeaders, ...modelSplit.secretHeaders};
        final vaultModelMap = <String, dynamic>{
          ...configModelMap,
          if (combinedModelHeaders.isNotEmpty) 'headers': combinedModelHeaders,
        };
        vaultModels.add(vaultModelMap);
        configModels.add(configModelMap);
      }

      // Resolve upstream proxy: per-node override wins; local-only phone proxies are filtered out.
      var upstreamProxy = override?.upstreamProxy.trim() ?? '';
      if (upstreamProxy.isEmpty && provider.proxyId.isNotEmpty) {
        final assigned = proxyById[provider.proxyId];
        if (assigned != null && assigned.url.trim().isNotEmpty) {
          if (isLocalOnlyProxy(assigned.url)) {
            localOnlyProxies[assigned.id] = 'local_only';
          } else {
            upstreamProxy = assigned.url.trim();
          }
        }
      } else if (upstreamProxy.isNotEmpty && isLocalOnlyProxy(upstreamProxy)) {
        localOnlyProxies['override:${provider.id}'] = 'local_only';
        upstreamProxy = '';
      }

      final effectiveBaseUrl = (override != null && override.baseUrl.trim().isNotEmpty)
          ? override.baseUrl.trim()
          : provider.trimmedBaseUrl;

      final configEntry = <String, dynamic>{
        'id': provider.id,
        'kind': provider.kind.name,
        'name': provider.name,
        'base_url': effectiveBaseUrl,
        'chat_path': provider.chatPath,
        'responses_path': provider.responsesPath,
        'use_responses_api': provider.useResponsesApi,
        'include_history_reasoning': provider.includeHistoryReasoning,
        'prompt_caching': provider.promptCaching,
        'vertex': provider.vertex,
        if (providerSplit.safeHeaders.isNotEmpty) 'headers': providerSplit.safeHeaders,
        'models': configModels,
        if (upstreamProxy.isNotEmpty) 'upstream_proxy': upstreamProxy,
      };
      configProviders.add(configEntry);

      secretProviders[provider.id] = {
        'keys': provider.keys,
        if (providerSecretHeaders.isNotEmpty) 'secret_headers': providerSecretHeaders,
        if (modelSecretHeaders.isNotEmpty) 'model_secret_headers': modelSecretHeaders,
      };

      final vaultProviderPayload = <String, dynamic>{
        ...configEntry,
        if (providerSecretHeaders.isNotEmpty) 'secret_headers': providerSecretHeaders,
        'keys': provider.keys,
        'models': vaultModels,
      };

      final entityId = 'provider:${provider.id}';
      final hash = _canonicalHash(vaultProviderPayload);
      entityHashes[entityId] = hash;
      entities.add(
        WorkSyncEntity(
          entityId: entityId,
          kind: 'provider',
          hlc: _nextHlc(deviceId),
          baseHash: prev[entityId] ?? '',
          contentHash: hash,
          writerDevice: deviceId,
          payload: vaultProviderPayload,
        ),
      );
    }

    // 2. Authorized MCP Servers
    final configMcps = <Map<String, dynamic>>[];
    final secretMcps = <String, Map<String, String>>{};
    for (final mcp in settings.mcpServers) {
      if (!allowedMcpIds.contains(mcp.id)) continue;
      final configMcp = <String, dynamic>{
        'id': mcp.id,
        'name': mcp.name,
        'url': mcp.url,
        'transport': mcp.transport.name,
        'enabled': mcp.enabled,
        'disabled_tools': mcp.disabledTools.toList()..sort(),
      };
      configMcps.add(configMcp);
      if (mcp.headers.isNotEmpty) {
        secretMcps[mcp.id] = Map<String, String>.from(mcp.headers);
      }
      final vaultMcp = <String, dynamic>{...configMcp, if (mcp.headers.isNotEmpty) 'headers': mcp.headers};
      final entityId = 'mcp:${mcp.id}';
      final hash = _canonicalHash(vaultMcp);
      entityHashes[entityId] = hash;
      entities.add(
        WorkSyncEntity(
          entityId: entityId,
          kind: 'mcp',
          hlc: _nextHlc(deviceId),
          baseHash: prev[entityId] ?? '',
          contentHash: hash,
          writerDevice: deviceId,
          payload: vaultMcp,
        ),
      );
    }

    // 3. Search Service (optional per node)
    Map<String, dynamic>? configSearch;
    Map<String, dynamic>? secretSearch;
    if (syncSearch && settings.currentSearch != null) {
      final search = settings.currentSearch!;
      configSearch = {'id': search.id, 'type': search.type.name, 'url': search.url, 'max_results': search.maxResults};
      if (search.apiKey.isNotEmpty) {
        secretSearch = {'id': search.id, 'api_key': search.apiKey};
      }
      final vaultSearch = <String, dynamic>{...configSearch, if (search.apiKey.isNotEmpty) 'api_key': search.apiKey};
      final entityId = 'search:${search.id}';
      final hash = _canonicalHash(vaultSearch);
      entityHashes[entityId] = hash;
      entities.add(
        WorkSyncEntity(
          entityId: entityId,
          kind: 'search',
          hlc: _nextHlc(deviceId),
          baseHash: prev[entityId] ?? '',
          contentHash: hash,
          writerDevice: deviceId,
          payload: vaultSearch,
        ),
      );
    }

    // 4. Prompt Templates / Skills (optional per node)
    final configSkills = <Map<String, dynamic>>[];
    if (syncPrompts) {
      for (final template in settings.customPromptTemplates) {
        final slug = _slugify(template.title.isEmpty ? template.id : template.title);
        final skillPayload = <String, dynamic>{
          'id': template.id,
          'slug': slug,
          'title': template.title,
          'content': template.content,
        };
        configSkills.add(skillPayload);
        final entityId = 'skill:${template.id}';
        final hash = _canonicalHash(skillPayload);
        entityHashes[entityId] = hash;
        entities.add(
          WorkSyncEntity(
            entityId: entityId,
            kind: 'skill',
            hlc: _nextHlc(deviceId),
            baseHash: prev[entityId] ?? '',
            contentHash: hash,
            writerDevice: deviceId,
            payload: skillPayload,
          ),
        );
      }
      final activeAssistant = settings.assistants.isEmpty ? null : settings.currentAssistant;
      if (activeAssistant != null && activeAssistant.systemPrompt.trim().isNotEmpty) {
        final skillPayload = <String, dynamic>{
          'id': 'assistant-${activeAssistant.id}',
          'slug': 'mewhub-assistant-${_slugify(activeAssistant.name)}',
          'title': activeAssistant.name,
          'content': activeAssistant.systemPrompt,
        };
        configSkills.add(skillPayload);
        final entityId = 'skill:assistant-${activeAssistant.id}';
        final hash = _canonicalHash(skillPayload);
        entityHashes[entityId] = hash;
        entities.add(
          WorkSyncEntity(
            entityId: entityId,
            kind: 'skill',
            hlc: _nextHlc(deviceId),
            baseHash: prev[entityId] ?? '',
            contentHash: hash,
            writerDevice: deviceId,
            payload: skillPayload,
          ),
        );
      }
    }

    // 5. GitHub Personal Access Token (strictly Secret Plane + E2EE only; never in Config Plane)
    Map<String, dynamic>? secretGithubAuth;
    final cleanGithubToken = githubToken?.trim() ?? '';
    if (settings.work.syncGithubTokenToNodes && cleanGithubToken.isNotEmpty) {
      final githubPayload = <String, dynamic>{'token': cleanGithubToken, 'username': settings.work.githubUsername};
      secretGithubAuth = githubPayload;
      const entityId = 'github_auth:default';
      final hash = _canonicalHash(githubPayload);
      entityHashes[entityId] = hash;
      entities.add(
        WorkSyncEntity(
          entityId: entityId,
          kind: 'github_auth',
          hlc: _nextHlc(deviceId),
          baseHash: prev[entityId] ?? '',
          contentHash: hash,
          writerDevice: deviceId,
          payload: githubPayload,
        ),
      );
    }

    final configPlane = <String, dynamic>{
      'providers': configProviders,
      'mcps': configMcps,
      'search': ?configSearch,
      'skills': configSkills,
      if (configAssistants.isNotEmpty) 'assistants': configAssistants,
      'network': settings.network.toJson(),
      'local_only_proxies': localOnlyProxies,
    };

    final secretPlane = <String, dynamic>{
      'providers': secretProviders,
      if (secretMcps.isNotEmpty) 'mcps': secretMcps,
      'search': ?secretSearch,
      if (secretAssistants.isNotEmpty) 'assistants': secretAssistants,
      'github_auth': ?secretGithubAuth,
    };

    return WorkSyncExtraction(
      configPlane: configPlane,
      secretPlane: secretPlane,
      entities: entities,
      localOnlyProxies: localOnlyProxies,
      entityHashes: entityHashes,
      localDuplicateKeysRemoved: localDuplicateKeysRemoved,
    );
  }

  /// Encrypts and pushes authorized local configuration to [node] using
  /// E2EE [WorkEnvelopeV1]. Sends a full snapshot on initial sync or when
  /// [fullSnapshot] is true, and an incremental delta on subsequent syncs.
  Future<WorkSyncResult> syncNode({
    required WorkNode node,
    required WorkNodeSecrets secrets,
    required AppSettings settings,
    required WorkTransportClient transport,
    bool fullSnapshot = false,
    String? githubToken,
  }) async {
    if (secrets.nodeX25519PubB64.isEmpty || secrets.deviceEd25519PrivB64.isEmpty || secrets.deviceId.isEmpty) {
      throw StateError('Node "${node.name}" is missing E2EE or device signing credentials.');
    }

    final previous = _lastSyncedHashesByNode[node.id];
    final extraction = extractForNode(
      node: node,
      settings: settings,
      deviceId: secrets.deviceId,
      previousHashes: previous,
      githubToken: githubToken,
    );

    final useDelta = !fullSnapshot && previous != null;
    final List<WorkSyncEntity> entitiesToSend;
    if (!useDelta) {
      entitiesToSend = extraction.entities;
    } else {
      entitiesToSend = <WorkSyncEntity>[];
      for (final entity in extraction.entities) {
        if (previous[entity.entityId] != entity.contentHash) {
          entitiesToSend.add(entity);
        }
      }
      // Emit tombstones for entities previously synced to this node that were removed or unselected.
      for (final removedId in previous.keys) {
        if (!extraction.entityHashes.containsKey(removedId)) {
          final kind = removedId.contains(':') ? removedId.split(':').first : 'provider';
          entitiesToSend.add(
            WorkSyncEntity(
              entityId: removedId,
              kind: kind,
              hlc: _nextHlc(secrets.deviceId),
              baseHash: previous[removedId] ?? '',
              contentHash: '',
              writerDevice: secrets.deviceId,
              deleted: true,
            ),
          );
        }
      }
      if (entitiesToSend.isEmpty) {
        return WorkSyncResult(
          nodeId: node.id,
          revision: node.syncRevision,
          pushedEntityCount: 0,
          isDelta: true,
          localOnlyProxies: extraction.localOnlyProxies,
          localDuplicateKeysRemoved: extraction.localDuplicateKeysRemoved,
        );
      }
    }

    final plaintext = utf8.encode(jsonEncode({'entities': entitiesToSend.map((e) => e.toJson()).toList()}));
    final aad = '${node.id}:${secrets.deviceId}:sync:v1';
    final envelope = await sealEnvelope(
      plaintext,
      aad,
      secrets.deviceId,
      secrets.nodeX25519PubB64,
      secrets.deviceEd25519PrivB64,
    );

    final resp = useDelta ? await transport.syncDelta(envelope) : await transport.syncSnapshot(envelope);
    _lastSyncedHashesByNode[node.id] = Map<String, String>.from(extraction.entityHashes);

    return WorkSyncResult(
      nodeId: node.id,
      revision: resp.revision,
      pushedEntityCount: entitiesToSend.length,
      isDelta: useDelta,
      conflicts: resp.conflicts,
      localOnlyProxies: extraction.localOnlyProxies,
      mergeReport: resp.mergeReport,
      localDuplicateKeysRemoved: extraction.localDuplicateKeysRemoved,
    );
  }

  /// Revokes a single provider across all nodes that have been granted access.
  /// Returns a map of `nodeId -> error` (`null` means revocation succeeded).
  Future<Map<String, Object?>> revokeProviderGlobally({
    required String providerId,
    required List<WorkNode> nodes,
    required AppSettings settings,
    required Future<WorkNodeSecrets?> Function(String nodeId) secretsLookup,
    required WorkTransportClient Function(WorkNode node, WorkNodeSecrets secrets) transportForNode,
  }) async {
    final entityId = 'provider:$providerId';
    final results = <String, Object?>{};
    for (final node in nodes) {
      final allowed = settings.work.syncedProvidersFor(node.id);
      final tracked = _lastSyncedHashesByNode[node.id]?.containsKey(entityId) ?? false;
      if (!allowed.contains(providerId) && !tracked) continue;
      final secrets = await secretsLookup(node.id);
      if (secrets == null || !secrets.isBound) {
        results[node.id] = StateError('Missing node credentials');
        continue;
      }
      try {
        final transport = transportForNode(node, secrets);
        await transport.revokeSync([entityId]);
        _lastSyncedHashesByNode[node.id]?.remove(entityId);
        results[node.id] = null;
      } catch (e) {
        results[node.id] = e;
      }
    }
    return results;
  }

  String _nextHlc(String deviceId) {
    _hlcCounter++;
    final ts = DateTime.now().millisecondsSinceEpoch.toString().padLeft(16, '0');
    final counter = _hlcCounter.toString().padLeft(16, '0');
    return '$ts:$counter:$deviceId';
  }

  static String _canonicalHash(Map<String, dynamic> payload) =>
      sha256HexSync(utf8.encode(jsonEncode(_canonicalizeJson(payload))));

  static dynamic _canonicalizeJson(dynamic value) {
    if (value is Map) {
      final sortedKeys = value.keys.map((k) => k.toString()).toList()..sort();
      return <String, dynamic>{for (final k in sortedKeys) k: _canonicalizeJson(value[k])};
    }
    if (value is List) {
      return value.map(_canonicalizeJson).toList();
    }
    return value;
  }

  static Map<String, dynamic> _bodiesToMap(List<CustomBody> bodies) {
    final out = <String, dynamic>{};
    for (final body in bodies) {
      final k = body.key.trim();
      if (k.isEmpty) continue;
      out[k] = body.parsed;
    }
    return out;
  }

  static String _slugify(String raw) {
    final slug = raw.trim().toLowerCase().replaceAll(RegExp(r'[^a-z0-9]+'), '-').replaceAll(RegExp(r'^-+|-+$'), '');
    return slug.isEmpty ? 'skill' : slug;
  }
}
