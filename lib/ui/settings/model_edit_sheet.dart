import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../../ai/model_registry.dart';
import '../../ai/provider_config.dart';
import '../../core/i18n.dart';
import '../theme.dart';
import '../widgets/common.dart';
import '../widgets/motion.dart';

/// Opens the model editor; returns the edited model or null.
Future<ModelConfig?> editModel(BuildContext context, ModelConfig? model) => showModalBottomSheet<ModelConfig>(
  context: context,
  isScrollControlled: true,
  useSafeArea: true,
  builder: (ctx) => _ModelEditSheet(model: model),
);

class _ModelEditSheet extends StatefulWidget {
  const _ModelEditSheet({this.model});
  final ModelConfig? model;

  @override
  State<_ModelEditSheet> createState() => _ModelEditSheetState();
}

class _ModelEditSheetState extends State<_ModelEditSheet> {
  late ModelConfig _m = widget.model ?? ModelConfig(modelId: '');
  late final _id = TextEditingController(text: _m.modelId);
  late final _name = TextEditingController(text: widget.model == null ? '' : _m.displayName);
  late final _ctx = TextEditingController(text: '${_m.contextLength}');
  late Set<ReasoningLevel> _reasoningLevels = {...(widget.model?.reasoningLevels ?? kDefaultModelReasoningLevels)};
  late List<(TextEditingController, TextEditingController)> _headers = [
    for (final h in _m.headers) (TextEditingController(text: h.key), TextEditingController(text: h.value)),
  ];
  late List<(TextEditingController, TextEditingController)> _bodies = [
    for (final b in _m.bodies) (TextEditingController(text: b.key), TextEditingController(text: b.value)),
  ];

  bool _lastIsGpt = false;
  String _lastTrimmedId = '';

  bool get _isGptModel => isGptModelName(_id.text.trim(), _name.text.trim());

  List<ReasoningLevel> get _configurableOptions => [
    ReasoningLevel.low,
    ReasoningLevel.medium,
    ReasoningLevel.high,
    ReasoningLevel.xhigh,
    ReasoningLevel.max,
    if (_isGptModel) ReasoningLevel.persistent,
  ];

  @override
  void initState() {
    super.initState();
    _lastIsGpt = _isGptModel;
    _lastTrimmedId = _id.text.trim();
    _id.addListener(_onIdentityChanged);
    _name.addListener(_onIdentityChanged);
  }

  void _onIdentityChanged() {
    final isGpt = _isGptModel;
    final trimmedId = _id.text.trim();
    if (isGpt != _lastIsGpt || trimmedId != _lastTrimmedId) {
      _lastIsGpt = isGpt;
      _lastTrimmedId = trimmedId;
      setState(() {});
    }
  }

  @override
  void dispose() {
    _id.removeListener(_onIdentityChanged);
    _name.removeListener(_onIdentityChanged);
    _id.dispose();
    _name.dispose();
    _ctx.dispose();
    for (final p in [..._headers, ..._bodies]) {
      p.$1.dispose();
      p.$2.dispose();
    }
    super.dispose();
  }

  void _guess() {
    final g = ModelRegistry.guess(_id.text.trim());
    setState(
      () => _m = _m.copyWith(
        type: g.type,
        input: g.input,
        output: g.output,
        abilities: g.abilities,
        contextLength: g.contextLength,
      ),
    );
    _ctx.text = '${g.contextLength}';
  }

  void _toggleReasoningLevel(ReasoningLevel level) {
    if (level == ReasoningLevel.persistent && !_isGptModel) return;
    final selectedVisible = _configurableOptions.where(_reasoningLevels.contains).toList();
    final isSelected = _reasoningLevels.contains(level);
    if (isSelected) {
      if (selectedVisible.length <= 1) {
        HapticFeedback.lightImpact();
        return;
      }
      setState(() {
        _reasoningLevels = {..._reasoningLevels}..remove(level);
      });
    } else {
      setState(() {
        _reasoningLevels = {..._reasoningLevels, level};
        if (!_m.reasoning) {
          _m = _m.copyWith(abilities: {..._m.abilities, ModelAbility.reasoning});
        }
      });
    }
  }

  void _resetReasoningLevels() {
    setState(() {
      _reasoningLevels = {...kDefaultModelReasoningLevels};
    });
  }

