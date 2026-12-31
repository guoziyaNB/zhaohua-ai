import 'dart:async';

import 'package:flutter/material.dart';
import 'package:provider/provider.dart';

import '../../ai/provider_config.dart';
import '../../core/i18n.dart';
import '../../data/settings.dart';
import '../../state/settings_store.dart';
import '../../work/work.dart';
import '../theme.dart';
import '../widgets/common.dart';
import '../widgets/motion.dart';
import '../widgets/provider_logo.dart';
import 'work_install_guide_card.dart';
import 'work_node_detail_page.dart';
import 'work_nodes_page.dart';

/// Cross-node synchronization overview showing which local providers are
/// authorized per server, surfacing multi-device secret conflicts, and offering
/// one-tap global key revocation and sync-all actions.
class WorkSyncOverviewPage extends StatefulWidget {
  const WorkSyncOverviewPage({super.key});

  @override
  State<WorkSyncOverviewPage> createState() => _WorkSyncOverviewPageState();
}

class _WorkSyncOverviewPageState extends State<WorkSyncOverviewPage> {
  final Set<String> _autoFetchedNodeIds = {};
  final Set<String> _refreshingNodeIds = {};
  final Set<String> _syncingNodeIds = {};

  bool _isOnlineConnection(WorkConnectionState state) =>
      state == WorkConnectionState.connected || state == WorkConnectionState.degradedSse;

