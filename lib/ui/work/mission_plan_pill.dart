import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../../core/i18n.dart';
import '../../work/work.dart';
import '../theme.dart';
import '../widgets/motion.dart';

/// Compact running-status micro-capsule pinned below [WorkHeader].
///
/// Renders as an intrinsic-width 30–32px pill displaying concise execution
/// state (or `completed/total · current step` when plan steps exist), an
/// isolated elapsed timer, and an icon-only stop micro-button while active.
/// Expands to show the interactive Mission Plan checklist when [steps] is
/// non-empty.
class MissionPlanPill extends StatefulWidget {
  const MissionPlanPill({
    super.key,
    required this.steps,
    required this.sessionState,
    this.startedAt,
    this.agentLabel = '',
    this.onStop,
    this.onJumpToSeq,
  });

  final List<WorkPlanStep> steps;
  final WorkSessionState sessionState;
  final DateTime? startedAt;
  final String agentLabel;
  final VoidCallback? onStop;
  final ValueChanged<int>? onJumpToSeq;

  @override
  State<MissionPlanPill> createState() => _MissionPlanPillState();
}

class _MissionPlanPillState extends State<MissionPlanPill> {
  bool _expanded = false;

  bool get _isActive => widget.sessionState.isActive;
  bool get _canExpand => widget.steps.isNotEmpty;

  @override
  void didUpdateWidget(covariant MissionPlanPill oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (widget.steps.isEmpty && _expanded) {
      _expanded = false;
    }
  }

  WorkPlanStep? get _currentStep {
    for (final step in widget.steps) {
      if (step.status == WorkPlanStepStatus.inProgress) return step;
    }
    for (final step in widget.steps) {
      if (step.status == WorkPlanStepStatus.pending) return step;
    }
    return widget.steps.isEmpty ? null : widget.steps.last;
  }

