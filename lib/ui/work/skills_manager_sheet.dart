import 'dart:async';

import 'package:flutter/material.dart';

import '../../core/i18n.dart';
import '../../core/net.dart';
import '../../work/work.dart';
import '../theme.dart';
import '../widgets/common.dart';
import '../widgets/markdown_view.dart';
import 'work_node_detail_page.dart';
import 'work_ssh_deploy_sheet.dart';

/// Opens the remote Skills Manager sheet allowing search, source filtering,
/// enable/disable toggles, SKILL.md preview, composer insertion, and custom skill CRUD.
Future<void> showSkillsManagerSheet(
  BuildContext context, {
  required WorkAppState work,
  String? workspaceId,
  ValueChanged<String>? onInsertSkill,
}) {
  FocusManager.instance.primaryFocus?.unfocus();
  final width = MediaQuery.sizeOf(context).width;
  if (width >= 900) {
    return showDialog<void>(
      context: context,
      builder: (dialogCtx) => Dialog(
        insetPadding: const EdgeInsets.symmetric(horizontal: 24, vertical: 28),
        clipBehavior: Clip.antiAlias,
        shape: const RoundedRectangleBorder(borderRadius: MewRadius.rXl),
        child: ConstrainedBox(
          constraints: BoxConstraints(maxWidth: 660, maxHeight: MediaQuery.sizeOf(dialogCtx).height * 0.85),
          child: Padding(
            padding: const EdgeInsets.only(top: 12),
            child: _SkillsManagerSheet(
              work: work,
              workspaceId: workspaceId,
              onInsertSkill: onInsertSkill,
              isDialog: true,
            ),
          ),
        ),
      ),
    );
  }
  return showModalBottomSheet<void>(
    context: context,
    isScrollControlled: true,
    useSafeArea: true,
    showDragHandle: true,
    builder: (sheetCtx) => _SkillsManagerSheet(work: work, workspaceId: workspaceId, onInsertSkill: onInsertSkill),
  );
}

class _SkillsManagerSheet extends StatefulWidget {
  const _SkillsManagerSheet({required this.work, this.workspaceId, this.onInsertSkill, this.isDialog = false});

  final WorkAppState work;
  final String? workspaceId;
  final ValueChanged<String>? onInsertSkill;
  final bool isDialog;

  @override
  State<_SkillsManagerSheet> createState() => _SkillsManagerSheetState();
}

class _SkillsManagerSheetState extends State<_SkillsManagerSheet> {
  final _searchCtrl = TextEditingController();
  List<WorkSkillInfo> _skills = const [];
  String _sourceFilter = 'all';
  bool _loading = false;
  bool _upgradeRequired = false;
  bool _upgrading = false;
  String? _error;
  final Set<String> _busySlugs = <String>{};

  WorkTransportClient? get _transport {
    final node = widget.work.activeNode;
    if (node == null) return null;
    final tClient = widget.work.transportForNode(node.id);
    return (tClient != null && tClient.isConnected) ? tClient : null;
  }

