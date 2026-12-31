import 'package:flutter/material.dart';
import 'package:provider/provider.dart';

import '../../ai/provider_config.dart';
import '../../core/i18n.dart';
import '../../state/settings_store.dart';
import '../theme.dart';
import '../widgets/common.dart';
import '../widgets/motion.dart';
import '../widgets/provider_logo.dart';

/// Remote-only provider group displayed inside [pickModel] when a cloud node
/// exposes imported models that do not match any local [ProviderConfig].
class ModelPickerRemoteGroup {
  const ModelPickerRemoteGroup({
    required this.providerId,
    required this.providerName,
    this.providerKind = '',
    required this.modelIds,
  });

  final String providerId;
  final String providerName;
  final String providerKind;
  final List<String> modelIds;
}

/// Bottom sheet listing available models grouped by provider.
///
/// When [allowedProviderIds] is non-null, local models are filtered strictly to
/// those provider IDs (never falling back to unimported local providers).
/// Models selected from [remoteOnlyGroups] return `'${group.providerId}::$modelId'`.
Future<String?> pickModel(
  BuildContext context, {
  String? selected,
  ModelType type = ModelType.chat,
  bool allowNone = false,
  Set<String>? allowedProviderIds,
  List<ModelPickerRemoteGroup> remoteOnlyGroups = const [],
  String? title,
  String? subtitle,
  String? emptyTitle,
  String? emptySubtitle,
  String? emptyActionLabel,
  VoidCallback? onEmptyAction,
}) {
  FocusManager.instance.primaryFocus?.unfocus();
  return showModalBottomSheet<String>(
    context: context,
    isScrollControlled: true,
    useSafeArea: true,
    showDragHandle: true,
    builder: (ctx) => DraggableScrollableSheet(
      expand: false,
      initialChildSize: 0.74,
      maxChildSize: 0.94,
      minChildSize: 0.42,
      builder: (ctx, scroll) => _ModelPicker(
        scroll: scroll,
        selected: selected,
        type: type,
        allowNone: allowNone,
        allowedProviderIds: allowedProviderIds,
        remoteOnlyGroups: remoteOnlyGroups,
        title: title,
        subtitle: subtitle,
        emptyTitle: emptyTitle,
        emptySubtitle: emptySubtitle,
        emptyActionLabel: emptyActionLabel,
        onEmptyAction: onEmptyAction,
      ),
    ),
  );
}

class _ModelGroupData {
  const _ModelGroupData({
    required this.id,
    required this.name,
    required this.isRemote,
    this.localProvider,
    this.remoteGroup,
    this.localModels = const [],
    this.remoteModelIds = const [],
  });

  final String id;
  final String name;
  final bool isRemote;
  final ProviderConfig? localProvider;
  final ModelPickerRemoteGroup? remoteGroup;
  final List<ModelConfig> localModels;
  final List<String> remoteModelIds;

  int get count => isRemote ? remoteModelIds.length : localModels.length;
}

class _ModelPicker extends StatefulWidget {
  const _ModelPicker({
    required this.scroll,
    this.selected,
    required this.type,
    required this.allowNone,
    this.allowedProviderIds,
    this.remoteOnlyGroups = const [],
    this.title,
    this.subtitle,
    this.emptyTitle,
    this.emptySubtitle,
    this.emptyActionLabel,
    this.onEmptyAction,
  });

  final ScrollController scroll;
  final String? selected;
  final ModelType type;
  final bool allowNone;
  final Set<String>? allowedProviderIds;
  final List<ModelPickerRemoteGroup> remoteOnlyGroups;
  final String? title;
  final String? subtitle;
  final String? emptyTitle;
  final String? emptySubtitle;
  final String? emptyActionLabel;
  final VoidCallback? onEmptyAction;

  @override
  State<_ModelPicker> createState() => _ModelPickerState();
}

class _ModelPickerState extends State<_ModelPicker> {
  final TextEditingController _searchCtrl = TextEditingController();
  String _q = '';
  String? _providerFilter;

  @override
  void dispose() {
    _searchCtrl.dispose();
    super.dispose();
  }

  void _clearSearch() {
    _searchCtrl.clear();
    setState(() => _q = '');
  }

