import 'dart:math' as math;

import 'package:flutter/material.dart';
import 'package:flutter/scheduler.dart';
import 'package:flutter/services.dart';

import '../theme.dart';
import '../widgets/motion.dart';

/// One compact action row rendered inside [showAnchoredPopoverMenu].
class CompactPopoverAction<T> {
  const CompactPopoverAction({
    required this.value,
    required this.icon,
    required this.label,
    this.key,
    this.destructive = false,
    this.dividerBefore = false,
  });

  final T value;
  final IconData icon;
  final String label;
  final Key? key;
  final bool destructive;
  final bool dividerBefore;
}

/// Computes the global bounding rect of [context]'s render box for anchoring.
Rect anchorRectOf(BuildContext context) {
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

/// Displays a compact, anchored floating context menu positioned right next to
/// [anchorRect] and clamped strictly within the viewport safe area. When
/// [anchorContext] is supplied, tracks anchor movement as the software keyboard
/// dismisses.
Future<T?> showAnchoredPopoverMenu<T>(
  BuildContext context, {
  required Rect anchorRect,
  BuildContext? anchorContext,
  required List<CompactPopoverAction<T>> actions,
  Key? menuKey,
  double? preferredWidth,
  bool alignRight = false,
}) async {
  if (actions.isEmpty) return null;
  FocusManager.instance.primaryFocus?.unfocus();
  final theme = Theme.of(context);
  final dark = theme.brightness == Brightness.dark;
  final disableAnim = MewMotion.reduceMotion(context);
  final media = MediaQuery.of(context);
  final safeInsets = _safeInsetsFor(media);
  const gap = 6.0;
  final spaceAbove = math.max(0.0, anchorRect.top - safeInsets.top - gap);
  final spaceBelow = math.max(0.0, media.size.height - safeInsets.bottom - anchorRect.bottom - gap);
  final estimatedHeight = actions.length * 42.0 + 24.0;
  final openUpward = spaceBelow < estimatedHeight && spaceAbove > spaceBelow;

  return showGeneralDialog<T>(
    context: context,
    barrierDismissible: true,
    barrierLabel: MaterialLocalizations.of(context).modalBarrierDismissLabel,
    barrierColor: Colors.black.withValues(alpha: dark ? 0.26 : 0.08),
    transitionDuration: disableAnim ? Duration.zero : MewMotion.fast,
    pageBuilder: (dialogContext, _, _) => _AnchoredPopoverScaffold<T>(
      anchorRect: anchorRect,
      anchorContext: anchorContext,
      actions: actions,
      menuKey: menuKey,
      preferredWidth: preferredWidth,
      alignRight: alignRight,
    ),
    transitionBuilder: (dialogContext, animation, _, child) {
      if (disableAnim) return child;
      final progress = animation.drive(CurveTween(curve: MewMotion.decelerate));
      return FadeTransition(
        opacity: progress,
        child: ScaleTransition(
          alignment: Alignment(alignRight ? 0.65 : -0.45, openUpward ? 0.6 : -0.6),
          scale: progress.drive(Tween<double>(begin: 0.92, end: 1.0)),
          child: child,
        ),
      );
    },
  );
}

class _AnchoredPopoverScaffold<T> extends StatefulWidget {
  const _AnchoredPopoverScaffold({
    required this.anchorRect,
    required this.anchorContext,
    required this.actions,
    this.menuKey,
    this.preferredWidth,
    required this.alignRight,
  });

  final Rect anchorRect;
  final BuildContext? anchorContext;
  final List<CompactPopoverAction<T>> actions;
  final Key? menuKey;
  final double? preferredWidth;
  final bool alignRight;

  @override
  State<_AnchoredPopoverScaffold<T>> createState() => _AnchoredPopoverScaffoldState<T>();
}

class _AnchoredPopoverScaffoldState<T> extends State<_AnchoredPopoverScaffold<T>>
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
    const gap = 6.0;
    final spaceAbove = math.max(0.0, effectiveAnchor.top - safeInsets.top - gap);
    final spaceBelow = math.max(0.0, media.size.height - safeInsets.bottom - effectiveAnchor.bottom - gap);
    final estimatedHeight = widget.actions.length * 42.0 + 24.0;
    final openUpward = spaceBelow < estimatedHeight && spaceAbove > spaceBelow;
    final availableVerticalSpace = openUpward ? spaceAbove : spaceBelow;
    final maxWidth = math.max(176.0, media.size.width - safeInsets.horizontal);
    final width = (widget.preferredWidth ?? (96 + media.textScaler.scale(112))).clamp(176.0, maxWidth);

    return Material(
      type: MaterialType.transparency,
      child: CustomSingleChildLayout(
        delegate: _AnchoredPopoverLayoutDelegate(
          anchorRect: effectiveAnchor,
          safeInsets: safeInsets,
          openUpward: openUpward,
          maxPopoverHeight: availableVerticalSpace,
          alignRight: widget.alignRight,
        ),
        child: _CompactPopoverCard<T>(key: widget.menuKey, width: width, actions: widget.actions),
      ),
    );
  }
}

