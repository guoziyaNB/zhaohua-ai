import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:file_picker/file_picker.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../../core/i18n.dart';
import '../../data/proxy_config.dart';
import '../../work/work.dart';
import '../theme.dart';
import '../widgets/common.dart';
import '../widgets/mew_dropdown.dart';
import '../widgets/motion.dart';
import '../widgets/provider_logo.dart';
import 'work_install_guide_card.dart';

/// Accessible accent tint distinguishing Codex CLI, Claude Code, and OpenCode
/// instances in both light and dark themes (WCAG AA >= 4.96:1 on light surfaces,
/// >= 6.39:1 on dark raised surfaces).
Color workDeployAgentColor(BuildContext context, WorkDeployAgent agent) {
  final dark = Theme.of(context).brightness == Brightness.dark;
  return switch (agent) {
    WorkDeployAgent.codex => dark ? const Color(0xFF7CA6FF) : const Color(0xFF2F5FD0),
    WorkDeployAgent.claude => dark ? const Color(0xFFEA9C6B) : const Color(0xFF9E4A1B),
    WorkDeployAgent.opencode => dark ? const Color(0xFF4DD4AC) : const Color(0xFF0D745B),
  };
}

/// Shared icon representing a [WorkDeployAgent] across deploy, node, and badge UIs.
IconData workDeployAgentIcon(WorkDeployAgent agent) => switch (agent) {
  WorkDeployAgent.codex => Icons.terminal_rounded,
  WorkDeployAgent.claude => Icons.auto_awesome_rounded,
  WorkDeployAgent.opencode => Icons.code_rounded,
};

/// Normalizes a pasted SSH host input by stripping URL scheme, userinfo,
/// trailing path, optional `:port`, and IPv6 brackets while preserving bare
/// IPv6 addresses.
String normalizeWorkSshHost(String raw) {
  var value = raw.trim();
  if (value.isEmpty) return '';
  if (value.contains('://')) {
    final parsed = Uri.tryParse(value);
    if (parsed != null && parsed.host.isNotEmpty) {
      value = parsed.host;
    }
  } else {
    final slashIdx = value.indexOf('/');
    if (slashIdx >= 0) {
      value = value.substring(0, slashIdx);
    }
    final atIdx = value.lastIndexOf('@');
    if (atIdx >= 0 && atIdx < value.length - 1) {
      value = value.substring(atIdx + 1);
    }
    if (value.startsWith('[')) {
      final closeIdx = value.indexOf(']');
      if (closeIdx > 1) {
        value = value.substring(1, closeIdx);
      }
    } else {
      final firstColon = value.indexOf(':');
      final lastColon = value.lastIndexOf(':');
      if (firstColon > 0 && firstColon == lastColon) {
        final maybePort = value.substring(lastColon + 1);
        if (RegExp(r'^\d+$').hasMatch(maybePort)) {
          value = value.substring(0, lastColon);
        }
      }
    }
  }
  if (value.startsWith('[') && value.endsWith(']') && value.length > 2) {
    value = value.substring(1, value.length - 1);
  }
  return value.trim();
}

/// Copyable inline error container using [SelectableText] so users can inspect
/// and share SSH/installer diagnostics.
class WorkDeployErrorBox extends StatelessWidget {
  const WorkDeployErrorBox({super.key, required this.message});

  final String message;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    return Container(
      padding: const EdgeInsets.fromLTRB(12, 8, 6, 8),
      decoration: BoxDecoration(color: scheme.errorContainer.withValues(alpha: 0.55), borderRadius: MewRadius.rSm),
      child: Row(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Expanded(
            child: Padding(
              padding: const EdgeInsets.symmetric(vertical: 2),
              child: SelectableText(
                message,
                style: theme.textTheme.bodySmall?.copyWith(color: scheme.error, height: 1.38),
              ),
            ),
          ),
          IconButton(
            tooltip: t('复制错误信息', 'Copy error'),
            visualDensity: VisualDensity.compact,
            icon: Icon(Icons.copy_rounded, size: 16, color: scheme.error),
            onPressed: () => unawaited(copyText(context, message)),
          ),
        ],
      ),
    );
  }
}

/// Returns a bilingual warning when [port] collides with another agent's
/// default public port or local watchdog port, or `null` when safe.
String? workDeployPortConflictWarning(WorkDeployAgent agent, int port) {
  for (final other in WorkDeployAgent.values) {
    if (other == agent) continue;
    if (port == other.defaultPort || port == other.safePort) {
      return t(
        '端口 $port 已被 ${other.displayName}（:${other.defaultPort}）及其本地守护进程（127.0.0.1:${other.safePort}）默认占用，可能导致冲突。建议改用 :${agent.defaultPort}。',
        'Port $port is reserved by ${other.displayName} (:${other.defaultPort}) and its local watchdog (127.0.0.1:${other.safePort}). Use :${agent.defaultPort} instead.',
      );
    }
  }
  return null;
}

/// Shared auto-write helper connecting to a freshly deployed server URI over
/// HTTPS (with SSH fingerprint trust and startup retries) and falling back to
/// saving the node config locally if the external port is temporarily blocked.
Future<({WorkNode? node, bool savedUnbound, String? warning})> connectOrSaveWorkPairUri(
  WorkAppState work,
  String rawUri, {
  String? nameOverride,
  ProxyConfig? proxy,
  String? hostOverride,
  int? portOverride,
}) async {
  final effectiveHost = (hostOverride != null && hostOverride.trim().isNotEmpty) ? hostOverride.trim() : null;
  final portLabel = portOverride != null && portOverride > 0 ? ':$portOverride' : '';
  try {
    final result = await work.connectFromPairUri(
      rawUri,
      nameOverride: nameOverride,
      proxy: proxy,
      hostOverride: effectiveHost,
      portOverride: portOverride,
      trustFingerprintFromSsh: true,
      maxRetries: 4,
    );
    if (result.node != null) {
      return (node: result.node, savedUnbound: false, warning: null);
    }
    final saved = await work.saveUnboundNodeFromPairUri(
      rawUri,
      nameOverride: nameOverride,
      hostOverride: effectiveHost,
      portOverride: portOverride,
      proxy: proxy,
    );
    return (
      node: saved,
      savedUnbound: true,
      warning: t(
        '已将节点写入云电脑，但证书指纹尚未完成握手确认，请检查网络或手动核对指纹。',
        'Node saved to Cloud PC, but TLS handshake confirmation did not complete. Check connectivity or verify fingerprint manually.',
      ),
    );
  } catch (e) {
    try {
      final saved = await work.saveUnboundNodeFromPairUri(
        rawUri,
        nameOverride: nameOverride,
        hostOverride: effectiveHost,
        portOverride: portOverride,
        proxy: proxy,
      );
      return (
        node: saved,
        savedUnbound: true,
        warning: t(
          '直连 HTTPS${portLabel.isEmpty ? '' : ' $portLabel'} 失败（请检查云服务器安全组/防火墙是否已放行该端口），已自动将节点配置写入云电脑：$e',
          'Direct HTTPS${portLabel.isEmpty ? '' : ' $portLabel'} connection failed (verify firewall/security group allows this port). Saved node config to Cloud PC: $e',
        ),
      );
    } catch (saveErr) {
      return (
        node: null,
        savedUnbound: false,
        warning: t(
          '服务端已部署，但自动写入节点失败（无需重装）：$saveErr（连接错误：$e）',
          'Server deployed, but saving the node failed (no reinstall needed): $saveErr (connect error: $e)',
        ),
      );
    }
  }
}

