import 'dart:async';
import 'dart:io';
import 'dart:math' as math;

import 'package:flutter/material.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:mewhub/core/i18n.dart';
import 'package:mewhub/core/paths.dart';
import 'package:mewhub/data/database.dart';
import 'package:mewhub/state/app_state.dart';
import 'package:mewhub/state/settings_store.dart';
import 'package:mewhub/state/tts.dart';
import 'package:mewhub/ui/theme.dart';
import 'package:mewhub/ui/work/work_composer.dart';
import 'package:mewhub/ui/work/work_drawer_panel.dart';
import 'package:mewhub/ui/work/work_page.dart';
import 'package:mewhub/ui/work/work_tool_cards.dart';
import 'package:mewhub/work/work.dart';
import 'package:provider/provider.dart';
import 'package:sqflite_common_ffi/sqflite_ffi.dart';

class _V26FakeTransport extends Fake implements WorkTransportClient {
  _V26FakeTransport({required this.node, this.onStateChanged});

  @override
  final WorkNode node;
  final void Function(WorkConnectionState state, String? error)? onStateChanged;

  bool connected = true;
  List<WorkWorkspaceInfo> remoteWorkspaces = [];
  List<WorkSession> remoteSessions = [];
  List<WorkEvent> remoteEvents = [];
  Map<String, List<WorkGitBranch>> branchesByWorkspace = {};
  final List<String> fetchedBranchWorkspaces = [];
  final List<({String workspaceId, bool? pinned})> updateWorkspaceCalls = [];
  final List<({String sessionId, String? workspaceId, String? gitBranch, bool? pinned})> updateSessionCalls = [];
  final List<({String workspaceId, String branch, bool create})> checkoutCalls = [];
  final StreamController<WorkEvent> _eventsCtrl = StreamController<WorkEvent>.broadcast();

  void emitEvent(WorkEvent event) {
    remoteEvents = [...remoteEvents, event];
    _eventsCtrl.add(event);
  }

  @override
  bool get isConnected => connected;

  @override
  Stream<WorkEvent> get events => _eventsCtrl.stream;

  @override
  Future<void> connect() async {
    connected = true;
    onStateChanged?.call(WorkConnectionState.connected, null);
  }

  @override
  Future<void> close() async {
    connected = false;
    onStateChanged?.call(WorkConnectionState.disconnected, null);
    await _eventsCtrl.close();
  }

  @override
  Future<void> sendAck(String sessionId, int seq) async {}

  @override
  Future<WorkNodeCapabilities> fetchCapabilities() async =>
      WorkNodeCapabilities(nodeId: node.id, nodeName: node.name, packVersion: '2.6.0', workspaces: remoteWorkspaces);

  @override
  Future<List<WorkWorkspaceInfo>> listWorkspaces() async => List<WorkWorkspaceInfo>.from(remoteWorkspaces);

  @override
  Future<WorkWorkspaceInfo> updateWorkspace(
    String workspaceId, {
    String? name,
    String? path,
    bool createIfMissing = false,
    bool moveFiles = false,
    String? defaultEngine,
    String? defaultModel,
    String? approvalPolicy,
    bool? sandboxNetwork,
    bool? pinned,
  }) async {
    updateWorkspaceCalls.add((workspaceId: workspaceId, pinned: pinned));
    WorkWorkspaceInfo? updated;
    remoteWorkspaces = [
      for (final ws in remoteWorkspaces)
        if (ws.id == workspaceId)
          updated = ws.copyWith(
            name: name ?? ws.name,
            path: path ?? ws.path,
            defaultEngine: defaultEngine ?? ws.defaultEngine,
            defaultModel: defaultModel ?? ws.defaultModel,
            approvalPolicy: approvalPolicy ?? ws.approvalPolicy,
            sandboxNetwork: sandboxNetwork ?? ws.sandboxNetwork,
            pinned: pinned ?? ws.pinned,
          )
        else
          ws,
    ];
    return updated ?? WorkWorkspaceInfo(id: workspaceId, name: name ?? workspaceId, path: path ?? '/srv/$workspaceId');
  }

  @override
  Future<List<WorkSession>> listRemoteSessions({String? workspaceId, bool includeArchived = false}) async {
    if (workspaceId == null || workspaceId.isEmpty) {
      return List<WorkSession>.from(remoteSessions);
    }
    return remoteSessions.where((s) => s.workspacePath == workspaceId).toList();
  }

  @override
  Future<WorkSession?> updateRemoteSession(
    String sessionId, {
    String? title,
    String? modelRef,
    WorkApprovalPolicy? approvalPolicy,
    WorkReasoningEffort? reasoningEffort,
    WorkExecutionTier? executionTier,
    bool? pinned,
    String? workspaceId,
    String? gitBranch,
  }) async {
    updateSessionCalls.add((sessionId: sessionId, workspaceId: workspaceId, gitBranch: gitBranch, pinned: pinned));
    WorkSession? updated;
    remoteSessions = [
      for (final s in remoteSessions)
        if (s.id == sessionId)
          updated = s.copyWith(
            title: title ?? s.title,
            modelRef: modelRef ?? s.modelRef,
            approvalPolicy: approvalPolicy ?? s.approvalPolicy,
            reasoningEffort: reasoningEffort ?? s.reasoningEffort,
            executionTier: executionTier ?? s.executionTier,
            pinned: pinned ?? s.pinned,
            workspacePath: workspaceId ?? s.workspacePath,
            workspaceName: workspaceId == '_none'
                ? ''
                : (workspaceId != null
                      ? (remoteWorkspaces.where((w) => w.id == workspaceId).firstOrNull?.name ?? workspaceId)
                      : s.workspaceName),
            gitBranch: gitBranch ?? (workspaceId == '_none' ? '' : s.gitBranch),
          )
        else
          s,
    ];
    return updated;
  }

  @override
  Future<WorkSession> createRemoteSession({
    required String workspaceId,
    String? title,
    String? modelRef,
    WorkApprovalPolicy? approvalPolicy,
    WorkReasoningEffort? reasoningEffort,
    WorkExecutionTier? executionTier,
    bool? pinned,
    String? engineId,
  }) async {
    final ws = remoteWorkspaces.where((w) => w.id == workspaceId || w.path == workspaceId).firstOrNull;
    final created = WorkSession(
      id: 'created-${remoteSessions.length + 1}',
      nodeId: node.id,
      workspacePath: workspaceId,
      workspaceName: workspaceId == '_none' ? '' : (ws?.name ?? ''),
      title: title ?? '',
      modelRef: modelRef ?? '',
      approvalPolicy: approvalPolicy ?? WorkApprovalPolicy.ask,
      reasoningEffort: reasoningEffort ?? WorkReasoningEffort.high,
      executionTier: executionTier ?? WorkExecutionTier.standard,
      pinned: pinned ?? false,
      engineId: engineId ?? node.codingEngine.id,
      gitBranch: workspaceId == '_none' ? '' : (ws?.gitBranch ?? ''),
    );
    remoteSessions = [created, ...remoteSessions];
    return created;
  }

