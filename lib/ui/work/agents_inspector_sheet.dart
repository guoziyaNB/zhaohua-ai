import 'dart:async';

import 'package:flutter/material.dart';
import 'package:provider/provider.dart';

import '../../core/i18n.dart';
import '../../state/settings_store.dart';
import '../../work/work.dart';
import '../theme.dart';
import '../widgets/code_block.dart';
import '../widgets/common.dart';
import '../widgets/mew_dropdown.dart';
import '../widgets/motion.dart';
import 'work_composer.dart';
import 'work_subagent_view.dart';
import 'work_tool_cards.dart';

/// Opens the multi-agent collaboration inspector sheet for the active session.
Future<void> showAgentsInspectorSheet(
  BuildContext context, {
  required WorkAppState work,
  required WorkSessionController? controller,
}) {
  FocusManager.instance.primaryFocus?.unfocus();
  return showModalBottomSheet<void>(
    context: context,
    isScrollControlled: true,
    useSafeArea: true,
    showDragHandle: true,
    builder: (sheetCtx) => _AgentsInspectorSheet(work: work, controller: controller),
  );
}

class _AgentsInspectorSheet extends StatefulWidget {
  const _AgentsInspectorSheet({required this.work, required this.controller});

  final WorkAppState work;
  final WorkSessionController? controller;

  @override
  State<_AgentsInspectorSheet> createState() => _AgentsInspectorSheetState();
}

class _AgentsInspectorSheetState extends State<_AgentsInspectorSheet> {
  final _nameCtrl = TextEditingController();
  final _promptCtrl = TextEditingController();
  String _spawnRole = 'coder';
  WorkReasoningEffort _spawnEffort = WorkReasoningEffort.high;
  bool _showSpawnForm = false;
  bool _spawning = false;
  bool _refreshing = false;
  final Set<String> _cancellingIds = <String>{};
  final Set<String> _expandedAgentIds = <String>{};

