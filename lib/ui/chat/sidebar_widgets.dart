import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_markdown_plus/flutter_markdown_plus.dart';
import 'package:provider/provider.dart';
import 'package:url_launcher/url_launcher.dart';

import '../../core/i18n.dart';
import '../../core/release_update.dart';
import '../../core/util.dart';
import '../../data/chat_folder.dart';
import '../../data/usage_statistics.dart';
import '../../data/zhaohua_account.dart';
import '../../state/app_state.dart';
import '../../work/work.dart';
import '../theme.dart';
import '../widgets/common.dart';
import '../widgets/mew_dropdown.dart';
import '../widgets/motion.dart';
import '../work/work_node_detail_page.dart';
import '../work/workspace_shell.dart';
import 'compact_popover.dart';

AppState? _maybeAppState(BuildContext context) {
  try {
    return Provider.of<AppState>(context, listen: false);
  } on ProviderNotFoundException {
    return null;
  }
}

String _withVPrefix(String version) {
  final trimmed = version.trim();
  if (trimmed.isEmpty) return trimmed;
  return trimmed.startsWith('v') || trimmed.startsWith('V') ? 'v${trimmed.substring(1)}' : 'v$trimmed';
}

/// Presents a rounded changelog sheet for a discovered [ReleaseUpdate].
Future<void> showReleaseUpdateSheet(BuildContext context, ReleaseUpdate update, {String? currentVersion}) {
  final mew = MewThemeColors.of(context);
  return showModalBottomSheet<void>(
    context: context,
    useSafeArea: true,
    isScrollControlled: true,
    showDragHandle: true,
    backgroundColor: mew.elevatedSurface,
    shape: const RoundedRectangleBorder(borderRadius: BorderRadius.vertical(top: Radius.circular(MewRadius.sheet))),
    builder: (sheetContext) => _ReleaseUpdateSheet(update: update, currentVersion: currentVersion),
  );
}

class _ReleaseUpdateSheet extends StatelessWidget {
  const _ReleaseUpdateSheet({required this.update, this.currentVersion});

  final ReleaseUpdate update;
  final String? currentVersion;

  Future<void> _launchDownload(BuildContext context) async {
    try {
      final ok = await launchUrl(update.url, mode: LaunchMode.externalApplication);
      if (!ok && context.mounted) {
        toast(context, t('无法打开下载链接，请复制链接后在浏览器中访问', 'Could not open download link. Copy it instead.'), error: true);
      }
    } catch (_) {
      if (context.mounted) {
        toast(context, t('无法打开下载链接，请复制链接后在浏览器中访问', 'Could not open download link. Copy it instead.'), error: true);
      }
    }
  }

