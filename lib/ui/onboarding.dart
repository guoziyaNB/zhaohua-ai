import 'dart:async';
import 'dart:math' as math;

import 'package:flutter/material.dart';
import 'package:flutter/rendering.dart';
import 'package:flutter/services.dart';
import 'package:provider/provider.dart';
import 'package:url_launcher/url_launcher.dart';

import '../ai/factory.dart';
import '../ai/model_registry.dart';
import '../ai/provider_config.dart';
import '../core/i18n.dart';
import '../data/defaults.dart';
import '../data/provider_branding.dart';
import '../state/settings_store.dart';
import '../work/work.dart';
import 'theme.dart';
import 'widgets/common.dart';
import 'widgets/motion.dart';
import 'work/work_ssh_deploy_sheet.dart';

enum _Density { compact, regular, spacious }

_Density _densityFor(double maxHeight) {
  if (maxHeight < 620) return _Density.compact;
  if (maxHeight <= 780) return _Density.regular;
  return _Density.spacious;
}

/// First-run flow: brand identity → cloud agents & open-source ecosystem → 朝花 AI gateway setup.
class OnboardingPage extends StatefulWidget {
  const OnboardingPage({super.key});

  @override
  State<OnboardingPage> createState() => _OnboardingPageState();
}

class _OnboardingPageState extends State<OnboardingPage> {
  static const _repoUrl = 'https://github.com/mizaawa/mewhub';
  static const _fallbackModels = [
    'gpt-5.1',
    'claude-sonnet-4-5',
    'gemini-2.5-pro',
    'grok-4',
    'deepseek-chat',
    'deepseek-reasoner',
  ];

  final _pages = PageController();
  final _key = TextEditingController();
  final _keyFocus = FocusNode();
  final _zhaohuaFieldBoxKey = GlobalKey();
  final _zhaohuaStartBoxKey = GlobalKey();
  int _page = 0;
  bool _hasKey = false;
  bool _busy = false;
  bool _obscureKey = true;

  @override
  void initState() {
    super.initState();
    _key.addListener(_handleKeyChanged);
    _keyFocus.addListener(_handleFocusChanged);
  }

  @override
  void dispose() {
    _key.removeListener(_handleKeyChanged);
    _keyFocus.removeListener(_handleFocusChanged);
    _pages.dispose();
    _key.dispose();
    _keyFocus.dispose();
    super.dispose();
  }

  void _handleKeyChanged() {
    final nextHasKey = _key.text.trim().isNotEmpty;
    if (nextHasKey != _hasKey && mounted) {
      setState(() => _hasKey = nextHasKey);
    }
  }

  void _handleFocusChanged() {
    if (mounted) setState(() {});
  }

  void _finish() => context.read<SettingsStore>().update((s) => s.copyWith(onboarded: true));

  void _goToPage(int index) {
    final target = index.clamp(0, 2);
    if (target != 2) _keyFocus.unfocus();
    final duration = MewMotion.duration(context, MewMotion.emphasized);
    if (duration == Duration.zero) {
      _pages.jumpToPage(target);
    } else {
      unawaited(_pages.animateToPage(target, duration: duration, curve: MewMotion.decelerate));
    }
  }

  void _back() {
    if (_page <= 0) return;
    _goToPage(_page - 1);
  }

  Future<void> _openExternal(String rawUrl, {required String errorLabel}) async {
    try {
      final opened = await launchUrl(Uri.parse(rawUrl), mode: LaunchMode.externalApplication);
      if (!opened && mounted) toast(context, errorLabel, error: true);
    } catch (_) {
      if (mounted) toast(context, errorLabel, error: true);
    }
  }

  Future<void> _pasteKey() async {
    final data = await Clipboard.getData(Clipboard.kTextPlain);
    final text = data?.text?.trim() ?? '';
    if (!mounted) return;
    if (text.isEmpty) {
      toast(context, t('剪贴板为空', 'Clipboard is empty'));
      return;
    }
    _key.value = TextEditingValue(
      text: text,
      selection: TextSelection.collapsed(offset: text.length),
    );
  }

