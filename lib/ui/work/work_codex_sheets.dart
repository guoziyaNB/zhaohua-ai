import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../../core/i18n.dart';
import '../../core/util.dart';
import '../../work/work.dart';
import '../theme.dart';
import '../widgets/common.dart';
import '../widgets/mew_dropdown.dart';
import 'work_ssh_deploy_sheet.dart';

enum _WorkReviewMode { uncommitted, baseBranch, commit, custom }

/// Bottom sheet allowing the user to launch a structured code review
/// against uncommitted changes, a base branch, a specific commit SHA, or custom
/// review instructions.
Future<void> showWorkReviewSheet(
  BuildContext context, {
  required WorkSessionController controller,
  List<String> branches = const [],
  String currentBranch = '',
  String engineLabel = 'Codex CLI',
}) => showModalBottomSheet<void>(
  context: context,
  isScrollControlled: true,
  useSafeArea: true,
  showDragHandle: true,
  builder: (_) => _WorkReviewSheet(
    controller: controller,
    branches: branches,
    currentBranch: currentBranch,
    engineLabel: engineLabel,
  ),
);

class _WorkReviewSheet extends StatefulWidget {
  const _WorkReviewSheet({
    required this.controller,
    required this.branches,
    required this.currentBranch,
    required this.engineLabel,
  });

  final WorkSessionController controller;
  final List<String> branches;
  final String currentBranch;
  final String engineLabel;

  @override
  State<_WorkReviewSheet> createState() => _WorkReviewSheetState();
}

class _WorkReviewSheetState extends State<_WorkReviewSheet> {
  _WorkReviewMode _mode = _WorkReviewMode.uncommitted;
  late String _selectedBranch;
  final _branchCtrl = TextEditingController();
  final _commitCtrl = TextEditingController();
  final _instructionsCtrl = TextEditingController();
  bool _submitting = false;

  late final List<String> _branchNames = _normalizeBranches(widget.branches);

  static List<String> _normalizeBranches(List<String> raw) {
    final seen = <String>{};
    final out = <String>[];
    for (final b in raw) {
      final clean = b.trim();
      if (clean.isNotEmpty && seen.add(clean)) {
        out.add(clean);
      }
    }
    return out;
  }

  @override
  void initState() {
    super.initState();
    final preferred = _branchNames.where((b) => b != widget.currentBranch).toList();
    if (preferred.contains('main')) {
      _selectedBranch = 'main';
    } else if (preferred.contains('master')) {
      _selectedBranch = 'master';
    } else if (preferred.isNotEmpty) {
      _selectedBranch = preferred.first;
    } else if (_branchNames.isNotEmpty) {
      _selectedBranch = _branchNames.first;
    } else {
      _selectedBranch = '';
    }
    _branchCtrl.text = _selectedBranch;
  }

  @override
  void dispose() {
    _branchCtrl.dispose();
    _commitCtrl.dispose();
    _instructionsCtrl.dispose();
    super.dispose();
  }

  Future<void> _submit() async {
    if (_submitting) return;
    FocusManager.instance.primaryFocus?.unfocus();

    var instructions = '';
    var baseBranch = '';
    var commitSha = '';

    switch (_mode) {
      case _WorkReviewMode.uncommitted:
        break;
      case _WorkReviewMode.baseBranch:
        baseBranch = _branchNames.isNotEmpty ? _selectedBranch.trim() : _branchCtrl.text.trim();
        if (baseBranch.isEmpty) {
          toast(context, t('请选择或输入基准分支', 'Select or enter a base branch'), error: true);
          return;
        }
      case _WorkReviewMode.commit:
        commitSha = _commitCtrl.text.trim();
        if (commitSha.isEmpty) {
          toast(context, t('请输入 Commit SHA', 'Enter a commit SHA'), error: true);
          return;
        }
      case _WorkReviewMode.custom:
        instructions = _instructionsCtrl.text.trim();
        if (instructions.isEmpty) {
          toast(context, t('请输入自定义审查要求', 'Enter custom review instructions'), error: true);
          return;
        }
    }

    setState(() => _submitting = true);
    try {
      await widget.controller.startCodeReview(instructions: instructions, baseBranch: baseBranch, commitSha: commitSha);
      if (!mounted) return;
      toast(context, t('已启动代码审查', 'Code review started'));
      Navigator.of(context).pop();
    } catch (e) {
      if (mounted) toast(context, '$e', error: true);
    } finally {
      if (mounted) setState(() => _submitting = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final bottomInset = MediaQuery.viewInsetsOf(context).bottom;

    final modes = <({_WorkReviewMode mode, String label, String desc, IconData icon})>[
      (
        mode: _WorkReviewMode.uncommitted,
        label: t('未提交的改动', 'Uncommitted changes'),
        desc: t('审查工作区暂存与未暂存差异', 'Review staged and unstaged workspace diffs'),
        icon: Icons.difference_outlined,
      ),
      (
        mode: _WorkReviewMode.baseBranch,
        label: t('对比基准分支', 'Compare base branch'),
        desc: t('对比当前分支与目标分支的变更', 'Compare current branch against a base branch'),
        icon: Icons.call_split_rounded,
      ),
      (
        mode: _WorkReviewMode.commit,
        label: t('指定 Commit SHA', 'Specific Commit SHA'),
        desc: t('针对单个提交运行结构化审查', 'Run structured review on a single commit'),
        icon: Icons.commit_rounded,
      ),
      (
        mode: _WorkReviewMode.custom,
        label: t('自定义审查要求', 'Custom instructions'),
        desc: t('指定重点关注的模块、风险或规范', 'Specify focus areas, risks, or conventions'),
        icon: Icons.rate_review_outlined,
      ),
    ];

    return Padding(
      key: const ValueKey('work-review-sheet'),
      padding: EdgeInsets.fromLTRB(16, 0, 16, 16 + bottomInset),
      child: SingleChildScrollView(
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Row(
              children: [
                Container(
                  width: 36,
                  height: 36,
                  decoration: BoxDecoration(
                    color: mew.accentSoft,
                    shape: BoxShape.circle,
                    border: Border.all(color: mew.cardBorder, width: 0.8),
                  ),
                  child: Icon(Icons.rate_review_outlined, size: 19, color: scheme.primary),
                ),
                const SizedBox(width: 10),
                Expanded(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      Text(
                        t('代码审查', 'Code Review'),
                        style: theme.textTheme.titleMedium?.copyWith(fontWeight: FontWeight.w800),
                      ),
                      Text(
                        t(
                          '选择审查范围并交由 ${widget.engineLabel.trim().isEmpty ? 'Codex CLI' : widget.engineLabel.trim()} 结构化检查',
                          'Choose review target for structured ${widget.engineLabel.trim().isEmpty ? 'Codex CLI' : widget.engineLabel.trim()} inspection',
                        ),
                        style: theme.textTheme.labelSmall?.copyWith(color: scheme.onSurfaceVariant),
                      ),
                    ],
                  ),
                ),
                IconButton(
                  tooltip: t('关闭', 'Close'),
                  onPressed: () => Navigator.of(context).pop(),
                  icon: const Icon(Icons.close_rounded, size: 20),
                ),
              ],
            ),
            const SizedBox(height: 12),
            for (final item in modes) ...[
              _ReviewModeOptionCard(
                icon: item.icon,
                title: item.label,
                subtitle: item.desc,
                selected: _mode == item.mode,
                onTap: _submitting ? null : () => setState(() => _mode = item.mode),
              ),
              const SizedBox(height: 8),
            ],
            if (_mode == _WorkReviewMode.baseBranch) ...[
              const SizedBox(height: 4),
              if (_branchNames.isNotEmpty)
                Row(
                  children: [
                    Text(
                      t('基准分支', 'Base branch'),
                      style: theme.textTheme.labelMedium?.copyWith(
                        fontWeight: FontWeight.w700,
                        color: scheme.onSurfaceVariant,
                      ),
                    ),
                    const SizedBox(width: 10),
                    Expanded(
                      child: Align(
                        alignment: Alignment.centerLeft,
                        child: MewDropdownButton<String>(
                          key: const ValueKey('work-review-branch-dropdown'),
                          value: _selectedBranch,
                          leadingIcon: Icons.account_tree_outlined,
                          title: t('选择基准分支', 'Select base branch'),
                          options: [
                            for (final b in _branchNames)
                              MewDropdownOption<String>(
                                value: b,
                                label: b,
                                subtitle: b == widget.currentBranch ? t('当前分支', 'Current branch') : null,
                                icon: Icons.call_split_rounded,
                              ),
                          ],
                          enabled: !_submitting,
                          onChanged: (v) => setState(() => _selectedBranch = v),
                        ),
                      ),
                    ),
                  ],
                )
              else
                TextField(
                  key: const ValueKey('work-review-branch-input'),
                  controller: _branchCtrl,
                  autofocus: false,
                  enabled: !_submitting,
                  decoration: InputDecoration(
                    isDense: true,
                    labelText: t('基准分支名', 'Base branch name'),
                    hintText: 'main',
                    prefixIcon: const Icon(Icons.account_tree_outlined, size: 19),
                    border: OutlineInputBorder(borderRadius: MewRadius.rSm),
                  ),
                ),
              const SizedBox(height: 8),
            ],
            if (_mode == _WorkReviewMode.commit) ...[
              const SizedBox(height: 4),
              TextField(
                key: const ValueKey('work-review-commit-input'),
                controller: _commitCtrl,
                autofocus: false,
                enabled: !_submitting,
                style: const TextStyle(fontFamily: 'monospace', fontSize: 13),
                decoration: InputDecoration(
                  isDense: true,
                  labelText: 'Commit SHA',
                  hintText: t('例如 a1b2c3d4', 'e.g. a1b2c3d4'),
                  prefixIcon: const Icon(Icons.commit_rounded, size: 19),
                  border: OutlineInputBorder(borderRadius: MewRadius.rSm),
                ),
              ),
              const SizedBox(height: 8),
            ],
            if (_mode == _WorkReviewMode.custom) ...[
              const SizedBox(height: 4),
              TextField(
                key: const ValueKey('work-review-custom-input'),
                controller: _instructionsCtrl,
                autofocus: false,
                enabled: !_submitting,
                minLines: 2,
                maxLines: 5,
                decoration: InputDecoration(
                  labelText: t('自定义审查要求', 'Custom review instructions'),
                  hintText: t(
                    '例如：重点检查并发竞态、错误处理与鉴权边界…',
                    'e.g. Focus on race conditions, error handling, and auth checks…',
                  ),
                  border: OutlineInputBorder(borderRadius: MewRadius.rSm),
                ),
              ),
              const SizedBox(height: 8),
            ],
            const SizedBox(height: 6),
            FilledButton.icon(
              key: const ValueKey('work-review-submit'),
              onPressed: _submitting ? null : () => unawaited(_submit()),
              icon: _submitting
                  ? const SizedBox(width: 16, height: 16, child: CircularProgressIndicator(strokeWidth: 2))
                  : const Icon(Icons.play_arrow_rounded, size: 19),
              label: Text(t('开始审查', 'Start review')),
            ),
          ],
        ),
      ),
    );
  }
}

