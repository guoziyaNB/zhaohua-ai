import 'dart:math' as math;

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../../core/i18n.dart';
import '../../data/assistant.dart';
import '../theme.dart';
import '../widgets/common.dart';
import '../widgets/motion.dart';
import 'compact_popover.dart';

/// Outcome returned by [showAssistantPickerPopover].
sealed class AssistantPickerResult {
  const AssistantPickerResult();
}

final class AssistantPicked extends AssistantPickerResult {
  const AssistantPicked(this.assistant);
  final Assistant assistant;
}

final class ManageAssistantsRequested extends AssistantPickerResult {
  const ManageAssistantsRequested();
}

/// Shows an anchored floating dropdown popover for switching assistants or
/// jumping to assistant management. Opens upward near the bottom of the screen,
/// tracks anchor movement as the software keyboard dismisses when
/// [anchorContext] is supplied, and clamps strictly within the viewport safe
/// area.
Future<AssistantPickerResult?> showAssistantPickerPopover(
  BuildContext context, {
  required Rect anchorRect,
  BuildContext? anchorContext,
  required List<Assistant> assistants,
  required String currentAssistantId,
}) {
  FocusManager.instance.primaryFocus?.unfocus();
  final theme = Theme.of(context);
  final dark = theme.brightness == Brightness.dark;
  final disableAnim = MewMotion.reduceMotion(context);
  final media = MediaQuery.of(context);
  final safeInsets = _safeInsetsFor(media);
  const gap = 8.0;
  final spaceAbove = math.max(0.0, anchorRect.top - safeInsets.top - gap);
  final spaceBelow = math.max(0.0, media.size.height - safeInsets.bottom - anchorRect.bottom - gap);
  final openUpward = spaceAbove >= spaceBelow;

  return showGeneralDialog<AssistantPickerResult>(
    context: context,
    barrierDismissible: true,
    barrierLabel: MaterialLocalizations.of(context).modalBarrierDismissLabel,
    barrierColor: Colors.black.withValues(alpha: dark ? 0.30 : 0.10),
    transitionDuration: disableAnim ? Duration.zero : MewMotion.fast,
    pageBuilder: (dialogContext, _, _) => _AssistantPopoverScaffold(
      anchorRect: anchorRect,
      anchorContext: anchorContext,
      assistants: assistants,
      currentAssistantId: currentAssistantId,
    ),
    transitionBuilder: (dialogContext, animation, _, child) {
      if (disableAnim) return child;
      final progress = animation.drive(CurveTween(curve: MewMotion.decelerate));
      final slideStart = openUpward ? 6.0 : -6.0;
      return FadeTransition(
        opacity: progress,
        child: AnimatedBuilder(
          animation: progress,
          builder: (context, inner) => Transform.translate(
            offset: Offset(0, (1.0 - progress.value) * slideStart),
            child: Transform.scale(
              alignment: openUpward ? Alignment.bottomCenter : Alignment.topCenter,
              scale: 0.94 + 0.06 * progress.value,
              child: inner,
            ),
          ),
          child: child,
        ),
      );
    },
  );
}

EdgeInsets _safeInsetsFor(MediaQueryData media) => EdgeInsets.fromLTRB(
  media.padding.left + 10,
  media.padding.top + 10,
  media.padding.right + 10,
  math.max(media.padding.bottom, media.viewInsets.bottom) + 10,
);

class _AssistantPopoverScaffold extends StatefulWidget {
  const _AssistantPopoverScaffold({
    required this.anchorRect,
    required this.anchorContext,
    required this.assistants,
    required this.currentAssistantId,
  });

  final Rect anchorRect;
  final BuildContext? anchorContext;
  final List<Assistant> assistants;
  final String currentAssistantId;

  @override
  State<_AssistantPopoverScaffold> createState() => _AssistantPopoverScaffoldState();
}