/// Shared initial E2EE provider/MCP sync allowlist dialog displayed after a
/// newly deployed node finishes live pairing.
Future<void> showWorkInitialSyncAllowlistDialog(BuildContext context, WorkAppState work, WorkNode node) async {
  final store = maybeReadSettingsStore(context);
  if (store == null || !context.mounted) return;
  final settings = store.value;
  final enabledProviders = settings.providers.where((p) => p.enabled).toList();
  final enabledMcps = settings.mcpServers.where((m) => m.enabled).toList();

  final selectedProviders = <String>{
    for (final p in enabledProviders)
      if (p.keys.isNotEmpty) p.id,
  };
  final selectedMcps = <String>{for (final m in enabledMcps) m.id};
  var syncSearch = settings.currentSearch != null;
  var syncPrompts = settings.customPromptTemplates.isNotEmpty;

  final shouldSync = await showDialog<bool>(
    context: context,
    barrierDismissible: false,
    builder: (ctx) => StatefulBuilder(
      builder: (ctx, setDialogState) {
        final theme = Theme.of(ctx);
        final scheme = theme.colorScheme;
        return AlertDialog(
          key: const ValueKey('work-initial-sync-dialog'),
          title: Text(t('首次配置加密同步白名单', 'Initial E2EE Config Sync')),
          content: SizedBox(
            width: double.maxFinite,
            child: ConstrainedBox(
              constraints: const BoxConstraints(maxHeight: 380),
              child: SingleChildScrollView(
                child: Column(
                  mainAxisSize: MainAxisSize.min,
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(
                      t(
                        '勾选需要同步到「${node.name}」（${node.deployAgent.displayName}）的本地模型供应商与扩展工具。仅勾选项目会通过端到端加密上传。',
                        'Choose which local providers and tools to sync to "${node.name}" (${node.deployAgent.displayName}). Only checked items are uploaded via E2EE.',
                      ),
                      style: theme.textTheme.bodySmall?.copyWith(color: scheme.onSurfaceVariant, height: 1.4),
                    ),
                    const SizedBox(height: 10),
                    if (enabledProviders.isNotEmpty) ...[
                      Text(
                        t('已启用供应商', 'Enabled providers'),
                        style: theme.textTheme.labelMedium?.copyWith(
                          color: scheme.primary,
                          fontWeight: FontWeight.w700,
                        ),
                      ),
                      const SizedBox(height: 4),
                      for (final p in enabledProviders)
                        CheckboxListTile(
                          key: ValueKey('initial-sync-provider-${p.id}'),
                          dense: true,
                          contentPadding: EdgeInsets.zero,
                          secondary: ProviderLogo(provider: p, size: 28),
                          title: Text(p.name, maxLines: 1, overflow: TextOverflow.ellipsis),
                          subtitle: Text(
                            p.keys.isNotEmpty
                                ? t(
                                    '${p.keys.length} 个 Key · ${p.models.length} 模型',
                                    '${p.keys.length} key(s) · ${p.models.length} models',
                                  )
                                : t('尚未填 API Key', 'No API key yet'),
                          ),
                          value: selectedProviders.contains(p.id),
                          onChanged: (v) => setDialogState(() {
                            if (v == true) {
                              selectedProviders.add(p.id);
                            } else {
                              selectedProviders.remove(p.id);
                            }
                          }),
                        ),
                    ],
                    if (enabledMcps.isNotEmpty) ...[
                      const SizedBox(height: 8),
                      Text(
                        'MCP',
                        style: theme.textTheme.labelMedium?.copyWith(
                          color: scheme.primary,
                          fontWeight: FontWeight.w700,
                        ),
                      ),
                      for (final m in enabledMcps)
                        CheckboxListTile(
                          key: ValueKey('initial-sync-mcp-${m.id}'),
                          dense: true,
                          contentPadding: EdgeInsets.zero,
                          title: Text(m.name, maxLines: 1, overflow: TextOverflow.ellipsis),
                          subtitle: Text(m.url, maxLines: 1, overflow: TextOverflow.ellipsis),
                          value: selectedMcps.contains(m.id),
                          onChanged: (v) => setDialogState(() {
                            if (v == true) {
                              selectedMcps.add(m.id);
                            } else {
                              selectedMcps.remove(m.id);
                            }
                          }),
                        ),
                    ],
                    const Divider(height: 16),
                    CheckboxListTile(
                      dense: true,
                      contentPadding: EdgeInsets.zero,
                      title: Text(t('同步联网搜索配置', 'Sync web search')),
                      value: syncSearch,
                      onChanged: (v) => setDialogState(() => syncSearch = v ?? false),
                    ),
                    CheckboxListTile(
                      dense: true,
                      contentPadding: EdgeInsets.zero,
                      title: Text(t('同步快捷指令与助手技能', 'Sync prompts & assistant skills')),
                      value: syncPrompts,
                      onChanged: (v) => setDialogState(() => syncPrompts = v ?? false),
                    ),
                  ],
                ),
              ),
            ),
          ),
          actions: [
            TextButton(
              key: const ValueKey('work-initial-sync-skip-btn'),
              onPressed: () => Navigator.pop(ctx, false),
              child: Text(t('稍后配置', 'Skip for now')),
            ),
            FilledButton.icon(
              key: const ValueKey('work-initial-sync-confirm-btn'),
              onPressed: () => Navigator.pop(ctx, true),
              icon: const Icon(Icons.lock_outline_rounded, size: 17),
              label: Text(t('一键加密同步', 'Encrypt & Sync')),
            ),
          ],
        );
      },
    ),
  );

  if (shouldSync != true || !context.mounted) return;

  store.update((s) {
    final providersMap = Map<String, List<String>>.from(s.work.syncedProvidersByNode)
      ..[node.id] = selectedProviders.toList();
    final mcpMap = Map<String, List<String>>.from(s.work.syncedMcpByNode)..[node.id] = selectedMcps.toList();
    final searchMap = Map<String, bool>.from(s.work.syncSearchByNode)..[node.id] = syncSearch;
    final promptsMap = Map<String, bool>.from(s.work.syncPromptsByNode)..[node.id] = syncPrompts;
    return s.copyWith(
      work: s.work.copyWith(
        syncedProvidersByNode: providersMap,
        syncedMcpByNode: mcpMap,
        syncSearchByNode: searchMap,
        syncPromptsByNode: promptsMap,
      ),
    );
  });

  try {
    final syncRes = await work.syncNodeNow(node.id, fullSnapshot: true);
    if (context.mounted) {
      toast(
        context,
        t(
          '已完成首次加密同步（推送 ${syncRes.pushedEntityCount} 项）',
          'Initial encrypted sync complete (${syncRes.pushedEntityCount} items)',
        ),
      );
    }
  } catch (e) {
    if (context.mounted) {
      toast(context, t('白名单已保存，但首次推送失败（稍后可重试）：$e', 'Allowlist saved; initial sync failed: $e'), error: true);
    }
  }
}

/// Canonical 6-stage SSH deployment checklist definitions.
List<(WorkSshDeployStage, String, String)> workSshDeployStages() => const [
  (WorkSshDeployStage.connecting, '连接服务器与认证', 'Connect & authenticate'),
  (WorkSshDeployStage.probing, '环境探测与架构识别', 'Probe OS & architecture'),
  (WorkSshDeployStage.installingDeps, '安装系统依赖与沙箱', 'Install dependencies & sandbox'),
  (WorkSshDeployStage.downloadingPack, '下载并校验 WorkPack', 'Download & verify WorkPack'),
  (WorkSshDeployStage.configuringService, '配置并启动守护进程', 'Configure & start daemon'),
  (WorkSshDeployStage.autoPairing, '提取配对并自动连接', 'Extract pairing & connect'),
];

/// Maps a [WorkSshDeployStage] onto its 0..6 checklist progression index.
int workSshDeployStageRank(WorkSshDeployStage stage) => switch (stage) {
  WorkSshDeployStage.connecting => 0,
  WorkSshDeployStage.probing => 1,
  WorkSshDeployStage.installingDeps => 2,
  WorkSshDeployStage.downloadingPack => 3,
  WorkSshDeployStage.configuringService => 4,
  WorkSshDeployStage.extractingPairing || WorkSshDeployStage.autoPairing => 5,
  WorkSshDeployStage.completed => 6,
  WorkSshDeployStage.failed || WorkSshDeployStage.cancelled => 0,
};

/// Color-coded pill badge labeling a [WorkDeployAgent] instance.
class WorkDeployAgentBadge extends StatelessWidget {
  const WorkDeployAgentBadge({super.key, required this.agent, this.compact = false, this.showPort = false});

  final WorkDeployAgent agent;
  final bool compact;
  final bool showPort;

  @override
  Widget build(BuildContext context) {
    final color = workDeployAgentColor(context, agent);
    final label = showPort ? '${agent.displayName} :${agent.defaultPort}' : agent.displayName;
    return MewPillBadge(label: label, icon: workDeployAgentIcon(agent), color: color, compact: compact);
  }
}

/// Inline amber warning banner with an optional 1-tap fix action.
class WorkDeployWarningBanner extends StatelessWidget {
  const WorkDeployWarningBanner({super.key, required this.message, this.fixLabel, this.onFix});

  final String message;
  final String? fixLabel;
  final VoidCallback? onFix;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final mew = MewThemeColors.of(context);
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 10),
      decoration: BoxDecoration(
        color: mew.warning.withValues(alpha: 0.14),
        borderRadius: MewRadius.rSm,
        border: Border.all(color: mew.warning.withValues(alpha: 0.45)),
      ),
      child: Row(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Icon(Icons.warning_amber_rounded, size: 18, color: mew.warning),
          const SizedBox(width: 8),
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(
                  message,
                  style: theme.textTheme.bodySmall?.copyWith(color: theme.colorScheme.onSurface, height: 1.38),
                ),
                if (fixLabel != null && onFix != null) ...[
                  const SizedBox(height: 6),
                  Align(
                    alignment: Alignment.centerLeft,
                    child: TextButton.icon(
                      style: TextButton.styleFrom(
                        padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 2),
                        minimumSize: const Size(0, 30),
                        tapTargetSize: MaterialTapTargetSize.shrinkWrap,
                        foregroundColor: mew.warning,
                      ),
                      onPressed: onFix,
                      icon: const Icon(Icons.auto_fix_high_rounded, size: 15),
                      label: Text(fixLabel!),
                    ),
                  ),
                ],
              ],
            ),
          ),
        ],
      ),
    );
  }
}

/// Opens the SSH Auto-Deploy modal sheet.
///
/// When [autoStart] is true and [initialConfig] is already populated, the sheet
/// opens directly on the live deployment progress & terminal log view and
/// starts deploying immediately. Returns the newly paired [WorkNode] on success.
Future<WorkNode?> showWorkSshDeploySheet(
  BuildContext context, {
  WorkSshDeployConfig? initialConfig,
  WorkDeployAgent initialAgent = WorkDeployAgent.codex,
  String? initialHost,
  int? initialPort,
  String? initialUser,
  ProxyConfig? initialProxy,
  bool autoStart = false,
  WorkSshDeployer Function()? deployerFactory,
}) {
  FocusManager.instance.primaryFocus?.unfocus();
  return showModalBottomSheet<WorkNode?>(
    context: context,
    isScrollControlled: true,
    useSafeArea: true,
    enableDrag: false,
    showDragHandle: true,
    builder: (_) => _WorkSshDeploySheet(
      initialConfig: initialConfig,
      initialAgent: initialAgent,
      initialHost: initialHost,
      initialPort: initialPort,
      initialUser: initialUser,
      initialProxy: initialProxy,
      autoStart: autoStart && initialConfig != null,
      deployerFactory: deployerFactory,
    ),
  );
}

/// Opens a quick SSH maintenance sheet for an existing [WorkNode] with 1-tap
/// status, doctor, journal log, and service restart commands scoped to [agent].
Future<void> showWorkSshMaintenanceSheet(
  BuildContext context,
  WorkNode node, {
  WorkDeployAgent agent = WorkDeployAgent.codex,
  WorkSshDeployer Function()? deployerFactory,
}) {
  FocusManager.instance.primaryFocus?.unfocus();
  return showModalBottomSheet<void>(
    context: context,
    isScrollControlled: true,
    useSafeArea: true,
    showDragHandle: true,
    builder: (_) => _WorkSshMaintenanceSheet(node: node, agent: agent, deployerFactory: deployerFactory),
  );
}

/// Shared key-file importer returning the UTF-8 PEM contents or null if cancelled.
Future<String?> pickSshPrivateKeyPem(BuildContext context) async {
  try {
    final picked = await FilePicker.pickFiles(type: FileType.any);
    if (picked.isEmpty) return null;
    final file = picked.first;
    final path = file.path;
    if (path != null && path.isNotEmpty) {
      final f = File(path);
      if (await f.exists()) {
        return (await f.readAsString()).trim();
      }
    }
    if (context.mounted) {
      toast(context, t('无法读取所选密钥文件内容', 'Could not read selected key file'), error: true);
    }
  } catch (e) {
    if (context.mounted) {
      toast(context, t('导入密钥失败：$e', 'Failed to import key: $e'), error: true);
    }
  }
  return null;
}

class _WorkSshDeploySheet extends StatefulWidget {
  const _WorkSshDeploySheet({
    this.initialConfig,
    this.initialAgent = WorkDeployAgent.codex,
    this.initialHost,
    this.initialPort,
    this.initialUser,
    this.initialProxy,
    this.autoStart = false,
    this.deployerFactory,
  });