class _ReviewModeOptionCard extends StatelessWidget {
  const _ReviewModeOptionCard({
    required this.icon,
    required this.title,
    required this.subtitle,
    required this.selected,
    required this.onTap,
  });

  final IconData icon;
  final String title;
  final String subtitle;
  final bool selected;
  final VoidCallback? onTap;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    return Material(
      color: selected ? mew.accentSoft : mew.cardSurface,
      shape: RoundedRectangleBorder(
        borderRadius: MewRadius.rMd,
        side: BorderSide(
          color: selected ? scheme.primary.withValues(alpha: 0.65) : mew.cardBorder,
          width: selected ? 1.15 : 0.85,
        ),
      ),
      clipBehavior: Clip.antiAlias,
      child: InkWell(
        onTap: onTap,
        child: Padding(
          padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 10),
          child: Row(
            children: [
              Icon(icon, size: 19, color: selected ? scheme.primary : scheme.onSurfaceVariant),
              const SizedBox(width: 10),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  mainAxisSize: MainAxisSize.min,
                  children: [
                    Text(
                      title,
                      style: theme.textTheme.bodyMedium?.copyWith(
                        fontWeight: FontWeight.w700,
                        color: selected ? scheme.primary : scheme.onSurface,
                      ),
                    ),
                    Text(subtitle, style: theme.textTheme.labelSmall?.copyWith(color: scheme.onSurfaceVariant)),
                  ],
                ),
              ),
              Icon(
                selected ? Icons.radio_button_checked_rounded : Icons.radio_button_off_rounded,
                size: 19,
                color: selected ? scheme.primary : scheme.onSurfaceVariant.withValues(alpha: 0.55),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

/// Live MCP status sheet showing active servers, exposed tools, errors, reload,
/// and shortcut to `/settings/mcp`.
Future<void> showWorkMcpStatusSheet(
  BuildContext context, {
  required WorkSessionController controller,
  VoidCallback? onManageConfig,
  String engineLabel = 'Codex CLI',
}) => showModalBottomSheet<void>(
  context: context,
  isScrollControlled: true,
  useSafeArea: true,
  showDragHandle: true,
  builder: (_) => _WorkMcpStatusSheet(controller: controller, onManageConfig: onManageConfig, engineLabel: engineLabel),
);

class _WorkMcpStatusSheet extends StatefulWidget {
  const _WorkMcpStatusSheet({required this.controller, this.onManageConfig, required this.engineLabel});

  final WorkSessionController controller;
  final VoidCallback? onManageConfig;
  final String engineLabel;

  @override
  State<_WorkMcpStatusSheet> createState() => _WorkMcpStatusSheetState();
}

class _WorkMcpStatusSheetState extends State<_WorkMcpStatusSheet> {
  List<WorkMcpServerStatus> _servers = const [];
  final Set<String> _expandedIds = <String>{};
  bool _loading = true;
  bool _reloading = false;
  String? _error;

  @override
  void initState() {
    super.initState();
    unawaited(_fetch());
  }

  Future<void> _fetch() async {
    setState(() {
      _loading = true;
      _error = null;
    });
    try {
      final list = await widget.controller.fetchMcpStatus();
      if (!mounted) return;
      setState(() {
        _servers = list;
        _loading = false;
      });
    } catch (e) {
      if (!mounted) return;
      setState(() {
        _error = '$e';
        _loading = false;
      });
    }
  }

  Future<void> _reload() async {
    if (_reloading || _loading) return;
    setState(() {
      _reloading = true;
      _error = null;
    });
    try {
      final result = await widget.controller.reloadMcpServers();
      if (!mounted) return;
      final errors = <String>[
        if (result.reloadError.trim().isNotEmpty) result.reloadError.trim(),
        if (result.liveError.trim().isNotEmpty) result.liveError.trim(),
      ];
      final combinedErr = errors.join('\n');
      setState(() {
        _servers = result.servers;
        _reloading = false;
        _error = combinedErr.isEmpty ? null : combinedErr;
      });
      if (combinedErr.isNotEmpty) {
        toast(context, combinedErr, error: true);
      } else if (!result.reloaded) {
        toast(context, t('MCP 服务重载未生效', 'MCP reload did not complete'), error: true);
      } else {
        toast(context, t('已重载 MCP 服务状态', 'MCP servers reloaded'));
      }
    } catch (e) {
      if (!mounted) return;
      setState(() {
        _reloading = false;
        _error = '$e';
      });
      toast(context, '$e', error: true);
    }
  }

  (String label, Color color) _statusBadge(BuildContext context, WorkMcpServerStatus s) {
    final scheme = Theme.of(context).colorScheme;
    final mew = MewThemeColors.of(context);
    final raw = s.status.trim().toLowerCase();
    if (!s.enabled || raw == 'disabled') {
      return (t('已禁用', 'Disabled'), scheme.onSurfaceVariant);
    }
    if (s.toolsError.trim().isNotEmpty || raw.contains('error') || raw.contains('fail')) {
      return (t('错误', 'Error'), scheme.error);
    }
    if (raw.contains('connect') ||
        raw.contains('ready') ||
        raw.contains('ok') ||
        raw.contains('running') ||
        raw.contains('active') ||
        s.tools.isNotEmpty) {
      return (t('已连接', 'Connected'), mew.success);
    }
    return (t('已配置', 'Configured'), scheme.onSurfaceVariant);
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final maxHeight = MediaQuery.sizeOf(context).height * 0.78;

    return ConstrainedBox(
      key: const ValueKey('work-mcp-status-sheet'),
      constraints: BoxConstraints(maxHeight: maxHeight),
      child: Padding(
        padding: EdgeInsets.fromLTRB(16, 0, 16, 16 + MediaQuery.paddingOf(context).bottom),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Row(
              children: [
                Icon(Icons.extension_outlined, size: 20, color: scheme.primary),
                const SizedBox(width: 8),
                Expanded(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      Text(
                        t('实时 MCP 服务', 'Live MCP Servers'),
                        style: theme.textTheme.titleMedium?.copyWith(fontWeight: FontWeight.w800),
                      ),
                      Text(
                        t(
                          '当前会话 · ${widget.engineLabel.trim().isEmpty ? 'Codex CLI' : widget.engineLabel.trim()}',
                          'Active session · ${widget.engineLabel.trim().isEmpty ? 'Codex CLI' : widget.engineLabel.trim()}',
                        ),
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: theme.textTheme.labelSmall?.copyWith(color: scheme.onSurfaceVariant),
                      ),
                    ],
                  ),
                ),
                IconButton(
                  tooltip: t('刷新', 'Refresh'),
                  onPressed: _loading || _reloading ? null : () => unawaited(_fetch()),
                  icon: const Icon(Icons.refresh_rounded, size: 20),
                ),
                IconButton(
                  tooltip: t('关闭', 'Close'),
                  onPressed: () => Navigator.of(context).pop(),
                  icon: const Icon(Icons.close_rounded, size: 20),
                ),
              ],
            ),
            const SizedBox(height: 8),
            if (_error != null) ...[
              Container(
                padding: const EdgeInsets.all(10),
                decoration: BoxDecoration(
                  color: scheme.error.withValues(alpha: 0.08),
                  borderRadius: MewRadius.rSm,
                  border: Border.all(color: scheme.error.withValues(alpha: 0.35)),
                ),
                child: Row(
                  children: [
                    Icon(Icons.error_outline_rounded, size: 17, color: scheme.error),
                    const SizedBox(width: 8),
                    Expanded(
                      child: Text(_error!, style: theme.textTheme.bodySmall?.copyWith(color: scheme.error)),
                    ),
                  ],
                ),
              ),
              const SizedBox(height: 8),
            ],
            Flexible(
              child: _loading
                  ? const Padding(
                      padding: EdgeInsets.symmetric(vertical: 36),
                      child: Center(child: CircularProgressIndicator()),
                    )
                  : _servers.isEmpty
                  ? Padding(
                      padding: const EdgeInsets.symmetric(vertical: 32),
                      child: Center(
                        child: Text(
                          t(
                            '当前 ${widget.engineLabel.trim().isEmpty ? 'Codex CLI' : widget.engineLabel.trim()} 会话暂未发现 MCP 服务',
                            'No MCP servers reported for this ${widget.engineLabel.trim().isEmpty ? 'Codex CLI' : widget.engineLabel.trim()} session',
                          ),
                          textAlign: TextAlign.center,
                          style: theme.textTheme.bodySmall?.copyWith(color: scheme.onSurfaceVariant),
                        ),
                      ),
                    )
                  : ListView.separated(
                      shrinkWrap: true,
                      itemCount: _servers.length,
                      separatorBuilder: (_, _) => const SizedBox(height: 8),
                      itemBuilder: (ctx, idx) {
                        final s = _servers[idx];
                        final key = s.id.isNotEmpty ? s.id : s.name;
                        final expanded = _expandedIds.contains(key);
                        final (statusLabel, statusColor) = _statusBadge(ctx, s);
                        return Material(
                          color: mew.cardSurface,
                          shape: RoundedRectangleBorder(
                            borderRadius: MewRadius.rMd,
                            side: BorderSide(color: mew.cardBorder, width: 0.85),
                          ),
                          clipBehavior: Clip.antiAlias,
                          child: Column(
                            crossAxisAlignment: CrossAxisAlignment.stretch,
                            children: [
                              InkWell(
                                onTap: s.tools.isEmpty
                                    ? null
                                    : () => setState(() {
                                        if (!_expandedIds.add(key)) _expandedIds.remove(key);
                                      }),
                                child: Padding(
                                  padding: const EdgeInsets.fromLTRB(12, 10, 12, 10),
                                  child: Row(
                                    children: [
                                      Expanded(
                                        child: Column(
                                          crossAxisAlignment: CrossAxisAlignment.start,
                                          children: [
                                            Row(
                                              children: [
                                                Flexible(
                                                  child: Text(
                                                    s.name,
                                                    maxLines: 1,
                                                    overflow: TextOverflow.ellipsis,
                                                    style: theme.textTheme.bodyMedium?.copyWith(
                                                      fontWeight: FontWeight.w700,
                                                    ),
                                                  ),
                                                ),
                                                const SizedBox(width: 8),
                                                MewPillBadge(label: statusLabel, color: statusColor, compact: true),
                                              ],
                                            ),
                                            if (s.url.trim().isNotEmpty) ...[
                                              const SizedBox(height: 3),
                                              Text(
                                                s.url.trim(),
                                                maxLines: 1,
                                                overflow: TextOverflow.ellipsis,
                                                style: theme.textTheme.labelSmall?.copyWith(
                                                  fontFamily: 'monospace',
                                                  color: scheme.onSurfaceVariant,
                                                ),
                                              ),
                                            ],
                                          ],
                                        ),
                                      ),
                                      if (s.tools.isNotEmpty) ...[
                                        const SizedBox(width: 8),
                                        MewPillBadge(
                                          label: t('${s.tools.length} 个工具', '${s.tools.length} tools'),
                                          color: scheme.primary,
                                          compact: true,
                                        ),
                                        const SizedBox(width: 2),
                                        Icon(
                                          expanded ? Icons.expand_less_rounded : Icons.expand_more_rounded,
                                          size: 18,
                                          color: scheme.onSurfaceVariant,
                                        ),
                                      ],
                                    ],
                                  ),
                                ),
                              ),
                              if (s.toolsError.trim().isNotEmpty)
                                Container(
                                  margin: const EdgeInsets.fromLTRB(12, 0, 12, 10),
                                  padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 7),
                                  decoration: BoxDecoration(
                                    color: scheme.error.withValues(alpha: 0.08),
                                    borderRadius: MewRadius.rSm,
                                    border: Border.all(color: scheme.error.withValues(alpha: 0.3)),
                                  ),
                                  child: Text(
                                    s.toolsError.trim(),
                                    style: theme.textTheme.labelSmall?.copyWith(color: scheme.error),
                                  ),
                                ),
                              if (expanded && s.tools.isNotEmpty)
                                Padding(
                                  padding: const EdgeInsets.fromLTRB(12, 0, 12, 12),
                                  child: Wrap(
                                    spacing: 6,
                                    runSpacing: 6,
                                    children: [
                                      for (final tool in s.tools)
                                        MewPillBadge(
                                          label: tool,
                                          icon: Icons.build_outlined,
                                          color: scheme.onSurfaceVariant,
                                          compact: true,
                                        ),
                                    ],
                                  ),
                                ),
                            ],
                          ),
                        );
                      },
                    ),
            ),
            const SizedBox(height: 12),
            Row(
              children: [
                Expanded(
                  child: OutlinedButton.icon(
                    key: const ValueKey('work-mcp-reload-btn'),
                    onPressed: _reloading || _loading ? null : () => unawaited(_reload()),
                    icon: _reloading
                        ? const SizedBox(width: 15, height: 15, child: CircularProgressIndicator(strokeWidth: 2))
                        : const Icon(Icons.sync_rounded, size: 17),
                    label: Text(t('重载 MCP', 'Reload MCP'), maxLines: 1, overflow: TextOverflow.ellipsis),
                  ),
                ),
                const SizedBox(width: 10),
                Expanded(
                  child: FilledButton.tonalIcon(
                    onPressed: () {
                      final nav = Navigator.of(context);
                      nav.pop();
                      if (widget.onManageConfig != null) {
                        widget.onManageConfig!();
                      } else {
                        unawaited(nav.pushNamed('/settings/mcp'));
                      }
                    },
                    icon: const Icon(Icons.settings_outlined, size: 17),
                    label: Text(t('管理 MCP 配置', 'Manage MCP'), maxLines: 1, overflow: TextOverflow.ellipsis),
                  ),
                ),
              ],
            ),
          ],
        ),
      ),
    );
  }
}