  Future<void> _activateZhaoHua() async {
    final apiKey = _key.text.trim();
    if (apiKey.isEmpty || _busy) return;
    _keyFocus.unfocus();
    setState(() => _busy = true);

    final store = context.read<SettingsStore>();
    final zhaohuaTpl = store.value.providers.firstWhere((p) => p.id == zhaohuaProviderId, orElse: zhaohuaProvider);
    var p = zhaohuaTpl.copyWith(apiKey: apiKey, baseUrl: zhaohuaBaseUrl, enabled: true);

    var usedFallback = false;
    try {
      final remote = await providerFor(p).listModels().timeout(const Duration(seconds: 10));
      final chatLike = remote.where((r) => ModelRegistry.guess(r.id).type == ModelType.chat).take(60).toList();
      if (chatLike.isNotEmpty) {
        final existing = p.models.map((m) => m.modelId).toSet();
        p = p.copyWith(
          models: [
            ...p.models.where((m) => remote.any((r) => r.id == m.modelId) || remote.length < 3),
            for (final r in chatLike)
              if (!existing.contains(r.id)) ModelRegistry.guess(r.id, displayName: r.name),
          ],
        );
      } else {
        usedFallback = true;
      }
    } catch (e) {
      usedFallback = true;
      if (mounted) {
        toast(
          context,
          t('无法拉取在线模型，已载入精选预设：$e', 'Could not fetch live models; loaded curated presets: $e'),
          error: true,
        );
      }
    }

    if (usedFallback) {
      final existing = p.models.map((m) => m.modelId).toSet();
      p = p.copyWith(
        models: [
          ...p.models,
          for (final id in _fallbackModels)
            if (!existing.contains(id)) ModelRegistry.guess(id),
        ],
      );
    }

    store.upsertProvider(p);
    final firstChat = p.models.where((m) => m.type == ModelType.chat).firstOrNull;
    if (firstChat != null) {
      store.update((s) {
        final current = s.chatModelId;
        final exists = current != null && s.providers.any((prov) => prov.models.any((m) => m.id == current));
        return exists ? s : s.copyWith(chatModelId: firstChat.id);
      });
    }

    if (!mounted) return;
    setState(() => _busy = false);
    _finish();
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final reduce = MewMotion.reduceMotion(context);

    return PopScope(
      canPop: _page == 0 && !_busy && !_keyFocus.hasFocus,
      onPopInvokedWithResult: (didPop, _) {
        if (didPop || _busy) return;
        if (_keyFocus.hasFocus) {
          _keyFocus.unfocus();
          return;
        }
        if (_page > 0) _back();
      },
      child: Scaffold(
        resizeToAvoidBottomInset: false,
        body: AmbientBackground(
          intensity: 1.35,
          child: SafeArea(
            child: Column(
              children: [
                SizedBox(
                  height: 52,
                  child: Padding(
                    padding: const EdgeInsets.symmetric(horizontal: 16),
                    child: Row(
                      children: [
                        AnimatedOpacity(
                          opacity: _page > 0 ? 1 : 0,
                          duration: MewMotion.duration(context, MewMotion.fast),
                          child: IgnorePointer(
                            ignoring: _page == 0,
                            child: MewIconButton(
                              key: const ValueKey('onboarding-back-btn'),
                              icon: Icons.arrow_back_rounded,
                              onTap: _back,
                              tooltip: t('返回', 'Back'),
                              size: 38,
                              iconSize: 19,
                            ),
                          ),
                        ),
                        const Spacer(),
                        if (_page == 2)
                          TextButton(
                            key: const ValueKey('onboarding-skip-btn'),
                            onPressed: _busy ? null : _finish,
                            style: TextButton.styleFrom(
                              foregroundColor: scheme.onSurfaceVariant,
                              padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 8),
                              minimumSize: const Size(0, 36),
                            ),
                            child: Text(t('跳过', 'Skip')),
                          ),
                      ],
                    ),
                  ),
                ),
                Expanded(
                  child: PageView(
                    controller: _pages,
                    physics: const NeverScrollableScrollPhysics(),
                    onPageChanged: (i) {
                      if (i != 2) _keyFocus.unfocus();
                      setState(() => _page = i);
                    },
                    children: [
                      _buildBrandPage(context),
                      _buildCapabilitiesPage(context),
                      _buildZhaoHuaGatewayPage(context),
                    ],
                  ),
                ),
                Padding(
                  padding: const EdgeInsets.only(top: 8, bottom: 16),
                  child: Row(
                    mainAxisAlignment: MainAxisAlignment.center,
                    children: [
                      for (var i = 0; i < 3; i++)
                        AnimatedContainer(
                          duration: reduce ? Duration.zero : MewMotion.standard,
                          curve: MewMotion.decelerate,
                          margin: const EdgeInsets.symmetric(horizontal: 4),
                          width: _page == i ? 24 : 7,
                          height: 7,
                          decoration: BoxDecoration(
                            color: _page == i ? scheme.primary : scheme.outline.withValues(alpha: 0.42),
                            borderRadius: MewRadius.rPill,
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

  Widget _pageFrame(
    BuildContext context, {
    required Widget Function(BuildContext context, _Density density, bool allowScroll, double maxHeight) builder,
  }) {
    return LayoutBuilder(
      builder: (context, constraints) {
        final maxHeight = constraints.maxHeight;
        final density = _densityFor(maxHeight);
        final allowScroll = maxHeight < 430;
        final hPad = density == _Density.compact ? 20.0 : 24.0;
        final vPad = switch (density) {
          _Density.compact => 6.0,
          _Density.regular => 14.0,
          _Density.spacious => 24.0,
        };

        final body = Center(
          child: ConstrainedBox(
            constraints: const BoxConstraints(maxWidth: 500),
            child: Padding(
              padding: EdgeInsets.symmetric(horizontal: hPad, vertical: vPad),
              child: builder(context, density, allowScroll, maxHeight - vPad * 2),
            ),
          ),
        );

        if (allowScroll) {
          return SingleChildScrollView(physics: const ClampingScrollPhysics(), child: body);
        }
        return body;
      },
    );
  }

  Widget _buildBrandPage(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.resolve(theme);
    final dark = theme.brightness == Brightness.dark;
    final reduce = MewMotion.reduceMotion(context);

    return _pageFrame(
      context,
      builder: (context, density, allowScroll, innerHeight) {
        final compact = density == _Density.compact;
        final spacious = density == _Density.spacious;
        final showMotto = !compact && innerHeight >= 560;
        final stageSize = switch (density) {
          _Density.compact => 84.0,
          _Density.regular => 126.0,
          _Density.spacious => 140.0,
        };
        final medallionSize = switch (density) {
          _Density.compact => 62.0,
          _Density.regular => 86.0,
          _Density.spacious => 96.0,
        };
        final squircleRadius = compact ? 36.0 : 52.0;
        final medallionShape = ContinuousRectangleBorder(
          borderRadius: BorderRadius.circular(squircleRadius),
          side: BorderSide(
            color: dark ? Colors.white.withValues(alpha: 0.14) : Colors.white.withValues(alpha: 0.92),
            width: 1.1,
          ),
        );
        final sectionGap = switch (density) {
          _Density.compact => 12.0,
          _Density.regular => 22.0,
          _Density.spacious => 28.0,
        };
        final bentoGap = compact ? 8.0 : 10.0;
        final ctaHeight = compact ? 48.0 : 52.0;

        final emblemStage = SizedBox(
          width: stageSize,
          height: stageSize,
          child: Stack(
            alignment: Alignment.center,
            children: [
              Container(
                width: stageSize,
                height: stageSize,
                decoration: BoxDecoration(
                  shape: BoxShape.circle,
                  gradient: RadialGradient(
                    colors: [
                      scheme.primary.withValues(alpha: dark ? 0.24 : 0.16),
                      scheme.primary.withValues(alpha: dark ? 0.08 : 0.05),
                      scheme.primary.withValues(alpha: 0.0),
                    ],
                    stops: const [0.0, 0.52, 1.0],
                  ),
                ),
              ),
              SizedBox(
                width: stageSize,
                height: stageSize,
                child: CustomPaint(
                  painter: _BrandOrbitPainter(primary: scheme.primary, border: mew.cardBorder, dark: dark),
                ),
              ),
              Container(
                width: medallionSize,
                height: medallionSize,
                decoration: ShapeDecoration(
                  shape: medallionShape,
                  gradient: LinearGradient(
                    begin: Alignment.topLeft,
                    end: Alignment.bottomRight,
                    colors: dark
                        ? const [Color(0xFF302820), Color(0xFF221C17), Color(0xFF1A1511)]
                        : const [Color(0xFFFFFFFF), Color(0xFFFCF6EE), Color(0xFFF2E5D5)],
                  ),
                  shadows: [
                    BoxShadow(
                      color: scheme.primary.withValues(alpha: dark ? 0.30 : 0.18),
                      blurRadius: 26,
                      offset: const Offset(0, 10),
                    ),
                    BoxShadow(
                      color: mew.shadowColor.withValues(alpha: dark ? 0.32 : 0.08),
                      blurRadius: 10,
                      offset: const Offset(0, 3),
                    ),
                  ],
                ),
                child: ClipPath(
                  clipper: ShapeBorderClipper(
                    shape: ContinuousRectangleBorder(borderRadius: BorderRadius.circular(squircleRadius)),
                  ),
                  child: Transform.scale(
                    scale: 1.22,
                    child: Image.asset(
                      'assets/images/icon_fg.png',
                      width: medallionSize,
                      height: medallionSize,
                      filterQuality: FilterQuality.high,
                    ),
                  ),
                ),
              ),
            ],
          ),
        );

        final editionPill = Container(
          padding: EdgeInsets.symmetric(horizontal: 11, vertical: compact ? 3.5 : 4.5),
          decoration: BoxDecoration(
            color: scheme.primary.withValues(alpha: dark ? 0.14 : 0.08),
            borderRadius: MewRadius.rPill,
            border: Border.all(color: scheme.primary.withValues(alpha: dark ? 0.30 : 0.20), width: 0.8),
          ),
          child: Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              Container(
                width: 5,
                height: 5,
                decoration: BoxDecoration(
                  color: scheme.primary,
                  shape: BoxShape.circle,
                  boxShadow: [BoxShadow(color: scheme.primary.withValues(alpha: dark ? 0.55 : 0.40), blurRadius: 6)],
                ),
              ),
              const SizedBox(width: 6),
              Flexible(
                child: Text(
                  t('旗舰对话 · 云端编程 · 隐私主权', 'AI CHAT · CLOUD AGENTS · LOCAL-FIRST'),
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: theme.textTheme.labelSmall?.copyWith(
                    fontSize: 10.5,
                    fontWeight: FontWeight.w700,
                    letterSpacing: 0.6,
                    color: scheme.primary,
                    height: 1.15,
                  ),
                ),
              ),
            ],
          ),
        );

        final wordmarkStyle = theme.textTheme.displaySmall?.copyWith(
          fontSize: compact ? 30 : (spacious ? 40 : 35),
          fontWeight: FontWeight.w800,
          letterSpacing: -1.2,
          height: 1.1,
          color: scheme.onSurface,
        );

        Widget buildMonoTag(String label, Color accent) {
          final fg = dark ? Color.lerp(accent, Colors.white, 0.24)! : accent;
          return Container(
            padding: EdgeInsets.symmetric(horizontal: compact ? 6.5 : 8, vertical: compact ? 2.5 : 3),
            decoration: BoxDecoration(
              color: accent.withValues(alpha: dark ? 0.16 : 0.09),
              borderRadius: MewRadius.rPill,
              border: Border.all(color: accent.withValues(alpha: dark ? 0.28 : 0.18), width: 0.7),
            ),
            child: Text(
              label,
              maxLines: 1,
              style: theme.textTheme.labelSmall?.copyWith(
                fontSize: compact ? 9.5 : 10,
                fontWeight: FontWeight.w700,
                letterSpacing: 0.5,
                color: fg,
                height: 1.1,
                fontFeatures: const [FontFeature.tabularFigures()],
              ),
            ),
          );
        }

        final featuredBento = Container(
          padding: EdgeInsets.symmetric(horizontal: compact ? 13 : 16, vertical: compact ? 11 : 14),
          decoration: ShapeDecoration(
            shape: ContinuousRectangleBorder(
              borderRadius: BorderRadius.circular(compact ? 30 : 38),
              side: BorderSide(color: scheme.primary.withValues(alpha: dark ? 0.28 : 0.18), width: 0.9),
            ),
            gradient: LinearGradient(
              begin: Alignment.topLeft,
              end: Alignment.bottomRight,
              colors: [
                mew.elevatedSurface,
                Color.alphaBlend(scheme.primary.withValues(alpha: dark ? 0.10 : 0.055), mew.cardSurface),
              ],
            ),
            shadows: MewShadows.soft(context),
          ),
          child: Row(
            children: [
              IconBadge(
                Icons.auto_awesome_rounded,
                color: scheme.primary,
                size: compact ? 34 : 38,
                iconSize: compact ? 17 : 19,
                radius: compact ? 11 : 13,
              ),
              SizedBox(width: compact ? 11 : 13),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Row(
                      children: [
                        Expanded(
                          child: Text(
                            t('多模态灵动对话', 'Multimodal Fluid Chat'),
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: theme.textTheme.titleSmall?.copyWith(
                              color: scheme.onSurface,
                              fontWeight: FontWeight.w700,
                              letterSpacing: -0.2,
                            ),
                          ),
                        ),
                        const SizedBox(width: 8),
                        buildMonoTag(t('流式 · 分支', 'STREAM · TREE'), scheme.primary),
                      ],
                    ),
                    const SizedBox(height: 3),
                    Text(
                      t('思考链透视 · 消息分支树 · 联网与函数绘图', 'Live reasoning · Branch trees · Search & plots'),
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: theme.textTheme.bodySmall?.copyWith(color: scheme.onSurfaceVariant, height: 1.3),
                    ),
                  ],
                ),
              ),
            ],
          ),
        );

        Widget miniBentoCard({
          required IconData icon,
          required Color accent,
          required String tag,
          required String title,
          required String subtitle,
        }) {
          return Container(
            padding: EdgeInsets.symmetric(horizontal: compact ? 12 : 14, vertical: compact ? 10 : 13),
            decoration: ShapeDecoration(
              shape: ContinuousRectangleBorder(
                borderRadius: BorderRadius.circular(compact ? 28 : 34),
                side: BorderSide(color: accent.withValues(alpha: dark ? 0.26 : 0.18), width: 0.85),
              ),
              gradient: LinearGradient(
                begin: Alignment.topLeft,
                end: Alignment.bottomRight,
                colors: [
                  mew.cardSurface,
                  Color.alphaBlend(accent.withValues(alpha: dark ? 0.09 : 0.045), mew.cardSurface),
                ],
              ),
              shadows: dark ? null : MewShadows.soft(context),
            ),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Row(
                  children: [
                    IconBadge(icon, color: accent, size: compact ? 30 : 34, iconSize: compact ? 15 : 17, radius: 10),
                    const Spacer(),
                    buildMonoTag(tag, accent),
                  ],
                ),
                SizedBox(height: compact ? 7 : 10),
                Text(
                  title,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: theme.textTheme.titleSmall?.copyWith(
                    color: scheme.onSurface,
                    fontWeight: FontWeight.w700,
                    letterSpacing: -0.2,
                  ),
                ),
                const SizedBox(height: 2),
                Text(
                  subtitle,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: theme.textTheme.bodySmall?.copyWith(color: scheme.onSurfaceVariant, height: 1.25),
                ),
              ],
            ),
          );
        }

        return Column(
          mainAxisSize: allowScroll ? MainAxisSize.min : MainAxisSize.max,
          children: [
            if (!allowScroll) const Spacer(flex: 3),
            if (reduce)
              emblemStage
            else
              TweenAnimationBuilder<double>(
                tween: Tween(begin: 0, end: 1),
                duration: const Duration(milliseconds: 620),
                curve: MewMotion.spring,
                builder: (context, v, child) => Opacity(
                  opacity: v.clamp(0.0, 1.0),
                  child: Transform.scale(scale: 0.88 + 0.12 * v, child: child),
                ),
                child: emblemStage,
              ),
            SizedBox(height: compact ? 10 : (spacious ? 18 : 14)),
            EntranceFx(index: 1, child: editionPill),
            SizedBox(height: compact ? 5 : 8),
            EntranceFx(index: 1, child: Text(t('朝花 AI', 'ZhaoHua AI'), style: wordmarkStyle)),
            SizedBox(height: compact ? 4 : 5),
            EntranceFx(
              index: 2,
              child: Text(
                t('全平台 AI 对话与云端编程工作台', 'All-Platform AI Chat & Cloud Coding Studio'),
                textAlign: TextAlign.center,
                maxLines: 2,
                overflow: TextOverflow.ellipsis,
                style: (compact ? theme.textTheme.bodyMedium : theme.textTheme.titleMedium)?.copyWith(
                  color: scheme.onSurfaceVariant,
                  fontWeight: FontWeight.w500,
                  height: 1.32,
                ),
              ),
            ),
            if (showMotto) ...[
              const SizedBox(height: 6),
              EntranceFx(
                index: 2,
                child: Text(
                  t('将灵动思考与远端工程，凝练于一处静谧空间', 'Fluid reasoning and remote engineering in one quiet space'),
                  textAlign: TextAlign.center,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: theme.textTheme.bodySmall?.copyWith(
                    color: scheme.onSurfaceVariant.withValues(alpha: 0.78),
                    height: 1.3,
                  ),
                ),
              ),
            ],
            SizedBox(height: sectionGap),
            EntranceFx(
              index: 3,
              child: Column(
                children: [
                  featuredBento,
                  SizedBox(height: bentoGap),
                  Row(
                    children: [
                      Expanded(
                        child: miniBentoCard(
                          icon: Icons.terminal_rounded,
                          accent: mew.accentPartner,
                          tag: 'SSH',
                          title: t('云端编程双模', 'Cloud Coding'),
                          subtitle: t('远端 Agent 随时协同', 'Remote AI workspace'),
                        ),
                      ),
                      SizedBox(width: bentoGap),
                      Expanded(
                        child: miniBentoCard(
                          icon: Icons.shield_outlined,
                          accent: mew.success,
                          tag: 'E2EE',
                          title: t('本机隐私主权', 'Local-First'),
                          subtitle: t('钥匙串加密与云同步', 'Keychain & WebDAV'),
                        ),
                      ),
                    ],
                  ),
                ],
              ),
            ),
            if (allowScroll) SizedBox(height: sectionGap) else const Spacer(flex: 4),
            EntranceFx(
              index: 4,
              child: DecoratedBox(
                decoration: BoxDecoration(
                  borderRadius: MewRadius.rPill,
                  boxShadow: [
                    BoxShadow(
                      color: scheme.primary.withValues(alpha: dark ? 0.28 : 0.22),
                      blurRadius: 20,
                      offset: const Offset(0, 7),
                    ),
                  ],
                ),
                child: SizedBox(
                  width: double.infinity,
                  child: FilledButton(
                    key: const ValueKey('onboarding-next-0'),
                    onPressed: () => _goToPage(1),
                    style: FilledButton.styleFrom(minimumSize: Size.fromHeight(ctaHeight)),
                    child: Row(
                      mainAxisAlignment: MainAxisAlignment.center,
                      children: [
                        Flexible(
                          child: Text(t('探索核心特性', 'Explore Features'), maxLines: 1, overflow: TextOverflow.ellipsis),
                        ),
                        const SizedBox(width: 6),
                        const Icon(Icons.arrow_forward_rounded, size: 18),
                      ],
                    ),
                  ),
                ),
              ),
            ),
          ],
        );
      },
    );
  }

  Widget _buildCapabilitiesPage(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.resolve(theme);
    final dark = theme.brightness == Brightness.dark;

    final agents = [
      (WorkDeployAgent.codex, 'Codex CLI', ':8443'),
      (WorkDeployAgent.claude, 'Claude Code', ':8445'),
      (WorkDeployAgent.opencode, 'OpenCode', ':8447'),
    ];

    final highlights = [
      t('SSH 一键部署服务端', 'One-click SSH deploy'),
      t('X25519 端到端加密传输', 'X25519 E2EE transport'),
      t('实时项目变更 Diff 审阅', 'Live Diff review'),
      t('L0–L3 安全审批与多智能体 Ultra 协作', 'L0–L3 approvals & Ultra swarm'),
    ];

    final githubTint = workDeployAgentColor(context, WorkDeployAgent.codex);
    final capabilities = [
      (
        Icons.account_tree_outlined,
        scheme.primary,
        t('全协议对话树', 'All-Protocol Threads'),
        t('Responses / Claude / Gemini · 消息分支与收藏', 'Responses / Claude / Gemini · Branch & star'),
      ),
      (
        Icons.extension_outlined,
        mew.accentPartner,
        t('MCP 与工具链', 'MCP & Toolchain'),
        t('远程 MCP 扩展 · 实时搜索 · 函数/空间绘图', 'Remote MCP · Search · Function & 3D plots'),
      ),
      (
        Icons.merge_type_rounded,
        githubTint,
        t('GitHub 深度协同', 'GitHub Integration'),
        t('远端仓库克隆 · 分支管理 · 一键创建 PR', 'Clone repos · Branches · One-tap PRs'),
      ),
      (
        Icons.cloud_done_outlined,
        mew.success,
        t('全平台云同步', 'Cross-Platform Sync'),
        t('Android / iOS / 桌面端 · WebDAV 选择性备份', 'Android / iOS / Desktop · WebDAV backup'),
      ),
    ];

    return _pageFrame(
      context,
      builder: (context, density, allowScroll, innerHeight) {
        final compact = density == _Density.compact;
        final spacious = density == _Density.spacious;
        final gap = switch (density) {
          _Density.compact => 10.0,
          _Density.regular => 14.0,
          _Density.spacious => 18.0,
        };
        final gridGap = compact ? 8.0 : 10.0;
        final tilePad = EdgeInsets.symmetric(horizontal: compact ? 10 : 13, vertical: compact ? 9 : 12);

        Widget capabilityTile((IconData, Color, String, String) item) {
          return Container(
            padding: tilePad,
            decoration: BoxDecoration(
              color: mew.cardSurface,
              borderRadius: compact ? MewRadius.rSm : MewRadius.rMd,
              border: Border.all(color: mew.cardBorder.withValues(alpha: dark ? 0.85 : 0.9), width: 0.85),
              boxShadow: dark ? null : MewShadows.soft(context),
            ),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Row(
                  children: [
                    Icon(
                      item.$1,
                      size: compact ? 15 : 17,
                      color: dark ? Color.lerp(item.$2, Colors.white, 0.2)! : item.$2,
                    ),
                    const SizedBox(width: 6),
                    Expanded(
                      child: Text(
                        item.$3,
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: (compact ? theme.textTheme.labelMedium : theme.textTheme.titleSmall)?.copyWith(
                          fontWeight: FontWeight.w700,
                          color: scheme.onSurface,
                          letterSpacing: -0.15,
                        ),
                      ),
                    ),
                  ],
                ),
                SizedBox(height: compact ? 3 : 5),
                Text(
                  item.$4,
                  maxLines: compact ? 1 : 2,
                  overflow: TextOverflow.ellipsis,
                  style: theme.textTheme.labelSmall?.copyWith(
                    color: scheme.onSurfaceVariant,
                    fontWeight: FontWeight.w400,
                    height: 1.32,
                  ),
                ),
              ],
            ),
          );
        }

        final heroCard = MewCard(
          borderRadius: compact ? MewRadius.rLg : MewRadius.rXl,
          color: Color.alphaBlend(scheme.primary.withValues(alpha: dark ? 0.08 : 0.035), mew.elevatedSurface),
          borderColor: scheme.primary.withValues(alpha: dark ? 0.28 : 0.20),
          padding: EdgeInsets.all(compact ? 12 : (spacious ? 18 : 15)),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Row(
                children: [
                  Expanded(
                    child: Text(
                      t('云端三大编程引擎', 'Cloud Coding Agents'),
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: (compact ? theme.textTheme.titleSmall : theme.textTheme.titleMedium)?.copyWith(
                        fontWeight: FontWeight.w800,
                        letterSpacing: -0.25,
                        color: scheme.onSurface,
                      ),
                    ),
                  ),
                  const SizedBox(width: 8),
                  MewPillBadge(
                    label: t('双模协同', 'SSH + E2EE'),
                    icon: Icons.verified_user_outlined,
                    color: scheme.primary,
                    compact: true,
                  ),
                ],
              ),
              SizedBox(height: compact ? 8 : 12),
              Row(
                children: [
                  for (var i = 0; i < agents.length; i++) ...[
                    if (i > 0) SizedBox(width: compact ? 6 : 8),
                    Expanded(
                      child: Builder(
                        builder: (context) {
                          final agent = agents[i].$1;
                          final color = workDeployAgentColor(context, agent);
                          return Container(
                            padding: EdgeInsets.symmetric(horizontal: compact ? 6 : 8, vertical: compact ? 7 : 10),
                            decoration: BoxDecoration(
                              color: color.withValues(alpha: dark ? 0.14 : 0.075),
                              borderRadius: MewRadius.rXs,
                              border: Border.all(color: color.withValues(alpha: dark ? 0.30 : 0.20), width: 0.8),
                            ),
                            child: Column(
                              children: [
                                Icon(workDeployAgentIcon(agent), size: compact ? 16 : 19, color: color),
                                SizedBox(height: compact ? 3 : 5),
                                Text(
                                  agents[i].$2,
                                  maxLines: 1,
                                  overflow: TextOverflow.ellipsis,
                                  style: theme.textTheme.labelSmall?.copyWith(
                                    color: scheme.onSurface,
                                    fontWeight: FontWeight.w700,
                                    letterSpacing: -0.1,
                                  ),
                                ),
                                const SizedBox(height: 1),
                                Text(
                                  agents[i].$3,
                                  maxLines: 1,
                                  style: theme.textTheme.labelSmall?.copyWith(
                                    color: color,
                                    fontSize: 10.5,
                                    fontWeight: FontWeight.w600,
                                    fontFeatures: const [FontFeature.tabularFigures()],
                                  ),
                                ),
                              ],
                            ),
                          );
                        },
                      ),
                    ),
                  ],
                ],
              ),
              SizedBox(height: compact ? 8 : 12),
              Divider(height: 1, color: mew.subtleBorder),
              SizedBox(height: compact ? 7 : 10),
              if (compact)
                Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(
                      '${highlights[0]} · ${highlights[1]}',
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: theme.textTheme.labelSmall?.copyWith(color: scheme.onSurfaceVariant, height: 1.35),
                    ),
                    const SizedBox(height: 2),
                    Text(
                      '${highlights[2]} · ${highlights[3]}',
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: theme.textTheme.labelSmall?.copyWith(color: scheme.onSurfaceVariant, height: 1.35),
                    ),
                  ],
                )
              else
                Column(
                  children: [
                    for (var i = 0; i < highlights.length; i++) ...[
                      if (i > 0) SizedBox(height: spacious ? 6 : 4),
                      Row(
                        children: [
                          Container(
                            width: 4.5,
                            height: 4.5,
                            decoration: BoxDecoration(
                              color: scheme.primary.withValues(alpha: 0.7),
                              shape: BoxShape.circle,
                            ),
                          ),
                          const SizedBox(width: 8),
                          Expanded(
                            child: Text(
                              highlights[i],
                              maxLines: 1,
                              overflow: TextOverflow.ellipsis,
                              style: theme.textTheme.bodySmall?.copyWith(color: scheme.onSurfaceVariant, height: 1.3),
                            ),
                          ),
                        ],
                      ),
                    ],
                  ],
                ),
            ],
          ),
        );

        final repoBadgeBg = dark ? const Color(0xFFE6EDF3) : const Color(0xFF24292F);
        final repoBadgeFg = dark ? const Color(0xFF1C2128) : Colors.white;
        final repoCard = MewCard(
          key: const ValueKey('onboarding-repo-card'),
          borderRadius: compact ? MewRadius.rSm : MewRadius.rMd,
          padding: EdgeInsets.symmetric(horizontal: compact ? 12 : 15, vertical: compact ? 9 : 12),
          onTap: () => _openExternal(_repoUrl, errorLabel: t('无法打开 GitHub 仓库', 'Could not open the GitHub repository')),
          child: Row(
            children: [
              Container(
                width: compact ? 32 : 36,
                height: compact ? 32 : 36,
                decoration: BoxDecoration(color: repoBadgeBg, borderRadius: MewRadius.rPill),
                child: Icon(Icons.code_rounded, size: compact ? 17 : 19, color: repoBadgeFg),
              ),
              SizedBox(width: compact ? 10 : 12),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(
                      'mizaawa/mewhub',
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: theme.textTheme.titleSmall?.copyWith(
                        fontWeight: FontWeight.w700,
                        letterSpacing: -0.2,
                        color: scheme.onSurface,
                      ),
                    ),
                    Text(
                      t('上游开源仓库', 'Upstream Repo · github.com/mizaawa/mewhub'),
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: theme.textTheme.labelSmall?.copyWith(
                        color: scheme.onSurfaceVariant,
                        fontWeight: FontWeight.w400,
                      ),
                    ),
                  ],
                ),
              ),
              const SizedBox(width: 8),
              Icon(Icons.open_in_new_rounded, size: compact ? 16 : 18, color: scheme.onSurfaceVariant),
            ],
          ),
        );

        return Column(
          mainAxisSize: allowScroll ? MainAxisSize.min : MainAxisSize.max,
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            EntranceFx(
              child: Text(
                t('从灵感到工程交付', 'From Spark to Shipped Code'),
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: (compact ? theme.textTheme.titleLarge : theme.textTheme.headlineSmall)?.copyWith(
                  fontWeight: FontWeight.w800,
                  letterSpacing: -0.5,
                  color: scheme.onSurface,
                ),
              ),
            ),
            SizedBox(height: compact ? 2 : 5),
            EntranceFx(
              index: 1,
              child: Text(
                t('内置远端 AI 编程工作模式与全栈扩展生态', 'Remote AI coding agents & full-stack extensible workspace'),
                maxLines: compact ? 1 : 2,
                overflow: TextOverflow.ellipsis,
                style: (compact ? theme.textTheme.bodySmall : theme.textTheme.bodyMedium)?.copyWith(
                  color: scheme.onSurfaceVariant,
                  height: 1.35,
                ),
              ),
            ),
            if (!allowScroll) const Spacer(flex: 2),
            SizedBox(height: gap),
            EntranceFx(index: 2, child: heroCard),
            SizedBox(height: gap),
            EntranceFx(
              index: 3,
              child: Column(
                children: [
                  Row(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Expanded(child: capabilityTile(capabilities[0])),
                      SizedBox(width: gridGap),
                      Expanded(child: capabilityTile(capabilities[1])),
                    ],
                  ),
                  SizedBox(height: gridGap),
                  Row(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Expanded(child: capabilityTile(capabilities[2])),
                      SizedBox(width: gridGap),
                      Expanded(child: capabilityTile(capabilities[3])),
                    ],
                  ),
                ],
              ),
            ),
            SizedBox(height: gap),
            EntranceFx(index: 4, child: repoCard),
            if (allowScroll) SizedBox(height: gap + 4) else const Spacer(flex: 3),
            EntranceFx(
              index: 5,
              child: SizedBox(
                width: double.infinity,
                child: FilledButton(
                  key: const ValueKey('onboarding-next-1'),
                  onPressed: () => _goToPage(2),
                  child: Row(
                    mainAxisAlignment: MainAxisAlignment.center,
                    children: [
                      Flexible(
                        child: Text(
                          t('下一步 · 接入模型服务', 'Next · Connect Model Gateway'),
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                        ),
                      ),
                      const SizedBox(width: 6),
                      const Icon(Icons.arrow_forward_rounded, size: 18),
                    ],
                  ),
                ),
              ),
            ),
          ],
        );
      },
    );
  }

  Widget _buildZhaoHuaGatewayPage(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.resolve(theme);
    final dark = theme.brightness == Brightness.dark;

    const modelFamilies = [
      ('assets/providers/openai.png', 'ChatGPT'),
      ('assets/providers/anthropic.png', 'Claude'),
      ('assets/providers/xai.png', 'Grok'),
      ('assets/providers/gemini.png', 'Gemini'),
      ('assets/providers/deepseek.png', 'DeepSeek'),
    ];

    final bottomChrome = MediaQuery.paddingOf(context).bottom + 31.0;
    final intrusion = math.max(0.0, MediaQuery.viewInsetsOf(context).bottom - bottomChrome);

    return ClipRect(
      child: _KeyboardLiftStage(
        intrusion: intrusion,
        fieldKey: _zhaohuaFieldBoxKey,
        startKey: _zhaohuaStartBoxKey,
        child: _pageFrame(
          context,
          builder: (context, density, allowScroll, innerHeight) {
            final compact = density == _Density.compact;
            final spacious = density == _Density.spacious;
            final logoSize = compact ? 40.0 : 48.0;
            final gap = switch (density) {
              _Density.compact => 10.0,
              _Density.regular => 14.0,
              _Density.spacious => 18.0,
            };
            final showSecurityNote = innerHeight >= 480;
            final zhaohuaAccent = dark ? const Color(0xFFD6A07F) : const Color(0xFF9C6241);

            final brandCard = Container(
              key: const ValueKey('onboarding-zhaohua-card'),
              decoration: BoxDecoration(
                gradient: LinearGradient(
                  begin: Alignment.topLeft,
                  end: Alignment.bottomRight,
                  colors: [
                    mew.elevatedSurface,
                    Color.alphaBlend(zhaohuaAccent.withValues(alpha: dark ? 0.14 : 0.085), mew.cardSurface),
                  ],
                ),
                borderRadius: compact ? MewRadius.rLg : MewRadius.rXl,
                border: Border.all(color: zhaohuaAccent.withValues(alpha: dark ? 0.34 : 0.24), width: 0.95),
                boxShadow: dark ? null : MewShadows.soft(context),
              ),
              padding: EdgeInsets.all(compact ? 12 : (spacious ? 20 : 16)),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Row(
                    children: [
                      Container(
                        width: logoSize,
                        height: logoSize,
                        decoration: BoxDecoration(
                          borderRadius: BorderRadius.circular(compact ? 12 : 14),
                          border: Border.all(color: zhaohuaAccent.withValues(alpha: 0.28), width: 0.9),
                          boxShadow: [
                            BoxShadow(
                              color: mew.shadowColor.withValues(alpha: dark ? 0.32 : 0.12),
                              blurRadius: 10,
                              offset: const Offset(0, 3),
                            ),
                          ],
                        ),
                        child: ClipRRect(
                          borderRadius: BorderRadius.circular(compact ? 11 : 13),
                          child: Image.asset('assets/providers/zhaohua.png', fit: BoxFit.cover),
                        ),
                      ),
                      SizedBox(width: compact ? 10 : 12),
                      Expanded(
                        child: Column(
                          crossAxisAlignment: CrossAxisAlignment.start,
                          children: [
                            Text(
                              t('朝花 AI', 'ZhaoHua AI'),
                              maxLines: 1,
                              overflow: TextOverflow.ellipsis,
                              style: (compact ? theme.textTheme.titleMedium : theme.textTheme.titleLarge)?.copyWith(
                                fontWeight: FontWeight.w800,
                                letterSpacing: -0.4,
                                color: scheme.onSurface,
                              ),
                            ),
                            Text(
                              zhaohuaWebsiteHost,
                              maxLines: 1,
                              overflow: TextOverflow.ellipsis,
                              style: theme.textTheme.labelSmall?.copyWith(
                                color: scheme.onSurfaceVariant,
                                fontWeight: FontWeight.w500,
                              ),
                            ),
                          ],
                        ),
                      ),
                      const SizedBox(width: 6),
                      MewPillBadge(
                        label: t('官方推荐网关', 'OFFICIAL PARTNER'),
                        icon: Icons.verified_rounded,
                        color: zhaohuaAccent,
                        compact: true,
                      ),
                    ],
                  ),
                  SizedBox(height: compact ? 10 : 14),
                  Text(
                    t('一把密钥，直连全球旗舰大模型', 'One Key, All Flagship AI Models'),
                    maxLines: 2,
                    overflow: TextOverflow.ellipsis,
                    style: (compact ? theme.textTheme.titleSmall : theme.textTheme.titleMedium)?.copyWith(
                      fontWeight: FontWeight.w800,
                      letterSpacing: -0.25,
                      color: scheme.onSurface,
                      height: 1.28,
                    ),
                  ),
                  SizedBox(height: compact ? 4 : 6),
                  Text(
                    t(
                      '填入朝花 AI 密钥即可开始对话。可用模型取决于你的账户权限。',
                      'Enter your ZhaoHua AI key to chat. Available models depend on your account.',
                    ),
                    maxLines: compact ? 2 : 4,
                    overflow: TextOverflow.ellipsis,
                    style: (compact ? theme.textTheme.labelSmall : theme.textTheme.bodySmall)?.copyWith(
                      color: scheme.onSurfaceVariant,
                      height: 1.4,
                      fontWeight: FontWeight.w400,
                    ),
                  ),
                  SizedBox(height: compact ? 9 : 13),
                  Wrap(
                    spacing: compact ? 5 : 7,
                    runSpacing: compact ? 5 : 7,
                    children: [
                      for (final family in modelFamilies)
                        Container(
                          padding: EdgeInsets.symmetric(horizontal: compact ? 7 : 8.5, vertical: compact ? 3.5 : 4.5),
                          decoration: BoxDecoration(
                            color: mew.cardSurface.withValues(alpha: dark ? 0.78 : 0.92),
                            borderRadius: MewRadius.rPill,
                            border: Border.all(color: mew.cardBorder.withValues(alpha: 0.9), width: 0.75),
                          ),
                          child: Row(
                            mainAxisSize: MainAxisSize.min,
                            children: [
                              ClipOval(
                                child: Image.asset(family.$1, width: compact ? 14 : 15, height: compact ? 14 : 15),
                              ),
                              const SizedBox(width: 5),
                              Text(
                                family.$2,
                                style: theme.textTheme.labelSmall?.copyWith(
                                  color: scheme.onSurface,
                                  fontWeight: FontWeight.w600,
                                  height: 1.1,
                                ),
                              ),
                            ],
                          ),
                        ),
                      Container(
                        padding: EdgeInsets.symmetric(horizontal: compact ? 7 : 8.5, vertical: compact ? 3.5 : 4.5),
                        decoration: BoxDecoration(
                          color: mew.accentSoft.withValues(alpha: dark ? 0.6 : 0.8),
                          borderRadius: MewRadius.rPill,
                          border: Border.all(color: mew.subtleBorder, width: 0.75),
                        ),
                        child: Text(
                          'Kimi / GLM / MiniMax',
                          style: theme.textTheme.labelSmall?.copyWith(
                            color: scheme.onSurfaceVariant,
                            fontWeight: FontWeight.w600,
                            height: 1.1,
                          ),
                        ),
                      ),
                    ],
                  ),
                  SizedBox(height: compact ? 9 : 13),
                  Container(
                    width: double.infinity,
                    padding: EdgeInsets.symmetric(horizontal: compact ? 10 : 12, vertical: compact ? 6 : 8),
                    decoration: BoxDecoration(
                      color: mew.codeSurface.withValues(alpha: dark ? 0.72 : 0.9),
                      borderRadius: MewRadius.rXs,
                      border: Border.all(color: mew.subtleBorder, width: 0.8),
                    ),
                    child: Row(
                      children: [
                        Icon(Icons.link_rounded, size: 14, color: scheme.onSurfaceVariant),
                        const SizedBox(width: 6),
                        Expanded(
                          child: Text(
                            t('接入端点 · $zhaohuaBaseUrl', 'Endpoint · $zhaohuaBaseUrl'),
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: theme.textTheme.labelSmall?.copyWith(
                              color: scheme.onSurfaceVariant,
                              fontWeight: FontWeight.w500,
                            ),
                          ),
                        ),
                      ],
                    ),
                  ),
                ],
              ),
            );

            final keyField = TextField(
              key: const ValueKey('onboarding-zhaohua-key-field'),
              controller: _key,
              focusNode: _keyFocus,
              autofocus: false,
              obscureText: _obscureKey,
              autocorrect: false,
              enableSuggestions: false,
              keyboardType: TextInputType.visiblePassword,
              textInputAction: TextInputAction.done,
              onTapOutside: (_) => _keyFocus.unfocus(),
              onSubmitted: (_) {
                if (_hasKey && !_busy) unawaited(_activateZhaoHua());
              },
              onChanged: (_) => _handleKeyChanged(),
              decoration: InputDecoration(
                labelText: 'API Key',
                hintText: t('粘贴 朝花 AI 密钥 (sk-...)', 'Paste your ZhaoHua AI key (sk-...)'),
                contentPadding: EdgeInsets.symmetric(horizontal: 16, vertical: compact ? 11 : 14),
                suffixIcon: ExcludeFocus(
                  child: Row(
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      IconButton(
                        key: const ValueKey('onboarding-paste-key-btn'),
                        tooltip: t('粘贴密钥', 'Paste key'),
                        visualDensity: VisualDensity.compact,
                        onPressed: _busy ? null : _pasteKey,
                        icon: const Icon(Icons.content_paste_rounded, size: 18),
                      ),
                      IconButton(
                        tooltip: _obscureKey ? t('显示 API Key', 'Show API key') : t('隐藏 API Key', 'Hide API key'),
                        visualDensity: VisualDensity.compact,
                        onPressed: () => setState(() => _obscureKey = !_obscureKey),
                        icon: Icon(_obscureKey ? Icons.visibility_outlined : Icons.visibility_off_outlined, size: 18),
                      ),
                      const SizedBox(width: 4),
                    ],
                  ),
                ),
              ),
            );

            final startEnabled = _hasKey && !_busy;

            return Column(
              mainAxisSize: allowScroll ? MainAxisSize.min : MainAxisSize.max,
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                if (!allowScroll) const Spacer(flex: 2),
                EntranceFx(child: brandCard),
                SizedBox(height: gap),
                EntranceFx(
                  index: 1,
                  child: KeyedSubtree(key: _zhaohuaFieldBoxKey, child: keyField),
                ),
                if (showSecurityNote) ...[
                  SizedBox(height: compact ? 6 : 8),
                  EntranceFx(
                    index: 2,
                    child: Row(
                      children: [
                        Icon(Icons.lock_outline_rounded, size: 13.5, color: scheme.onSurfaceVariant),
                        const SizedBox(width: 6),
                        Expanded(
                          child: Text(
                            t(
                              '密钥加密保存在系统钥匙串中，仅发送至 $zhaohuaBaseUrl。',
                              'Stored encrypted in your system keychain and sent only to $zhaohuaBaseUrl.',
                            ),
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: theme.textTheme.labelSmall?.copyWith(
                              color: scheme.onSurfaceVariant,
                              fontWeight: FontWeight.w400,
                            ),
                          ),
                        ),
                      ],
                    ),
                  ),
                ],
                if (allowScroll) SizedBox(height: gap + 4) else const Spacer(flex: 3),
                EntranceFx(
                  index: 3,
                  child: SizedBox(
                    key: _zhaohuaStartBoxKey,
                    width: double.infinity,
                    child: FilledButton(
                      key: const ValueKey('onboarding-start-btn'),
                      onPressed: startEnabled ? _activateZhaoHua : null,
                      child: MewAnimatedSwitcher(
                        duration: MewMotion.fast,
                        child: _busy
                            ? SizedBox(
                                key: const ValueKey('busy'),
                                width: 20,
                                height: 20,
                                child: CircularProgressIndicator(strokeWidth: 2, color: scheme.onPrimary),
                              )
                            : Text(t('开始使用', 'Start Using ZhaoHua AI'), key: const ValueKey('idle')),
                      ),
                    ),
                  ),
                ),
                SizedBox(height: compact ? 2 : 6),
                EntranceFx(
                  index: 4,
                  child: TextButton(
                    key: const ValueKey('onboarding-zhaohua-site-btn'),
                    onPressed: () => _openExternal(
                      zhaohuaWebsite,
                      errorLabel: t('无法打开 朝花 AI 官网', 'Could not open ZhaoHua AI website'),
                    ),
                    style: TextButton.styleFrom(
                      foregroundColor: zhaohuaAccent,
                      padding: EdgeInsets.symmetric(horizontal: 10, vertical: compact ? 6 : 8),
                      minimumSize: Size(0, compact ? 34 : 38),
                    ),
                    child: Text(
                      t(
                        '还没有 API Key？前往 朝花 AI 官网获取 (newapi.zhaohua.fun) ↗',
                        'No API key yet? Get one at ZhaoHua AI (newapi.zhaohua.fun) ↗',
                      ),
                      textAlign: TextAlign.center,
                      maxLines: 2,
                      overflow: TextOverflow.ellipsis,
                      style: theme.textTheme.labelMedium?.copyWith(color: zhaohuaAccent, fontWeight: FontWeight.w600),
                    ),
                  ),
                ),
              ],
            );
          },
        ),
      ),
    );
  }
}