  void _done() {
    final id = _id.text.trim();
    if (id.isEmpty) return;
    final displayName = _name.text.trim().isEmpty ? id : _name.text.trim();
    final isGpt = isGptModelName(id, displayName);
    final sanitizedLevels = <ReasoningLevel>{
      for (final level in _reasoningLevels)
        if (kConfigurableReasoningLevels.contains(level) && (level != ReasoningLevel.persistent || isGpt)) level,
    };
    final finalLevels = sanitizedLevels.isEmpty ? {...kDefaultModelReasoningLevels} : sanitizedLevels;
    Navigator.pop(
      context,
      _m.copyWith(
        modelId: id,
        displayName: displayName,
        contextLength: int.tryParse(_ctx.text) ?? _m.contextLength,
        reasoningLevels: finalLevels,
        headers: [
          for (final h in _headers)
            if (h.$1.text.trim().isNotEmpty) KeyValue(h.$1.text.trim(), h.$2.text),
        ],
        bodies: [
          for (final b in _bodies)
            if (b.$1.text.trim().isNotEmpty) CustomBody(b.$1.text.trim(), b.$2.text),
        ],
      ),
    );
  }

  Set<T> _toggle<T>(Set<T> s, T v, bool on) => on ? {...s, v} : ({...s}..remove(v));