  MarkdownStyleSheet _markdownStyle(ThemeData theme) {
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.resolve(theme);
    final dark = theme.brightness == Brightness.dark;
    final body = theme.textTheme.bodyMedium?.copyWith(fontSize: 13.8, height: 1.58, color: scheme.onSurface);
    return MarkdownStyleSheet.fromTheme(theme).copyWith(
      p: body,
      listBullet: body?.copyWith(color: scheme.primary),
      h1: theme.textTheme.titleMedium?.copyWith(fontSize: 16.5, fontWeight: FontWeight.w800),
      h2: theme.textTheme.titleSmall?.copyWith(fontSize: 15.0, fontWeight: FontWeight.w700),
      h3: theme.textTheme.titleSmall?.copyWith(fontSize: 14.0, fontWeight: FontWeight.w700),
      code: body?.copyWith(
        fontFamily: 'monospace',
        fontFamilyFallback: const ['Menlo', 'Courier'],
        fontSize: 12.5,
        backgroundColor: scheme.primary.withValues(alpha: dark ? 0.18 : 0.10),
        color: mew.inlineCode,
      ),
      codeblockPadding: const EdgeInsets.all(10),
      codeblockDecoration: BoxDecoration(
        color: mew.codeSurface,
        borderRadius: MewRadius.rXs,
        border: Border.all(color: mew.cardBorder, width: 0.75),
      ),
      blockquoteDecoration: BoxDecoration(
        color: scheme.primary.withValues(alpha: 0.06),
        border: Border(left: BorderSide(color: scheme.primary.withValues(alpha: 0.55), width: 3)),
        borderRadius: const BorderRadius.horizontal(right: Radius.circular(8)),
      ),
      blockquotePadding: const EdgeInsets.fromLTRB(12, 6, 10, 6),
      a: body?.copyWith(
        color: scheme.primary,
        decoration: TextDecoration.underline,
        decorationColor: scheme.primary.withValues(alpha: 0.45),
      ),
      blockSpacing: 8,
    );
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final installed = currentVersion?.trim() ?? '';
    final display = update.displayVersion;
    final hasDelta = installed.isNotEmpty;
    final cleanTitle = update.title?.trim() ?? '';
    final showSubtitle = cleanTitle.isNotEmpty && cleanTitle != update.version.trim() && cleanTitle != display;
    final published = update.publishedAt?.toLocal();
    final notes = update.notes.trim();

    return ConstrainedBox(
      key: const ValueKey('release-update-sheet'),
      constraints: BoxConstraints(maxHeight: MediaQuery.sizeOf(context).height * 0.82),
      child: SafeArea(
        top: false,
        child: Padding(
          padding: const EdgeInsets.fromLTRB(20, 4, 20, 20),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              Row(
                crossAxisAlignment: CrossAxisAlignment.center,
                children: [
                  Container(
                    padding: const EdgeInsets.all(3),
                    decoration: BoxDecoration(
                      borderRadius: BorderRadius.circular(18),
                      gradient: LinearGradient(
                        begin: Alignment.topLeft,
                        end: Alignment.bottomRight,
                        colors: [scheme.primary.withValues(alpha: 0.28), mew.accentGlow.withValues(alpha: 0.20)],
                      ),
                    ),
                    child: ClipRRect(
                      borderRadius: BorderRadius.circular(15),
                      child: Image.asset('assets/images/icon.png', width: 48, height: 48),
                    ),
                  ),
                  const SizedBox(width: 14),
                  Expanded(
                    child: Column(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      mainAxisSize: MainAxisSize.min,
                      children: [
                        Text(
                          'MewHub $display',
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: theme.textTheme.titleLarge?.copyWith(fontWeight: FontWeight.w800, letterSpacing: -0.3),
                        ),
                        const SizedBox(height: 5),
                        Wrap(
                          spacing: 6,
                          runSpacing: 4,
                          children: [
                            if (hasDelta)
                              MewPillBadge(
                                label: '${_withVPrefix(installed)} → $display',
                                icon: Icons.auto_awesome_rounded,
                                color: scheme.primary,
                                compact: true,
                              )
                            else
                              MewPillBadge(
                                label: t('有新版本可用', 'New release available'),
                                icon: Icons.auto_awesome_rounded,
                                color: scheme.primary,
                                compact: true,
                              ),
                            if (published != null)
                              MewPillBadge(
                                label: formatDate(published),
                                icon: Icons.calendar_today_rounded,
                                color: scheme.onSurfaceVariant,
                                compact: true,
                              ),
                          ],
                        ),
                      ],
                    ),
                  ),
                ],
              ),
              if (showSubtitle) ...[
                const SizedBox(height: 12),
                Text(
                  cleanTitle,
                  style: theme.textTheme.titleSmall?.copyWith(fontWeight: FontWeight.w700, color: scheme.onSurface),
                ),
              ],
              const SizedBox(height: 14),
              Flexible(
                child: Container(
                  width: double.infinity,
                  decoration: BoxDecoration(
                    color: mew.cardSurface,
                    borderRadius: MewRadius.rMd,
                    border: Border.all(color: mew.cardBorder, width: 0.85),
                  ),
                  clipBehavior: Clip.antiAlias,
                  child: SingleChildScrollView(
                    padding: const EdgeInsets.all(16),
                    child: notes.isEmpty
                        ? Text(
                            t('该版本未提供更新说明。', 'No release notes were provided for this version.'),
                            style: theme.textTheme.bodyMedium?.copyWith(color: scheme.onSurfaceVariant),
                          )
                        : MarkdownBody(
                            data: notes,
                            selectable: true,
                            softLineBreak: true,
                            styleSheet: _markdownStyle(theme),
                            onTapLink: (_, href, _) {
                              final uri = href == null ? null : Uri.tryParse(href);
                              if (uri != null &&
                                  (uri.scheme == 'http' || uri.scheme == 'https' || uri.scheme == 'mailto')) {
                                unawaited(_tryLaunchExternal(uri));
                              }
                            },
                          ),
                  ),
                ),
              ),
              const SizedBox(height: 16),
              Row(
                children: [
                  Expanded(
                    child: OutlinedButton.icon(
                      key: const ValueKey('release-update-copy-link'),
                      onPressed: () => unawaited(copyText(context, update.url.toString())),
                      icon: const Icon(Icons.link_rounded, size: 18),
                      label: Text(t('复制链接', 'Copy link'), maxLines: 1, overflow: TextOverflow.ellipsis),
                    ),
                  ),
                  const SizedBox(width: 10),
                  Expanded(
                    child: FilledButton.icon(
                      key: const ValueKey('release-update-download'),
                      onPressed: () => unawaited(_launchDownload(context)),
                      icon: const Icon(Icons.download_rounded, size: 18),
                      label: Text(t('前往下载', 'Download'), maxLines: 1, overflow: TextOverflow.ellipsis),
                    ),
                  ),
                ],
              ),
            ],
          ),
        ),
      ),
    );
  }

  static Future<void> _tryLaunchExternal(Uri uri) async {
    try {
      await launchUrl(uri, mode: LaunchMode.externalApplication);
    } catch (_) {
      // Keep the sheet usable if no external handler is available.
    }
  }
}

/// A compact update card in the gap between the profile and today's usage.
/// Also surfaces a gentle remote WorkPack update reminder when any paired
/// node reports a newer WorkPack release.
class SidebarReleaseNotice extends StatefulWidget {
  const SidebarReleaseNotice({super.key, this.releaseUpdate});

  /// Allows a deterministic release result in widget tests.
  final Future<ReleaseUpdate?>? releaseUpdate;

  @override
  State<SidebarReleaseNotice> createState() => _SidebarReleaseNoticeState();
}

class _SidebarReleaseNoticeState extends State<SidebarReleaseNotice> {
  ReleaseUpdateController? _controller;
  bool _controllerReady = false;