/// Live Codex CLI background terminal manager allowing inspection, single termination,
/// and bulk cleanup.
Future<void> showWorkBackgroundTerminalsSheet(
  BuildContext context, {
  required WorkSessionController controller,
  String engineLabel = 'Codex CLI',
}) => showModalBottomSheet<void>(
  context: context,
  isScrollControlled: true,
  useSafeArea: true,
  showDragHandle: true,
  builder: (_) => _WorkBackgroundTerminalsSheet(controller: controller, engineLabel: engineLabel),
);

class _WorkBackgroundTerminalsSheet extends StatefulWidget {
  const _WorkBackgroundTerminalsSheet({required this.controller, required this.engineLabel});

  final WorkSessionController controller;
  final String engineLabel;

  @override
  State<_WorkBackgroundTerminalsSheet> createState() => _WorkBackgroundTerminalsSheetState();
}

class _WorkBackgroundTerminalsSheetState extends State<_WorkBackgroundTerminalsSheet> {
  List<WorkBackgroundTerminal> _terminals = const [];
  final Set<String> _killingIds = <String>{};
  bool _loading = true;
  bool _cleaning = false;
  String? _error;

  @override
  void initState() {
    super.initState();
    unawaited(_fetch());
  }

  Future<void> _fetch({bool showSpinner = true}) async {
    setState(() {
      if (showSpinner || _terminals.isEmpty) _loading = true;
      _error = null;
    });
    try {
      final list = await widget.controller.listBackgroundTerminals();
      if (!mounted) return;
      setState(() {
        _terminals = list;
        _loading = false;
      });
    } catch (e) {
      if (!mounted) return;
      setState(() {
        _error = '$e';
        _loading = false;
      });
    }
  }

