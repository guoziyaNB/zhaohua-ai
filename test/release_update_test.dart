import 'dart:io';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:mewhub/core/i18n.dart';
import 'package:mewhub/core/paths.dart';
import 'package:mewhub/core/release_update.dart';
import 'package:mewhub/data/database.dart';
import 'package:mewhub/data/usage_statistics.dart';
import 'package:mewhub/state/app_state.dart';
import 'package:mewhub/state/settings_store.dart';
import 'package:mewhub/ui/chat/chat_drawer.dart';
import 'package:mewhub/ui/pages/tools_pages.dart';
import 'package:provider/provider.dart';
import 'package:sqflite_common_ffi/sqflite_ffi.dart';

class _TestEnv {
  _TestEnv({required this.root, required this.store, required this.db, required this.app});

  final Directory root;
  final SettingsStore store;
  final AppDatabase db;
  final AppState app;

  static Future<_TestEnv> create(WidgetTester tester, String prefix, {ReleaseUpdateController? releaseUpdates}) async {
    final root = (await tester.runAsync(() => Directory.systemTemp.createTemp(prefix)))!;
    AppPaths.support = root;
    AppPaths.cache = root;
    FlutterSecureStorage.setMockInitialValues({});
    final store = (await tester.runAsync(SettingsStore.load))!;
    I18n.apply(AppLang.zh);
    final db = (await tester.runAsync(() => AppDatabase.open('${root.path}/mewhub.db')))!;
    final app = AppState(store: store, db: db, releaseUpdates: releaseUpdates);
    return _TestEnv(root: root, store: store, db: db, app: app);
  }