  @override
  void initState() {
    super.initState();
    _syncController();
  }

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    _syncController();
  }

  @override
  void didUpdateWidget(SidebarReleaseNotice oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (widget.releaseUpdate != oldWidget.releaseUpdate) {
      if (widget.releaseUpdate != null) {
        _controller = null;
        _controllerReady = true;
      } else {
        _controllerReady = false;
        _syncController();
      }
    }
  }

  void _syncController() {
    if (widget.releaseUpdate != null) {
      _controller = null;
      _controllerReady = true;
      return;
    }
    final app = _maybeAppState(context);
    final next = app?.releaseUpdates ?? ReleaseUpdateController.shared;
    if (!_controllerReady || !identical(_controller, next)) {
      _controller = next;
      _controllerReady = true;
      final target = next;
      unawaited(
        Future.microtask(() {
          if (mounted && identical(_controller, target)) {
            unawaited(target.checkIfNeeded());
          }
        }),
      );
    }
  }

  @override
  Widget build(BuildContext context) {
    final work = maybeWatchWorkState(context);
    final packNodes = work?.nodesWithPackUpdate ?? const <WorkNode>[];

    if (widget.releaseUpdate != null) {
      return FutureBuilder<ReleaseUpdate?>(
        future: widget.releaseUpdate,
        builder: (context, snapshot) =>
            _buildAnimated(context, update: snapshot.data, packNodes: packNodes, work: work),
      );
    }

    final controller = _controller ?? _maybeAppState(context)?.releaseUpdates ?? ReleaseUpdateController.shared;
    return ListenableBuilder(
      listenable: controller,
      builder: (context, _) => _buildAnimated(
        context,
        update: controller.availableUpdate,
        installedVersion: controller.installedVersion,
        packNodes: packNodes,
        work: work,
      ),
    );
  }

  Widget _buildAnimated(
    BuildContext context, {
    required ReleaseUpdate? update,
    String? installedVersion,
    required List<WorkNode> packNodes,
    required WorkAppState? work,
  }) {
    final Widget content;
    if (update == null && packNodes.isEmpty) {
      content = const SizedBox.shrink(key: ValueKey('release-notice-empty'));
    } else {
      final appCard = update == null ? null : _buildAppCard(context, update, installedVersion);
      final packCard = packNodes.isEmpty ? null : _buildPackCard(context, packNodes, work);
      if (appCard != null && packCard != null) {
        content = Column(
          key: const ValueKey('release-notice-both'),
          mainAxisSize: MainAxisSize.min,
          children: [appCard, packCard],
        );
      } else if (appCard != null) {
        content = KeyedSubtree(key: const ValueKey('release-notice-app'), child: appCard);
      } else {
        content = KeyedSubtree(key: const ValueKey('release-notice-pack'), child: packCard!);
      }
    }

    if (MewMotion.reduceMotion(context)) return content;
    return AnimatedSize(
      duration: MewMotion.standard,
      curve: MewMotion.decelerate,
      alignment: Alignment.topCenter,
      child: AnimatedSwitcher(
        duration: MewMotion.standard,
        switchInCurve: MewMotion.decelerate,
        switchOutCurve: MewMotion.exit,
        child: content,
      ),
    );
  }

  Widget _buildAppCard(BuildContext context, ReleaseUpdate update, String? installedVersion) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    final summary = update.summaryLine.trim();

    return _SidebarNoticeCard(
      cardKey: const ValueKey('release-update-notice'),
      gradientColors: [
        Color.alphaBlend(scheme.primary.withValues(alpha: dark ? 0.22 : 0.13), mew.cardSurface),
        Color.alphaBlend(mew.accentGlow.withValues(alpha: dark ? 0.14 : 0.18), mew.elevatedSurface),
      ],
      borderColor: scheme.primary.withValues(alpha: dark ? 0.36 : 0.26),
      medallionColors: [scheme.primary, Color.lerp(scheme.primary, mew.accentGlow, 0.55)!],
      medallionIcon: Icons.auto_awesome_rounded,
      medallionIconColor: scheme.onPrimary,
      dotColor: mew.success,
      accentColor: scheme.primary,
      title: t('发现新版本', 'Update available'),
      badgeLabel: update.displayVersion,
      subtitle: summary.isNotEmpty ? summary : t('点击查看更新内容并下载', 'View changelog & download'),
      onTap: () {
        unawaited(HapticFeedback.lightImpact());
        FocusManager.instance.primaryFocus?.unfocus();
        unawaited(showReleaseUpdateSheet(context, update, currentVersion: installedVersion));
      },
    );
  }

  Widget _buildPackCard(BuildContext context, List<WorkNode> packNodes, WorkAppState? work) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    final targetNode = packNodes.first;
    final nextVer = (targetNode.availablePackVersion ?? work?.packStatusFor(targetNode.id)?.availableVersion ?? '')
        .trim();

    return _SidebarNoticeCard(
      cardKey: const ValueKey('work-pack-update-notice'),
      gradientColors: [
        Color.alphaBlend(scheme.tertiary.withValues(alpha: dark ? 0.22 : 0.12), mew.cardSurface),
        Color.alphaBlend(scheme.tertiaryContainer.withValues(alpha: dark ? 0.28 : 0.42), mew.elevatedSurface),
      ],
      borderColor: scheme.tertiary.withValues(alpha: dark ? 0.36 : 0.28),
      medallionColors: [scheme.tertiary, Color.lerp(scheme.tertiary, scheme.primary, 0.35)!],
      medallionIcon: Icons.system_update_alt_rounded,
      medallionIconColor: scheme.onTertiary,
      dotColor: scheme.tertiary,
      accentColor: scheme.tertiary,
      title: t('拓展包更新', 'WorkPack update'),
      badgeLabel: nextVer.isEmpty ? null : nextVer,
      subtitle: packNodes.length == 1
          ? targetNode.name
          : t('${targetNode.name} 等 ${packNodes.length} 台节点', '${targetNode.name} +${packNodes.length - 1} more'),
      onTap: () {
        unawaited(HapticFeedback.lightImpact());
        FocusManager.instance.primaryFocus?.unfocus();
        unawaited(
          Navigator.of(context)
              .push(MaterialPageRoute<void>(builder: (_) => WorkNodeDetailPage(nodeId: targetNode.id))),
        );
      },
    );
  }
}