  Future<void> _terminate(WorkBackgroundTerminal term) async {
    if (_killingIds.contains(term.processId)) return;
    setState(() => _killingIds.add(term.processId));
    try {
      await widget.controller.terminateBackgroundTerminal(term.processId);
      unawaited(HapticFeedback.lightImpact());
      if (!mounted) return;
      toast(context, t('已终止后台终端', 'Background terminal terminated'));
      await _fetch(showSpinner: false);
    } catch (e) {
      if (mounted) toast(context, '$e', error: true);
    } finally {
      if (mounted) setState(() => _killingIds.remove(term.processId));
    }
  }

  Future<void> _cleanAll() async {
    if (_cleaning || _loading || _terminals.isEmpty || _killingIds.isNotEmpty) return;
    setState(() => _cleaning = true);
    try {
      await widget.controller.cleanBackgroundTerminals();
      unawaited(HapticFeedback.lightImpact());
      if (!mounted) return;
      toast(context, t('已清理后台终端', 'Background terminals cleaned'));
      await _fetch(showSpinner: false);
    } catch (e) {
      if (mounted) toast(context, '$e', error: true);
    } finally {
      if (mounted) setState(() => _cleaning = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final maxHeight = MediaQuery.sizeOf(context).height * 0.78;

    return ConstrainedBox(
      key: const ValueKey('work-bg-terminals-sheet'),
      constraints: BoxConstraints(maxHeight: maxHeight),
      child: Padding(
        padding: EdgeInsets.fromLTRB(16, 0, 16, 16 + MediaQuery.paddingOf(context).bottom),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Row(
              children: [
                Icon(Icons.developer_board_rounded, size: 20, color: scheme.primary),
                const SizedBox(width: 8),
                Expanded(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      Text(
                        t('后台终端 (/ps)', 'Background Terminals (/ps)'),
                        style: theme.textTheme.titleMedium?.copyWith(fontWeight: FontWeight.w800),
                      ),
                      Text(
                        widget.engineLabel.trim().isEmpty ? 'Codex CLI' : widget.engineLabel.trim(),
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: theme.textTheme.labelSmall?.copyWith(color: scheme.onSurfaceVariant),
                      ),
                    ],
                  ),
                ),
                IconButton(
                  tooltip: t('刷新', 'Refresh'),
                  onPressed: _loading || _cleaning ? null : () => unawaited(_fetch()),
                  icon: const Icon(Icons.refresh_rounded, size: 20),
                ),
                IconButton(
                  tooltip: t('关闭', 'Close'),
                  onPressed: () => Navigator.of(context).pop(),
                  icon: const Icon(Icons.close_rounded, size: 20),
                ),
              ],
            ),
            const SizedBox(height: 8),
            if (_error != null) ...[
              Container(
                padding: const EdgeInsets.all(10),
                decoration: BoxDecoration(
                  color: scheme.error.withValues(alpha: 0.08),
                  borderRadius: MewRadius.rSm,
                  border: Border.all(color: scheme.error.withValues(alpha: 0.35)),
                ),
                child: Text(_error!, style: theme.textTheme.bodySmall?.copyWith(color: scheme.error)),
              ),
              const SizedBox(height: 8),
            ],
            Flexible(
              child: _loading
                  ? const Padding(
                      padding: EdgeInsets.symmetric(vertical: 36),
                      child: Center(child: CircularProgressIndicator()),
                    )
                  : _terminals.isEmpty
                  ? Padding(
                      padding: const EdgeInsets.symmetric(vertical: 32),
                      child: Center(
                        child: Text(
                          t('当前没有运行中的后台终端进程', 'No active background terminals'),
                          style: theme.textTheme.bodySmall?.copyWith(color: scheme.onSurfaceVariant),
                        ),
                      ),
                    )
                  : ListView.separated(
                      shrinkWrap: true,
                      itemCount: _terminals.length,
                      separatorBuilder: (_, _) => const SizedBox(height: 8),
                      itemBuilder: (ctx, idx) {
                        final term = _terminals[idx];
                        final killing = _killingIds.contains(term.processId);
                        final memText = term.rssKb > 0 ? formatBytes(term.rssKb * 1024) : '';
                        return Material(
                          color: mew.cardSurface,
                          shape: RoundedRectangleBorder(
                            borderRadius: MewRadius.rMd,
                            side: BorderSide(color: mew.cardBorder, width: 0.85),
                          ),
                          clipBehavior: Clip.antiAlias,
                          child: Padding(
                            padding: const EdgeInsets.fromLTRB(12, 10, 10, 10),
                            child: Row(
                              crossAxisAlignment: CrossAxisAlignment.start,
                              children: [
                                Expanded(
                                  child: Column(
                                    crossAxisAlignment: CrossAxisAlignment.start,
                                    children: [
                                      Text(
                                        term.command.trim().isNotEmpty ? term.command.trim() : term.processId,
                                        maxLines: 2,
                                        overflow: TextOverflow.ellipsis,
                                        style: const TextStyle(
                                          fontFamily: 'monospace',
                                          fontFamilyFallback: ['Menlo', 'Courier'],
                                          fontSize: 12.5,
                                          fontWeight: FontWeight.w600,
                                        ),
                                      ),
                                      const SizedBox(height: 5),
                                      Wrap(
                                        spacing: 6,
                                        runSpacing: 4,
                                        children: [
                                          if (term.osPid > 0)
                                            MewPillBadge(
                                              label: 'PID ${term.osPid}',
                                              color: scheme.primary,
                                              compact: true,
                                            ),
                                          if (term.cpuPercent > 0)
                                            MewPillBadge(
                                              label: 'CPU ${term.cpuPercent.toStringAsFixed(1)}%',
                                              color: mew.warning,
                                              compact: true,
                                            ),
                                          if (memText.isNotEmpty)
                                            MewPillBadge(
                                              label: 'RAM $memText',
                                              color: scheme.onSurfaceVariant,
                                              compact: true,
                                            ),
                                        ],
                                      ),
                                      if (term.cwd.trim().isNotEmpty) ...[
                                        const SizedBox(height: 4),
                                        Text(
                                          term.cwd.trim(),
                                          maxLines: 1,
                                          overflow: TextOverflow.ellipsis,
                                          style: theme.textTheme.labelSmall?.copyWith(
                                            color: scheme.onSurfaceVariant,
                                            fontFamily: 'monospace',
                                          ),
                                        ),
                                      ],
                                    ],
                                  ),
                                ),
                                const SizedBox(width: 8),
                                OutlinedButton(
                                  style: OutlinedButton.styleFrom(
                                    foregroundColor: scheme.error,
                                    side: BorderSide(color: scheme.error.withValues(alpha: 0.45)),
                                    visualDensity: VisualDensity.compact,
                                    shape: const StadiumBorder(),
                                    padding: const EdgeInsets.symmetric(horizontal: 10),
                                  ),
                                  onPressed: killing || _cleaning ? null : () => unawaited(_terminate(term)),
                                  child: killing
                                      ? const SizedBox(
                                          width: 13,
                                          height: 13,
                                          child: CircularProgressIndicator(strokeWidth: 1.8),
                                        )
                                      : Text(t('终止', 'Kill')),
                                ),
                              ],
                            ),
                          ),
                        );
                      },
                    ),
            ),
            const SizedBox(height: 12),
            FilledButton.tonalIcon(
              key: const ValueKey('work-bg-terminals-clean'),
              onPressed: _cleaning || _loading || _terminals.isEmpty || _killingIds.isNotEmpty
                  ? null
                  : () => unawaited(_cleanAll()),
              icon: _cleaning
                  ? const SizedBox(width: 15, height: 15, child: CircularProgressIndicator(strokeWidth: 2))
                  : const Icon(Icons.cleaning_services_outlined, size: 17),
              label: Text(t('全部清理', 'Clean all')),
            ),
          ],
        ),
      ),
    );
  }
}