  @override
  void initState() {
    super.initState();
    final sessionEffort = widget.controller?.session.reasoningEffort;
    final nodeEffort = widget.work.activeNode?.defaultReasoningEffort;
    _spawnEffort = sessionEffort ?? nodeEffort ?? WorkReasoningEffort.high;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted && widget.controller != null) {
        unawaited(_refresh());
      }
    });
  }

  @override
  void dispose() {
    _nameCtrl.dispose();
    _promptCtrl.dispose();
    super.dispose();
  }

  Future<void> _refresh() async {
    final ctrl = widget.controller;
    if (ctrl == null || _refreshing) return;
    setState(() => _refreshing = true);
    try {
      await ctrl.refreshAgents();
    } catch (e) {
      if (mounted) toast(context, '$e', error: true);
    } finally {
      if (mounted) setState(() => _refreshing = false);
    }
  }

  WorkCodingEngine _activeEngine() {
    final sessionEngineId = widget.controller?.session.engineId ?? '';
    return sessionEngineId.isNotEmpty
        ? WorkCodingEngine.resolve(sessionEngineId)
        : (widget.work.activeNode?.codingEngine ?? WorkCodingEngine.codex);
  }

  Future<void> _setExecutionTier(WorkExecutionTier tier) async {
    FocusManager.instance.primaryFocus?.unfocus();
    final engine = _activeEngine();
    final ctrl = widget.controller;
    if (ctrl != null) {
      if (engine.supportsMultiAgentSwitch) {
        final preservedEffort = WorkReasoningEffort.displayEffortForEngine(
          ctrl.session.reasoningEffort,
          tier,
          engine.id,
        );
        await ctrl.updateReasoningEffortAndTier(
          reasoningEffort: preservedEffort,
          executionTier: tier,
          syncEffort: ctrl.session.reasoningEffort.isUltra,
        );
        return;
      }
      await ctrl.updateExecutionTier(tier);
      return;
    }
    final node = widget.work.activeNode;
    if (node != null) {
      final syncedEffort = engine.supportsMultiAgentSwitch
          ? WorkReasoningEffort.displayEffortForEngine(node.defaultReasoningEffort, tier, engine.id)
          : (tier == WorkExecutionTier.ultra
                ? WorkReasoningEffort.ultra
                : (node.defaultReasoningEffort.isUltra ? WorkReasoningEffort.high : node.defaultReasoningEffort));
      await widget.work.saveNode(node.copyWith(defaultExecutionTier: tier, defaultReasoningEffort: syncedEffort));
    }
  }

  Future<void> _spawn() async {
    final ctrl = widget.controller;
    if (ctrl == null || _spawning) return;
    final name = _nameCtrl.text.trim();
    final prompt = _promptCtrl.text.trim();
    if (name.isEmpty || prompt.isEmpty) {
      toast(context, t('请填写子智能体名称与任务指令', 'Please enter agent name and prompt'), error: true);
      return;
    }
    FocusManager.instance.primaryFocus?.unfocus();
    setState(() => _spawning = true);
    try {
      final created = await ctrl.spawnAgent(
        name: name,
        role: _spawnRole,
        prompt: prompt,
        reasoningEffort: _spawnEffort.wire,
      );
      if (!mounted) return;
      if (created == null) {
        toast(context, t('当前节点离线，无法派发子智能体', 'Node offline; cannot spawn sub-agent'), error: true);
        return;
      }
      _nameCtrl.clear();
      _promptCtrl.clear();
      setState(() => _showSpawnForm = false);
      toast(context, t('已派发协作子智能体「${created.name}」', 'Spawned sub-agent "${created.name}"'));
    } catch (e) {
      if (mounted) toast(context, '$e', error: true);
    } finally {
      if (mounted) setState(() => _spawning = false);
    }
  }

  Future<void> _cancelAgent(WorkAgentInfo agent) async {
    final ctrl = widget.controller;
    if (ctrl == null || _cancellingIds.contains(agent.agentId)) return;
    final ok = await confirm(
      context,
      t('取消子智能体「${agent.name}」？', 'Cancel sub-agent "${agent.name}"?'),
      message: t('将向远端节点发送中断信号，停止该子智能体当前执行。', 'Sends a cancellation signal to stop this sub-agent.'),
      ok: t('取消运行', 'Cancel agent'),
      destructive: true,
    );
    if (!ok || !mounted) return;
    setState(() => _cancellingIds.add(agent.agentId));
    try {
      await ctrl.cancelAgent(agent.agentId);
      if (mounted) toast(context, t('已取消「${agent.name}」', 'Cancelled "${agent.name}"'));
    } catch (e) {
      if (mounted) toast(context, '$e', error: true);
    } finally {
      if (mounted) setState(() => _cancellingIds.remove(agent.agentId));
    }
  }

  void _openAgentChat(WorkAgentInfo agent) {
    FocusManager.instance.primaryFocus?.unfocus();
    unawaited(
      Navigator.of(context).push(
        MaterialPageRoute<void>(
          builder: (_) => WorkSubagentChatPage(work: widget.work, controller: widget.controller, initialAgent: agent),
        ),
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final ctrl = widget.controller;
    final listenable = Listenable.merge([widget.work, ?ctrl]);
    final maxHeight = MediaQuery.sizeOf(context).height * 0.88;

    return SizedBox(
      height: maxHeight,
      child: ListenableBuilder(
        listenable: listenable,
        builder: (context, _) {
          final theme = Theme.of(context);
          final scheme = theme.colorScheme;
          final mew = MewThemeColors.of(context);
          final settings = context.watch<SettingsStore>().value;
          final activeNode = widget.work.activeNode;
          final activeEngine = _activeEngine();
          final tier = ctrl?.session.executionTier ?? activeNode?.defaultExecutionTier ?? WorkExecutionTier.standard;
          final activeModelRef = ctrl?.session.modelRef.trim().isNotEmpty == true
              ? ctrl!.session.modelRef
              : (activeNode?.defaultModelRef ?? '');
          final modelSpec = resolveWorkModelReasoningSpec(
            settings: settings,
            modelRef: activeModelRef,
            syncStatus: activeNode == null ? null : widget.work.syncStatusFor(activeNode.id),
            syncedProviderIds: activeNode == null ? null : settings.work.syncedProvidersFor(activeNode.id).toSet(),
          );
          final availableEfforts = WorkReasoningEffort.availableEffortsFor(
            engineId: activeEngine.id,
            modelId: modelSpec.modelId,
            modelDisplayName: modelSpec.displayName,
            configuredModelLevels: modelSpec.reasoningLevels,
          );
          final clampedSpawnEffort = availableEfforts.contains(_spawnEffort)
              ? _spawnEffort
              : (availableEfforts.contains(WorkReasoningEffort.high)
                    ? WorkReasoningEffort.high
                    : availableEfforts.last);
          final multiAgentTitle = activeEngine.supportsMultiAgentSwitch
              ? activeEngine.multiAgentModeName
              : t('✦ Ultra 多智能体协作', '✦ Ultra Multi-Agent');
          final multiAgentSubtitle = activeEngine.supportsMultiAgentSwitch
              ? activeEngine.multiAgentSubtitle(zh: I18n.isZh)
              : t('并行规划 / 编码 / 验证', 'Parallel plan / code / verify');
          final agents = sortWorkAgentsForDisplay(
            ctrl?.agents ?? const <WorkAgentInfo>[],
            currentSessionId: ctrl?.session.id,
          );
          final runningAgents = agents.where((a) => a.isActive).toList();
          final completedAgents = agents.where((a) => !a.isActive).toList();
          final hasAbnormal = completedAgents.any((a) {
            final s = a.status.trim().toLowerCase();
            return s == 'failed' || s == 'error' || s == 'cancelled' || s == 'canceled';
          });
          final canSpawn = ctrl != null;
          final isOnline =
              activeNode != null &&
              (widget.work.connectionStateFor(activeNode.id) == WorkConnectionState.connected ||
                  widget.work.connectionStateFor(activeNode.id) == WorkConnectionState.degradedSse);

          return Column(
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              Padding(
                padding: const EdgeInsets.fromLTRB(16, 0, 8, 8),
                child: Row(
                  children: [
                    IconBadge(
                      Icons.hub_rounded,
                      size: 32,
                      iconSize: 17,
                      color: tier == WorkExecutionTier.ultra ? scheme.primary : scheme.onSurfaceVariant,
                    ),
                    const SizedBox(width: 10),
                    Expanded(
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          Text(
                            t('子智能体', 'Sub-agents'),
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: theme.textTheme.titleMedium?.copyWith(fontWeight: FontWeight.w700),
                          ),
                          Text(
                            ctrl?.session.title.isNotEmpty == true
                                ? ctrl!.session.title
                                : t('当前工作会话', 'Active work session'),
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: theme.textTheme.labelSmall?.copyWith(color: scheme.onSurfaceVariant),
                          ),
                        ],
                      ),
                    ),
                    IconButton(
                      key: const ValueKey('agents-refresh-btn'),
                      tooltip: t('刷新状态', 'Refresh'),
                      onPressed: _refreshing || ctrl == null ? null : _refresh,
                      icon: _refreshing
                          ? const SizedBox(width: 16, height: 16, child: CircularProgressIndicator(strokeWidth: 2))
                          : const Icon(Icons.refresh_rounded, size: 20),
                    ),
                    IconButton(
                      tooltip: t('关闭', 'Close'),
                      onPressed: () => Navigator.of(context).pop(),
                      icon: const Icon(Icons.close_rounded, size: 20),
                    ),
                  ],
                ),
              ),
              const Divider(height: 1),
              Expanded(
                child: ListView(
                  padding: const EdgeInsets.fromLTRB(14, 12, 14, 24),
                  children: [
                    // Summary & execution tier card.
                    Container(
                      padding: const EdgeInsets.all(14),
                      decoration: BoxDecoration(
                        color: mew.cardSurface,
                        borderRadius: BorderRadius.circular(18),
                        border: Border.all(color: mew.cardBorder, width: 0.8),
                      ),
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.stretch,
                        children: [
                          Wrap(
                            spacing: 8,
                            runSpacing: 8,
                            alignment: WrapAlignment.spaceBetween,
                            crossAxisAlignment: WrapCrossAlignment.center,
                            children: [
                              Text(
                                activeEngine.supportsMultiAgentSwitch
                                    ? '${activeEngine.multiAgentModeName} · ${t('多智能体协作', 'Multi-Agent')}'
                                    : t('协作执行档位', 'Execution Tier'),
                                style: theme.textTheme.labelLarge?.copyWith(fontWeight: FontWeight.w700),
                              ),
                              _CountBadge(activeCount: runningAgents.length, totalCount: agents.length),
                            ],
                          ),
                          const SizedBox(height: 10),
                          Row(
                            children: [
                              Expanded(
                                child: _TierOptionCard(
                                  key: const ValueKey('agents-tier-standard'),
                                  selected: tier == WorkExecutionTier.standard,
                                  icon: Icons.smart_toy_outlined,
                                  title: t('标准', 'Standard'),
                                  subtitle: t('单智能体高效执行', 'Single focused agent'),
                                  accent: scheme.primary,
                                  onTap: () => unawaited(_setExecutionTier(WorkExecutionTier.standard)),
                                ),
                              ),
                              const SizedBox(width: 8),
                              Expanded(
                                child: _TierOptionCard(
                                  key: const ValueKey('agents-tier-ultra'),
                                  selected: tier == WorkExecutionTier.ultra,
                                  icon: Icons.auto_awesome_rounded,
                                  title: multiAgentTitle,
                                  subtitle: multiAgentSubtitle,
                                  accent: const Color(0xFFB35F2C),
                                  onTap: () => unawaited(_setExecutionTier(WorkExecutionTier.ultra)),
                                ),
                              ),
                            ],
                          ),
                          const SizedBox(height: 12),
                          Wrap(
                            spacing: 8,
                            runSpacing: 8,
                            alignment: WrapAlignment.spaceBetween,
                            crossAxisAlignment: WrapCrossAlignment.center,
                            children: [
                              if (!isOnline)
                                MewPillBadge(
                                  label: t('节点离线 · 显示本地快照', 'Offline · cached snapshot'),
                                  icon: Icons.cloud_off_rounded,
                                  color: mew.warning,
                                  compact: true,
                                )
                              else
                                Text(
                                  t('点击子智能体查看完整只读对话', 'Tap any sub-agent to view its read-only chat'),
                                  style: theme.textTheme.labelSmall?.copyWith(color: scheme.onSurfaceVariant),
                                ),
                              FilledButton.tonalIcon(
                                key: const ValueKey('agents-spawn-toggle'),
                                style: FilledButton.styleFrom(
                                  visualDensity: VisualDensity.compact,
                                  shape: const StadiumBorder(),
                                  padding: const EdgeInsets.symmetric(horizontal: 12),
                                ),
                                onPressed: !canSpawn
                                    ? null
                                    : () {
                                        FocusManager.instance.primaryFocus?.unfocus();
                                        setState(() => _showSpawnForm = !_showSpawnForm);
                                      },
                                icon: Icon(_showSpawnForm ? Icons.close_rounded : Icons.add_rounded, size: 16),
                                label: Text(
                                  _showSpawnForm ? t('收起表单', 'Close form') : t('派发子智能体', 'Spawn sub-agent'),
                                  style: const TextStyle(fontSize: 12.5, fontWeight: FontWeight.w600),
                                ),
                              ),
                            ],
                          ),
                        ],
                      ),
                    ),
                    // Inline spawn form.
                    if (_showSpawnForm) ...[
                      const SizedBox(height: 10),
                      Container(
                        key: const ValueKey('agents-spawn-form'),
                        padding: const EdgeInsets.all(14),
                        decoration: BoxDecoration(
                          color: mew.cardSurface,
                          borderRadius: BorderRadius.circular(18),
                          border: Border.all(color: scheme.primary.withValues(alpha: 0.35), width: 0.9),
                        ),
                        child: Column(
                          crossAxisAlignment: CrossAxisAlignment.stretch,
                          children: [
                            Text(
                              t('派发协作子智能体', 'Spawn Collaborative Sub-Agent'),
                              style: theme.textTheme.titleSmall?.copyWith(fontWeight: FontWeight.w700),
                            ),
                            const SizedBox(height: 10),
                            TextField(
                              key: const ValueKey('agents-spawn-name'),
                              controller: _nameCtrl,
                              autofocus: false,
                              textInputAction: TextInputAction.next,
                              decoration: InputDecoration(
                                labelText: t('名称', 'Name'),
                                hintText: t('例如：verifier / researcher', 'e.g. verifier / researcher'),
                                isDense: true,
                              ),
                            ),
                            const SizedBox(height: 10),
                            MewDropdownField<String>(
                              key: const ValueKey('agents-spawn-role'),
                              labelText: t('角色定位', 'Role'),
                              value: _spawnRole,
                              options: _roleOptions(),
                              onChanged: (role) => setState(() => _spawnRole = role),
                            ),
                            const SizedBox(height: 10),
                            MewDropdownField<WorkReasoningEffort>(
                              key: const ValueKey('agents-spawn-effort'),
                              labelText: t('思考强度', 'Reasoning Effort'),
                              value: clampedSpawnEffort,
                              options: _effortOptions(availableEfforts),
                              onChanged: (effort) => setState(() => _spawnEffort = effort),
                            ),
                            const SizedBox(height: 10),
                            TextField(
                              key: const ValueKey('agents-spawn-prompt'),
                              controller: _promptCtrl,
                              autofocus: false,
                              minLines: 2,
                              maxLines: 5,
                              decoration: InputDecoration(
                                labelText: t('任务指令', 'Task Prompt'),
                                hintText: t('明确说明该子智能体负责的范围与完成标准…', 'Describe scope and completion criteria…'),
                                alignLabelWithHint: true,
                              ),
                            ),
                            const SizedBox(height: 12),
                            Row(
                              mainAxisAlignment: MainAxisAlignment.end,
                              children: [
                                TextButton(
                                  onPressed: _spawning ? null : () => setState(() => _showSpawnForm = false),
                                  child: Text(t('取消', 'Cancel')),
                                ),
                                const SizedBox(width: 8),
                                FilledButton.icon(
                                  key: const ValueKey('agents-spawn-submit'),
                                  onPressed: _spawning || !isOnline ? null : () => unawaited(_spawn()),
                                  icon: _spawning
                                      ? const SizedBox(
                                          width: 14,
                                          height: 14,
                                          child: CircularProgressIndicator(strokeWidth: 2, color: Colors.white),
                                        )
                                      : const Icon(Icons.rocket_launch_rounded, size: 16),
                                  label: Text(t('立即派发', 'Spawn')),
                                ),
                              ],
                            ),
                          ],
                        ),
                      ),
                    ],
                    const SizedBox(height: 14),
                    if (agents.isEmpty)
                      EmptyState(
                        icon: Icons.groups_outlined,
                        title: t('当前对话尚未调用子智能体', 'No sub-agents invoked in this conversation'),
                        subtitle: activeEngine.supportsMultiAgentSwitch
                            ? t(
                                '开启 ${activeEngine.multiAgentModeName} 或点击上方「派发子智能体」并行推进任务。',
                                'Enable ${activeEngine.multiAgentModeName} or spawn a sub-agent to run tasks in parallel.',
                              )
                            : t(
                                '切换至 Ultra 多智能体协作档位或点击上方「派发子智能体」并行推进任务。',
                                'Switch to Ultra mode or spawn a sub-agent to run tasks in parallel.',
                              ),
                      )
                    else ...[
                      if (runningAgents.isNotEmpty) ...[
                        _RosterSectionHeader(
                          label: t('正在运行 (${runningAgents.length})', 'Running (${runningAgents.length})'),
                          color: scheme.primary,
                        ),
                        const SizedBox(height: 6),
                        for (final item in _flattenAgentsByParent(runningAgents)) ...[
                          Padding(
                            padding: EdgeInsets.only(left: item.depth * 16.0),
                            child: _AgentCard(
                              agent: item.agent,
                              modelLabel: item.agent.modelRef.isEmpty
                                  ? ''
                                  : formatWorkModelLabel(settings, item.agent.modelRef),
                              expanded: _expandedAgentIds.contains(item.agent.agentId),
                              cancelling: _cancellingIds.contains(item.agent.agentId),
                              onOpenChat: () => _openAgentChat(item.agent),
                              onToggleExpand: () => setState(() {
                                if (!_expandedAgentIds.add(item.agent.agentId)) {
                                  _expandedAgentIds.remove(item.agent.agentId);
                                }
                              }),
                              onCancel: ctrl != null && isOnline ? () => unawaited(_cancelAgent(item.agent)) : null,
                            ),
                          ),
                          const SizedBox(height: 8),
                        ],
                      ],
                      if (completedAgents.isNotEmpty) ...[
                        if (runningAgents.isNotEmpty) const SizedBox(height: 8),
                        _RosterSectionHeader(
                          label: hasAbnormal
                              ? t('已完成 / 已结束 (${completedAgents.length})', 'Finished (${completedAgents.length})')
                              : t('已完成 (${completedAgents.length})', 'Completed (${completedAgents.length})'),
                          color: scheme.onSurfaceVariant,
                        ),
                        const SizedBox(height: 6),
                        for (final item in _flattenAgentsByParent(completedAgents)) ...[
                          Padding(
                            padding: EdgeInsets.only(left: item.depth * 16.0),
                            child: _AgentCard(
                              agent: item.agent,
                              modelLabel: item.agent.modelRef.isEmpty
                                  ? ''
                                  : formatWorkModelLabel(settings, item.agent.modelRef),
                              expanded: _expandedAgentIds.contains(item.agent.agentId),
                              cancelling: false,
                              onOpenChat: () => _openAgentChat(item.agent),
                              onToggleExpand: () => setState(() {
                                if (!_expandedAgentIds.add(item.agent.agentId)) {
                                  _expandedAgentIds.remove(item.agent.agentId);
                                }
                              }),
                            ),
                          ),
                          const SizedBox(height: 8),
                        ],
                      ],
                    ],
                  ],
                ),
              ),
            ],
          );
        },
      ),
    );
  }
}