  @override
  void initState() {
    super.initState();
    _skills = List<WorkSkillInfo>.of(widget.work.activeSkills);
    _searchCtrl.addListener(() {
      if (mounted) setState(() {});
    });
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted) unawaited(_load());
    });
  }

  @override
  void dispose() {
    _searchCtrl.dispose();
    super.dispose();
  }

  Future<void> _load() async {
    final transport = _transport;
    if (transport == null) {
      setState(() {
        _skills = List<WorkSkillInfo>.of(widget.work.activeSkills);
        _upgradeRequired = false;
        _error = null;
      });
      return;
    }
    setState(() {
      _loading = true;
      _upgradeRequired = false;
      _error = null;
    });
    try {
      final fetched = await transport.listSkills(workspaceId: widget.workspaceId);
      if (!mounted) return;
      setState(() => _skills = fetched);
      unawaited(widget.work.refreshActiveSkills(workspaceId: widget.workspaceId));
    } catch (e) {
      if (!mounted) return;
      if (_isSkillsNotFoundError(e)) {
        setState(() {
          _upgradeRequired = true;
          _error = null;
        });
      } else {
        setState(() => _error = '$e');
      }
    } finally {
      if (mounted) setState(() => _loading = false);
    }
  }

  Future<void> _triggerUpgrade() async {
    final node = widget.work.activeNode;
    if (node == null || _upgrading) return;
    setState(() => _upgrading = true);
    try {
      await widget.work.triggerNodeUpgrade(node.id);
      if (!mounted) return;
      toast(context, t('已下发远端热更任务，更新完成后点击重试', 'Remote upgrade started — retry once finished'));
    } catch (e) {
      if (mounted) toast(context, t('触发更新失败：$e', 'Upgrade failed: $e'), error: true);
    } finally {
      if (mounted) setState(() => _upgrading = false);
    }
  }

  void _openNodeSettings() {
    final node = widget.work.activeNode;
    if (node == null) return;
    final navigator = Navigator.of(context);
    navigator.pop();
    unawaited(navigator.push(MaterialPageRoute<void>(builder: (_) => WorkNodeDetailPage(nodeId: node.id))));
  }

  Future<void> _toggleEnabled(WorkSkillInfo skill, bool enabled) async {
    final transport = _transport;
    if (transport == null) {
      toast(context, t('节点离线，无法更新 Skill 状态', 'Node offline; cannot update skill'), error: true);
      return;
    }
    if (_busySlugs.contains(skill.slug)) return;
    final previous = _skills;
    setState(() {
      _busySlugs.add(skill.slug);
      _skills = [for (final s in _skills) s.slug == skill.slug ? s.copyWith(enabled: enabled) : s];
    });
    try {
      final updated = await transport.updateSkill(skill.slug, enabled: enabled);
      if (!mounted) return;
      setState(() {
        _skills = [for (final s in _skills) s.slug == updated.slug ? updated : s];
      });
      unawaited(widget.work.refreshActiveSkills(workspaceId: widget.workspaceId));
    } catch (e) {
      if (mounted) {
        setState(() => _skills = previous);
        toast(context, '$e', error: true);
      }
    } finally {
      if (mounted) setState(() => _busySlugs.remove(skill.slug));
    }
  }

  Future<void> _createOrEditSkill({WorkSkillInfo? existing}) async {
    FocusManager.instance.primaryFocus?.unfocus();
    final transport = _transport;
    if (transport == null) {
      toast(context, t('节点离线，无法保存自定义 Skill', 'Node offline; cannot save skill'), error: true);
      return;
    }
    final result = await showDialog<_SkillFormResult>(
      context: context,
      builder: (_) => _SkillEditorDialog(existing: existing),
    );
    if (result == null || !mounted) return;
    try {
      final saved = existing == null
          ? await transport.createSkill(
              slug: result.slug,
              name: result.name,
              description: result.description,
              content: result.content,
            )
          : await transport.updateSkill(
              existing.slug,
              name: result.name,
              description: result.description,
              content: result.content,
            );
      if (!mounted) return;
      setState(() {
        final idx = _skills.indexWhere((s) => s.slug == saved.slug);
        if (idx >= 0) {
          final copy = List<WorkSkillInfo>.of(_skills);
          copy[idx] = saved;
          _skills = copy;
        } else {
          _skills = [saved, ..._skills];
        }
      });
      unawaited(widget.work.refreshActiveSkills(workspaceId: widget.workspaceId));
      toast(context, existing == null ? t('已创建 Skill', 'Skill created') : t('已更新 Skill', 'Skill updated'));
    } catch (e) {
      if (mounted) toast(context, '$e', error: true);
    }
  }

  Future<void> _deleteSkill(WorkSkillInfo skill) async {
    FocusManager.instance.primaryFocus?.unfocus();
    final transport = _transport;
    if (transport == null) return;
    final ok = await confirm(
      context,
      t('删除 Skill「${skill.name}」？', 'Delete skill "${skill.name}"?'),
      message: t('删除后无法从远端节点恢复（/${skill.slug}）。', 'This permanently removes /${skill.slug} from the node.'),
      ok: t('删除', 'Delete'),
      destructive: true,
    );
    if (!ok || !mounted) return;
    try {
      await transport.deleteSkill(skill.slug);
      if (!mounted) return;
      setState(() => _skills = _skills.where((s) => s.slug != skill.slug).toList());
      unawaited(widget.work.refreshActiveSkills(workspaceId: widget.workspaceId));
      toast(context, t('已删除 /${skill.slug}', 'Deleted /${skill.slug}'));
    } catch (e) {
      if (mounted) toast(context, '$e', error: true);
    }
  }

  Future<void> _previewSkill(WorkSkillInfo skill) async {
    FocusManager.instance.primaryFocus?.unfocus();
    await showModalBottomSheet<void>(
      context: context,
      isScrollControlled: true,
      useSafeArea: true,
      showDragHandle: true,
      builder: (ctx) => _SkillPreviewSheet(
        skill: skill,
        onInsert: widget.onInsertSkill == null
            ? null
            : () {
                Navigator.of(ctx).pop();
                Navigator.of(context).pop();
                widget.onInsertSkill!('/${skill.slug} ');
              },
      ),
    );
  }

  List<WorkSkillInfo> get _filteredSkills {
    final q = _searchCtrl.text.trim().toLowerCase();
    return _skills.where((s) {
      if (_sourceFilter != 'all' && _normalizeSource(s.source) != _sourceFilter) return false;
      if (q.isEmpty) return true;
      return s.slug.toLowerCase().contains(q) ||
          s.name.toLowerCase().contains(q) ||
          s.description.toLowerCase().contains(q) ||
          s.source.toLowerCase().contains(q);
    }).toList();
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final filtered = _filteredSkills;
    final isOnline = _transport != null;
    final maxHeight = widget.isDialog
        ? MediaQuery.sizeOf(context).height * 0.80
        : MediaQuery.sizeOf(context).height * 0.88;

    return SizedBox(
      height: maxHeight,
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          Padding(
            padding: const EdgeInsets.fromLTRB(16, 0, 8, 8),
            child: Row(
              children: [
                IconBadge(Icons.auto_fix_high_rounded, size: 32, iconSize: 17, color: scheme.primary),
                const SizedBox(width: 10),
                Expanded(
                  child: Row(
                    children: [
                      Flexible(
                        child: Text(
                          t('Skills 技能管理', 'Skills Manager'),
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: theme.textTheme.titleMedium?.copyWith(fontWeight: FontWeight.w700),
                        ),
                      ),
                      const SizedBox(width: 6),
                      MewPillBadge(label: '${_skills.length}', color: scheme.primary, compact: true),
                    ],
                  ),
                ),
                IconButton(
                  tooltip: t('刷新列表', 'Refresh'),
                  onPressed: _loading ? null : () => unawaited(_load()),
                  icon: _loading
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
          Padding(
            padding: const EdgeInsets.fromLTRB(14, 0, 14, 8),
            child: Row(
              children: [
                Expanded(
                  child: TextField(
                    key: const ValueKey('skills-search-input'),
                    controller: _searchCtrl,
                    autofocus: false,
                    decoration: InputDecoration(
                      isDense: true,
                      prefixIcon: const Icon(Icons.search_rounded, size: 18),
                      hintText: t('搜索技能名称或 /slug…', 'Search skills or /slug…'),
                      contentPadding: const EdgeInsets.symmetric(horizontal: 12, vertical: 10),
                      border: OutlineInputBorder(borderRadius: MewRadius.rPill),
                      suffixIcon: _searchCtrl.text.isNotEmpty
                          ? IconButton(
                              iconSize: 16,
                              onPressed: () => _searchCtrl.clear(),
                              icon: const Icon(Icons.clear_rounded),
                            )
                          : null,
                    ),
                  ),
                ),
                const SizedBox(width: 8),
                FilledButton.tonalIcon(
                  key: const ValueKey('skills-create-btn'),
                  style: FilledButton.styleFrom(
                    visualDensity: VisualDensity.compact,
                    shape: const StadiumBorder(),
                    padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 10),
                  ),
                  onPressed: (isOnline && !_upgradeRequired) ? () => unawaited(_createOrEditSkill()) : null,
                  icon: const Icon(Icons.add_rounded, size: 16),
                  label: Text(
                    t('新建 Skill', 'New'),
                    style: const TextStyle(fontSize: 12.5, fontWeight: FontWeight.w600),
                  ),
                ),
              ],
            ),
          ),
          SizedBox(
            height: 36,
            child: ListView(
              scrollDirection: Axis.horizontal,
              padding: const EdgeInsets.symmetric(horizontal: 14),
              children: [
                for (final (id, label) in [
                  ('all', t('全部', 'All')),
                  ('vault', 'Vault'),
                  ('project', t('项目', 'Project')),
                  ('codex', 'Codex CLI'),
                  ('claude', 'Claude Code'),
                  ('opencode', 'OpenCode'),
                  ('custom', t('自定义', 'Custom')),
                ]) ...[
                  ChoiceChip(
                    visualDensity: VisualDensity.compact,
                    selected: _sourceFilter == id,
                    label: Text(label, style: const TextStyle(fontSize: 12)),
                    onSelected: (_) => setState(() => _sourceFilter = id),
                  ),
                  const SizedBox(width: 6),
                ],
              ],
            ),
          ),
          const SizedBox(height: 6),
          const Divider(height: 1),
          if (!isOnline)
            Padding(
              padding: const EdgeInsets.fromLTRB(14, 10, 14, 0),
              child: MewPillBadge(
                label: t('节点离线 · 仅显示已缓存技能', 'Node offline · showing cached skills'),
                icon: Icons.cloud_off_rounded,
                color: mew.warning,
              ),
            ),
          if (_error != null && !_upgradeRequired)
            Padding(
              padding: const EdgeInsets.fromLTRB(14, 10, 14, 0),
              child: Text(_error!, style: theme.textTheme.bodySmall?.copyWith(color: scheme.error)),
            ),
          Expanded(
            child: _loading && _skills.isEmpty
                ? const Center(child: CircularProgressIndicator())
                : _upgradeRequired
                ? SingleChildScrollView(
                    padding: const EdgeInsets.all(16),
                    child: _ServerUpgradeNeededCard(
                      upgrading: _upgrading,
                      onUpgrade: widget.work.activeNode == null ? null : () => unawaited(_triggerUpgrade()),
                      onOpenNodeSettings: widget.work.activeNode == null ? null : _openNodeSettings,
                      onRetry: () => unawaited(_load()),
                    ),
                  )
                : filtered.isEmpty
                ? EmptyState(
                    icon: Icons.extension_outlined,
                    title: t('没有匹配的 Skill', 'No matching skills'),
                    subtitle: t(
                      '可尝试调整筛选条件，或点击右上角「+ 新建 Skill」创建自定义指令集。',
                      'Adjust your search filter or create a custom skill.',
                    ),
                  )
                : ListView.separated(
                    padding: const EdgeInsets.fromLTRB(14, 10, 14, 24),
                    itemCount: filtered.length,
                    separatorBuilder: (_, _) => const SizedBox(height: 8),
                    itemBuilder: (context, index) {
                      final skill = filtered[index];
                      return _SkillCard(
                        skill: skill,
                        busy: _busySlugs.contains(skill.slug),
                        onTap: () => unawaited(_previewSkill(skill)),
                        onToggle: isOnline ? (v) => unawaited(_toggleEnabled(skill, v)) : null,
                        onInsert: widget.onInsertSkill == null
                            ? null
                            : () {
                                Navigator.of(context).pop();
                                widget.onInsertSkill!('/${skill.slug} ');
                              },
                        onEdit: skill.editable && isOnline
                            ? () => unawaited(_createOrEditSkill(existing: skill))
                            : null,
                        onDelete: skill.editable && isOnline ? () => unawaited(_deleteSkill(skill)) : null,
                      );
                    },
                  ),
          ),
        ],
      ),
    );
  }
}

