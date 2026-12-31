import 'dart:async';
import 'dart:io';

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
import 'package:mewhub/ui/work/agents_inspector_sheet.dart';
import 'package:mewhub/ui/work/approval_dock.dart';
import 'package:mewhub/ui/work/work_drawer_panel.dart';
import 'package:mewhub/ui/work/work_node_detail_page.dart';
import 'package:mewhub/ui/work/work_page.dart';
import 'package:mewhub/ui/work/work_tool_cards.dart';
import 'package:mewhub/work/work.dart';
import 'package:path/path.dart' as p;
import 'package:provider/provider.dart';
import 'package:sqflite_common_ffi/sqflite_ffi.dart';

class _Harness {
  _Harness({required this.tmpDir, required this.store, required this.db, required this.app});

  final Directory tmpDir;
  final SettingsStore store;
  final AppDatabase db;
  final AppState app;
}

Future<_Harness> _createHarness() async {
  final tmpDir = await Directory.systemTemp.createTemp('mewhub_v232_');
  AppPaths.support = tmpDir;
  AppPaths.cache = tmpDir;
  await AppPaths.files.create(recursive: true);
  FlutterSecureStorage.setMockInitialValues({});
  final store = await SettingsStore.load();
  store.update((s) => s.copyWith(language: AppLang.zh, onboarded: true));
  await store.flush();
  I18n.apply(AppLang.zh);
  final db = await AppDatabase.open(p.join(tmpDir.path, 'mewhub.db'));
  final app = AppState(store: store, db: db);
  await app.init();
  return _Harness(tmpDir: tmpDir, store: store, db: db, app: app);
}

Future<void> _disposeHarness(WidgetTester tester, _Harness h) async {
  await tester.runAsync(() async {
    await h.store.flush();
    h.app.dispose();
    h.store.dispose();
    await h.db.close();
    if (await h.tmpDir.exists()) {
      await h.tmpDir.delete(recursive: true);
    }
  });
}

Widget _wrap({
  required SettingsStore store,
  required AppState app,
  required WorkAppState work,
  required Widget child,
  ThemeData? theme,
}) {
  return MultiProvider(
    providers: [
      ChangeNotifierProvider<SettingsStore>.value(value: store),
      ChangeNotifierProvider<AppState>.value(value: app),
      ChangeNotifierProvider<WorkAppState>.value(value: work),
      ChangeNotifierProvider(create: (_) => TtsService()),
    ],
    child: MaterialApp(debugShowCheckedModeBanner: false, theme: theme ?? MewTheme.light(0), home: child),
  );
}

Future<void> _frames(WidgetTester tester, [int count = 12]) async {
  for (var i = 0; i < count; i++) {
    await tester.pump(const Duration(milliseconds: 24));
  }
}

class _DrawerFakeWorkState extends WorkAppState {
  _DrawerFakeWorkState({
    required super.store,
    required super.db,
    required List<WorkNode> nodes,
    List<WorkWorkspaceInfo> workspaces = const [],
    List<WorkSession> sessions = const [],
  }) : _nodes = List<WorkNode>.from(nodes),
       _workspaces = List<WorkWorkspaceInfo>.from(workspaces),
       _sessions = List<WorkSession>.from(sessions),
       _activeNodeId = nodes.isEmpty ? null : nodes.first.id;

  final List<WorkNode> _nodes;
  final List<WorkWorkspaceInfo> _workspaces;
  final List<WorkSession> _sessions;
  final String? _activeNodeId;
  final List<({String sessionId, int? seq})> markReadCalls = [];

  @override
  List<WorkNode> get nodes => List.unmodifiable(_nodes);

  @override
  String? get activeNodeId => _activeNodeId;

  @override
  WorkNode? get activeNode => _nodes.where((n) => n.id == _activeNodeId).firstOrNull;

  @override
  WorkConnectionState connectionStateFor(String nodeId) => WorkConnectionState.connected;

  @override
  int? latencyFor(String nodeId) => 16;

  @override
  List<WorkWorkspaceInfo> get activeWorkspaces => List.unmodifiable(_workspaces);

  @override
  List<WorkSession> sessionsForNode(String nodeId) => _sessions.where((s) => s.nodeId == nodeId).toList();

  @override
  List<WorkSession> runningSessionsForNode(String nodeId) =>
      _sessions.where((s) => s.nodeId == nodeId && s.state.isActive).toList();

  @override
  List<WorkSession> unreadCompletedSessionsForNode(String nodeId) =>
      _sessions.where((s) => s.nodeId == nodeId && s.hasUnreadCompletion).toList();

  @override
  Future<List<WorkWorkspaceInfo>> refreshActiveWorkspaces() async => List.unmodifiable(_workspaces);

  @override
  Future<List<WorkSession>> refreshAllConnectedSessions() async => List.unmodifiable(_sessions);

  @override
  Future<void> markSessionRead(String sessionId, {int? seq, bool force = false}) async {
    markReadCalls.add((sessionId: sessionId, seq: seq));
    final idx = _sessions.indexWhere((s) => s.id == sessionId);
    if (idx >= 0) {
      final prev = _sessions[idx];
      final targetSeq = seq ?? prev.lastCompletedSeq;
      _sessions[idx] = prev.copyWith(lastReadSeq: targetSeq > prev.lastReadSeq ? targetSeq : prev.lastReadSeq);
      notifyListeners();
    }
  }
}

class _NodeProgressFakeWorkState extends WorkAppState {
  _NodeProgressFakeWorkState({required super.store, required super.db, required this._node, this.progress});

  final WorkNode _node;
  final WorkUpdateProgress? progress;

  @override
  List<WorkNode> get nodes => List.unmodifiable([_node]);