class _SidebarNoticeCard extends StatefulWidget {
  const _SidebarNoticeCard({
    required this.cardKey,
    required this.gradientColors,
    required this.borderColor,
    required this.medallionColors,
    required this.medallionIcon,
    required this.medallionIconColor,
    required this.dotColor,
    required this.accentColor,
    required this.title,
    this.badgeLabel,
    required this.subtitle,
    required this.onTap,
  });

  final Key cardKey;
  final List<Color> gradientColors;
  final Color borderColor;
  final List<Color> medallionColors;
  final IconData medallionIcon;
  final Color medallionIconColor;
  final Color dotColor;
  final Color accentColor;
  final String title;
  final String? badgeLabel;
  final String subtitle;
  final VoidCallback onTap;

  @override
  State<_SidebarNoticeCard> createState() => _SidebarNoticeCardState();
}

class _SidebarNoticeCardState extends State<_SidebarNoticeCard> {
  bool _pressed = false;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    final badgeFg = dark ? Color.lerp(widget.accentColor, Colors.white, 0.28)! : widget.accentColor;

    return Padding(
      padding: const EdgeInsets.fromLTRB(12, 4, 12, 2),
      child: AnimatedScale(
        scale: _pressed ? 0.985 : 1.0,
        duration: MewMotion.duration(context, MewMotion.instant),
        curve: MewMotion.decelerate,
        child: DecoratedBox(
          decoration: BoxDecoration(
            borderRadius: MewRadius.rMd,
            gradient: LinearGradient(
              begin: Alignment.topLeft,
              end: Alignment.bottomRight,
              colors: widget.gradientColors,
            ),
            border: Border.all(color: widget.borderColor, width: 0.9),
            boxShadow: MewShadows.soft(context),
          ),
          child: Material(
            color: Colors.transparent,
            borderRadius: MewRadius.rMd,
            clipBehavior: Clip.antiAlias,
            child: InkWell(
              key: widget.cardKey,
              borderRadius: MewRadius.rMd,
              onTap: widget.onTap,
              onHighlightChanged: (v) {
                if (_pressed != v) setState(() => _pressed = v);
              },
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
                                gradient: LinearGradient(
                                  begin: Alignment.topLeft,
                                  end: Alignment.bottomRight,
                                  colors: widget.medallionColors,
                                ),
                              ),
                              child: Icon(widget.medallionIcon, size: 18, color: widget.medallionIconColor),
                            ),
                            Positioned(
                              right: -1,
                              top: -1,
                              child: Container(
                                width: 9,
                                height: 9,
                                decoration: BoxDecoration(
                                  color: widget.dotColor,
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
                                    widget.title,
                                    maxLines: 1,
                                    overflow: TextOverflow.ellipsis,
                                    style: theme.textTheme.labelLarge?.copyWith(
                                      fontSize: 13.2,
                                      fontWeight: FontWeight.w700,
                                      letterSpacing: -0.1,
                                      color: scheme.onSurface,
                                      height: 1.2,
                                    ),
                                  ),
                                ),
                                if (widget.badgeLabel != null) ...[
                                  const SizedBox(width: 6),
                                  Container(
                                    padding: const EdgeInsets.symmetric(horizontal: 6.5, vertical: 1.5),
                                    decoration: BoxDecoration(
                                      color: widget.accentColor.withValues(alpha: dark ? 0.24 : 0.14),
                                      borderRadius: MewRadius.rPill,
                                      border: Border.all(
                                        color: widget.accentColor.withValues(alpha: dark ? 0.36 : 0.22),
                                        width: 0.7,
                                      ),
                                    ),
                                    child: Text(
                                      widget.badgeLabel!,
                                      maxLines: 1,
                                      style: theme.textTheme.labelSmall?.copyWith(
                                        fontSize: 10.2,
                                        fontWeight: FontWeight.w700,
                                        color: badgeFg,
                                        height: 1.15,
                                      ),
                                    ),
                                  ),
                                ],
                              ],
                            ),
                            const SizedBox(height: 2.5),
                            Text(
                              widget.subtitle,
                              maxLines: 1,
                              overflow: TextOverflow.ellipsis,
                              style: theme.textTheme.labelSmall?.copyWith(
                                fontSize: 11.2,
                                color: scheme.onSurfaceVariant,
                                height: 1.2,
                              ),
                            ),
                          ],
                        ),
                      ),
                      const SizedBox(width: 8),
                      Container(
                        width: 28,
                        height: 28,
                        decoration: BoxDecoration(
                          color: widget.accentColor.withValues(alpha: dark ? 0.20 : 0.12),
                          shape: BoxShape.circle,
                          border: Border.all(
                            color: widget.accentColor.withValues(alpha: dark ? 0.30 : 0.18),
                            width: 0.75,
                          ),
                        ),
                        child: Icon(Icons.chevron_right_rounded, size: 16.5, color: badgeFg),
                      ),
                    ],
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

/// Dual-mode segmented capsule placed beneath [SidebarTodayUsage] for toggling
/// smoothly between Chat Mode and Remote Work Mode.
class SidebarModeToggle extends StatelessWidget {
  const SidebarModeToggle({
    super.key,
    required this.mode,
    required this.onChanged,
    this.runningCount = 0,
    this.pendingApprovals = 0,
    this.unreadCompletedCount = 0,
  });

  final AppWorkspaceMode mode;
  final ValueChanged<AppWorkspaceMode> onChanged;
  final int runningCount;
  final int pendingApprovals;
  final int unreadCompletedCount;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    final isWork = mode == AppWorkspaceMode.work;

    final animDuration = MewMotion.duration(context, MewMotion.fast);

