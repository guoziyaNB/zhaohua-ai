import 'dart:async';
import 'dart:math' as math;

import 'package:flutter/material.dart';
import 'package:flutter/scheduler.dart';
import 'package:flutter/services.dart';

import '../theme.dart';
import 'common.dart';
import 'motion.dart';

/// Computes the global bounding rect of [context]'s render box for anchoring.
Rect _mewAnchorRectOf(BuildContext context) {
  final render = context.findRenderObject();
  if (render is RenderBox && render.hasSize && render.attached) {
    return render.localToGlobal(Offset.zero) & render.size;
  }
  final size = MediaQuery.sizeOf(context);
  return Rect.fromCenter(center: Offset(size.width / 2, size.height / 2), width: 48, height: 48);
}

bool _rectMovedMoreThan(Rect a, Rect b, double threshold) =>
    (a.left - b.left).abs() > threshold ||
    (a.top - b.top).abs() > threshold ||
    (a.right - b.right).abs() > threshold ||
    (a.bottom - b.bottom).abs() > threshold;

EdgeInsets _safeInsetsFor(MediaQueryData media) => EdgeInsets.fromLTRB(
  media.padding.left + 10,
  media.padding.top + 10,
  media.padding.right + 10,
  math.max(media.padding.bottom, media.viewInsets.bottom) + 10,
);

double _estimateMewDropdownHeight<T>({
  required List<MewDropdownOption<T>> options,
  required String? title,
  required Widget? footer,
}) {
  final hasHeader = title != null && title.trim().isNotEmpty;
  final hasSubtitles = options.any((o) => o.subtitle != null && o.subtitle!.trim().isNotEmpty);
  final dividerCount = options.where((o) => o.dividerBefore).length;
  return (hasHeader ? 42.0 : 0.0) +
      options.length * (hasSubtitles ? 54.0 : 44.0) +
      dividerCount * 10.0 +
      (footer != null ? 50.0 : 0.0) +
      16.0;
}

/// Option model rendered inside [showMewDropdownPopover], [MewDropdownButton],
/// [MewDropdownField], and [MewPopupMenuButton].
class MewDropdownOption<T> {
  const MewDropdownOption({
    required this.value,
    required this.label,
    this.subtitle,
    this.icon,
    this.badge,
    this.accentColor,
    this.destructive = false,
    this.dividerBefore = false,
    this.key,
  });

  final T value;
  final String label;
  final String? subtitle;
  final IconData? icon;
  final String? badge;
  final Color? accentColor;
  final bool destructive;
  final bool dividerBefore;
  final Key? key;
}

/// Shows an anchored floating popover matching MewHub's elevated popover visual
/// language. Automatically flips upward near the bottom edge, clamps within the
/// viewport safe area, unfocuses any active text field, tracks anchor movement
/// as the software keyboard dismisses when [anchorContext] or [anchorLink] is
/// supplied, and honors reduce motion.
Future<T?> showMewDropdownPopover<T>(
  BuildContext context, {
  required Rect anchorRect,
  BuildContext? anchorContext,
  LayerLink? anchorLink,
  required List<MewDropdownOption<T>> options,
  T? selectedValue,
  String? title,
  double? preferredWidth,
  double maxHeight = 360,
  bool alignRight = false,
  Widget? footer,
  Key? menuKey,
}) {
  if (options.isEmpty) return Future<T?>.value(null);
  FocusManager.instance.primaryFocus?.unfocus();
  final theme = Theme.of(context);
  final dark = theme.brightness == Brightness.dark;
  final disableAnim = MewMotion.reduceMotion(context);
  final media = MediaQuery.of(context);
  final safeInsets = _safeInsetsFor(media);
  const gap = 8.0;

  final spaceAbove = math.max(0.0, anchorRect.top - safeInsets.top - gap);
  final spaceBelow = math.max(0.0, media.size.height - safeInsets.bottom - anchorRect.bottom - gap);
  final targetHeight = math.min(maxHeight, _estimateMewDropdownHeight(options: options, title: title, footer: footer));
  final openUpward = spaceBelow < targetHeight && spaceAbove > spaceBelow;
  final useCompositor = anchorLink != null && anchorLink.leaderSize != null;

  return showGeneralDialog<T>(
    context: context,
    barrierDismissible: true,
    barrierLabel: MaterialLocalizations.of(context).modalBarrierDismissLabel,
    barrierColor: Colors.black.withValues(alpha: dark ? 0.30 : 0.10),
    transitionDuration: disableAnim ? Duration.zero : MewMotion.fast,
    pageBuilder: (dialogContext, animation, _) => _MewDropdownScaffold<T>(
      anchorRect: anchorRect,
      anchorContext: anchorContext,
      anchorLink: anchorLink,
      useCompositor: useCompositor,
      animation: animation,
      disableAnim: disableAnim,
      maxHeight: maxHeight,
      options: options,
      selectedValue: selectedValue,
      title: title,
      preferredWidth: preferredWidth,
      alignRight: alignRight,
      footer: footer,
      menuKey: menuKey,
    ),
    transitionBuilder: (dialogContext, animation, _, child) {
      // Keep compositor follower outside route transforms so LayerLink coordinates stay exact.
      if (disableAnim || useCompositor) return child;
      final progress = animation.drive(CurveTween(curve: MewMotion.decelerate));
      final slideStart = openUpward ? 6.0 : -6.0;
      return FadeTransition(
        opacity: progress,
        child: AnimatedBuilder(
          animation: progress,
          builder: (context, inner) => Transform.translate(
            offset: Offset(0, (1.0 - progress.value) * slideStart),
            child: Transform.scale(
              alignment: Alignment(alignRight ? 0.72 : -0.72, openUpward ? 1.0 : -1.0),
              scale: 0.93 + 0.07 * progress.value,
              child: inner,
            ),
          ),
          child: child,
        ),
      );
    },
  );
}