  void _maybeAutoFetchSyncStatuses(WorkAppState work, List<WorkNode> nodes) {
    final onlineIds = <String>{
      for (final node in nodes)
        if (_isOnlineConnection(work.connectionStateFor(node.id))) node.id,
    };
    _autoFetchedNodeIds.removeWhere((id) => !onlineIds.contains(id));
    final toFetch = onlineIds.where((id) => !_autoFetchedNodeIds.contains(id)).toList();
    if (toFetch.isEmpty) return;
    _autoFetchedNodeIds.addAll(toFetch);
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted) return;
      for (final nodeId in toFetch) {
        unawaited(_refreshSyncStatus(work, nodeId));
      }
    });
  }

  Future<void> _refreshSyncStatus(WorkAppState work, String nodeId) async {
    if (_refreshingNodeIds.contains(nodeId)) return;
    setState(() => _refreshingNodeIds.add(nodeId));
    try {
      await work.fetchSyncStatus(nodeId);
    } finally {
      if (mounted) {
        setState(() => _refreshingNodeIds.remove(nodeId));
      }
    }
  }

  Future<void> _syncNodesForProvider(BuildContext context, WorkAppState work, List<WorkNode> targets) async {
    final pending = targets.where((n) => !_syncingNodeIds.contains(n.id)).toList();
    if (pending.isEmpty) return;
    setState(() => _syncingNodeIds.addAll(pending.map((n) => n.id)));
    var ok = 0;
    var failed = 0;
    try {
      for (final node in pending) {
        try {
          await work.syncNodeNow(node.id, fullSnapshot: true);
          ok++;
          try {
            await work.fetchSyncStatus(node.id);
          } catch (_) {}
        } catch (_) {
          failed++;
        }
      }
    } finally {
      if (mounted) {
        setState(() => _syncingNodeIds.removeAll(pending.map((n) => n.id)));
      }
    }
    if (!context.mounted) return;
    toast(
      context,
      failed == 0
          ? t('已同步最新模型与配置至 $ok 台节点', 'Synced models & config to $ok node(s)')
          : t('同步完成：$ok 台成功，$failed 台失败', 'Synced $ok node(s), $failed failed'),
      error: failed > 0,
    );
  }

  Future<void> _syncAllNodes(BuildContext context, WorkAppState work) async {
    if (work.nodes.isEmpty) return;
    toast(context, t('正在向全部 ${work.nodes.length} 台节点加密同步…', 'Encrypting & syncing ${work.nodes.length} node(s)…'));
    var ok = 0;
    var failed = 0;
    var hasReport = false;
    var keysAdded = 0;
    var keysDeduplicated = 0;
    var preservedOthers = 0;
    var keysTotal = 0;
    var localDupRemoved = 0;
    for (final node in work.nodes) {
      try {
        final res = await work.syncNodeNow(node.id, fullSnapshot: true);
        ok++;
        try {
          await work.fetchSyncStatus(node.id);
        } catch (_) {}
        localDupRemoved += res.localDuplicateKeysRemoved;
        final report = res.mergeReport;
        if (report != null && report.hasData) {
          hasReport = true;
          keysAdded += report.keysAdded;
          keysDeduplicated += report.keysDeduplicated;
          preservedOthers += report.providersPreservedOtherDevices;
          keysTotal += report.keysTotal;
        }
      } catch (_) {
        failed++;
      }
    }
    if (!context.mounted) return;
    final aggregate = hasReport
        ? WorkSyncMergeReport(
            keysAdded: keysAdded,
            keysDeduplicated: keysDeduplicated,
            providersPreservedOtherDevices: preservedOthers,
            keysTotal: keysTotal,
          )
        : null;
    final mergeDetails = formatWorkSyncMergeSummary(aggregate, localDuplicatesRemoved: localDupRemoved);
    final baseMsg = failed == 0
        ? t('全部 $ok 台节点加密同步完成', 'All $ok node(s) synced')
        : t('同步完成：$ok 台成功，$failed 台失败', 'Synced $ok node(s), $failed failed');
    toast(context, mergeDetails.isEmpty ? baseMsg : '$baseMsg\n$mergeDetails', error: failed > 0);
  }

  Future<void> _revokeProviderGlobally(
    BuildContext context,
    WorkAppState work,
    SettingsStore store,
    ProviderConfig provider,
  ) async {
    final confirmed = await confirm(
      context,
      t('全网吊销「${provider.name}」密钥？', 'Revoke "${provider.name}" globally?'),
      message: t(
        '将向所有已授权节点发送密钥吊销指令，并从所有节点的同步白名单中取消勾选。本地聊天配置不受影响。',
        'Revokes this provider secret across every authorized remote node and unchecks it from all allowlists. Local chat config is kept.',
      ),
      ok: t('全网吊销', 'Revoke globally'),
      destructive: true,
    );
    if (!confirmed || !context.mounted) return;

    try {
      final results = await work.revokeProviderGlobally(provider.id);
      store.update((s) {
        final nextMap = <String, List<String>>{};
        for (final entry in s.work.syncedProvidersByNode.entries) {
          nextMap[entry.key] = entry.value.where((id) => id != provider.id).toList();
        }
        return s.copyWith(work: s.work.copyWith(syncedProvidersByNode: nextMap));
      });
      if (!context.mounted) return;
      final errors = results.values.where((v) => v != null).length;
      toast(
        context,
        errors == 0
            ? t('已在全网吊销「${provider.name}」密钥', 'Revoked "${provider.name}" on all nodes')
            : t('已完成吊销，但有 $errors 台节点当前离线未确认', 'Revoked ($errors node(s) unreachable)'),
        error: errors > 0,
      );
    } catch (e) {
      if (context.mounted) toast(context, t('吊销失败：$e', 'Revoke failed: $e'), error: true);
    }
  }

  void _toggleProviderOnNode(SettingsStore store, String nodeId, String providerId, bool enabled) {
    store.update((s) {
      final map = Map<String, List<String>>.from(s.work.syncedProvidersByNode);
      final list = List<String>.from(map[nodeId] ?? const <String>[]);
      if (enabled) {
        if (!list.contains(providerId)) list.add(providerId);
      } else {
        list.remove(providerId);
      }
      map[nodeId] = list;
      return s.copyWith(work: s.work.copyWith(syncedProvidersByNode: map));
    });
  }

  Future<void> _resolveConflict(
    BuildContext context,
    WorkAppState work,
    WorkNode node,
    WorkSyncConflict conflict,
    String resolution,
  ) async {
    try {
      await work.resolveSyncConflict(node.id, conflict.entityId, resolution);
      if (context.mounted) {
        toast(context, t('已解决「${node.name}」上的密钥冲突', 'Conflict resolved on ${node.name}'));
      }
    } catch (e) {
      if (context.mounted) {
        toast(context, t('解决冲突失败：$e', 'Failed to resolve conflict: $e'), error: true);
      }
    }
  }

  @override
  Widget build(BuildContext context) {
    final store = context.watch<SettingsStore>();
    final settings = store.value;
    final work = maybeWatchWorkState(context);
    final nodes = work?.nodes ?? const <WorkNode>[];
    if (work != null && nodes.isNotEmpty) {
      _maybeAutoFetchSyncStatuses(work, nodes);
    }
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);

    final allConflicts = <({WorkNode node, WorkSyncConflict conflict})>[
      if (work != null)
        for (final node in nodes)
          for (final conflict in work.conflictsFor(node.id)) (node: node, conflict: conflict),
    ];

    return Scaffold(
      appBar: AppBar(
        title: Text(t('密钥与配置同步', 'Secrets & config sync')),
        actions: [
          if (work != null && nodes.isNotEmpty)
            Padding(
              padding: const EdgeInsets.only(right: 8),
              child: FilledButton.tonalIcon(
                key: const ValueKey('sync-overview-sync-all-btn'),
                style: FilledButton.styleFrom(visualDensity: VisualDensity.compact, shape: const StadiumBorder()),
                onPressed: () => _syncAllNodes(context, work),
                icon: const Icon(Icons.sync_rounded, size: 17),
                label: Text(t('全部同步', 'Sync all')),
              ),
            ),
        ],
      ),
      body: nodes.isEmpty
          ? ListView(
              padding: const EdgeInsets.only(bottom: 44),
              children: [
                _buildGithubSyncGroup(context, settings.work, scheme, mew),
                EmptyState(
                  icon: Icons.vpn_key_outlined,
                  title: t('暂无已连接的远端工作节点', 'No remote work nodes yet'),
                  subtitle: t(
                    '连接至少一台公网服务器后，即可在此统一管理跨节点密钥同步、冲突解决与一键吊销。',
                    'Connect a server to manage cross-node secret sync, conflicts, and global revocation.',
                  ),
                  action: FilledButton.icon(
                    key: const ValueKey('sync-overview-connect-btn'),
                    onPressed: () =>
                        Navigator.of(context).push(MewPageRoute<void>(builder: (_) => const WorkNodeConnectPage())),
                    icon: const Icon(Icons.add_link_rounded),
                    label: Text(t('添加工作节点', 'Add work node')),
                  ),
                ),
              ],
            )
          : ListView(
              padding: const EdgeInsets.only(bottom: 44),
              children: [
                _buildGithubSyncGroup(context, settings.work, scheme, mew),
                if (allConflicts.isNotEmpty)
                  SettingsGroup(
                    index: 0,
                    title: t('待解决的多设备密钥冲突', 'Pending multi-device secret conflicts'),
                    children: [
                      for (final item in allConflicts)
                        Padding(
                          padding: const EdgeInsets.fromLTRB(16, 12, 16, 12),
                          child: Column(
                            crossAxisAlignment: CrossAxisAlignment.start,
                            children: [
                              Row(
                                children: [
                                  IconBadge(Icons.sync_problem_rounded, color: mew.warning, size: 32, iconSize: 17),
                                  const SizedBox(width: 10),
                                  Expanded(
                                    child: Text(
                                      '${item.node.name} · ${item.conflict.entityId}',
                                      style: theme.textTheme.titleSmall?.copyWith(fontWeight: FontWeight.w700),
                                    ),
                                  ),
                                ],
                              ),
                              const SizedBox(height: 6),
                              Text(
                                t(
                                  '现有：${item.conflict.existingMask}（${item.conflict.existingDevice}）\n新推送：${item.conflict.incomingMask}（${item.conflict.incomingDevice}）',
                                  'Existing: ${item.conflict.existingMask} (${item.conflict.existingDevice})\nIncoming: ${item.conflict.incomingMask} (${item.conflict.incomingDevice})',
                                ),
                                style: theme.textTheme.bodySmall?.copyWith(
                                  color: scheme.onSurfaceVariant,
                                  height: 1.45,
                                ),
                              ),
                              if (item.conflict.sharedKeyCount > 0 || item.conflict.newKeyCount > 0) ...[
                                const SizedBox(height: 6),
                                MewPillBadge(
                                  label: t(
                                    '重叠 ${item.conflict.sharedKeyCount} 个 · 新增 ${item.conflict.newKeyCount} 个',
                                    'Shared ${item.conflict.sharedKeyCount} · New ${item.conflict.newKeyCount}',
                                  ),
                                  icon: Icons.merge_type_rounded,
                                  color: scheme.primary,
                                  compact: true,
                                ),
                              ],
                              const SizedBox(height: 10),
                              Wrap(
                                spacing: 8,
                                runSpacing: 8,
                                children: [
                                  FilledButton.icon(
                                    key: ValueKey('overview-merge-${item.node.id}-${item.conflict.entityId}'),
                                    onPressed: () =>
                                        _resolveConflict(context, work!, item.node, item.conflict, 'merge'),
                                    icon: const Icon(Icons.merge_type_rounded, size: 17),
                                    label: Text(t('合并去重', 'Merge & dedup')),
                                  ),
                                  OutlinedButton(
                                    key: ValueKey('overview-keep-existing-${item.node.id}-${item.conflict.entityId}'),
                                    onPressed: () =>
                                        _resolveConflict(context, work!, item.node, item.conflict, 'keep_existing'),
                                    child: Text(t('保留现有', 'Keep existing')),
                                  ),
                                  FilledButton.tonal(
                                    key: ValueKey('overview-keep-incoming-${item.node.id}-${item.conflict.entityId}'),
                                    onPressed: () =>
                                        _resolveConflict(context, work!, item.node, item.conflict, 'keep_incoming'),
                                    child: Text(t('采用新推送', 'Use incoming')),
                                  ),
                                  TextButton(
                                    key: ValueKey('overview-delete-${item.node.id}-${item.conflict.entityId}'),
                                    style: TextButton.styleFrom(foregroundColor: scheme.error),
                                    onPressed: () =>
                                        _resolveConflict(context, work!, item.node, item.conflict, 'delete'),
                                    child: Text(t('删除', 'Delete')),
                                  ),
                                ],
                              ),
                            ],
                          ),
                        ),
                    ],
                  ),

                if (work != null)
                  for (final node in nodes)
                    Padding(
                      padding: const EdgeInsets.fromLTRB(16, 10, 16, 2),
                      child: WorkSyncDedupCard(
                        key: ValueKey('work-sync-dedup-card-${node.id}'),
                        node: node,
                        status: work.syncStatusFor(node.id),
                        overlap: work.cloudKeyOverlapFor(node.id),
                        loading: _refreshingNodeIds.contains(node.id),
                        showNodeTitle: nodes.length > 1,
                        onRefresh: () => unawaited(_refreshSyncStatus(work, node.id)),
                      ),
                    ),

                SettingsGroup(
                  index: 1,
                  title: t('供应商跨节点同步矩阵', 'Provider sync matrix'),
                  footer: t(
                    '点击下方节点标签即可开启/关闭同步；所有凭据均在手机端加密后经 E2EE 信封传输，变更 500ms 后自动防抖推送。',
                    'Tap node chips to toggle sync. Secrets travel inside E2EE envelopes and sync automatically after edits.',
                  ),
                  children: [
                    for (final provider in settings.providers)
                      _ProviderSyncRow(
                        provider: provider,
                        nodes: nodes,
                        work: work!,
                        syncedNodeIds: {
                          for (final node in nodes)
                            if (settings.work.syncedProvidersFor(node.id).contains(provider.id)) node.id,
                        },
                        syncingNodeIds: _syncingNodeIds,
                        onSyncNodes: (targets) => unawaited(_syncNodesForProvider(context, work, targets)),
                        onToggleNode: (nodeId, enabled) => _toggleProviderOnNode(store, nodeId, provider.id, enabled),
                        onRevokeGlobally: () => _revokeProviderGlobally(context, work, store, provider),
                      ),
                  ],
                ),

                SettingsGroup(
                  index: 2,
                  title: t('按节点同步摘要', 'Per-node sync summary'),
                  children: [
                    for (final node in nodes)
                      ListTile(
                        leading: IconBadge(
                          Icons.dns_outlined,
                          color: (work!.connectionStateFor(node.id) == WorkConnectionState.connected || node.online)
                              ? mew.success
                              : scheme.onSurfaceVariant,
                        ),
                        title: Text(node.name, maxLines: 1, overflow: TextOverflow.ellipsis),
                        subtitle: Text(
                          t(
                            '${settings.work.syncedProvidersFor(node.id).length} 供应商 · '
                                '${settings.work.syncedMcpFor(node.id).length} MCP · '
                                '${settings.work.syncSearchFor(node.id) ? '搜索✓' : '搜索-'} · '
                                '${settings.work.syncPromptsFor(node.id) ? '技能✓' : '技能-'}',
                            '${settings.work.syncedProvidersFor(node.id).length} providers · '
                                '${settings.work.syncedMcpFor(node.id).length} MCP · '
                                '${settings.work.syncSearchFor(node.id) ? 'Search✓' : 'Search-'} · '
                                '${settings.work.syncPromptsFor(node.id) ? 'Skills✓' : 'Skills-'}',
                          ),
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                        ),
                        trailing: const Icon(Icons.chevron_right_rounded),
                        onTap: () =>
                            Navigator.of(context)
                                .push(MewPageRoute<void>(builder: (_) => WorkNodeDetailPage(nodeId: node.id))),
                      ),
                  ],
                ),
              ],
            ),
    );
  }

  Widget _buildGithubSyncGroup(
    BuildContext context,
    WorkPreferences workPrefs,
    ColorScheme scheme,
    MewThemeColors mew,
  ) {
    final ghUser = workPrefs.githubUsername.trim();
    final connected = ghUser.isNotEmpty;
    final syncOn = workPrefs.syncGithubTokenToNodes;
    return SettingsGroup(
      index: 0,
      title: t('GitHub 凭据同步', 'GitHub credential sync'),
      children: [
        ListTile(
          key: const ValueKey('sync-overview-github-tile'),
          leading: IconBadge(Icons.code_rounded, color: connected ? mew.success : scheme.primary),
          title: Text(t('GitHub PAT 与仓库权限', 'GitHub PAT & repo access')),
          subtitle: Text(
            connected
                ? t(
                    '@$ghUser · ${syncOn ? '端到端加密同步已开启' : '仅本地保存'} · ${workPrefs.githubDefaultCloneDir}',
                    '@$ghUser · ${syncOn ? 'E2EE sync enabled' : 'Local only'} · ${workPrefs.githubDefaultCloneDir}',
                  )
                : t('尚未连接 GitHub，点击配置 PAT', 'Not connected — tap to configure PAT'),
            maxLines: 1,
            overflow: TextOverflow.ellipsis,
          ),
          trailing: Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              MewPillBadge(
                label: connected ? (syncOn ? t('同步中', 'Synced') : t('仅本地', 'Local')) : t('未配置', 'Unset'),
                color: connected ? (syncOn ? mew.success : scheme.onSurfaceVariant) : scheme.onSurfaceVariant,
                dot: connected && syncOn,
                compact: true,
              ),
              const SizedBox(width: 4),
              const Icon(Icons.chevron_right_rounded),
            ],
          ),
          onTap: () => Navigator.of(context).pushNamed('/work/github'),
        ),
      ],
    );
  }
}

