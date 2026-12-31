import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:mewhub/ai/provider_config.dart';
import 'package:mewhub/core/i18n.dart';
import 'package:mewhub/data/provider_branding.dart';
import 'package:mewhub/data/settings.dart';
import 'package:mewhub/state/settings_store.dart';
import 'package:mewhub/ui/onboarding.dart';
import 'package:mewhub/ui/theme.dart';
import 'package:provider/provider.dart';

class _TestSettingsStore extends ChangeNotifier implements SettingsStore {
  _TestSettingsStore() : _value = AppSettings.fromJson(const {});
  AppSettings _value;

  @override
  AppSettings get value => _value;

  @override
  void update(AppSettings Function(AppSettings current) transform) {
    _value = transform(_value);
    notifyListeners();
  }

  @override
  void upsertProvider(ProviderConfig p) => update((s) {
    final list = [...s.providers];
    final i = list.indexWhere((e) => e.id == p.id);
    if (i >= 0) {
      list[i] = p;
    } else {
      list.add(p);
    }
    return s.copyWith(providers: list);
  });

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

Future<void> _pumpOnboarding(
  WidgetTester tester, {
  required _TestSettingsStore store,
  required ThemeData theme,
  required Size size,
  EdgeInsets padding = EdgeInsets.zero,
}) async {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1.0;
  addTearDown(() {
    tester.view.resetPhysicalSize();
    tester.view.resetDevicePixelRatio();
  });

  await tester.pumpWidget(
    MediaQuery(
      data: MediaQueryData(size: size, padding: padding, disableAnimations: true),
      child: ChangeNotifierProvider<SettingsStore>.value(
        value: store,
        child: MaterialApp(theme: theme, home: const OnboardingPage()),
      ),
    ),
  );
  await tester.pumpAndSettle();
}

void _expectNoVerticalScroll() {
  final scrollables = find.byType(Scrollable);
  for (final element in scrollables.evaluate()) {
    final scrollable = element.widget as Scrollable;
    expect(
      scrollable.axisDirection == AxisDirection.left || scrollable.axisDirection == AxisDirection.right,
      isTrue,
      reason: 'Expected no vertical scrolling, found ${scrollable.axisDirection}',
    );
  }
}

void main() {
  final originalIsZh = I18n.isZh;
  tearDown(() => I18n.isZh = originalIsZh);

  const viewports = [Size(360, 640), Size(390, 844), Size(412, 915), Size(1280, 800)];

  for (final size in viewports) {
    for (final entry in [('light', MewTheme.light(0)), ('dark', MewTheme.dark(0))]) {
      testWidgets(
        'renders all 3 pages cleanly with zero overflow or vertical scroll at ${size.width.toInt()}x${size.height.toInt()} (${entry.$1})',
        (tester) async {
          I18n.isZh = true;
          final store = _TestSettingsStore();
          addTearDown(store.dispose);

          await _pumpOnboarding(tester, store: store, theme: entry.$2, size: size);

          // Page 0: Brand emblem & identity.
          expect(find.text('朝花 AI'), findsOneWidget);
          expect(find.byKey(const ValueKey('onboarding-skip-btn')), findsNothing);
          expect(find.text('跳过'), findsNothing);
          expect(find.text('Skip'), findsNothing);
          expect(find.text('稍后再说'), findsNothing);
          _expectNoVerticalScroll();
          expect(tester.takeException(), isNull);

          // Page 1: Cloud coding agents & open-source repository.
          await tester.tap(find.byKey(const ValueKey('onboarding-next-0')));
          await tester.pumpAndSettle();
          expect(find.text('Codex CLI'), findsOneWidget);
          expect(find.text('Claude Code'), findsOneWidget);
          expect(find.text('OpenCode'), findsOneWidget);
          expect(find.text(':8443'), findsOneWidget);
          expect(find.text(':8445'), findsOneWidget);
          expect(find.text(':8447'), findsOneWidget);
          expect(find.byKey(const ValueKey('onboarding-repo-card')), findsOneWidget);
          expect(find.text('mizaawa/mewhub'), findsOneWidget);
          expect(find.byKey(const ValueKey('onboarding-skip-btn')), findsNothing);
          expect(find.text('跳过'), findsNothing);
          expect(find.text('Skip'), findsNothing);
          expect(find.text('稍后再说'), findsNothing);
          _expectNoVerticalScroll();
          expect(tester.takeException(), isNull);

          // Page 2: 朝花 AI gateway showcase & activation.
          await tester.tap(find.byKey(const ValueKey('onboarding-next-1')));
          await tester.pumpAndSettle();
          expect(find.text('朝花 AI'), findsOneWidget);
          expect(find.textContaining(zhaohuaBaseUrl), findsWidgets);
          expect(find.byKey(const ValueKey('onboarding-zhaohua-site-btn')), findsOneWidget);
          expect(find.byKey(const ValueKey('onboarding-skip-btn')), findsOneWidget);
          expect(find.text('跳过'), findsOneWidget);
          _expectNoVerticalScroll();
          expect(tester.takeException(), isNull);
        },
      );
    }
  }

  testWidgets('renders all 3 pages cleanly with realistic mobile safe-area insets at 360x640', (tester) async {
    I18n.isZh = true;
    final store = _TestSettingsStore();
    addTearDown(store.dispose);

    await _pumpOnboarding(
      tester,
      store: store,
      theme: MewTheme.light(0),
      size: const Size(360, 640),
      padding: const EdgeInsets.only(top: 28, bottom: 24),
    );
    _expectNoVerticalScroll();
    expect(tester.takeException(), isNull);

    await tester.tap(find.byKey(const ValueKey('onboarding-next-0')));
    await tester.pumpAndSettle();
    _expectNoVerticalScroll();
    expect(tester.takeException(), isNull);

    await tester.tap(find.byKey(const ValueKey('onboarding-next-1')));
    await tester.pumpAndSettle();
    _expectNoVerticalScroll();
    expect(tester.takeException(), isNull);
  });

  testWidgets('English copy renders all 3 pages cleanly at 360x640 without overflow or vertical scroll', (
    tester,
  ) async {
    I18n.isZh = false;
    final store = _TestSettingsStore();
    addTearDown(store.dispose);

    await _pumpOnboarding(tester, store: store, theme: MewTheme.light(0), size: const Size(360, 640));
    expect(find.text('All-Platform AI Chat & Cloud Coding Studio'), findsOneWidget);
    expect(find.byKey(const ValueKey('onboarding-skip-btn')), findsNothing);
    expect(find.text('Skip'), findsNothing);
    expect(find.text('Later'), findsNothing);
    _expectNoVerticalScroll();
    expect(tester.takeException(), isNull);

    await tester.tap(find.byKey(const ValueKey('onboarding-next-0')));
    await tester.pumpAndSettle();
    expect(find.text('Codex CLI'), findsOneWidget);
    expect(find.text('Claude Code'), findsOneWidget);
    expect(find.text('OpenCode'), findsOneWidget);
    expect(find.byKey(const ValueKey('onboarding-repo-card')), findsOneWidget);
    expect(find.byKey(const ValueKey('onboarding-skip-btn')), findsNothing);
    expect(find.text('Skip'), findsNothing);
    expect(find.text('Later'), findsNothing);
    _expectNoVerticalScroll();
    expect(tester.takeException(), isNull);

    await tester.tap(find.byKey(const ValueKey('onboarding-next-1')));
    await tester.pumpAndSettle();
    expect(find.text('ZhaoHua AI'), findsOneWidget);
    expect(find.textContaining(zhaohuaBaseUrl), findsWidgets);
    expect(find.byKey(const ValueKey('onboarding-skip-btn')), findsOneWidget);
    expect(find.text('Skip'), findsOneWidget);
    expect(tester.widget<TextButton>(find.byKey(const ValueKey('onboarding-zhaohua-site-btn'))).onPressed, isNotNull);
    _expectNoVerticalScroll();
    expect(tester.takeException(), isNull);
  });

  testWidgets('start button disables on empty key, enables live on input, paste works, and skip finishes', (
    tester,
  ) async {
    I18n.isZh = true;
    final store = _TestSettingsStore();
    addTearDown(store.dispose);

    const testKey = 'sk-zhaohua-test-123456';
    tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(SystemChannels.platform, (call) async {
      if (call.method == 'Clipboard.getData') {
        return <String, dynamic>{'text': '  $testKey  '};
      }
      return null;
    });
    addTearDown(() => tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(SystemChannels.platform, null));

    await _pumpOnboarding(tester, store: store, theme: MewTheme.light(0), size: const Size(390, 844));
    await tester.tap(find.byKey(const ValueKey('onboarding-next-0')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const ValueKey('onboarding-next-1')));
    await tester.pumpAndSettle();

    FilledButton startButton() => tester.widget<FilledButton>(find.byKey(const ValueKey('onboarding-start-btn')));
    expect(startButton().onPressed, isNull);

    // Entering text enables Start immediately.
    await tester.enterText(find.byKey(const ValueKey('onboarding-zhaohua-key-field')), 'sk-live-key');
    await tester.pump();
    expect(startButton().onPressed, isNotNull);

    // Clearing whitespace disables Start again.
    await tester.enterText(find.byKey(const ValueKey('onboarding-zhaohua-key-field')), '   ');
    await tester.pump();
    expect(startButton().onPressed, isNull);

    // Paste button pulls trimmed key from clipboard and enables Start.
    await tester.tap(find.byKey(const ValueKey('onboarding-paste-key-btn')));
    await tester.pumpAndSettle();
    final field = tester.widget<TextField>(find.byKey(const ValueKey('onboarding-zhaohua-key-field')));
    expect(field.controller!.text, testKey);
    expect(startButton().onPressed, isNotNull);

    // Visibility toggle switches obscureText.
    expect(field.obscureText, isTrue);
    await tester.tap(find.byIcon(Icons.visibility_outlined));
    await tester.pump();
    expect(tester.widget<TextField>(find.byKey(const ValueKey('onboarding-zhaohua-key-field'))).obscureText, isFalse);

    // Skip finishes onboarding without making network calls.
    await tester.tap(find.byKey(const ValueKey('onboarding-skip-btn')));
    await tester.pumpAndSettle();
    expect(store.value.onboarded, isTrue);
    expect(tester.takeException(), isNull);
  });

  testWidgets('activating 朝花 AI falls back to curated flagship models and finishes cleanly on error', (tester) async {
    I18n.isZh = true;
    final store = _TestSettingsStore();
    addTearDown(store.dispose);

    await _pumpOnboarding(tester, store: store, theme: MewTheme.light(0), size: const Size(390, 844));
    await tester.tap(find.byKey(const ValueKey('onboarding-next-0')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const ValueKey('onboarding-next-1')));
    await tester.pumpAndSettle();

    await tester.enterText(find.byKey(const ValueKey('onboarding-zhaohua-key-field')), 'sk-fallback-test');
    await tester.pump();
    await tester.tap(find.byKey(const ValueKey('onboarding-start-btn')));
    await tester.pumpAndSettle(const Duration(seconds: 5));

    final zhaohua = store.value.providers.firstWhere((p) => p.id == zhaohuaProviderId);
    expect(zhaohua.apiKey, 'sk-fallback-test');
    expect(zhaohua.baseUrl, zhaohuaBaseUrl);
    expect(zhaohua.enabled, isTrue);
    expect(
      zhaohua.models.map((m) => m.modelId),
      containsAll(['gpt-5.1', 'claude-sonnet-4-5', 'gemini-2.5-pro', 'grok-4', 'deepseek-chat', 'deepseek-reasoner']),
    );
    expect(store.value.chatModelId, isNotNull);
    expect(store.value.onboarded, isTrue);
    expect(tester.takeException(), isNull);
  });

  testWidgets('falls back to ClampingScrollPhysics scroll container on very short viewports (<430px)', (tester) async {
    I18n.isZh = true;
    final store = _TestSettingsStore();
    addTearDown(store.dispose);

    await _pumpOnboarding(tester, store: store, theme: MewTheme.dark(0), size: const Size(360, 390));
    expect(find.byType(SingleChildScrollView), findsOneWidget);
    expect(
      tester.widget<SingleChildScrollView>(find.byType(SingleChildScrollView)).physics,
      isA<ClampingScrollPhysics>(),
    );
    expect(tester.takeException(), isNull);

    final next0 = find.byKey(const ValueKey('onboarding-next-0'));
    await tester.ensureVisible(next0);
    await tester.pumpAndSettle();
    await tester.tap(next0);
    await tester.pumpAndSettle();
    expect(find.byType(SingleChildScrollView), findsOneWidget);
    expect(tester.takeException(), isNull);

    final next1 = find.byKey(const ValueKey('onboarding-next-1'));
    await tester.ensureVisible(next1);
    await tester.pumpAndSettle();
    await tester.tap(next1);
    await tester.pumpAndSettle();
    expect(find.byType(SingleChildScrollView), findsOneWidget);
    expect(tester.takeException(), isNull);
  });

  testWidgets('PageView disables horizontal swiping and navigates strictly via buttons', (tester) async {
    I18n.isZh = true;
    final store = _TestSettingsStore();
    addTearDown(store.dispose);

    await _pumpOnboarding(tester, store: store, theme: MewTheme.light(0), size: const Size(390, 844));
    final pageView = find.byType(PageView);

    // Page 0: dragging left or right must never advance or change page.
    expect(find.text('朝花 AI'), findsOneWidget);
    await tester.drag(pageView, const Offset(-320, 0));
    await tester.pumpAndSettle();
    expect(find.text('朝花 AI'), findsOneWidget);
    expect(find.text('Codex CLI'), findsNothing);
    await tester.drag(pageView, const Offset(320, 0));
    await tester.pumpAndSettle();
    expect(find.text('朝花 AI'), findsOneWidget);

    // Button advances Page 0 -> Page 1.
    await tester.tap(find.byKey(const ValueKey('onboarding-next-0')));
    await tester.pumpAndSettle();
    expect(find.text('Codex CLI'), findsOneWidget);

    // Page 1: dragging left or right must never leave Page 1.
    await tester.drag(pageView, const Offset(-320, 0));
    await tester.pumpAndSettle();
    expect(find.text('Codex CLI'), findsOneWidget);
    expect(find.text('朝花 AI'), findsNothing);
    await tester.drag(pageView, const Offset(320, 0));
    await tester.pumpAndSettle();
    expect(find.text('Codex CLI'), findsOneWidget);
    expect(find.text('朝花 AI'), findsNothing);

    // Button advances Page 1 -> Page 2.
    await tester.tap(find.byKey(const ValueKey('onboarding-next-1')));
    await tester.pumpAndSettle();
    expect(find.text('朝花 AI'), findsOneWidget);

    // Page 2: dragging left or right must never leave Page 2.
    await tester.drag(pageView, const Offset(320, 0));
    await tester.pumpAndSettle();
    expect(find.text('朝花 AI'), findsOneWidget);
    expect(find.text('Codex CLI'), findsNothing);
    await tester.drag(pageView, const Offset(-320, 0));
    await tester.pumpAndSettle();
    expect(find.text('朝花 AI'), findsOneWidget);

    // Back button steps Page 2 -> Page 1 -> Page 0.
    await tester.tap(find.byKey(const ValueKey('onboarding-back-btn')));
    await tester.pumpAndSettle();
    expect(find.text('Codex CLI'), findsOneWidget);
    await tester.tap(find.byKey(const ValueKey('onboarding-back-btn')));
    await tester.pumpAndSettle();
    expect(find.text('朝花 AI'), findsOneWidget);
    expect(tester.takeException(), isNull);
  });

  for (final size in [const Size(390, 844), const Size(412, 915)]) {
    testWidgets(
      'Page 3 keeps focus, card/field sizes, and key field visibility under soft keyboard at ${size.width.toInt()}x${size.height.toInt()}',
      (tester) async {
        I18n.isZh = true;
        final store = _TestSettingsStore();
        addTearDown(store.dispose);

        const pastedKey = 'sk-zhaohua-keyboard-test';
        tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(SystemChannels.platform, (call) async {
          if (call.method == 'Clipboard.getData') {
            return <String, dynamic>{'text': pastedKey};
          }
          return null;
        });
        addTearDown(
          () => tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(SystemChannels.platform, null),
        );

        tester.view.physicalSize = size;
        tester.view.devicePixelRatio = 1.0;
        addTearDown(() {
          tester.view.resetPhysicalSize();
          tester.view.resetDevicePixelRatio();
        });

        final viewInsets = ValueNotifier<EdgeInsets>(EdgeInsets.zero);
        addTearDown(viewInsets.dispose);

        await tester.pumpWidget(
          ValueListenableBuilder<EdgeInsets>(
            valueListenable: viewInsets,
            builder: (context, insets, child) => MediaQuery(
              data: MediaQueryData(
                size: size,
                padding: const EdgeInsets.only(top: 34, bottom: 24),
                viewInsets: insets,
                disableAnimations: true,
              ),
              child: child!,
            ),
            child: ChangeNotifierProvider<SettingsStore>.value(
              value: store,
              child: MaterialApp(theme: MewTheme.light(0), home: const OnboardingPage()),
            ),
          ),
        );
        await tester.pumpAndSettle();

        await tester.tap(find.byKey(const ValueKey('onboarding-next-0')));
        await tester.pumpAndSettle();
        await tester.tap(find.byKey(const ValueKey('onboarding-next-1')));
        await tester.pumpAndSettle();

        final fieldFinder = find.byKey(const ValueKey('onboarding-zhaohua-key-field'));
        final cardFinder = find.byKey(const ValueKey('onboarding-zhaohua-card'));

        await tester.tap(fieldFinder);
        await tester.pump();
        await tester.enterText(fieldFinder, 'sk-initial-key');
        await tester.pump();

        bool fieldHasFocus() => tester.state<EditableTextState>(find.byType(EditableText)).widget.focusNode.hasFocus;
        expect(fieldHasFocus(), isTrue);

        final baseFieldSize = tester.getSize(fieldFinder);
        final baseCardSize = tester.getSize(cardFinder);
        _expectNoVerticalScroll();
        expect(tester.takeException(), isNull);

        for (final insetBottom in [140.0, 280.0, 360.0, 410.0]) {
          viewInsets.value = EdgeInsets.only(bottom: insetBottom);
          await tester.pumpAndSettle();

          expect(fieldHasFocus(), isTrue, reason: 'Focus dropped at viewInsets.bottom=$insetBottom');
          _expectNoVerticalScroll();
          expect(tester.takeException(), isNull);

          if (insetBottom == 360.0) {
            expect(tester.getSize(fieldFinder), equals(baseFieldSize));
            expect(tester.getSize(cardFinder), equals(baseCardSize));
          }
          if (insetBottom == 360.0 || insetBottom == 410.0) {
            final rect = tester.getRect(fieldFinder);
            expect(rect.top, greaterThanOrEqualTo(34 + 52));
            expect(rect.bottom, lessThanOrEqualTo(size.height - insetBottom));
          }
        }

        // Tapping the field again, toggling visibility, and pasting must keep focus intact.
        await tester.tap(fieldFinder);
        await tester.pump();
        expect(fieldHasFocus(), isTrue);

        await tester.tap(find.byIcon(Icons.visibility_outlined));
        await tester.pump();
        expect(fieldHasFocus(), isTrue);
        expect(tester.widget<TextField>(fieldFinder).obscureText, isFalse);

        await tester.tap(find.byKey(const ValueKey('onboarding-paste-key-btn')));
        await tester.pumpAndSettle();
        expect(fieldHasFocus(), isTrue);
        expect(tester.widget<TextField>(fieldFinder).controller!.text, pastedKey);
        _expectNoVerticalScroll();
        expect(tester.takeException(), isNull);

        // Returning keyboard to 0 preserves focus and identical sizes.
        viewInsets.value = EdgeInsets.zero;
        await tester.pumpAndSettle();
        expect(fieldHasFocus(), isTrue);
        expect(tester.getSize(fieldFinder), equals(baseFieldSize));
        expect(tester.getSize(cardFinder), equals(baseCardSize));
        _expectNoVerticalScroll();
        expect(tester.takeException(), isNull);
      },
    );
  }

  testWidgets('PopScope system back unfocuses key field first, then steps Page 3 -> 2 -> 1', (tester) async {
    I18n.isZh = true;
    final store = _TestSettingsStore();
    addTearDown(store.dispose);

    await _pumpOnboarding(tester, store: store, theme: MewTheme.light(0), size: const Size(390, 844));
    await tester.tap(find.byKey(const ValueKey('onboarding-next-0')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const ValueKey('onboarding-next-1')));
    await tester.pumpAndSettle();

    final fieldFinder = find.byKey(const ValueKey('onboarding-zhaohua-key-field'));
    await tester.tap(fieldFinder);
    await tester.pump();
    bool fieldHasFocus() => tester.state<EditableTextState>(find.byType(EditableText)).widget.focusNode.hasFocus;
    expect(fieldHasFocus(), isTrue);
    expect(find.text('朝花 AI'), findsOneWidget);

    // 1st back: unfocuses field while remaining on Page 3.
    await tester.binding.handlePopRoute();
    await tester.pumpAndSettle();
    expect(find.byType(OnboardingPage), findsOneWidget);
    expect(find.text('朝花 AI'), findsOneWidget);
    expect(fieldHasFocus(), isFalse);

    // 2nd back: Page 3 -> Page 2 (index 1).
    await tester.binding.handlePopRoute();
    await tester.pumpAndSettle();
    expect(find.byType(OnboardingPage), findsOneWidget);
    expect(find.text('Codex CLI'), findsOneWidget);

    // 3rd back: Page 2 -> Page 1 (index 0).
    await tester.binding.handlePopRoute();
    await tester.pumpAndSettle();
    expect(find.byType(OnboardingPage), findsOneWidget);
    expect(find.text('朝花 AI'), findsOneWidget);
    expect(tester.takeException(), isNull);
  });
}