bool _isSkillsNotFoundError(Object error) {
  if (error is ApiException && error.status == 404) return true;
  return error.toString().contains('404');
}

class _ServerUpgradeNeededCard extends StatelessWidget {
  const _ServerUpgradeNeededCard({
    required this.upgrading,
    required this.onUpgrade,
    required this.onOpenNodeSettings,
    required this.onRetry,
  });

  final bool upgrading;
  final VoidCallback? onUpgrade;
  final VoidCallback? onOpenNodeSettings;
  final VoidCallback onRetry;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);

    return MewCard(
      key: const ValueKey('skills-upgrade-needed-card'),
      borderRadius: MewRadius.rLg,
      borderColor: mew.warning.withValues(alpha: 0.45),
      padding: const EdgeInsets.all(20),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          Row(
            children: [
              IconBadge(Icons.system_update_alt_rounded, size: 40, iconSize: 21, color: mew.warning),
              const SizedBox(width: 12),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(
                      t('需要升级远端服务器', 'Server upgrade required'),
                      style: theme.textTheme.titleMedium?.copyWith(fontWeight: FontWeight.w700),
                    ),
                    const SizedBox(height: 2),
                    Text(
                      t('缺少 /api/v1/skills 接口', 'Missing /api/v1/skills endpoint'),
                      style: theme.textTheme.labelSmall?.copyWith(
                        fontFamily: 'monospace',
                        color: mew.warning,
                        fontWeight: FontWeight.w600,
                      ),
                    ),
                  ],
                ),
              ),
            ],
          ),
          const SizedBox(height: 12),
          Text(
            t(
              '当前远端节点的 mewhubd 版本较旧，尚未支持 Skills 技能管理功能。一键更新到最新版拓展包后即可使用。',
              'The remote node is running an outdated mewhubd without Skills API support. Upgrade to the latest WorkPack to enable Skills management.',
            ),
            style: theme.textTheme.bodySmall?.copyWith(color: scheme.onSurfaceVariant, height: 1.5),
          ),
          const SizedBox(height: 16),
          Wrap(
            spacing: 8,
            runSpacing: 8,
            children: [
              FilledButton.icon(
                key: const ValueKey('skills-upgrade-server-btn'),
                onPressed: upgrading ? null : onUpgrade,
                icon: upgrading
                    ? const SizedBox(
                        width: 15,
                        height: 15,
                        child: CircularProgressIndicator(strokeWidth: 2, color: Colors.white),
                      )
                    : const Icon(Icons.system_update_alt_rounded, size: 17),
                label: Text(t('一键更新服务器', 'Update server')),
              ),
              OutlinedButton.icon(
                key: const ValueKey('skills-node-settings-btn'),
                onPressed: onOpenNodeSettings,
                icon: const Icon(Icons.settings_outlined, size: 17),
                label: Text(t('节点设置', 'Node settings')),
              ),
              TextButton.icon(
                key: const ValueKey('skills-retry-btn'),
                onPressed: onRetry,
                icon: const Icon(Icons.refresh_rounded, size: 17),
                label: Text(t('重试', 'Retry')),
              ),
            ],
          ),
        ],
      ),
    );
  }
}

