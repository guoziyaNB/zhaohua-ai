import 'dart:io';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:mewhub/core/i18n.dart';
import 'package:mewhub/core/paths.dart';
import 'package:mewhub/data/database.dart';
import 'package:mewhub/data/proxy_config.dart';
import 'package:mewhub/state/settings_store.dart';
import 'package:mewhub/ui/theme.dart';
import 'package:mewhub/ui/work/work_nodes_page.dart';
import 'package:mewhub/work/work.dart';
import 'package:path/path.dart' as p;
import 'package:provider/provider.dart';
import 'package:sqflite_common_ffi/sqflite_ffi.dart';

class _ProbeCall {
  const _ProbeCall({
    required this.address,
    required this.port,
    required this.useTls,
    required this.accessSecret,
    required this.expectedSpkiPin,
    required this.name,
  });

  final String address;
  final int port;
  final bool useTls;
  final String accessSecret;
  final String? expectedSpkiPin;
  final String? name;
}

class _FakeProbeWorkState extends WorkAppState {
  _FakeProbeWorkState({required super.store, required super.db});

  final List<_ProbeCall> calls = [];

  @override
  Future<WorkConnectResult> probeAndAddNode({
    required String address,
    required String accessSecret,
    int port = 8443,
    bool useTls = true,
    String? expectedSpkiPin,
    bool allowTofuProbe = false,
    String? name,
    ProxyConfig? proxy,
    bool direct = false,
    String clientProxyId = '',
    void Function(String spkiPin)? onCertificateObserved,
  }) async {
    calls.add(
      _ProbeCall(
        address: address,
        port: port,
        useTls: useTls,
        accessSecret: accessSecret,
        expectedSpkiPin: expectedSpkiPin,
        name: name,
      ),
    );
    return WorkConnectResult(
      latencyMs: 21,
      node: WorkNode(
        id: 'node-probe-${calls.length}',
        name: name ?? address,
        address: address,
        port: port,
        useTls: useTls,
      ),
    );
  }
}

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();
  setUpAll(() {
    sqfliteFfiInit();
    databaseFactory = databaseFactoryFfi;
  });

  late Directory tmp;
  late SettingsStore store;
  late AppDatabase db;
  late _FakeProbeWorkState work;
  String clipboardText = '';

  setUp(() async {
    tmp = await Directory.systemTemp.createTemp('mewhub_node_connect_v28_');
    AppPaths.support = tmp;
    AppPaths.cache = tmp;
    FlutterSecureStorage.setMockInitialValues({});
    store = await SettingsStore.load();
    store.update((s) => s.copyWith(language: AppLang.zh));
    await store.flush();
    I18n.apply(AppLang.zh);
    db = await AppDatabase.open(p.join(tmp.path, 'mewhub.db'));
    work = _FakeProbeWorkState(store: store, db: db);
    await work.init(autoConnect: false);
    clipboardText = '';

    TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger.setMockMethodCallHandler(
      SystemChannels.platform,
      (call) async {
        if (call.method == 'Clipboard.setData') {
          final args = call.arguments as Map<dynamic, dynamic>;
          clipboardText = (args['text'] as String?) ?? '';
          return null;
        }
        if (call.method == 'Clipboard.getData') {
          return <String, dynamic>{'text': clipboardText};
        }
        return null;
      },
    );
  });

  tearDown(() async {
    work.dispose();
    store.dispose();
    await store.flush();
    await db.close();
    TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger.setMockMethodCallHandler(
      SystemChannels.platform,
      null,
    );
    for (var attempt = 0; attempt < 5; attempt++) {
      try {
        await tmp.delete(recursive: true);
        break;
      } on FileSystemException {
        if (attempt == 4) rethrow;
        await Future<void>.delayed(const Duration(milliseconds: 60));
      }
    }
  });

  Widget wrap(Widget home, {bool dark = false, Size size = const Size(412, 915)}) => MultiProvider(
    providers: [
      ChangeNotifierProvider<SettingsStore>.value(value: store),
      ChangeNotifierProvider<WorkAppState>.value(value: work),
    ],
    child: MaterialApp(
      theme: dark ? MewTheme.dark(0) : MewTheme.light(0),
      builder: (context, child) => MediaQuery(
        data: MediaQueryData(size: size, disableAnimations: true),
        child: child!,
      ),
      home: home,
    ),
  );

  TextField fieldByKey(WidgetTester tester, String key) => tester.widget<TextField>(find.byKey(ValueKey(key)));

  Future<void> tapAndSkipInitialSync(WidgetTester tester) async {
    await tester.tap(find.byKey(const ValueKey('work-connect-submit-btn')));
    for (var i = 0; i < 20; i++) {
      await tester.pump(const Duration(milliseconds: 25));
      if (find.byKey(const ValueKey('work-initial-sync-skip-btn')).evaluate().isNotEmpty) {
        break;
      }
    }
    expect(find.byKey(const ValueKey('work-initial-sync-skip-btn')), findsOneWidget);
    await tester.tap(find.byKey(const ValueKey('work-initial-sync-skip-btn')));
    await tester.pumpAndSettle();
  }

  testWidgets('flush borderless inputs are used inside form and advanced cards', (tester) async {
    tester.view.physicalSize = const Size(412, 915);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);

    await tester.pumpWidget(wrap(const WorkNodeConnectPage()));
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const ValueKey('work-connect-advanced-tile')));
    await tester.pumpAndSettle();

    for (final key in [
      'work-connect-address-field',
      'work-connect-port-field',
      'work-connect-secret-field',
      'work-connect-name-field',
      'work-connect-proxy-field',
    ]) {
      final dec = fieldByKey(tester, key).decoration!;
      expect(dec.filled, isFalse, reason: '$key must not be filled inside a card');
      expect(dec.isDense, isTrue, reason: '$key must be dense');
      expect(dec.border, InputBorder.none, reason: '$key border');
      expect(dec.enabledBorder, InputBorder.none, reason: '$key enabledBorder');
      expect(dec.focusedBorder, InputBorder.none, reason: '$key focusedBorder');
      expect(dec.errorBorder, InputBorder.none, reason: '$key errorBorder');
      expect(dec.focusedErrorBorder, InputBorder.none, reason: '$key focusedErrorBorder');
    }
  });

  testWidgets('custom port badge appears and custom port connects on bare host and https URL', (tester) async {
    tester.view.physicalSize = const Size(412, 915);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);

    Future<void> openConnectRoute() async {
      await tester.pumpWidget(
        wrap(
          Builder(
            builder: (ctx) => Scaffold(
              body: Center(
                child: FilledButton(
                  key: const ValueKey('open-connect'),
                  onPressed: () =>
                      Navigator.of(ctx).push(MaterialPageRoute<void>(builder: (_) => const WorkNodeConnectPage())),
                  child: const Text('Open'),
                ),
              ),
            ),
          ),
        ),
      );
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const ValueKey('open-connect')));
      await tester.pumpAndSettle();
    }

    // Bare host with custom port 19443
    await openConnectRoute();
    await tester.enterText(find.byKey(const ValueKey('work-connect-port-field')), '19443');
    await tester.pump();
    expect(find.byKey(const ValueKey('work-connect-port-custom-badge')), findsOneWidget);
    expect(find.text('自定义 :19443'), findsOneWidget);

    await tester.enterText(find.byKey(const ValueKey('work-connect-address-field')), '10.20.30.40');
    await tester.pump();
    expect(fieldByKey(tester, 'work-connect-port-field').controller!.text, '19443');
    await tester.enterText(find.byKey(const ValueKey('work-connect-secret-field')), 'mew_live_custom_1');
    await tester.pump();

    await tapAndSkipInitialSync(tester);
    expect(work.calls, hasLength(1));
    expect(work.calls.last.address, '10.20.30.40');
    expect(work.calls.last.port, 19443);
    expect(work.calls.last.useTls, isTrue);

    // https:// URL without explicit port overridden by custom port 2087
    await tester.tap(find.byKey(const ValueKey('open-connect')));
    await tester.pumpAndSettle();
    await tester.enterText(find.byKey(const ValueKey('work-connect-address-field')), 'https://edge.example.com');
    await tester.pump();
    expect(fieldByKey(tester, 'work-connect-port-field').controller!.text, '443');

    await tester.enterText(find.byKey(const ValueKey('work-connect-port-field')), '2087');
    await tester.pump();
    expect(find.byKey(const ValueKey('work-connect-port-custom-badge')), findsOneWidget);
    expect(find.text('自定义 :2087'), findsOneWidget);
    expect(fieldByKey(tester, 'work-connect-address-field').controller!.text, 'https://edge.example.com');
    await tester.enterText(find.byKey(const ValueKey('work-connect-secret-field')), 'mew_live_custom_2');
    await tester.pump();

    await tapAndSkipInitialSync(tester);
    expect(work.calls, hasLength(2));
    expect(work.calls.last.address, 'edge.example.com');
    expect(work.calls.last.port, 2087);
    expect(work.calls.last.useTls, isTrue);

    await tester.pump(const Duration(seconds: 3));
    await tester.pumpWidget(const SizedBox.shrink());
    await tester.pumpAndSettle();
  });

  testWidgets('two-way sync between address field, port field, scheme default, and preset chips', (tester) async {
    tester.view.physicalSize = const Size(412, 915);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);

    await tester.pumpWidget(wrap(const WorkNodeConnectPage()));
    await tester.pumpAndSettle();

    final addrFinder = find.byKey(const ValueKey('work-connect-address-field'));
    final portFinder = find.byKey(const ValueKey('work-connect-port-field'));

    // Default port is 8443 without custom badge
    expect(fieldByKey(tester, 'work-connect-port-field').controller!.text, '8443');
    expect(find.byKey(const ValueKey('work-connect-port-custom-badge')), findsNothing);

    // Typing host:9999 updates port field to 9999 and shows custom badge
    await tester.enterText(addrFinder, 'host.example.com:9999');
    await tester.pump();
    expect(fieldByKey(tester, 'work-connect-port-field').controller!.text, '9999');
    expect(find.byKey(const ValueKey('work-connect-port-custom-badge')), findsOneWidget);
    expect(find.text('自定义 :9999'), findsOneWidget);

    // Changing port field updates host:9999 -> host:2053 without stealing focus
    await tester.tap(portFinder);
    await tester.pump();
    await tester.enterText(portFinder, '2053');
    await tester.pump();
    expect(fieldByKey(tester, 'work-connect-address-field').controller!.text, 'host.example.com:2053');
    expect(find.text('自定义 :2053'), findsOneWidget);
    expect(fieldByKey(tester, 'work-connect-port-field').focusNode!.hasFocus, isTrue);

    // Tapping :8445 updates both address and port and hides custom badge
    await tester.tap(find.byKey(const ValueKey('work-connect-port-8445')));
    await tester.pump();
    expect(fieldByKey(tester, 'work-connect-address-field').controller!.text, 'host.example.com:8445');
    expect(fieldByKey(tester, 'work-connect-port-field').controller!.text, '8445');
    expect(find.byKey(const ValueKey('work-connect-port-custom-badge')), findsNothing);

    // Typing http:// without explicit port syncs port to 80 and disables TLS
    await tester.enterText(addrFinder, 'http://plain.example.com');
    await tester.pump();
    expect(fieldByKey(tester, 'work-connect-port-field').controller!.text, '80');
    await tester.tap(find.byKey(const ValueKey('work-connect-advanced-tile')));
    await tester.pumpAndSettle();
    expect(tester.widget<SwitchListTile>(find.byKey(const ValueKey('work-connect-tls-switch'))).value, isFalse);

    // Explicit https://...:443 syncs TLS on and port field updates URL port when edited
    await tester.enterText(addrFinder, 'https://secure.example.com:443');
    await tester.pump();
    expect(fieldByKey(tester, 'work-connect-port-field').controller!.text, '443');
    expect(tester.widget<SwitchListTile>(find.byKey(const ValueKey('work-connect-tls-switch'))).value, isTrue);
    await tester.enterText(portFinder, '2053');
    await tester.pump();
    expect(fieldByKey(tester, 'work-connect-address-field').controller!.text, 'https://secure.example.com:2053');

    await tester.pump(const Duration(seconds: 3));
  });

  testWidgets('invalid ports (0, 70000, empty) show validation error and block connect', (tester) async {
    tester.view.physicalSize = const Size(412, 915);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);

    await tester.pumpWidget(wrap(const WorkNodeConnectPage()));
    await tester.pumpAndSettle();

    await tester.enterText(find.byKey(const ValueKey('work-connect-address-field')), 'node.example.com');
    await tester.enterText(find.byKey(const ValueKey('work-connect-secret-field')), 'mew_live_secret');
    await tester.pump();

    for (final invalid in ['0', '70000', '']) {
      await tester.enterText(find.byKey(const ValueKey('work-connect-port-field')), invalid);
      await tester.pump();
      expect(
        find.byKey(const ValueKey('work-connect-port-custom-badge')),
        findsNothing,
        reason: 'custom badge must stay hidden for invalid port "$invalid"',
      );
      await tester.tap(find.byKey(const ValueKey('work-connect-submit-btn')));
      await tester.pump();
      expect(find.text('请输入有效的端口号（1–65535）'), findsOneWidget, reason: 'error for port "$invalid"');
      expect(work.calls, isEmpty, reason: 'probeAndAddNode must be blocked for port "$invalid"');
    }

    await tester.pump(const Duration(seconds: 3));
  });

  testWidgets('pair URI with custom port clears stale secret, name, and SPKI pin on port field edit', (tester) async {
    tester.view.physicalSize = const Size(412, 915);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);

    clipboardText = buildPairUri(
      const WorkPairPayload(
        nodeId: 'pair-custom',
        nodeName: 'Custom Edge',
        address: 'edge.example.com',
        port: 2087,
        certPin: 'tXavlf1T03xvjLqPSf052CXT1OT4rg9GXUsdm0-srdM',
        certPinShort: 'B576-AF95-FD53-D37C',
        accessSecret: 'mew_live_pair_custom',
      ),
    );

    await tester.pumpWidget(wrap(const WorkNodeConnectPage()));
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const ValueKey('work-connect-paste-uri-btn')));
    await tester.pumpAndSettle();

    expect(fieldByKey(tester, 'work-connect-address-field').controller!.text, 'edge.example.com:2087');
    expect(fieldByKey(tester, 'work-connect-port-field').controller!.text, '2087');
    expect(fieldByKey(tester, 'work-connect-secret-field').controller!.text, 'mew_live_pair_custom');
    expect(fieldByKey(tester, 'work-connect-name-field').controller!.text, 'Custom Edge');
    expect(find.byKey(const ValueKey('work-connect-pinned-fp-badge')), findsOneWidget);
    expect(find.byKey(const ValueKey('work-connect-port-custom-badge')), findsOneWidget);

    await tester.enterText(find.byKey(const ValueKey('work-connect-port-field')), '2053');
    await tester.pumpAndSettle();

    expect(fieldByKey(tester, 'work-connect-address-field').controller!.text, 'edge.example.com:2053');
    expect(fieldByKey(tester, 'work-connect-secret-field').controller!.text, isEmpty);
    expect(fieldByKey(tester, 'work-connect-name-field').controller!.text, isEmpty);
    expect(find.byKey(const ValueKey('work-connect-pinned-fp-badge')), findsNothing);
    expect(find.text('自定义 :2053'), findsOneWidget);

    await tester.pump(const Duration(seconds: 3));
    await tester.pumpWidget(const SizedBox.shrink());
    await tester.pumpAndSettle();
  });

  testWidgets('zero overflow at 360x640 and 412x915 across light and dark modes', (tester) async {
    clipboardText = buildPairUri(
      const WorkPairPayload(
        nodeId: 'pair-layout',
        nodeName: 'Long Node Name Tokyo Workstation',
        address: 'long-subdomain.example.com',
        port: 19443,
        certPin: 'tXavlf1T03xvjLqPSf052CXT1OT4rg9GXUsdm0-srdM',
        certPinShort: 'B576-AF95-FD53-D37C',
        accessSecret: 'mew_live_layout_check',
        agentKind: 'opencode',
        engineId: 'opencode',
      ),
    );

    for (final cfg in [
      (size: const Size(360, 640), dark: false),
      (size: const Size(360, 640), dark: true),
      (size: const Size(412, 915), dark: false),
      (size: const Size(412, 915), dark: true),
    ]) {
      tester.view.physicalSize = cfg.size;
      tester.view.devicePixelRatio = 1;

      await tester.pumpWidget(wrap(const WorkNodeConnectPage(), dark: cfg.dark, size: cfg.size));
      await tester.pumpAndSettle();

      await tester.tap(find.byKey(const ValueKey('work-connect-paste-uri-btn')));
      await tester.pumpAndSettle();
      expect(find.byKey(const ValueKey('work-connect-port-custom-badge')), findsOneWidget);

      final advTile = find.byKey(const ValueKey('work-connect-advanced-tile'));
      await tester.scrollUntilVisible(advTile, 200, scrollable: find.byType(Scrollable).first);
      await tester.ensureVisible(advTile);
      await tester.pumpAndSettle();
      await tester.tap(advTile);
      await tester.pumpAndSettle();

      final deployLink = find.byKey(const ValueKey('work-connect-goto-deploy-btn'));
      await tester.scrollUntilVisible(deployLink, 200, scrollable: find.byType(Scrollable).first);
      await tester.ensureVisible(deployLink);
      await tester.pumpAndSettle();

      expect(tester.takeException(), isNull, reason: 'No overflow on $cfg');
      await tester.pump(const Duration(seconds: 3));
      await tester.pumpWidget(const SizedBox.shrink());
      await tester.pumpAndSettle();
    }
    tester.view.reset();
  });
}
