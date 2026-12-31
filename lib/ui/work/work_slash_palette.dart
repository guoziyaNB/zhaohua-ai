import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../../core/i18n.dart';
import '../../work/work_slash_commands.dart';
import '../theme.dart';
import '../widgets/desktop_layout.dart';

/// Elevated floating slash command palette (`Actions`) rendered directly above
/// `WorkComposer` while typing `/` or toggling the `/` quick button.
class WorkSlashPalette extends StatefulWidget {
  const WorkSlashPalette({
    super.key,
    required this.commands,
    required this.activeIndex,
    required this.onSelect,
    this.onHoverIndex,
    this.engineLabel = 'Codex CLI',
    this.maxHeight = 296.0,
    this.bottomMargin = 8.0,
  });

  final List<WorkSlashCommand> commands;
  final int activeIndex;
  final ValueChanged<WorkSlashCommand> onSelect;
  final ValueChanged<int>? onHoverIndex;
  final String engineLabel;
  final double maxHeight;
  final double bottomMargin;

  @override
  State<WorkSlashPalette> createState() => _WorkSlashPaletteState();
}

class _WorkSlashPaletteState extends State<WorkSlashPalette> {
  final _scrollCtrl = ScrollController();
  static const double _estimatedRowHeight = 49.0;

  @override
  void didUpdateWidget(covariant WorkSlashPalette oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.activeIndex != widget.activeIndex ||
        oldWidget.commands.length != widget.commands.length ||
        oldWidget.maxHeight != widget.maxHeight) {
      WidgetsBinding.instance.addPostFrameCallback((_) => _scrollActiveIntoView());
    }
  }

  @override
  void dispose() {
    _scrollCtrl.dispose();
    super.dispose();
  }

  void _scrollActiveIntoView() {
    if (!mounted || !_scrollCtrl.hasClients || widget.commands.isEmpty) return;
    final idx = widget.activeIndex.clamp(0, widget.commands.length - 1);
    final itemTop = idx * _estimatedRowHeight;
    final itemBottom = itemTop + _estimatedRowHeight;
    final viewport = _scrollCtrl.position.viewportDimension;
    final current = _scrollCtrl.offset;
    final maxScroll = _scrollCtrl.position.maxScrollExtent;

    double? target;
    if (itemTop < current) {
      target = itemTop;
    } else if (itemBottom > current + viewport) {
      target = itemBottom - viewport;
    }
    if (target != null) {
      unawaited(
        _scrollCtrl.animateTo(
          target.clamp(0.0, maxScroll),
          duration: const Duration(milliseconds: 110),
          curve: Curves.easeOutCubic,
        ),
      );
    }
  }

  @override
  Widget build(BuildContext context) {
    if (widget.commands.isEmpty) return const SizedBox.shrink();

    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    final showKeyHint = MewDesktop.isDesktop || MediaQuery.sizeOf(context).width >= 600;
    final safeActiveIndex = widget.activeIndex.clamp(0, widget.commands.length - 1);
    const radius = BorderRadius.all(Radius.circular(20));

    final palette = ConstrainedBox(
      constraints: BoxConstraints(maxHeight: widget.maxHeight),
      child: Container(
        key: const ValueKey('work-slash-palette'),
        decoration: BoxDecoration(borderRadius: radius, boxShadow: MewShadows.popover(context)),
        child: Material(
          color: mew.elevatedSurface.withValues(alpha: dark ? 0.98 : 0.99),
          shape: RoundedRectangleBorder(
            borderRadius: radius,
            side: BorderSide(color: mew.cardBorder.withValues(alpha: dark ? 0.92 : 0.95), width: 0.9),
          ),
          clipBehavior: Clip.antiAlias,
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              Padding(
                padding: const EdgeInsets.fromLTRB(16, 9, 14, 6),
                child: Row(
                  children: [
                    Expanded(
                      child: Text(
                        widget.engineLabel.trim().isEmpty
                            ? t('快捷指令', 'Commands')
                            : t('${widget.engineLabel.trim()} 快捷指令', '${widget.engineLabel.trim()} Commands'),
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: theme.textTheme.titleSmall?.copyWith(
                          fontSize: 13.8,
                          fontWeight: FontWeight.w700,
                          letterSpacing: -0.2,
                          color: scheme.onSurface,
                        ),
                      ),
                    ),
                    const SizedBox(width: 8),
                    if (showKeyHint)
                      Container(
                        padding: const EdgeInsets.symmetric(horizontal: 7, vertical: 2),
                        decoration: BoxDecoration(
                          color: scheme.surfaceContainerHigh.withValues(alpha: dark ? 0.65 : 0.85),
                          borderRadius: BorderRadius.circular(7),
                          border: Border.all(color: mew.subtleBorder, width: 0.7),
                        ),
                        child: Text(
                          '↑↓ ⏎',
                          style: theme.textTheme.labelSmall?.copyWith(
                            fontSize: 10.5,
                            fontWeight: FontWeight.w600,
                            letterSpacing: 0.6,
                            color: scheme.onSurfaceVariant,
                          ),
                        ),
                      ),
                  ],
                ),
              ),
              Flexible(
                child: SingleChildScrollView(
                  controller: _scrollCtrl,
                  padding: const EdgeInsets.fromLTRB(8, 0, 8, 8),
                  child: Column(
                    mainAxisSize: MainAxisSize.min,
                    crossAxisAlignment: CrossAxisAlignment.stretch,
                    children: [
                      for (var index = 0; index < widget.commands.length; index++) ...[
                        if (index > 0) const SizedBox(height: 2),
                        _SlashCommandRow(
                          command: widget.commands[index],
                          active: index == safeActiveIndex,
                          onHover: () => widget.onHoverIndex?.call(index),
                          onTap: () {
                            unawaited(HapticFeedback.selectionClick());
                            widget.onSelect(widget.commands[index]);
                          },
                        ),
                      ],
                    ],
                  ),
                ),
              ),
            ],
          ),
        ),
      ),
    );

    if (widget.bottomMargin <= 0) return palette;
    return Padding(
      padding: EdgeInsets.only(bottom: widget.bottomMargin),
      child: palette,
    );
  }
}