  void _removeKv(List<(TextEditingController, TextEditingController)> list, int index) {
    final removed = list.removeAt(index);
    removed.$1.dispose();
    removed.$2.dispose();
    setState(() {});
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mc = MewThemeColors.of(context);
    final tt = theme.textTheme;
    final dark = theme.brightness == Brightness.dark;
    final isGpt = _isGptModel;
    final configurable = _configurableOptions;
    final visibleSelectedCount = configurable.where(_reasoningLevels.contains).length;
    final reduceMotion = MewMotion.reduceMotion(context);

    Widget sectionCard({required String title, Widget? trailing, required Widget child}) => Padding(
      padding: const EdgeInsets.only(top: 14),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Padding(
            padding: const EdgeInsets.fromLTRB(6, 0, 4, 8),
            child: Row(
              children: [
                Expanded(
                  child: Text(
                    title,
                    style: tt.labelLarge?.copyWith(
                      color: scheme.primary,
                      fontWeight: FontWeight.w700,
                      letterSpacing: 0.1,
                    ),
                  ),
                ),
                ?trailing,
              ],
            ),
          ),
          Container(
            width: double.infinity,
            padding: const EdgeInsets.all(14),
            decoration: BoxDecoration(
              color: mc.cardSurface,
              borderRadius: MewRadius.rMd,
              border: Border.all(color: mc.cardBorder.withValues(alpha: dark ? 0.85 : 0.92), width: 0.9),
              boxShadow: MewShadows.soft(context),
            ),
            child: child,
          ),
        ],
      ),
    );

    final capabilityCards = [
      _CapabilityItem(
        icon: Icons.image_outlined,
        label: t('图片输入', 'Image input'),
        subtitle: t('Vision', 'Multimodal'),
        selected: _m.vision,
        onChanged: (v) => setState(() => _m = _m.copyWith(input: _toggle(_m.input, Modality.image, v))),
      ),
      _CapabilityItem(
        icon: Icons.auto_awesome_outlined,
        label: t('图片输出', 'Image output'),
        subtitle: t('Image Gen', 'Generation'),
        selected: _m.imageOutput,
        onChanged: (v) => setState(() => _m = _m.copyWith(output: _toggle(_m.output, Modality.image, v))),
      ),
      _CapabilityItem(
        icon: Icons.handyman_outlined,
        label: t('工具调用', 'Tool use'),
        subtitle: t('Tools', 'Functions'),
        selected: _m.tools,
        onChanged: (v) => setState(() => _m = _m.copyWith(abilities: _toggle(_m.abilities, ModelAbility.tool, v))),
      ),
      _CapabilityItem(
        icon: Icons.psychology_outlined,
        label: t('推理', 'Reasoning'),
        subtitle: t('Thinking', 'Deep think'),
        selected: _m.reasoning,
        onChanged: (v) => setState(() => _m = _m.copyWith(abilities: _toggle(_m.abilities, ModelAbility.reasoning, v))),
      ),
    ];

    final builtInToolCards = [
      _CapabilityItem(
        icon: Icons.travel_explore_outlined,
        label: t('内置联网搜索', 'Native search'),
        subtitle: t('Web Search', 'Server side'),
        selected: _m.builtInTools.contains(BuiltInTool.search),
        onChanged: (v) =>
            setState(() => _m = _m.copyWith(builtInTools: _toggle(_m.builtInTools, BuiltInTool.search, v))),
      ),
      _CapabilityItem(
        icon: Icons.link_rounded,
        label: t('URL 上下文', 'URL context'),
        subtitle: t('Gemini URL', 'Gemini API'),
        selected: _m.builtInTools.contains(BuiltInTool.urlContext),
        onChanged: (v) =>
            setState(() => _m = _m.copyWith(builtInTools: _toggle(_m.builtInTools, BuiltInTool.urlContext, v))),
      ),
    ];

    final intensityBody = Wrap(
      spacing: 8,
      runSpacing: 8,
      children: [
        for (final level in configurable)
          _MewIntensityPill(
            key: ValueKey('model-intensity-${level.name}'),
            level: level,
            selected: _reasoningLevels.contains(level),
            onlySelected: _reasoningLevels.contains(level) && visibleSelectedCount <= 1,
            onTap: () => _toggleReasoningLevel(level),
          ),
      ],
    );

    final isDefaultLevels =
        _reasoningLevels.length == kDefaultModelReasoningLevels.length &&
        _reasoningLevels.containsAll(kDefaultModelReasoningLevels);

    return Padding(
      padding: EdgeInsets.only(bottom: MediaQuery.viewInsetsOf(context).bottom),
      child: SizedBox(
        height: MediaQuery.sizeOf(context).height * 0.87,
        child: Column(
          children: [
            Expanded(
              child: ListView(
                padding: const EdgeInsets.fromLTRB(20, 0, 20, 20),
                children: [
                  Row(
                    children: [
                      const IconBadge(Icons.auto_awesome_outlined),
                      const SizedBox(width: 12),
                      Expanded(
                        child: Column(
                          crossAxisAlignment: CrossAxisAlignment.start,
                          children: [
                            Row(
                              children: [
                                Flexible(
                                  child: Text(
                                    widget.model == null ? t('添加模型', 'Add model') : t('编辑模型', 'Edit model'),
                                    style: tt.titleLarge?.copyWith(fontWeight: FontWeight.w800),
                                    maxLines: 1,
                                    overflow: TextOverflow.ellipsis,
                                  ),
                                ),
                                const SizedBox(width: 8),
                                MewAnimatedSwitcher(
                                  duration: MewMotion.fast,
                                  slideOffset: 4,
                                  child: isGpt
                                      ? _MicroTag(
                                          key: const ValueKey('gpt-header-tag'),
                                          label: 'GPT',
                                          icon: Icons.all_inclusive_rounded,
                                        )
                                      : const SizedBox.shrink(key: ValueKey('no-gpt-tag')),
                                ),
                              ],
                            ),
                            if (_id.text.trim().isNotEmpty)
                              Text(
                                _id.text.trim(),
                                maxLines: 1,
                                overflow: TextOverflow.ellipsis,
                                style: tt.labelSmall?.copyWith(color: scheme.onSurfaceVariant),
                              ),
                          ],
                        ),
                      ),
                    ],
                  ),
                  sectionCard(
                    title: t('基本信息', 'Identity'),
                    child: Column(
                      children: [
                        TextField(
                          controller: _id,
                          autocorrect: false,
                          decoration: InputDecoration(
                            labelText: t('模型 ID', 'Model ID'),
                            hintText: 'gpt-5.4 / claude-sonnet-4-6 / gemini-2.5-pro',
                            suffixIcon: IconButton(
                              tooltip: t('自动识别能力', 'Detect capabilities'),
                              icon: const Icon(Icons.auto_fix_high_rounded),
                              onPressed: _guess,
                            ),
                          ),
                          onSubmitted: (_) => _guess(),
                        ),
                        const SizedBox(height: 10),
                        TextField(
                          controller: _name,
                          decoration: InputDecoration(labelText: t('显示名称', 'Display name')),
                        ),
                        const SizedBox(height: 10),
                        TextField(
                          controller: _ctx,
                          keyboardType: TextInputType.number,
                          decoration: InputDecoration(labelText: t('上下文长度 (tokens)', 'Context length (tokens)')),
                        ),
                      ],
                    ),
                  ),
                  sectionCard(
                    title: t('类型与能力', 'Type & capabilities'),
                    child: Column(
                      crossAxisAlignment: CrossAxisAlignment.stretch,
                      children: [
                        _MewModelTypeSelector(
                          selected: _m.type,
                          onChanged: (v) => setState(() => _m = _m.copyWith(type: v)),
                        ),
                        const SizedBox(height: 12),
                        _CapabilityGrid(items: capabilityCards, minTwoColWidth: I18n.isZh ? 312 : 356),
                      ],
                    ),
                  ),
                  sectionCard(
                    title: t('思考强度', 'Thinking intensity'),
                    trailing: Row(
                      mainAxisSize: MainAxisSize.min,
                      children: [
                        Container(
                          padding: const EdgeInsets.symmetric(horizontal: 7, vertical: 2),
                          decoration: BoxDecoration(
                            color: mc.accentSoft,
                            borderRadius: MewRadius.rPill,
                            border: Border.all(color: scheme.primary.withValues(alpha: dark ? 0.25 : 0.16), width: 0.8),
                          ),
                          child: Text(
                            '$visibleSelectedCount/${configurable.length}',
                            style: tt.labelSmall?.copyWith(
                              fontSize: 10.5,
                              color: scheme.primary,
                              fontWeight: FontWeight.w700,
                              fontFeatures: const [FontFeature.tabularFigures()],
                            ),
                          ),
                        ),
                        const SizedBox(width: 6),
                        MewPressScale(
                          scale: 0.94,
                          enabled: !isDefaultLevels,
                          onTap: isDefaultLevels ? null : _resetReasoningLevels,
                          child: AnimatedOpacity(
                            duration: MewMotion.duration(context, MewMotion.fast),
                            opacity: isDefaultLevels ? 0.45 : 1.0,
                            child: Container(
                              padding: const EdgeInsets.symmetric(horizontal: 9, vertical: 4),
                              decoration: BoxDecoration(
                                color: scheme.surfaceContainerHigh.withValues(alpha: dark ? 0.72 : 0.85),
                                borderRadius: MewRadius.rPill,
                                border: Border.all(color: mc.subtleBorder, width: 0.8),
                              ),
                              child: Row(
                                mainAxisSize: MainAxisSize.min,
                                children: [
                                  Icon(Icons.restart_alt_rounded, size: 13, color: scheme.primary),
                                  const SizedBox(width: 3),
                                  Text(
                                    t('恢复默认', 'Reset default'),
                                    style: tt.labelSmall?.copyWith(
                                      fontSize: 11,
                                      fontWeight: FontWeight.w600,
                                      color: scheme.onSurface,
                                    ),
                                  ),
                                ],
                              ),
                            ),
                          ),
                        ),
                      ],
                    ),
                    child: AnimatedOpacity(
                      duration: MewMotion.duration(context, MewMotion.fast),
                      curve: MewMotion.decelerate,
                      opacity: _m.reasoning ? 1.0 : 0.64,
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          MewAnimatedSwitcher(
                            duration: MewMotion.fast,
                            slideOffset: 3,
                            alignment: Alignment.centerLeft,
                            child: _m.reasoning
                                ? Row(
                                    key: const ValueKey('reasoning-on-hint'),
                                    children: [
                                      Icon(Icons.tune_rounded, size: 14, color: scheme.primary),
                                      const SizedBox(width: 6),
                                      Expanded(
                                        child: Text(
                                          t(
                                            '选择该模型允许的思考档位，至少保留一项',
                                            'Pick allowed intensities for this model (keep at least one)',
                                          ),
                                          style: tt.bodySmall?.copyWith(fontSize: 11.5, color: scheme.onSurfaceVariant),
                                        ),
                                      ),
                                    ],
                                  )
                                : Container(
                                    key: const ValueKey('reasoning-off-hint'),
                                    padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 7),
                                    decoration: BoxDecoration(
                                      color: mc.warning.withValues(alpha: dark ? 0.12 : 0.08),
                                      borderRadius: MewRadius.rXs,
                                      border: Border.all(
                                        color: mc.warning.withValues(alpha: dark ? 0.28 : 0.22),
                                        width: 0.8,
                                      ),
                                    ),
                                    child: Row(
                                      children: [
                                        Icon(Icons.info_outline_rounded, size: 14, color: mc.warning),
                                        const SizedBox(width: 6),
                                        Expanded(
                                          child: Text(
                                            t(
                                              '「推理」已关闭 · 点击任意档位将自动开启并保存',
                                              'Reasoning is off · tap any level to enable and save',
                                            ),
                                            style: tt.bodySmall?.copyWith(
                                              fontSize: 11.5,
                                              color: scheme.onSurface.withValues(alpha: 0.88),
                                            ),
                                          ),
                                        ),
                                      ],
                                    ),
                                  ),
                          ),
                          const SizedBox(height: 12),
                          if (reduceMotion)
                            intensityBody
                          else
                            AnimatedSize(
                              duration: MewMotion.standard,
                              curve: MewMotion.decelerate,
                              alignment: Alignment.topLeft,
                              child: intensityBody,
                            ),
                          if (reduceMotion)
                            if (isGpt) _GptPersistentNote(dark: dark) else const SizedBox.shrink()
                          else
                            AnimatedSize(
                              duration: MewMotion.standard,
                              curve: MewMotion.decelerate,
                              alignment: Alignment.topLeft,
                              child: isGpt ? _GptPersistentNote(dark: dark) : const SizedBox.shrink(),
                            ),
                        ],
                      ),
                    ),
                  ),
                  sectionCard(
                    title: t('内置工具（服务端执行）', 'Built-in tools (server side)'),
                    child: _CapabilityGrid(items: builtInToolCards),
                  ),
                  sectionCard(
                    title: t('自定义请求头', 'Custom headers'),
                    child: Column(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        ..._kvEditor(_headers, 'X-Header', 'value'),
                        TextButton.icon(
                          onPressed: () => setState(
                            () => _headers = [..._headers, (TextEditingController(), TextEditingController())],
                          ),
                          icon: const Icon(Icons.add_rounded, size: 18),
                          label: Text(t('添加请求头', 'Add header')),
                        ),
                      ],
                    ),
                  ),
                  sectionCard(
                    title: t(
                      '自定义请求体（JSON 值，支持 a.b 路径，null 表示删除）',
                      'Custom body (JSON values, a.b paths, null removes)',
                    ),
                    child: Column(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        ..._kvEditor(_bodies, 'top_k', '20'),
                        TextButton.icon(
                          onPressed: () => setState(
                            () => _bodies = [..._bodies, (TextEditingController(), TextEditingController())],
                          ),
                          icon: const Icon(Icons.add_rounded, size: 18),
                          label: Text(t('添加字段', 'Add field')),
                        ),
                      ],
                    ),
                  ),
                ],
              ),
            ),
            Container(
              decoration: BoxDecoration(
                color: theme.scaffoldBackgroundColor.withValues(alpha: 0.94),
                border: Border(top: BorderSide(color: mc.subtleBorder, width: 0.8)),
              ),
              child: SafeArea(
                top: false,
                child: Padding(
                  padding: const EdgeInsets.fromLTRB(20, 10, 20, 12),
                  child: SizedBox(
                    width: double.infinity,
                    child: FilledButton(
                      style: FilledButton.styleFrom(
                        minimumSize: const Size.fromHeight(48),
                        shape: const StadiumBorder(),
                      ),
                      onPressed: _done,
                      child: Text(t('保存', 'Save')),
                    ),
                  ),
                ),
              ),
            ),
          ],
        ),
      ),
    );
  }

  List<Widget> _kvEditor(List<(TextEditingController, TextEditingController)> list, String k, String v) => [
    for (var i = 0; i < list.length; i++)
      Padding(
        padding: const EdgeInsets.only(bottom: 8),
        child: Row(
          children: [
            Expanded(
              child: TextField(
                controller: list[i].$1,
                decoration: InputDecoration(hintText: k),
              ),
            ),
            const SizedBox(width: 8),
            Expanded(
              child: TextField(
                controller: list[i].$2,
                decoration: InputDecoration(hintText: v),
              ),
            ),
            IconButton(icon: const Icon(Icons.remove_circle_outline_rounded), onPressed: () => _removeKv(list, i)),
          ],
        ),
      ),
  ];
}