  final WorkSshDeployConfig? initialConfig;
  final WorkDeployAgent initialAgent;
  final String? initialHost;
  final int? initialPort;
  final String? initialUser;
  final ProxyConfig? initialProxy;
  final bool autoStart;
  final WorkSshDeployer Function()? deployerFactory;

  @override
  State<_WorkSshDeploySheet> createState() => _WorkSshDeploySheetState();
}

class _WorkSshDeploySheetState extends State<_WorkSshDeploySheet> {
  final TextEditingController _hostCtrl = TextEditingController();
  final TextEditingController _sshPortCtrl = TextEditingController(text: '22');
  final TextEditingController _userCtrl = TextEditingController(text: 'root');
  final TextEditingController _nodeNameCtrl = TextEditingController();
  final TextEditingController _keyCtrl = TextEditingController();
  final TextEditingController _passphraseCtrl = TextEditingController();
  final TextEditingController _passwordCtrl = TextEditingController();
  final TextEditingController _listenPortCtrl = TextEditingController(text: '8443');
  final TextEditingController _domainCtrl = TextEditingController();
  final ScrollController _logScrollCtrl = ScrollController();

  WorkDeployAgent _agent = WorkDeployAgent.codex;
  bool _portManuallyEdited = false;
  WorkSshAuthMode _authMode = WorkSshAuthMode.password;
  bool _obscurePassword = true;
  bool _obscurePassphrase = true;
  bool _withDocker = false;
  bool _withDevTools = false;
  bool _autoWriteNode = true;
  String _mirrorPrefix = '';
  bool _mirrorHydrated = false;
  String? _formError;

  WorkSshDeployer? _deployer;
  StreamSubscription<WorkSshDeployProgress>? _deploySub;
  WorkSshDeployProgress? _progress;
  WorkNode? _pairedNode;
  bool _savedUnbound = false;
  String? _pendingPairUri;
  bool _writingNode = false;
  String? _pairWarning;
  WorkDeployAgent? _runAgent;
  int? _runPort;
  String? _runHost;
  int? _runSshPort;
  bool _deploying = false;
  bool _cancelling = false;
  bool _autoStarted = false;
  bool _syncPromptShownForCurrentRun = false;