  @override
  Widget build(BuildContext context) {
    final store = context.watch<SettingsStore>();
    final s = store.value;
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    final words = _q.toLowerCase().trim().split(RegExp(r'\s+')).where((e) => e.isNotEmpty).toList();

    bool matchLocal(ProviderConfig p, ModelConfig m) => words.every(
      (w) =>
          m.modelId.toLowerCase().contains(w) ||
          m.displayName.toLowerCase().contains(w) ||
          p.name.toLowerCase().contains(w),
    );

    bool matchRemote(ModelPickerRemoteGroup g, String modelId) =>
        words.every((w) => modelId.toLowerCase().contains(w) || g.providerName.toLowerCase().contains(w));

    final allowed = widget.allowedProviderIds;
    final allLocalEntries = s
        .allModels()
        .where((e) => allowed == null || allowed.contains(e.provider.id))
        .where(
          (e) => widget.type == ModelType.chat
              ? e.model.type == ModelType.chat
              : e.model.type == widget.type || e.model.imageOutput,
        )
        .toList();

    final normalizedRemoteGroups = <_ModelGroupData>[];
    final unfilteredLocalGroups = <String, List<({ProviderConfig provider, ModelConfig model})>>{};
    for (final e in allLocalEntries) {
      unfilteredLocalGroups.putIfAbsent(e.provider.id, () => []).add(e);
    }

    final pillGroups = <_ModelGroupData>[
      for (final g in unfilteredLocalGroups.entries)
        _ModelGroupData(
          id: 'local:${g.key}',
          name: g.value.first.provider.name,
          isRemote: false,
          localProvider: g.value.first.provider,
          localModels: g.value.map((e) => e.model).toList(),
        ),
    ];

    for (final rg in widget.remoteOnlyGroups) {
      final seen = <String>{};
      final deduped = <String>[];
      for (final rawId in rg.modelIds) {
        final trimmed = rawId.trim();
        if (trimmed.isNotEmpty && seen.add(trimmed)) {
          deduped.add(trimmed);
        }
      }
      if (deduped.isEmpty) continue;
      final groupData = _ModelGroupData(
        id: 'remote:${rg.providerId}',
        name: rg.providerName.trim().isNotEmpty ? rg.providerName.trim() : rg.providerId,
        isRemote: true,
        remoteGroup: rg,
        remoteModelIds: deduped,
      );
      pillGroups.add(groupData);
      normalizedRemoteGroups.add(groupData);
    }

    final totalUnfilteredModels = pillGroups.fold<int>(0, (sum, g) => sum + g.count);
    final activeFilter = pillGroups.any((g) => g.id == _providerFilter) ? _providerFilter : null;

    final visibleGroups = <_ModelGroupData>[];
    final favEntries = <({ProviderConfig provider, ModelConfig model})>[];

    for (final g in unfilteredLocalGroups.entries) {
      final groupId = 'local:${g.key}';
      if (activeFilter != null && activeFilter != groupId) continue;
      final p = g.value.first.provider;
      final matched = g.value.where((e) => matchLocal(p, e.model)).toList();
      if (matched.isEmpty) continue;
      for (final e in matched) {
        if (s.favoriteModelIds.contains(e.model.id)) {
          favEntries.add(e);
        }
      }
      visibleGroups.add(
        _ModelGroupData(
          id: groupId,
          name: p.name,
          isRemote: false,
          localProvider: p,
          localModels: matched.map((e) => e.model).toList(),
        ),
      );
    }

    for (final g in normalizedRemoteGroups) {
      if (activeFilter != null && activeFilter != g.id) continue;
      final rg = g.remoteGroup!;
      final matched = g.remoteModelIds.where((id) => matchRemote(rg, id)).toList();
      if (matched.isEmpty) continue;
      visibleGroups.add(
        _ModelGroupData(id: g.id, name: g.name, isRemote: true, remoteGroup: rg, remoteModelIds: matched),
      );
    }

    final visibleModelCount = visibleGroups.fold<int>(0, (sum, g) => sum + g.count);
    final hasAnyModel = totalUnfilteredModels > 0;
    final subtitleText = widget.subtitle?.trim() ?? '';

    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        // Header bar
        Padding(
          padding: const EdgeInsets.fromLTRB(20, 0, 14, 10),
          child: Row(
            crossAxisAlignment: CrossAxisAlignment.center,
            children: [
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  mainAxisSize: MainAxisSize.min,
                  children: [
                    Row(
                      children: [
                        Flexible(
                          child: Text(
                            widget.title ?? t('选择模型', 'Select Model'),
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: theme.textTheme.titleMedium?.copyWith(
                              fontSize: 17.5,
                              fontWeight: FontWeight.w700,
                              letterSpacing: -0.25,
                            ),
                          ),
                        ),
                        const SizedBox(width: 8),
                        Container(
                          padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 2.5),
                          decoration: BoxDecoration(
                            color: scheme.primary.withValues(alpha: dark ? 0.18 : 0.11),
                            borderRadius: MewRadius.rPill,
                            border: Border.all(
                              color: scheme.primary.withValues(alpha: dark ? 0.28 : 0.18),
                              width: 0.75,
                            ),
                          ),
                          child: Text(
                            '$visibleModelCount',
                            style: theme.textTheme.labelSmall?.copyWith(
                              color: scheme.primary,
                              fontWeight: FontWeight.w700,
                              fontFeatures: const [FontFeature.tabularFigures()],
                              height: 1.1,
                            ),
                          ),
                        ),
                      ],
                    ),
                    if (subtitleText.isNotEmpty) ...[
                      const SizedBox(height: 3),
                      Text(
                        subtitleText,
                        maxLines: 2,
                        overflow: TextOverflow.ellipsis,
                        style: theme.textTheme.bodySmall?.copyWith(
                          color: scheme.onSurfaceVariant,
                          fontSize: 12.2,
                          height: 1.35,
                        ),
                      ),
                    ],
                  ],
                ),
              ),
              const SizedBox(width: 8),
              MewIconButton(
                icon: Icons.close_rounded,
                size: 34,
                iconSize: 18,
                tooltip: t('关闭', 'Close'),
                onTap: () => Navigator.pop(context),
              ),
            ],
          ),
        ),

        // Embedded search bar
        Padding(
          padding: const EdgeInsets.fromLTRB(16, 0, 16, 10),
          child: TextField(
            controller: _searchCtrl,
            autofocus: false,
            textInputAction: TextInputAction.search,
            style: theme.textTheme.bodyMedium?.copyWith(fontSize: 14),
            decoration: InputDecoration(
              isDense: true,
              filled: true,
              fillColor: mew.cardSurface,
              contentPadding: const EdgeInsets.symmetric(horizontal: 14, vertical: 11),
              prefixIcon: Icon(Icons.search_rounded, size: 19, color: scheme.onSurfaceVariant),
              prefixIconConstraints: const BoxConstraints(minWidth: 42, minHeight: 38),
              suffixIcon: _q.isNotEmpty
                  ? IconButton(
                      icon: Icon(Icons.close_rounded, size: 17, color: scheme.onSurfaceVariant),
                      tooltip: t('清除搜索', 'Clear search'),
                      visualDensity: VisualDensity.compact,
                      onPressed: _clearSearch,
                    )
                  : null,
              hintText: t('搜索模型或供应商', 'Search models or providers'),
              hintStyle: theme.textTheme.bodyMedium?.copyWith(
                fontSize: 13.5,
                color: scheme.onSurfaceVariant.withValues(alpha: 0.78),
              ),
              border: OutlineInputBorder(
                borderRadius: BorderRadius.circular(14),
                borderSide: BorderSide(color: mew.cardBorder, width: 0.85),
              ),
              enabledBorder: OutlineInputBorder(
                borderRadius: BorderRadius.circular(14),
                borderSide: BorderSide(color: mew.cardBorder, width: 0.85),
              ),
              focusedBorder: OutlineInputBorder(
                borderRadius: BorderRadius.circular(14),
                borderSide: BorderSide(color: scheme.primary, width: 1.3),
              ),
            ),
            onChanged: (v) => setState(() => _q = v),
          ),
        ),

        // Horizontal provider filter pill strip
        if (pillGroups.length > 1)
          SizedBox(
            height: 36,
            child: ListView.separated(
              scrollDirection: Axis.horizontal,
              padding: const EdgeInsets.fromLTRB(16, 0, 16, 2),
              itemCount: pillGroups.length + 1,
              separatorBuilder: (_, _) => const SizedBox(width: 6),
              itemBuilder: (ctx, index) {
                if (index == 0) {
                  return _ProviderFilterPill(
                    label: t('全部', 'All'),
                    count: totalUnfilteredModels,
                    selected: activeFilter == null,
                    onTap: () => setState(() => _providerFilter = null),
                  );
                }
                final group = pillGroups[index - 1];
                return _ProviderFilterPill(
                  label: group.name,
                  count: group.count,
                  isRemote: group.isRemote,
                  selected: activeFilter == group.id,
                  onTap: () => setState(() => _providerFilter = activeFilter == group.id ? null : group.id),
                );
              },
            ),
          ),

        if (pillGroups.length > 1) const SizedBox(height: 6),

        // Content list / empty state
        Expanded(
          child: visibleGroups.isEmpty
              ? _buildEmptyState(context, hasAnyModel: hasAnyModel)
              : ListView(
                  controller: widget.scroll,
                  keyboardDismissBehavior: ScrollViewKeyboardDismissBehavior.onDrag,
                  padding: const EdgeInsets.fromLTRB(16, 4, 16, 28),
                  children: [
                    if (favEntries.isNotEmpty && activeFilter == null) ...[
                      _SectionHeader(
                        leading: const Icon(Icons.star_rounded, size: 17, color: Color(0xFFE6B450)),
                        label: t('收藏', 'Favorites'),
                        count: favEntries.length,
                      ),
                      _GroupedCard(
                        children: [for (final e in favEntries) _buildLocalRow(context, store, e.provider, e.model)],
                      ),
                      const SizedBox(height: 14),
                    ],
                    for (var i = 0; i < visibleGroups.length; i++) ...[
                      if (i > 0) const SizedBox(height: 14),
                      _buildGroupSection(context, store, visibleGroups[i]),
                    ],
                  ],
                ),
        ),
      ],
    );
  }

  Widget _buildEmptyState(BuildContext context, {required bool hasAnyModel}) {
    final hasAction = !hasAnyModel && widget.emptyActionLabel != null && widget.onEmptyAction != null;
    return Center(
      child: SingleChildScrollView(
        controller: widget.scroll,
        padding: const EdgeInsets.symmetric(horizontal: 24, vertical: 20),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            EmptyState(
              icon: hasAnyModel ? Icons.search_off_rounded : Icons.hub_outlined,
              title: hasAnyModel
                  ? t('没有匹配的模型', 'No matching models')
                  : (widget.emptyTitle ?? t('还没有可用的模型', 'No models yet')),
              subtitle: hasAnyModel
                  ? t('尝试更换关键词或清除供应商筛选', 'Try another keyword or clear the provider filter')
                  : (widget.emptySubtitle ??
                        t('在设置 → 供应商中启用供应商并添加模型', 'Enable a provider and add models in Settings → Providers')),
            ),
            if (hasAnyModel) ...[
              const SizedBox(height: 8),
              FilledButton.tonalIcon(
                onPressed: () {
                  _searchCtrl.clear();
                  setState(() {
                    _q = '';
                    _providerFilter = null;
                  });
                },
                icon: const Icon(Icons.refresh_rounded, size: 17),
                label: Text(t('重置筛选', 'Reset filters')),
              ),
            ] else if (hasAction) ...[
              const SizedBox(height: 8),
              FilledButton.tonalIcon(
                onPressed: () {
                  Navigator.pop(context);
                  widget.onEmptyAction!();
                },
                icon: const Icon(Icons.tune_rounded, size: 17),
                label: Text(widget.emptyActionLabel!),
              ),
            ],
          ],
        ),
      ),
    );
  }

  Widget _buildGroupSection(BuildContext context, SettingsStore store, _ModelGroupData group) {
    final provider = group.localProvider;
    final remote = group.remoteGroup;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        _SectionHeader(
          leading: provider != null
              ? ProviderLogo(provider: provider, size: 18)
              : _RemoteBrandBadge(kind: remote?.providerKind ?? '', size: 18),
          label: group.name,
          count: group.count,
          isRemote: group.isRemote,
        ),
        _GroupedCard(
          children: [
            if (provider != null)
              for (final m in group.localModels) _buildLocalRow(context, store, provider, m)
            else if (remote != null)
              for (final modelId in group.remoteModelIds) _buildRemoteRow(context, remote, modelId),
          ],
        ),
      ],
    );
  }

  Widget _buildLocalRow(BuildContext context, SettingsStore store, ProviderConfig p, ModelConfig m) {
    final scheme = Theme.of(context).colorScheme;
    final mew = MewThemeColors.of(context);
    final fav = store.value.favoriteModelIds.contains(m.id);
    final selected = m.id == widget.selected;
    final showSubtitle = m.displayName.trim() != m.modelId.trim();
    final hasCaps = m.vision || m.tools || m.reasoning || m.imageOutput;

    return _ModelRowFrame(
      selected: selected,
      onTap: () {
        FocusManager.instance.primaryFocus?.unfocus();
        Navigator.pop(context, m.id);
      },
      leading: Container(
        width: 30,
        height: 30,
        decoration: BoxDecoration(
          color: scheme.surfaceContainerHigh.withValues(alpha: 0.72),
          borderRadius: BorderRadius.circular(9),
          border: Border.all(color: mew.subtleBorder, width: 0.7),
        ),
        alignment: Alignment.center,
        child: ProviderLogo(provider: p, size: 22),
      ),
      title: m.displayName,
      modelIdSubtitle: showSubtitle ? m.modelId : null,
      capabilities: hasCaps
          ? [
              if (m.vision) _Cap(Icons.image_outlined, t('视觉', 'Vision')),
              if (m.tools) _Cap(Icons.build_outlined, t('工具', 'Tools')),
              if (m.reasoning) _Cap(Icons.psychology_alt_outlined, t('推理', 'Reasoning')),
              if (m.imageOutput) _Cap(Icons.brush_outlined, t('生图', 'Image')),
            ]
          : const [],
      trailing: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          if (selected) ...[
            Icon(Icons.check_circle_rounded, size: 19, color: scheme.primary),
            const SizedBox(width: 2),
          ],
          SizedBox(
            width: 32,
            height: 32,
            child: IconButton(
              padding: EdgeInsets.zero,
              constraints: const BoxConstraints.tightFor(width: 32, height: 32),
              splashRadius: 16,
              tooltip: fav ? t('取消收藏', 'Unfavorite') : t('收藏模型', 'Favorite'),
              icon: AnimatedSwitcher(
                duration: MewMotion.duration(context, MewMotion.fast),
                transitionBuilder: (c, a) => ScaleTransition(scale: a, child: c),
                child: Icon(
                  fav ? Icons.star_rounded : Icons.star_outline_rounded,
                  key: ValueKey(fav),
                  size: 18.5,
                  color: fav ? const Color(0xFFE6B450) : scheme.onSurfaceVariant.withValues(alpha: 0.72),
                ),
              ),
              onPressed: () => store.update((s) {
                final list = [...s.favoriteModelIds];
                if (!list.remove(m.id)) list.add(m.id);
                return s.copyWith(favoriteModelIds: list);
              }),
            ),
          ),
        ],
      ),
    );
  }

  Widget _buildRemoteRow(BuildContext context, ModelPickerRemoteGroup group, String modelId) {
    final scheme = Theme.of(context).colorScheme;
    final mew = MewThemeColors.of(context);
    final qualifiedId = '${group.providerId}::$modelId';
    final selected = widget.selected == modelId || widget.selected == qualifiedId;

    return _ModelRowFrame(
      selected: selected,
      onTap: () {
        FocusManager.instance.primaryFocus?.unfocus();
        Navigator.pop(context, qualifiedId);
      },
      leading: Container(
        width: 30,
        height: 30,
        decoration: BoxDecoration(
          color: scheme.primary.withValues(alpha: 0.08),
          borderRadius: BorderRadius.circular(9),
          border: Border.all(color: mew.subtleBorder, width: 0.7),
        ),
        alignment: Alignment.center,
        child: _RemoteBrandBadge(kind: group.providerKind, size: 20),
      ),
      title: modelId,
      modelIdSubtitle: null,
      capabilities: const [],
      trailing: selected
          ? Padding(
              padding: const EdgeInsets.only(right: 4),
              child: Icon(Icons.check_circle_rounded, size: 19, color: scheme.primary),
            )
          : null,
    );
  }
}