  @override
  Widget build(BuildContext context) {
    final isError = widget.sessionState == WorkSessionState.error;
    if (widget.steps.isEmpty && !_isActive && !isError) {
      return const SizedBox.shrink();
    }

    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    final total = widget.steps.length;
    final completed = widget.steps.where((s) => s.status == WorkPlanStepStatus.completed).length;
    final failed = widget.steps.where((s) => s.status == WorkPlanStepStatus.failed).length;
    final current = _currentStep;
    final progress = total == 0 ? null : (completed / total).clamp(0.0, 1.0);
    final canExpand = _canExpand;
    final showExpanded = _expanded && canExpand;

    final statusColor = switch (widget.sessionState) {
      WorkSessionState.waitingApproval => mew.warning,
      WorkSessionState.waitingInput => mew.warning,
      WorkSessionState.error => scheme.error,
      WorkSessionState.running || WorkSessionState.draining => scheme.primary,
      _ => failed > 0 ? scheme.error : mew.success,
    };

    final headline = current != null
        ? current.title
        : switch (widget.sessionState) {
            WorkSessionState.waitingApproval => t('等待审批', 'Awaiting'),
            WorkSessionState.waitingInput => t('等待输入', 'Input needed'),
            WorkSessionState.draining => t('排空中', 'Draining'),
            WorkSessionState.error => t('异常', 'Error'),
            WorkSessionState.running => t('运行中', 'Running'),
            _ => t('已完成', 'Done'),
          };

    final tinted = _isActive || isError;
    final borderColor = tinted
        ? statusColor.withValues(alpha: dark ? 0.38 : 0.28)
        : mew.cardBorder.withValues(alpha: dark ? 0.86 : 0.92);
    final bgColor = tinted
        ? Color.alphaBlend(
            statusColor.withValues(alpha: dark ? 0.12 : 0.06),
            mew.elevatedSurface.withValues(alpha: dark ? 0.92 : 0.96),
          )
        : mew.elevatedSurface.withValues(alpha: dark ? 0.90 : 0.95);
    final headlineColor = isError && total == 0 ? statusColor : scheme.onSurface;
    final pillRadius = showExpanded ? MewRadius.rMd : MewRadius.rPill;
    final showStop = _isActive && widget.onStop != null;

    final headerContent = SizedBox(
      height: 31,
      child: Padding(
        padding: EdgeInsets.fromLTRB(10, 0, showStop ? 5 : (canExpand ? 7 : 10), 0),
        child: Row(
          mainAxisSize: showExpanded ? MainAxisSize.max : MainAxisSize.min,
          children: [
            _LeadingIndicator(
              active: _isActive,
              waitingApproval: widget.sessionState == WorkSessionState.waitingApproval,
              hasError: failed > 0 || isError,
              color: statusColor,
            ),
            const SizedBox(width: 7),
            if (total > 0) ...[
              Text(
                '$completed/$total',
                style: theme.textTheme.labelSmall?.copyWith(
                  color: statusColor,
                  fontWeight: FontWeight.w700,
                  fontSize: 11,
                  fontFeatures: const [FontFeature.tabularFigures()],
                ),
              ),
              Padding(
                padding: const EdgeInsets.symmetric(horizontal: 5),
                child: Text(
                  '·',
                  style: theme.textTheme.labelSmall?.copyWith(
                    color: scheme.onSurfaceVariant.withValues(alpha: 0.65),
                    fontWeight: FontWeight.w700,
                  ),
                ),
              ),
            ],
            if (showExpanded)
              Expanded(
                child: Text(
                  headline,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: theme.textTheme.labelSmall?.copyWith(
                    fontSize: 11.8,
                    fontWeight: FontWeight.w600,
                    color: headlineColor,
                  ),
                ),
              )
            else
              Flexible(
                child: Text(
                  headline,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: theme.textTheme.labelSmall?.copyWith(
                    fontSize: 11.8,
                    fontWeight: FontWeight.w600,
                    color: headlineColor,
                  ),
                ),
              ),
            if (widget.startedAt != null) ...[
              const SizedBox(width: 7),
              RepaintBoundary(
                child: _WorkElapsedClock(
                  start: widget.startedAt!,
                  running: _isActive,
                  style: theme.textTheme.labelSmall?.copyWith(
                    color: scheme.onSurfaceVariant.withValues(alpha: 0.85),
                    fontSize: 10.8,
                    fontWeight: FontWeight.w500,
                    fontFeatures: const [FontFeature.tabularFigures()],
                  ),
                ),
              ),
            ],
            if (canExpand) ...[
              const SizedBox(width: 2),
              AnimatedRotation(
                turns: showExpanded ? 0.5 : 0,
                duration: MewMotion.duration(context, MewMotion.fast),
                curve: MewMotion.decelerate,
                child: Icon(Icons.expand_more_rounded, size: 15, color: scheme.onSurfaceVariant),
              ),
            ],
            if (showStop) ...[
              const SizedBox(width: 4),
              Container(width: 1, height: 13, color: borderColor.withValues(alpha: dark ? 0.8 : 0.9)),
              const SizedBox(width: 3),
              Tooltip(
                message: t('停止当前执行', 'Stop execution'),
                child: Material(
                  color: scheme.error.withValues(alpha: dark ? 0.16 : 0.09),
                  shape: const CircleBorder(),
                  clipBehavior: Clip.antiAlias,
                  child: InkWell(
                    key: const ValueKey('mission-plan-stop-btn'),
                    onTap: () {
                      unawaited(HapticFeedback.lightImpact());
                      widget.onStop?.call();
                    },
                    child: SizedBox(
                      width: 22,
                      height: 22,
                      child: Icon(Icons.stop_rounded, size: 13.5, color: scheme.error),
                    ),
                  ),
                ),
              ),
            ],
          ],
        ),
      ),
    );

    final pillTap = canExpand
        ? InkWell(
            key: const ValueKey('mission-plan-pill'),
            borderRadius: pillRadius,
            onTap: () {
              FocusManager.instance.primaryFocus?.unfocus();
              unawaited(HapticFeedback.selectionClick());
              setState(() => _expanded = !_expanded);
            },
            child: headerContent,
          )
        : KeyedSubtree(key: const ValueKey('mission-plan-pill'), child: headerContent);

    final surface = AnimatedContainer(
      duration: MewMotion.duration(context, MewMotion.fast),
      curve: MewMotion.decelerate,
      decoration: BoxDecoration(
        color: bgColor,
        borderRadius: pillRadius,
        border: Border.all(color: borderColor, width: 0.85),
        boxShadow: MewShadows.soft(context),
      ),
      child: Material(
        type: MaterialType.transparency,
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: showExpanded ? CrossAxisAlignment.stretch : CrossAxisAlignment.start,
          children: [
            pillTap,
            if (canExpand)
              () {
                final body = showExpanded
                    ? _ExpandedPlanBody(
                        steps: widget.steps,
                        progress: progress,
                        isActive: _isActive,
                        statusColor: statusColor,
                        onJumpToSeq: widget.onJumpToSeq,
                      )
                    : const SizedBox.shrink();
                if (MewMotion.reduceMotion(context)) return body;
                return AnimatedSize(
                  duration: MewMotion.standard,
                  curve: MewMotion.decelerate,
                  alignment: Alignment.topCenter,
                  child: body,
                );
              }(),
          ],
        ),
      ),
    );