  @override
  void initState() {
    super.initState();
    final init = widget.initialConfig;
    if (init != null) {
      _agent = init.agent;
      _hostCtrl.text = init.host;
      _sshPortCtrl.text = '${init.sshPort}';
      _userCtrl.text = init.username;
      _nodeNameCtrl.text = init.nodeName;
      _authMode = init.authMode;
      _keyCtrl.text = init.privateKeyPem;
      _passphraseCtrl.text = init.passphrase;
      _passwordCtrl.text = init.password;
      final port = init.effectiveListenPort;
      _listenPortCtrl.text = '$port';
      _portManuallyEdited = port != init.agent.defaultPort;
      _domainCtrl.text = init.domain;
      _mirrorPrefix = _normalizeMirror(init.mirrorPrefix);
      _mirrorHydrated = true;
      _withDocker = init.withDocker;
      _withDevTools = init.withDevTools;
    } else {
      _agent = widget.initialAgent;
      _listenPortCtrl.text = '${_agent.defaultPort}';
      if (widget.initialHost != null && widget.initialHost!.trim().isNotEmpty) {
        _hostCtrl.text = widget.initialHost!.trim();
      }
      if (widget.initialPort != null && widget.initialPort! > 0 && widget.initialPort! <= 65535) {
        _sshPortCtrl.text = '${widget.initialPort}';
      }
      if (widget.initialUser != null && widget.initialUser!.trim().isNotEmpty) {
        _userCtrl.text = widget.initialUser!.trim();
      }
    }
  }

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    if (!_mirrorHydrated) {
      _mirrorHydrated = true;
      final store = maybeReadSettingsStore(context);
      final preferred = _normalizeMirror(store?.value.work.preferredMirrorPrefix ?? '');
      if (preferred.isNotEmpty) {
        _mirrorPrefix = preferred;
      }
    }
    if (widget.autoStart && !_autoStarted && widget.initialConfig != null) {
      _autoStarted = true;
      WidgetsBinding.instance.addPostFrameCallback((_) {
        if (mounted) {
          _startDeploy(widget.initialConfig!);
        }
      });
    }
  }

  @override
  void dispose() {
    unawaited(_deploySub?.cancel());
    _deployer?.cancel();
    _hostCtrl.dispose();
    _sshPortCtrl.dispose();
    _userCtrl.dispose();
    _nodeNameCtrl.dispose();
    _keyCtrl.dispose();
    _passphraseCtrl.dispose();
    _passwordCtrl.dispose();
    _listenPortCtrl.dispose();
    _domainCtrl.dispose();
    _logScrollCtrl.dispose();
    super.dispose();
  }

  static String _normalizeMirror(String raw) {
    final trimmed = raw.trim();
    if (trimmed.isEmpty) return '';
    return trimmed.endsWith('/') ? trimmed : '$trimmed/';
  }

  List<MewDropdownOption<String>> _mirrorOptions() {
    final options = <MewDropdownOption<String>>[
      for (final preset in workMirrorPresets)
        MewDropdownOption<String>(
          value: preset.prefix,
          label: t(preset.labelZh, preset.labelEn),
          icon: preset.prefix.isEmpty ? Icons.public_rounded : Icons.bolt_rounded,
        ),
    ];
    if (_mirrorPrefix.isNotEmpty && !workMirrorPresets.any((p) => p.prefix == _mirrorPrefix)) {
      options.add(
        MewDropdownOption<String>(
          value: _mirrorPrefix,
          label: t('自定义：$_mirrorPrefix', 'Custom: $_mirrorPrefix'),
          icon: Icons.link_rounded,
        ),
      );
    }
    return options;
  }

  Future<void> _importKey() async {
    final pem = await pickSshPrivateKeyPem(context);
    if (pem == null || !mounted) return;
    setState(() {
      _keyCtrl.text = pem;
      _formError = null;
    });
    toast(context, t('已导入 SSH 私钥文件', 'Imported SSH private key'));
  }

  int get _effectiveListenPort {
    final parsed = int.tryParse(_listenPortCtrl.text.trim());
    if (parsed == null || parsed < 1 || parsed > 65535) return _agent.defaultPort;
    return parsed;
  }

  String? get _portWarning => workDeployPortConflictWarning(_agent, _effectiveListenPort);

  void _selectAgent(WorkDeployAgent next) {
    if (next == _agent) return;
    setState(() {
      _agent = next;
      if (!_portManuallyEdited) {
        _listenPortCtrl.text = '${next.defaultPort}';
      }
      _formError = null;
    });
  }

  WorkSshDeployConfig? _buildValidatedConfig() {
    final host = normalizeWorkSshHost(_hostCtrl.text);
    if (host.isEmpty) {
      setState(() => _formError = t('请填写服务器 IP 或域名', 'Enter server IP or hostname'));
      return null;
    }
    if (host != _hostCtrl.text.trim()) {
      _hostCtrl.text = host;
    }
    final sshPort = int.tryParse(_sshPortCtrl.text.trim());
    if (sshPort == null || sshPort < 1 || sshPort > 65535) {
      setState(() => _formError = t('SSH 端口须在 1–65535 之间', 'SSH port must be 1–65535'));
      return null;
    }
    final safeListenPort = _effectiveListenPort;
    final username = _userCtrl.text.trim().isEmpty ? 'root' : _userCtrl.text.trim();

    if (_authMode == WorkSshAuthMode.privateKey) {
      if (_keyCtrl.text.trim().isEmpty) {
        setState(() => _formError = t('请粘贴或导入 SSH 私钥（PEM）', 'Paste or import an SSH private key (PEM)'));
        return null;
      }
    } else if (_passwordCtrl.text.isEmpty) {
      setState(() => _formError = t('请填写 SSH 登录密码', 'Enter the SSH password'));
      return null;
    }

    setState(() => _formError = null);
    return WorkSshDeployConfig(
      host: host,
      sshPort: sshPort,
      username: username,
      authMode: _authMode,
      password: _authMode == WorkSshAuthMode.password ? _passwordCtrl.text : '',
      privateKeyPem: _authMode == WorkSshAuthMode.privateKey ? _keyCtrl.text.trim() : '',
      passphrase: _authMode == WorkSshAuthMode.privateKey ? _passphraseCtrl.text : '',
      agent: _agent,
      listenPort: safeListenPort,
      domain: _domainCtrl.text.trim(),
      mirrorPrefix: _mirrorPrefix,
      withDocker: _withDocker,
      withDevTools: _withDevTools,
      nodeName: _nodeNameCtrl.text.trim(),
    );
  }

  void _continueWithAgent(WorkDeployAgent nextAgent) {
    setState(() {
      _agent = nextAgent;
      _portManuallyEdited = false;
      _listenPortCtrl.text = '${nextAgent.defaultPort}';
      _nodeNameCtrl.clear();
      _domainCtrl.clear();
      _progress = null;
      _pairedNode = null;
      _savedUnbound = false;
      _pendingPairUri = null;
      _writingNode = false;
      _pairWarning = null;
      _runAgent = null;
      _runPort = null;
      _runHost = null;
      _runSshPort = null;
      _cancelling = false;
      _formError = null;
      _syncPromptShownForCurrentRun = false;
    });
  }

  Future<void> _handleOneClickWriteNode() async {
    final uri = _pendingPairUri;
    final work = maybeReadWorkState(context);
    if (uri == null || uri.isEmpty || work == null || _writingNode) return;
    final runHost = _runHost ?? normalizeWorkSshHost(_hostCtrl.text);
    final runPort = _runPort ?? _effectiveListenPort;
    final domain = _domainCtrl.text.trim();
    final hostOverride = domain.isNotEmpty ? domain : (runHost.isNotEmpty ? runHost : null);
    final nameTrimmed = _nodeNameCtrl.text.trim();
    setState(() => _writingNode = true);
    try {
      final res = await connectOrSaveWorkPairUri(
        work,
        uri,
        nameOverride: nameTrimmed.isNotEmpty ? nameTrimmed : null,
        proxy: widget.initialProxy,
        hostOverride: hostOverride,
        portOverride: runPort,
      );
      if (!mounted) return;
      setState(() {
        _pairedNode = res.node;
        _savedUnbound = res.savedUnbound;
        _pairWarning = res.warning;
        if (res.node != null) _pendingPairUri = null;
      });
      final node = res.node;
      if (node != null) {
        unawaited(HapticFeedback.mediumImpact());
        toast(
          context,
          res.savedUnbound
              ? t('已将「${node.name}」写入云电脑（待放行端口后连接）', 'Saved "${node.name}" to Cloud PC (open port to connect)')
              : t('已将「${node.name}」写入云电脑', 'Saved "${node.name}" to Cloud PC'),
        );
        if (!res.savedUnbound && !_syncPromptShownForCurrentRun) {
          _syncPromptShownForCurrentRun = true;
          unawaited(showWorkInitialSyncAllowlistDialog(context, work, node));
        }
      } else if (res.warning != null) {
        toast(context, res.warning!, error: true);
      }
    } finally {
      if (mounted) setState(() => _writingNode = false);
    }
  }

  void _startDeploy(WorkSshDeployConfig config) {
    FocusManager.instance.primaryFocus?.unfocus();
    unawaited(_deploySub?.cancel());
    final deployer = widget.deployerFactory?.call() ?? WorkSshDeployer();
    final work = maybeReadWorkState(context);
    final runAgent = config.agent;
    final runPort = config.effectiveListenPort;
    final runHost = normalizeWorkSshHost(config.host);
    final runSshPort = config.sshPort;
    final hostOverride = config.domain.trim().isNotEmpty ? config.domain.trim() : runHost;

    setState(() {
      _deployer = deployer;
      _deploying = true;
      _cancelling = false;
      _runAgent = runAgent;
      _runPort = runPort;
      _runHost = runHost;
      _runSshPort = runSshPort;
      _pairedNode = null;
      _savedUnbound = false;
      _pendingPairUri = null;
      _writingNode = false;
      _pairWarning = null;
      _syncPromptShownForCurrentRun = false;
      _progress = WorkSshDeployProgress(
        stage: WorkSshDeployStage.connecting,
        progress: 0.05,
        statusText: t('正在连接 $runHost:$runSshPort…', 'Connecting to $runHost:$runSshPort…'),
      );
    });

    final stream = deployer.deploy(
      config,
      hasExistingSecret: (nodeId) => work?.hasLocalSecretForNode(nodeId) ?? false,
      onPairUriReady: (uri, nameOverride) async {
        _pendingPairUri = uri;
        if (!_autoWriteNode || work == null) return;
        final res = await connectOrSaveWorkPairUri(
          work,
          uri,
          nameOverride: nameOverride,
          proxy: widget.initialProxy,
          hostOverride: hostOverride,
          portOverride: runPort,
        );
        _pairedNode = res.node;
        _savedUnbound = res.savedUnbound;
        _pairWarning = res.warning;
        if (res.node != null) {
          _pendingPairUri = null;
        }
      },
    );

    _deploySub = stream.listen(
      (snap) {
        if (!mounted) return;
        setState(() {
          _progress = snap;
          if (_pairedNode == null && snap.extractedPairUri != null && snap.extractedPairUri!.isNotEmpty) {
            _pendingPairUri = snap.extractedPairUri;
          }
          if (snap.isTerminal) {
            _deploying = false;
            _cancelling = false;
          }
        });
        _scrollLogsToBottom();
        if (snap.stage == WorkSshDeployStage.completed) {
          unawaited(HapticFeedback.mediumImpact());
          final paired = _pairedNode;
          if (paired != null) {
            toast(
              context,
              _savedUnbound
                  ? t(
                      '已自动将「${paired.name}」写入云电脑（待放行端口后连接）',
                      'Saved "${paired.name}" to Cloud PC (open port to connect)',
                    )
                  : t('已自动将「${paired.name}」写入云电脑', 'Saved "${paired.name}" to Cloud PC'),
            );
            if (!_savedUnbound && !_syncPromptShownForCurrentRun && work != null) {
              _syncPromptShownForCurrentRun = true;
              unawaited(showWorkInitialSyncAllowlistDialog(context, work, paired));
            }
          } else if (_pendingPairUri != null) {
            toast(
              context,
              t(
                '${runAgent.displayName} 部署完成，点击「一键写入云电脑节点」即可添加',
                '${runAgent.displayName} deployed — tap "Save Node to Cloud PC" to add it',
              ),
            );
          } else if (_pairWarning != null) {
            toast(
              context,
              t(
                '${runAgent.displayName} 已部署完成，请手动完成配对',
                '${runAgent.displayName} deployed — please complete pairing manually',
              ),
            );
          } else {
            toast(
              context,
              t('${runAgent.displayName} 部署完成！请查看输出日志确认配对信息', '${runAgent.displayName} deployment complete'),
            );
          }
        } else if (snap.stage == WorkSshDeployStage.failed) {
          toast(
            context,
            t('部署失败：${snap.error ?? snap.statusText}', 'Deployment failed: ${snap.error ?? snap.statusText}'),
            error: true,
          );
        }
      },
      onError: (Object err) {
        if (!mounted) return;
        setState(() {
          _deploying = false;
          _cancelling = false;
          _progress = WorkSshDeployProgress(
            stage: WorkSshDeployStage.failed,
            progress: _progress?.progress ?? 0,
            statusText: t('部署异常中断', 'Deployment error'),
            logLines: _progress?.logLines ?? const [],
            error: '$err',
          );
        });
      },
      onDone: () {
        if (mounted && (_deploying || _cancelling)) {
          setState(() {
            _deploying = false;
            _cancelling = false;
          });
        }
      },
    );
  }

  void _cancelDeploy() {
    if (_cancelling) return;
    setState(() => _cancelling = true);
    _deployer?.cancel();
    if (_deploySub == null) {
      setState(() {
        _deploying = false;
        _cancelling = false;
      });
    }
  }

  void _scrollLogsToBottom() {
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!_logScrollCtrl.hasClients) return;
      final max = _logScrollCtrl.position.maxScrollExtent;
      if (MewMotion.reduceMotion(context)) {
        _logScrollCtrl.jumpTo(max);
      } else {
        unawaited(_logScrollCtrl.animateTo(max, duration: MewMotion.fast, curve: MewMotion.decelerate));
      }
    });
  }

  Future<void> _copyLogs() async {
    final lines = _progress?.logLines ?? const <String>[];
    if (lines.isEmpty) return;
    await copyText(context, lines.join('\n'));
  }

  @override
  Widget build(BuildContext context) {
    final media = MediaQuery.of(context);
    final maxHeight = media.size.height * 0.90;
    final showProgress = _progress != null;

    return PopScope(
      canPop: !_deploying,
      child: ConstrainedBox(
        constraints: BoxConstraints(maxHeight: maxHeight),
        child: Padding(
          padding: EdgeInsets.only(bottom: media.viewInsets.bottom),
          child: showProgress ? _buildProgressView(context) : _buildConfigForm(context),
        ),
      ),
    );
  }

  Widget _buildConfigForm(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final agentColor = workDeployAgentColor(context, _agent);

    return Column(
      mainAxisSize: MainAxisSize.min,
      children: [
        Padding(
          padding: const EdgeInsets.fromLTRB(20, 0, 12, 10),
          child: Row(
            children: [
              IconBadge(Icons.rocket_launch_rounded, color: agentColor, size: 38),
              const SizedBox(width: 12),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(
                      t('SSH 一键自动部署', 'Auto-Deploy via SSH'),
                      style: theme.textTheme.titleMedium?.copyWith(fontWeight: FontWeight.w700),
                    ),
                    Text(
                      t(
                        '自动安装 mewhubd + ${_agent.displayName} 并免扫码配对',
                        'Installs mewhubd & ${_agent.displayName}, then auto-pairs',
                      ),
                      maxLines: 2,
                      overflow: TextOverflow.ellipsis,
                      style: theme.textTheme.bodySmall?.copyWith(color: scheme.onSurfaceVariant),
                    ),
                  ],
                ),
              ),
              IconButton(
                tooltip: t('关闭', 'Close'),
                icon: const Icon(Icons.close_rounded),
                onPressed: () => Navigator.of(context).pop(),
              ),
            ],
          ),
        ),
        const Divider(height: 1),
        Flexible(
          child: ListView(
            padding: const EdgeInsets.fromLTRB(20, 14, 20, 20),
            children: [
              LayoutBuilder(
                builder: (context, constraints) {
                  final compact = constraints.maxWidth < 440;
                  return SizedBox(
                    width: double.infinity,
                    child: SegmentedButton<WorkDeployAgent>(
                      key: const ValueKey('ssh-sheet-agent-selector'),
                      showSelectedIcon: false,
                      style: compact
                          ? ButtonStyle(
                              visualDensity: VisualDensity.compact,
                              padding: const WidgetStatePropertyAll(EdgeInsets.symmetric(horizontal: 6, vertical: 6)),
                              tapTargetSize: MaterialTapTargetSize.shrinkWrap,
                            )
                          : null,
                      segments: [
                        for (final a in WorkDeployAgent.values)
                          ButtonSegment<WorkDeployAgent>(
                            value: a,
                            label: compact
                                ? Padding(
                                    padding: const EdgeInsets.symmetric(vertical: 1),
                                    child: Column(
                                      mainAxisSize: MainAxisSize.min,
                                      children: [
                                        Text(
                                          a.displayName,
                                          maxLines: 1,
                                          overflow: TextOverflow.ellipsis,
                                          style: const TextStyle(fontSize: 11.2, fontWeight: FontWeight.w600),
                                        ),
                                        Text(
                                          ':${a.defaultPort}',
                                          style: const TextStyle(fontSize: 10, fontFamily: 'monospace'),
                                        ),
                                      ],
                                    ),
                                  )
                                : Text('${a.displayName} :${a.defaultPort}', maxLines: 1),
                          ),
                      ],
                      selected: {_agent},
                      onSelectionChanged: (sel) => _selectAgent(sel.first),
                    ),
                  );
                },
              ),
              const SizedBox(height: 12),
              Row(
                children: [
                  Expanded(
                    flex: 5,
                    child: TextField(
                      key: const ValueKey('ssh-sheet-host-field'),
                      controller: _hostCtrl,
                      autocorrect: false,
                      keyboardType: TextInputType.url,
                      textInputAction: TextInputAction.next,
                      decoration: InputDecoration(
                        isDense: true,
                        labelText: t('服务器 IP / 域名', 'Server IP / Host'),
                        hintText: '203.0.113.10',
                        prefixIcon: const Icon(Icons.dns_outlined, size: 19),
                      ),
                    ),
                  ),
                  const SizedBox(width: 10),
                  Expanded(
                    flex: 2,
                    child: TextField(
                      key: const ValueKey('ssh-sheet-port-field'),
                      controller: _sshPortCtrl,
                      keyboardType: TextInputType.number,
                      inputFormatters: [FilteringTextInputFormatter.digitsOnly],
                      textInputAction: TextInputAction.next,
                      decoration: InputDecoration(isDense: true, labelText: t('SSH 端口', 'SSH port'), hintText: '22'),
                    ),
                  ),
                ],
              ),
              const SizedBox(height: 10),
              Row(
                children: [
                  Expanded(
                    child: TextField(
                      key: const ValueKey('ssh-sheet-user-field'),
                      controller: _userCtrl,
                      autocorrect: false,
                      textInputAction: TextInputAction.next,
                      decoration: InputDecoration(
                        isDense: true,
                        labelText: t('用户名', 'Username'),
                        hintText: 'root',
                        prefixIcon: const Icon(Icons.person_outline_rounded, size: 19),
                      ),
                    ),
                  ),
                  const SizedBox(width: 10),
                  Expanded(
                    child: TextField(
                      key: const ValueKey('ssh-sheet-nodename-field'),
                      controller: _nodeNameCtrl,
                      textInputAction: TextInputAction.next,
                      decoration: InputDecoration(
                        isDense: true,
                        labelText: t('节点名称（可选）', 'Node name (opt)'),
                        hintText: t('东京 VPS', 'Tokyo VPS'),
                      ),
                    ),
                  ),
                ],
              ),
              const SizedBox(height: 12),
              SizedBox(
                width: double.infinity,
                child: SegmentedButton<WorkSshAuthMode>(
                  key: const ValueKey('ssh-sheet-auth-mode'),
                  showSelectedIcon: false,
                  segments: [
                    ButtonSegment(
                      value: WorkSshAuthMode.password,
                      icon: const Icon(Icons.password_rounded, size: 16),
                      label: Text(t('密码', 'Password'), maxLines: 1, overflow: TextOverflow.ellipsis),
                    ),
                    ButtonSegment(
                      value: WorkSshAuthMode.privateKey,
                      icon: const Icon(Icons.key_rounded, size: 16),
                      label: Text(t('SSH 私钥', 'SSH Key'), maxLines: 1, overflow: TextOverflow.ellipsis),
                    ),
                  ],
                  selected: {_authMode},
                  onSelectionChanged: (sel) => setState(() {
                    _authMode = sel.first;
                    _formError = null;
                  }),
                ),
              ),
              const SizedBox(height: 12),
              if (_authMode == WorkSshAuthMode.privateKey) ...[
                TextField(
                  key: const ValueKey('ssh-sheet-key-field'),
                  controller: _keyCtrl,
                  maxLines: 4,
                  minLines: 3,
                  autocorrect: false,
                  enableSuggestions: false,
                  style: const TextStyle(fontFamily: 'monospace', fontSize: 12),
                  decoration: InputDecoration(
                    isDense: true,
                    labelText: t('SSH 私钥（PEM）', 'SSH Private Key (PEM)'),
                    hintText: '-----BEGIN OPENSSH PRIVATE KEY-----',
                    alignLabelWithHint: true,
                  ),
                ),
                const SizedBox(height: 8),
                Wrap(
                  spacing: 8,
                  runSpacing: 8,
                  crossAxisAlignment: WrapCrossAlignment.center,
                  children: [
                    OutlinedButton.icon(
                      key: const ValueKey('ssh-sheet-import-key-btn'),
                      onPressed: _importKey,
                      icon: const Icon(Icons.upload_file_rounded, size: 17),
                      label: Text(t('从文件导入密钥', 'Import key file')),
                    ),
                  ],
                ),
                const SizedBox(height: 8),
                TextField(
                  key: const ValueKey('ssh-sheet-passphrase-field'),
                  controller: _passphraseCtrl,
                  obscureText: _obscurePassphrase,
                  autocorrect: false,
                  enableSuggestions: false,
                  decoration: InputDecoration(
                    isDense: true,
                    labelText: t('私钥口令（可选）', 'Key passphrase (optional)'),
                    suffixIcon: IconButton(
                      icon: Icon(_obscurePassphrase ? Icons.visibility_outlined : Icons.visibility_off_outlined),
                      onPressed: () => setState(() => _obscurePassphrase = !_obscurePassphrase),
                    ),
                  ),
                ),
              ] else
                TextField(
                  key: const ValueKey('ssh-sheet-password-field'),
                  controller: _passwordCtrl,
                  obscureText: _obscurePassword,
                  autocorrect: false,
                  enableSuggestions: false,
                  decoration: InputDecoration(
                    isDense: true,
                    labelText: t('SSH 登录密码', 'SSH Password'),
                    prefixIcon: const Icon(Icons.lock_outline_rounded, size: 19),
                    suffixIcon: IconButton(
                      icon: Icon(_obscurePassword ? Icons.visibility_outlined : Icons.visibility_off_outlined),
                      onPressed: () => setState(() => _obscurePassword = !_obscurePassword),
                    ),
                  ),
                ),
              const SizedBox(height: 14),
              Row(
                children: [
                  SizedBox(
                    width: 112,
                    child: TextField(
                      key: const ValueKey('ssh-sheet-listen-port-field'),
                      controller: _listenPortCtrl,
                      keyboardType: TextInputType.number,
                      inputFormatters: [FilteringTextInputFormatter.digitsOnly],
                      decoration: InputDecoration(
                        isDense: true,
                        labelText: t('服务端口', 'Port'),
                        hintText: '${_agent.defaultPort}',
                      ),
                      onChanged: (raw) => setState(() {
                        final parsed = int.tryParse(raw.trim());
                        _portManuallyEdited = parsed != null && parsed != _agent.defaultPort;
                      }),
                    ),
                  ),
                  const SizedBox(width: 10),
                  Expanded(
                    child: TextField(
                      key: const ValueKey('ssh-sheet-domain-field'),
                      controller: _domainCtrl,
                      autocorrect: false,
                      decoration: InputDecoration(
                        isDense: true,
                        labelText: t('可选域名', 'Domain (optional)'),
                        hintText: 'work.example.com',
                      ),
                    ),
                  ),
                ],
              ),
              if (_portManuallyEdited && _effectiveListenPort != _agent.defaultPort) ...[
                const SizedBox(height: 6),
                Align(
                  alignment: Alignment.centerLeft,
                  child: ActionChip(
                    key: const ValueKey('ssh-sheet-reset-port-btn'),
                    visualDensity: VisualDensity.compact,
                    avatar: const Icon(Icons.restore_rounded, size: 15),
                    label: Text(t('恢复默认端口 (:${_agent.defaultPort})', 'Reset default (:${_agent.defaultPort})')),
                    onPressed: () => setState(() {
                      _portManuallyEdited = false;
                      _listenPortCtrl.text = '${_agent.defaultPort}';
                    }),
                  ),
                ),
              ],
              if (_portWarning != null) ...[
                const SizedBox(height: 8),
                WorkDeployWarningBanner(
                  message: _portWarning!,
                  fixLabel: t('改用 :${_agent.defaultPort}', 'Use :${_agent.defaultPort}'),
                  onFix: () => setState(() {
                    _portManuallyEdited = false;
                    _listenPortCtrl.text = '${_agent.defaultPort}';
                  }),
                ),
              ],
              const SizedBox(height: 10),
              MewDropdownField<String>(
                key: const ValueKey('ssh-sheet-mirror-field'),
                labelText: t('国内镜像源 / 下载加速', 'Download mirror'),
                leadingIcon: Icons.cloud_download_outlined,
                value: _mirrorPrefix,
                options: _mirrorOptions(),
                onChanged: (value) => setState(() => _mirrorPrefix = value),
              ),
              const SizedBox(height: 10),
              Wrap(
                spacing: 8,
                runSpacing: 8,
                children: [
                  FilterChip(
                    selected: _withDocker,
                    showCheckmark: true,
                    avatar: _withDocker ? null : const Icon(Icons.shield_outlined, size: 16),
                    label: Text(t('Docker 强隔离', 'Docker isolation')),
                    onSelected: (v) => setState(() => _withDocker = v),
                  ),
                  FilterChip(
                    selected: _withDevTools,
                    showCheckmark: true,
                    avatar: _withDevTools ? null : const Icon(Icons.build_circle_outlined, size: 16),
                    label: Text(t('安装常用开发工具链', 'Install dev toolchain')),
                    onSelected: (v) => setState(() => _withDevTools = v),
                  ),
                ],
              ),
              if (_formError != null) ...[
                const SizedBox(height: 10),
                Text(_formError!, style: theme.textTheme.bodySmall?.copyWith(color: scheme.error)),
              ],
              const SizedBox(height: 10),
              SwitchListTile.adaptive(
                key: const ValueKey('ssh-sheet-auto-write-node-toggle'),
                dense: true,
                contentPadding: const EdgeInsets.symmetric(horizontal: 4),
                value: _autoWriteNode,
                onChanged: (v) => setState(() => _autoWriteNode = v),
                title: Text(
                  t('部署完成后自动写入云电脑节点', 'Auto-save node to Cloud PC after deploy'),
                  style: theme.textTheme.bodySmall?.copyWith(fontWeight: FontWeight.w600),
                ),
                subtitle: Text(
                  t(
                    '默认自动配对；若防火墙拦截端口则先写入节点配置',
                    'Auto-pairs by default; saves config locally if firewall blocks the port',
                  ),
                  style: theme.textTheme.labelSmall?.copyWith(color: scheme.onSurfaceVariant, height: 1.3),
                ),
              ),
              const SizedBox(height: 6),
              Text(
                t(
                  'SSH 凭据仅在当前部署内存中使用，不会落盘或上传至任何第三方服务器。',
                  'SSH credentials stay strictly in memory for this deploy and are never persisted.',
                ),
                style: theme.textTheme.labelSmall?.copyWith(color: scheme.onSurfaceVariant, height: 1.35),
              ),
              const SizedBox(height: 14),
              SizedBox(
                width: double.infinity,
                child: FilledButton.icon(
                  key: const ValueKey('ssh-sheet-deploy-btn'),
                  onPressed: () {
                    final cfg = _buildValidatedConfig();
                    if (cfg != null) _startDeploy(cfg);
                  },
                  icon: const Icon(Icons.rocket_launch_rounded, size: 18),
                  label: Text(
                    t(
                      '一键部署 ${_agent.displayName} (:$_effectiveListenPort)',
                      'Deploy ${_agent.displayName} (:$_effectiveListenPort)',
                    ),
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                  ),
                ),
              ),
            ],
          ),
        ),
      ],
    );
  }

  Widget _buildProgressView(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final snap = _progress!;
    final isDone = snap.stage == WorkSshDeployStage.completed;
    final isFailed = snap.stage == WorkSshDeployStage.failed;
    final isCancelled = snap.stage == WorkSshDeployStage.cancelled;
    final pct = (snap.progress * 100).round().clamp(0, 100);
    final runAgent = _runAgent ?? _agent;
    final runPort = _runPort ?? _effectiveListenPort;
    final runHost = _runHost ?? normalizeWorkSshHost(_hostCtrl.text);
    final runSshPort = _runSshPort ?? (int.tryParse(_sshPortCtrl.text.trim()) ?? 22);
    final otherAgents = WorkDeployAgent.values.where((a) => a != runAgent).toList();

    final statusColor = isDone ? mew.success : (isFailed ? scheme.error : (isCancelled ? mew.warning : scheme.primary));

    final stages = workSshDeployStages();
    final currentRank = workSshDeployStageRank(snap.stage);

    return Column(
      mainAxisSize: MainAxisSize.min,
      children: [
        Padding(
          padding: const EdgeInsets.fromLTRB(20, 0, 12, 10),
          child: Row(
            children: [
              IconBadge(
                isDone ? Icons.check_circle_rounded : (isFailed ? Icons.error_outline_rounded : Icons.terminal_rounded),
                color: statusColor,
                size: 38,
              ),
              const SizedBox(width: 12),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(
                      isDone
                          ? t('${runAgent.displayName} 部署已完成', '${runAgent.displayName} Deployed')
                          : isFailed
                          ? t('自动部署失败', 'Deployment Failed')
                          : isCancelled
                          ? t('部署已取消', 'Deployment Cancelled')
                          : _cancelling
                          ? t('正在取消…', 'Cancelling…')
                          : t(
                              '正在部署 ${runAgent.displayName} (:$runPort)…',
                              'Deploying ${runAgent.displayName} (:$runPort)…',
                            ),
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: theme.textTheme.titleMedium?.copyWith(fontWeight: FontWeight.w700),
                    ),
                    Text(
                      '$runHost:$runSshPort · ${runAgent.systemdUnit}',
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: theme.textTheme.bodySmall?.copyWith(
                        fontFamily: 'monospace',
                        color: scheme.onSurfaceVariant,
                      ),
                    ),
                  ],
                ),
              ),
              Text(
                '$pct%',
                style: theme.textTheme.titleSmall?.copyWith(
                  color: statusColor,
                  fontWeight: FontWeight.w800,
                  fontFeatures: const [FontFeature.tabularFigures()],
                ),
              ),
              const SizedBox(width: 8),
            ],
          ),
        ),
        Padding(
          padding: const EdgeInsets.symmetric(horizontal: 20),
          child: ClipRRect(
            borderRadius: MewRadius.rPill,
            child: LinearProgressIndicator(
              value: _deploying && snap.progress <= 0.05 ? null : snap.progress,
              minHeight: 7,
              color: statusColor,
              backgroundColor: scheme.surfaceContainerHighest,
            ),
          ),
        ),
        const SizedBox(height: 10),
        Flexible(
          child: SingleChildScrollView(
            padding: const EdgeInsets.fromLTRB(20, 4, 20, 12),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                // 6-stage animated checklist
                Container(
                  padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 10),
                  decoration: BoxDecoration(
                    color: scheme.surfaceContainerLow,
                    borderRadius: MewRadius.rMd,
                    border: Border.all(color: mew.cardBorder, width: 0.85),
                  ),
                  child: Column(
                    children: [
                      for (var i = 0; i < stages.length; i++) ...[
                        if (i > 0) const SizedBox(height: 7),
                        WorkDeployStageRow(
                          label: t(stages[i].$2, stages[i].$3),
                          completed: isDone || currentRank > i,
                          active: !isDone && !isFailed && !isCancelled && currentRank == i,
                          failed: isFailed && currentRank == i,
                        ),
                      ],
                    ],
                  ),
                ),
                const SizedBox(height: 10),
                if (isDone && _pairedNode != null) ...[
                  Container(
                    padding: const EdgeInsets.all(12),
                    decoration: BoxDecoration(
                      color: (_savedUnbound ? mew.warning : mew.success).withValues(alpha: 0.12),
                      borderRadius: MewRadius.rMd,
                      border: Border.all(color: (_savedUnbound ? mew.warning : mew.success).withValues(alpha: 0.35)),
                    ),
                    child: Row(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        Icon(
                          _savedUnbound ? Icons.cloud_done_outlined : Icons.verified_rounded,
                          color: _savedUnbound ? mew.warning : mew.success,
                          size: 20,
                        ),
                        const SizedBox(width: 10),
                        Expanded(
                          child: Column(
                            crossAxisAlignment: CrossAxisAlignment.start,
                            children: [
                              Text(
                                _savedUnbound
                                    ? t(
                                        '已写入云电脑（待放行端口后连接）：「${_pairedNode!.name}」',
                                        'Saved to Cloud PC (open port to connect): "${_pairedNode!.name}"',
                                      )
                                    : t(
                                        '已自动写入云电脑并设为当前节点：「${_pairedNode!.name}」',
                                        'Saved to Cloud PC & activated "${_pairedNode!.name}"',
                                      ),
                                style: theme.textTheme.bodySmall?.copyWith(
                                  color: _savedUnbound ? mew.warning : mew.success,
                                  fontWeight: FontWeight.w700,
                                ),
                              ),
                              const SizedBox(height: 4),
                              Wrap(
                                spacing: 6,
                                runSpacing: 4,
                                crossAxisAlignment: WrapCrossAlignment.center,
                                children: [
                                  WorkDeployAgentBadge(agent: _pairedNode!.deployAgent, compact: true),
                                  Text(
                                    _pairedNode!.endpointLabel,
                                    style: theme.textTheme.labelSmall?.copyWith(
                                      fontFamily: 'monospace',
                                      color: scheme.onSurfaceVariant,
                                    ),
                                  ),
                                ],
                              ),
                            ],
                          ),
                        ),
                      ],
                    ),
                  ),
                  if (_pairWarning != null) ...[
                    const SizedBox(height: 8),
                    WorkDeployWarningBanner(
                      key: const ValueKey('ssh-deploy-pair-warning'),
                      message: _pairWarning!,
                      fixLabel: t('前往连接已有节点', 'Open Connect Node'),
                      onFix: () => Navigator.of(context).pushNamed('/work/pair'),
                    ),
                  ],
                  const SizedBox(height: 10),
                ] else if (isDone && _pendingPairUri != null) ...[
                  WorkOneClickWriteNodeCard(
                    buttonKey: const ValueKey('ssh-deploy-one-click-write-node-btn'),
                    pairUri: _pendingPairUri!,
                    fallbackAgent: runAgent,
                    fallbackHost: runHost,
                    fallbackPort: runPort,
                    fallbackName: _nodeNameCtrl.text.trim(),
                    writing: _writingNode,
                    onWrite: _handleOneClickWriteNode,
                  ),
                  if (_pairWarning != null) ...[
                    const SizedBox(height: 8),
                    WorkDeployWarningBanner(
                      key: const ValueKey('ssh-deploy-pair-warning'),
                      message: _pairWarning!,
                      fixLabel: t('前往连接已有节点', 'Open Connect Node'),
                      onFix: () => Navigator.of(context).pushNamed('/work/pair'),
                    ),
                  ],
                  const SizedBox(height: 10),
                ] else if (isDone && _pairWarning != null) ...[
                  WorkDeployWarningBanner(
                    key: const ValueKey('ssh-deploy-pair-warning'),
                    message: _pairWarning!,
                    fixLabel: t('前往连接已有节点', 'Open Connect Node'),
                    onFix: () => Navigator.of(context).pushNamed('/work/pair'),
                  ),
                  const SizedBox(height: 10),
                ],
                if (isFailed && snap.error != null && snap.error!.isNotEmpty) ...[
                  WorkDeployErrorBox(message: snap.error!),
                  const SizedBox(height: 10),
                ],
                // Live dark monospace terminal log
                WorkDarkTerminalBox(
                  title: t('实时安装日志', 'Live install output'),
                  lines: snap.logLines,
                  scrollController: _logScrollCtrl,
                  onCopy: _copyLogs,
                  height: 220,
                  emptyText: snap.statusText,
                ),
              ],
            ),
          ),
        ),
        const Divider(height: 1),
        Padding(
          padding: const EdgeInsets.fromLTRB(20, 10, 20, 14),
          child: _deploying
              ? SizedBox(
                  width: double.infinity,
                  child: OutlinedButton.icon(
                    key: const ValueKey('ssh-deploy-cancel-btn'),
                    onPressed: _cancelling ? null : _cancelDeploy,
                    icon: _cancelling
                        ? const SizedBox(width: 15, height: 15, child: CircularProgressIndicator(strokeWidth: 2))
                        : const Icon(Icons.stop_circle_outlined, size: 18),
                    label: Text(_cancelling ? t('正在取消…', 'Cancelling…') : t('取消部署', 'Cancel deploy')),
                  ),
                )
              : isDone
              ? Column(
                  mainAxisSize: MainAxisSize.min,
                  crossAxisAlignment: CrossAxisAlignment.stretch,
                  children: [
                    FilledButton.icon(
                      key: const ValueKey('ssh-deploy-done-btn'),
                      onPressed: () => Navigator.of(context).pop(_pairedNode),
                      icon: const Icon(Icons.check_rounded, size: 18),
                      label: Text(t('完成', 'Done')),
                    ),
                    for (var i = 0; i < otherAgents.length; i++) ...[
                      const SizedBox(height: 8),
                      OutlinedButton.icon(
                        key: i == 0
                            ? const ValueKey('ssh-deploy-continue-other-agent-btn')
                            : ValueKey('ssh-deploy-continue-agent-${otherAgents[i].wire}-btn'),
                        onPressed: () => _continueWithAgent(otherAgents[i]),
                        icon: Icon(
                          workDeployAgentIcon(otherAgents[i]),
                          size: 17,
                          color: workDeployAgentColor(context, otherAgents[i]),
                        ),
                        label: Text(
                          t(
                            '在此服务器继续部署 ${otherAgents[i].displayName} (:${otherAgents[i].defaultPort})',
                            'Also deploy ${otherAgents[i].displayName} (:${otherAgents[i].defaultPort}) here',
                          ),
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                        ),
                      ),
                    ],
                  ],
                )
              : Row(
                  children: [
                    Expanded(
                      child: OutlinedButton.icon(
                        onPressed: () => setState(() => _progress = null),
                        icon: const Icon(Icons.edit_outlined, size: 17),
                        label: Text(t('修改参数', 'Edit config')),
                      ),
                    ),
                    const SizedBox(width: 10),
                    Expanded(
                      child: FilledButton.icon(
                        onPressed: () {
                          final cfg = _buildValidatedConfig();
                          if (cfg != null) _startDeploy(cfg);
                        },
                        icon: const Icon(Icons.refresh_rounded, size: 18),
                        label: Text(t('重试部署', 'Retry')),
                      ),
                    ),
                  ],
                ),
        ),
      ],
    );
  }
}