Color _sheetAgentColor(BuildContext context, WorkCodingEngine engine) =>
    workDeployAgentColor(context, WorkDeployAgent.fromEngineId(engine.id));

String _approvalPolicyLabel(WorkApprovalPolicy policy) => switch (policy) {
  WorkApprovalPolicy.plan => t('规划 (Plan)', 'Plan'),
  WorkApprovalPolicy.ask => t('审批 (Ask)', 'Ask'),
  WorkApprovalPolicy.sandboxAuto => t('沙箱自动 (Auto)', 'Sandbox Auto'),
  WorkApprovalPolicy.fullBypass => t('完全放行 (Bypass)', 'Full Bypass'),
};

String _vaultModeLabel(String mode) => switch (mode.trim().toLowerCase()) {
  'ram_only' || 'ram' => t('RAM 仅内存', 'RAM Only'),
  _ => t('机器加密密封', 'Machine-Sealed'),
};

String _formatUsdCost(double usd) {
  if (usd <= 0) return r'$0.00';
  if (usd < 0.01) return '\$${usd.toStringAsFixed(4)}';
  return '\$${usd.toStringAsFixed(usd < 1 ? 3 : 2)}';
}

/// Environment diagnostics sheet triggered by `/doctor` displaying the active
/// coding agent, CLI version, node endpoint, connectivity, zero-leak vault
/// bridge state, sandbox tier, permission policy, synced providers, and MCP servers.
Future<void> showWorkAgentDoctorSheet(
  BuildContext context, {
  required WorkAppState work,
  required WorkNode node,
  required WorkCodingEngine engine,
  WorkSessionController? controller,
  int syncedProviderCount = 0,
  List<String> configuredMcpIds = const [],
}) => showModalBottomSheet<void>(
  context: context,
  isScrollControlled: true,
  useSafeArea: true,
  showDragHandle: true,
  builder: (_) => _WorkAgentDoctorSheet(
    work: work,
    node: node,
    engine: engine,
    controller: controller,
    syncedProviderCount: syncedProviderCount,
    configuredMcpIds: configuredMcpIds,
  ),
);

class _WorkAgentDoctorSheet extends StatefulWidget {
  const _WorkAgentDoctorSheet({
    required this.work,
    required this.node,
    required this.engine,
    required this.controller,
    required this.syncedProviderCount,
    required this.configuredMcpIds,
  });

  final WorkAppState work;
  final WorkNode node;
  final WorkCodingEngine engine;
  final WorkSessionController? controller;
  final int syncedProviderCount;
  final List<String> configuredMcpIds;

  @override
  State<_WorkAgentDoctorSheet> createState() => _WorkAgentDoctorSheetState();
}

class _WorkAgentDoctorSheetState extends State<_WorkAgentDoctorSheet> {
  List<WorkMcpServerStatus> _mcpServers = const [];
  bool _loadingMcp = false;
  bool _refreshing = false;
  String? _mcpError;

  @override
  void initState() {
    super.initState();
    if (_isOnline && widget.controller != null) {
      unawaited(_fetchMcp());
    }
  }

  bool get _isOnline {
    final s = widget.work.connectionStateFor(widget.node.id);
    return s == WorkConnectionState.connected || s == WorkConnectionState.degradedSse;
  }

  WorkNode _liveNode() {
    for (final n in widget.work.nodes) {
      if (n.id == widget.node.id) return n;
    }
    return widget.node;
  }

  Future<void> _fetchMcp() async {
    final controller = widget.controller;
    if (controller == null || !_isOnline) return;
    setState(() {
      _loadingMcp = true;
      _mcpError = null;
    });
    try {
      final list = await controller.fetchMcpStatus();
      if (!mounted) return;
      setState(() {
        _mcpServers = list;
        _loadingMcp = false;
      });
    } catch (e) {
      if (!mounted) return;
      setState(() {
        _mcpError = '$e';
        _loadingMcp = false;
      });
    }
  }