    return Padding(
      padding: const EdgeInsets.fromLTRB(12, 6, 12, 4),
      child: Container(
        padding: const EdgeInsets.all(4),
        decoration: BoxDecoration(
          gradient: LinearGradient(
            begin: Alignment.topCenter,
            end: Alignment.bottomCenter,
            colors: [
              scheme.surfaceContainerHigh.withValues(alpha: dark ? 0.78 : 0.88),
              scheme.surfaceContainerHigh.withValues(alpha: dark ? 0.65 : 0.76),
            ],
          ),
          borderRadius: MewRadius.rPill,
          border: Border.all(color: mew.cardBorder.withValues(alpha: 0.82), width: 0.85),
        ),
        child: Stack(
          children: [
            Positioned.fill(
              child: IgnorePointer(
                child: AnimatedAlign(
                  alignment: isWork ? Alignment.centerRight : Alignment.centerLeft,
                  duration: animDuration,
                  curve: MewMotion.decelerate,
                  child: FractionallySizedBox(
                    widthFactor: 0.5,
                    heightFactor: 1.0,
                    child: DecoratedBox(
                      decoration: BoxDecoration(
                        color: mew.elevatedSurface,
                        borderRadius: MewRadius.rPill,
                        border: Border.all(color: mew.cardBorder.withValues(alpha: dark ? 0.80 : 0.72), width: 0.7),
                        boxShadow: MewShadows.soft(context),
                      ),
                    ),
                  ),
                ),
              ),
            ),
            Row(
              children: [
                Expanded(
                  child: _ModeSegment(
                    key: const ValueKey('sidebar-mode-chat'),
                    selected: !isWork,
                    icon: Icons.chat_bubble_outline_rounded,
                    label: t('聊天', 'Chat'),
                    onTap: () => onChanged(AppWorkspaceMode.chat),
                  ),
                ),
                Expanded(
                  child: _ModeSegment(
                    key: const ValueKey('sidebar-mode-work'),
                    selected: isWork,
                    icon: Icons.bolt_rounded,
                    label: t('工作', 'Work'),
                    badgeCount: pendingApprovals,
                    unreadCompletedCount: pendingApprovals == 0 ? unreadCompletedCount : 0,
                    runningDot: pendingApprovals == 0 && unreadCompletedCount == 0 && runningCount > 0,
                    onTap: () => onChanged(AppWorkspaceMode.work),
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

class _ModeSegment extends StatelessWidget {
  const _ModeSegment({
    super.key,
    required this.selected,
    required this.icon,
    required this.label,
    required this.onTap,
    this.badgeCount = 0,
    this.unreadCompletedCount = 0,
    this.runningDot = false,
  });

  final bool selected;
  final IconData icon;
  final String label;
  final VoidCallback onTap;
  final int badgeCount;
  final int unreadCompletedCount;
  final bool runningDot;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    final animDuration = MewMotion.duration(context, MewMotion.fast);

    return Material(
      color: Colors.transparent,
      child: InkWell(
        borderRadius: MewRadius.rPill,
        hoverColor: selected ? Colors.transparent : scheme.primary.withValues(alpha: dark ? 0.12 : 0.06),
        onTap: onTap,
        child: Padding(
          padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 7),
          child: Row(
            mainAxisAlignment: MainAxisAlignment.center,
            mainAxisSize: MainAxisSize.min,
            children: [
              Icon(icon, size: 15.5, color: selected ? scheme.primary : scheme.onSurfaceVariant),
              const SizedBox(width: 5),
              Flexible(
                child: AnimatedDefaultTextStyle(
                  duration: animDuration,
                  curve: MewMotion.decelerate,
                  style: (theme.textTheme.labelLarge ?? const TextStyle()).copyWith(
                    fontSize: 13,
                    fontWeight: selected ? FontWeight.w700 : FontWeight.w600,
                    color: selected ? scheme.onSurface : scheme.onSurfaceVariant,
                  ),
                  child: Text(label, maxLines: 1, overflow: TextOverflow.ellipsis),
                ),
              ),
              if (badgeCount > 0) ...[
                const SizedBox(width: 5),
                Container(
                  constraints: const BoxConstraints(minWidth: 16),
                  height: 16,
                  padding: const EdgeInsets.symmetric(horizontal: 4),
                  alignment: Alignment.center,
                  decoration: BoxDecoration(color: scheme.error, borderRadius: MewRadius.rPill),
                  child: Text(
                    badgeCount > 9 ? '9+' : '$badgeCount',
                    style: TextStyle(color: scheme.onError, fontSize: 9.5, fontWeight: FontWeight.w800, height: 1),
                  ),
                ),
              ] else if (unreadCompletedCount > 0) ...[
                const SizedBox(width: 5),
                Container(
                  key: const ValueKey('sidebar-mode-work-unread'),
                  constraints: const BoxConstraints(minWidth: 16),
                  height: 16,
                  padding: const EdgeInsets.symmetric(horizontal: 4.5),
                  alignment: Alignment.center,
                  decoration: BoxDecoration(color: mew.success, borderRadius: MewRadius.rPill),
                  child: Text(
                    unreadCompletedCount > 9 ? '9+' : '$unreadCompletedCount',
                    style: const TextStyle(color: Colors.white, fontSize: 9.5, fontWeight: FontWeight.w800, height: 1),
                  ),
                ),
              ] else if (runningDot) ...[
                const SizedBox(width: 6),
                Container(
                  width: 7,
                  height: 7,
                  decoration: BoxDecoration(color: mew.success, shape: BoxShape.circle),
                ),
              ],
            ],
          ),
        ),
      ),
    );
  }
}

class SidebarQuickLinks extends StatelessWidget {
  const SidebarQuickLinks({
    super.key,
    required this.searchOpen,
    required this.onHistory,
    required this.onSearch,
    required this.onImages,
    required this.onTranslate,
  });

  final bool searchOpen;
  final VoidCallback onHistory;
  final VoidCallback onSearch;
  final VoidCallback onImages;
  final VoidCallback onTranslate;

  @override
  Widget build(BuildContext context) => Column(
    children: [
      _link(
        context,
        key: const ValueKey('sidebar-history'),
        icon: Icons.history_rounded,
        label: t('聊天历史', 'Chat history'),
        onTap: onHistory,
        trailing: IconButton(
          key: const ValueKey('sidebar-history-search'),
          tooltip: searchOpen ? t('关闭搜索', 'Close search') : t('搜索对话', 'Search chats'),
          onPressed: onSearch,
          icon: Icon(searchOpen ? Icons.close_rounded : Icons.search_rounded),
        ),
      ),
      _link(
        context,
        key: const ValueKey('sidebar-media'),
        icon: Icons.photo_library_outlined,
        label: t('媒体创作', 'Media creation'),
        onTap: onImages,
      ),
      _link(
        context,
        key: const ValueKey('sidebar-translate'),
        icon: Icons.translate_rounded,
        label: t('AI 翻译', 'AI translation'),
        onTap: onTranslate,
      ),
    ],
  );

  Widget _link(
    BuildContext context, {
    required Key key,
    required IconData icon,
    required String label,
    required VoidCallback onTap,
    Widget? trailing,
  }) {
    final scheme = Theme.of(context).colorScheme;
    return Padding(
      padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 1),
      child: Material(
        color: Colors.transparent,
        child: InkWell(
          key: key,
          borderRadius: MewRadius.rPill,
          onTap: onTap,
          child: Padding(
            padding: const EdgeInsets.fromLTRB(14, 6, 8, 6),
            child: Row(
              children: [
                Icon(icon, size: 22, color: scheme.onSurface),
                const SizedBox(width: 14),
                Expanded(child: Text(label, style: Theme.of(context).textTheme.titleMedium)),
                ?trailing,
              ],
            ),
          ),
        ),
      ),
    );
  }
}

class SidebarTodayUsage extends StatefulWidget {
  const SidebarTodayUsage({super.key, this.account, this.syncFailed = false});
  final ZhaoHuaAccount? account;
  final bool syncFailed;

  @override
  State<SidebarTodayUsage> createState() => _SidebarTodayUsageState();
}

class _SidebarTodayUsageState extends State<SidebarTodayUsage> {
  Future<List<Map<String, Object?>>>? _future;
  int _revision = -1;

  @override
  Widget build(BuildContext context) {
    final app = context.watch<AppState>();
    if (_future == null || _revision != app.listRevision.value) {
      _revision = app.listRevision.value;
      _future = app.db.usageByDay(days: 1);
    }
    final scheme = Theme.of(context).colorScheme;
    final mew = MewThemeColors.of(context);
    final dark = Theme.of(context).brightness == Brightness.dark;
    return Padding(
      padding: const EdgeInsets.fromLTRB(12, 8, 12, 4),
      child: DecoratedBox(
        decoration: BoxDecoration(
          borderRadius: MewRadius.rMd,
          gradient: LinearGradient(
            begin: Alignment.topLeft,
            end: Alignment.bottomRight,
            colors: [
              Color.alphaBlend(
                Colors.white.withValues(alpha: dark ? 0.04 : 0.45),
                scheme.primaryContainer.withValues(alpha: dark ? 0.36 : 0.48),
              ),
              Color.alphaBlend(
                mew.accentGlow.withValues(alpha: dark ? 0.06 : 0.12),
                scheme.primaryContainer.withValues(alpha: dark ? 0.28 : 0.38),
              ),
            ],
          ),
          border: Border.all(color: scheme.primary.withValues(alpha: dark ? 0.24 : 0.18), width: 0.85),
          boxShadow: MewShadows.soft(context),
        ),
        child: Material(
          color: Colors.transparent,
          borderRadius: MewRadius.rMd,
          clipBehavior: Clip.antiAlias,
          child: InkWell(
            key: const ValueKey('sidebar-today-token'),
            borderRadius: MewRadius.rMd,
            hoverColor: scheme.primary.withValues(alpha: dark ? 0.10 : 0.05),
            onTap: () {
              FocusManager.instance.primaryFocus?.unfocus();
              Navigator.of(context).pushNamed('/settings/stats');
            },
            child: Padding(
              padding: const EdgeInsets.fromLTRB(16, 13, 16, 13),
              child: FutureBuilder<List<Map<String, Object?>>>(
                future: _future,
                builder: (context, snapshot) {
                  var input = 0;
                  var output = 0;
                  var cached = 0;
                  for (final row in snapshot.data ?? const <Map<String, Object?>>[]) {
                    input += (row['input'] as num?)?.toInt() ?? 0;
                    output += (row['output'] as num?)?.toInt() ?? 0;
                    cached += (row['cached'] as num?)?.toInt() ?? 0;
                  }
                  final total = input + output;
                  final cacheRate = input == 0 ? 0.0 : (cached / input).clamp(0.0, 1.0);
                  return Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Row(
                        children: [
                          Expanded(
                            child: Text(
                              t('今日 Token', 'Today’s tokens'),
                              style: Theme.of(context).textTheme.labelLarge?.copyWith(fontWeight: FontWeight.w600),
                            ),
                          ),
                          Container(
                            padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 2.5),
                            decoration: BoxDecoration(
                              color: scheme.primary.withValues(alpha: 0.12),
                              borderRadius: MewRadius.rPill,
                            ),
                            child: Text(
                              t(
                                '缓存 ${(cacheRate * 100).toStringAsFixed(1)}%',
                                'Cache ${(cacheRate * 100).toStringAsFixed(1)}%',
                              ),
                              style: Theme.of(context).textTheme.labelSmall
                                  ?.copyWith(color: scheme.primary, fontWeight: FontWeight.w600, fontSize: 10.5),
                            ),
                          ),
                        ],
                      ),
                      const SizedBox(height: 4),
                      Text(
                        statisticsNumber(total),
                        style: Theme.of(context).textTheme.titleMedium
                            ?.copyWith(fontWeight: FontWeight.w800, letterSpacing: -0.3),
                      ),
                      const SizedBox(height: 8),
                      ClipRRect(
                        borderRadius: MewRadius.rPill,
                        child: Row(
                          children: [
                            Expanded(
                              flex: input == 0 ? 1 : input,
                              child: Container(height: 7, color: scheme.primary),
                            ),
                            const SizedBox(width: 2),
                            Expanded(
                              flex: output == 0 ? 1 : output,
                              child: Container(height: 7, color: scheme.tertiary),
                            ),
                          ],
                        ),
                      ),
                      const SizedBox(height: 8),
                      Row(
                        children: [
                          Expanded(child: _usageLabel(context, scheme.primary, t('输入', 'Input'), input)),
                          Expanded(child: _usageLabel(context, scheme.tertiary, t('输出', 'Output'), output)),
                        ],
                      ),
                      const SizedBox(height: 3),
                      _usageLabel(context, scheme.secondary, t('缓存读取', 'Cache read'), cached),
                      const SizedBox(height: 8),
                      Text(
                        widget.account?.wallet == null
                            ? t(
                                '朝花余额：${widget.syncFailed ? '同步失败' : '未同步'}',
                                'ZhaoHua balance: ${widget.syncFailed ? 'sync failed' : 'not synced'}',
                              )
                            : t('朝花余额：${widget.account!.wallet}', 'ZhaoHua balance: ${widget.account!.wallet}'),
                        key: const ValueKey('zhaohua-wallet-sidebar'),
                        style: Theme.of(context).textTheme.labelSmall,
                      ),
                      Text(
                        widget.account?.today == null
                            ? t(
                                '今日实付：${widget.syncFailed ? '同步失败' : '未同步'}',
                                'Today charged: ${widget.syncFailed ? 'sync failed' : 'not synced'}',
                              )
                            : t('今日实付：${widget.account!.today}', 'Today charged: ${widget.account!.today}'),
                        key: const ValueKey('zhaohua-today-sidebar'),
                        style: Theme.of(context).textTheme.labelSmall,
                      ),
                    ],
                  );
                },
              ),
            ),
          ),
        ),
      ),
    );
  }

  Widget _usageLabel(BuildContext context, Color color, String label, int value) => Row(
    children: [
      Container(
        width: 7,
        height: 7,
        decoration: BoxDecoration(color: color, shape: BoxShape.circle),
      ),
      const SizedBox(width: 5),
      Text('$label  ${statisticsNumber(value)}', style: Theme.of(context).textTheme.labelSmall),
    ],
  );
}

enum _FolderMenuAction { rename, delete }

class SidebarChatToolbar extends StatelessWidget {
  const SidebarChatToolbar({
    super.key,
    required this.folders,
    required this.selectedFolderId,
    required this.sortByCreation,
    required this.onNewFolder,
    required this.onSelectFolder,
    required this.onRenameFolder,
    required this.onDeleteFolder,
    required this.onSortChanged,
  });

  final List<ChatFolder> folders;
  final String? selectedFolderId;
  final bool sortByCreation;
  final VoidCallback onNewFolder;
  final ValueChanged<String?> onSelectFolder;
  final ValueChanged<ChatFolder> onRenameFolder;
  final ValueChanged<ChatFolder> onDeleteFolder;
  final ValueChanged<bool> onSortChanged;

  @override
  Widget build(BuildContext context) {
    return Padding(
      padding: const EdgeInsets.fromLTRB(12, 10, 6, 6),
      child: Row(
        children: [
          Expanded(
            child: SingleChildScrollView(
              scrollDirection: Axis.horizontal,
              child: Row(
                children: [
                  _folderChip(context, null, t('聊天', 'Chats')),
                  for (final folder in folders) _folderChip(context, folder, folder.name),
                  TextButton.icon(
                    key: const ValueKey('sidebar-new-folder'),
                    style: TextButton.styleFrom(
                      shape: const StadiumBorder(),
                      padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 6),
                      visualDensity: VisualDensity.compact,
                    ),
                    onPressed: onNewFolder,
                    icon: const Icon(Icons.create_new_folder_outlined, size: 18),
                    label: Text(t('新建', 'New')),
                  ),
                ],
              ),
            ),
          ),
          MewPopupMenuButton<bool>(
            key: const ValueKey('sidebar-sort'),
            tooltip: t('聊天记录排序', 'Sort conversations'),
            title: t('聊天记录排序', 'Sort conversations'),
            selectedValue: sortByCreation,
            onSelected: onSortChanged,
            icon: const Icon(Icons.sort_rounded, size: 21),
            options: [
              MewDropdownOption(value: false, label: t('按更新时间', 'By update time'), icon: Icons.update_rounded),
              MewDropdownOption(value: true, label: t('按创建时间', 'By creation time'), icon: Icons.schedule_rounded),
            ],
          ),
        ],
      ),
    );
  }

  Widget _folderChip(BuildContext context, ChatFolder? folder, String label) {
    final scheme = Theme.of(context).colorScheme;
    final dark = Theme.of(context).brightness == Brightness.dark;
    final selected = selectedFolderId == folder?.id;
    final disableAnim = MediaQuery.disableAnimationsOf(context);
    return Padding(
      padding: const EdgeInsets.only(right: 5),
      child: Builder(
        builder: (chipContext) => InkWell(
          key: folder == null ? const ValueKey('sidebar-chat-tab') : ValueKey('sidebar-folder-${folder.id}'),
          borderRadius: MewRadius.rPill,
          hoverColor: scheme.primary.withValues(alpha: dark ? 0.12 : 0.06),
          onTap: () => onSelectFolder(folder?.id),
          onLongPress: folder == null ? null : () => unawaited(_folderMenu(chipContext, folder)),
          child: AnimatedContainer(
            duration: disableAnim ? Duration.zero : const Duration(milliseconds: 180),
            curve: Curves.easeOutCubic,
            padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 8),
            decoration: BoxDecoration(
              color: selected ? scheme.secondaryContainer : Colors.transparent,
              borderRadius: MewRadius.rPill,
              border: Border.all(
                color: selected ? scheme.primary.withValues(alpha: 0.25) : Colors.transparent,
                width: 0.8,
              ),
            ),
            child: Text(
              label,
              style: TextStyle(
                color: selected ? scheme.onSecondaryContainer : scheme.onSurfaceVariant,
                fontWeight: selected ? FontWeight.w700 : FontWeight.w600,
                fontSize: 13.5,
              ),
            ),
          ),
        ),
      ),
    );
  }

  Future<void> _folderMenu(BuildContext chipContext, ChatFolder folder) async {
    final action = await showAnchoredPopoverMenu<_FolderMenuAction>(
      chipContext,
      anchorRect: anchorRectOf(chipContext),
      menuKey: const ValueKey('sidebar-folder-popover'),
      actions: [
        CompactPopoverAction(
          value: _FolderMenuAction.rename,
          icon: Icons.edit_outlined,
          label: t('重命名文件夹', 'Rename folder'),
        ),
        CompactPopoverAction(
          value: _FolderMenuAction.delete,
          icon: Icons.delete_outline_rounded,
          label: t('删除文件夹', 'Delete folder'),
          destructive: true,
          dividerBefore: true,
        ),
      ],
    );
    if (action == _FolderMenuAction.rename) {
      onRenameFolder(folder);
    } else if (action == _FolderMenuAction.delete) {
      onDeleteFolder(folder);
    }
  }
}

class SidebarBottomActions extends StatelessWidget {
  const SidebarBottomActions({super.key, required this.onNavigate, this.bookmarksCount = 0});