class _AssistantPopoverScaffoldState extends State<_AssistantPopoverScaffold> with WidgetsBindingObserver {
  Rect? _liveAnchorRect;
  double _initialViewInsetsBottom = 0;
  double _initialViewportHeight = 0;
  double _lastViewInsetsBottom = 0;
  bool _capturedInitialMetrics = false;
  bool _postFrameScheduled = false;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
  }

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    final media = MediaQuery.of(context);
    if (!_capturedInitialMetrics) {
      _capturedInitialMetrics = true;
      _initialViewInsetsBottom = media.viewInsets.bottom;
      _initialViewportHeight = media.size.height;
      _lastViewInsetsBottom = media.viewInsets.bottom;
      if (widget.anchorContext != null) {
        _schedulePostFrameMeasure();
      }
    } else if (media.viewInsets.bottom != _lastViewInsetsBottom) {
      _lastViewInsetsBottom = media.viewInsets.bottom;
      _schedulePostFrameMeasure();
    }
  }

  @override
  void didChangeMetrics() {
    super.didChangeMetrics();
    _schedulePostFrameMeasure();
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    super.dispose();
  }

  Rect? _measureAnchorContext() {
    final anchorContext = widget.anchorContext;
    if (anchorContext == null || !anchorContext.mounted) return null;
    final render = anchorContext.findRenderObject();
    if (render is RenderBox && render.hasSize && render.attached) {
      return anchorRectOf(anchorContext);
    }
    return null;
  }

  void _schedulePostFrameMeasure() {
    if (_postFrameScheduled) return;
    _postFrameScheduled = true;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      _postFrameScheduled = false;
      if (!mounted) return;
      final currentInsetsBottom = MediaQuery.of(context).viewInsets.bottom;
      final measured = widget.anchorContext != null ? _measureAnchorContext() : null;
      final anchorChanged = measured != null && measured != (_liveAnchorRect ?? widget.anchorRect);
      final insetsChanged = currentInsetsBottom != _lastViewInsetsBottom;
      if (anchorChanged || insetsChanged) {
        setState(() {
          if (measured != null) _liveAnchorRect = measured;
          _lastViewInsetsBottom = currentInsetsBottom;
        });
      }
    });
  }

  Rect _resolveEffectiveAnchor(MediaQueryData media) {
    if (widget.anchorContext != null) {
      return _liveAnchorRect ?? widget.anchorRect;
    }
    final initial = widget.anchorRect;
    if (_initialViewInsetsBottom > 0 && initial.bottom >= _initialViewportHeight - _initialViewInsetsBottom - 160) {
      final delta = (_initialViewInsetsBottom - media.viewInsets.bottom).clamp(0.0, _initialViewInsetsBottom);
      if (delta > 0) {
        final visibleBottom = math.max(
          0.0,
          media.size.height - math.max(media.padding.bottom, media.viewInsets.bottom),
        );
        final maxTop = math.max(0.0, visibleBottom - initial.height);
        final minTop = math.min(media.padding.top, maxTop);
        final clampedTop = (initial.top + delta).clamp(minTop, maxTop);
        return Rect.fromLTWH(initial.left, clampedTop, initial.width, initial.height);
      }
    }
    return initial;
  }

  @override
  Widget build(BuildContext context) {
    final media = MediaQuery.of(context);
    final effectiveAnchor = _resolveEffectiveAnchor(media);
    final safeInsets = _safeInsetsFor(media);
    const gap = 8.0;
    final spaceAbove = math.max(0.0, effectiveAnchor.top - safeInsets.top - gap);
    final spaceBelow = math.max(0.0, media.size.height - safeInsets.bottom - effectiveAnchor.bottom - gap);
    final openUpward = spaceAbove >= spaceBelow;
    final availableVerticalSpace = math.max(spaceAbove, spaceBelow);

    final safeWidth = math.max(0.0, media.size.width - safeInsets.horizontal);
    final minWidth = math.min(220.0, safeWidth);
    final width = effectiveAnchor.width.clamp(minWidth, safeWidth);
    final maxHeight = math.max(0.0, math.min(360.0, availableVerticalSpace));

    return Material(
      type: MaterialType.transparency,
      child: CustomSingleChildLayout(
        delegate: _AssistantPopoverLayoutDelegate(
          anchorRect: effectiveAnchor,
          safeInsets: safeInsets,
          openUpward: openUpward,
          maxPopoverHeight: maxHeight,
        ),
        child: _AssistantPopoverCard(
          key: const ValueKey('sidebar-assistant-popover'),
          width: width,
          maxHeight: maxHeight,
          assistants: widget.assistants,
          currentAssistantId: widget.currentAssistantId,
        ),
      ),
    );
  }
}