class _MewDropdownScaffold<T> extends StatefulWidget {
  const _MewDropdownScaffold({
    required this.anchorRect,
    required this.anchorContext,
    required this.anchorLink,
    required this.useCompositor,
    required this.animation,
    required this.disableAnim,
    required this.maxHeight,
    required this.options,
    required this.selectedValue,
    required this.title,
    required this.preferredWidth,
    required this.alignRight,
    required this.footer,
    required this.menuKey,
  });

  final Rect anchorRect;
  final BuildContext? anchorContext;
  final LayerLink? anchorLink;
  final bool useCompositor;
  final Animation<double> animation;
  final bool disableAnim;
  final double maxHeight;
  final List<MewDropdownOption<T>> options;
  final T? selectedValue;
  final String? title;
  final double? preferredWidth;
  final bool alignRight;
  final Widget? footer;
  final Key? menuKey;

  @override
  State<_MewDropdownScaffold<T>> createState() => _MewDropdownScaffoldState<T>();
}

class _MewDropdownScaffoldState<T> extends State<_MewDropdownScaffold<T>>
    with WidgetsBindingObserver, SingleTickerProviderStateMixin {
  static const int _maxStableFrames = 8;
  static const Duration _maxSettleDuration = Duration(milliseconds: 750);
  static const double _moveEpsilon = 0.25;

  Rect? _liveAnchorRect;
  double _initialViewInsetsBottom = 0;
  double _initialViewportHeight = 0;
  double _lastViewInsetsBottom = 0;
  bool _capturedInitialMetrics = false;
  bool _postFrameScheduled = false;
  Ticker? _settleTicker;
  int _stableFrameCount = 0;
  Duration _burstStartElapsed = Duration.zero;
  bool _resetBurstStart = false;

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
      if (_initialViewInsetsBottom > 0 || widget.anchorContext != null) {
        _schedulePostFrameMeasure();
        _startSettleBurst();
      }
    } else if (media.viewInsets.bottom != _lastViewInsetsBottom) {
      _lastViewInsetsBottom = media.viewInsets.bottom;
      _schedulePostFrameMeasure();
      _startSettleBurst();
    }
  }

  @override
  void didChangeMetrics() {
    super.didChangeMetrics();
    _schedulePostFrameMeasure();
    _startSettleBurst();
  }

  @override
  void dispose() {
    _settleTicker?.dispose();
    _settleTicker = null;
    WidgetsBinding.instance.removeObserver(this);
    super.dispose();
  }

  void _startSettleBurst() {
    if (!mounted) return;
    _stableFrameCount = 0;
    _resetBurstStart = true;
    final ticker = _settleTicker ??= createTicker(_onSettleTick);
    if (!ticker.isActive) {
      ticker.start();
    }
  }

  void _stopSettleTicker() {
    final ticker = _settleTicker;
    if (ticker != null && ticker.isActive) {
      ticker.stop();
    }
  }

  void _onSettleTick(Duration elapsed) {
    if (!mounted) {
      _stopSettleTicker();
      return;
    }
    if (_resetBurstStart) {
      _resetBurstStart = false;
      _burstStartElapsed = elapsed;
    }
    final burstElapsed = elapsed - _burstStartElapsed;
    final currentInsetsBottom = MediaQuery.of(context).viewInsets.bottom;
    final measured = widget.anchorContext != null ? _measureAnchorContext() : null;
    final currentAnchor = _liveAnchorRect ?? widget.anchorRect;
    final anchorMoved = measured != null && _rectMovedMoreThan(measured, currentAnchor, _moveEpsilon);
    final insetsMoved = (currentInsetsBottom - _lastViewInsetsBottom).abs() > _moveEpsilon;
    if (anchorMoved || insetsMoved) {
      _stableFrameCount = 0;
      setState(() {
        if (measured != null) _liveAnchorRect = measured;
        _lastViewInsetsBottom = currentInsetsBottom;
      });
    } else {
      _stableFrameCount++;
    }
    if (_stableFrameCount >= _maxStableFrames || burstElapsed >= _maxSettleDuration) {
      _stopSettleTicker();
    }
  }

  Rect? _measureAnchorContext() {
    final anchorContext = widget.anchorContext;
    if (anchorContext == null || !anchorContext.mounted) return null;
    final render = anchorContext.findRenderObject();
    if (render is RenderBox && render.hasSize && render.attached) {
      return _mewAnchorRectOf(anchorContext);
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
      final anchorChanged =
          measured != null && _rectMovedMoreThan(measured, _liveAnchorRect ?? widget.anchorRect, _moveEpsilon);
      final insetsChanged = (currentInsetsBottom - _lastViewInsetsBottom).abs() > _moveEpsilon;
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
    final targetHeight = math.min(
      widget.maxHeight,
      _estimateMewDropdownHeight(options: widget.options, title: widget.title, footer: widget.footer),
    );
    final openUpward = spaceBelow < targetHeight && spaceAbove > spaceBelow;
    final availableVerticalSpace = openUpward ? spaceAbove : spaceBelow;

    final safeWidth = math.max(0.0, media.size.width - safeInsets.horizontal);
    final minWidth = math.min(184.0, safeWidth);
    final hasRichContent = widget.options.any(
      (o) => (o.subtitle != null && o.subtitle!.trim().isNotEmpty) || (o.badge != null && o.badge!.trim().isNotEmpty),
    );
    final naturalDefault = math.max(effectiveAnchor.width, hasRichContent ? 244.0 : 212.0);
    final rawWidth = widget.preferredWidth ?? math.min(naturalDefault, 320.0);
    final width = rawWidth.clamp(minWidth, safeWidth);
    final clampedMaxHeight = math.max(0.0, math.min(widget.maxHeight, availableVerticalSpace));

    final card = _MewDropdownCard<T>(
      key: widget.menuKey,
      width: width,
      maxHeight: clampedMaxHeight,
      options: widget.options,
      selectedValue: widget.selectedValue,
      title: widget.title,
      footer: widget.footer,
    );

    if (widget.useCompositor && widget.anchorLink != null) {
      final minX = safeInsets.left;
      final maxX = math.max(minX, media.size.width - safeInsets.right - width);
      final preferredX = widget.alignRight ? effectiveAnchor.right - width : effectiveAnchor.left;
      final clampedX = preferredX.clamp(minX, maxX);
      final clampedHorizontalOffset = clampedX - effectiveAnchor.left;

      Widget animatedCard = card;
      if (!widget.disableAnim) {
        final progress = widget.animation.drive(CurveTween(curve: MewMotion.decelerate));
        final slideStart = openUpward ? 6.0 : -6.0;
        animatedCard = FadeTransition(
          opacity: progress,
          child: AnimatedBuilder(
            animation: progress,
            builder: (context, inner) => Transform.translate(
              offset: Offset(0, (1.0 - progress.value) * slideStart),
              child: Transform.scale(
                alignment: Alignment(widget.alignRight ? 0.72 : -0.72, openUpward ? 1.0 : -1.0),
                scale: 0.93 + 0.07 * progress.value,
                child: inner,
              ),
            ),
            child: card,
          ),
        );
      }

      return Material(
        type: MaterialType.transparency,
        child: Stack(
          children: [
            Positioned.fill(
              child: Align(
                alignment: Alignment.topLeft,
                child: CompositedTransformFollower(
                  link: widget.anchorLink!,
                  showWhenUnlinked: false,
                  targetAnchor: openUpward ? Alignment.topLeft : Alignment.bottomLeft,
                  followerAnchor: openUpward ? Alignment.bottomLeft : Alignment.topLeft,
                  offset: Offset(clampedHorizontalOffset, openUpward ? -gap : gap),
                  child: animatedCard,
                ),
              ),
            ),
          ],
        ),
      );
    }

    return Material(
      type: MaterialType.transparency,
      child: CustomSingleChildLayout(
        delegate: _MewDropdownLayoutDelegate(
          anchorRect: effectiveAnchor,
          safeInsets: safeInsets,
          openUpward: openUpward,
          maxPopoverHeight: clampedMaxHeight,
          alignRight: widget.alignRight,
        ),
        child: card,
      ),
    );
  }
}