  @override
  String? get activeNodeId => _node.id;

  @override
  WorkNode? get activeNode => _node;

  @override
  WorkConnectionState connectionStateFor(String nodeId) => WorkConnectionState.connected;

  @override
  int? latencyFor(String nodeId) => 12;

  @override
  WorkUpdateProgress? updateProgressFor(String nodeId) => nodeId == _node.id ? progress : null;

  @override
  Future<WorkVaultSyncStatus> fetchSyncStatus(String nodeId) async => const WorkVaultSyncStatus();

  @override
  Future<WorkNodeMetrics> fetchNodeMetrics(String nodeId) async => const WorkNodeMetrics();
}

class _UpgradeFakeTransport extends Fake implements WorkTransportClient {
  _UpgradeFakeTransport({
    required this.node,
    required this.livePackVersion,
    this.onTriggerUpgrade,
    this.eventsController,
    this.packStatus,
    this.onConnectionStateChanged,
  });

  @override
  final WorkNode node;
  String livePackVersion;
  final Future<WorkPackStatus?> Function()? onTriggerUpgrade;
  final StreamController<WorkEvent>? eventsController;
  WorkPackStatus? packStatus;
  final void Function(WorkConnectionState state, String? error)? onConnectionStateChanged;
  bool _connected = false;
  final StreamController<WorkEvent> _localEvents = StreamController<WorkEvent>.broadcast();

  StreamController<WorkEvent> get _stream => eventsController ?? _localEvents;

  void emitEvent(WorkEvent event) => _stream.add(event);

  @override
  bool get isConnected => _connected;

  @override
  Stream<WorkEvent> get events => _stream.stream;

  @override
  void updateNodeAndSecrets(WorkNode node, WorkNodeSecrets secrets) {}

  @override
  Future<void> connect() async {
    _connected = true;
    onConnectionStateChanged?.call(WorkConnectionState.connected, null);
  }

  @override
  Future<void> disconnect() async {
    _connected = false;
    onConnectionStateChanged?.call(WorkConnectionState.disconnected, null);
  }

  @override
  Future<void> close() async {
    _connected = false;
    onConnectionStateChanged?.call(WorkConnectionState.disconnected, null);
  }

  @override
  Future<WorkNodeCapabilities> fetchCapabilities() async => WorkNodeCapabilities(
    nodeId: node.id,
    nodeName: node.name,
    protocolVersion: 1,
    securityTier: WorkSecurityTier.tierB,
    vaultMode: 'machine_sealed',
    packVersion: livePackVersion,
    packStatus: packStatus ?? WorkPackStatus(currentVersion: livePackVersion, state: 'idle'),
  );

  @override
  Future<WorkPackStatus?> triggerRemoteUpgrade({
    String? channel,
    String? mirrorPrefix,
    bool force = false,
    String? targetVersion,
  }) async {
    if (onTriggerUpgrade != null) return onTriggerUpgrade!();
    return WorkPackStatus(currentVersion: livePackVersion, state: 'idle');
  }

  @override
  Future<List<WorkWorkspaceInfo>> listWorkspaces() async => const [];

  @override
  Future<List<WorkSkillInfo>> listSkills({String? workspaceId}) async => const [];

  @override
  Future<List<WorkSession>> listRemoteSessions({bool includeArchived = false}) async => const [];

  @override
  Future<WorkVaultSyncStatus> fetchSyncStatus() async => const WorkVaultSyncStatus();

  @override
  Future<WorkNodeMetrics> fetchNodeMetrics() async => const WorkNodeMetrics();

  Future<void> disposeController() async {
    await _localEvents.close();
  }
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

  tearDown(() {
    WorkDrawerPanel.resetPersistedStateForTest();
  });