class _ProviderSyncRow extends StatelessWidget {
  const _ProviderSyncRow({
    required this.provider,
    required this.nodes,
    required this.work,
    required this.syncedNodeIds,
    required this.syncingNodeIds,
    required this.onSyncNodes,
    required this.onToggleNode,
    required this.onRevokeGlobally,
  });

  final ProviderConfig provider;
  final List<WorkNode> nodes;
  final WorkAppState work;
  final Set<String> syncedNodeIds;
  final Set<String> syncingNodeIds;
  final void Function(List<WorkNode> targets) onSyncNodes;
  final void Function(String nodeId, bool enabled) onToggleNode;
  final VoidCallback onRevokeGlobally;

  WorkVaultProviderInventory? _remoteForNode(String nodeId) {
    final status = work.syncStatusFor(nodeId);
    if (status == null) return null;
    for (final inv in status.providers) {
      if (inv.id == provider.id || inv.aliasIds.contains(provider.id)) return inv;
    }
    return null;
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    final modifiedNodes = <WorkNode>[
      for (final node in nodes)
        if (syncedNodeIds.contains(node.id) &&
            hasProviderModelSyncChanges(local: provider, remote: _remoteForNode(node.id)))
          node,
    ];
    final hasModelsModified = modifiedNodes.isNotEmpty;
    final isSyncingModified = modifiedNodes.any((n) => syncingNodeIds.contains(n.id));

    return Padding(
      padding: const EdgeInsets.fromLTRB(16, 12, 16, 12),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            children: [
              ProviderLogo(provider: provider, size: 32, showStatusDot: true),
              const SizedBox(width: 10),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(
                      provider.name,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: theme.textTheme.titleSmall?.copyWith(fontWeight: FontWeight.w700),
                    ),
                    Text(
                      provider.keys.isNotEmpty
                          ? t(
                              '${provider.keys.length} 个 Key · 已同步 ${syncedNodeIds.length}/${nodes.length} 节点',
                              '${provider.keys.length} key(s) · synced to ${syncedNodeIds.length}/${nodes.length}',
                            )
                          : t('本地尚未填写 API Key', 'No local API key configured'),
                      style: theme.textTheme.labelSmall?.copyWith(color: scheme.onSurfaceVariant),
                    ),
                  ],
                ),
              ),
              if (syncedNodeIds.isNotEmpty)
                TextButton.icon(
                  key: ValueKey('sync-overview-revoke-${provider.id}'),
                  style: TextButton.styleFrom(
                    foregroundColor: scheme.error,
                    visualDensity: VisualDensity.compact,
                    padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 6),
                  ),
                  onPressed: onRevokeGlobally,
                  icon: const Icon(Icons.gpp_bad_outlined, size: 16),
                  label: Text(t('全网吊销', 'Revoke')),
                ),
            ],
          ),
          if (hasModelsModified) ...[
            const SizedBox(height: 8),
            Wrap(
              spacing: 8,
              runSpacing: 6,
              crossAxisAlignment: WrapCrossAlignment.center,
              children: [
                MewPillBadge(
                  key: ValueKey('sync-overview-models-modified-${provider.id}'),
                  label: t('模型已修改', 'Models modified'),
                  icon: Icons.edit_note_rounded,
                  color: mew.warning,
                  compact: true,
                ),
                MewPressScale(
                  enabled: !isSyncingModified,
                  scale: 0.94,
                  onTap: () => onSyncNodes(modifiedNodes),
                  child: Container(
                    key: ValueKey('sync-overview-sync-models-${provider.id}'),
                    padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 5),
                    decoration: BoxDecoration(
                      color: mew.warning.withValues(alpha: dark ? 0.22 : 0.14),
                      borderRadius: MewRadius.rPill,
                      border: Border.all(color: mew.warning.withValues(alpha: dark ? 0.55 : 0.42), width: 0.85),
                    ),
                    child: Row(
                      mainAxisSize: MainAxisSize.min,
                      children: [
                        if (isSyncingModified)
                          SizedBox(
                            width: 12,
                            height: 12,
                            child: CircularProgressIndicator(strokeWidth: 1.8, color: mew.warning),
                          )
                        else
                          Icon(Icons.cloud_upload_rounded, size: 13.5, color: mew.warning),
                        const SizedBox(width: 5),
                        Text(
                          isSyncingModified ? t('同步中…', 'Syncing…') : t('一键同步云端', 'Sync to cloud'),
                          style: theme.textTheme.labelSmall?.copyWith(
                            color: dark ? const Color(0xFFF3C382) : mew.warning,
                            fontWeight: FontWeight.w700,
                            fontSize: 11.2,
                          ),
                        ),
                      ],
                    ),
                  ),
                ),
              ],
            ),
          ],
          const SizedBox(height: 8),
          Wrap(
            spacing: 8,
            runSpacing: 6,
            children: [
              for (final node in nodes)
                FilterChip(
                  key: ValueKey('sync-matrix-chip-${provider.id}-${node.id}'),
                  selected: syncedNodeIds.contains(node.id),
                  visualDensity: VisualDensity.compact,
                  avatar: Container(
                    width: 8,
                    height: 8,
                    decoration: BoxDecoration(
                      shape: BoxShape.circle,
                      color: (work.connectionStateFor(node.id) == WorkConnectionState.connected || node.online)
                          ? mew.success
                          : scheme.onSurfaceVariant.withValues(alpha: 0.45),
                    ),
                  ),
                  label: Text(node.name, maxLines: 1, overflow: TextOverflow.ellipsis),
                  onSelected: (selected) => onToggleNode(node.id, selected),
                ),
            ],
          ),
        ],
      ),
    );
  }
}