  Future<void> _refresh() async {
    if (_refreshing) return;
    setState(() => _refreshing = true);
    try {
      if (_isOnline) {
        try {
          await widget.work.refreshNodeCapabilities(widget.node.id);
        } catch (_) {}
        if (widget.controller != null) {
          await _fetchMcp();
        }
      }
      if (!mounted) return;
      unawaited(HapticFeedback.lightImpact());
      toast(context, t('诊断状态已刷新', 'Diagnostics refreshed'));
    } finally {
      if (mounted) setState(() => _refreshing = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final maxHeight = MediaQuery.sizeOf(context).height * 0.82;
    final listenable = widget.controller == null ? widget.work : Listenable.merge([widget.work, widget.controller!]);

    return ConstrainedBox(
      key: const ValueKey('work-doctor-sheet'),
      constraints: BoxConstraints(maxHeight: maxHeight),
      child: ListenableBuilder(
        listenable: listenable,
        builder: (context, _) {
          final node = _liveNode();
          final connState = widget.work.connectionStateFor(node.id);
          final online = connState == WorkConnectionState.connected || connState == WorkConnectionState.degradedSse;
          final latency = widget.work.latencyFor(node.id) ?? node.latencyMs;
          final isClaude = widget.engine.id == WorkCodingEngine.claudeCode.id;
          final isOpenCode = widget.engine.id == WorkCodingEngine.openCode.id;
          final agentColor = _sheetAgentColor(context, widget.engine);
          final cliVer = node.activeAgentCliVersion.trim();
          final syncStatus = widget.work.syncStatusFor(node.id);
          final providerCount = syncStatus != null && syncStatus.providerCount > 0
              ? syncStatus.providerCount
              : (syncStatus != null && syncStatus.providers.isNotEmpty
                    ? syncStatus.providers.length
                    : widget.syncedProviderCount);
          final policy = widget.controller?.session.approvalPolicy ?? node.defaultApprovalPolicy;
          final tierColor = switch (node.securityTier) {
            WorkSecurityTier.tierS => mew.success,
            WorkSecurityTier.tierB => scheme.primary,
            WorkSecurityTier.tierC => mew.warning,
          };
          final statusColor = switch (connState) {
            WorkConnectionState.connected => mew.success,
            WorkConnectionState.degradedSse ||
            WorkConnectionState.connecting ||
            WorkConnectionState.handshaking ||
            WorkConnectionState.syncing ||
            WorkConnectionState.reconnecting => mew.warning,
            WorkConnectionState.error => scheme.error,
            WorkConnectionState.disconnected => scheme.outline,
          };
          final statusText = switch (connState) {
            WorkConnectionState.connected =>
              latency != null ? t('在线 · ${latency}ms', 'Online · ${latency}ms') : t('在线', 'Online'),
            WorkConnectionState.degradedSse =>
              latency != null ? t('SSE 降级 · ${latency}ms', 'SSE · ${latency}ms') : t('SSE 降级', 'SSE fallback'),
            WorkConnectionState.connecting ||
            WorkConnectionState.handshaking ||
            WorkConnectionState.syncing ||
            WorkConnectionState.reconnecting => t('连接中…', 'Connecting…'),
            WorkConnectionState.error => t('连接异常', 'Error'),
            WorkConnectionState.disconnected => t('离线', 'Offline'),
          };
          final vaultBridgeText = isClaude
              ? '${_vaultModeLabel(node.vaultMode)} · ANTHROPIC_BASE_URL (mht_v1)'
              : isOpenCode
              ? '${_vaultModeLabel(node.vaultMode)} · opencode.json / MEWHUB_SESSION_TOKEN'
              : '${_vaultModeLabel(node.vaultMode)}${syncStatus != null ? ' · Rev ${syncStatus.revision}' : ''}';

          return Padding(
            padding: EdgeInsets.fromLTRB(16, 0, 16, 16 + MediaQuery.paddingOf(context).bottom),
            child: Column(
              mainAxisSize: MainAxisSize.min,
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                Row(
                  children: [
                    Container(
                      width: 36,
                      height: 36,
                      decoration: BoxDecoration(
                        color: agentColor.withValues(alpha: 0.14),
                        shape: BoxShape.circle,
                        border: Border.all(color: agentColor.withValues(alpha: 0.34), width: 0.8),
                      ),
                      child: Icon(Icons.medical_services_outlined, size: 19, color: agentColor),
                    ),
                    const SizedBox(width: 10),
                    Expanded(
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        mainAxisSize: MainAxisSize.min,
                        children: [
                          Text(
                            t('环境诊断 (/doctor)', 'Environment Doctor (/doctor)'),
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: theme.textTheme.titleMedium?.copyWith(fontWeight: FontWeight.w800),
                          ),
                          Text(
                            '${node.name} · ${widget.engine.shortName}',
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: theme.textTheme.labelSmall?.copyWith(color: scheme.onSurfaceVariant),
                          ),
                        ],
                      ),
                    ),
                    IconButton(
                      tooltip: t('刷新状态', 'Refresh status'),
                      onPressed: _refreshing ? null : () => unawaited(_refresh()),
                      icon: const Icon(Icons.refresh_rounded, size: 20),
                    ),
                    IconButton(
                      tooltip: t('关闭', 'Close'),
                      onPressed: () => Navigator.of(context).pop(),
                      icon: const Icon(Icons.close_rounded, size: 20),
                    ),
                  ],
                ),
                const SizedBox(height: 12),
                Flexible(
                  child: SingleChildScrollView(
                    child: Column(
                      crossAxisAlignment: CrossAxisAlignment.stretch,
                      children: [
                        Container(
                          padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 6),
                          decoration: BoxDecoration(
                            color: mew.cardSurface,
                            borderRadius: MewRadius.rMd,
                            border: Border.all(color: mew.cardBorder, width: 0.85),
                          ),
                          child: Column(
                            children: [
                              _DoctorInfoRow(
                                label: t('活跃智能体', 'Active Agent'),
                                valueWidget: Wrap(
                                  spacing: 6,
                                  runSpacing: 4,
                                  alignment: WrapAlignment.end,
                                  children: [
                                    MewPillBadge(
                                      label: cliVer.isNotEmpty
                                          ? '${widget.engine.shortName} $cliVer'
                                          : widget.engine.shortName,
                                      color: agentColor,
                                      compact: true,
                                    ),
                                  ],
                                ),
                              ),
                              Divider(height: 1, color: mew.cardBorder.withValues(alpha: 0.65)),
                              _DoctorInfoRow(
                                label: t('节点端点', 'Endpoint'),
                                value: node.packVersion.trim().isNotEmpty
                                    ? '${node.endpointLabel} · ${formatCleanWorkVersion(node.packVersion)}'
                                    : node.endpointLabel,
                                monospace: true,
                              ),
                              Divider(height: 1, color: mew.cardBorder.withValues(alpha: 0.65)),
                              _DoctorInfoRow(
                                label: t('在线状态', 'Connection'),
                                valueWidget: MewPillBadge(label: statusText, color: statusColor, compact: true),
                              ),
                              Divider(height: 1, color: mew.cardBorder.withValues(alpha: 0.65)),
                              _DoctorInfoRow(
                                label: t('零泄露密钥桥', 'Zero-Leak Vault'),
                                value: vaultBridgeText,
                                valueColor: syncStatus?.locked == true ? mew.warning : mew.success,
                              ),
                              Divider(height: 1, color: mew.cardBorder.withValues(alpha: 0.65)),
                              _DoctorInfoRow(
                                label: t('安全沙箱等级', 'Sandbox Tier'),
                                valueWidget: MewPillBadge(
                                  label: node.securityTier.wire,
                                  color: tierColor,
                                  compact: true,
                                ),
                              ),
                              Divider(height: 1, color: mew.cardBorder.withValues(alpha: 0.65)),
                              _DoctorInfoRow(
                                label: t('当前权限策略', 'Permission Policy'),
                                value: _approvalPolicyLabel(policy),
                              ),
                              Divider(height: 1, color: mew.cardBorder.withValues(alpha: 0.65)),
                              _DoctorInfoRow(
                                label: t('已同步供应商', 'Synced Providers'),
                                value: syncStatus != null && syncStatus.totalKeyCount > 0
                                    ? t(
                                        '$providerCount 个（${syncStatus.totalKeyCount} 把密钥）',
                                        '$providerCount (${syncStatus.totalKeyCount} keys)',
                                      )
                                    : t('$providerCount 个', '$providerCount'),
                              ),
                            ],
                          ),
                        ),
                        const SizedBox(height: 12),
                        Container(
                          padding: const EdgeInsets.all(12),
                          decoration: BoxDecoration(
                            color: mew.cardSurface,
                            borderRadius: MewRadius.rMd,
                            border: Border.all(color: mew.cardBorder, width: 0.85),
                          ),
                          child: Column(
                            crossAxisAlignment: CrossAxisAlignment.stretch,
                            children: [
                              Row(
                                children: [
                                  Icon(Icons.extension_outlined, size: 16, color: scheme.primary),
                                  const SizedBox(width: 6),
                                  Expanded(
                                    child: Text(
                                      t('已挂载 MCP 服务', 'Mounted MCP Servers'),
                                      maxLines: 1,
                                      overflow: TextOverflow.ellipsis,
                                      style: theme.textTheme.labelLarge?.copyWith(fontWeight: FontWeight.w700),
                                    ),
                                  ),
                                  if (_loadingMcp)
                                    const SizedBox(
                                      width: 14,
                                      height: 14,
                                      child: CircularProgressIndicator(strokeWidth: 1.8),
                                    ),
                                ],
                              ),
                              const SizedBox(height: 8),
                              if (_mcpError != null)
                                Text(_mcpError!, style: theme.textTheme.bodySmall?.copyWith(color: scheme.error))
                              else if (_mcpServers.isNotEmpty)
                                Wrap(
                                  spacing: 6,
                                  runSpacing: 6,
                                  children: [
                                    for (final s in _mcpServers)
                                      MewPillBadge(
                                        label: s.tools.isNotEmpty ? '${s.name} (${s.tools.length})' : s.name,
                                        color: s.toolsError.trim().isNotEmpty ? scheme.error : mew.success,
                                        compact: true,
                                      ),
                                  ],
                                )
                              else if (!online)
                                Text(
                                  widget.configuredMcpIds.isNotEmpty
                                      ? t(
                                          '节点离线 · 已勾选 ${widget.configuredMcpIds.length} 个 MCP 配置',
                                          'Node offline · ${widget.configuredMcpIds.length} MCP configs selected',
                                        )
                                      : t('节点离线，暂无法探测实时 MCP 服务', 'Node offline; unable to probe live MCP servers'),
                                  style: theme.textTheme.bodySmall?.copyWith(color: scheme.onSurfaceVariant),
                                )
                              else if (widget.configuredMcpIds.isNotEmpty && widget.controller == null)
                                Wrap(
                                  spacing: 6,
                                  runSpacing: 6,
                                  children: [
                                    for (final id in widget.configuredMcpIds)
                                      MewPillBadge(label: id, color: scheme.onSurfaceVariant, compact: true),
                                  ],
                                )
                              else
                                Text(
                                  _loadingMcp
                                      ? t('正在探测 MCP 服务…', 'Probing MCP servers…')
                                      : t('当前会话未报告已挂载的 MCP 服务', 'No mounted MCP servers reported'),
                                  style: theme.textTheme.bodySmall?.copyWith(color: scheme.onSurfaceVariant),
                                ),
                            ],
                          ),
                        ),
                      ],
                    ),
                  ),
                ),
                const SizedBox(height: 12),
                FilledButton.tonalIcon(
                  key: const ValueKey('work-doctor-refresh-btn'),
                  onPressed: _refreshing ? null : () => unawaited(_refresh()),
                  icon: _refreshing
                      ? const SizedBox(width: 15, height: 15, child: CircularProgressIndicator(strokeWidth: 2))
                      : const Icon(Icons.refresh_rounded, size: 17),
                  label: Text(t('刷新状态', 'Refresh status'), maxLines: 1, overflow: TextOverflow.ellipsis),
                ),
              ],
            ),
          );
        },
      ),
    );
  }
}