class _MewModelTypeSelector extends StatelessWidget {
  const _MewModelTypeSelector({required this.selected, required this.onChanged});

  final ModelType selected;
  final ValueChanged<ModelType> onChanged;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mc = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    final items = [
      (type: ModelType.chat, icon: Icons.chat_bubble_outline_rounded, label: t('对话', 'Chat')),
      (type: ModelType.image, icon: Icons.palette_outlined, label: t('绘图', 'Image')),
      (type: ModelType.embedding, icon: Icons.data_array_rounded, label: t('嵌入', 'Embed')),
    ];
    final activeIndex = items.indexWhere((e) => e.type == selected).clamp(0, items.length - 1);
    final alignX = -1.0 + (2.0 * activeIndex / (items.length - 1));
    final trackColor = Color.alphaBlend(
      scheme.primary.withValues(alpha: dark ? 0.05 : 0.035),
      scheme.surfaceContainerHigh,
    );

    return Container(
      height: 44,
      padding: const EdgeInsets.all(4),
      decoration: BoxDecoration(
        color: trackColor,
        borderRadius: MewRadius.rMd,
        border: Border.all(color: mc.subtleBorder, width: 0.85),
      ),
      child: Stack(
        children: [
          Positioned.fill(
            child: AnimatedAlign(
              duration: MewMotion.duration(context, MewMotion.standard),
              curve: MewMotion.decelerate,
              alignment: Alignment(alignX, 0),
              child: FractionallySizedBox(
                widthFactor: 1 / items.length,
                heightFactor: 1,
                child: DecoratedBox(
                  decoration: BoxDecoration(
                    color: mc.elevatedSurface,
                    borderRadius: BorderRadius.circular(MewRadius.md - 4),
                    border: Border.all(color: scheme.primary.withValues(alpha: dark ? 0.28 : 0.18), width: 0.85),
                    boxShadow: MewShadows.soft(context),
                  ),
                ),
              ),
            ),
          ),
          Row(
            children: [
              for (final item in items)
                Expanded(
                  child: Semantics(
                    selected: item.type == selected,
                    button: true,
                    label: item.label,
                    child: MewPressScale(
                      scale: 0.96,
                      pressedOpacity: 0.88,
                      onTap: () {
                        if (item.type != selected) onChanged(item.type);
                      },
                      child: SizedBox.expand(
                        child: Row(
                          mainAxisAlignment: MainAxisAlignment.center,
                          children: [
                            Icon(
                              item.icon,
                              size: 16,
                              color: item.type == selected ? scheme.primary : scheme.onSurfaceVariant,
                            ),
                            const SizedBox(width: 6),
                            Flexible(
                              child: Text(
                                item.label,
                                maxLines: 1,
                                overflow: TextOverflow.ellipsis,
                                style: theme.textTheme.labelLarge?.copyWith(
                                  fontSize: 13,
                                  fontWeight: item.type == selected ? FontWeight.w700 : FontWeight.w500,
                                  color: item.type == selected ? scheme.primary : scheme.onSurfaceVariant,
                                ),
                              ),
                            ),
                          ],
                        ),
                      ),
                    ),
                  ),
                ),
            ],
          ),
        ],
      ),
    );
  }
}