  final ValueChanged<String> onNavigate;
  final int bookmarksCount;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final mew = MewThemeColors.of(context);
    final dark = Theme.of(context).brightness == Brightness.dark;
    final entries = [
      (Icons.translate_rounded, t('翻译', 'Translate'), '/translator', 'translator'),
      (Icons.auto_awesome_rounded, t('绘图', 'Images'), '/imagegen', 'images'),
      (Icons.bookmarks_outlined, MewL10n.bookmarksTitle, '/favorites', 'favorites'),
      (Icons.history_rounded, t('历史', 'History'), '/history', 'history'),
      (Icons.settings_outlined, t('设置', 'Settings'), '/settings', 'settings'),
    ];
    return SafeArea(
      top: false,
      child: Padding(
        padding: const EdgeInsets.fromLTRB(10, 8, 10, 10),
        child: Row(
          children: [
            for (final entry in entries)
              Expanded(
                child: Center(
                  child: Stack(
                    clipBehavior: Clip.none,
                    children: [
                      IconButton.filledTonal(
                        key: ValueKey('sidebar-nav-${entry.$4}'),
                        tooltip: entry.$2,
                        style: IconButton.styleFrom(
                          shape: RoundedRectangleBorder(
                            borderRadius: MewRadius.rPill,
                            side: BorderSide(color: mew.cardBorder.withValues(alpha: dark ? 0.72 : 0.78), width: 0.75),
                          ),
                          backgroundColor: Color.alphaBlend(
                            Colors.white.withValues(alpha: dark ? 0.03 : 0.35),
                            scheme.secondaryContainer.withValues(alpha: dark ? 0.85 : 0.92),
                          ),
                          hoverColor: scheme.primary.withValues(alpha: dark ? 0.16 : 0.09),
                        ),
                        onPressed: () => onNavigate(entry.$3),
                        icon: Icon(entry.$1, size: 20.5),
                      ),
                      if (entry.$4 == 'favorites' && bookmarksCount > 0)
                        Positioned(
                          right: 2,
                          top: 2,
                          child: IgnorePointer(
                            child: Container(
                              constraints: const BoxConstraints(minWidth: 16),
                              height: 16,
                              padding: const EdgeInsets.symmetric(horizontal: 4),
                              alignment: Alignment.center,
                              decoration: BoxDecoration(
                                color: scheme.primary,
                                borderRadius: MewRadius.rPill,
                                border: Border.all(color: scheme.surface, width: 1.4),
                              ),
                              child: Text(
                                bookmarksCount > 99 ? '99+' : '$bookmarksCount',
                                style: Theme.of(context).textTheme.labelSmall?.copyWith(
                                  color: scheme.onPrimary,
                                  fontSize: 9.5,
                                  height: 1,
                                  fontWeight: FontWeight.w700,
                                ),
                              ),
                            ),
                          ),
                        ),
                    ],
                  ),
                ),
              ),
          ],
        ),
      ),
    );
  }
}
