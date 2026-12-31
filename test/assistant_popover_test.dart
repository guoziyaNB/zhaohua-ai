import 'dart:io';

import 'package:flutter/material.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:mewhub/core/i18n.dart';
import 'package:mewhub/core/paths.dart';
import 'package:mewhub/core/release_update.dart';
import 'package:mewhub/data/assistant.dart';
import 'package:mewhub/data/database.dart';
import 'package:mewhub/state/app_state.dart';
import 'package:mewhub/state/settings_store.dart';
import 'package:mewhub/ui/chat/chat_drawer.dart';
import 'package:provider/provider.dart';

class _PopoverTestDb implements AppDatabase {
  @override
  Future<List<Map<String, Object?>>> usageByDay({int? days = 30}) async => const [];

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();

  late Directory sandbox;
  late SettingsStore store;
  late AppState app;
  final Future<ReleaseUpdate?> noUpdate = Future.value(null);

  setUp(() async {
    sandbox = await Directory.systemTemp.createTemp('mewhub_assistant_popover_');
    AppPaths.support = sandbox;
    AppPaths.cache = sandbox;
    FlutterSecureStorage.setMockInitialValues({});
    I18n.apply(AppLang.zh);
    store = await SettingsStore.load();
    app = AppState(store: store, db: _PopoverTestDb());
  });

  tearDown(() async {
    app.dispose();
    await store.flush();
    store.dispose();
    for (var attempt = 0; attempt < 10; attempt++) {
      try {
        await sandbox.delete(recursive: true);
        break;
      } on FileSystemException {
        if (attempt == 9) rethrow;
        await Future<void>.delayed(const Duration(milliseconds: 100));
      }
    }
  });

  Widget buildApp({EdgeInsets padding = EdgeInsets.zero}) => MultiProvider(
    providers: [
      ChangeNotifierProvider<SettingsStore>.value(value: store),
      ChangeNotifierProvider<AppState>.value(value: app),
    ],
    child: MaterialApp(
      routes: {'/assistants': (_) => const Scaffold(body: Center(child: Text('Assistants Page')))},
      home: Builder(
        builder: (context) => MediaQuery(
          data: MediaQuery.of(context).copyWith(padding: padding),
          child: Scaffold(body: ChatDrawer(embedded: true, releaseUpdate: noUpdate)),
        ),
      ),
    ),
  );

  testWidgets(
    'assistant switcher opens upward floating popover, highlights current, switches, manages, and dismisses',
    (tester) async {
      tester.view.physicalSize = const Size(390, 844);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);

      final a1 = Assistant(id: 'a1', name: 'MewAlpha', systemPrompt: 'Primary coding helper');
      final a2 = Assistant(id: 'a2', name: 'MewBeta', systemPrompt: 'Concise writing assistant');
      await tester.runAsync(() async {
        store.update((s) => s.copyWith(assistants: [a1, a2], currentAssistantId: 'a1'));
        await store.flush();
      });

      await tester.pumpWidget(buildApp(padding: const EdgeInsets.only(top: 24, bottom: 20)));
      await tester.pumpAndSettle();

      final trigger = find.byKey(const ValueKey('sidebar-current-assistant'));
      final triggerRect = tester.getRect(trigger);

      await tester.tap(trigger);
      await tester.pumpAndSettle();

      final popover = find.byKey(const ValueKey('sidebar-assistant-popover'));
      expect(popover, findsOneWidget);
      expect(find.byType(BottomSheet), findsNothing);

      final popoverRect = tester.getRect(popover);
      expect(popoverRect.bottom, lessThanOrEqualTo(triggerRect.top));
      expect(popoverRect.left, greaterThanOrEqualTo(10));
      expect(popoverRect.right, lessThanOrEqualTo(380));
      expect(popoverRect.top, greaterThanOrEqualTo(34));
      expect(popoverRect.bottom, lessThanOrEqualTo(814));

      expect(find.text(MewL10n.assistantsCount(2)), findsOneWidget);

      final item1 = find.byKey(const ValueKey('assistant-popover-item-a1'));
      final item2 = find.byKey(const ValueKey('assistant-popover-item-a2'));
      expect(find.descendant(of: item1, matching: find.byIcon(Icons.check_circle_rounded)), findsOneWidget);
      expect(find.descendant(of: item2, matching: find.byIcon(Icons.check_circle_rounded)), findsNothing);

      // Dismiss on outside tap.
      await tester.tapAt(const Offset(10, 40));
      await tester.pumpAndSettle();
      expect(popover, findsNothing);
      expect(store.value.currentAssistantId, 'a1');

      // Reopen and switch to a2.
      await tester.tap(trigger);
      await tester.pumpAndSettle();
      await tester.tap(item2);
      await tester.runAsync(() => store.flush());
      await tester.pumpAndSettle();
      expect(popover, findsNothing);
      expect(store.value.currentAssistantId, 'a2');
      expect(app.chat.conversation.assistantId, 'a2');

      // Reopen and navigate to /assistants.
      await tester.tap(trigger);
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const ValueKey('assistant-popover-manage')));
      await tester.pumpAndSettle();
      expect(popover, findsNothing);
      expect(find.text('Assistants Page'), findsOneWidget);
      expect(tester.takeException(), isNull);
    },
  );

  testWidgets('assistant popover clamps safely and scrolls cleanly with 12 assistants on a 320px viewport', (
    tester,
  ) async {
    tester.view.physicalSize = const Size(320, 800);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);

    final assistants = [
      for (var i = 0; i < 12; i++)
        Assistant(
          id: 'a-$i',
          name: 'Assistant $i with a moderately long display title',
          systemPrompt: 'Line one\nLine two prompt preview for assistant $i',
        ),
    ];
    await tester.runAsync(() async {
      store.update((s) => s.copyWith(assistants: assistants, currentAssistantId: 'a-0'));
      await store.flush();
    });

    await tester.pumpWidget(buildApp(padding: const EdgeInsets.only(top: 16, bottom: 12)));
    await tester.pumpAndSettle();

    final trigger = find.byKey(const ValueKey('sidebar-current-assistant'));
    final triggerRect = tester.getRect(trigger);

    await tester.tap(trigger);
    await tester.pumpAndSettle();

    final popover = find.byKey(const ValueKey('sidebar-assistant-popover'));
    expect(popover, findsOneWidget);
    expect(find.byType(BottomSheet), findsNothing);

    final popoverRect = tester.getRect(popover);
    expect(popoverRect.bottom, lessThanOrEqualTo(triggerRect.top));
    expect(popoverRect.left, greaterThanOrEqualTo(10));
    expect(popoverRect.right, lessThanOrEqualTo(310));
    expect(popoverRect.top, greaterThanOrEqualTo(26));
    expect(popoverRect.height, lessThanOrEqualTo(360.1));
    expect(find.text(MewL10n.assistantsCount(12)), findsOneWidget);

    final listView = find.descendant(of: popover, matching: find.byType(ListView));
    await tester.scrollUntilVisible(
      find.byKey(const ValueKey('assistant-popover-item-a-11')),
      200,
      scrollable: find.descendant(of: listView, matching: find.byType(Scrollable)),
    );
    await tester.pumpAndSettle();
    expect(find.byKey(const ValueKey('assistant-popover-item-a-11')), findsOneWidget);
    expect(tester.takeException(), isNull);
  });
}