class _CapabilityItem {
  const _CapabilityItem({
    required this.icon,
    required this.label,
    required this.subtitle,
    required this.selected,
    required this.onChanged,
  });

  final IconData icon;
  final String label;
  final String subtitle;
  final bool selected;
  final ValueChanged<bool> onChanged;
}

class _CapabilityGrid extends StatelessWidget {
  const _CapabilityGrid({required this.items, this.minTwoColWidth = 312});

  final List<_CapabilityItem> items;
  final double minTwoColWidth;

  @override
  Widget build(BuildContext context) {
    return LayoutBuilder(
      builder: (context, constraints) {
        final twoCols = constraints.maxWidth >= minTwoColWidth;
        const gap = 8.0;
        if (!twoCols) {
          return Column(
            children: [
              for (var i = 0; i < items.length; i++) ...[
                if (i > 0) const SizedBox(height: gap),
                _MewCapabilitySwitchCard(item: items[i]),
              ],
            ],
          );
        }
        final rows = <Widget>[];
        for (var i = 0; i < items.length; i += 2) {
          if (i > 0) rows.add(const SizedBox(height: gap));
          rows.add(
            Row(
              children: [
                Expanded(child: _MewCapabilitySwitchCard(item: items[i])),
                const SizedBox(width: gap),
                Expanded(
                  child: i + 1 < items.length ? _MewCapabilitySwitchCard(item: items[i + 1]) : const SizedBox.shrink(),
                ),
              ],
            ),
          );
        }
        return Column(children: rows);
      },
    );
  }
}