  Future<void> dispose() async {
    app.dispose();
    await store.flush();
    store.dispose();
    await db.close();
    for (var attempt = 0; attempt < 10; attempt++) {
      try {
        await root.delete(recursive: true);
        break;
      } on FileSystemException {
        if (attempt == 9) rethrow;
        await Future<void>.delayed(const Duration(milliseconds: 100));
      }
    }
  }
}

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();
  setUpAll(() {
    sqfliteFfiInit();
    databaseFactory = databaseFactoryFfi;
  });

  test('only a newer published GitHub release produces an update', () async {
    http.Client api(String tag, {int status = 200}) => MockClient(
      (_) async => http.Response(
        '{"tag_name":"$tag","body":"Fixes and improvements",'
        '"html_url":"https://github.com/mizaawa/mewhub/releases/tag/$tag"}',
        status,
      ),
    );

    final next = await checkForReleaseUpdate(client: api('v1.2.1'), currentVersion: '1.2.0');
    expect(next?.version, 'v1.2.1');
    expect(next?.notes, 'Fixes and improvements');
    expect(next?.url.path, '/mizaawa/mewhub/releases/tag/v1.2.1');
    expect(await checkForReleaseUpdate(client: api('v1.2.0'), currentVersion: '1.2.0'), isNull);
    expect(await checkForReleaseUpdate(client: api('v1.1.9'), currentVersion: '1.2.0'), isNull);
    expect(await checkForReleaseUpdate(client: api('v1.3.0', status: 403), currentVersion: '1.2.0'), isNull);
    expect(
      await checkForReleaseUpdate(client: MockClient((_) async => throw Exception('offline')), currentVersion: '1.2.0'),
      isNull,
    );
  });

  testWidgets('compact release notice opens changelog sheet with download and copy actions, not in stats', (
    tester,
  ) async {
    tester.view.physicalSize = const Size(320, 800);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);

    final env = await _TestEnv.create(tester, 'mewhub_release_notice_');
    addTearDown(env.dispose);

    final launches = <MethodCall>[];
    const launcher = MethodChannel('plugins.flutter.io/url_launcher');
    TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger.setMockMethodCallHandler(launcher, (call) async {
      launches.add(call);
      return true;
    });
    addTearDown(() {
      TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger.setMockMethodCallHandler(launcher, null);
    });

    String? copiedText;
    TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger.setMockMethodCallHandler(
      SystemChannels.platform,
      (call) async {
        if (call.method == 'Clipboard.setData') {
          copiedText = (call.arguments as Map)['text'] as String?;
        }
        return null;
      },
    );
    addTearDown(() {
      TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger.setMockMethodCallHandler(
        SystemChannels.platform,
        null,
      );
    });

    final release = ReleaseUpdate(
      version: 'v1.3.0',
      notes: 'First\nSecond\nThird\nFourth\nFifth\nSixth',
      url: Uri.parse('https://github.com/mizaawa/mewhub/releases/tag/v1.3.0'),
      publishedAt: DateTime(2026, 12, 20),
    );
    await tester.pumpWidget(
      MultiProvider(
        providers: [
          ChangeNotifierProvider.value(value: env.store),
          ChangeNotifierProvider.value(value: env.app),
        ],
        child: MaterialApp(
          home: Scaffold(body: ChatDrawer(embedded: true, releaseUpdate: Future.value(release))),
        ),
      ),
    );
    await tester.pumpAndSettle();

    final card = find.byKey(const ValueKey('release-update-notice'));
    final profile = find.byKey(const ValueKey('user-profile-header'));
    final token = find.byKey(const ValueKey('sidebar-today-token'));
    expect(card, findsOneWidget);
    expect(tester.getBottomLeft(profile).dy, lessThan(tester.getTopLeft(card).dy));
    expect(tester.getBottomLeft(card).dy, lessThan(tester.getTopLeft(token).dy));
    expect(tester.getSize(card).height, lessThanOrEqualTo(72));
    expect(find.text('v1.3.0'), findsOneWidget);
    expect(find.text('First'), findsOneWidget);

    await tester.tap(card);
    await tester.pumpAndSettle();
    expect(find.byKey(const ValueKey('release-update-sheet')), findsOneWidget);
    expect(launches.where((call) => call.method == 'launch'), isEmpty);

    await tester.tap(find.byKey(const ValueKey('release-update-copy-link')));
    await tester.pump();
    expect(copiedText, 'https://github.com/mizaawa/mewhub/releases/tag/v1.3.0');
    await tester.pump(const Duration(seconds: 3));
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const ValueKey('release-update-download')));
    await tester.pump();
    expect(launches.where((call) => call.method == 'launch').length, 1);
    expect(launches.single.arguments.toString(), contains('/releases/tag/v1.3.0'));

    // Dismissing the changelog sheet leaves the drawer intact.
    Navigator.of(tester.element(find.byKey(const ValueKey('release-update-sheet')))).pop();
    await tester.pumpAndSettle();
    expect(find.byKey(const ValueKey('release-update-sheet')), findsNothing);
    expect(find.byKey(const ValueKey('release-update-notice')), findsOneWidget);

    await tester.pumpWidget(
      MaterialApp(
        home: StatsPage(statistics: UsageStatistics(now: DateTime(2026, 11, 6))),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.byKey(const ValueKey('release-update-notice')), findsNothing);
    expect(tester.takeException(), isNull);
  });

  testWidgets('controller-backed release notice persists across drawer reopen and AboutPage manual check works', (
    tester,
  ) async {
    tester.view.physicalSize = const Size(390, 844);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);

    var fetchCalls = 0;
    ReleaseCheckResult nextResult = ReleaseCheckResult(
      status: ReleaseCheckStatus.updateAvailable,
      installedVersion: '2.0.0',
      update: ReleaseUpdate(
        version: 'v2.0.1',
        title: 'MewHub 2.0.1',
        notes: '- Fixed update notice persistence\n- Added floating assistant switcher',
        url: Uri.parse('https://github.com/mizaawa/mewhub/releases/tag/v2.0.1'),
        publishedAt: DateTime(2026, 12, 26),
      ),
    );

    final controller = ReleaseUpdateController(
      versionLoader: () async => '2.0.0',
      fetcher: ({String? etag}) async {
        fetchCalls++;
        return nextResult;
      },
    );
    final env = await _TestEnv.create(tester, 'mewhub_release_controller_', releaseUpdates: controller);
    addTearDown(env.dispose);

    Widget wrapDrawer() => MultiProvider(
      providers: [
        ChangeNotifierProvider.value(value: env.store),
        ChangeNotifierProvider.value(value: env.app),
      ],
      child: MaterialApp(
        home: Scaffold(
          drawer: const ChatDrawer(),
          body: Builder(
            builder: (context) => Center(
              child: TextButton(
                key: const ValueKey('open-drawer'),
                onPressed: () => Scaffold.of(context).openDrawer(),
                child: const Text('Open'),
              ),
            ),
          ),
        ),
      ),
    );

    await tester.pumpWidget(wrapDrawer());
    await tester.pumpAndSettle();

    Future<void> waitForCheck(int expectedCalls) async {
      for (var i = 0; i < 60 && (fetchCalls < expectedCalls || controller.isChecking); i++) {
        await tester.runAsync(() => Future<void>.delayed(const Duration(milliseconds: 10)));
        await tester.pump();
      }
    }

    // Open drawer: notice fetches once via controller and appears.
    await tester.tap(find.byKey(const ValueKey('open-drawer')));
    await tester.pump();
    await waitForCheck(1);
    await tester.pumpAndSettle();
    expect(fetchCalls, 1);
    expect(controller.isChecking, isFalse);
    expect(find.byKey(const ValueKey('release-update-notice')), findsOneWidget);
    expect(find.text('v2.0.1'), findsOneWidget);

    // Close and reopen drawer: notice persists without another network fetch.
    tester.state<ScaffoldState>(find.byType(Scaffold)).closeDrawer();
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const ValueKey('open-drawer')));
    await tester.pumpAndSettle();
    expect(fetchCalls, 1);
    expect(find.byKey(const ValueKey('release-update-notice')), findsOneWidget);

    // Open sheet from notice and confirm version delta badge renders.
    await tester.tap(find.byKey(const ValueKey('release-update-notice')));
    await tester.pumpAndSettle();
    expect(find.byKey(const ValueKey('release-update-sheet')), findsOneWidget);
    expect(find.text('v2.0.0 → v2.0.1'), findsOneWidget);
    Navigator.of(tester.element(find.byKey(const ValueKey('release-update-sheet')))).pop();
    await tester.pumpAndSettle();

    // AboutPage manual check tile shows discovered version and opens sheet.
    await tester.pumpWidget(
      MultiProvider(
        key: const ValueKey('about-page-root'),
        providers: [
          ChangeNotifierProvider.value(value: env.store),
          ChangeNotifierProvider.value(value: env.app),
        ],
        child: const MaterialApp(home: AboutPage()),
      ),
    );
    await tester.pumpAndSettle();
    final checkTile = find.byKey(const ValueKey('about-check-update'));
    expect(checkTile, findsOneWidget);
    expect(find.text('发现新版本 v2.0.1'), findsOneWidget);
    await tester.tap(checkTile);
    await tester.pumpAndSettle();
    expect(find.byKey(const ValueKey('release-update-sheet')), findsOneWidget);
    Navigator.of(tester.element(find.byKey(const ValueKey('release-update-sheet')))).pop();
    await tester.pumpAndSettle();

    // Force-refresh when already up to date updates status subtitle and shows toast.
    nextResult = const ReleaseCheckResult(status: ReleaseCheckStatus.upToDate, installedVersion: '2.0.0');
    await tester.runAsync(() => controller.refresh(force: true));
    await tester.pumpAndSettle();
    expect(fetchCalls, 2);
    expect(find.text('已是最新版本'), findsOneWidget);
    await tester.tap(checkTile);
    await tester.pump();
    await waitForCheck(3);
    await tester.pumpAndSettle();
    expect(fetchCalls, 3);
    expect(controller.isChecking, isFalse);
    expect(find.text('当前已是最新版本'), findsOneWidget);
    await tester.pump(const Duration(seconds: 3));
    await tester.pumpAndSettle();
    expect(tester.takeException(), isNull);
  });
}