class _DoctorInfoRow extends StatelessWidget {
  const _DoctorInfoRow({
    required this.label,
    this.value = '',
    this.valueWidget,
    this.valueColor,
    this.monospace = false,
  });

  final String label;
  final String value;
  final Widget? valueWidget;
  final Color? valueColor;
  final bool monospace;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    return Padding(
      padding: const EdgeInsets.symmetric(vertical: 9),
      child: Row(
        crossAxisAlignment: CrossAxisAlignment.center,
        children: [
          Text(
            label,
            style: theme.textTheme.bodySmall?.copyWith(color: scheme.onSurfaceVariant, fontWeight: FontWeight.w500),
          ),
          const SizedBox(width: 12),
          Expanded(
            child: Align(
              alignment: Alignment.centerRight,
              child:
                  valueWidget ??
                  Text(
                    value,
                    textAlign: TextAlign.right,
                    maxLines: 2,
                    overflow: TextOverflow.ellipsis,
                    style: theme.textTheme.bodySmall?.copyWith(
                      color: valueColor ?? scheme.onSurface,
                      fontWeight: FontWeight.w600,
                      fontFamily: monospace ? 'monospace' : null,
                    ),
                  ),
            ),
          ),
        ],
      ),
    );
  }
}

/// Token & cost telemetry sheet triggered by `/cost` displaying current session
/// input/output tokens, estimated USD cost, active model/provider route, and
/// total workspace usage across sessions on this node.
Future<void> showWorkSessionCostSheet(
  BuildContext context, {
  required WorkAppState work,
  required WorkNode node,
  required WorkCodingEngine engine,
  WorkSessionController? controller,
  required String modelLabel,
  String providerRoute = '',
}) => showModalBottomSheet<void>(
  context: context,
  isScrollControlled: true,
  useSafeArea: true,
  showDragHandle: true,
  builder: (_) => _WorkSessionCostSheet(
    work: work,
    node: node,
    engine: engine,
    controller: controller,
    modelLabel: modelLabel,
    providerRoute: providerRoute,
  ),
);

class _WorkSessionCostSheet extends StatelessWidget {
  const _WorkSessionCostSheet({
    required this.work,
    required this.node,
    required this.engine,
    required this.controller,
    required this.modelLabel,
    required this.providerRoute,
  });

  final WorkAppState work;
  final WorkNode node;
  final WorkCodingEngine engine;
  final WorkSessionController? controller;
  final String modelLabel;
  final String providerRoute;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final maxHeight = MediaQuery.sizeOf(context).height * 0.80;
    final agentColor = _sheetAgentColor(context, engine);
    final listenable = controller == null ? work : Listenable.merge([work, controller!]);