class _MewDropdownLayoutDelegate extends SingleChildLayoutDelegate {
  const _MewDropdownLayoutDelegate({
    required this.anchorRect,
    required this.safeInsets,
    required this.openUpward,
    required this.maxPopoverHeight,
    required this.alignRight,
  });

  final Rect anchorRect;
  final EdgeInsets safeInsets;
  final bool openUpward;
  final double maxPopoverHeight;
  final bool alignRight;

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
    final preferredX = alignRight ? anchorRect.right - childSize.width : anchorRect.left;
    final x = preferredX.clamp(minX, maxX);

    final minY = safeInsets.top;
    final maxY = math.max(minY, size.height - safeInsets.bottom - childSize.height);
    final targetY = openUpward ? anchorRect.top - _gap - childSize.height : anchorRect.bottom + _gap;
    final y = targetY.clamp(minY, maxY);
    return Offset(x, y);
  }

  @override
  bool shouldRelayout(_MewDropdownLayoutDelegate oldDelegate) =>
      oldDelegate.anchorRect != anchorRect ||
      oldDelegate.safeInsets != safeInsets ||
      oldDelegate.openUpward != openUpward ||
      oldDelegate.maxPopoverHeight != maxPopoverHeight ||
      oldDelegate.alignRight != alignRight;
}