class _SkillCard extends StatelessWidget {
  const _SkillCard({
    required this.skill,
    required this.busy,
    required this.onTap,
    this.onToggle,
    this.onInsert,
    this.onEdit,
    this.onDelete,
  });

  final WorkSkillInfo skill;
  final bool busy;
  final VoidCallback onTap;
  final ValueChanged<bool>? onToggle;
  final VoidCallback? onInsert;
  final VoidCallback? onEdit;
  final VoidCallback? onDelete;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final (sourceLabel, sourceColor) = _sourceMeta(context, skill.source, scheme, mew);

    return MewCard(
      key: ValueKey('skill-card-${skill.slug}'),
      onTap: onTap,
      borderRadius: MewRadius.rMd,
      padding: const EdgeInsets.fromLTRB(13, 10, 10, 10),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          Row(
            children: [
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Wrap(
                      spacing: 6,
                      runSpacing: 4,
                      crossAxisAlignment: WrapCrossAlignment.center,
                      children: [
                        Text(skill.name, style: theme.textTheme.titleSmall?.copyWith(fontWeight: FontWeight.w700)),
                        MewPillBadge(label: sourceLabel, color: sourceColor, compact: true),
                      ],
                    ),
                    const SizedBox(height: 2),
                    Text(
                      '/${skill.slug}',
                      style: theme.textTheme.labelSmall?.copyWith(
                        fontFamily: 'monospace',
                        fontFamilyFallback: const ['Menlo', 'Courier'],
                        color: scheme.primary,
                      ),
                    ),
                  ],
                ),
              ),
              if (busy)
                const Padding(
                  padding: EdgeInsets.symmetric(horizontal: 12),
                  child: SizedBox(width: 16, height: 16, child: CircularProgressIndicator(strokeWidth: 2)),
                )
              else
                Switch.adaptive(key: ValueKey('skill-toggle-${skill.slug}'), value: skill.enabled, onChanged: onToggle),
            ],
          ),
          if (skill.description.trim().isNotEmpty) ...[
            const SizedBox(height: 5),
            Text(
              skill.description.trim(),
              maxLines: 2,
              overflow: TextOverflow.ellipsis,
              style: theme.textTheme.bodySmall?.copyWith(color: scheme.onSurfaceVariant, height: 1.38),
            ),
          ],
          const SizedBox(height: 8),
          Wrap(
            spacing: 6,
            runSpacing: 6,
            crossAxisAlignment: WrapCrossAlignment.center,
            children: [
              if (onInsert != null)
                FilledButton.tonalIcon(
                  key: ValueKey('skill-insert-${skill.slug}'),
                  style: FilledButton.styleFrom(
                    visualDensity: VisualDensity.compact,
                    shape: const StadiumBorder(),
                    padding: const EdgeInsets.symmetric(horizontal: 11),
                  ),
                  onPressed: onInsert,
                  icon: const Icon(Icons.input_rounded, size: 15),
                  label: Text(t('引用到输入框', 'Insert'), style: const TextStyle(fontSize: 12)),
                ),
              TextButton.icon(
                style: TextButton.styleFrom(
                  visualDensity: VisualDensity.compact,
                  padding: const EdgeInsets.symmetric(horizontal: 8),
                ),
                onPressed: onTap,
                icon: const Icon(Icons.description_outlined, size: 15),
                label: Text(t('预览', 'Preview'), style: const TextStyle(fontSize: 12)),
              ),
              if (onEdit != null)
                IconButton(
                  key: ValueKey('skill-edit-${skill.slug}'),
                  tooltip: t('编辑 Skill', 'Edit skill'),
                  visualDensity: VisualDensity.compact,
                  iconSize: 18,
                  onPressed: onEdit,
                  icon: Icon(Icons.edit_outlined, color: scheme.onSurfaceVariant),
                ),
              if (onDelete != null)
                IconButton(
                  key: ValueKey('skill-delete-${skill.slug}'),
                  tooltip: t('删除 Skill', 'Delete skill'),
                  visualDensity: VisualDensity.compact,
                  iconSize: 18,
                  onPressed: onDelete,
                  icon: Icon(Icons.delete_outline_rounded, color: scheme.error),
                ),
            ],
          ),
        ],
      ),
    );
  }
}