List<({WorkAgentInfo agent, int depth})> _flattenAgentsByParent(List<WorkAgentInfo> agents) {
  final ids = {for (final a in agents) a.agentId};
  final childrenByParent = <String, List<WorkAgentInfo>>{};
  final roots = <WorkAgentInfo>[];
  for (final agent in agents) {
    final pid = agent.parentAgentId.trim();
    if (pid.isNotEmpty && pid != agent.agentId && ids.contains(pid)) {
      childrenByParent.putIfAbsent(pid, () => []).add(agent);
    } else {
      roots.add(agent);
    }
  }
  final out = <({WorkAgentInfo agent, int depth})>[];
  final visited = <String>{};
  void visit(WorkAgentInfo node, int depth) {
    if (!visited.add(node.agentId)) return;
    out.add((agent: node, depth: depth.clamp(0, 4)));
    for (final child in childrenByParent[node.agentId] ?? const <WorkAgentInfo>[]) {
      visit(child, depth + 1);
    }
  }

  for (final root in roots) {
    visit(root, 0);
  }
  for (final agent in agents) {
    if (!visited.contains(agent.agentId)) {
      visit(agent, 0);
    }
  }
  return out;
}

class _RosterSectionHeader extends StatelessWidget {
  const _RosterSectionHeader({required this.label, required this.color});