class _MewDropdownCard<T> extends StatelessWidget {
  const _MewDropdownCard({
    super.key,
    required this.width,
    required this.maxHeight,
    required this.options,
    required this.selectedValue,
    required this.title,
    required this.footer,
  });

  final double width;
  final double maxHeight;
  final List<MewDropdownOption<T>> options;
  final T? selectedValue;
  final String? title;
  final Widget? footer;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    const radius = MewRadius.rMd;
    final hasHeader = title != null && title!.trim().isNotEmpty;

    return Semantics(
      namesRoute: true,
      label: hasHeader ? title : MaterialLocalizations.of(context).popupMenuLabel,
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
              if (hasHeader) ...[
                Padding(
                  padding: const EdgeInsets.fromLTRB(14, 11, 14, 9),
                  child: Text(
                    title!,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: theme.textTheme.labelLarge?.copyWith(
                      color: scheme.onSurface,
                      fontWeight: FontWeight.w700,
                      letterSpacing: -0.1,
                    ),
                  ),
                ),
                Divider(height: 1, thickness: 0.7, color: mew.cardBorder.withValues(alpha: 0.85)),
              ],
              Flexible(
                child: SingleChildScrollView(
                  padding: const EdgeInsets.all(6),
                  child: Column(
                    mainAxisSize: MainAxisSize.min,
                    crossAxisAlignment: CrossAxisAlignment.stretch,
                    children: [
                      for (var i = 0; i < options.length; i++) ...[
                        if (options[i].dividerBefore)
                          Padding(
                            padding: const EdgeInsets.symmetric(vertical: 4),
                            child: Divider(
                              height: 1,
                              indent: 10,
                              endIndent: 10,
                              thickness: 0.7,
                              color: mew.cardBorder.withValues(alpha: 0.82),
                            ),
                          )
                        else if (i > 0)
                          const SizedBox(height: 2),
                        _MewDropdownRow<T>(
                          option: options[i],
                          selected: selectedValue != null && options[i].value == selectedValue,
                        ),
                      ],
                    ],
                  ),
                ),
              ),
              if (footer != null) ...[
                Divider(height: 1, thickness: 0.7, color: mew.cardBorder.withValues(alpha: 0.85)),
                footer!,
              ],
            ],
          ),
        ),
      ),
    );
  }
}

