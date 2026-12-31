import 'dart:async';
import 'dart:math' as math;

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../../core/i18n.dart';
import '../../work/work.dart';
import '../chat/compact_popover.dart';
import '../theme.dart';
import '../widgets/common.dart';
import '../widgets/motion.dart';
import 'work_ssh_deploy_sheet.dart';

/// Shared connection status dot color for a remote Work cloud computer.
Color workNodeStatusColor(BuildContext context, WorkConnectionState state) {
  final scheme = Theme.of(context).colorScheme;
  final mew = MewThemeColors.of(context);
  return switch (state) {
    WorkConnectionState.connected => mew.success,
    WorkConnectionState.degradedSse ||
    WorkConnectionState.connecting ||
    WorkConnectionState.handshaking ||
    WorkConnectionState.syncing ||
    WorkConnectionState.reconnecting => mew.warning,
    WorkConnectionState.error => scheme.error,
    WorkConnectionState.disconnected => scheme.outline,
  };
}

/// Shared concise status label (with optional round-trip latency) for a node.
String workNodeStatusLabel(WorkConnectionState state, int? latencyMs) => switch (state) {
  WorkConnectionState.connected =>
    latencyMs != null ? t('在线 · ${latencyMs}ms', 'Online · ${latencyMs}ms') : t('在线', 'Online'),
  WorkConnectionState.degradedSse =>
    latencyMs != null ? t('SSE 降级 · ${latencyMs}ms', 'SSE · ${latencyMs}ms') : t('SSE 降级通道', 'SSE fallback'),
  WorkConnectionState.connecting ||
  WorkConnectionState.handshaking ||
  WorkConnectionState.syncing ||
  WorkConnectionState.reconnecting => t('连接中…', 'Connecting…'),
  WorkConnectionState.error => t('连接异常', 'Connection error'),
  WorkConnectionState.disconnected => t('已断开', 'Offline'),
};

sealed class _NodePopoverResult {
  const _NodePopoverResult();
}

final class _NodeSelected extends _NodePopoverResult {
  const _NodeSelected(this.nodeId);
  final String nodeId;
}

final class _DeployNodeRequested extends _NodePopoverResult {
  const _DeployNodeRequested();
}

final class _AddNodeRequested extends _NodePopoverResult {
  const _AddNodeRequested();
}

final class _ManageNodesRequested extends _NodePopoverResult {
  const _ManageNodesRequested();
}

/// Shows an anchored floating popover for 1-tap switching across paired cloud
/// computers, plus quick actions for server deployment, pairing, and node management.
///
/// Mirrors [assistant_popover.dart]'s elevated surface styling, auto-flips
/// upward or downward depending on available space, tracks anchor movement as
/// the software keyboard dismisses when [anchorContext] is supplied, clamps
/// strictly within the viewport safe area, unfocuses active inputs, and
/// respects reduce-motion.
Future<void> showWorkNodeSwitcherPopover(
  BuildContext context, {
  required Rect anchorRect,
  BuildContext? anchorContext,
  required WorkAppState work,
  bool switchToWorkModeOnSelect = false,
}) => _showWorkNodeSwitcherPopoverImpl(
  context,
  anchorRect: anchorRect,
  anchorContext: anchorContext,
  work: work,
  switchToWorkModeOnSelect: switchToWorkModeOnSelect,
);