class _SlashCommandRow extends StatelessWidget {
  const _SlashCommandRow({required this.command, required this.active, required this.onHover, required this.onTap});

  final WorkSlashCommand command;
  final bool active;
  final VoidCallback onHover;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    final iconColor = command.id == WorkSlashCommandId.stop ? scheme.error : scheme.primary;
    final badgeBg = command.id == WorkSlashCommandId.stop
        ? scheme.error.withValues(alpha: dark ? 0.20 : 0.10)
        : scheme.primary.withValues(alpha: dark ? 0.18 : 0.10);
    final rowBg = active
        ? (dark ? scheme.surfaceContainerHigh.withValues(alpha: 0.92) : mew.accentSoft.withValues(alpha: 0.92))
        : Colors.transparent;

    return MouseRegion(
      onEnter: (_) => onHover(),
      child: Material(
        color: rowBg,
        borderRadius: const BorderRadius.all(Radius.circular(12)),
        clipBehavior: Clip.antiAlias,
        child: InkWell(
          key: ValueKey('work-slash-item-${command.name}'),
          borderRadius: const BorderRadius.all(Radius.circular(12)),
          onTap: onTap,
          child: Padding(
            padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 7),
            child: Row(
              children: [
                Container(
                  width: 30,
                  height: 30,
                  decoration: BoxDecoration(
                    color: badgeBg,
                    borderRadius: const BorderRadius.all(Radius.circular(8)),
                    border: active
                        ? Border.all(color: iconColor.withValues(alpha: dark ? 0.36 : 0.22), width: 0.75)
                        : null,
                  ),
                  child: Icon(_iconForSlashCommand(command.iconKey), size: 16, color: iconColor),
                ),
                const SizedBox(width: 10),
                Expanded(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      Row(
                        children: [
                          Text(
                            '/${command.name}',
                            style: theme.textTheme.bodyMedium?.copyWith(
                              fontSize: 13.8,
                              fontWeight: FontWeight.w700,
                              color: command.id == WorkSlashCommandId.stop && active ? scheme.error : scheme.onSurface,
                              height: 1.2,
                            ),
                          ),
                          if (command.argHint.isNotEmpty) ...[
                            const SizedBox(width: 6),
                            Flexible(
                              child: Text(
                                command.argHint,
                                maxLines: 1,
                                overflow: TextOverflow.ellipsis,
                                style: theme.textTheme.labelSmall?.copyWith(
                                  fontSize: 11.4,
                                  fontWeight: FontWeight.w500,
                                  color: scheme.onSurfaceVariant.withValues(alpha: 0.70),
                                  height: 1.2,
                                ),
                              ),
                            ),
                          ],
                        ],
                      ),
                      const SizedBox(height: 1.5),
                      Text(
                        t(command.descriptionZh, command.descriptionEn),
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: theme.textTheme.labelSmall?.copyWith(
                          fontSize: 12.0,
                          color: scheme.onSurfaceVariant,
                          height: 1.25,
                        ),
                      ),
                    ],
                  ),
                ),
              ],
            ),
          ),
        ),
      ),
    );
  }
}

IconData _iconForSlashCommand(String iconKey) => switch (iconKey) {
  'compress' => Icons.compress_rounded,
  'rate_review' => Icons.rate_review_outlined,
  'checklist' => Icons.checklist_rounded,
  'description' => Icons.description_outlined,
  'info' => Icons.info_outline_rounded,
  'add_comment' => Icons.add_comment_outlined,
  'call_split' => Icons.call_split_rounded,
  'bookmark_add' => Icons.bookmark_add_outlined,
  'history' => Icons.history_rounded,
  'extension' => Icons.extension_outlined,
  'monitoring' => Icons.analytics_outlined,
  'storage' => Icons.storage_rounded,
  'download' => Icons.download_outlined,
  'stop_circle' => Icons.stop_circle_outlined,
  'undo' => Icons.undo_rounded,
  'terminal' => Icons.terminal_rounded,
  'ps' => Icons.developer_board_rounded,
  'medical_services' => Icons.medical_services_outlined,
  'payments' => Icons.payments_outlined,
  _ => Icons.terminal_rounded,
};