    return Padding(
      padding: const EdgeInsets.fromLTRB(14, 4, 14, 4),
      child: Align(
        alignment: Alignment.centerLeft,
        child: showExpanded
            ? surface
            : ConstrainedBox(constraints: const BoxConstraints(maxWidth: 360), child: surface),
      ),
    );
  }
}

class _LeadingIndicator extends StatelessWidget {
  const _LeadingIndicator({
    required this.active,
    required this.waitingApproval,
    required this.hasError,
    required this.color,
  });

  final bool active;
  final bool waitingApproval;
  final bool hasError;
  final Color color;

  @override
  Widget build(BuildContext context) {
    if (waitingApproval) {
      return Icon(Icons.gpp_maybe_rounded, size: 13.5, color: color);
    }
    if (hasError) {
      return Icon(Icons.error_outline_rounded, size: 13.5, color: color);
    }
    if (active) {
      return RepaintBoundary(
        child: SizedBox(width: 12, height: 12, child: CircularProgressIndicator(strokeWidth: 1.7, color: color)),
      );
    }
    return Icon(Icons.check_circle_rounded, size: 13.5, color: color);
  }
}

class _ExpandedPlanBody extends StatelessWidget {
  const _ExpandedPlanBody({
    required this.steps,
    required this.progress,
    required this.isActive,
    required this.statusColor,
    required this.onJumpToSeq,
  });