class _BrandOrbitPainter extends CustomPainter {
  const _BrandOrbitPainter({required this.primary, required this.border, required this.dark});

  final Color primary;
  final Color border;
  final bool dark;

  @override
  void paint(Canvas canvas, Size size) {
    final center = Offset(size.width / 2, size.height / 2);
    final shortest = size.shortestSide;
    final outerRadius = shortest * 0.49;
    final innerRadius = shortest * 0.41;

    final innerRing = Paint()
      ..style = PaintingStyle.stroke
      ..strokeWidth = 0.75
      ..color = Color.lerp(border, primary, 0.25)!.withValues(alpha: dark ? 0.22 : 0.20);
    canvas.drawCircle(center, innerRadius, innerRing);

    final innerAccentArc = Paint()
      ..style = PaintingStyle.stroke
      ..strokeWidth = 1.0
      ..strokeCap = StrokeCap.round
      ..color = primary.withValues(alpha: dark ? 0.26 : 0.22);
    canvas.drawArc(Rect.fromCircle(center: center, radius: innerRadius), -1.2, 1.35, false, innerAccentArc);

    final outerArc = Paint()
      ..style = PaintingStyle.stroke
      ..strokeWidth = 0.85
      ..strokeCap = StrokeCap.round
      ..color = primary.withValues(alpha: dark ? 0.20 : 0.16);
    final outerRect = Rect.fromCircle(center: center, radius: outerRadius);
    canvas.drawArc(outerRect, -2.55, 1.65, false, outerArc);
    canvas.drawArc(outerRect, 0.35, 1.5, false, outerArc);

    final outerHairline = Paint()
      ..style = PaintingStyle.stroke
      ..strokeWidth = 0.65
      ..strokeCap = StrokeCap.round
      ..color = border.withValues(alpha: dark ? 0.20 : 0.24);
    canvas.drawArc(outerRect, -0.55, 0.65, false, outerHairline);
    canvas.drawArc(outerRect, 2.15, 0.9, false, outerHairline);

    const dotAngles = [(-0.62, 1.0, 0.52), (2.32, 0.83, 0.36), (1.02, 1.0, 0.28)];
    for (final (angle, factor, alpha) in dotAngles) {
      final radius = factor == 1.0 ? outerRadius : innerRadius;
      final point = Offset(center.dx + math.cos(angle) * radius, center.dy + math.sin(angle) * radius);
      if (alpha > 0.45) {
        canvas.drawCircle(point, 3.2, Paint()..color = primary.withValues(alpha: dark ? 0.20 : 0.15));
      }
      canvas.drawCircle(point, 1.25, Paint()..color = primary.withValues(alpha: alpha));
    }
  }