Future<void> _showWorkNodeSwitcherPopoverImpl(
  BuildContext context, {
  required Rect anchorRect,
  BuildContext? anchorContext,
  required WorkAppState work,
  bool switchToWorkModeOnSelect = false,
  VoidCallback? onBeforeNavigate,
}) async {
  FocusManager.instance.primaryFocus?.unfocus();
  final theme = Theme.of(context);
  final dark = theme.brightness == Brightness.dark;
  final disableAnim = MewMotion.reduceMotion(context);
  final media = MediaQuery.of(context);
  final safeInsets = _safeInsetsFor(media);
  const gap = 8.0;

  final spaceAbove = math.max(0.0, anchorRect.top - safeInsets.top - gap);
  final spaceBelow = math.max(0.0, media.size.height - safeInsets.bottom - anchorRect.bottom - gap);
  final estimatedHeight = 46.0 + math.max(1, work.nodes.length) * 62.0 + 154.0;
  final openUpward = spaceBelow < math.min(430.0, estimatedHeight) && spaceAbove > spaceBelow;

  final result = await showGeneralDialog<_NodePopoverResult>(
    context: context,
    barrierDismissible: true,
    barrierLabel: MaterialLocalizations.of(context).modalBarrierDismissLabel,
    barrierColor: Colors.black.withValues(alpha: dark ? 0.30 : 0.10),
    transitionDuration: disableAnim ? Duration.zero : MewMotion.fast,
    pageBuilder: (dialogContext, _, _) =>
        _WorkNodePopoverScaffold(anchorRect: anchorRect, anchorContext: anchorContext, work: work),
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

  if (!context.mounted || result == null) return;
  switch (result) {
    case _NodeSelected(:final nodeId):
      work.selectNode(nodeId);
      if (switchToWorkModeOnSelect) {
        work.setMode(AppWorkspaceMode.work);
      }
    case _DeployNodeRequested():
      onBeforeNavigate?.call();
      unawaited(Navigator.of(context).pushNamed('/work/deploy'));
    case _AddNodeRequested():
      onBeforeNavigate?.call();
      unawaited(Navigator.of(context).pushNamed('/work/pair'));
    case _ManageNodesRequested():
      onBeforeNavigate?.call();
      unawaited(Navigator.of(context).pushNamed('/work/nodes'));
  }
}

EdgeInsets _safeInsetsFor(MediaQueryData media) => EdgeInsets.fromLTRB(
  media.padding.left + 10,
  media.padding.top + 10,
  media.padding.right + 10,
  math.max(media.padding.bottom, media.viewInsets.bottom) + 10,
);

class _WorkNodePopoverScaffold extends StatefulWidget {
  const _WorkNodePopoverScaffold({required this.anchorRect, required this.anchorContext, required this.work});

  final Rect anchorRect;
  final BuildContext? anchorContext;
  final WorkAppState work;

  @override
  State<_WorkNodePopoverScaffold> createState() => _WorkNodePopoverScaffoldState();
}

class _WorkNodePopoverScaffoldState extends State<_WorkNodePopoverScaffold> with WidgetsBindingObserver {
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
    final estimatedHeight = 46.0 + math.max(1, widget.work.nodes.length) * 62.0 + 154.0;
    final openUpward = spaceBelow < math.min(430.0, estimatedHeight) && spaceAbove > spaceBelow;
    final availableVerticalSpace = openUpward ? spaceAbove : spaceBelow;

    final safeWidth = math.max(0.0, media.size.width - safeInsets.horizontal);
    final minWidth = math.min(264.0, safeWidth);
    final maxWidth = math.min(320.0, safeWidth);
    final width = effectiveAnchor.width.clamp(minWidth, maxWidth);
    final maxHeight = math.max(0.0, math.min(440.0, availableVerticalSpace));

    return Material(
      type: MaterialType.transparency,
      child: CustomSingleChildLayout(
        delegate: _WorkNodePopoverLayoutDelegate(
          anchorRect: effectiveAnchor,
          safeInsets: safeInsets,
          openUpward: openUpward,
          maxPopoverHeight: maxHeight,
        ),
        child: _WorkNodePopoverCard(
          key: const ValueKey('work-node-switcher-popover'),
          width: width,
          maxHeight: maxHeight,
          work: widget.work,
        ),
      ),
    );
  }
}