  final String label;
  final Color color;

  @override
  Widget build(BuildContext context) => Padding(
    padding: const EdgeInsets.only(left: 4),
    child: Text(
      label,
      style: Theme.of(context).textTheme.labelSmall?.copyWith(
        color: color,
        fontWeight: FontWeight.w700,
        letterSpacing: 0.2,
        fontFeatures: const [FontFeature.tabularFigures()],
      ),
    ),
  );
}

class _CountBadge extends StatelessWidget {
  const _CountBadge({required this.activeCount, required this.totalCount});

  final int activeCount;
  final int totalCount;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final mew = MewThemeColors.of(context);
    final color = activeCount > 0 ? mew.success : scheme.onSurfaceVariant;
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 4),
      decoration: BoxDecoration(
        color: color.withValues(alpha: 0.12),
        borderRadius: MewRadius.rPill,
        border: Border.all(color: color.withValues(alpha: 0.26), width: 0.75),
      ),
      child: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          Container(
            width: 7,
            height: 7,
            decoration: BoxDecoration(color: color, shape: BoxShape.circle),
          ),
          const SizedBox(width: 6),
          Text(
            t('$activeCount 运行中 / $totalCount 总计', '$activeCount running / $totalCount total'),
            style: Theme.of(context).textTheme.labelSmall?.copyWith(
              color: color,
              fontWeight: FontWeight.w700,
              fontFeatures: const [FontFeature.tabularFigures()],
            ),
          ),
        ],
      ),
    );
  }
}