  @override
  Future<({List<WorkEvent> events, int headSeq, bool hasMore})> fetchSessionEvents(
    String sessionId, {
    int afterSeq = 0,
    int limit = 500,
  }) async {
    final matching = remoteEvents.where((e) => e.sessionId == sessionId && e.seq > afterSeq).take(limit).toList();
    final head = matching.isEmpty ? afterSeq : matching.map((e) => e.seq).reduce(math.max);
    return (events: matching, headSeq: head, hasMore: false);
  }

  @override
  Future<List<WorkQueuedMessage>> fetchSessionQueue(String sessionId) async => const [];

  @override
  Future<List<WorkSkillInfo>> listSkills({String? workspaceId}) async => const [];

  @override
  Future<void> subscribeSession(String sessionId, {int lastSeq = 0}) async {}

  @override
  Future<void> unsubscribeSession(String sessionId) async {}

  @override
  Future<WorkVaultSyncStatus> fetchSyncStatus() async => const WorkVaultSyncStatus();

  @override
  Future<List<WorkGitBranch>> gitBranches(String wid) async {
    fetchedBranchWorkspaces.add(wid);
    return List<WorkGitBranch>.from(branchesByWorkspace[wid] ?? const []);
  }

  @override
  Future<Map<String, dynamic>> gitCheckout(String wid, {required String branch, bool create = false}) async {
    checkoutCalls.add((workspaceId: wid, branch: branch, create: create));
    final resolved = branch.startsWith('origin/') ? branch.substring(7) : branch;
    remoteWorkspaces = [
      for (final ws in remoteWorkspaces)
        if (ws.id == wid) ws.copyWith(gitBranch: resolved) else ws,
    ];
    return {
      'ok': true,
      'branch': resolved,
      'workspace': remoteWorkspaces.where((w) => w.id == wid).firstOrNull?.toJson(),
    };
  }
}

class _TestHarness {
  _TestHarness({required this.root, required this.store, required this.db, required this.app});

  final Directory root;
  final SettingsStore store;
  final AppDatabase db;
  final AppState app;

  Future<void> dispose() async {
    app.dispose();
    store.dispose();
    await store.flush();
    await db.close();
    for (var attempt = 0; attempt < 10; attempt++) {
      try {
        if (await root.exists()) {
          await root.delete(recursive: true);
        }
        break;
      } on FileSystemException {
        if (attempt == 9) rethrow;
        await Future<void>.delayed(const Duration(milliseconds: 80));
      }
    }
  }
}

Future<_TestHarness> _createHarness() async {
  final root = await Directory.systemTemp.createTemp('mewhub_v26_test_');
  AppPaths.support = root;
  AppPaths.cache = root;
  await AppPaths.files.create(recursive: true);
  FlutterSecureStorage.setMockInitialValues({});
  final store = await SettingsStore.load();
  store.update((s) => s.copyWith(language: AppLang.zh, onboarded: true));
  await store.flush();
  I18n.apply(AppLang.zh);
  final db = await AppDatabase.open('${root.path}/mewhub.db');
  final app = AppState(store: store, db: db);
  await app.init();
  return _TestHarness(root: root, store: store, db: db, app: app);
}

Future<WorkAppState> _connectFakeNode(
  _TestHarness h, {
  required WorkNode node,
  required void Function(_V26FakeTransport t) configure,
  required void Function(_V26FakeTransport t) onCreated,
}) async {
  final work = WorkAppState(
    store: h.store,
    db: h.db,
    transportFactory:
        ({
          required node,
          required secrets,
          proxy,
          direct = false,
          onTokenRefreshed,
          onLatencyMeasured,
          onConnectionStateChanged,
        }) {
          final t = _V26FakeTransport(node: node, onStateChanged: onConnectionStateChanged);
          configure(t);
          onCreated(t);
          return t;
        },
  );
  await work.init(autoConnect: false);
  await work.saveNode(
    node,
    secrets: const WorkNodeSecrets(
      accessSecret: 'secret',
      deviceId: 'dev-v26',
      deviceEd25519PrivB64: 'priv-key',
      accessToken: 'tok-v26',
    ),
  );
  work.selectNode(node.id);
  await work.connectNode(node.id);
  await work.refreshActiveWorkspaces();
  await work.refreshAllConnectedSessions();
  return work;
}

Widget _wrap({
  required _TestHarness h,
  required WorkAppState work,
  required Widget child,
  bool dark = false,
  bool disableAnimations = false,
}) => MultiProvider(
  providers: [
    ChangeNotifierProvider<SettingsStore>.value(value: h.store),
    ChangeNotifierProvider<AppState>.value(value: h.app),
    ChangeNotifierProvider<WorkAppState>.value(value: work),
    ChangeNotifierProvider(create: (_) => TtsService()),
  ],
  child: MaterialApp(
    debugShowCheckedModeBanner: false,
    theme: dark ? MewTheme.dark(0) : MewTheme.light(0),
    builder: (context, inner) => MediaQuery(
      data: MediaQuery.of(context).copyWith(disableAnimations: disableAnimations),
      child: inner!,
    ),
    home: child,
  ),
);

Future<void> _frames(WidgetTester tester, [int count = 12]) async {
  for (var i = 0; i < count; i++) {
    await tester.pump(const Duration(milliseconds: 24));
  }
}

List<WorkDiffFile> _buildDiffFiles(int count) => [
  for (var i = 1; i <= count; i++)
    WorkDiffFile(
      path: 'lib/features/module_$i/item_$i.dart',
      status: switch (i % 4) {
        1 => 'A',
        2 => 'M',
        3 => 'D',
        _ => 'R',
      },
      additions: i * 5,
      deletions: i * 2,
      hunks: [
        WorkDiffHunk(id: 'h-$i-1', header: '@@ -1,3 +1,5 @@', lines: ['+final v$i = $i;']),
        if (i.isEven) WorkDiffHunk(id: 'h-$i-2', header: '@@ -10,2 +12,4 @@', lines: ['-old$i', '+new$i']),
      ],
    ),
];