  @override
  bool shouldRepaint(covariant _BrandOrbitPainter oldDelegate) =>
      oldDelegate.primary != primary || oldDelegate.border != border || oldDelegate.dark != dark;
}

class _KeyboardLiftStage extends SingleChildRenderObjectWidget {
  const _KeyboardLiftStage({
    required this.intrusion,
    required this.fieldKey,
    required this.startKey,
    required super.child,
  });

  final double intrusion;
  final GlobalKey fieldKey;
  final GlobalKey startKey;

  @override
  RenderObject createRenderObject(BuildContext context) =>
      _RenderKeyboardLiftStage(intrusion: intrusion, fieldKey: fieldKey, startKey: startKey);

  @override
  void updateRenderObject(BuildContext context, covariant _RenderKeyboardLiftStage renderObject) {
    renderObject
      ..intrusion = intrusion
      ..fieldKey = fieldKey
      ..startKey = startKey;
  }
}

class _RenderKeyboardLiftStage extends RenderShiftedBox {
  _RenderKeyboardLiftStage({required this._intrusion, required this._fieldKey, required this._startKey}) : super(null);

  double _intrusion;
  double get intrusion => _intrusion;
  set intrusion(double value) {
    if (_intrusion == value) return;
    _intrusion = value;
    markNeedsPaint();
    markNeedsSemanticsUpdate();
  }