class _SkillPreviewSheet extends StatelessWidget {
  const _SkillPreviewSheet({required this.skill, this.onInsert});

  final WorkSkillInfo skill;
  final VoidCallback? onInsert;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final (sourceLabel, sourceColor) = _sourceMeta(context, skill.source, scheme, mew);

    return DraggableScrollableSheet(
      expand: false,
      initialChildSize: 0.78,
      maxChildSize: 0.96,
      minChildSize: 0.45,
      builder: (ctx, scroll) => Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          Padding(
            padding: const EdgeInsets.fromLTRB(18, 0, 10, 8),
            child: Row(
              children: [
                Expanded(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Wrap(
                        spacing: 6,
                        runSpacing: 4,
                        crossAxisAlignment: WrapCrossAlignment.center,
                        children: [
                          Text(skill.name, style: theme.textTheme.titleMedium?.copyWith(fontWeight: FontWeight.w700)),
                          MewPillBadge(label: sourceLabel, color: sourceColor, compact: true),
                        ],
                      ),
                      Text(
                        skill.path.isNotEmpty ? skill.path : '/${skill.slug}',
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: theme.textTheme.labelSmall?.copyWith(
                          fontFamily: 'monospace',
                          color: scheme.onSurfaceVariant,
                        ),
                      ),
                    ],
                  ),
                ),
                if (skill.content.isNotEmpty)
                  IconButton(
                    tooltip: t('复制 SKILL.md', 'Copy SKILL.md'),
                    onPressed: () => unawaited(copyText(ctx, skill.content)),
                    icon: const Icon(Icons.copy_rounded, size: 19),
                  ),
                IconButton(
                  tooltip: t('关闭', 'Close'),
                  onPressed: () => Navigator.of(ctx).pop(),
                  icon: const Icon(Icons.close_rounded, size: 20),
                ),
              ],
            ),
          ),
          const Divider(height: 1),
          Expanded(
            child: SingleChildScrollView(
              controller: scroll,
              padding: const EdgeInsets.all(16),
              child: skill.content.trim().isEmpty
                  ? Text(
                      skill.description.isNotEmpty ? skill.description : t('暂无 SKILL.md 内容', 'No SKILL.md content'),
                      style: theme.textTheme.bodyMedium?.copyWith(color: scheme.onSurfaceVariant),
                    )
                  : MarkdownView(data: skill.content, selectable: true, codeWrap: true),
            ),
          ),
          if (onInsert != null) ...[
            const Divider(height: 1),
            SafeArea(
              top: false,
              child: Padding(
                padding: const EdgeInsets.fromLTRB(16, 10, 16, 12),
                child: FilledButton.icon(
                  onPressed: onInsert,
                  icon: const Icon(Icons.input_rounded, size: 17),
                  label: Text(t('引用到输入框 (/${skill.slug})', 'Insert /${skill.slug}')),
                ),
              ),
            ),
          ],
        ],
      ),
    );
  }
}