List<WorkSession> _buildScratchSessions(String nodeId, int count, {String? needleTitleAt}) {
  final base = DateTime(2026, 12, 28, 12, 0);
  return [
    for (var i = 1; i <= count; i++)
      WorkSession(
        id: 'scratch-${i.toString().padLeft(2, '0')}',
        nodeId: nodeId,
        workspacePath: '_none',
        title: needleTitleAt != null && i == count ? needleTitleAt : 'Scratch Chat ${i.toString().padLeft(2, '0')}',
        updatedAt: base.subtract(Duration(minutes: i)),
      ),
  ];
}

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();
  setUpAll(() {
    sqfliteFfiInit();
    databaseFactory = databaseFactoryFfi;
  });

  setUp(() {
    I18n.apply(AppLang.zh);
    WorkDrawerPanel.resetPersistedStateForTest();
  });

  group('v2.6.0 Diff Card & Timeline Consolidation', () {
    testWidgets('Mid-run collapses files, hides paths initially, and has zero Review Diff button', (tester) async {
      final entry = DiffSummaryEntry(id: 'diff-run-1', turnId: 't-1', seq: 5, tsMs: 1000, files: _buildDiffFiles(3));
      String? reviewedPath;

      await tester.pumpWidget(
        MaterialApp(
          theme: MewTheme.light(0),
          home: Scaffold(
            body: SingleChildScrollView(
              padding: const EdgeInsets.all(14),
              child: WorkDiffSummaryCard(
                entry: entry,
                isRunning: true,
                editCount: 3,
                onReviewDiff: (files, path) => reviewedPath = path,
              ),
            ),
          ),
        ),
      );
      await _frames(tester);

      expect(find.byKey(const ValueKey('work-diff-running-diff-run-1')), findsOneWidget);
      expect(find.byKey(const ValueKey('work-diff-summary-diff-run-1')), findsNothing);
      expect(find.text('修改中'), findsOneWidget);
      expect(find.text('item_1.dart'), findsNothing);
      expect(find.text('审阅 Diff'), findsNothing);
      expect(find.text('Review Diff'), findsNothing);
      expect(find.text('Review'), findsNothing);

      // Optional peek expansion shows files and tapping triggers onReviewDiff.
      await tester.tap(find.byKey(const ValueKey('work-diff-running-diff-run-1')));
      await _frames(tester);
      expect(find.text('item_1.dart'), findsOneWidget);
      await tester.tap(find.text('item_1.dart'));
      await _frames(tester, 4);
      expect(reviewedPath, 'lib/features/module_1/item_1.dart');
      expect(tester.takeException(), isNull);
    });

    testWidgets(
      'Completed transition shows stats, caps at 5 files with show-all toggle, zero overflow at 360x800 & 1280x800 light/dark',
      (tester) async {
        final files = _buildDiffFiles(7);
        final entry = DiffSummaryEntry(
          id: 'diff-fin-1',
          turnId: 't-1',
          seq: 10,
          tsMs: 2000,
          files: files,
          checkpointId: 'cp-abcdef123456',
        );
        final totalAdd = files.fold<int>(0, (s, f) => s + f.additions);
        final totalDel = files.fold<int>(0, (s, f) => s + f.deletions);

        for (final variant in const [
          (size: Size(360, 800), dark: false),
          (size: Size(360, 800), dark: true),
          (size: Size(1280, 800), dark: false),
          (size: Size(1280, 800), dark: true),
        ]) {
          tester.view.physicalSize = variant.size;
          tester.view.devicePixelRatio = 1;
          addTearDown(tester.view.reset);

          Widget buildHost(bool running) => MaterialApp(
            key: ValueKey(variant),
            theme: variant.dark ? MewTheme.dark(0) : MewTheme.light(0),
            home: Scaffold(
              body: SingleChildScrollView(
                padding: const EdgeInsets.all(14),
                child: WorkDiffSummaryCard(
                  entry: entry,
                  isRunning: running,
                  editCount: 4,
                  changeCount: 10,
                  onReviewDiff: (_, _) {},
                  onRollbackCheckpoint: (_) {},
                ),
              ),
            ),
          );

          await tester.pumpWidget(buildHost(true));
          await _frames(tester, 8);
          expect(find.byKey(const ValueKey('work-diff-running-diff-fin-1')), findsOneWidget);
          expect(find.text('item_1.dart'), findsNothing);

          // Transition isRunning: true -> false.
          await tester.pumpWidget(buildHost(false));
          await _frames(tester, 20);

          expect(find.byKey(const ValueKey('work-diff-running-diff-fin-1')), findsNothing);
          expect(find.byKey(const ValueKey('work-diff-summary-diff-fin-1')), findsOneWidget);
          expect(find.text('项目变更'), findsOneWidget);
          expect(find.text('已完成'), findsOneWidget);
          expect(find.text('7 个文件'), findsOneWidget);
          expect(find.text('10 处修改'), findsOneWidget);
          expect(find.text('4 次变更'), findsOneWidget);
          expect(find.text('+$totalAdd'), findsOneWidget);
          expect(find.text('-$totalDel'), findsOneWidget);
          expect(find.text('审阅 Diff'), findsNothing);
          expect(find.text('Review Diff'), findsNothing);
          expect(find.text('Review'), findsNothing);

          // First 5 files visible, 6th and 7th hidden initially.
          expect(find.text('item_5.dart'), findsOneWidget);
          expect(find.text('item_6.dart'), findsNothing);
          expect(find.text('item_7.dart'), findsNothing);

          final showAllBtn = find.byKey(const ValueKey('work-diff-show-all-diff-fin-1'));
          expect(showAllBtn, findsOneWidget);
          expect(find.text('查看全部 (7 个文件)'), findsOneWidget);

          await tester.ensureVisible(showAllBtn);
          await tester.tap(showAllBtn);
          await _frames(tester, 16);
          expect(find.text('item_6.dart'), findsOneWidget);
          expect(find.text('item_7.dart'), findsOneWidget);
          expect(find.text('收起部分文件'), findsOneWidget);

          // Toggle back to 5 files.
          await tester.ensureVisible(showAllBtn);
          await tester.tap(showAllBtn);
          await _frames(tester, 16);
          expect(find.text('item_6.dart'), findsNothing);
          expect(find.text('item_7.dart'), findsNothing);
          expect(tester.takeException(), isNull);
        }
      },
    );

    testWidgets('Empty WorkDiffSummaryCard renders nothing in running and completed states', (tester) async {
      const emptyEntry = DiffSummaryEntry(id: 'diff-empty', turnId: 't-empty', seq: 1, tsMs: 1000, files: []);
      for (final running in [true, false]) {
        await tester.pumpWidget(
          MaterialApp(
            theme: MewTheme.light(0),
            home: Scaffold(
              body: WorkDiffSummaryCard(entry: emptyEntry, isRunning: running, onReviewDiff: (_, _) {}),
            ),
          ),
        );
        await _frames(tester, 4);
        expect(find.byKey(const ValueKey('work-diff-running-diff-empty')), findsNothing);
        expect(find.byKey(const ValueKey('work-diff-summary-diff-empty')), findsNothing);
        expect(find.text('项目变更'), findsNothing);
        expect(find.text('代码变更'), findsNothing);
        expect(tester.takeException(), isNull);
      }
    });

    testWidgets(
      'WorkPage consolidates multiple file.diff_updated events into one bottom-of-segment card across running -> completed',
      (tester) async {
        tester.view.physicalSize = const Size(390, 900);
        tester.view.devicePixelRatio = 1;
        addTearDown(tester.view.reset);

        final h = await tester.runAsync(_createHarness);
        late _V26FakeTransport transport;
        final node = WorkNode(id: 'node-diff', name: 'Diff VPS', address: 'diff.example.com');
        final work = await tester.runAsync(
          () => _connectFakeNode(
            h!,
            node: node,
            configure: (t) {
              t.remoteWorkspaces = const [
                WorkWorkspaceInfo(id: 'ws-1', name: 'MewHub', path: '/srv/mewhub', isGitRepo: true, gitBranch: 'main'),
              ];
              t.remoteSessions = [
                WorkSession(
                  id: 'sess-diff',
                  nodeId: node.id,
                  workspacePath: 'ws-1',
                  workspaceName: 'MewHub',
                  title: 'Diff Consolidation Task',
                  state: WorkSessionState.running,
                  gitBranch: 'main',
                ),
              ];
              t.branchesByWorkspace['ws-1'] = const [
                WorkGitBranch(name: 'main', current: true),
                WorkGitBranch(name: 'feat/v26'),
              ];
              t.remoteEvents = [
                WorkEvent(
                  eventId: 'e-1',
                  nodeId: node.id,
                  sessionId: 'sess-diff',
                  turnId: 'turn-1',
                  seq: 1,
                  tsMs: 1001,
                  type: 'turn.started',
                  payload: const {'prompt': 'Update 6 files'},
                ),
                WorkEvent(
                  eventId: 'e-2',
                  nodeId: node.id,
                  sessionId: 'sess-diff',
                  turnId: 'turn-1',
                  itemId: 'msg-1',
                  seq: 2,
                  tsMs: 1002,
                  type: 'message.completed',
                  payload: const {'text': 'All six files have been updated.'},
                ),
                WorkEvent(
                  eventId: 'e-3',
                  nodeId: node.id,
                  sessionId: 'sess-diff',
                  turnId: 'turn-1',
                  seq: 3,
                  tsMs: 1003,
                  type: 'file.diff_updated',
                  payload: {
                    'files': [for (final f in _buildDiffFiles(3)) f.toJson()],
                  },
                ),
                WorkEvent(
                  eventId: 'e-4',
                  nodeId: node.id,
                  sessionId: 'sess-diff',
                  turnId: 'turn-1',
                  seq: 4,
                  tsMs: 1004,
                  type: 'file.diff_updated',
                  payload: {
                    'files': [for (final f in _buildDiffFiles(6)) f.toJson()],
                  },
                ),
              ];
            },
            onCreated: (t) => transport = t,
          ),
        );
        addTearDown(() async {
          work!.dispose();
          await tester.runAsync(h!.dispose);
        });

        await tester.runAsync(() async {
          await work!.openSession('sess-diff');
          await Future<void>.delayed(const Duration(milliseconds: 80));
        });
        await tester.pumpWidget(_wrap(h: h!, work: work!, child: const WorkPage(), disableAnimations: true));
        await _frames(tester, 20);

        // Single collapsed running card below assistant message, paths hidden, no Review button.
        final runningFinder = find.byWidgetPredicate(
          (w) => w.key is ValueKey<String> && (w.key! as ValueKey<String>).value.startsWith('work-diff-running-'),
        );
        expect(runningFinder, findsOneWidget);
        expect(
          find.byWidgetPredicate(
            (w) => w.key is ValueKey<String> && (w.key! as ValueKey<String>).value.startsWith('work-diff-summary-'),
          ),
          findsNothing,
        );
        expect(find.text('item_1.dart'), findsNothing);
        expect(find.text('审阅 Diff'), findsNothing);

        final msgFinder = find.text('All six files have been updated.');
        expect(msgFinder, findsOneWidget);
        expect(tester.getTopLeft(runningFinder).dy, greaterThan(tester.getTopLeft(msgFinder).dy));

        // Transition turn -> completed: swaps to single completed summary card below message.
        transport.emitEvent(
          WorkEvent(
            eventId: 'e-5',
            nodeId: node.id,
            sessionId: 'sess-diff',
            turnId: 'turn-1',
            seq: 5,
            tsMs: 1005,
            type: 'turn.completed',
            payload: const {},
          ),
        );
        await tester.runAsync(() => Future<void>.delayed(const Duration(milliseconds: 50)));
        await _frames(tester, 24);

        final summaryFinder = find.byWidgetPredicate(
          (w) => w.key is ValueKey<String> && (w.key! as ValueKey<String>).value.startsWith('work-diff-summary-'),
        );
        expect(runningFinder, findsNothing);
        expect(summaryFinder, findsOneWidget);
        expect(tester.getTopLeft(summaryFinder).dy, greaterThan(tester.getTopLeft(msgFinder).dy));
        expect(find.text('6 个文件'), findsOneWidget);
        expect(find.text('2 次变更'), findsOneWidget);
        expect(find.text('item_5.dart'), findsOneWidget);
        expect(find.text('item_6.dart'), findsNothing);
        expect(find.text('审阅 Diff'), findsNothing);

        final showAll = find.byWidgetPredicate(
          (w) => w.key is ValueKey<String> && (w.key! as ValueKey<String>).value.startsWith('work-diff-show-all-'),
        );
        expect(showAll, findsOneWidget);
        await tester.ensureVisible(showAll);
        await tester.tap(showAll);
        await _frames(tester, 16);
        expect(find.text('item_6.dart'), findsOneWidget);
        expect(tester.takeException(), isNull);
      },
    );
  });

  group('v2.6.0 Sidebar Split, Pagination & Pinning', () {
    testWidgets('No work-folder-_none box; Projects header sits above Conversations header with flat rows', (
      tester,
    ) async {
      tester.view.physicalSize = const Size(360, 800);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);

      final h = await tester.runAsync(_createHarness);
      final node = WorkNode(id: 'node-sb', name: 'Sidebar VPS', address: 'sb.example.com');
      final work = await tester.runAsync(
        () => _connectFakeNode(
          h!,
          node: node,
          configure: (t) {
            t.remoteWorkspaces = const [WorkWorkspaceInfo(id: 'ws-a', name: 'Alpha Repo', path: '/srv/alpha')];
            t.remoteSessions = _buildScratchSessions(node.id, 3);
          },
          onCreated: (_) {},
        ),
      );
      addTearDown(() async {
        work!.dispose();
        await tester.runAsync(h!.dispose);
      });

      await tester.pumpWidget(
        _wrap(
          h: h!,
          work: work!,
          child: Scaffold(
            body: SizedBox(width: 316, child: WorkDrawerPanel(embedded: false, onClose: () {})),
          ),
        ),
      );
      await _frames(tester);

      expect(find.byKey(const ValueKey('work-folder-_none')), findsNothing);
      expect(find.byKey(const ValueKey('work-sidebar-projects-header')), findsOneWidget);
      expect(find.byKey(const ValueKey('work-sidebar-conversations-header')), findsOneWidget);
      expect(find.byKey(const ValueKey('work-scratch-new')), findsOneWidget);
      expect(find.byKey(const ValueKey('work-scratch-menu')), findsOneWidget);
      expect(
        tester.getTopLeft(find.byKey(const ValueKey('work-sidebar-projects-header'))).dy,
        lessThan(tester.getTopLeft(find.byKey(const ValueKey('work-sidebar-conversations-header'))).dy),
      );
      expect(find.byKey(const ValueKey('work-session-scratch-01')), findsOneWidget);
      expect(find.byKey(const ValueKey('work-session-scratch-03')), findsOneWidget);
      expect(tester.takeException(), isNull);
    });

    testWidgets('Mobile 360x800 paginates 22 scratch sessions at 15 with show-more and show-less', (tester) async {
      tester.view.physicalSize = const Size(360, 800);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);

      final h = await tester.runAsync(_createHarness);
      final node = WorkNode(id: 'node-m', name: 'Mobile VPS', address: 'm.example.com');
      final work = await tester.runAsync(
        () => _connectFakeNode(
          h!,
          node: node,
          configure: (t) {
            t.remoteSessions = _buildScratchSessions(node.id, 22);
          },
          onCreated: (_) {},
        ),
      );
      addTearDown(() async {
        work!.dispose();
        await tester.runAsync(h!.dispose);
      });

      await tester.pumpWidget(
        _wrap(
          h: h!,
          work: work!,
          child: Scaffold(
            body: SizedBox(width: 316, child: WorkDrawerPanel(embedded: false, onClose: () {})),
          ),
        ),
      );
      await _frames(tester);

      final scrollable = find
          .descendant(
            of: find.byType(WorkDrawerPanel),
            matching: find.byWidgetPredicate((w) => w is Scrollable && w.axisDirection == AxisDirection.down),
          )
          .first;
      expect(find.byKey(const ValueKey('work-session-scratch-01')), findsOneWidget);
      await tester.scrollUntilVisible(
        find.byKey(const ValueKey('work-scratch-show-more')),
        250,
        scrollable: scrollable,
      );
      await _frames(tester, 6);
      expect(find.byKey(const ValueKey('work-session-scratch-15')), findsOneWidget);
      expect(find.byKey(const ValueKey('work-session-scratch-16')), findsNothing);
      expect(find.text('查看更多 (还有 7 条)'), findsOneWidget);

      await tester.tap(find.byKey(const ValueKey('work-scratch-show-more')));
      await _frames(tester);
      await tester.scrollUntilVisible(
        find.byKey(const ValueKey('work-scratch-show-less')),
        250,
        scrollable: scrollable,
      );
      await _frames(tester, 6);
      expect(find.byKey(const ValueKey('work-session-scratch-22')), findsOneWidget);
      expect(find.byKey(const ValueKey('work-scratch-show-more')), findsNothing);
      expect(find.byKey(const ValueKey('work-scratch-show-less')), findsOneWidget);

      await tester.tap(find.byKey(const ValueKey('work-scratch-show-less')));
      await _frames(tester);
      expect(find.byKey(const ValueKey('work-session-scratch-16')), findsNothing);
      expect(find.byKey(const ValueKey('work-scratch-show-more')), findsOneWidget);
      expect(tester.takeException(), isNull);
    });

    testWidgets('Desktop 1280x800 embedded paginates 36 scratch sessions at 30 with show-more', (tester) async {
      tester.view.physicalSize = const Size(1280, 800);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);

      final h = await tester.runAsync(_createHarness);
      final node = WorkNode(id: 'node-d', name: 'Desktop VPS', address: 'd.example.com');
      final work = await tester.runAsync(
        () => _connectFakeNode(
          h!,
          node: node,
          configure: (t) {
            t.remoteSessions = _buildScratchSessions(node.id, 36);
          },
          onCreated: (_) {},
        ),
      );
      addTearDown(() async {
        work!.dispose();
        await tester.runAsync(h!.dispose);
      });

      await tester.pumpWidget(
        _wrap(
          h: h!,
          work: work!,
          child: Scaffold(
            body: Row(
              children: [
                SizedBox(width: 316, child: WorkDrawerPanel(embedded: true, onClose: () {})),
                const Expanded(child: SizedBox()),
              ],
            ),
          ),
        ),
      );
      await _frames(tester);

      final scrollable = find
          .descendant(
            of: find.byType(WorkDrawerPanel),
            matching: find.byWidgetPredicate((w) => w is Scrollable && w.axisDirection == AxisDirection.down),
          )
          .first;
      await tester.scrollUntilVisible(
        find.byKey(const ValueKey('work-scratch-show-more')),
        350,
        scrollable: scrollable,
      );
      await _frames(tester, 6);
      expect(find.byKey(const ValueKey('work-session-scratch-30')), findsOneWidget);
      expect(find.byKey(const ValueKey('work-session-scratch-31')), findsNothing);
      expect(find.text('查看更多 (还有 6 条)'), findsOneWidget);

      await tester.tap(find.byKey(const ValueKey('work-scratch-show-more')));
      await _frames(tester);
      await tester.scrollUntilVisible(
        find.byKey(const ValueKey('work-scratch-show-less')),
        350,
        scrollable: scrollable,
      );
      await _frames(tester, 6);
      expect(find.byKey(const ValueKey('work-session-scratch-36')), findsOneWidget);
      expect(find.byKey(const ValueKey('work-scratch-show-more')), findsNothing);
      expect(tester.takeException(), isNull);
    });

    testWidgets('Search bypasses 15/30 pagination cap', (tester) async {
      tester.view.physicalSize = const Size(360, 800);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);

      final h = await tester.runAsync(_createHarness);
      final node = WorkNode(id: 'node-srch', name: 'Search VPS', address: 'srch.example.com');
      final work = await tester.runAsync(
        () => _connectFakeNode(
          h!,
          node: node,
          configure: (t) {
            t.remoteSessions = _buildScratchSessions(node.id, 22, needleTitleAt: 'Deep needle item');
          },
          onCreated: (_) {},
        ),
      );
      addTearDown(() async {
        work!.dispose();
        await tester.runAsync(h!.dispose);
      });

      await tester.pumpWidget(
        _wrap(
          h: h!,
          work: work!,
          child: Scaffold(
            body: SizedBox(width: 316, child: WorkDrawerPanel(embedded: false, onClose: () {})),
          ),
        ),
      );
      await _frames(tester);

      expect(find.byKey(const ValueKey('work-session-scratch-22')), findsNothing);
      await tester.enterText(find.byKey(const ValueKey('work-drawer-search')), 'needle');
      await _frames(tester);
      expect(find.byKey(const ValueKey('work-session-scratch-22')), findsOneWidget);
      expect(find.byKey(const ValueKey('work-scratch-show-more')), findsNothing);
      expect(tester.takeException(), isNull);
    });

    testWidgets('Pinning a project sorts it first with pin badge and persists in SettingsStore; unpinning reverses', (
      tester,
    ) async {
      tester.view.physicalSize = const Size(1280, 800);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);

      final h = await tester.runAsync(_createHarness);
      final node = WorkNode(id: 'node-pin-ws', name: 'Pin VPS', address: 'pin.example.com');
      final work = await tester.runAsync(
        () => _connectFakeNode(
          h!,
          node: node,
          configure: (t) {
            t.remoteWorkspaces = const [
              WorkWorkspaceInfo(id: 'ws-alpha', name: 'Alpha', path: '/srv/alpha'),
              WorkWorkspaceInfo(id: 'ws-beta', name: 'Beta', path: '/srv/beta'),
            ];
          },
          onCreated: (_) {},
        ),
      );
      addTearDown(() async {
        work!.dispose();
        await tester.runAsync(h!.dispose);
      });

      await tester.pumpWidget(
        _wrap(
          h: h!,
          work: work!,
          child: Scaffold(
            body: SizedBox(width: 316, child: WorkDrawerPanel(embedded: true, onClose: () {})),
          ),
        ),
      );
      await _frames(tester);

      expect(
        tester.getTopLeft(find.byKey(const ValueKey('work-folder-ws-alpha'))).dy,
        lessThan(tester.getTopLeft(find.byKey(const ValueKey('work-folder-ws-beta'))).dy),
      );
      expect(find.byKey(const ValueKey('work-folder-pin-badge-ws-beta')), findsNothing);

      // Pin ws-beta via folder menu; flush before the 400ms save debounce fires in FakeAsync,
      // then pump past WorkAppState's 500ms _syncDebounceTimer.
      await tester.tap(find.byKey(const ValueKey('work-folder-menu-ws-beta')));
      await _frames(tester);
      await tester.tap(find.byKey(const ValueKey('work-ws-action-pin')));
      await _frames(tester);
      await tester.runAsync(h.store.flush);
      await tester.pump(const Duration(milliseconds: 600));
      await _frames(tester, 4);

      expect(find.byKey(const ValueKey('work-folder-pin-badge-ws-beta')), findsOneWidget);
      expect(
        tester.getTopLeft(find.byKey(const ValueKey('work-folder-ws-beta'))).dy,
        lessThan(tester.getTopLeft(find.byKey(const ValueKey('work-folder-ws-alpha'))).dy),
      );
      expect(h.store.value.work.pinnedWorkspacesFor(node.id), contains('ws-beta'));

      // Unpin ws-beta via folder menu.
      await tester.tap(find.byKey(const ValueKey('work-folder-menu-ws-beta')));
      await _frames(tester);
      await tester.tap(find.byKey(const ValueKey('work-ws-action-pin')));
      await _frames(tester);
      await tester.runAsync(h.store.flush);
      await tester.pump(const Duration(milliseconds: 600));
      await _frames(tester, 4);

      expect(find.byKey(const ValueKey('work-folder-pin-badge-ws-beta')), findsNothing);
      expect(
        tester.getTopLeft(find.byKey(const ValueKey('work-folder-ws-alpha'))).dy,
        lessThan(tester.getTopLeft(find.byKey(const ValueKey('work-folder-ws-beta'))).dy),
      );
      expect(h.store.value.work.pinnedWorkspacesFor(node.id), isNot(contains('ws-beta')));
      expect(tester.takeException(), isNull);
    });

    testWidgets('Pinning a scratch conversation via work-session-menu-<id> moves it to top with badge', (tester) async {
      tester.view.physicalSize = const Size(1280, 800);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);

      final h = await tester.runAsync(_createHarness);
      final node = WorkNode(id: 'node-pin-s', name: 'Pin Session VPS', address: 'pins.example.com');
      late _V26FakeTransport pinTransport;
      final work = await tester.runAsync(
        () => _connectFakeNode(
          h!,
          node: node,
          configure: (t) {
            t.remoteSessions = _buildScratchSessions(node.id, 3);
          },
          onCreated: (t) => pinTransport = t,
        ),
      );
      addTearDown(() async {
        work!.dispose();
        await tester.runAsync(h!.dispose);
      });

      await tester.pumpWidget(
        _wrap(
          h: h!,
          work: work!,
          child: Scaffold(
            body: SizedBox(width: 316, child: WorkDrawerPanel(embedded: true, onClose: () {})),
          ),
        ),
      );
      await _frames(tester);
      await tester.runAsync(() => Future<void>.delayed(const Duration(milliseconds: 120)));
      await _frames(tester, 8);

      expect(
        tester.getTopLeft(find.byKey(const ValueKey('work-session-scratch-01'))).dy,
        lessThan(tester.getTopLeft(find.byKey(const ValueKey('work-session-scratch-03'))).dy),
      );
      expect(find.byKey(const ValueKey('work-session-pin-badge-scratch-03')), findsNothing);

      await tester.tap(find.byKey(const ValueKey('work-session-menu-scratch-03')));
      await _frames(tester);
      await tester.tap(find.byKey(const ValueKey('work-action-pin')));
      await _frames(tester, 12);
      await tester.runAsync(() => Future<void>.delayed(const Duration(milliseconds: 100)));
      await _frames(tester, 12);
      final dbSess = await tester.runAsync(() => h.db.getWorkSession('scratch-03'));
      expect(dbSess?.pinned, isTrue);
      expect(pinTransport.updateSessionCalls.any((c) => c.sessionId == 'scratch-03' && c.pinned == true), isTrue);

      expect(find.byKey(const ValueKey('work-session-pin-badge-scratch-03')), findsOneWidget);
      expect(
        tester.getTopLeft(find.byKey(const ValueKey('work-session-scratch-03'))).dy,
        lessThan(tester.getTopLeft(find.byKey(const ValueKey('work-session-scratch-01'))).dy),
      );
      expect(tester.takeException(), isNull);
    });
  });

  group('v2.6.0 Composer Project & Branch Selectors + IME Tracking', () {
    testWidgets('Branch selector hidden for _none, non-git, hasBranches=false / branchCount=0, and empty branches', (
      tester,
    ) async {
      tester.view.physicalSize = const Size(390, 844);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);

      final h = await tester.runAsync(_createHarness);
      final node = WorkNode(id: 'node-ctx', name: 'Ctx VPS', address: 'ctx.example.com');
      late _V26FakeTransport ctxTransport;
      final work = await tester.runAsync(
        () => _connectFakeNode(
          h!,
          node: node,
          configure: (t) {
            t.remoteWorkspaces = const [
              WorkWorkspaceInfo(id: 'ws-nongit', name: 'Notes', path: '/srv/notes', isGitRepo: false),
              WorkWorkspaceInfo(
                id: 'ws-unborn',
                name: 'Unborn',
                path: '/srv/unborn',
                isGitRepo: true,
                gitBranch: 'main',
                branchCount: 0,
                hasBranches: false,
              ),
              WorkWorkspaceInfo(
                id: 'ws-empty-fetch',
                name: 'EmptyFetch',
                path: '/srv/empty-fetch',
                isGitRepo: true,
                gitBranch: 'main',
              ),
            ];
            t.remoteSessions = [
              WorkSession(id: 's-none', nodeId: node.id, workspacePath: '_none', title: 'Scratch'),
              WorkSession(
                id: 's-nongit',
                nodeId: node.id,
                workspacePath: 'ws-nongit',
                workspaceName: 'Notes',
                title: 'Notes',
              ),
              WorkSession(
                id: 's-unborn',
                nodeId: node.id,
                workspacePath: 'ws-unborn',
                workspaceName: 'Unborn',
                title: 'Unborn',
                gitBranch: 'main',
              ),
              WorkSession(
                id: 's-empty',
                nodeId: node.id,
                workspacePath: 'ws-empty-fetch',
                workspaceName: 'EmptyFetch',
                title: 'EmptyFetch',
                gitBranch: 'main',
              ),
            ];
            t.branchesByWorkspace['ws-empty-fetch'] = const [];
          },
          onCreated: (t) => ctxTransport = t,
        ),
      );
      addTearDown(() async {
        work!.dispose();
        await tester.runAsync(h!.dispose);
      });

      await tester.pumpWidget(_wrap(h: h!, work: work!, child: const WorkPage(), disableAnimations: true));

      // 1. _none mode
      await tester.runAsync(() => work.openSession('s-none'));
      await _frames(tester);
      expect(find.byKey(const ValueKey('work-composer-context-bar')), findsOneWidget);
      expect(find.byKey(const ValueKey('work-composer-project')), findsOneWidget);
      expect(find.text('无项目'), findsWidgets);
      expect(find.byKey(const ValueKey('work-composer-branch')), findsNothing);

      // 2. Non-git workspace
      await tester.runAsync(() => work.openSession('s-nongit'));
      await _frames(tester);
      expect(find.text('Notes'), findsWidgets);
      expect(find.byKey(const ValueKey('work-composer-branch')), findsNothing);

      // 3. Git workspace with hasBranches: false / branchCount: 0
      await tester.runAsync(() => work.openSession('s-unborn'));
      await _frames(tester);
      expect(find.text('Unborn'), findsWidgets);
      expect(find.byKey(const ValueKey('work-composer-branch')), findsNothing);

      // 4. Git workspace returning empty branches list
      await tester.runAsync(() => work.openSession('s-empty'));
      await _frames(tester, 4);
      await tester.runAsync(() => Future<void>.delayed(const Duration(milliseconds: 100)));
      await _frames(tester, 16);
      expect(ctxTransport.fetchedBranchWorkspaces, contains('ws-empty-fetch'));
      expect(ctxTransport.fetchedBranchWorkspaces, isNot(contains('ws-unborn')));
      expect(find.text('EmptyFetch'), findsWidgets);
      expect(find.byKey(const ValueKey('work-composer-branch')), findsNothing);
      expect(tester.takeException(), isNull);
    });

    testWidgets(
      'Git workspace with local + remote branches deduplicates remote, invokes callbacks, zero overflow at 360x800',
      (tester) async {
        tester.view.physicalSize = const Size(360, 800);
        tester.view.devicePixelRatio = 1;
        addTearDown(tester.view.reset);

        String? selectedWorkspace;
        String? selectedBranch;
        await tester.pumpWidget(
          MaterialApp(
            theme: MewTheme.light(0),
            home: Scaffold(
              body: Column(
                children: [
                  const Spacer(),
                  WorkComposer(
                    isRunning: false,
                    isOnline: true,
                    approvalPolicy: WorkApprovalPolicy.ask,
                    reasoningEffort: WorkReasoningEffort.medium,
                    executionTier: WorkExecutionTier.standard,
                    engineLabel: 'Codex CLI',
                    modelLabel: 'gpt-5',
                    pendingOutbox: const [],
                    sendOnEnter: false,
                    onSend: (_) async {},
                    onKillSwitch: () {},
                    onReasoningChanged: (_) {},
                    onExecutionTierChanged: (_) {},
                    onPickModel: () {},
                    showWorkspaceBar: true,
                    selectedWorkspaceId: 'ws-a',
                    selectedWorkspaceLabel: 'Very Long MewHub Monorepo Workspace',
                    isNoProject: false,
                    availableWorkspaces: const [
                      WorkWorkspaceInfo(id: 'ws-a', name: 'Very Long MewHub Monorepo Workspace', path: '/srv/a'),
                      WorkWorkspaceInfo(id: 'ws-b', name: 'Pinned Docs', path: '/srv/b', pinned: true),
                    ],
                    onSelectWorkspace: (id) async => selectedWorkspace = id,
                    showBranchSelector: true,
                    selectedBranch: 'main',
                    availableBranches: const [
                      WorkGitBranch(name: 'main', current: true, upstream: 'origin/main'),
                      WorkGitBranch(name: 'feat/ux'),
                      WorkGitBranch(name: 'origin/main', remote: true),
                      WorkGitBranch(name: 'origin/release-2.6', remote: true),
                    ],
                    onSelectBranch: (b) async => selectedBranch = b,
                  ),
                ],
              ),
            ),
          ),
        );
        await _frames(tester);

        expect(find.byKey(const ValueKey('work-composer-project')), findsOneWidget);
        expect(find.byKey(const ValueKey('work-composer-branch')), findsOneWidget);

        // Open project dropdown: pinned workspace appears above unpinned.
        await tester.tap(find.byKey(const ValueKey('work-composer-project')));
        await _frames(tester);
        expect(find.byKey(const ValueKey('work-composer-project-opt-ws-b')), findsOneWidget);
        expect(find.text('置顶'), findsOneWidget);
        expect(
          tester.getTopLeft(find.byKey(const ValueKey('work-composer-project-opt-ws-b'))).dy,
          lessThan(tester.getTopLeft(find.byKey(const ValueKey('work-composer-project-opt-ws-a'))).dy),
        );
        await tester.tap(find.byKey(const ValueKey('work-composer-project-opt-ws-b')));
        await _frames(tester);
        expect(selectedWorkspace, 'ws-b');

        // Open branch dropdown: origin/main deduped, origin/release-2.6 shown with 远端 badge.
        await tester.tap(find.byKey(const ValueKey('work-composer-branch')));
        await _frames(tester);
        expect(find.byKey(const ValueKey('work-composer-branch-opt-main')), findsOneWidget);
        expect(find.byKey(const ValueKey('work-composer-branch-opt-feat/ux')), findsOneWidget);
        expect(find.byKey(const ValueKey('work-composer-branch-opt-origin/main')), findsNothing);
        expect(find.byKey(const ValueKey('work-composer-branch-opt-origin/release-2.6')), findsOneWidget);
        expect(find.text('当前'), findsOneWidget);
        expect(find.text('远端'), findsOneWidget);

        await tester.tap(find.byKey(const ValueKey('work-composer-branch-opt-origin/release-2.6')));
        await _frames(tester);
        expect(selectedBranch, 'origin/release-2.6');
        expect(tester.takeException(), isNull);
      },
    );

    testWidgets('switchActiveSessionWorkspace rebinds empty session in place and clears workspaceName on _none', (
      tester,
    ) async {
      final h = await tester.runAsync(_createHarness);
      final node = WorkNode(id: 'node-rebind', name: 'Rebind VPS', address: 'rebind.example.com');
      late _V26FakeTransport transport;
      final work = await tester.runAsync(
        () => _connectFakeNode(
          h!,
          node: node,
          configure: (t) {
            t.remoteWorkspaces = const [
              WorkWorkspaceInfo(id: 'ws-git', name: 'MainRepo', path: '/srv/main', isGitRepo: true, gitBranch: 'dev'),
            ];
            t.remoteSessions = [
              WorkSession(
                id: 's-empty',
                nodeId: node.id,
                workspacePath: '_none',
                workspaceName: '',
                title: 'Scratch session',
                lastAckedSeq: 0,
                state: WorkSessionState.idle,
              ),
            ];
          },
          onCreated: (t) => transport = t,
        ),
      );
      addTearDown(() async {
        work!.dispose();
        await tester.runAsync(h!.dispose);
      });

      await tester.runAsync(() async {
        await work!.openSession('s-empty');
        final toProject = await work.switchActiveSessionWorkspace('ws-git', nodeId: node.id);
        expect(toProject.session.id, 's-empty');
        expect(toProject.session.workspacePath, 'ws-git');
        expect(toProject.session.workspaceName, 'MainRepo');
        expect(transport.updateSessionCalls.last.workspaceId, 'ws-git');

        final backToNone = await work.switchActiveSessionWorkspace('_none', nodeId: node.id);
        expect(backToNone.session.id, 's-empty');
        expect(backToNone.session.workspacePath, '_none');
        expect(backToNone.session.workspaceName, isEmpty);
        expect(backToNone.session.isNoProject, isTrue);
        expect(transport.updateSessionCalls.last.workspaceId, '_none');
      });
    });

    testWidgets(
      'IME Tracking: project & branch dropdown popovers stay tightly anchored as viewInsets.bottom steps 320 -> 200 -> 80 -> 0 and pumpAndSettle completes',
      (tester) async {
        tester.view.physicalSize = const Size(390, 844);
        tester.view.devicePixelRatio = 1;
        addTearDown(() {
          tester.view.resetViewInsets();
          tester.view.reset();
        });

        await tester.pumpWidget(
          MaterialApp(
            theme: MewTheme.light(0),
            home: Scaffold(
              resizeToAvoidBottomInset: true,
              body: Column(
                children: [
                  const Spacer(),
                  WorkComposer(
                    isRunning: false,
                    isOnline: true,
                    approvalPolicy: WorkApprovalPolicy.ask,
                    reasoningEffort: WorkReasoningEffort.medium,
                    executionTier: WorkExecutionTier.standard,
                    engineLabel: 'Codex CLI',
                    modelLabel: 'gpt-5',
                    pendingOutbox: const [],
                    sendOnEnter: false,
                    onSend: (_) async {},
                    onKillSwitch: () {},
                    onReasoningChanged: (_) {},
                    onExecutionTierChanged: (_) {},
                    onPickModel: () {},
                    showWorkspaceBar: true,
                    selectedWorkspaceId: 'ws-a',
                    selectedWorkspaceLabel: 'MewHub',
                    isNoProject: false,
                    availableWorkspaces: const [
                      WorkWorkspaceInfo(id: 'ws-a', name: 'MewHub', path: '/srv/mewhub'),
                      WorkWorkspaceInfo(id: 'ws-b', name: 'Docs', path: '/srv/docs'),
                    ],
                    onSelectWorkspace: (_) async {},
                    showBranchSelector: true,
                    selectedBranch: 'main',
                    availableBranches: const [
                      WorkGitBranch(name: 'main', current: true),
                      WorkGitBranch(name: 'feat/ime-lock'),
                    ],
                    onSelectBranch: (_) async {},
                  ),
                ],
              ),
            ),
          ),
        );

        Future<void> verifyDropdownTracksIme(ValueKey<String> triggerKey, ValueKey<String> sampleOptionKey) async {
          tester.view.viewInsets = const FakeViewPadding(bottom: 320);
          await tester.pumpAndSettle();

          await tester.tap(find.byKey(triggerKey));
          await tester.pumpAndSettle();

          final followerFinder = find.ancestor(
            of: find.byKey(sampleOptionKey),
            matching: find.byType(CompositedTransformFollower),
          );
          expect(followerFinder, findsOneWidget);
          final popoverFinder = find
              .descendant(
                of: followerFinder,
                matching: find.byWidgetPredicate((w) => w is DecoratedBox && w.decoration is BoxDecoration),
              )
              .first;

          var prevTriggerRect = tester.getRect(find.byKey(triggerKey));
          final initialPopoverRect = tester.getRect(popoverFinder);
          final openedUpward = initialPopoverRect.bottom <= prevTriggerRect.top + 4;
          final initialGap = openedUpward
              ? prevTriggerRect.top - initialPopoverRect.bottom
              : initialPopoverRect.top - prevTriggerRect.bottom;
          expect(initialGap, inInclusiveRange(0, 20));

          for (final inset in const [200.0, 80.0, 0.0]) {
            tester.view.viewInsets = FakeViewPadding(bottom: inset);
            await tester.pump(const Duration(milliseconds: 16));
            await tester.pump(const Duration(milliseconds: 16));

            final triggerRect = tester.getRect(find.byKey(triggerKey));
            final popoverRect = tester.getRect(popoverFinder);
            expect(triggerRect.top, greaterThan(prevTriggerRect.top));

            final gap = openedUpward ? triggerRect.top - popoverRect.bottom : popoverRect.top - triggerRect.bottom;
            expect(
              (gap - initialGap).abs(),
              lessThanOrEqualTo(2.0),
              reason: 'Popover detached at viewInsets.bottom=$inset (gap=$gap, initial=$initialGap)',
            );
            prevTriggerRect = triggerRect;
          }

          // Must finish settling cleanly without hanging on the settle Ticker.
          await tester.pumpAndSettle();
          final settledTrigger = tester.getRect(find.byKey(triggerKey));
          final settledPopover = tester.getRect(popoverFinder);
          final settledGap = openedUpward
              ? settledTrigger.top - settledPopover.bottom
              : settledPopover.top - settledTrigger.bottom;
          expect((settledGap - initialGap).abs(), lessThanOrEqualTo(2.0));

          // Dismiss popover cleanly before next check.
          await tester.tapAt(const Offset(10, 10));
          await tester.pumpAndSettle();
          expect(find.byKey(sampleOptionKey), findsNothing);
        }

        await verifyDropdownTracksIme(
          const ValueKey('work-composer-project'),
          const ValueKey('work-composer-project-opt-_none'),
        );
        await verifyDropdownTracksIme(
          const ValueKey('work-composer-branch'),
          const ValueKey('work-composer-branch-opt-main'),
        );
        expect(tester.takeException(), isNull);
      },
    );
  });
}