  final List<WorkPlanStep> steps;
  final double? progress;
  final bool isActive;
  final Color statusColor;
  final ValueChanged<int>? onJumpToSeq;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);

    return Container(
      key: const ValueKey('mission-plan-sheet'),
      padding: const EdgeInsets.fromLTRB(12, 2, 12, 10),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          MewAnimatedProgressBar(value: isActive ? progress : (progress ?? 1.0), height: 4, color: statusColor),
          const SizedBox(height: 9),
          ConstrainedBox(
            constraints: const BoxConstraints(maxHeight: 220),
            child: ListView.separated(
              shrinkWrap: true,
              padding: EdgeInsets.zero,
              itemCount: steps.length,
              separatorBuilder: (_, _) => const SizedBox(height: 6),
              itemBuilder: (context, index) {
                final step = steps[index];
                final canJump = step.targetEventSeq != null && onJumpToSeq != null;
                return InkWell(
                  borderRadius: MewRadius.rXs,
                  onTap: canJump ? () => onJumpToSeq!(step.targetEventSeq!) : null,
                  child: Padding(
                    padding: const EdgeInsets.symmetric(horizontal: 4, vertical: 3),
                    child: Row(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        Padding(padding: const EdgeInsets.only(top: 1.5), child: _stepIcon(step.status, scheme, mew)),
                        const SizedBox(width: 8),
                        Expanded(
                          child: Column(
                            crossAxisAlignment: CrossAxisAlignment.start,
                            children: [
                              Text(
                                step.title,
                                style: theme.textTheme.bodySmall?.copyWith(
                                  fontWeight: step.status == WorkPlanStepStatus.inProgress
                                      ? FontWeight.w700
                                      : FontWeight.w500,
                                  color: step.status == WorkPlanStepStatus.skipped
                                      ? scheme.onSurfaceVariant
                                      : scheme.onSurface,
                                  decoration: step.status == WorkPlanStepStatus.skipped
                                      ? TextDecoration.lineThrough
                                      : null,
                                ),
                              ),
                              if (step.detail != null && step.detail!.trim().isNotEmpty)
                                Padding(
                                  padding: const EdgeInsets.only(top: 2),
                                  child: Text(
                                    step.detail!,
                                    maxLines: 2,
                                    overflow: TextOverflow.ellipsis,
                                    style: theme.textTheme.labelSmall?.copyWith(color: scheme.onSurfaceVariant),
                                  ),
                                ),
                            ],
                          ),
                        ),
                        if (canJump) Icon(Icons.north_east_rounded, size: 14, color: scheme.onSurfaceVariant),
                      ],
                    ),
                  ),
                );
              },
            ),
          ),
        ],
      ),
    );
  }

  Widget _stepIcon(WorkPlanStepStatus status, ColorScheme scheme, MewThemeColors mew) => switch (status) {
    WorkPlanStepStatus.completed => Icon(Icons.check_circle_rounded, size: 15, color: mew.success),
    WorkPlanStepStatus.inProgress => Icon(Icons.play_circle_filled_rounded, size: 15, color: scheme.primary),
    WorkPlanStepStatus.failed => Icon(Icons.cancel_rounded, size: 15, color: scheme.error),
    WorkPlanStepStatus.skipped => Icon(Icons.remove_circle_outline_rounded, size: 15, color: scheme.outline),
    WorkPlanStepStatus.pending => Icon(Icons.radio_button_unchecked_rounded, size: 15, color: scheme.outline),
  };
}

/// Isolated elapsed-time label that ticks only while [running] is true.
class _WorkElapsedClock extends StatefulWidget {
  const _WorkElapsedClock({required this.start, required this.running, this.style});

  final DateTime start;
  final bool running;
  final TextStyle? style;

  @override
  State<_WorkElapsedClock> createState() => _WorkElapsedClockState();
}

class _WorkElapsedClockState extends State<_WorkElapsedClock> {
  Timer? _timer;
  DateTime? _stoppedAt;

  @override
  void initState() {
    super.initState();
    _sync();
  }

  @override
  void didUpdateWidget(_WorkElapsedClock oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.running && !widget.running) {
      _stoppedAt = DateTime.now();
    } else if (!oldWidget.running && widget.running) {
      _stoppedAt = null;
    }
    _sync();
  }

  void _sync() {
    if (widget.running) {
      _timer ??= Timer.periodic(const Duration(seconds: 1), (_) {
        if (mounted) setState(() {});
      });
    } else {
      _timer?.cancel();
      _timer = null;
    }
  }

  @override
  void dispose() {
    _timer?.cancel();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final end = widget.running ? DateTime.now() : (_stoppedAt ?? DateTime.now());
    final diff = end.difference(widget.start);
    final totalSec = diff.inSeconds < 0 ? 0 : diff.inSeconds;
    final mins = totalSec ~/ 60;
    final secs = totalSec % 60;
    final label = mins > 0 ? '${mins}m${secs.toString().padLeft(2, '0')}s' : '${secs}s';
    return Text(label, style: widget.style);
  }
}