class _SkillFormResult {
  const _SkillFormResult({required this.slug, required this.name, required this.description, required this.content});

  final String slug;
  final String name;
  final String description;
  final String content;
}

class _SkillEditorDialog extends StatefulWidget {
  const _SkillEditorDialog({this.existing});

  final WorkSkillInfo? existing;

  @override
  State<_SkillEditorDialog> createState() => _SkillEditorDialogState();
}

class _SkillEditorDialogState extends State<_SkillEditorDialog> {
  late final _slugCtrl = TextEditingController(text: widget.existing?.slug ?? '');
  late final _nameCtrl = TextEditingController(text: widget.existing?.name ?? '');
  late final _descCtrl = TextEditingController(text: widget.existing?.description ?? '');
  late final _contentCtrl = TextEditingController(
    text: widget.existing?.content ?? '---\nname: \ndescription: \n---\n\n',
  );
  String? _validationError;

  @override
  void dispose() {
    _slugCtrl.dispose();
    _nameCtrl.dispose();
    _descCtrl.dispose();
    _contentCtrl.dispose();
    super.dispose();
  }

  void _submit() {
    final slug = _slugCtrl.text.trim();
    final name = _nameCtrl.text.trim();
    final desc = _descCtrl.text.trim();
    final content = _contentCtrl.text;
    if (slug.isEmpty || name.isEmpty || content.trim().isEmpty) {
      setState(() => _validationError = t('请填写 Slug、名称与 SKILL.md 内容', 'Slug, name, and content are required'));
      return;
    }
    Navigator.of(context).pop(_SkillFormResult(slug: slug, name: name, description: desc, content: content));
  }