class _MewDropdownRow<T> extends StatelessWidget {
  const _MewDropdownRow({required this.option, required this.selected});

  final MewDropdownOption<T> option;
  final bool selected;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    final accent = option.destructive ? scheme.error : (option.accentColor ?? scheme.primary);
    final titleColor = option.destructive
        ? scheme.error
        : (selected ? scheme.onSurface : scheme.onSurface.withValues(alpha: 0.92));
    final subtitle = option.subtitle?.trim() ?? '';
    final badge = option.badge?.trim() ?? '';

    return Semantics(
      button: true,
      selected: selected,
      child: Material(
        color: selected ? mew.accentSoft.withValues(alpha: dark ? 0.92 : 0.98) : Colors.transparent,
        shape: RoundedRectangleBorder(
          borderRadius: MewRadius.rSm,
          side: selected
              ? BorderSide(color: accent.withValues(alpha: dark ? 0.42 : 0.30), width: 0.9)
              : BorderSide.none,
        ),
        clipBehavior: Clip.antiAlias,
        child: InkWell(
          key: option.key,
          borderRadius: MewRadius.rSm,
          onTap: () {
            unawaited(HapticFeedback.selectionClick());
            Navigator.of(context).pop(option.value);
          },
          child: ConstrainedBox(
            constraints: const BoxConstraints(minHeight: 42),
            child: Padding(
              padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 7),
              child: Row(
                children: [
                  if (option.icon != null) ...[
                    Container(
                      width: 28,
                      height: 28,
                      decoration: BoxDecoration(
                        color: accent.withValues(alpha: option.destructive ? 0.13 : (selected ? 0.16 : 0.10)),
                        shape: BoxShape.circle,
                        border: selected
                            ? Border.all(color: accent.withValues(alpha: dark ? 0.38 : 0.25), width: 0.75)
                            : null,
                      ),
                      child: Icon(option.icon, size: 15.5, color: accent),
                    ),
                    const SizedBox(width: 10),
                  ],
                  Expanded(
                    child: Column(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      mainAxisSize: MainAxisSize.min,
                      children: [
                        Row(
                          children: [
                            Flexible(
                              child: Text(
                                option.label,
                                maxLines: 1,
                                overflow: TextOverflow.ellipsis,
                                style: theme.textTheme.bodyMedium?.copyWith(
                                  fontSize: 13.5,
                                  fontWeight: selected ? FontWeight.w700 : FontWeight.w500,
                                  color: titleColor,
                                  height: 1.25,
                                ),
                              ),
                            ),
                            if (badge.isNotEmpty) ...[
                              const SizedBox(width: 6),
                              MewPillBadge(label: badge, color: accent, compact: true),
                            ],
                          ],
                        ),
                        if (subtitle.isNotEmpty) ...[
                          const SizedBox(height: 1.5),
                          Text(
                            subtitle,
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
                    Icon(Icons.check_circle_rounded, size: 18, color: accent),
                  ],
                ],
              ),
            ),
          ),
        ),
      ),
    );
  }
}

class _ChevronPill extends StatelessWidget {
  const _ChevronPill({required this.open, required this.accent, required this.compact});

  final bool open;
  final Color accent;
  final bool compact;

  @override
  Widget build(BuildContext context) {
    final dark = Theme.of(context).brightness == Brightness.dark;
    final size = compact ? 20.0 : 22.0;
    return AnimatedContainer(
      duration: MewMotion.duration(context, MewMotion.fast),
      curve: MewMotion.decelerate,
      width: size,
      height: size,
      decoration: BoxDecoration(
        color: accent.withValues(alpha: open ? (dark ? 0.24 : 0.16) : (dark ? 0.14 : 0.09)),
        shape: BoxShape.circle,
      ),
      child: AnimatedRotation(
        turns: open ? 0.5 : 0.0,
        duration: MewMotion.duration(context, MewMotion.fast),
        curve: MewMotion.decelerate,
        child: Icon(Icons.keyboard_arrow_down_rounded, size: compact ? 15 : 16.5, color: accent),
      ),
    );
  }
}

/// Compact luxury capsule dropdown trigger suited for `ListTile.trailing`,
/// headers, toolbars, and inline control rows.
class MewDropdownButton<T> extends StatefulWidget {
  const MewDropdownButton({
    super.key,
    required this.value,
    required this.options,
    required this.onChanged,
    this.compact = false,
    this.leadingIcon,
    this.labelOverride,
    this.tint,
    this.title,
    this.maxPopoverWidth,
    this.enabled = true,
    this.alignRight = true,
    this.footer,
  });

  final T value;
  final List<MewDropdownOption<T>> options;
  final ValueChanged<T>? onChanged;
  final bool compact;
  final IconData? leadingIcon;
  final String? labelOverride;
  final Color? tint;
  final String? title;
  final double? maxPopoverWidth;
  final bool enabled;
  final bool alignRight;
  final Widget? footer;

  @override
  State<MewDropdownButton<T>> createState() => _MewDropdownButtonState<T>();
}

class _MewDropdownButtonState<T> extends State<MewDropdownButton<T>> {
  final LayerLink _triggerLayerLink = LayerLink();
  bool _open = false;
  bool _pressed = false;

  bool get _interactive => widget.enabled && widget.onChanged != null && widget.options.isNotEmpty;

  MewDropdownOption<T>? get _selectedOption {
    for (final option in widget.options) {
      if (option.value == widget.value) return option;
    }
    return null;
  }

  Future<void> _handleTap() async {
    if (!_interactive || _open) return;
    unawaited(HapticFeedback.selectionClick());
    FocusManager.instance.primaryFocus?.unfocus();
    final rect = _mewAnchorRectOf(context);
    setState(() => _open = true);
    T? picked;
    try {
      picked = await showMewDropdownPopover<T>(
        context,
        anchorRect: rect,
        anchorContext: context,
        anchorLink: _triggerLayerLink,
        options: widget.options,
        selectedValue: widget.value,
        title: widget.title,
        preferredWidth: widget.maxPopoverWidth,
        alignRight: widget.alignRight,
        footer: widget.footer,
      );
    } finally {
      if (mounted) setState(() => _open = false);
    }
    if (picked != null && mounted) {
      widget.onChanged?.call(picked);
    }
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    final selected = _selectedOption;
    final accent = widget.tint ?? selected?.accentColor ?? scheme.primary;
    final effectiveAccent = _interactive ? accent : scheme.onSurfaceVariant;
    final icon = widget.leadingIcon ?? selected?.icon;
    final label = widget.labelOverride ?? selected?.label ?? '';
    final maxTriggerWidth = widget.maxPopoverWidth ?? (widget.compact ? 176.0 : 216.0);

    final bg = _open
        ? mew.accentSoft.withValues(alpha: dark ? 0.92 : 0.98)
        : (widget.tint != null
              ? widget.tint!.withValues(alpha: dark ? 0.16 : 0.10)
              : mew.cardSurface.withValues(alpha: dark ? 0.96 : 1.0));
    final borderColor = _open
        ? effectiveAccent.withValues(alpha: dark ? 0.65 : 0.55)
        : mew.cardBorder.withValues(alpha: dark ? 0.92 : 0.95);

    return CompositedTransformTarget(
      link: _triggerLayerLink,
      child: ConstrainedBox(
        constraints: BoxConstraints(maxWidth: maxTriggerWidth),
        child: Opacity(
          opacity: _interactive ? 1.0 : 0.52,
          child: AnimatedScale(
            scale: _pressed ? 0.965 : 1.0,
            duration: MewMotion.duration(context, MewMotion.instant),
            curve: MewMotion.decelerate,
            child: Semantics(
              button: true,
              enabled: _interactive,
              label: widget.title ?? label,
              child: Material(
                color: bg,
                shape: RoundedRectangleBorder(
                  borderRadius: MewRadius.rPill,
                  side: BorderSide(color: borderColor, width: _open ? 1.15 : 0.9),
                ),
                clipBehavior: Clip.antiAlias,
                child: InkWell(
                  borderRadius: MewRadius.rPill,
                  onTap: _interactive ? () => unawaited(_handleTap()) : null,
                  onHighlightChanged: (v) {
                    if (_interactive && _pressed != v) setState(() => _pressed = v);
                  },
                  child: Padding(
                    padding: widget.compact
                        ? const EdgeInsets.fromLTRB(11, 5, 5, 5)
                        : const EdgeInsets.fromLTRB(13, 7, 7, 7),
                    child: Row(
                      mainAxisSize: MainAxisSize.min,
                      children: [
                        if (icon != null) ...[
                          Icon(icon, size: widget.compact ? 14.5 : 16, color: effectiveAccent),
                          const SizedBox(width: 6),
                        ],
                        Flexible(
                          child: Text(
                            label,
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: theme.textTheme.labelLarge?.copyWith(
                              fontSize: widget.compact ? 12.6 : 13.4,
                              fontWeight: FontWeight.w600,
                              color: _interactive ? scheme.onSurface : scheme.onSurfaceVariant,
                              height: 1.2,
                              fontFeatures: const [FontFeature.tabularFigures()],
                            ),
                          ),
                        ),
                        const SizedBox(width: 6),
                        _ChevronPill(open: _open, accent: effectiveAccent, compact: widget.compact),
                      ],
                    ),
                  ),
                ),
              ),
            ),
          ),
        ),
      ),
    );
  }
}

/// Full-width luxury dropdown form field replacing Material
/// `DropdownButtonFormField` and `InputDecorator + DropdownButton`.
class MewDropdownField<T> extends StatefulWidget {
  const MewDropdownField({
    super.key,
    this.labelText,
    this.hintText,
    this.leadingIcon,
    required this.value,
    required this.options,
    required this.onChanged,
    this.title,
    this.enabled = true,
  });

  final String? labelText;
  final String? hintText;
  final IconData? leadingIcon;
  final T value;
  final List<MewDropdownOption<T>> options;
  final ValueChanged<T>? onChanged;
  final String? title;
  final bool enabled;

  @override
  State<MewDropdownField<T>> createState() => _MewDropdownFieldState<T>();
}

class _MewDropdownFieldState<T> extends State<MewDropdownField<T>> {
  bool _open = false;
  bool _pressed = false;

  bool get _interactive => widget.enabled && widget.onChanged != null && widget.options.isNotEmpty;

  MewDropdownOption<T>? get _selectedOption {
    for (final option in widget.options) {
      if (option.value == widget.value) return option;
    }
    return null;
  }

  Future<void> _handleTap() async {
    if (!_interactive || _open) return;
    unawaited(HapticFeedback.selectionClick());
    FocusManager.instance.primaryFocus?.unfocus();
    final rect = _mewAnchorRectOf(context);
    setState(() => _open = true);
    T? picked;
    try {
      picked = await showMewDropdownPopover<T>(
        context,
        anchorRect: rect,
        anchorContext: context,
        options: widget.options,
        selectedValue: widget.value,
        title: widget.title ?? widget.labelText,
        preferredWidth: rect.width,
        alignRight: false,
      );
    } finally {
      if (mounted) setState(() => _open = false);
    }
    if (picked != null && mounted) {
      widget.onChanged?.call(picked);
    }
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final selected = _selectedOption;
    final accent = selected?.accentColor ?? scheme.primary;
    final effectiveAccent = _interactive ? accent : scheme.onSurfaceVariant;
    final icon = widget.leadingIcon ?? selected?.icon;
    final hasLabel = widget.labelText != null && widget.labelText!.trim().isNotEmpty;
    final valueText = selected?.label ?? widget.hintText ?? '';
    final showingPlaceholder = selected == null;

    return Opacity(
      opacity: _interactive ? 1.0 : 0.55,
      child: AnimatedScale(
        scale: _pressed ? 0.985 : 1.0,
        duration: MewMotion.duration(context, MewMotion.instant),
        curve: MewMotion.decelerate,
        child: Semantics(
          button: true,
          enabled: _interactive,
          label: hasLabel ? widget.labelText : valueText,
          child: Material(
            color: scheme.surfaceContainerLow,
            shape: RoundedRectangleBorder(
              borderRadius: MewRadius.rMd,
              side: BorderSide(color: _open ? scheme.primary : mew.cardBorder, width: _open ? 1.5 : 0.9),
            ),
            clipBehavior: Clip.antiAlias,
            child: InkWell(
              borderRadius: MewRadius.rMd,
              onTap: _interactive ? () => unawaited(_handleTap()) : null,
              onHighlightChanged: (v) {
                if (_interactive && _pressed != v) setState(() => _pressed = v);
              },
              child: Padding(
                padding: EdgeInsets.fromLTRB(14, hasLabel ? 9 : 13, 12, hasLabel ? 10 : 13),
                child: Row(
                  children: [
                    if (icon != null) ...[
                      Container(
                        width: 30,
                        height: 30,
                        decoration: BoxDecoration(
                          color: effectiveAccent.withValues(alpha: 0.10),
                          shape: BoxShape.circle,
                        ),
                        child: Icon(icon, size: 16.5, color: effectiveAccent),
                      ),
                      const SizedBox(width: 10),
                    ],
                    Expanded(
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        mainAxisSize: MainAxisSize.min,
                        children: [
                          if (hasLabel) ...[
                            Text(
                              widget.labelText!,
                              maxLines: 1,
                              overflow: TextOverflow.ellipsis,
                              style: theme.textTheme.labelSmall?.copyWith(
                                color: _open ? scheme.primary : scheme.onSurfaceVariant,
                                fontSize: 11.0,
                                fontWeight: FontWeight.w600,
                                height: 1.15,
                              ),
                            ),
                            const SizedBox(height: 2),
                          ],
                          Text(
                            valueText,
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: theme.textTheme.bodyMedium?.copyWith(
                              fontSize: 14.2,
                              fontWeight: showingPlaceholder ? FontWeight.w400 : FontWeight.w600,
                              color: showingPlaceholder ? scheme.onSurfaceVariant : scheme.onSurface,
                              height: 1.25,
                            ),
                          ),
                        ],
                      ),
                    ),
                    const SizedBox(width: 8),
                    _ChevronPill(open: _open, accent: effectiveAccent, compact: false),
                  ],
                ),
              ),
            ),
          ),
        ),
      ),
    );
  }
}

/// Anchored popover menu button replacing Material `PopupMenuButton<T>`.
class MewPopupMenuButton<T> extends StatefulWidget {
  const MewPopupMenuButton({
    super.key,
    this.icon,
    this.child,
    this.tooltip,
    required this.options,
    required this.onSelected,
    this.alignRight = true,
    this.title,
    this.selectedValue,
  });