class _WorkNodePopoverLayoutDelegate extends SingleChildLayoutDelegate {
  const _WorkNodePopoverLayoutDelegate({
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
    final preferredX = anchorRect.center.dx > size.width * 0.55 ? anchorRect.right - childSize.width : anchorRect.left;
    final x = preferredX.clamp(minX, maxX);

    final minY = safeInsets.top;
    final maxY = math.max(minY, size.height - safeInsets.bottom - childSize.height);
    final targetY = openUpward ? anchorRect.top - _gap - childSize.height : anchorRect.bottom + _gap;
    final y = targetY.clamp(minY, maxY);
    return Offset(x, y);
  }

  @override
  bool shouldRelayout(_WorkNodePopoverLayoutDelegate oldDelegate) =>
      oldDelegate.anchorRect != anchorRect ||
      oldDelegate.safeInsets != safeInsets ||
      oldDelegate.openUpward != openUpward ||
      oldDelegate.maxPopoverHeight != maxPopoverHeight;
}

class _WorkNodePopoverCard extends StatelessWidget {
  const _WorkNodePopoverCard({super.key, required this.width, required this.maxHeight, required this.work});

  final double width;
  final double maxHeight;
  final WorkAppState work;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    const radius = MewRadius.rMd;

    return ListenableBuilder(
      listenable: work,
      builder: (context, _) {
        final nodes = work.nodes;
        final activeId = work.activeNode?.id ?? work.activeNodeId;
        final countBadge = t('${nodes.length} 台', '${nodes.length}');

        return Semantics(
          namesRoute: true,
          label: t('切换云电脑', 'Switch cloud computer'),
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
                            t('切换云电脑', 'Switch cloud computer'),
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
                        MewPillBadge(label: countBadge, compact: true),
                      ],
                    ),
                  ),
                  Divider(height: 1, thickness: 0.7, color: mew.cardBorder.withValues(alpha: 0.85)),
                  if (nodes.isEmpty)
                    Padding(
                      padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 18),
                      child: Text(
                        t('尚未配对云电脑，点击下方按钮部署或添加。', 'No cloud computers paired yet. Add one below.'),
                        style: theme.textTheme.bodySmall?.copyWith(color: scheme.onSurfaceVariant),
                      ),
                    )
                  else
                    Flexible(
                      child: ListView.separated(
                        padding: const EdgeInsets.all(6),
                        shrinkWrap: true,
                        itemCount: nodes.length,
                        separatorBuilder: (_, _) => const SizedBox(height: 2),
                        itemBuilder: (context, index) {
                          final node = nodes[index];
                          final state = work.connectionStateFor(node.id);
                          final latency = work.latencyFor(node.id);
                          return _WorkNodePopoverRow(
                            node: node,
                            connectionState: state,
                            latencyMs: latency,
                            selected: node.id == activeId,
                          );
                        },
                      ),
                    ),
                  Divider(height: 1, thickness: 0.7, color: mew.cardBorder.withValues(alpha: 0.85)),
                  Padding(
                    padding: const EdgeInsets.all(6),
                    child: Column(
                      mainAxisSize: MainAxisSize.min,
                      crossAxisAlignment: CrossAxisAlignment.stretch,
                      children: [
                        _PopoverFooterAction(
                          key: const ValueKey('work-node-popover-deploy'),
                          icon: Icons.rocket_launch_outlined,
                          label: t('部署新服务器', 'Deploy new server'),
                          highlighted: true,
                          onTap: () {
                            unawaited(HapticFeedback.selectionClick());
                            Navigator.of(context).pop(const _DeployNodeRequested());
                          },
                        ),
                        const SizedBox(height: 2),
                        _PopoverFooterAction(
                          key: const ValueKey('work-node-popover-add'),
                          icon: Icons.add_link_rounded,
                          label: t('连接已有节点', 'Connect existing node'),
                          onTap: () {
                            unawaited(HapticFeedback.selectionClick());
                            Navigator.of(context).pop(const _AddNodeRequested());
                          },
                        ),
                        const SizedBox(height: 2),
                        _PopoverFooterAction(
                          key: const ValueKey('work-node-popover-manage'),
                          icon: Icons.dns_outlined,
                          label: t('管理节点', 'Manage nodes'),
                          onTap: () {
                            unawaited(HapticFeedback.selectionClick());
                            Navigator.of(context).pop(const _ManageNodesRequested());
                          },
                        ),
                      ],
                    ),
                  ),
                ],
              ),
            ),
          ),
        );
      },
    );
  }
}