class _AnchoredPopoverLayoutDelegate extends SingleChildLayoutDelegate {
  const _AnchoredPopoverLayoutDelegate({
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

  static const _gap = 6.0;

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
    final preferredX = alignRight ? anchorRect.right - childSize.width : anchorRect.left + 12;
    final x = preferredX.clamp(minX, maxX);

    final minY = safeInsets.top;
    final maxY = math.max(minY, size.height - safeInsets.bottom - childSize.height);
    final targetY = openUpward ? anchorRect.top - _gap - childSize.height : anchorRect.bottom + _gap;
    final y = targetY.clamp(minY, maxY);
    return Offset(x, y);
  }

  @override
  bool shouldRelayout(_AnchoredPopoverLayoutDelegate oldDelegate) =>
      oldDelegate.anchorRect != anchorRect ||
      oldDelegate.safeInsets != safeInsets ||
      oldDelegate.openUpward != openUpward ||
      oldDelegate.maxPopoverHeight != maxPopoverHeight ||
      oldDelegate.alignRight != alignRight;
}

class _CompactPopoverCard<T> extends StatelessWidget {
  const _CompactPopoverCard({super.key, required this.width, required this.actions});

  final double width;
  final List<CompactPopoverAction<T>> actions;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final mew = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    const radius = MewRadius.rMd;

    return Semantics(
      namesRoute: true,
      label: MaterialLocalizations.of(context).popupMenuLabel,
      child: Container(
        width: width,
        decoration: BoxDecoration(borderRadius: radius, boxShadow: MewShadows.popover(context)),
        child: Material(
          color: mew.elevatedSurface,
          shape: RoundedRectangleBorder(
            borderRadius: radius,
            side: BorderSide(color: mew.cardBorder.withValues(alpha: dark ? 0.92 : 0.95), width: 0.9),
          ),
          clipBehavior: Clip.antiAlias,
          child: SingleChildScrollView(
            padding: const EdgeInsets.all(6),
            child: Column(
              mainAxisSize: MainAxisSize.min,
              children: [
                for (final action in actions) ...[
                  if (action.dividerBefore)
                    Divider(height: 9, indent: 10, endIndent: 10, color: mew.cardBorder.withValues(alpha: 0.8)),
                  _PopoverRow<T>(action: action),
                ],
              ],
            ),
          ),
        ),
      ),
    );
  }
}

class _PopoverRow<T> extends StatelessWidget {
  const _PopoverRow({required this.action});

  final CompactPopoverAction<T> action;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final accent = action.destructive ? scheme.error : scheme.primary;
    final textColor = action.destructive ? scheme.error : scheme.onSurface;
    return InkWell(
      key: action.key,
      borderRadius: MewRadius.rSm,
      onTap: () {
        HapticFeedback.selectionClick();
        Navigator.of(context).pop(action.value);
      },
      child: ConstrainedBox(
        constraints: const BoxConstraints(minHeight: 40),
        child: Padding(
          padding: const EdgeInsets.symmetric(horizontal: 9, vertical: 6),
          child: Row(
            children: [
              Container(
                width: 28,
                height: 28,
                decoration: BoxDecoration(color: accent.withValues(alpha: 0.11), shape: BoxShape.circle),
                child: Icon(action.icon, size: 16, color: accent),
              ),
              const SizedBox(width: 10),
              Expanded(
                child: Text(
                  action.label,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: theme.textTheme.bodyMedium?.copyWith(
                    fontSize: 13.5,
                    fontWeight: FontWeight.w500,
                    color: textColor,
                    height: 1.25,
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