class _MewCapabilitySwitchCard extends StatelessWidget {
  const _MewCapabilitySwitchCard({required this.item});

  final _CapabilityItem item;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mc = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    final selected = item.selected;

    return Semantics(
      toggled: selected,
      button: true,
      label: item.label,
      child: MewPressScale(
        scale: 0.97,
        onTap: () => item.onChanged(!selected),
        child: MewAnimatedSurface(
          duration: MewMotion.fast,
          padding: const EdgeInsets.symmetric(horizontal: 9, vertical: 9),
          borderRadius: BorderRadius.circular(16),
          color: selected ? scheme.primary.withValues(alpha: dark ? 0.13 : 0.07) : mc.cardSurface,
          borderColor: selected ? scheme.primary.withValues(alpha: dark ? 0.48 : 0.42) : mc.subtleBorder,
          borderWidth: selected ? 1.0 : 0.9,
          child: Row(
            children: [
              AnimatedContainer(
                duration: MewMotion.duration(context, MewMotion.fast),
                curve: MewMotion.decelerate,
                width: 32,
                height: 32,
                decoration: BoxDecoration(
                  color: scheme.primary.withValues(alpha: selected ? (dark ? 0.22 : 0.16) : (dark ? 0.09 : 0.07)),
                  borderRadius: BorderRadius.circular(10),
                ),
                child: Icon(item.icon, size: 17.5, color: selected ? scheme.primary : scheme.onSurfaceVariant),
              ),
              const SizedBox(width: 7),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  mainAxisSize: MainAxisSize.min,
                  children: [
                    Text(
                      item.label,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: theme.textTheme.labelLarge?.copyWith(
                        fontSize: 12.5,
                        fontWeight: selected ? FontWeight.w700 : FontWeight.w600,
                        color: selected ? scheme.onSurface : scheme.onSurface.withValues(alpha: 0.88),
                        height: 1.15,
                      ),
                    ),
                    const SizedBox(height: 1.5),
                    Text(
                      item.subtitle,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: theme.textTheme.labelSmall?.copyWith(
                        fontSize: 10,
                        color: selected ? scheme.primary.withValues(alpha: 0.9) : scheme.onSurfaceVariant,
                        height: 1.15,
                      ),
                    ),
                  ],
                ),
              ),
              const SizedBox(width: 4),
              _MewMiniSwitch(value: selected),
            ],
          ),
        ),
      ),
    );
  }
}