class _AssistantPopoverLayoutDelegate extends SingleChildLayoutDelegate {
  const _AssistantPopoverLayoutDelegate({
    required this.anchorRect,
    required this.safeInsets,
    required this.openUpward,
    required this.maxPopoverHeight,
  });

  final Rect anchorRect;
  final EdgeInsets safeInsets;
  final bool openUpward;
  final double maxPopoverHeight;

  static const _gap = 8.0;

  @override
  BoxConstraints getConstraintsForChild(BoxConstraints constraints) {
    final safeHeight = math.max(0.0, constraints.maxHeight - safeInsets.vertical);
    return BoxConstraints(
      maxWidth: math.max(0.0, constraints.maxWidth - safeInsets.horizontal),
      maxHeight: math.min(maxPopoverHeight, safeHeight),
    );
  }

  @override
  Offset getPositionForChild(Size size, Size childSize) {
    final minX = safeInsets.left;
    final maxX = math.max(minX, size.width - safeInsets.right - childSize.width);
    final x = anchorRect.left.clamp(minX, maxX);

    final minY = safeInsets.top;
    final maxY = math.max(minY, size.height - safeInsets.bottom - childSize.height);
    final targetY = openUpward ? anchorRect.top - _gap - childSize.height : anchorRect.bottom + _gap;
    final y = targetY.clamp(minY, maxY);
    return Offset(x, y);
  }

  @override
  bool shouldRelayout(_AssistantPopoverLayoutDelegate oldDelegate) =>
      oldDelegate.anchorRect != anchorRect ||
      oldDelegate.safeInsets != safeInsets ||
      oldDelegate.openUpward != openUpward ||
      oldDelegate.maxPopoverHeight != maxPopoverHeight;
}

class _AssistantPopoverCard extends StatelessWidget {
  const _AssistantPopoverCard({
    super.key,
    required this.width,
    required this.maxHeight,
    required this.assistants,
    required this.currentAssistantId,
  });

  final double width;
  final double maxHeight;
  final List<Assistant> assistants;
  final String currentAssistantId;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    const radius = MewRadius.rMd;