/// Prominent one-click prompt card shown after deployment when auto-write was
/// turned off or did not run yet, summarizing the target node name, agent
/// badge, `host:port`, and TLS short fingerprint parsed from [pairUri].
class WorkOneClickWriteNodeCard extends StatelessWidget {
  const WorkOneClickWriteNodeCard({
    super.key,
    required this.buttonKey,
    required this.pairUri,
    required this.fallbackAgent,
    required this.fallbackHost,
    required this.fallbackPort,
    this.fallbackName = '',
    required this.writing,
    required this.onWrite,
  });

  final Key buttonKey;
  final String pairUri;
  final WorkDeployAgent fallbackAgent;
  final String fallbackHost;
  final int fallbackPort;
  final String fallbackName;
  final bool writing;
  final VoidCallback onWrite;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);

    WorkPairPayload? parsed;
    try {
      parsed = parsePairUri(pairUri);
    } catch (_) {
      parsed = null;
    }

    final agent = parsed != null ? WorkDeployAgent.fromEngineId(parsed.resolvedEngineId) : fallbackAgent;
    final host = (parsed != null && parsed.resolvedAddress.isNotEmpty) ? parsed.resolvedAddress : fallbackHost;
    final port = (parsed != null && parsed.resolvedPort > 0) ? parsed.resolvedPort : fallbackPort;
    final endpoint = host.isEmpty
        ? ':$port'
        : (host.contains(':') && !host.startsWith('[') ? '[$host]:$port' : '$host:$port');
    final displayName = fallbackName.isNotEmpty
        ? fallbackName
        : (parsed != null && parsed.nodeName.trim().isNotEmpty ? parsed.nodeName.trim() : agent.displayName);
    final fp = parsed?.shortFingerprint ?? '';

    return Container(
      padding: const EdgeInsets.all(14),
      decoration: BoxDecoration(
        color: scheme.primaryContainer.withValues(alpha: theme.brightness == Brightness.dark ? 0.34 : 0.50),
        borderRadius: MewRadius.rMd,
        border: Border.all(color: scheme.primary.withValues(alpha: 0.42)),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          Row(
            children: [
              IconBadge(Icons.cloud_upload_outlined, color: scheme.primary, size: 32),
              const SizedBox(width: 10),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(
                      t('部署已完成，是否写入云电脑节点？', 'Ready to add to Cloud PC'),
                      style: theme.textTheme.titleSmall?.copyWith(fontWeight: FontWeight.w700),
                    ),
                    Text(
                      displayName,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: theme.textTheme.bodySmall?.copyWith(color: scheme.onSurfaceVariant),
                    ),
                  ],
                ),
              ),
            ],
          ),
          const SizedBox(height: 10),
          Wrap(
            spacing: 6,
            runSpacing: 6,
            crossAxisAlignment: WrapCrossAlignment.center,
            children: [
              WorkDeployAgentBadge(agent: agent, compact: true),
              Container(
                padding: const EdgeInsets.symmetric(horizontal: 7, vertical: 2.5),
                decoration: BoxDecoration(
                  color: mew.codeSurface,
                  borderRadius: MewRadius.rSm,
                  border: Border.all(color: mew.subtleBorder, width: 0.8),
                ),
                child: Text(
                  endpoint,
                  style: theme.textTheme.labelSmall?.copyWith(
                    fontFamily: 'monospace',
                    fontFamilyFallback: const ['Menlo', 'Courier'],
                    fontWeight: FontWeight.w600,
                    color: scheme.onSurface,
                  ),
                ),
              ),
              if (fp.isNotEmpty)
                MewPillBadge(
                  label: t('TLS 指纹 $fp', 'TLS $fp'),
                  icon: Icons.verified_user_outlined,
                  color: mew.success,
                  compact: true,
                ),
            ],
          ),
          const SizedBox(height: 12),
          FilledButton.icon(
            key: buttonKey,
            onPressed: writing ? null : onWrite,
            icon: writing
                ? const SizedBox(width: 16, height: 16, child: CircularProgressIndicator(strokeWidth: 2))
                : const Icon(Icons.add_to_queue_rounded, size: 18),
            label: Text(writing ? t('正在写入云电脑…', 'Saving to Cloud PC…') : t('一键写入云电脑节点', 'Save Node to Cloud PC')),
          ),
        ],
      ),
    );
  }
}