class _TierOptionCard extends StatelessWidget {
  const _TierOptionCard({
    super.key,
    required this.selected,
    required this.icon,
    required this.title,
    required this.subtitle,
    required this.accent,
    required this.onTap,
  });

  final bool selected;
  final IconData icon;
  final String title;
  final String subtitle;
  final Color accent;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);

    return Material(
      color: selected ? accent.withValues(alpha: 0.11) : mew.codeSurface.withValues(alpha: 0.65),
      shape: RoundedRectangleBorder(
        borderRadius: MewRadius.rSm,
        side: BorderSide(
          color: selected ? accent.withValues(alpha: 0.56) : mew.cardBorder,
          width: selected ? 1.1 : 0.75,
        ),
      ),
      clipBehavior: Clip.antiAlias,
      child: InkWell(
        onTap: onTap,
        child: Padding(
          padding: const EdgeInsets.fromLTRB(10, 10, 10, 10),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Row(
                children: [
                  Icon(icon, size: 16, color: selected ? accent : scheme.onSurfaceVariant),
                  const Spacer(),
                  if (selected) Icon(Icons.check_circle_rounded, size: 15, color: accent),
                ],
              ),
              const SizedBox(height: 6),
              Text(
                title,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: theme.textTheme.labelMedium?.copyWith(
                  fontWeight: FontWeight.w700,
                  color: selected ? accent : scheme.onSurface,
                ),
              ),
              const SizedBox(height: 2),
              Text(
                subtitle,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: theme.textTheme.labelSmall?.copyWith(color: scheme.onSurfaceVariant, fontSize: 10.5),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

class _AgentCard extends StatelessWidget {
  const _AgentCard({
    required this.agent,
    required this.modelLabel,
    required this.expanded,
    required this.cancelling,
    required this.onOpenChat,
    required this.onToggleExpand,
    this.onCancel,
  });

  final WorkAgentInfo agent;
  final String modelLabel;
  final bool expanded;
  final bool cancelling;
  final VoidCallback onOpenChat;
  final VoidCallback onToggleExpand;
  final VoidCallback? onCancel;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final (roleLabel, roleIcon, roleColor) = workAgentRoleMeta(agent.role, scheme, mew);
    final (statusLabel, statusColor) = workAgentStatusMeta(agent.status, agent.isActive, scheme, mew);
    final effortLabel = agent.reasoningEffort.trim().isEmpty
        ? ''
        : WorkReasoningEffort.fromWire(agent.reasoningEffort).label;
    final hasOutput = agent.outputPreview.trim().isNotEmpty;

    final lowerStatus = agent.status.trim().toLowerCase();
    final isFailed = lowerStatus == 'failed' || lowerStatus == 'error';
    final isCancelled = lowerStatus == 'cancelled' || lowerStatus == 'canceled';

    return Material(
      key: ValueKey('agent-card-${agent.agentId}'),
      color: mew.cardSurface,
      shape: RoundedRectangleBorder(
        borderRadius: BorderRadius.circular(18),
        side: BorderSide(
          color: isFailed
              ? scheme.error.withValues(alpha: 0.45)
              : isCancelled
              ? mew.warning.withValues(alpha: 0.45)
              : agent.isActive
              ? scheme.primary.withValues(alpha: 0.36)
              : mew.cardBorder.withValues(alpha: 0.9),
          width: 0.8,
        ),
      ),
      clipBehavior: Clip.antiAlias,
      child: InkWell(
        onTap: onOpenChat,
        child: Padding(
          padding: const EdgeInsets.fromLTRB(13, 11, 12, 10),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              Row(
                children: [
                  Container(
                    width: 32,
                    height: 32,
                    decoration: BoxDecoration(
                      color: roleColor.withValues(alpha: 0.12),
                      borderRadius: BorderRadius.circular(10),
                    ),
                    child: Icon(roleIcon, size: 16.5, color: roleColor),
                  ),
                  const SizedBox(width: 10),
                  Expanded(
                    child: Column(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        Row(
                          children: [
                            Flexible(
                              child: Text(
                                agent.name.isNotEmpty ? agent.name : roleLabel,
                                maxLines: 1,
                                overflow: TextOverflow.ellipsis,
                                style: theme.textTheme.titleSmall?.copyWith(fontWeight: FontWeight.w700),
                              ),
                            ),
                            const SizedBox(width: 6),
                            if (agent.isActive)
                              SizedBox(
                                width: 10,
                                height: 10,
                                child: CircularProgressIndicator(strokeWidth: 1.6, color: statusColor),
                              )
                            else
                              Container(
                                width: 6.5,
                                height: 6.5,
                                decoration: BoxDecoration(color: statusColor, shape: BoxShape.circle),
                              ),
                            const SizedBox(width: 4),
                            Text(
                              statusLabel,
                              style: theme.textTheme.labelSmall?.copyWith(
                                color: statusColor,
                                fontWeight: FontWeight.w700,
                                fontSize: 10.8,
                              ),
                            ),
                          ],
                        ),
                        const SizedBox(height: 2),
                        Text(
                          [
                            roleLabel,
                            if (modelLabel.isNotEmpty) modelLabel,
                            if (effortLabel.isNotEmpty) effortLabel,
                            if (agent.tokensUsed > 0) '${agent.tokensUsed} tok',
                          ].join(' · '),
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: theme.textTheme.labelSmall?.copyWith(
                            color: scheme.onSurfaceVariant,
                            fontSize: 10.8,
                            fontFeatures: const [FontFeature.tabularFigures()],
                          ),
                        ),
                      ],
                    ),
                  ),
                  if (onCancel != null)
                    TextButton(
                      key: ValueKey('agent-cancel-${agent.agentId}'),
                      style: TextButton.styleFrom(
                        visualDensity: VisualDensity.compact,
                        foregroundColor: scheme.error,
                        padding: const EdgeInsets.symmetric(horizontal: 8),
                      ),
                      onPressed: cancelling ? null : onCancel,
                      child: cancelling
                          ? const SizedBox(width: 14, height: 14, child: CircularProgressIndicator(strokeWidth: 2))
                          : Text(t('取消', 'Cancel'), style: const TextStyle(fontSize: 12, fontWeight: FontWeight.w700)),
                    ),
                ],
              ),
              if (agent.taskSummary.trim().isNotEmpty) ...[
                const SizedBox(height: 7),
                Text(
                  agent.taskSummary.trim(),
                  maxLines: 2,
                  overflow: TextOverflow.ellipsis,
                  style: theme.textTheme.bodySmall?.copyWith(color: scheme.onSurface, height: 1.38),
                ),
              ],
              if (agent.currentAction.trim().isNotEmpty) ...[
                const SizedBox(height: 6),
                Container(
                  padding: const EdgeInsets.symmetric(horizontal: 9, vertical: 5),
                  decoration: BoxDecoration(
                    color: mew.codeSurface,
                    borderRadius: MewRadius.rXs,
                    border: Border.all(color: mew.subtleBorder, width: 0.6),
                  ),
                  child: Text(
                    agent.currentAction.trim(),
                    maxLines: 2,
                    overflow: TextOverflow.ellipsis,
                    style: TextStyle(
                      fontFamily: 'monospace',
                      fontFamilyFallback: const ['Menlo', 'Courier'],
                      fontSize: 11.2,
                      color: scheme.onSurfaceVariant,
                    ),
                  ),
                ),
              ],
              const SizedBox(height: 6),
              Row(
                children: [
                  if (hasOutput)
                    InkWell(
                      borderRadius: MewRadius.rXs,
                      onTap: onToggleExpand,
                      child: Padding(
                        padding: const EdgeInsets.symmetric(vertical: 3, horizontal: 2),
                        child: Row(
                          mainAxisSize: MainAxisSize.min,
                          children: [
                            Icon(Icons.subject_rounded, size: 14, color: scheme.onSurfaceVariant),
                            const SizedBox(width: 4),
                            Text(
                              expanded ? t('收起预览', 'Hide preview') : t('输出预览', 'Preview'),
                              style: theme.textTheme.labelSmall?.copyWith(
                                color: scheme.onSurfaceVariant,
                                fontWeight: FontWeight.w600,
                              ),
                            ),
                            AnimatedRotation(
                              turns: expanded ? 0.5 : 0,
                              duration: MewMotion.duration(context, MewMotion.fast),
                              child: Icon(Icons.expand_more_rounded, size: 16, color: scheme.onSurfaceVariant),
                            ),
                          ],
                        ),
                      ),
                    ),
                  const Spacer(),
                  InkWell(
                    key: ValueKey('agent-open-chat-${agent.agentId}'),
                    borderRadius: MewRadius.rPill,
                    onTap: onOpenChat,
                    child: Padding(
                      padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 3),
                      child: Row(
                        mainAxisSize: MainAxisSize.min,
                        children: [
                          Text(
                            t('查看对话', 'View chat'),
                            style: theme.textTheme.labelSmall?.copyWith(
                              color: scheme.primary,
                              fontWeight: FontWeight.w700,
                            ),
                          ),
                          Icon(Icons.chevron_right_rounded, size: 16, color: scheme.primary),
                        ],
                      ),
                    ),
                  ),
                ],
              ),
              if (hasOutput && expanded) ...[
                const SizedBox(height: 6),
                CodeBlock(code: agent.outputPreview.trim(), wrap: true),
              ],
            ],
          ),
        ),
      ),
    );
  }
}

List<MewDropdownOption<String>> _roleOptions() => const [
  MewDropdownOption(value: 'coordinator', label: 'Coordinator', icon: Icons.hub_rounded),
  MewDropdownOption(value: 'researcher', label: 'Researcher', icon: Icons.travel_explore_rounded),
  MewDropdownOption(value: 'planner', label: 'Planner', icon: Icons.architecture_rounded),
  MewDropdownOption(value: 'coder', label: 'Coder', icon: Icons.code_rounded),
  MewDropdownOption(value: 'verifier', label: 'Verifier', icon: Icons.verified_outlined),
  MewDropdownOption(value: 'subagent', label: 'Subagent', icon: Icons.smart_toy_outlined),
];

List<MewDropdownOption<WorkReasoningEffort>> _effortOptions(List<WorkReasoningEffort> efforts) => [
  for (final effort in efforts)
    MewDropdownOption(
      value: effort,
      label: effort.label,
      subtitle: t(effort.descZh, effort.descEn),
      accentColor: effort.isUltra ? const Color(0xFFB35F2C) : null,
      icon: effort.isUltra ? Icons.auto_awesome_rounded : Icons.psychology_outlined,
    ),
];