  GlobalKey _fieldKey;
  GlobalKey get fieldKey => _fieldKey;
  set fieldKey(GlobalKey value) {
    if (identical(_fieldKey, value)) return;
    _fieldKey = value;
    markNeedsPaint();
    markNeedsSemanticsUpdate();
  }

  GlobalKey _startKey;
  GlobalKey get startKey => _startKey;
  set startKey(GlobalKey value) {
    if (identical(_startKey, value)) return;
    _startKey = value;
    markNeedsPaint();
    markNeedsSemanticsUpdate();
  }

  double _resolveDy() {
    final c = child;
    if (_intrusion <= 0 || c == null || !c.hasSize || !hasSize) return 0.0;
    final fieldObj = _fieldKey.currentContext?.findRenderObject();
    if (fieldObj is! RenderBox || !fieldObj.attached || !fieldObj.hasSize) return 0.0;

    final fieldTop = fieldObj.localToGlobal(Offset.zero, ancestor: c).dy;
    final visibleBottom = size.height - _intrusion - 14.0;
    final fieldBottom = fieldTop + fieldObj.size.height;

    final startObj = _startKey.currentContext?.findRenderObject();
    final startBox = startObj is RenderBox && startObj.attached && startObj.hasSize ? startObj : null;
    final startTop = startBox?.localToGlobal(Offset.zero, ancestor: c).dy;
    final startBottom = (startTop ?? fieldBottom) + (startBox?.size.height ?? 0.0);

    final wantLift = math.max(0.0, startBottom - visibleBottom);
    final minLift = math.max(0.0, fieldBottom - visibleBottom);
    final maxLift = math.max(0.0, fieldTop - 10.0);
    return -math.min(maxLift, math.max(minLift, wantLift));
  }

  @override
  void performLayout() {
    final c = child;
    if (c == null) {
      size = constraints.smallest;
      return;
    }
    c.layout(constraints, parentUsesSize: true);
    size = constraints.constrain(c.size);
    (c.parentData! as BoxParentData).offset = Offset.zero;
  }

  @override
  void paint(PaintingContext context, Offset offset) {
    final c = child;
    if (c != null) {
      context.paintChild(c, offset + Offset(0, _resolveDy()));
    }
  }

  @override
  bool hitTestChildren(BoxHitTestResult result, {required Offset position}) {
    final c = child;
    if (c == null) return false;
    return result.addWithPaintOffset(
      offset: Offset(0, _resolveDy()),
      position: position,
      hitTest: (BoxHitTestResult result, Offset transformed) => c.hitTest(result, position: transformed),
    );
  }

  @override
  void applyPaintTransform(RenderObject child, Matrix4 transform) {
    final dy = _resolveDy();
    if (dy != 0.0) {
      transform.multiply(Matrix4.translationValues(0.0, dy, 0.0));
    }
  }
}