/// Single stage row in the 6-stage SSH deployment progress checklist.
class WorkDeployStageRow extends StatelessWidget {
  const WorkDeployStageRow({
    super.key,
    required this.label,
    required this.completed,
    required this.active,
    required this.failed,
  });

  final String label;
  final bool completed;
  final bool active;
  final bool failed;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final color = completed
        ? mew.success
        : (failed ? scheme.error : (active ? scheme.primary : scheme.onSurfaceVariant.withValues(alpha: 0.55)));

    return Row(
      children: [
        SizedBox(
          width: 20,
          height: 20,
          child: completed
              ? Icon(Icons.check_circle_rounded, size: 18, color: color)
              : failed
              ? Icon(Icons.error_rounded, size: 18, color: color)
              : active
              ? Padding(
                  padding: const EdgeInsets.all(2),
                  child: CircularProgressIndicator(strokeWidth: 2, color: color),
                )
              : Icon(Icons.radio_button_unchecked_rounded, size: 17, color: color),
        ),
        const SizedBox(width: 10),
        Expanded(
          child: Text(
            label,
            maxLines: 1,
            overflow: TextOverflow.ellipsis,
            style: theme.textTheme.bodySmall?.copyWith(
              color: completed || active ? scheme.onSurface : scheme.onSurfaceVariant,
              fontWeight: active || completed ? FontWeight.w600 : FontWeight.w400,
            ),
          ),
        ),
      ],
    );
  }
}