class _ProviderFilterPill extends StatelessWidget {
  const _ProviderFilterPill({
    required this.label,
    required this.count,
    required this.selected,
    required this.onTap,
    this.isRemote = false,
  });

  final String label;
  final int count;
  final bool selected;
  final bool isRemote;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    final bg = selected ? scheme.primary : mew.cardSurface;
    final fg = selected ? scheme.onPrimary : scheme.onSurface;
    final border = selected ? scheme.primary : mew.cardBorder.withValues(alpha: dark ? 0.85 : 0.92);

    return Material(
      color: bg,
      shape: RoundedRectangleBorder(
        borderRadius: MewRadius.rPill,
        side: BorderSide(color: border, width: 0.85),
      ),
      clipBehavior: Clip.antiAlias,
      child: InkWell(
        onTap: onTap,
        child: Padding(
          padding: const EdgeInsets.symmetric(horizontal: 11, vertical: 5),
          child: Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              if (isRemote) ...[
                Icon(Icons.cloud_outlined, size: 12.5, color: selected ? fg : scheme.primary),
                const SizedBox(width: 4),
              ],
              Text(
                label,
                style: theme.textTheme.labelMedium?.copyWith(
                  color: fg,
                  fontSize: 12,
                  fontWeight: selected ? FontWeight.w700 : FontWeight.w500,
                ),
              ),
              const SizedBox(width: 5),
              Text(
                '$count',
                style: theme.textTheme.labelSmall?.copyWith(
                  color: selected ? fg.withValues(alpha: 0.85) : scheme.onSurfaceVariant,
                  fontSize: 10.5,
                  fontWeight: FontWeight.w600,
                  fontFeatures: const [FontFeature.tabularFigures()],
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

class _SectionHeader extends StatelessWidget {
  const _SectionHeader({required this.leading, required this.label, required this.count, this.isRemote = false});

  final Widget leading;
  final String label;
  final int count;
  final bool isRemote;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final dark = theme.brightness == Brightness.dark;
    return Padding(
      padding: const EdgeInsets.fromLTRB(4, 2, 4, 7),
      child: Row(
        children: [
          leading,
          const SizedBox(width: 7),
          Flexible(
            child: Text(
              label,
              maxLines: 1,
              overflow: TextOverflow.ellipsis,
              style: theme.textTheme.labelLarge?.copyWith(
                fontSize: 12.5,
                fontWeight: FontWeight.w700,
                color: scheme.onSurface.withValues(alpha: 0.86),
                letterSpacing: 0.1,
              ),
            ),
          ),
          const SizedBox(width: 6),
          Container(
            padding: const EdgeInsets.symmetric(horizontal: 6.5, vertical: 1.5),
            decoration: BoxDecoration(
              color: scheme.surfaceContainerHigh.withValues(alpha: dark ? 0.9 : 0.85),
              borderRadius: MewRadius.rPill,
            ),
            child: Text(
              '$count',
              style: theme.textTheme.labelSmall?.copyWith(
                fontSize: 10.5,
                color: scheme.onSurfaceVariant,
                fontWeight: FontWeight.w600,
                fontFeatures: const [FontFeature.tabularFigures()],
              ),
            ),
          ),
          if (isRemote) ...[
            const SizedBox(width: 6),
            MewPillBadge(label: t('云端', 'Cloud'), icon: Icons.cloud_outlined, color: scheme.primary, compact: true),
          ],
        ],
      ),
    );
  }
}

class _GroupedCard extends StatelessWidget {
  const _GroupedCard({required this.children});

  final List<Widget> children;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final mew = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;

    return Container(
      clipBehavior: Clip.antiAlias,
      decoration: BoxDecoration(
        color: mew.cardSurface,
        borderRadius: BorderRadius.circular(18),
        border: Border.all(color: mew.cardBorder.withValues(alpha: dark ? 0.88 : 0.94), width: 0.85),
      ),
      child: Material(
        type: MaterialType.transparency,
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            for (var i = 0; i < children.length; i++) ...[
              children[i],
              if (i < children.length - 1)
                Divider(indent: 56, endIndent: 14, height: 1, thickness: 0.55, color: mew.subtleBorder),
            ],
          ],
        ),
      ),
    );
  }
}

class _ModelRowFrame extends StatelessWidget {
  const _ModelRowFrame({
    required this.selected,
    required this.onTap,
    required this.leading,
    required this.title,
    this.modelIdSubtitle,
    this.capabilities = const [],
    this.trailing,
  });

  final bool selected;
  final VoidCallback onTap;
  final Widget leading;
  final String title;
  final String? modelIdSubtitle;
  final List<Widget> capabilities;
  final Widget? trailing;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;

    return InkWell(
      onTap: onTap,
      child: DecoratedBox(
        decoration: BoxDecoration(
          color: selected ? mew.accentSoft.withValues(alpha: dark ? 0.58 : 0.65) : Colors.transparent,
        ),
        child: IntrinsicHeight(
          child: Row(
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              // Left 3px vertical primary accent pill when selected
              Container(
                width: 3,
                margin: const EdgeInsets.symmetric(vertical: 9),
                decoration: BoxDecoration(
                  color: selected ? scheme.primary : Colors.transparent,
                  borderRadius: const BorderRadius.horizontal(right: Radius.circular(3)),
                ),
              ),
              Expanded(
                child: Padding(
                  padding: const EdgeInsets.fromLTRB(11, 10, 10, 10),
                  child: Row(
                    crossAxisAlignment: CrossAxisAlignment.center,
                    children: [
                      leading,
                      const SizedBox(width: 11),
                      Expanded(
                        child: Column(
                          mainAxisSize: MainAxisSize.min,
                          crossAxisAlignment: CrossAxisAlignment.start,
                          children: [
                            Text(
                              title,
                              maxLines: 1,
                              overflow: TextOverflow.ellipsis,
                              style: theme.textTheme.bodyMedium?.copyWith(
                                fontSize: 14,
                                fontWeight: selected ? FontWeight.w700 : FontWeight.w600,
                                color: selected ? scheme.primary : scheme.onSurface,
                                height: 1.25,
                              ),
                            ),
                            if (modelIdSubtitle != null) ...[
                              const SizedBox(height: 1.5),
                              Text(
                                modelIdSubtitle!,
                                maxLines: 1,
                                overflow: TextOverflow.ellipsis,
                                style: theme.textTheme.bodySmall?.copyWith(
                                  fontSize: 11.2,
                                  fontFamily: 'monospace',
                                  color: scheme.onSurfaceVariant,
                                  height: 1.2,
                                ),
                              ),
                            ],
                            if (capabilities.isNotEmpty) ...[
                              const SizedBox(height: 4),
                              Wrap(spacing: 4, runSpacing: 3, children: capabilities),
                            ],
                          ],
                        ),
                      ),
                      if (trailing != null) ...[const SizedBox(width: 6), trailing!],
                    ],
                  ),
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

class _RemoteBrandBadge extends StatelessWidget {
  const _RemoteBrandBadge({required this.kind, required this.size});

  final String kind;
  final double size;

  @override
  Widget build(BuildContext context) {
    final normalized = kind.trim().toLowerCase();
    final scheme = Theme.of(context).colorScheme;
    final matchedKind = switch (normalized) {
      'openai' => ProviderKind.openai,
      'anthropic' => ProviderKind.anthropic,
      'google' || 'gemini' => ProviderKind.google,
      _ => null,
    };
    if (matchedKind != null) {
      final presetId = switch (matchedKind) {
        ProviderKind.openai => 'p-openai',
        ProviderKind.anthropic => 'p-anthropic',
        ProviderKind.google => 'p-gemini',
      };
      return ProviderLogo(
        provider: ProviderConfig(
          id: presetId,
          kind: matchedKind,
          name: matchedKind.name,
          baseUrl: matchedKind.defaultBaseUrl,
        ),
        size: size,
      );
    }
    return Container(
      width: size,
      height: size,
      decoration: BoxDecoration(
        color: scheme.primary.withValues(alpha: 0.14),
        borderRadius: BorderRadius.circular(size * 0.34),
      ),
      alignment: Alignment.center,
      child: Icon(Icons.hub_outlined, size: size * 0.65, color: scheme.primary),
    );
  }
}

class _Cap extends StatelessWidget {
  const _Cap(this.icon, this.label);
  final IconData icon;
  final String label;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final mew = MewThemeColors.of(context);
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 6.5, vertical: 1.5),
      decoration: BoxDecoration(
        color: scheme.surfaceContainerHigh.withValues(alpha: 0.72),
        borderRadius: MewRadius.rPill,
        border: Border.all(color: mew.subtleBorder, width: 0.6),
      ),
      child: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          Icon(icon, size: 10.5, color: scheme.onSurfaceVariant),
          const SizedBox(width: 2.5),
          Text(
            label,
            style: TextStyle(fontSize: 10, color: scheme.onSurfaceVariant, fontWeight: FontWeight.w500, height: 1.1),
          ),
        ],
      ),
    );
  }
}