  @override
  Widget build(BuildContext context) {
    final isEdit = widget.existing != null;
    return AlertDialog(
      title: Text(isEdit ? t('编辑自定义 Skill', 'Edit Custom Skill') : t('新建自定义 Skill', 'New Custom Skill')),
      content: SizedBox(
        width: 420,
        child: SingleChildScrollView(
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              TextField(
                controller: _slugCtrl,
                autofocus: false,
                enabled: !isEdit,
                decoration: InputDecoration(labelText: 'Slug', hintText: 'code-review', isDense: true),
              ),
              const SizedBox(height: 10),
              TextField(
                controller: _nameCtrl,
                autofocus: false,
                decoration: InputDecoration(
                  labelText: t('名称', 'Name'),
                  hintText: t('代码审查规范', 'Code Review Guide'),
                  isDense: true,
                ),
              ),
              const SizedBox(height: 10),
              TextField(
                controller: _descCtrl,
                autofocus: false,
                decoration: InputDecoration(labelText: t('简介（可选）', 'Description (optional)'), isDense: true),
              ),
              const SizedBox(height: 10),
              TextField(
                controller: _contentCtrl,
                autofocus: false,
                minLines: 6,
                maxLines: 12,
                style: const TextStyle(fontFamily: 'monospace', fontSize: 12),
                decoration: const InputDecoration(labelText: 'SKILL.md', alignLabelWithHint: true),
              ),
              if (_validationError != null) ...[
                const SizedBox(height: 8),
                Text(
                  _validationError!,
                  style: Theme.of(context).textTheme.bodySmall?.copyWith(color: Theme.of(context).colorScheme.error),
                ),
              ],
            ],
          ),
        ),
      ),
      actions: [
        TextButton(onPressed: () => Navigator.of(context).pop(), child: Text(t('取消', 'Cancel'))),
        FilledButton(onPressed: _submit, child: Text(isEdit ? t('保存', 'Save') : t('创建', 'Create'))),
      ],
    );
  }
}

String _normalizeSource(String raw) => switch (raw.trim().toLowerCase()) {
  'vault' || 'mewhub' => 'vault',
  'project' || 'workspace' || 'repo' => 'project',
  'codex' || 'codex-cli' || 'codex_cli' || 'builtin' || 'system' => 'codex',
  'claude' || 'claude-code' || 'claude_code' || 'anthropic' => 'claude',
  'opencode' || 'open-code' || 'open_code' || 'opencode-ai' => 'opencode',
  _ => 'custom',
};

(String, Color) _sourceMeta(BuildContext context, String raw, ColorScheme scheme, MewThemeColors mew) =>
    switch (_normalizeSource(raw)) {
      'vault' => ('Vault', scheme.primary),
      'project' => (t('项目', 'Project'), mew.success),
      'codex' => ('Codex CLI', workDeployAgentColor(context, WorkDeployAgent.codex)),
      'claude' => ('Claude Code', workDeployAgentColor(context, WorkDeployAgent.claude)),
      'opencode' => ('OpenCode', workDeployAgentColor(context, WorkDeployAgent.opencode)),
      _ => (t('自定义', 'Custom'), scheme.secondary),
    };