    return Semantics(
      namesRoute: true,
      label: t('切换助手', 'Switch assistant'),
      child: Container(
        width: width,
        constraints: BoxConstraints(maxHeight: maxHeight),
        decoration: BoxDecoration(borderRadius: radius, boxShadow: MewShadows.popover(context)),
        child: Material(
          color: mew.elevatedSurface,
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
                padding: const EdgeInsets.fromLTRB(14, 11, 12, 9),
                child: Row(
                  children: [
                    Expanded(
                      child: Text(
                        t('切换助手', 'Switch assistant'),
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: theme.textTheme.labelLarge?.copyWith(
                          color: scheme.onSurface,
                          fontWeight: FontWeight.w700,
                          letterSpacing: -0.1,
                        ),
                      ),
                    ),
                    const SizedBox(width: 8),
                    MewPillBadge(label: MewL10n.assistantsCount(assistants.length), compact: true),
                  ],
                ),
              ),
              Divider(height: 1, thickness: 0.7, color: mew.cardBorder.withValues(alpha: 0.85)),
              if (assistants.isNotEmpty)
                Flexible(
                  child: ListView.separated(
                    padding: const EdgeInsets.all(6),
                    shrinkWrap: true,
                    itemCount: assistants.length,
                    separatorBuilder: (_, _) => const SizedBox(height: 2),
                    itemBuilder: (context, index) {
                      final assistant = assistants[index];
                      return _AssistantPopoverRow(assistant: assistant, selected: assistant.id == currentAssistantId);
                    },
                  ),
                ),
              Divider(height: 1, thickness: 0.7, color: mew.cardBorder.withValues(alpha: 0.85)),
              Padding(
                padding: const EdgeInsets.all(6),
                child: InkWell(
                  key: const ValueKey('assistant-popover-manage'),
                  borderRadius: MewRadius.rSm,
                  onTap: () {
                    HapticFeedback.selectionClick();
                    Navigator.of(context).pop(const ManageAssistantsRequested());
                  },
                  child: Padding(
                    padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 8),
                    child: Row(
                      children: [
                        Container(
                          width: 30,
                          height: 30,
                          decoration: BoxDecoration(
                            color: mew.accentSoft.withValues(alpha: dark ? 0.85 : 0.95),
                            shape: BoxShape.circle,
                            border: Border.all(color: mew.cardBorder.withValues(alpha: 0.7), width: 0.75),
                          ),
                          child: Icon(Icons.manage_accounts_outlined, size: 16.5, color: scheme.primary),
                        ),
                        const SizedBox(width: 10),
                        Expanded(
                          child: Text(
                            t('管理助手', 'Manage assistants'),
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: theme.textTheme.bodyMedium?.copyWith(
                              fontSize: 13.5,
                              fontWeight: FontWeight.w600,
                              color: scheme.onSurface,
                            ),
                          ),
                        ),
                        Icon(
                          Icons.chevron_right_rounded,
                          size: 18,
                          color: scheme.onSurfaceVariant.withValues(alpha: 0.75),
                        ),
                      ],
                    ),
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

class _AssistantPopoverRow extends StatelessWidget {
  const _AssistantPopoverRow({required this.assistant, required this.selected});

  final Assistant assistant;
  final bool selected;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    final name = assistant.name.trim().isEmpty ? 'ZhaoHuaBot' : assistant.name.trim();
    final preview = assistant.systemPrompt.replaceAll(RegExp(r'\s+'), ' ').trim();

    return Material(
      color: selected ? mew.accentSoft.withValues(alpha: dark ? 0.92 : 0.98) : Colors.transparent,
      shape: RoundedRectangleBorder(
        borderRadius: MewRadius.rSm,
        side: selected
            ? BorderSide(color: scheme.primary.withValues(alpha: dark ? 0.42 : 0.30), width: 0.9)
            : BorderSide.none,
      ),
      clipBehavior: Clip.antiAlias,
      child: InkWell(
        key: ValueKey('assistant-popover-item-${assistant.id}'),
        borderRadius: MewRadius.rSm,
        onTap: () {
          HapticFeedback.selectionClick();
          Navigator.of(context).pop(AssistantPicked(assistant));
        },
        child: Padding(
          padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 8),
          child: Row(
            children: [
              Container(
                padding: const EdgeInsets.all(1.5),
                decoration: BoxDecoration(
                  shape: BoxShape.circle,
                  border: Border.all(
                    color: selected
                        ? scheme.primary.withValues(alpha: dark ? 0.65 : 0.50)
                        : mew.cardBorder.withValues(alpha: 0.7),
                    width: selected ? 1.2 : 0.75,
                  ),
                ),
                child: ClipOval(
                  child: AvatarView(value: assistant.avatar, fallback: name, size: 34),
                ),
              ),
              const SizedBox(width: 10),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  mainAxisSize: MainAxisSize.min,
                  children: [
                    Text(
                      name,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: theme.textTheme.titleSmall?.copyWith(
                        fontSize: 13.8,
                        fontWeight: selected ? FontWeight.w700 : FontWeight.w600,
                        color: selected ? scheme.onSurface : scheme.onSurface.withValues(alpha: 0.92),
                        height: 1.2,
                      ),
                    ),
                    if (preview.isNotEmpty) ...[
                      const SizedBox(height: 1.5),
                      Text(
                        preview,
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: theme.textTheme.labelSmall?.copyWith(
                          color: scheme.onSurfaceVariant,
                          fontSize: 11.2,
                          height: 1.25,
                        ),
                      ),
                    ],
                  ],
                ),
              ),
              if (selected) ...[
                const SizedBox(width: 8),
                Icon(Icons.check_circle_rounded, size: 18, color: scheme.primary),
              ],
            ],
          ),
        ),
      ),
    );
  }
}