  final Widget? icon;
  final Widget? child;
  final String? tooltip;
  final List<MewDropdownOption<T>> options;
  final ValueChanged<T> onSelected;
  final bool alignRight;
  final String? title;
  final T? selectedValue;

  @override
  State<MewPopupMenuButton<T>> createState() => _MewPopupMenuButtonState<T>();
}

class _MewPopupMenuButtonState<T> extends State<MewPopupMenuButton<T>> {
  bool _open = false;
  bool _pressed = false;

  Future<void> _handleTap() async {
    if (_open || widget.options.isEmpty) return;
    unawaited(HapticFeedback.selectionClick());
    FocusManager.instance.primaryFocus?.unfocus();
    final rect = _mewAnchorRectOf(context);
    setState(() => _open = true);
    T? picked;
    try {
      picked = await showMewDropdownPopover<T>(
        context,
        anchorRect: rect,
        anchorContext: context,
        options: widget.options,
        selectedValue: widget.selectedValue,
        title: widget.title,
        alignRight: widget.alignRight,
      );
    } finally {
      if (mounted) setState(() => _open = false);
    }
    if (picked != null && mounted) {
      widget.onSelected(picked);
    }
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final mew = MewThemeColors.of(context);
    final Widget inner = widget.child != null
        ? Material(
            color: Colors.transparent,
            borderRadius: MewRadius.rSm,
            clipBehavior: Clip.antiAlias,
            child: InkWell(
              borderRadius: MewRadius.rSm,
              onTap: () => unawaited(_handleTap()),
              onHighlightChanged: (v) {
                if (_pressed != v) setState(() => _pressed = v);
              },
              child: widget.child,
            ),
          )
        : Material(
            color: _open ? mew.accentSoft : Colors.transparent,
            shape: const CircleBorder(),
            clipBehavior: Clip.antiAlias,
            child: InkWell(
              customBorder: const CircleBorder(),
              onTap: () => unawaited(_handleTap()),
              onHighlightChanged: (v) {
                if (_pressed != v) setState(() => _pressed = v);
              },
              child: ConstrainedBox(
                constraints: const BoxConstraints(minWidth: 40, minHeight: 40),
                child: IconTheme.merge(
                  data: IconThemeData(color: _open ? scheme.primary : scheme.onSurfaceVariant, size: 22),
                  child: Center(
                    widthFactor: 1,
                    heightFactor: 1,
                    child: widget.icon ?? const Icon(Icons.more_vert_rounded),
                  ),
                ),
              ),
            ),
          );

    final scaled = AnimatedScale(
      scale: _pressed ? 0.92 : 1.0,
      duration: MewMotion.duration(context, MewMotion.instant),
      curve: MewMotion.decelerate,
      child: inner,
    );

    if (widget.tooltip != null && widget.tooltip!.isNotEmpty) {
      return Tooltip(message: widget.tooltip!, child: scaled);
    }
    return scaled;
  }
}