Color _agentBadgeColor(BuildContext context, WorkCodingEngine engine) =>
    workDeployAgentColor(context, WorkDeployAgent.fromEngineId(engine.id));

class _WorkNodePopoverRow extends StatelessWidget {
  const _WorkNodePopoverRow({
    required this.node,
    required this.connectionState,
    required this.latencyMs,
    required this.selected,
  });

  final WorkNode node;
  final WorkConnectionState connectionState;
  final int? latencyMs;
  final bool selected;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    final dotColor = workNodeStatusColor(context, connectionState);
    final statusText = workNodeStatusLabel(connectionState, latencyMs);
    final engine = node.codingEngine;
    final engineColor = _agentBadgeColor(context, engine);
    final tierColor = switch (node.securityTier) {
      WorkSecurityTier.tierS => mew.success,
      WorkSecurityTier.tierB => scheme.primary,
      WorkSecurityTier.tierC => mew.warning,
    };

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
        key: ValueKey('work-node-popover-item-${node.id}'),
        borderRadius: MewRadius.rSm,
        onTap: () {
          unawaited(HapticFeedback.selectionClick());
          Navigator.of(context).pop(_NodeSelected(node.id));
        },
        child: Padding(
          padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 8),
          child: Row(
            children: [
              SizedBox(
                width: 34,
                height: 34,
                child: Stack(
                  clipBehavior: Clip.none,
                  children: [
                    Container(
                      width: 34,
                      height: 34,
                      decoration: BoxDecoration(
                        color: dotColor.withValues(alpha: dark ? 0.20 : 0.14),
                        shape: BoxShape.circle,
                        border: Border.all(color: dotColor.withValues(alpha: 0.32), width: 0.8),
                      ),
                      child: Icon(Icons.dns_rounded, size: 17, color: dotColor),
                    ),
                    Positioned(
                      right: -1,
                      bottom: -1,
                      child: Container(
                        width: 10,
                        height: 10,
                        decoration: BoxDecoration(
                          color: dotColor,
                          shape: BoxShape.circle,
                          border: Border.all(color: mew.elevatedSurface, width: 1.6),
                        ),
                      ),
                    ),
                  ],
                ),
              ),
              const SizedBox(width: 10),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  mainAxisSize: MainAxisSize.min,
                  children: [
                    Row(
                      children: [
                        Flexible(
                          child: Text(
                            node.name,
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: theme.textTheme.titleSmall?.copyWith(
                              fontSize: 13.6,
                              fontWeight: selected ? FontWeight.w700 : FontWeight.w600,
                              color: scheme.onSurface,
                              height: 1.2,
                            ),
                          ),
                        ),
                        const SizedBox(width: 6),
                        Container(
                          padding: const EdgeInsets.symmetric(horizontal: 5.5, vertical: 1),
                          decoration: BoxDecoration(
                            color: engineColor.withValues(alpha: dark ? 0.24 : 0.12),
                            borderRadius: MewRadius.rPill,
                            border: Border.all(color: engineColor.withValues(alpha: 0.36), width: 0.7),
                          ),
                          child: Text(
                            engine.shortName,
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: theme.textTheme.labelSmall?.copyWith(
                              fontSize: 9.5,
                              fontWeight: FontWeight.w700,
                              color: engineColor,
                              height: 1.2,
                            ),
                          ),
                        ),
                      ],
                    ),
                    const SizedBox(height: 2.5),
                    Row(
                      children: [
                        Expanded(
                          child: Text(
                            '$statusText · ${node.endpointLabel}',
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: theme.textTheme.labelSmall?.copyWith(
                              color: scheme.onSurfaceVariant,
                              fontSize: 10.8,
                              height: 1.25,
                            ),
                          ),
                        ),
                        const SizedBox(width: 5),
                        Container(
                          padding: const EdgeInsets.symmetric(horizontal: 5, vertical: 0.5),
                          decoration: BoxDecoration(
                            color: tierColor.withValues(alpha: dark ? 0.22 : 0.12),
                            borderRadius: MewRadius.rPill,
                            border: Border.all(color: tierColor.withValues(alpha: 0.32), width: 0.7),
                          ),
                          child: Text(
                            node.securityTier.wire,
                            style: theme.textTheme.labelSmall?.copyWith(
                              fontSize: 9.2,
                              fontWeight: FontWeight.w700,
                              color: tierColor,
                              height: 1.2,
                            ),
                          ),
                        ),
                      ],
                    ),
                  ],
                ),
              ),
              const SizedBox(width: 8),
              Icon(
                selected ? Icons.check_circle_rounded : Icons.radio_button_unchecked_rounded,
                size: 18,
                color: selected ? scheme.primary : scheme.outline.withValues(alpha: 0.55),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

class _PopoverFooterAction extends StatelessWidget {
  const _PopoverFooterAction({
    super.key,
    required this.icon,
    required this.label,
    required this.onTap,
    this.highlighted = false,
  });

  final IconData icon;
  final String label;
  final VoidCallback onTap;
  final bool highlighted;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;

    return InkWell(
      borderRadius: MewRadius.rSm,
      onTap: onTap,
      child: Padding(
        padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 8),
        child: Row(
          children: [
            Container(
              width: 28,
              height: 28,
              decoration: BoxDecoration(
                color: highlighted
                    ? scheme.primary.withValues(alpha: dark ? 0.24 : 0.14)
                    : mew.accentSoft.withValues(alpha: dark ? 0.80 : 0.95),
                shape: BoxShape.circle,
                border: Border.all(
                  color: highlighted ? scheme.primary.withValues(alpha: 0.34) : mew.cardBorder.withValues(alpha: 0.70),
                  width: 0.75,
                ),
              ),
              child: Icon(icon, size: 15.5, color: scheme.primary),
            ),
            const SizedBox(width: 10),
            Expanded(
              child: Text(
                label,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: theme.textTheme.bodyMedium?.copyWith(
                  fontSize: 13.0,
                  fontWeight: FontWeight.w600,
                  color: highlighted ? scheme.primary : scheme.onSurface,
                ),
              ),
            ),
            Icon(Icons.chevron_right_rounded, size: 17, color: scheme.onSurfaceVariant.withValues(alpha: 0.75)),
          ],
        ),
      ),
    );
  }
}