/// Dark monospace streaming terminal console with copy action.
class WorkDarkTerminalBox extends StatelessWidget {
  const WorkDarkTerminalBox({
    super.key,
    required this.title,
    required this.lines,
    required this.onCopy,
    this.scrollController,
    this.height = 200,
    this.emptyText = '',
  });

  final String title;
  final List<String> lines;
  final VoidCallback onCopy;
  final ScrollController? scrollController;
  final double height;
  final String emptyText;

  @override
  Widget build(BuildContext context) {
    const bg = Color(0xFF141210);
    const headerBg = Color(0xFF1E1A17);
    const fg = Color(0xFFECE6DF);
    const mute = Color(0xFF9C9084);
    const accent = Color(0xFFE5B88E);

    return Container(
      decoration: BoxDecoration(
        color: bg,
        borderRadius: MewRadius.rMd,
        border: Border.all(color: Colors.white.withValues(alpha: 0.10)),
      ),
      clipBehavior: Clip.antiAlias,
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          Container(
            padding: const EdgeInsets.fromLTRB(12, 6, 6, 6),
            color: headerBg,
            child: Row(
              children: [
                Container(
                  width: 8,
                  height: 8,
                  decoration: const BoxDecoration(color: accent, shape: BoxShape.circle),
                ),
                const SizedBox(width: 8),
                Expanded(
                  child: Text(
                    title,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: const TextStyle(fontSize: 11.5, fontWeight: FontWeight.w600, color: mute),
                  ),
                ),
                IconButton(
                  tooltip: t('复制日志', 'Copy logs'),
                  visualDensity: VisualDensity.compact,
                  icon: const Icon(Icons.copy_rounded, size: 15, color: fg),
                  onPressed: lines.isEmpty ? null : onCopy,
                ),
              ],
            ),
          ),
          SizedBox(
            height: height,
            child: lines.isEmpty
                ? Padding(
                    padding: const EdgeInsets.all(12),
                    child: Text(
                      emptyText,
                      style: const TextStyle(
                        fontFamily: 'monospace',
                        fontFamilyFallback: ['Menlo', 'Courier'],
                        fontSize: 11.8,
                        color: mute,
                      ),
                    ),
                  )
                : ListView.builder(
                    controller: scrollController,
                    padding: const EdgeInsets.all(12),
                    itemCount: lines.length,
                    itemBuilder: (_, idx) {
                      final line = lines[idx];
                      final lower = line.toLowerCase();
                      final color = lower.contains('error') || lower.contains('fail') || lower.contains('[stderr]')
                          ? const Color(0xFFFFA39E)
                          : lower.contains('mewhub-install') || lower.contains('mewhub://pair')
                          ? accent
                          : fg;
                      return SelectableText(
                        line,
                        style: TextStyle(
                          fontFamily: 'monospace',
                          fontFamilyFallback: const ['Menlo', 'Courier'],
                          fontSize: 11.6,
                          height: 1.45,
                          color: color,
                        ),
                      );
                    },
                  ),
          ),
        ],
      ),
    );
  }
}

class _WorkSshMaintenanceSheet extends StatefulWidget {
  const _WorkSshMaintenanceSheet({required this.node, required this.agent, this.deployerFactory});

  final WorkNode node;
  final WorkDeployAgent agent;
  final WorkSshDeployer Function()? deployerFactory;

  @override
  State<_WorkSshMaintenanceSheet> createState() => _WorkSshMaintenanceSheetState();
}

class _WorkSshMaintenanceSheetState extends State<_WorkSshMaintenanceSheet> {
  late final TextEditingController _hostCtrl = TextEditingController(text: widget.node.address);
  final TextEditingController _portCtrl = TextEditingController(text: '22');
  final TextEditingController _userCtrl = TextEditingController(text: 'root');
  final TextEditingController _keyCtrl = TextEditingController();
  final TextEditingController _passphraseCtrl = TextEditingController();
  final TextEditingController _passwordCtrl = TextEditingController();

  WorkSshAuthMode _authMode = WorkSshAuthMode.password;
  bool _obscurePassword = true;
  bool _running = false;
  String? _activeLabel;
  List<String> _outputLines = const [];
  String? _error;