    return ConstrainedBox(
      key: const ValueKey('work-cost-sheet'),
      constraints: BoxConstraints(maxHeight: maxHeight),
      child: ListenableBuilder(
        listenable: listenable,
        builder: (context, _) {
          WorkNode liveNode = node;
          for (final n in work.nodes) {
            if (n.id == node.id) {
              liveNode = n;
              break;
            }
          }
          final session = controller?.session ?? work.activeSession;
          final sessionIn = session?.totalInputTokens ?? 0;
          final sessionOut = session?.totalOutputTokens ?? 0;
          final sessionUsd = session?.estimatedUsd ?? 0.0;
          final tier = session?.executionTier ?? liveNode.defaultExecutionTier;
          final effort = WorkReasoningEffort.displayEffortForEngine(
            session?.reasoningEffort ?? liveNode.defaultReasoningEffort,
            tier,
            engine.id,
          );

          final nodeSessions = work.sessionsForNode(liveNode.id);
          var nodeIn = 0;
          var nodeOut = 0;
          var nodeUsd = 0.0;
          for (final s in nodeSessions) {
            nodeIn += s.totalInputTokens;
            nodeOut += s.totalOutputTokens;
            nodeUsd += s.estimatedUsd;
          }

          return Padding(
            padding: EdgeInsets.fromLTRB(16, 0, 16, 16 + MediaQuery.paddingOf(context).bottom),
            child: Column(
              mainAxisSize: MainAxisSize.min,
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                Row(
                  children: [
                    Container(
                      width: 36,
                      height: 36,
                      decoration: BoxDecoration(
                        color: agentColor.withValues(alpha: 0.14),
                        shape: BoxShape.circle,
                        border: Border.all(color: agentColor.withValues(alpha: 0.34), width: 0.8),
                      ),
                      child: Icon(Icons.payments_outlined, size: 19, color: agentColor),
                    ),
                    const SizedBox(width: 10),
                    Expanded(
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        mainAxisSize: MainAxisSize.min,
                        children: [
                          Text(
                            t('费用与用量 (/cost)', 'Cost & Usage (/cost)'),
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: theme.textTheme.titleMedium?.copyWith(fontWeight: FontWeight.w800),
                          ),
                          Text(
                            '${liveNode.name} · ${engine.shortName}',
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: theme.textTheme.labelSmall?.copyWith(color: scheme.onSurfaceVariant),
                          ),
                        ],
                      ),
                    ),
                    IconButton(
                      tooltip: t('关闭', 'Close'),
                      onPressed: () => Navigator.of(context).pop(),
                      icon: const Icon(Icons.close_rounded, size: 20),
                    ),
                  ],
                ),
                const SizedBox(height: 12),
                Flexible(
                  child: SingleChildScrollView(
                    child: Column(
                      crossAxisAlignment: CrossAxisAlignment.stretch,
                      children: [
                        Text(
                          t('当前会话用量', 'Current Session'),
                          style: theme.textTheme.labelMedium?.copyWith(
                            color: scheme.onSurfaceVariant,
                            fontWeight: FontWeight.w700,
                          ),
                        ),
                        const SizedBox(height: 6),
                        Row(
                          children: [
                            Expanded(
                              child: _CostMetricTile(
                                label: t('输入 Token', 'Input Tokens'),
                                value: formatTokens(sessionIn),
                              ),
                            ),
                            const SizedBox(width: 8),
                            Expanded(
                              child: _CostMetricTile(
                                label: t('输出 Token', 'Output Tokens'),
                                value: formatTokens(sessionOut),
                              ),
                            ),
                          ],
                        ),
                        const SizedBox(height: 8),
                        Row(
                          children: [
                            Expanded(
                              child: _CostMetricTile(
                                label: t('合计 Token', 'Total Tokens'),
                                value: formatTokens(sessionIn + sessionOut),
                              ),
                            ),
                            const SizedBox(width: 8),
                            Expanded(
                              child: _CostMetricTile(
                                label: t('估算费用', 'Estimated Cost'),
                                value: _formatUsdCost(sessionUsd),
                                accentColor: agentColor,
                              ),
                            ),
                          ],
                        ),
                        const SizedBox(height: 12),
                        Container(
                          padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 6),
                          decoration: BoxDecoration(
                            color: mew.cardSurface,
                            borderRadius: MewRadius.rMd,
                            border: Border.all(color: mew.cardBorder, width: 0.85),
                          ),
                          child: Column(
                            children: [
                              _DoctorInfoRow(label: t('当前模型', 'Active Model'), value: modelLabel),
                              if (providerRoute.trim().isNotEmpty) ...[
                                Divider(height: 1, color: mew.cardBorder.withValues(alpha: 0.65)),
                                _DoctorInfoRow(label: t('供应商路由', 'Provider Route'), value: providerRoute.trim()),
                              ],
                              Divider(height: 1, color: mew.cardBorder.withValues(alpha: 0.65)),
                              _DoctorInfoRow(
                                label: t('执行引擎 / 推理', 'Engine / Effort'),
                                valueWidget: Wrap(
                                  spacing: 6,
                                  runSpacing: 4,
                                  alignment: WrapAlignment.end,
                                  children: [
                                    MewPillBadge(label: engine.shortName, color: agentColor, compact: true),
                                    MewPillBadge(label: effort.label, color: scheme.onSurfaceVariant, compact: true),
                                    if (engine.supportsMultiAgentSwitch && tier == WorkExecutionTier.ultra)
                                      MewPillBadge(
                                        label: '✦ ${engine.multiAgentModeName}',
                                        color: const Color(0xFFB35F2C),
                                        compact: true,
                                      ),
                                  ],
                                ),
                              ),
                            ],
                          ),
                        ),
                        const SizedBox(height: 12),
                        Container(
                          padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 6),
                          decoration: BoxDecoration(
                            color: mew.cardSurface,
                            borderRadius: MewRadius.rMd,
                            border: Border.all(color: mew.cardBorder, width: 0.85),
                          ),
                          child: Column(
                            children: [
                              _DoctorInfoRow(label: t('节点累计会话', 'Node Sessions'), value: '${nodeSessions.length}'),
                              Divider(height: 1, color: mew.cardBorder.withValues(alpha: 0.65)),
                              _DoctorInfoRow(
                                label: t('节点累计 Token', 'Node Total Tokens'),
                                value: t(
                                  '${formatTokens(nodeIn + nodeOut)}（入 ${formatTokens(nodeIn)} / 出 ${formatTokens(nodeOut)}）',
                                  '${formatTokens(nodeIn + nodeOut)} (in ${formatTokens(nodeIn)} / out ${formatTokens(nodeOut)})',
                                ),
                              ),
                              Divider(height: 1, color: mew.cardBorder.withValues(alpha: 0.65)),
                              _DoctorInfoRow(
                                label: t('节点累计估算费用', 'Node Est. Total'),
                                value: _formatUsdCost(nodeUsd),
                                valueColor: agentColor,
                              ),
                              if (liveNode.budgetTurnUsd > 0 || liveNode.budgetDailyUsd > 0) ...[
                                Divider(height: 1, color: mew.cardBorder.withValues(alpha: 0.65)),
                                _DoctorInfoRow(
                                  label: t('预算上限', 'Budget Limits'),
                                  value: [
                                    if (liveNode.budgetTurnUsd > 0)
                                      t(
                                        '单轮 ${_formatUsdCost(liveNode.budgetTurnUsd)}',
                                        'Turn ${_formatUsdCost(liveNode.budgetTurnUsd)}',
                                      ),
                                    if (liveNode.budgetDailyUsd > 0)
                                      t(
                                        '每日 ${_formatUsdCost(liveNode.budgetDailyUsd)}',
                                        'Daily ${_formatUsdCost(liveNode.budgetDailyUsd)}',
                                      ),
                                  ].join(' · '),
                                ),
                              ],
                            ],
                          ),
                        ),
                      ],
                    ),
                  ),
                ),
              ],
            ),
          );
        },
      ),
    );
  }
}

class _CostMetricTile extends StatelessWidget {
  const _CostMetricTile({required this.label, required this.value, this.accentColor});

  final String label;
  final String value;
  final Color? accentColor;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 10),
      decoration: BoxDecoration(
        color: mew.cardSurface,
        borderRadius: MewRadius.rMd,
        border: Border.all(color: mew.cardBorder, width: 0.85),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        mainAxisSize: MainAxisSize.min,
        children: [
          Text(
            label,
            maxLines: 1,
            overflow: TextOverflow.ellipsis,
            style: theme.textTheme.labelSmall?.copyWith(color: scheme.onSurfaceVariant),
          ),
          const SizedBox(height: 3),
          Text(
            value,
            maxLines: 1,
            overflow: TextOverflow.ellipsis,
            style: theme.textTheme.titleMedium?.copyWith(
              fontWeight: FontWeight.w800,
              color: accentColor ?? scheme.onSurface,
              fontFeatures: const [FontFeature.tabularFigures()],
            ),
          ),
        ],
      ),
    );
  }
}