/// Compact luxury cloud computer switcher placed in the exact sidebar slot of
/// `SidebarTodayUsage` whenever the drawer is switched to Work mode.
class SidebarQuickNodeSwitcher extends StatefulWidget {
  const SidebarQuickNodeSwitcher({super.key, required this.work, required this.onClose});

  final WorkAppState work;
  final VoidCallback onClose;

  @override
  State<SidebarQuickNodeSwitcher> createState() => _SidebarQuickNodeSwitcherState();
}

class _SidebarQuickNodeSwitcherState extends State<SidebarQuickNodeSwitcher> {
  bool _open = false;
  bool _pressed = false;

  Future<void> _onTap(BuildContext triggerContext) async {
    if (_open) return;
    FocusManager.instance.primaryFocus?.unfocus();
    unawaited(HapticFeedback.selectionClick());
    if (widget.work.nodes.isEmpty) {
      widget.onClose();
      unawaited(Navigator.of(context).pushNamed('/work/pair'));
      return;
    }
    final anchorRect = anchorRectOf(triggerContext);
    setState(() => _open = true);
    try {
      await _showWorkNodeSwitcherPopoverImpl(
        context,
        anchorRect: anchorRect,
        anchorContext: triggerContext,
        work: widget.work,
        onBeforeNavigate: widget.onClose,
      );
    } finally {
      if (mounted) setState(() => _open = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    final node = widget.work.activeNode;
    final state = node == null ? WorkConnectionState.disconnected : widget.work.connectionStateFor(node.id);
    final latency = node == null ? null : widget.work.latencyFor(node.id);
    final dotColor = workNodeStatusColor(context, state);
    final statusText = node == null
        ? t('点击 SSH 部署或连接', 'Tap to SSH deploy or connect')
        : workNodeStatusLabel(state, latency);
    final nodeCount = widget.work.nodes.length;

    final bgTop = _open
        ? mew.accentSoft.withValues(alpha: dark ? 0.92 : 0.98)
        : Color.alphaBlend(
            Colors.white.withValues(alpha: dark ? 0.05 : 0.55),
            Color.alphaBlend(scheme.primary.withValues(alpha: dark ? 0.09 : 0.05), mew.cardSurface),
          );
    final bgBottom = _open ? mew.accentSoft.withValues(alpha: dark ? 0.80 : 0.90) : mew.cardSurface;
    final borderColor = _open
        ? scheme.primary.withValues(alpha: dark ? 0.48 : 0.36)
        : mew.cardBorder.withValues(alpha: dark ? 0.92 : 0.95);
    final activeEngine = node?.codingEngine;
    final engineShortName = activeEngine?.shortName ?? '';
    final engineBadgeColor = activeEngine == null ? scheme.primary : _agentBadgeColor(context, activeEngine);

    return Padding(
      padding: const EdgeInsets.fromLTRB(12, 4, 12, 2),
      child: Builder(
        builder: (triggerContext) => AnimatedScale(
          scale: _pressed ? 0.985 : 1.0,
          duration: MewMotion.duration(context, MewMotion.instant),
          curve: MewMotion.decelerate,
          child: DecoratedBox(
            decoration: BoxDecoration(
              borderRadius: MewRadius.rMd,
              gradient: LinearGradient(begin: Alignment.topLeft, end: Alignment.bottomRight, colors: [bgTop, bgBottom]),
              border: Border.all(color: borderColor, width: _open ? 1.0 : 0.9),
              boxShadow: MewShadows.soft(context),
            ),
            child: Material(
              color: Colors.transparent,
              borderRadius: MewRadius.rMd,
              clipBehavior: Clip.antiAlias,
              child: InkWell(
                key: const ValueKey('sidebar-quick-node-switcher'),
                borderRadius: MewRadius.rMd,
                hoverColor: scheme.primary.withValues(alpha: dark ? 0.10 : 0.05),
                onHighlightChanged: (v) {
                  if (_pressed != v) setState(() => _pressed = v);
                },
                onTap: () => unawaited(_onTap(triggerContext)),
                child: ConstrainedBox(
                  constraints: const BoxConstraints(minHeight: 62),
                  child: Padding(
                    padding: const EdgeInsets.fromLTRB(12, 10, 11, 10),
                    child: Row(
                      children: [
                        SizedBox(
                          width: 36,
                          height: 36,
                          child: Stack(
                            clipBehavior: Clip.none,
                            children: [
                              Container(
                                width: 36,
                                height: 36,
                                decoration: BoxDecoration(
                                  shape: BoxShape.circle,
                                  color: (node == null ? scheme.primary : dotColor).withValues(
                                    alpha: dark ? 0.20 : 0.14,
                                  ),
                                  border: Border.all(
                                    color: (node == null ? scheme.primary : dotColor).withValues(alpha: 0.28),
                                    width: 0.8,
                                  ),
                                ),
                                child: Icon(
                                  node == null ? Icons.cloud_queue_rounded : Icons.dns_rounded,
                                  size: 18,
                                  color: node == null ? scheme.primary : dotColor,
                                ),
                              ),
                              if (node != null)
                                Positioned(
                                  right: -1,
                                  top: -1,
                                  child: Container(
                                    width: 9,
                                    height: 9,
                                    decoration: BoxDecoration(
                                      color: dotColor,
                                      shape: BoxShape.circle,
                                      border: Border.all(color: mew.cardSurface, width: 1.5),
                                    ),
                                  ),
                                ),
                            ],
                          ),
                        ),
                        const SizedBox(width: 10),
                        Expanded(
                          child: Column(
                            mainAxisSize: MainAxisSize.min,
                            crossAxisAlignment: CrossAxisAlignment.start,
                            children: [
                              Row(
                                children: [
                                  Flexible(
                                    child: Text(
                                      node?.name ?? t('未连接云电脑', 'No cloud computer'),
                                      maxLines: 1,
                                      overflow: TextOverflow.ellipsis,
                                      style: theme.textTheme.labelLarge?.copyWith(
                                        fontSize: 13.4,
                                        fontWeight: FontWeight.w700,
                                        letterSpacing: -0.1,
                                        color: scheme.onSurface,
                                        height: 1.2,
                                      ),
                                    ),
                                  ),
                                  if (node != null && engineShortName.isNotEmpty) ...[
                                    const SizedBox(width: 5),
                                    Container(
                                      key: const ValueKey('sidebar-quick-node-engine-badge'),
                                      padding: const EdgeInsets.symmetric(horizontal: 5.5, vertical: 1),
                                      decoration: BoxDecoration(
                                        color: engineBadgeColor.withValues(alpha: dark ? 0.22 : 0.11),
                                        borderRadius: MewRadius.rPill,
                                        border: Border.all(
                                          color: engineBadgeColor.withValues(alpha: dark ? 0.42 : 0.28),
                                          width: 0.7,
                                        ),
                                      ),
                                      child: Text(
                                        engineShortName,
                                        maxLines: 1,
                                        style: theme.textTheme.labelSmall?.copyWith(
                                          fontSize: 9.4,
                                          fontWeight: FontWeight.w700,
                                          color: engineBadgeColor,
                                          height: 1.15,
                                        ),
                                      ),
                                    ),
                                  ],
                                  if (node != null && nodeCount > 1) ...[
                                    const SizedBox(width: 4),
                                    Container(
                                      padding: const EdgeInsets.symmetric(horizontal: 5, vertical: 1),
                                      decoration: BoxDecoration(
                                        color: scheme.surfaceContainerHigh.withValues(alpha: dark ? 0.80 : 0.90),
                                        borderRadius: MewRadius.rPill,
                                      ),
                                      child: Text(
                                        '$nodeCount',
                                        style: theme.textTheme.labelSmall?.copyWith(
                                          fontSize: 9.6,
                                          fontWeight: FontWeight.w700,
                                          color: scheme.onSurfaceVariant,
                                          height: 1.15,
                                        ),
                                      ),
                                    ),
                                  ],
                                ],
                              ),
                              const SizedBox(height: 2.5),
                              Row(
                                children: [
                                  if (node != null) ...[
                                    Container(
                                      width: 5.5,
                                      height: 5.5,
                                      decoration: BoxDecoration(color: dotColor, shape: BoxShape.circle),
                                    ),
                                    const SizedBox(width: 5),
                                  ],
                                  Expanded(
                                    child: Text(
                                      statusText,
                                      maxLines: 1,
                                      overflow: TextOverflow.ellipsis,
                                      style: theme.textTheme.labelSmall?.copyWith(
                                        color: scheme.onSurfaceVariant,
                                        fontSize: 11.2,
                                        height: 1.2,
                                      ),
                                    ),
                                  ),
                                ],
                              ),
                            ],
                          ),
                        ),
                        const SizedBox(width: 6),
                        Container(
                          width: 28,
                          height: 28,
                          decoration: BoxDecoration(
                            color: _open
                                ? scheme.primary.withValues(alpha: dark ? 0.22 : 0.14)
                                : mew.accentSoft.withValues(alpha: dark ? 0.78 : 0.92),
                            shape: BoxShape.circle,
                            border: Border.all(
                              color: _open
                                  ? scheme.primary.withValues(alpha: 0.34)
                                  : mew.cardBorder.withValues(alpha: 0.72),
                              width: 0.75,
                            ),
                          ),
                          child: AnimatedRotation(
                            turns: _open ? 0.5 : 0.0,
                            duration: MewMotion.duration(context, MewMotion.fast),
                            curve: MewMotion.decelerate,
                            child: Icon(
                              node == null ? Icons.add_rounded : Icons.keyboard_arrow_down_rounded,
                              size: 18,
                              color: _open || node == null ? scheme.primary : scheme.onSurfaceVariant,
                            ),
                          ),
                        ),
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