class _MewMiniSwitch extends StatelessWidget {
  const _MewMiniSwitch({required this.value});

  final bool value;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mc = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    final duration = MewMotion.duration(context, MewMotion.fast);
    final offTrack = Color.alphaBlend(scheme.outline.withValues(alpha: dark ? 0.42 : 0.34), mc.subtleBorder);

    return AnimatedContainer(
      duration: duration,
      curve: MewMotion.decelerate,
      width: 36,
      height: 20,
      padding: const EdgeInsets.all(2),
      decoration: BoxDecoration(color: value ? scheme.primary : offTrack, borderRadius: MewRadius.rPill),
      child: AnimatedAlign(
        duration: duration,
        curve: MewMotion.decelerate,
        alignment: value ? Alignment.centerRight : Alignment.centerLeft,
        child: Container(
          width: 16,
          height: 16,
          decoration: BoxDecoration(
            color: value ? scheme.onPrimary : mc.elevatedSurface,
            shape: BoxShape.circle,
            boxShadow: [
              BoxShadow(
                color: mc.shadowColor.withValues(alpha: dark ? 0.35 : 0.16),
                blurRadius: 4,
                offset: const Offset(0, 1),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

class _MewIntensityPill extends StatelessWidget {
  const _MewIntensityPill({
    super.key,
    required this.level,
    required this.selected,
    required this.onlySelected,
    required this.onTap,
  });

  final ReasoningLevel level;
  final bool selected;
  final bool onlySelected;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mc = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    final isPersistent = level == ReasoningLevel.persistent;
    final accent = isPersistent ? Color.lerp(scheme.primary, mc.warning, 0.32)! : scheme.primary;

    final pill = Semantics(
      toggled: selected,
      button: true,
      label: level.displayName,
      child: MewPressScale(
        scale: 0.94,
        onTap: onTap,
        child: MewAnimatedSurface(
          duration: MewMotion.fast,
          padding: EdgeInsets.symmetric(horizontal: isPersistent ? 11 : 12, vertical: 8),
          borderRadius: MewRadius.rPill,
          color: selected ? accent.withValues(alpha: dark ? 0.22 : 0.12) : mc.cardSurface,
          borderColor: selected
              ? accent.withValues(alpha: dark ? 0.62 : 0.50)
              : (isPersistent ? accent.withValues(alpha: dark ? 0.32 : 0.26) : mc.subtleBorder),
          borderWidth: selected ? 1.1 : 0.9,
          child: Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              if (isPersistent) ...[
                Icon(
                  Icons.all_inclusive_rounded,
                  size: 14.5,
                  color: selected ? accent : accent.withValues(alpha: 0.78),
                ),
                const SizedBox(width: 5),
              ] else ...[
                AnimatedContainer(
                  duration: MewMotion.duration(context, MewMotion.fast),
                  curve: MewMotion.decelerate,
                  width: 7,
                  height: 7,
                  decoration: BoxDecoration(
                    shape: BoxShape.circle,
                    color: selected ? accent : scheme.outlineVariant.withValues(alpha: dark ? 0.75 : 0.95),
                  ),
                ),
                const SizedBox(width: 6),
              ],
              Text(
                level.displayName,
                style: theme.textTheme.labelMedium?.copyWith(
                  fontSize: 12.5,
                  fontWeight: selected ? FontWeight.w700 : FontWeight.w500,
                  color: selected ? (isPersistent ? accent : scheme.onSurface) : scheme.onSurfaceVariant,
                ),
              ),
              if (isPersistent) ...[
                const SizedBox(width: 5),
                Container(
                  padding: const EdgeInsets.symmetric(horizontal: 5, vertical: 1),
                  decoration: BoxDecoration(
                    color: accent.withValues(alpha: selected ? (dark ? 0.26 : 0.16) : (dark ? 0.14 : 0.09)),
                    borderRadius: MewRadius.rPill,
                  ),
                  child: Text(
                    'GPT',
                    style: theme.textTheme.labelSmall?.copyWith(
                      fontSize: 9,
                      fontWeight: FontWeight.w800,
                      letterSpacing: 0.3,
                      color: accent,
                      height: 1.15,
                    ),
                  ),
                ),
              ],
            ],
          ),
        ),
      ),
    );

    if (!onlySelected) return pill;
    return Tooltip(message: t('至少保留一个思考档位', 'Keep at least one intensity'), child: pill);
  }
}

class _MicroTag extends StatelessWidget {
  const _MicroTag({super.key, required this.label, this.icon});

  final String label;
  final IconData? icon;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mc = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    final accent = Color.lerp(scheme.primary, mc.warning, 0.32)!;
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 7, vertical: 2.5),
      decoration: BoxDecoration(
        color: accent.withValues(alpha: dark ? 0.18 : 0.11),
        borderRadius: MewRadius.rPill,
        border: Border.all(color: accent.withValues(alpha: dark ? 0.36 : 0.28), width: 0.8),
      ),
      child: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          if (icon != null) ...[Icon(icon, size: 11.5, color: accent), const SizedBox(width: 3)],
          Text(
            label,
            style: theme.textTheme.labelSmall?.copyWith(
              fontSize: 10,
              fontWeight: FontWeight.w800,
              letterSpacing: 0.35,
              color: accent,
              height: 1.1,
            ),
          ),
        ],
      ),
    );
  }
}

class _GptPersistentNote extends StatelessWidget {
  const _GptPersistentNote({required this.dark});

  final bool dark;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mc = MewThemeColors.of(context);
    final accent = Color.lerp(scheme.primary, mc.warning, 0.32)!;
    return Padding(
      padding: const EdgeInsets.only(top: 10),
      child: Row(
        children: [
          Icon(Icons.all_inclusive_rounded, size: 14, color: accent),
          const SizedBox(width: 6),
          Expanded(
            child: Text(
              t(
                '已识别为 GPT 模型 · Persistent 支持超长时域自主深度思考（默认不勾选）',
                'GPT model detected · Persistent enables long-horizon reasoning (off by default)',
              ),
              style: theme.textTheme.labelSmall?.copyWith(
                fontSize: 11,
                color: dark ? accent.withValues(alpha: 0.9) : scheme.onSurfaceVariant,
              ),
            ),
          ),
        ],
      ),
    );
  }
}