  group('v2.3.2 redesigned ApprovalDock & ApprovalInlineCard', () {
    testWidgets('L2 MCP approval localizes title, server chip, risk reason, and renders balanced 2-row action grid', (
      tester,
    ) async {
      WorkApprovalDecision? recordedDecision;
      String? recordedId;
      const req = WorkApprovalRequest(
        approvalId: 'apr-mcp-1',
        sessionId: 'sess-1',
        kind: 'mcp',
        riskLevel: WorkRiskLevel.l2,
        riskReasons: ['external tool or permission request'],
        title: 'mewhub_web: Allow the mewhub_web MCP server to run tool "academic_search"?',
        mcpArgs: {'query': 'flutter sticky header'},
        seq: 10,
      );

      tester.view.physicalSize = const Size(420, 840);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);

      await tester.pumpWidget(
        MaterialApp(
          theme: MewTheme.light(0),
          home: Scaffold(
            body: Center(
              child: Padding(
                padding: const EdgeInsets.all(12),
                child: Column(
                  mainAxisSize: MainAxisSize.min,
                  children: [
                    ApprovalDock(
                      approvals: const [req],
                      onRespond: (id, decision, {rulePattern, feedback, answers}) async {
                        recordedId = id;
                        recordedDecision = decision;
                      },
                    ),
                    const SizedBox(height: 16),
                    const ApprovalInlineCard(request: req),
                    ApprovalInlineCard(
                      request: WorkApprovalRequest(
                        approvalId: 'apr-mcp-2',
                        sessionId: 'sess-1',
                        kind: 'mcp',
                        riskLevel: WorkRiskLevel.l2,
                        title: 'mewhub_web: Allow the mewhub_web MCP server to run tool "academic_search"?',
                        resolved: true,
                        decision: WorkApprovalDecision.allowOnce,
                        seq: 11,
                      ),
                    ),
                  ],
                ),
              ),
            ),
          ),
        ),
      );
      await _frames(tester, 8);

      // Localized MCP headline, server chip, and risk reason.
      expect(find.text('授权调用工具 · academic_search'), findsNWidgets(3));
      expect(find.text('mewhub_web'), findsNWidgets(3));
      expect(find.text('外部工具调用授权请求'), findsOneWidget);
      expect(find.text('Allow the mewhub_web MCP server to run tool "academic_search"?'), findsNothing);

      // Symmetric 2-row action grid in ApprovalDock.
      final allowSession = find.byKey(const ValueKey('approval-allow-session'));
      final allowOnce = find.byKey(const ValueKey('approval-allow-once'));
      final deny = find.byKey(const ValueKey('approval-deny'));
      final denySteer = find.byKey(const ValueKey('approval-deny-steer'));
      expect(allowSession, findsOneWidget);
      expect(allowOnce, findsOneWidget);
      expect(deny, findsOneWidget);
      expect(denySteer, findsOneWidget);
      expect(find.text('本会话放行'), findsOneWidget);
      expect(find.text('允许一次'), findsOneWidget);
      expect(find.text('拒绝'), findsOneWidget);
      expect(find.text('拒绝并纠偏'), findsOneWidget);

      final rAllowSession = tester.getRect(allowSession);
      final rAllowOnce = tester.getRect(allowOnce);
      final rDeny = tester.getRect(deny);
      final rDenySteer = tester.getRect(denySteer);
      expect(rAllowSession.center.dy, closeTo(rAllowOnce.center.dy, 1.0));
      expect(rAllowOnce.left, greaterThan(rAllowSession.right));
      expect(rDeny.center.dy, closeTo(rDenySteer.center.dy, 1.0));
      expect(rDenySteer.left, greaterThan(rDeny.right));
      expect(rDeny.top, greaterThan(rAllowSession.bottom));
      expect(rAllowSession.width, closeTo(rAllowOnce.width, 2.0));
      expect(rDeny.width, closeTo(rDenySteer.width, 2.0));

      // ApprovalInlineCard status pills.
      expect(find.text('待审批'), findsOneWidget);
      expect(find.text('已允许'), findsOneWidget);

      // Tapping Allow Once dispatches the decision.
      await tester.tap(allowOnce);
      await _frames(tester, 6);
      expect(recordedId, 'apr-mcp-1');
      expect(recordedDecision, WorkApprovalDecision.allowOnce);
      expect(tester.takeException(), isNull);
    });
  });

  group('v2.3.2 sidebar unread mark-as-read & banner removal', () {
    testWidgets('conversation long-press menu always shows 标为已读 below 置顶 and calls markSessionRead', (tester) async {
      final h = await tester.runAsync(_createHarness);
      final node = WorkNode(id: 'node-r1', name: 'Read VPS', address: 'read.example.com');
      final work = _DrawerFakeWorkState(
        store: h!.store,
        db: h.db,
        nodes: [node],
        workspaces: const [WorkWorkspaceInfo(id: 'ws-main', name: 'MewHub', path: '/srv/mewhub')],
        sessions: [
          WorkSession(
            id: 's-unread',
            nodeId: 'node-r1',
            workspacePath: 'ws-main',
            title: 'Unread Done Task',
            state: WorkSessionState.idle,
            lastCompletedSeq: 12,
            lastReadSeq: 5,
          ),
          WorkSession(
            id: 's-read',
            nodeId: 'node-r1',
            workspacePath: 'ws-main',
            title: 'Already Read Task',
            state: WorkSessionState.idle,
            lastCompletedSeq: 10,
            lastReadSeq: 10,
          ),
          WorkSession(
            id: 's-run',
            nodeId: 'node-r1',
            workspacePath: 'ws-main',
            title: 'Active Running Task',
            state: WorkSessionState.running,
            lastCompletedSeq: 8,
            lastReadSeq: 2,
          ),
        ],
      );
      addTearDown(() async {
        work.dispose();
        await _disposeHarness(tester, h);
      });

      tester.view.physicalSize = const Size(1280, 900);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);

      await tester.pumpWidget(
        _wrap(
          store: h.store,
          app: h.app,
          work: work,
          child: Scaffold(
            body: SizedBox(width: 320, child: WorkDrawerPanel(embedded: true, onClose: () {})),
          ),
        ),
      );
      await _frames(tester);

      if (find.text('Unread Done Task').evaluate().isEmpty) {
        await tester.tap(find.byKey(const ValueKey('work-folder-ws-main')));
        await _frames(tester);
      }

      // Unread session shows 标为已读 below 置顶.
      await tester.longPress(find.text('Unread Done Task'));
      await _frames(tester);
      final markReadBtn = find.byKey(const ValueKey('work-action-mark-read'));
      final pinBtn = find.byKey(const ValueKey('work-action-pin'));
      expect(markReadBtn, findsOneWidget);
      expect(pinBtn, findsOneWidget);
      expect(find.text('标为已读'), findsOneWidget);
      expect(find.text('置顶'), findsOneWidget);
      expect(tester.getRect(pinBtn).bottom, lessThanOrEqualTo(tester.getRect(markReadBtn).top + 1.0));

      await tester.tap(markReadBtn);
      await _frames(tester);
      expect(work.markReadCalls, [(sessionId: 's-unread', seq: 12)]);

      // Already read session still shows 标为已读 and dispatches markSessionRead cleanly.
      await tester.longPress(find.text('Already Read Task'));
      await _frames(tester);
      final readMarkBtn = find.byKey(const ValueKey('work-action-mark-read'));
      expect(readMarkBtn, findsOneWidget);
      expect(find.byKey(const ValueKey('work-action-pin')), findsOneWidget);
      await tester.tap(readMarkBtn);
      await _frames(tester);
      expect(work.markReadCalls.last, (sessionId: 's-read', seq: 10));

      // Running session also keeps 标为已读 visible.
      await tester.longPress(find.text('Active Running Task'));
      await _frames(tester);
      expect(find.byKey(const ValueKey('work-action-mark-read')), findsOneWidget);
      expect(find.byKey(const ValueKey('work-action-pin')), findsOneWidget);
      await tester.tapAt(const Offset(900, 100));
      await _frames(tester);
      expect(tester.takeException(), isNull);
    });

    testWidgets(
      'project menu always shows 此项目内已读, marks project sessions read, and sidebar hides unread banner while keeping N 未读 pill',
      (tester) async {
        final h = await tester.runAsync(_createHarness);
        final node = WorkNode(id: 'node-p1', name: 'Proj VPS', address: 'proj.example.com');
        final work = _DrawerFakeWorkState(
          store: h!.store,
          db: h.db,
          nodes: [node],
          workspaces: const [
            WorkWorkspaceInfo(id: 'ws-unread', name: 'Unread Project', path: '/srv/unread'),
            WorkWorkspaceInfo(id: 'ws-clean', name: 'Clean Project', path: '/srv/clean'),
          ],
          sessions: [
            WorkSession(
              id: 'u-1',
              nodeId: 'node-p1',
              workspacePath: 'ws-unread',
              title: 'Unread One',
              state: WorkSessionState.idle,
              lastCompletedSeq: 7,
              lastReadSeq: 1,
            ),
            WorkSession(
              id: 'u-2',
              nodeId: 'node-p1',
              workspacePath: 'ws-unread',
              title: 'Unread Two',
              state: WorkSessionState.idle,
              lastCompletedSeq: 9,
              lastReadSeq: 4,
            ),
            WorkSession(
              id: 'r-1',
              nodeId: 'node-p1',
              workspacePath: 'ws-unread',
              title: 'Read One',
              state: WorkSessionState.idle,
              lastCompletedSeq: 5,
              lastReadSeq: 5,
            ),
            WorkSession(
              id: 'c-1',
              nodeId: 'node-p1',
              workspacePath: 'ws-clean',
              title: 'Clean One',
              state: WorkSessionState.idle,
              lastCompletedSeq: 3,
              lastReadSeq: 3,
            ),
          ],
        );
        addTearDown(() async {
          work.dispose();
          await _disposeHarness(tester, h);
        });

        tester.view.physicalSize = const Size(1280, 900);
        tester.view.devicePixelRatio = 1;
        addTearDown(tester.view.reset);

        await tester.pumpWidget(
          _wrap(
            store: h.store,
            app: h.app,
            work: work,
            child: Scaffold(
              body: SizedBox(width: 320, child: WorkDrawerPanel(embedded: true, onClose: () {})),
            ),
          ),
        );
        await _frames(tester);

        // With ONLY unread completed sessions (no running sessions), announcement banner is absent while pill stays.
        expect(find.byKey(const ValueKey('work-drawer-activity-strip')), findsNothing);
        expect(find.textContaining('已完成未读'), findsNothing);
        expect(find.byKey(const ValueKey('work-folder-unread-ws-unread')), findsOneWidget);
        expect(find.text('2 未读'), findsOneWidget);

        // Clean project menu still shows 此项目内已读 and works cleanly.
        await tester.tap(find.byKey(const ValueKey('work-folder-menu-ws-clean')));
        await _frames(tester);
        final cleanMarkBtn = find.byKey(const ValueKey('work-ws-action-mark-read'));
        expect(cleanMarkBtn, findsOneWidget);
        expect(find.byKey(const ValueKey('work-ws-action-new')), findsOneWidget);
        await tester.tap(cleanMarkBtn);
        await _frames(tester);
        expect(work.markReadCalls, [(sessionId: 'c-1', seq: 3)]);
        work.markReadCalls.clear();

        // Unread project menu shows 此项目内已读 below 置顶项目 and above 新建任务, clearing all unread sessions.
        await tester.tap(find.byKey(const ValueKey('work-folder-menu-ws-unread')));
        await _frames(tester);
        final markProjBtn = find.byKey(const ValueKey('work-ws-action-mark-read'));
        final newBtn = find.byKey(const ValueKey('work-ws-action-new'));
        expect(markProjBtn, findsOneWidget);
        expect(find.text('此项目内已读'), findsOneWidget);
        expect(tester.getRect(markProjBtn).bottom, lessThanOrEqualTo(tester.getRect(newBtn).top + 1.0));

        await tester.tap(markProjBtn);
        await _frames(tester);
        expect(
          work.markReadCalls,
          unorderedEquals([(sessionId: 'u-1', seq: 7), (sessionId: 'u-2', seq: 9), (sessionId: 'r-1', seq: 5)]),
        );
        expect(find.byKey(const ValueKey('work-folder-unread-ws-unread')), findsNothing);
        expect(tester.takeException(), isNull);
      },
    );
  });

  group('v2.3.2 real invoked sub-agents only', () {
    test(
      'isDisplayableSubagent and sortWorkAgentsForDisplay filter primary, synthetic Ultra, and cross-session agents',
      () {
        const primary = WorkAgentInfo(
          agentId: 'agent_main',
          sessionId: 's-cur',
          name: 'Primary Agent',
          status: 'running',
          updatedAtMs: 900,
        );
        const syntheticPlanner = WorkAgentInfo(
          agentId: 'planner',
          sessionId: 's-cur',
          name: 'planner',
          role: 'planner',
          taskSummary: 'Draft structured execution plan',
          status: 'running',
          updatedAtMs: 800,
        );
        const syntheticResearcher = WorkAgentInfo(
          agentId: 'researcher',
          sessionId: 's-cur',
          name: 'researcher',
          role: 'researcher',
          prompt: 'Scan workspace structure, stack markers, and git state at /srv/repo',
          status: 'completed',
          updatedAtMs: 700,
        );
        const crossSession = WorkAgentInfo(
          agentId: 'sub-other',
          sessionId: 's-other',
          name: 'Other Session Worker',
          status: 'running',
          updatedAtMs: 850,
        );
        const customCoder = WorkAgentInfo(
          agentId: 'coder',
          sessionId: 's-cur',
          name: 'coder',
          role: 'coder',
          taskSummary: 'Refactor authentication middleware',
          status: 'completed',
          completedAtMs: 600,
          updatedAtMs: 600,
        );
        const realSub = WorkAgentInfo(
          agentId: 'sub-real',
          sessionId: 's-cur',
          name: 'Security Reviewer',
          role: 'reviewer',
          taskSummary: 'Audit SQL query builders',
          status: 'running',
          updatedAtMs: 500,
        );

        expect(isDisplayableSubagent(primary, currentSessionId: 's-cur'), isFalse);
        expect(isDisplayableSubagent(syntheticPlanner, currentSessionId: 's-cur'), isFalse);
        expect(isDisplayableSubagent(syntheticResearcher, currentSessionId: 's-cur'), isFalse);
        expect(isDisplayableSubagent(crossSession, currentSessionId: 's-cur'), isFalse);
        expect(isDisplayableSubagent(customCoder, currentSessionId: 's-cur'), isTrue);
        expect(isDisplayableSubagent(realSub, currentSessionId: 's-cur'), isTrue);

        final sorted = sortWorkAgentsForDisplay(const [
          primary,
          syntheticPlanner,
          syntheticResearcher,
          crossSession,
          customCoder,
          realSub,
        ], currentSessionId: 's-cur');
        expect(sorted.map((a) => a.agentId).toList(), ['sub-real', 'coder']);
      },
    );

    testWidgets(
      'WorkSessionController, WorkAgentGroupCard, and AgentsInspectorSheet filter out agent_main, synthetic Ultra, and cross-session agents',
      (tester) async {
        final h = await tester.runAsync(_createHarness);
        final work = WorkAppState(store: h!.store, db: h.db);
        addTearDown(() async {
          work.dispose();
          await _disposeHarness(tester, h);
        });

        tester.view.physicalSize = const Size(420, 920);
        tester.view.devicePixelRatio = 1;
        addTearDown(tester.view.reset);

        late WorkSessionController ctrlSyntheticOnly;
        late WorkSessionController ctrlWithReal;
        await tester.runAsync(() async {
          await work.init(autoConnect: false);
          final node = WorkNode(id: 'node-ag', name: 'Agents VPS', address: 'ag.example.com');
          await work.saveNode(node);

          // Session 1: ONLY agent_main + synthetic Ultra placeholders (even with stale session activeAgentCount).
          ctrlSyntheticOnly = await work.createSession(
            nodeId: node.id,
            workspacePath: '_none',
            title: 'Synthetic Only',
          );
          await ctrlSyntheticOnly.applyBatchEvents([
            WorkEvent(
              eventId: 'so-1',
              sessionId: ctrlSyntheticOnly.session.id,
              seq: 1,
              tsMs: 1000,
              type: 'agent.spawned',
              turnId: 't1',
              payload: const {'agent_id': 'agent_main', 'name': 'Primary Agent', 'status': 'running'},
            ),
            WorkEvent(
              eventId: 'so-2',
              sessionId: ctrlSyntheticOnly.session.id,
              seq: 2,
              tsMs: 1010,
              type: 'agent.spawned',
              turnId: 't1',
              payload: const {
                'agent_id': 'coordinator',
                'name': 'coordinator',
                'task_summary': 'Orchestrating parallel sub-agents',
                'status': 'running',
              },
            ),
          ]);
          await Future<void>.delayed(const Duration(milliseconds: 50));

          // Session 2: agent_main + synthetic + real sub-agent.
          ctrlWithReal = await work.createSession(
            nodeId: node.id,
            workspacePath: '_none',
            title: 'Real Subagent Session',
          );
          await ctrlWithReal.applyBatchEvents([
            WorkEvent(
              eventId: 'wr-u1',
              sessionId: ctrlWithReal.session.id,
              seq: 1,
              tsMs: 2000,
              type: 'turn.started',
              turnId: 't1',
              payload: const {'text': 'Audit the repo'},
            ),
            WorkEvent(
              eventId: 'wr-main',
              sessionId: ctrlWithReal.session.id,
              seq: 2,
              tsMs: 2010,
              type: 'agent.spawned',
              turnId: 't1',
              payload: const {'agent_id': 'agent_main', 'name': 'Primary Agent', 'status': 'running'},
            ),
            WorkEvent(
              eventId: 'wr-synth',
              sessionId: ctrlWithReal.session.id,
              seq: 3,
              tsMs: 2020,
              type: 'agent.spawned',
              turnId: 't1',
              payload: const {
                'agent_id': 'planner',
                'name': 'planner',
                'task_summary': 'Draft structured execution plan',
                'status': 'running',
              },
            ),
            WorkEvent(
              eventId: 'wr-real',
              sessionId: ctrlWithReal.session.id,
              seq: 4,
              tsMs: 2030,
              type: 'agent.spawned',
              turnId: 't1',
              payload: const {
                'agent_id': 'sub-real-1',
                'name': 'API Auditor',
                'role': 'reviewer',
                'task_summary': 'Check auth middleware edge cases',
                'status': 'running',
              },
            ),
          ]);
        });

        expect(ctrlSyntheticOnly.agents, isEmpty);
        expect(ctrlSyntheticOnly.activeAgentCount, 0);
        expect(ctrlWithReal.agents.map((a) => a.agentId).toList(), ['sub-real-1']);
        expect(ctrlWithReal.activeAgentCount, 1);

        work.setMode(AppWorkspaceMode.work);
        await tester.pumpWidget(_wrap(store: h.store, app: h.app, work: work, child: const WorkPage()));
        await _frames(tester, 14);

        // WorkPage timeline renders 1 WorkAgentGroupCard containing only real sub-agent.
        expect(find.byType(WorkAgentGroupCard), findsOneWidget);
        expect(find.text('Primary Agent'), findsNothing);
        expect(find.text('planner'), findsNothing);
        await tester.tap(find.byType(WorkAgentGroupCard));
        await _frames(tester, 10);
        expect(find.text('API Auditor'), findsOneWidget);

        // AgentsInspectorSheet for real session lists only API Auditor.
        final pageCtx = tester.element(find.byType(WorkPage));
        unawaited(showAgentsInspectorSheet(pageCtx, work: work, controller: ctrlWithReal));
        await _frames(tester, 14);
        expect(find.text('API Auditor'), findsWidgets);
        expect(find.text('Primary Agent'), findsNothing);
        expect(find.text('planner'), findsNothing);
        Navigator.of(pageCtx).pop();
        await _frames(tester, 12);

        // AgentsInspectorSheet for synthetic-only session shows empty state.
        unawaited(showAgentsInspectorSheet(pageCtx, work: work, controller: ctrlSyntheticOnly));
        await _frames(tester, 14);
        expect(find.text('当前对话尚未调用子智能体'), findsOneWidget);
        expect(find.text('Primary Agent'), findsNothing);
        expect(find.text('coordinator'), findsNothing);
        expect(tester.takeException(), isNull);
      },
    );
  });

  group('v2.3.2 unified collapsible WorkActivityGroupCard', () {
    testWidgets(
      'collapses consecutive remote activities into 1 WorkActivityGroupCard with sticky collapse bar while keeping single isolated tool standalone',
      (tester) async {
        final h = await tester.runAsync(_createHarness);
        final work = WorkAppState(store: h!.store, db: h.db);
        addTearDown(() async {
          work.dispose();
          await _disposeHarness(tester, h);
        });

        tester.view.physicalSize = const Size(420, 920);
        tester.view.devicePixelRatio = 1;
        addTearDown(tester.view.reset);

        late WorkSessionController ctrl;
        await tester.runAsync(() async {
          await work.init(autoConnect: false);
          final node = WorkNode(id: 'node-act', name: 'Activity VPS', address: 'act.example.com');
          await work.saveNode(node);
          ctrl = await work.createSession(nodeId: node.id, workspacePath: '_none', title: 'Activity Grouping');
          await ctrl.applyBatchEvents([
            // Turn 1: single isolated tool call -> standalone WorkShellCard.
            WorkEvent(
              eventId: 't1-u',
              sessionId: ctrl.session.id,
              seq: 1,
              tsMs: 1000,
              type: 'turn.started',
              turnId: 't1',
              payload: const {'text': 'Check status'},
            ),
            WorkEvent(
              eventId: 't1-c1',
              sessionId: ctrl.session.id,
              seq: 2,
              tsMs: 1010,
              type: 'tool.started',
              turnId: 't1',
              payload: const {
                'call_id': 'solo-1',
                'kind': 'shell',
                'title': 'git status',
                'args_preview': 'git status',
              },
            ),
            WorkEvent(
              eventId: 't1-c1d',
              sessionId: ctrl.session.id,
              seq: 3,
              tsMs: 1060,
              type: 'tool.completed',
              turnId: 't1',
              payload: const {'call_id': 'solo-1', 'status': 'completed', 'output': 'clean', 'duration_ms': 50},
            ),
            WorkEvent(
              eventId: 't1-m',
              sessionId: ctrl.session.id,
              seq: 4,
              tsMs: 1100,
              type: 'message.completed',
              turnId: 't1',
              payload: const {'text': 'Repo is clean.'},
            ),
            // Turn 2: reasoning + exploration + MCP + shell -> ONE collapsed WorkActivityGroupCard.
            WorkEvent(
              eventId: 't2-u',
              sessionId: ctrl.session.id,
              seq: 5,
              tsMs: 2000,
              type: 'turn.started',
              turnId: 't2',
              payload: const {'text': 'Inspect and run tests'},
            ),
            WorkEvent(
              eventId: 't2-rs',
              sessionId: ctrl.session.id,
              seq: 6,
              tsMs: 2010,
              type: 'reasoning.completed',
              turnId: 't2',
              payload: const {'item_id': 'rs-1', 'text': 'Let me inspect files and invoke search.'},
            ),
            WorkEvent(
              eventId: 't2-rd1',
              sessionId: ctrl.session.id,
              seq: 7,
              tsMs: 2020,
              type: 'tool.started',
              turnId: 't2',
              payload: const {'call_id': 'rd-1', 'kind': 'file_read', 'title': 'Read pubspec.yaml'},
            ),
            WorkEvent(
              eventId: 't2-rd1d',
              sessionId: ctrl.session.id,
              seq: 8,
              tsMs: 2040,
              type: 'tool.completed',
              turnId: 't2',
              payload: const {'call_id': 'rd-1', 'status': 'completed', 'duration_ms': 20},
            ),
            WorkEvent(
              eventId: 't2-mcp',
              sessionId: ctrl.session.id,
              seq: 9,
              tsMs: 2050,
              type: 'tool.started',
              turnId: 't2',
              payload: const {'call_id': 'mcp-1', 'kind': 'mcp', 'title': 'mewhub_web.academic_search'},
            ),
            WorkEvent(
              eventId: 't2-mcpd',
              sessionId: ctrl.session.id,
              seq: 10,
              tsMs: 2150,
              type: 'tool.completed',
              turnId: 't2',
              payload: const {'call_id': 'mcp-1', 'status': 'completed', 'output': '3 papers', 'duration_ms': 100},
            ),
            WorkEvent(
              eventId: 't2-sh',
              sessionId: ctrl.session.id,
              seq: 11,
              tsMs: 2160,
              type: 'tool.started',
              turnId: 't2',
              payload: const {'call_id': 'grp-sh-1', 'kind': 'shell', 'title': 'dart test'},
            ),
            WorkEvent(
              eventId: 't2-shd',
              sessionId: ctrl.session.id,
              seq: 12,
              tsMs: 2300,
              type: 'tool.completed',
              turnId: 't2',
              payload: const {'call_id': 'grp-sh-1', 'status': 'completed', 'output': 'All passed', 'duration_ms': 140},
            ),
            WorkEvent(
              eventId: 't2-m',
              sessionId: ctrl.session.id,
              seq: 13,
              tsMs: 2400,
              type: 'message.completed',
              turnId: 't2',
              payload: const {'text': 'Inspection complete.'},
            ),
          ]);
        });

        work.setMode(AppWorkspaceMode.work);
        await tester.pumpWidget(_wrap(store: h.store, app: h.app, work: work, child: const WorkPage()));
        await _frames(tester, 14);

        // Single isolated tool stays standalone; consecutive run collapses into ONE WorkActivityGroupCard.
        expect(find.byKey(const ValueKey('work-shell-card-solo-1')), findsOneWidget);
        expect(find.byType(WorkActivityGroupCard), findsOneWidget);
        // Collapsed group hides nested rows until expanded.
        expect(find.byKey(const ValueKey('work-shell-card-mcp-1')), findsNothing);
        expect(find.byKey(const ValueKey('work-shell-card-grp-sh-1')), findsNothing);
        expect(find.byKey(const ValueKey('work-reasoning-reasoning:t2:reasoning')), findsNothing);

        // Expand group card -> renders sticky collapse header and nested rows.
        await tester.tap(find.byType(WorkActivityGroupCard));
        await _frames(tester, 12);
        final stickyCollapse = find.byWidgetPredicate(
          (w) => w.key is ValueKey<String> && (w.key as ValueKey<String>).value.startsWith('sticky-collapse-activity:'),
        );
        expect(stickyCollapse, findsOneWidget);
        expect(find.byKey(const ValueKey('work-reasoning-reasoning:t2:reasoning')), findsOneWidget);
        expect(find.byKey(const ValueKey('work-shell-card-mcp-1')), findsOneWidget);
        expect(find.byKey(const ValueKey('work-shell-card-grp-sh-1')), findsOneWidget);

        // Tapping sticky collapse bar collapses the group back.
        await tester.tap(stickyCollapse);
        await _frames(tester, 10);
        expect(stickyCollapse, findsNothing);
        expect(find.byKey(const ValueKey('work-shell-card-mcp-1')), findsNothing);
        expect(find.byType(WorkActivityGroupCard), findsOneWidget);
        expect(tester.takeException(), isNull);
      },
    );
  });

  group('v2.3.2 cloud upgrade hardening', () {
    testWidgets('WorkNodeDetailPage renders staged label and staged is non-terminal', (tester) async {
      const staged = WorkUpdateProgress(stage: 'staged', progress: 0.95, version: '2.3.2');
      expect(staged.isTerminal, isFalse);
      expect(staged.isSuccess, isFalse);
      expect(staged.isFailure, isFalse);

      final h = await tester.runAsync(_createHarness);
      final node = WorkNode(id: 'node-st', name: 'Staged VPS', address: 'st.example.com', packVersion: '2.3.1');
      final work = _NodeProgressFakeWorkState(store: h!.store, db: h.db, node: node, progress: staged);
      addTearDown(() async {
        work.dispose();
        await _disposeHarness(tester, h);
      });

      tester.view.physicalSize = const Size(420, 960);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);

      await tester.pumpWidget(
        _wrap(
          store: h.store,
          app: h.app,
          work: work,
          child: WorkNodeDetailPage(nodeId: node.id),
        ),
      );
      await _frames(tester, 12);

      final stagedLabel = find.text('新版本已就绪，准备重启…');
      await tester.scrollUntilVisible(stagedLabel, 240, scrollable: find.byType(Scrollable).first);
      await _frames(tester, 6);
      expect(stagedLabel, findsOneWidget);
      expect(tester.takeException(), isNull);
    });

    test(
      'staged -> restarting -> reconnect liveCaps (2.3.2) completes to updated (100%) and updates packVersion',
      () async {
        final h = await _createHarness();
        final node = WorkNode(
          id: 'node-up-232',
          name: 'Upgrade VPS',
          address: 'up232.example.com',
          packVersion: '2.3.1',
          availablePackVersion: '2.3.2',
        );
        final sharedEvents = StreamController<WorkEvent>.broadcast();
        var liveVersion = '2.3.1';
        late _UpgradeFakeTransport latestTransport;

        final work = WorkAppState(
          store: h.store,
          db: h.db,
          transportFactory:
              ({
                required WorkNode node,
                required WorkNodeSecrets secrets,
                proxy,
                bool direct = false,
                onTokenRefreshed,
                onLatencyMeasured,
                onConnectionStateChanged,
              }) {
                latestTransport = _UpgradeFakeTransport(
                  node: node,
                  livePackVersion: liveVersion,
                  eventsController: sharedEvents,
                  packStatus: WorkPackStatus(currentVersion: liveVersion, state: 'idle'),
                  onConnectionStateChanged: onConnectionStateChanged,
                );
                return latestTransport;
              },
        );

        try {
          await work.init(autoConnect: false);
          await work.saveNode(node);
          await h.store.saveWorkNodeSecrets(
            node.id,
            const WorkNodeSecrets(deviceId: 'dev-1', deviceEd25519PrivB64: 'cHJpdg==', accessToken: 'tok-1'),
          );
          await work.connectNode(node.id);

          // 1. Emit staged (0.95) — must remain active pre-restart, NOT terminal.
          latestTransport.emitEvent(
            const WorkEvent(
              eventId: 'st-1',
              sessionId: '_node',
              seq: 1,
              tsMs: 1000,
              type: 'pack.update_progress',
              payload: {'stage': 'staged', 'progress': 0.95, 'version': '2.3.2', 'message': 'Staged'},
            ),
          );
          for (var i = 0; i < 40 && work.updateProgressFor(node.id)?.stage != 'staged'; i++) {
            await Future<void>.delayed(const Duration(milliseconds: 20));
          }
          expect(work.updateProgressFor(node.id)?.stage, 'staged');
          expect(work.updateProgressFor(node.id)?.isTerminal, isFalse);

          // 2. Emit restarting (0.96).
          latestTransport.emitEvent(
            const WorkEvent(
              eventId: 'st-2',
              sessionId: '_node',
              seq: 2,
              tsMs: 1100,
              type: 'pack.update_progress',
              payload: {'stage': 'restarting', 'progress': 0.96, 'version': '2.3.2', 'message': 'Restarting'},
            ),
          );
          for (var i = 0; i < 40 && work.updateProgressFor(node.id)?.stage != 'restarting'; i++) {
            await Future<void>.delayed(const Duration(milliseconds: 20));
          }
          expect(work.updateProgressFor(node.id)?.stage, 'restarting');

          // 3. Daemon restarts onto 2.3.2; reconnect fetches liveCaps and completes to updated (100%).
          await work.disconnectNode(node.id);
          liveVersion = '2.3.2';
          latestTransport.livePackVersion = '2.3.2';
          latestTransport.packStatus = const WorkPackStatus(currentVersion: '2.3.2', state: 'idle');
          await work.connectNode(node.id);
          for (var i = 0; i < 40 && work.updateProgressFor(node.id)?.stage != 'updated'; i++) {
            await Future<void>.delayed(const Duration(milliseconds: 20));
          }

          final progress = work.updateProgressFor(node.id);
          expect(progress?.stage, 'updated');
          expect(progress?.progress, 1.0);
          final updatedNode = work.nodes.firstWhere((n) => n.id == node.id);
          expect(updatedNode.packVersion, '2.3.2');
          expect(updatedNode.availablePackVersion, isNull);

          work.dismissUpdateProgress(node.id);
          await h.store.flush();
        } finally {
          work.dispose();
          await sharedEvents.close();
          h.app.dispose();
          h.store.dispose();
          await h.db.close();
          if (await h.tmpDir.exists()) await h.tmpDir.delete(recursive: true);
        }
      },
    );

    test(
      'triggerNodeUpgrade survives transient TimeoutException / SocketException disconnect and completes on reconnect',
      () async {
        for (final error in <Object>[
          TimeoutException('upgrade socket timed out'),
          const SocketException('connection reset by peer'),
        ]) {
          final h = await _createHarness();
          final node = WorkNode(
            id: 'node-disc-${error.runtimeType}',
            name: 'Disconnect VPS',
            address: 'disc.example.com',
            packVersion: '2.3.1',
            availablePackVersion: '2.3.2',
          );
          final sharedEvents = StreamController<WorkEvent>.broadcast();
          var liveVersion = '2.3.1';
          var upgradeCalls = 0;

          final work = WorkAppState(
            store: h.store,
            db: h.db,
            transportFactory:
                ({
                  required WorkNode node,
                  required WorkNodeSecrets secrets,
                  proxy,
                  bool direct = false,
                  onTokenRefreshed,
                  onLatencyMeasured,
                  onConnectionStateChanged,
                }) {
                  return _UpgradeFakeTransport(
                    node: node,
                    livePackVersion: liveVersion,
                    eventsController: sharedEvents,
                    packStatus: WorkPackStatus(currentVersion: liveVersion, state: 'idle'),
                    onTriggerUpgrade: () async {
                      upgradeCalls++;
                      liveVersion = '2.3.2';
                      throw error;
                    },
                  );
                },
          );

          try {
            await work.init(autoConnect: false);
            await work.saveNode(node);
            await h.store.saveWorkNodeSecrets(
              node.id,
              const WorkNodeSecrets(deviceId: 'dev-1', deviceEd25519PrivB64: 'cHJpdg==', accessToken: 'tok-1'),
            );
            await work.connectNode(node.id);

            await work.triggerNodeUpgrade(node.id, targetVersion: '2.3.2');

            expect(upgradeCalls, 1);
            expect(work.updateProgressFor(node.id)?.stage, 'updated');
            expect(work.updateProgressFor(node.id)?.progress, 1.0);
            final updatedNode = work.nodes.firstWhere((n) => n.id == node.id);
            expect(updatedNode.packVersion, '2.3.2');
            expect(updatedNode.availablePackVersion, isNull);

            work.dismissUpdateProgress(node.id);
            await h.store.flush();
          } finally {
            work.dispose();
            await sharedEvents.close();
            h.app.dispose();
            h.store.dispose();
            await h.db.close();
            if (await h.tmpDir.exists()) await h.tmpDir.delete(recursive: true);
          }
        }
      },
    );
  });
}