  @override
  void dispose() {
    _hostCtrl.dispose();
    _portCtrl.dispose();
    _userCtrl.dispose();
    _keyCtrl.dispose();
    _passphraseCtrl.dispose();
    _passwordCtrl.dispose();
    super.dispose();
  }

  Future<void> _importKey() async {
    final pem = await pickSshPrivateKeyPem(context);
    if (pem == null || !mounted) return;
    setState(() {
      _keyCtrl.text = pem;
      _error = null;
    });
    toast(context, t('已导入 SSH 私钥文件', 'Imported SSH private key'));
  }

  Future<void> _runAction(
    String label,
    String displayCommand,
    Future<String> Function(WorkSshDeployer deployer, WorkSshDeployConfig cfg) action,
  ) async {
    if (_running) return;
    final host = normalizeWorkSshHost(_hostCtrl.text);
    if (host.isEmpty) {
      setState(() => _error = t('请先填写服务器地址', 'Enter server host first'));
      return;
    }
    if (_authMode == WorkSshAuthMode.privateKey && _keyCtrl.text.trim().isEmpty) {
      setState(() => _error = t('请填写或导入 SSH 私钥', 'Paste or import SSH private key'));
      return;
    }
    if (_authMode == WorkSshAuthMode.password && _passwordCtrl.text.isEmpty) {
      setState(() => _error = t('请填写 SSH 登录密码', 'Enter SSH password'));
      return;
    }

    FocusManager.instance.primaryFocus?.unfocus();
    setState(() {
      _running = true;
      _activeLabel = label;
      _error = null;
      _outputLines = ['\$ $displayCommand', t('正在执行…', 'Executing…')];
    });

    final cfg = WorkSshDeployConfig(
      host: host,
      sshPort: int.tryParse(_portCtrl.text.trim()) ?? 22,
      username: _userCtrl.text.trim().isEmpty ? 'root' : _userCtrl.text.trim(),
      authMode: _authMode,
      password: _authMode == WorkSshAuthMode.password ? _passwordCtrl.text : '',
      privateKeyPem: _authMode == WorkSshAuthMode.privateKey ? _keyCtrl.text.trim() : '',
      passphrase: _authMode == WorkSshAuthMode.privateKey ? _passphraseCtrl.text : '',
      agent: widget.agent,
      listenPort: widget.node.port > 0 ? widget.node.port : widget.agent.defaultPort,
    );

    try {
      final deployer = widget.deployerFactory?.call() ?? WorkSshDeployer();
      final out = await action(deployer, cfg);
      if (!mounted) return;
      final cleaned = out.replaceAll(RegExp(r'\x1B\[[0-9;]*[A-Za-z]'), '');
      final lines = const LineSplitter().convert(cleaned).where((l) => l.trim().isNotEmpty).toList();
      setState(() {
        _outputLines = ['\$ $displayCommand', if (lines.isEmpty) t('(无输出)', '(no output)') else ...lines];
      });
    } catch (e) {
      if (!mounted) return;
      setState(() {
        _error = '$e';
        _outputLines = ['\$ $displayCommand', '[error] $e'];
      });
    } finally {
      if (mounted) setState(() => _running = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final media = MediaQuery.of(context);
    final agent = widget.agent;
    final agentColor = workDeployAgentColor(context, agent);

    final commands =
        <(String, IconData, String, String, Future<String> Function(WorkSshDeployer, WorkSshDeployConfig))>[
          (
            'status',
            Icons.info_outline_rounded,
            t('服务状态', 'Status'),
            WorkSshDeployer.buildStatusCommand(agent: agent),
            (deployer, cfg) => deployer.fetchStatus(cfg, agent: agent),
          ),
          (
            'doctor',
            Icons.health_and_safety_outlined,
            t('环境诊断', 'Doctor'),
            WorkSshDeployer.buildDoctorCommand(agent: agent),
            (deployer, cfg) => deployer.runDoctor(cfg, agent: agent),
          ),
          (
            'logs',
            Icons.article_outlined,
            t('最近日志', 'Logs (60)'),
            WorkSshDeployer.buildLogsCommand(agent: agent, lines: 60),
            (deployer, cfg) => deployer.fetchLogs(cfg, agent: agent, lines: 60),
          ),
          (
            'restart',
            Icons.restart_alt_rounded,
            t('重启服务', 'Restart'),
            WorkSshDeployer.buildRestartCommand(agent: agent),
            (deployer, cfg) => deployer.restartService(cfg, agent: agent),
          ),
        ];

    return ConstrainedBox(
      constraints: BoxConstraints(maxHeight: media.size.height * 0.88),
      child: Padding(
        padding: EdgeInsets.only(bottom: media.viewInsets.bottom),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            Padding(
              padding: const EdgeInsets.fromLTRB(20, 0, 12, 10),
              child: Row(
                children: [
                  IconBadge(Icons.terminal_rounded, color: agentColor, size: 38),
                  const SizedBox(width: 12),
                  Expanded(
                    child: Column(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        Text(
                          t('SSH 远程维护 · ${widget.node.name}', 'SSH Maintenance · ${widget.node.name}'),
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: theme.textTheme.titleMedium?.copyWith(fontWeight: FontWeight.w700),
                        ),
                        const SizedBox(height: 2),
                        Text(
                          '${agent.displayName} · ${agent.systemdUnit}',
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: theme.textTheme.labelSmall?.copyWith(
                            fontFamily: 'monospace',
                            color: scheme.onSurfaceVariant,
                          ),
                        ),
                        Text(
                          t('凭据仅驻留内存，不写入磁盘', 'Credentials stay in memory only'),
                          style: theme.textTheme.bodySmall?.copyWith(color: scheme.onSurfaceVariant),
                        ),
                      ],
                    ),
                  ),
                  IconButton(icon: const Icon(Icons.close_rounded), onPressed: () => Navigator.of(context).pop()),
                ],
              ),
            ),
            const Divider(height: 1),
            Flexible(
              child: ListView(
                padding: const EdgeInsets.fromLTRB(20, 14, 20, 20),
                children: [
                  Row(
                    children: [
                      Expanded(
                        flex: 5,
                        child: TextField(
                          controller: _hostCtrl,
                          enabled: !_running,
                          autocorrect: false,
                          decoration: InputDecoration(isDense: true, labelText: t('主机', 'Host')),
                        ),
                      ),
                      const SizedBox(width: 8),
                      Expanded(
                        flex: 2,
                        child: TextField(
                          controller: _portCtrl,
                          enabled: !_running,
                          keyboardType: TextInputType.number,
                          inputFormatters: [FilteringTextInputFormatter.digitsOnly],
                          decoration: InputDecoration(isDense: true, labelText: t('端口', 'Port')),
                        ),
                      ),
                      const SizedBox(width: 8),
                      Expanded(
                        flex: 3,
                        child: TextField(
                          controller: _userCtrl,
                          enabled: !_running,
                          autocorrect: false,
                          decoration: InputDecoration(isDense: true, labelText: t('用户', 'User')),
                        ),
                      ),
                    ],
                  ),
                  const SizedBox(height: 10),
                  SizedBox(
                    width: double.infinity,
                    child: SegmentedButton<WorkSshAuthMode>(
                      showSelectedIcon: false,
                      segments: [
                        ButtonSegment(value: WorkSshAuthMode.password, label: Text(t('密码', 'Password'))),
                        ButtonSegment(value: WorkSshAuthMode.privateKey, label: Text(t('SSH 私钥', 'SSH Key'))),
                      ],
                      selected: {_authMode},
                      onSelectionChanged: _running ? null : (sel) => setState(() => _authMode = sel.first),
                    ),
                  ),
                  const SizedBox(height: 10),
                  if (_authMode == WorkSshAuthMode.privateKey) ...[
                    TextField(
                      controller: _keyCtrl,
                      enabled: !_running,
                      maxLines: 3,
                      minLines: 2,
                      autocorrect: false,
                      style: const TextStyle(fontFamily: 'monospace', fontSize: 12),
                      decoration: InputDecoration(
                        isDense: true,
                        labelText: t('私钥（PEM）', 'Private Key (PEM)'),
                        hintText: '-----BEGIN OPENSSH PRIVATE KEY-----',
                        suffixIcon: IconButton(
                          tooltip: t('从文件导入密钥', 'Import key file'),
                          icon: const Icon(Icons.upload_file_rounded, size: 19),
                          onPressed: _running ? null : _importKey,
                        ),
                      ),
                    ),
                    const SizedBox(height: 8),
                    TextField(
                      controller: _passphraseCtrl,
                      enabled: !_running,
                      obscureText: true,
                      autocorrect: false,
                      decoration: InputDecoration(isDense: true, labelText: t('口令（可选）', 'Passphrase (optional)')),
                    ),
                  ] else
                    TextField(
                      controller: _passwordCtrl,
                      enabled: !_running,
                      obscureText: _obscurePassword,
                      autocorrect: false,
                      decoration: InputDecoration(
                        isDense: true,
                        labelText: t('SSH 密码', 'SSH Password'),
                        suffixIcon: IconButton(
                          icon: Icon(_obscurePassword ? Icons.visibility_outlined : Icons.visibility_off_outlined),
                          onPressed: () => setState(() => _obscurePassword = !_obscurePassword),
                        ),
                      ),
                    ),
                  const SizedBox(height: 12),
                  Wrap(
                    spacing: 8,
                    runSpacing: 8,
                    children: [
                      for (final item in commands)
                        FilledButton.tonalIcon(
                          key: ValueKey('ssh-maint-${item.$1}-btn'),
                          onPressed: _running ? null : () => _runAction(item.$3, item.$4, item.$5),
                          icon: _running && _activeLabel == item.$3
                              ? const SizedBox(width: 14, height: 14, child: CircularProgressIndicator(strokeWidth: 2))
                              : Icon(item.$2, size: 16),
                          label: Text(item.$3),
                        ),
                    ],
                  ),
                  if (_error != null) ...[const SizedBox(height: 8), WorkDeployErrorBox(message: _error!)],
                  const SizedBox(height: 12),
                  WorkDarkTerminalBox(
                    title: _activeLabel ?? t('维护输出终端', 'Maintenance output'),
                    lines: _outputLines,
                    height: 220,
                    emptyText: t('点击上方任意维护按钮即可执行远端命令。', 'Tap a maintenance action above to run remotely.'),
                    onCopy: () => unawaited(copyText(context, _outputLines.join('\n'))),
                  ),
                ],
              ),
            ),
          ],
        ),
      ),
    );
  }
}
