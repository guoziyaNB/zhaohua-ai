import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:mewhub/ai/provider_config.dart';
import 'package:mewhub/core/paths.dart';
import 'package:mewhub/data/database.dart';
import 'package:mewhub/state/settings_store.dart';
import 'package:mewhub/work/work.dart';
import 'package:path/path.dart' as p;
import 'package:sqflite_common_ffi/sqflite_ffi.dart';

class _DirectHttpOverrides extends HttpOverrides {}

Future<void> _waitFor(bool Function() predicate, {Duration timeout = const Duration(seconds: 5)}) async {
  final caller = StackTrace.current.toString().split('\n').take(3).join(' | ');
  final deadline = DateTime.now().add(timeout);
  while (DateTime.now().isBefore(deadline)) {
    if (predicate()) return;
    await Future<void>.delayed(const Duration(milliseconds: 15));
  }
  fail('Timed out waiting for condition ($caller)');
}

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();
  sqfliteFfiInit();
  databaseFactory = databaseFactoryFfi;

  group('WorkInstallScript', () {
    test('exposes canonical GitHub URLs and builds customizable install commands', () {
      expect(repoUrl, 'https://github.com/mizaawa/mewhub');
      expect(tutorialUrl, 'https://github.com/mizaawa/mewhub/blob/main/docs/work-mode.md');
      expect(releasesUrl, 'https://github.com/mizaawa/mewhub/releases');
      expect(installScriptUrl, 'https://github.com/mizaawa/mewhub/releases/latest/download/install-work.sh');

      final basic = buildInstallCommand();
      expect(basic, 'curl -fsSL $installScriptUrl | bash -s -- --port 8443');

      final custom = buildInstallCommand(
        port: 9443,
        domain: 'work.example.com',
        mirrorPrefix: 'https://ghfast.top',
        withDocker: true,
        withDevTools: true,
      );
      expect(custom, contains('https://ghfast.top/$installScriptUrl'));
      expect(custom, contains('--port 9443'));
      expect(custom, contains('--domain work.example.com'));
      expect(custom, contains('--mirror https://ghfast.top/'));
      expect(custom, contains('--with-docker'));
      expect(custom, contains('--with-dev-tools'));

      final offline = buildOfflineInstallCommand(bundlePath: '/tmp/pack.tar.gz', port: 8443);
      expect(offline, contains('--bundle /tmp/pack.tar.gz'));
      expect(buildSetupGuideSummary(zh: true), isNotEmpty);
      expect(buildSetupGuideSummary(zh: false), isNotEmpty);
      expect(buildManagementCommandsCheatSheet(), contains('mewhubctl doctor'));
    });
  });

  group('WorkTransportClient & WorkAppState integration', () {
    late Directory tempDir;
    late SettingsStore store;
    late AppDatabase db;

    setUp(() async {
      tempDir = await Directory.systemTemp.createTemp('mewhub_work_state');
      AppPaths.support = tempDir;
      AppPaths.cache = tempDir;
      FlutterSecureStorage.setMockInitialValues({});
      store = await SettingsStore.load();
      db = await AppDatabase.open(p.join(tempDir.path, 'mewhub.db'));
    });

    tearDown(() async {
      await db.close();
      store.dispose();
      await store.flush();
      await tempDir.delete(recursive: true);
    });

    test('connects via probeAndConnect, streams WSS events, replays offline outbox, records work usage, and debounces sync', () async {
      await HttpOverrides.runWithHttpOverrides(() async {
        final nodeKeys = await generateDeviceKeys(deviceId: 'node-mock');
        final receivedRpc = <Map<String, dynamic>>[];
        final syncPaths = <String>[];
        final uploadedChunks = BytesBuilder();
        var uploadHeaders = <String, String>{};
        WebSocket? serverWs;

        final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
        addTearDown(() async {
          await serverWs?.close();
          await server.close(force: true);
        });

        server.listen((req) async {
          if (req.uri.path == '/healthz') {
            req.response.write('ok');
            await req.response.close();
            return;
          }
          if (req.uri.path == '/api/v1/auth/connect') {
            final body = jsonDecode(await utf8.decodeStream(req)) as Map<String, dynamic>;
            req.response.headers.contentType = ContentType.json;
            req.response.write(
              jsonEncode({
                'access_token': 'mhb_live_token',
                'token_type': 'Bearer',
                'expires_in': 3600,
                'device_id': body['device_id'],
                'node_id': 'node-mock-1',
                'node_name': 'Mock VPS',
                'e2ee_pub': nodeKeys.x25519PubB64,
                'protocol_version': 1,
                'capabilities': {
                  'pack_version': '2.0.0',
                  'codex_version': '0.180.0',
                  'available_pack_version': '2.0.1',
                  'security_tier': 'Tier-S',
                  'workspaces': [
                    {'id': 'ws-main', 'name': 'mewhub', 'path': '/srv/mewhub'},
                  ],
                },
              }),
            );
            await req.response.close();
            return;
          }
          if (req.uri.path == '/api/v1/node/capabilities') {
            req.response.headers.contentType = ContentType.json;
            req.response.write(
              jsonEncode({
                'node_id': 'node-mock-1',
                'node_name': 'Mock VPS',
                'pack_version': '2.0.0',
                'codex_version': '0.180.0',
                'available_pack_version': '2.0.1',
                'security_tier': 'Tier-S',
                'workspaces': [
                  {'id': 'ws-main', 'name': 'mewhub', 'path': '/srv/mewhub'},
                ],
              }),
            );
            await req.response.close();
            return;
          }
          if (req.uri.path == '/api/v1/sessions' && req.method == 'POST') {
            final body = jsonDecode(await utf8.decodeStream(req)) as Map<String, dynamic>;
            req.response.headers.contentType = ContentType.json;
            req.response.write(
              jsonEncode({
                'session_id': 'ses-remote-1',
                'workspace_id': body['workspace_id'] ?? '/srv/mewhub',
                'title': body['title'] ?? 'Session',
                'state': 'idle',
              }),
            );
            await req.response.close();
            return;
          }
          if (req.uri.path == '/api/v1/sync/snapshot' || req.uri.path == '/api/v1/sync/delta') {
            await utf8.decodeStream(req);
            syncPaths.add(req.uri.path);
            req.response.headers.contentType = ContentType.json;
            req.response.write(jsonEncode({'ok': true, 'revision': syncPaths.length, 'conflicts': <Object>[]}));
            await req.response.close();
            return;
          }
          if (req.uri.path == '/api/v1/admin/upgrade/upload') {
            final bytes = await req.fold<BytesBuilder>(BytesBuilder(), (b, c) => b..add(c));
            uploadedChunks.add(bytes.toBytes());
            uploadHeaders = {
              'x-upload-id': req.headers.value('x-upload-id') ?? '',
              'x-expected-sha256': req.headers.value('x-expected-sha256') ?? '',
              'x-finalize': req.headers.value('x-finalize') ?? '',
            };
            req.response.headers.contentType = ContentType.json;
            req.response.write(
              jsonEncode({
                'status': uploadHeaders['x-finalize'] == '1' ? 'applied' : 'chunk_received',
                'pack_status': {'current_version': '2.0.1', 'state': 'tentative'},
              }),
            );
            await req.response.close();
            return;
          }
          if (req.uri.path == '/api/v1/ws') {
            // Verify DPoP header is present on WS upgrade.
            expect(req.headers.value('x-mewhub-dpop'), isNotNull);
            final ws = await WebSocketTransformer.upgrade(req);
            addTearDown(ws.close);
            serverWs = ws;
            ws.listen((raw) {
              if (ws.readyState != WebSocket.open) return;
              final frame = jsonDecode(raw as String) as Map<String, dynamic>;
              receivedRpc.add(frame);
              final id = frame['id'] as String?;
              final method = frame['method'] as String?;
              if (method == 'ping') {
                ws.add(
                  jsonEncode({
                    'type': 'pong',
                    'id': id,
                    'ok': true,
                    'result': {'ts_ms': 1},
                  }),
                );
              } else {
                ws.add(
                  jsonEncode({
                    'type': 'rpc.result',
                    'id': id,
                    'ok': true,
                    'result': {'accepted': true},
                  }),
                );
              }
            });
            return;
          }
          req.response.statusCode = 404;
          await req.response.close();
        });

        final appState = WorkAppState(store: store, db: db, syncDebounce: const Duration(milliseconds: 60));
        addTearDown(appState.dispose);
        await appState.init(autoConnect: false);

        // 1. Pair & connect node.
        final conn = await appState.probeAndAddNode(
          address: '127.0.0.1',
          port: server.port,
          useTls: false,
          accessSecret: 'mew_live_demo',
          direct: true,
        );
        expect(conn.requiresTofuConfirmation, isFalse);
        expect(conn.node?.id, 'node-mock-1');
        expect(appState.nodesWithPackUpdate.length, 1);

        await _waitFor(() => appState.connectionStateFor('node-mock-1') == WorkConnectionState.connected);

        // 2. Chat-to-Work ("聊转工") handoff switches mode & creates session.
        expect(appState.mode, AppWorkspaceMode.chat);
        final controller = await appState.handoffFromChat('Fix the OOM in worker.py', title: 'Fix OOM');
        expect(appState.mode, AppWorkspaceMode.work);
        expect(controller, isNotNull);
        expect(controller!.session.id, 'ses-remote-1');
        expect(appState.consumePendingHandoff()?.contextText, 'Fix the OOM in worker.py');

        // 3. Live events over WSS update pending approvals and write usage_stats(source='work').
        serverWs!.add(
          jsonEncode({
            'proto': 1,
            'event_id': 'ev-apr-1',
            'node_id': 'node-mock-1',
            'session_id': 'ses-remote-1',
            'seq': 1,
            'ts_ms': DateTime.now().millisecondsSinceEpoch,
            'type': 'approval.requested',
            'payload': {'approval_id': 'a1', 'kind': 'command', 'risk_level': 'L2', 'command': 'npm install'},
          }),
        );
        serverWs!.add(
          jsonEncode({
            'proto': 1,
            'event_id': 'ev-usage-1',
            'node_id': 'node-mock-1',
            'session_id': 'ses-remote-1',
            'seq': 2,
            'ts_ms': DateTime.now().millisecondsSinceEpoch,
            'type': 'usage.metrics',
            'payload': {'model_id': 'gpt-5.3-codex', 'input_tokens': 800, 'output_tokens': 200, 'cached_tokens': 50},
          }),
        );

        await _waitFor(() => appState.totalPendingApprovals == 1 && controller.totalInputTokens == 800);
        expect(appState.runningSessionCount, 1);
        final sources = await db.usageBySource();
        expect(sources.any((r) => r['source'] == 'work' && r['input'] == 800 && r['output'] == 200), isTrue);

        // 4. Offline queueing into SQLite work_outbox + FIFO replay on reconnect.
        await appState.disconnectNode('node-mock-1');
        expect(appState.connectionStateFor('node-mock-1'), WorkConnectionState.disconnected);
        await controller.sendTurn('Offline prompt 1');
        await controller.sendTurn('Offline prompt 2');
        expect(controller.pendingOutbox.length, 2);
        expect(controller.entries.whereType<UserPromptEntry>().where((e) => e.queuedOffline).length, 2);

        receivedRpc.clear();
        await appState.connectNode('node-mock-1');
        await _waitFor(() => controller.pendingOutbox.isEmpty);
        final replayedPrompts = receivedRpc
            .where((f) => f['method'] == 'turn.start')
            .map((f) => (f['params'] as Map)['prompt'])
            .toList();
        expect(replayedPrompts, ['Offline prompt 1', 'Offline prompt 2']);

        // 5. Debounced settings sync automatically pushes when SettingsStore updates.
        final p0 = ProviderConfig(
          id: 'p-sync-test',
          kind: ProviderKind.openai,
          name: 'OpenAI',
          apiKey: 'sk-debounced',
          baseUrl: 'https://api.openai.com/v1',
        );
        store.update(
          (s) => s.copyWith(
            providers: [...s.providers, p0],
            work: s.work.copyWith(
              syncedProvidersByNode: const {
                'node-mock-1': ['p-sync-test'],
              },
            ),
          ),
        );
        await _waitFor(() => syncPaths.isNotEmpty);
        expect(syncPaths.first, '/api/v1/sync/snapshot');

        // 6. Chunked WorkPack upload sends valid chunks and headers.
        final payloadBytes = Uint8List.fromList(List<int>.generate(150 * 1024, (i) => i % 251));
        final expectedSha = sha256HexSync(payloadBytes);
        final packStatus = await appState.uploadNodePackChunked(
          'node-mock-1',
          Stream<List<int>>.fromIterable([payloadBytes.sublist(0, 70 * 1024), payloadBytes.sublist(70 * 1024)]),
          totalSize: payloadBytes.length,
          expectedSha256: expectedSha,
        );
        expect(packStatus.currentVersion, '2.0.1');
        expect(uploadedChunks.toBytes(), equals(payloadBytes));
        expect(uploadHeaders['x-expected-sha256'], expectedSha);
        expect(uploadHeaders['x-finalize'], '1');
      }, _DirectHttpOverrides());
    });

    test('automatically falls back to SSE + HTTP POST /api/v1/rpc when WebSocket upgrade is blocked', () async {
      await HttpOverrides.runWithHttpOverrides(() async {
        final devKeys = await generateDeviceKeys(deviceId: 'dev-sse');
        var rpcReceived = false;

        final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
        addTearDown(() => server.close(force: true));
        server.listen((req) async {
          if (req.uri.path == '/api/v1/ws') {
            // Simulate corporate firewall rejecting WebSocket upgrade.
            req.response.statusCode = HttpStatus.forbidden;
            req.response.write('ws blocked');
            await req.response.close();
            return;
          }
          if (req.uri.path == '/api/v1/events/sse') {
            req.response.bufferOutput = false;
            req.response.headers.contentType = ContentType('text', 'event-stream');
            final ev = jsonEncode({
              'proto': 1,
              'event_id': 'sse-ev-1',
              'node_id': 'node-sse',
              'session_id': 'ses-sse',
              'seq': 1,
              'ts_ms': 1000,
              'type': 'message.completed',
              'payload': {'text': 'Hello via SSE fallback'},
            });
            req.response.write('id: ses-sse:1\nevent: message.completed\ndata: $ev\n\n');
            await req.response.flush();
            return;
          }
          if (req.uri.path == '/api/v1/rpc') {
            rpcReceived = true;
            await utf8.decodeStream(req);
            req.response.headers.contentType = ContentType.json;
            req.response.write(
              jsonEncode({
                'type': 'rpc.result',
                'ok': true,
                'result': {'via': 'http_rpc'},
              }),
            );
            await req.response.close();
            return;
          }
          req.response.statusCode = 404;
          await req.response.close();
        });

        final states = <WorkConnectionState>[];
        final events = <WorkEvent>[];
        final transport = WorkTransportClient(
          node: WorkNode(id: 'node-sse', name: 'SSE Node', address: '127.0.0.1', port: server.port, useTls: false),
          secrets: WorkNodeSecrets(
            deviceId: devKeys.deviceId,
            deviceEd25519PrivB64: devKeys.ed25519PrivB64,
            deviceEd25519PubB64: devKeys.ed25519PubB64,
            accessToken: 'mhb_sse',
          ),
          direct: true,
          onConnectionStateChanged: (st, _) => states.add(st),
        );
        addTearDown(transport.close);
        final sub = transport.events.listen(events.add);
        addTearDown(sub.cancel);

        await transport.connect();
        await _waitFor(() => events.isNotEmpty);

        expect(states, contains(WorkConnectionState.degradedSse));
        expect(events.single.type, 'message.completed');
        expect(events.single.payload['text'], 'Hello via SSE fallback');

        final rpcRes = await transport.sendRpc('turn.start', {'session_id': 'ses-sse', 'prompt': 'ping'});
        expect(rpcReceived, isTrue);
        expect(rpcRes['via'], 'http_rpc');
      }, _DirectHttpOverrides());
    });

    test('maps Go protocol.Session fields (workspace_id, last_seq, missing node_id) and prefers workspace id over raw path', () async {
      // Direct unit check on WorkSession.fromJson with Go protocol.Session wire format.
      final parsed = WorkSession.fromJson(const {
        'session_id': 'ses_go_1',
        'workspace_id': 'ws_default',
        'title': 'Go Session',
        'engine_id': 'codex-appserver',
        'state': 'idle',
        'approval_policy': 'ask',
        'last_seq': 42,
        'created_at': 1766755200000,
        'updated_at': 1766755210000,
      });
      expect(parsed.id, 'ses_go_1');
      expect(parsed.workspacePath, 'ws_default');
      expect(parsed.lastAckedSeq, 42);

      await HttpOverrides.runWithHttpOverrides(() async {
        final nodeKeys = await generateDeviceKeys(deviceId: 'node-go-compat');
        String? requestedTreePath;

        final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
        addTearDown(() => server.close(force: true));
        server.listen((req) async {
          if (req.uri.path == '/healthz') {
            req.response.write('ok');
            await req.response.close();
            return;
          }
          if (req.uri.path == '/api/v1/auth/connect') {
            final body = jsonDecode(await utf8.decodeStream(req)) as Map<String, dynamic>;
            req.response.headers.contentType = ContentType.json;
            req.response.write(
              jsonEncode({
                'access_token': 'mhb_go_compat',
                'token_type': 'Bearer',
                'device_id': body['device_id'],
                'node_id': 'node-go-1',
                'node_name': 'Go Node',
                'e2ee_pub': nodeKeys.x25519PubB64,
                'protocol_version': 1,
                'capabilities': {
                  'pack_version': '2.0.0.0',
                  'workspaces': [
                    {'id': 'ws_default', 'name': 'default', 'path': '/opt/mewhub/workspaces/default'},
                  ],
                },
              }),
            );
            await req.response.close();
            return;
          }
          if (req.uri.path == '/api/v1/sessions' && req.method == 'POST') {
            await utf8.decodeStream(req);
            req.response.headers.contentType = ContentType.json;
            // Simulate Go protocol.Session returning canonical workspace_id (no workspace_path / no node_id).
            req.response.write(
              jsonEncode({
                'session_id': 'ses_created_1',
                'workspace_id': 'ws_default',
                'title': 'Created',
                'state': 'idle',
                'last_seq': 1,
              }),
            );
            await req.response.close();
            return;
          }
          if (req.uri.path == '/api/v1/sessions' && req.method == 'GET') {
            req.response.headers.contentType = ContentType.json;
            req.response.write(
              jsonEncode({
                'sessions': [
                  {
                    'session_id': 'ses_listed_1',
                    'workspace_id': 'ws_default',
                    'title': 'Listed',
                    'state': 'running',
                    'last_seq': 17,
                  },
                ],
              }),
            );
            await req.response.close();
            return;
          }
          if (req.uri.path == '/api/v1/workspaces/ws_default/tree') {
            requestedTreePath = req.uri.path;
            req.response.headers.contentType = ContentType.json;
            req.response.write(
              jsonEncode({
                'entries': [
                  {'path': 'README.md', 'name': 'README.md', 'is_dir': false, 'size': 120},
                ],
              }),
            );
            await req.response.close();
            return;
          }
          req.response.statusCode = 404;
          await req.response.close();
        });

        // 1. probeAndConnect prefers workspace id ('ws_default') over raw filesystem path.
        final conn = await WorkTransportClient.probeAndConnect(
          '127.0.0.1',
          'mew_live_secret',
          port: server.port,
          useTls: false,
          direct: true,
        );
        expect(conn.node, isNotNull);
        expect(conn.node!.defaultWorkspace, 'ws_default');

        final transport = WorkTransportClient(node: conn.node!, secrets: conn.secrets!, direct: true);
        addTearDown(transport.close);

        // 2. createRemoteSession preserves server canonical workspace_id even if caller passed a raw path.
        final created = await transport.createRemoteSession(workspaceId: '/opt/mewhub/workspaces/default');
        expect(created.id, 'ses_created_1');
        expect(created.nodeId, 'node-go-1');
        expect(created.workspacePath, 'ws_default');
        expect(created.lastAckedSeq, 1);

        // 3. Subsequent file tree request uses clean /api/v1/workspaces/ws_default/tree (no double-slash 301).
        final files = await transport.listFiles(created.workspacePath);
        expect(requestedTreePath, '/api/v1/workspaces/ws_default/tree');
        expect(files.single.name, 'README.md');

        // 4. listRemoteSessions fills missing node_id and maps workspace_id + last_seq.
        final listed = await transport.listRemoteSessions();
        expect(listed.length, 1);
        expect(listed.single.id, 'ses_listed_1');
        expect(listed.single.nodeId, 'node-go-1');
        expect(listed.single.workspacePath, 'ws_default');
        expect(listed.single.lastAckedSeq, 17);
      }, _DirectHttpOverrides());
    });

    test('syncs multi-device sessions preserving cursor invariant, paginates hydration, propagates broadcasts, and exports local_id', () async {
      await HttpOverrides.runWithHttpOverrides(() async {
        const localModelUuid = '11111111-2222-4333-8444-555555555555';
        final provider = ProviderConfig(
          id: 'prov-main',
          kind: ProviderKind.openai,
          name: 'Main OpenAI',
          apiKey: 'sk-test-key',
          baseUrl: 'https://api.openai.com/v1',
          models: [ModelConfig(id: localModelUuid, modelId: 'gpt-5.3-codex', displayName: 'GPT-5.3 Codex')],
        );
        store.update(
          (s) => s.copyWith(
            providers: [provider],
            work: s.work.copyWith(
              syncedProvidersByNode: const {
                'node-sync-1': ['prov-main'],
              },
            ),
          ),
        );

        // Verify work_sync_service exports local_id alongside id.
        final syncSvc = WorkSyncService();
        final extraction = syncSvc.extractForNode(
          node: WorkNode(id: 'node-sync-1', name: 'Sync Node', address: '127.0.0.1'),
          settings: store.value,
          deviceId: 'dev-a',
        );
        final exportedProviders = extraction.configPlane['providers'] as List<dynamic>;
        final exportedModels = (exportedProviders.single as Map<String, dynamic>)['models'] as List<dynamic>;
        final exportedModel = exportedModels.single as Map<String, dynamic>;
        expect(exportedModel['id'], 'gpt-5.3-codex');
        expect(exportedModel['local_id'], localModelUuid);

        final patchCalls = <Map<String, dynamic>>[];
        final archivedIds = <String>[];
        final eventFetchCursors = <int>[];
        WebSocket? serverWs;

        final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
        addTearDown(() async {
          await serverWs?.close();
          await server.close(force: true);
        });

        server.listen((req) async {
          final path = req.uri.path;
          if (path == '/api/v1/node/capabilities') {
            req.response.headers.contentType = ContentType.json;
            req.response.write(jsonEncode({'node_id': 'node-sync-1', 'node_name': 'Sync Node'}));
            await req.response.close();
            return;
          }
          if (path == '/api/v1/sessions' && req.method == 'GET') {
            req.response.headers.contentType = ContentType.json;
            req.response.write(
              jsonEncode({
                'sessions': [
                  {
                    'session_id': 'ses-synced-1',
                    'workspace_id': 'ws_main',
                    'title': 'From Phone A',
                    'state': 'idle',
                    'model_ref': 'prov-main/gpt-5.3-codex',
                    'last_seq': 3,
                    'updated_at': 1766755300000,
                  },
                ],
              }),
            );
            await req.response.close();
            return;
          }
          if (path == '/api/v1/sessions/ses-synced-1/events' && req.method == 'GET') {
            final afterSeq = int.tryParse(req.uri.queryParameters['after_seq'] ?? '0') ?? 0;
            eventFetchCursors.add(afterSeq);
            req.response.headers.contentType = ContentType.json;
            if (afterSeq == 0) {
              req.response.write(
                jsonEncode({
                  'events': [
                    {
                      'proto': 1,
                      'event_id': 'ev-h1',
                      'session_id': 'ses-synced-1',
                      'turn_id': 't1',
                      'seq': 1,
                      'ts_ms': 1766755301000,
                      'type': 'turn.started',
                      'payload': {'prompt': 'Hello from Phone A'},
                    },
                    {
                      'proto': 1,
                      'event_id': 'ev-h2',
                      'session_id': 'ses-synced-1',
                      'turn_id': 't1',
                      'item_id': 'm1',
                      'seq': 2,
                      'ts_ms': 1766755302000,
                      'type': 'message.completed',
                      'payload': {'text': 'Reply part 1'},
                    },
                  ],
                  'head_seq': 3,
                  'has_more': true,
                }),
              );
            } else {
              req.response.write(
                jsonEncode({
                  'events': [
                    {
                      'proto': 1,
                      'event_id': 'ev-h3',
                      'session_id': 'ses-synced-1',
                      'turn_id': 't1',
                      'seq': 3,
                      'ts_ms': 1766755303000,
                      'type': 'turn.completed',
                      'payload': {'status': 'completed'},
                    },
                  ],
                  'head_seq': 3,
                  'has_more': false,
                }),
              );
            }
            await req.response.close();
            return;
          }
          if (path.startsWith('/api/v1/sessions/') && req.method == 'PATCH') {
            final body = jsonDecode(await utf8.decodeStream(req)) as Map<String, dynamic>;
            patchCalls.add({'path': path, ...body});
            req.response.headers.contentType = ContentType.json;
            req.response.write(jsonEncode({'session_id': path.split('/').last, ...body}));
            await req.response.close();
            return;
          }
          if (path.startsWith('/api/v1/sessions/') && req.method == 'DELETE') {
            archivedIds.add(path.split('/').last);
            req.response.headers.contentType = ContentType.json;
            req.response.write(jsonEncode({'ok': true}));
            await req.response.close();
            return;
          }
          if (path == '/api/v1/ws') {
            final ws = await WebSocketTransformer.upgrade(req);
            addTearDown(ws.close);
            serverWs = ws;
            ws.listen((raw) {
              if (ws.readyState != WebSocket.open) return;
              final frame = jsonDecode(raw as String) as Map<String, dynamic>;
              ws.add(
                jsonEncode({
                  'type': 'rpc.result',
                  'id': frame['id'],
                  'ok': true,
                  'result': {'accepted': true},
                }),
              );
            });
            return;
          }
          req.response.statusCode = 404;
          await req.response.close();
        });

        final devKeys = await generateDeviceKeys(deviceId: 'dev-sync-b');
        final node = WorkNode(
          id: 'node-sync-1',
          name: 'Sync Node',
          address: '127.0.0.1',
          port: server.port,
          useTls: false,
        );
        final secrets = WorkNodeSecrets(
          deviceId: devKeys.deviceId,
          deviceEd25519PrivB64: devKeys.ed25519PrivB64,
          deviceEd25519PubB64: devKeys.ed25519PubB64,
          accessToken: 'mhb_sync_tok',
        );

        // Seed one stale local session (should be pruned) and one offline-created session with outbox (must stay!).
        await db.saveWorkNode(node);
        await db.saveWorkSession(
          WorkSession(id: 'ses-stale-gone', nodeId: node.id, workspacePath: 'ws_main', title: 'Stale'),
        );
        await db.saveWorkSession(
          WorkSession(id: 'ses-offline-new', nodeId: node.id, workspacePath: 'ws_main', title: 'Offline Draft'),
        );
        await db.enqueueWorkOutbox(
          const WorkOutboxItem(
            id: 'ob-keep',
            sessionId: 'ses-offline-new',
            nodeId: 'node-sync-1',
            clientMsgId: 'cmsg-keep',
            kind: 'turn.start',
            payload: {'prompt': 'keep me'},
            createdAtMs: 1000,
          ),
        );

        final appState = WorkAppState(store: store, db: db);
        addTearDown(appState.dispose);
        await appState.init(autoConnect: false);
        await appState.saveNode(node.copyWith(clientProxyId: 'direct'), secrets: secrets);
        await appState.connectNode(node.id);
        await _waitFor(() => appState.connectionStateFor(node.id) == WorkConnectionState.connected);

        // Wait for initial auto-sync on connect to populate ses-synced-1 and paginate its events.
        await _waitFor(() => appState.controllerForSession('ses-synced-1')?.lastSeq == 3);
        expect(appState.sessions.any((s) => s.id == 'ses-stale-gone'), isFalse);
        expect(appState.sessions.any((s) => s.id == 'ses-offline-new'), isTrue);
        expect(eventFetchCursors, [0, 2]);

        // Verify cursor invariant explicitly on syncRemoteSessions(hydrateHistory: false) with a new remote session.
        final ctrl = appState.controllerForSession('ses-synced-1')!;
        expect(ctrl.entries.whereType<UserPromptEntry>().single.text, 'Hello from Phone A');
        expect(ctrl.entries.whereType<AssistantMessageEntry>().single.text, 'Reply part 1');

        // Verify rename / updateModelRef (UUID normalized to canonical) / updateApprovalPolicy propagate via PATCH.
        await ctrl.rename('Renamed Here');
        await ctrl.updateModelRef(localModelUuid);
        await ctrl.updateApprovalPolicy(WorkApprovalPolicy.sandboxAuto);
        await _waitFor(() => patchCalls.where((c) => c['path'] == '/api/v1/sessions/ses-synced-1').length == 3);
        final syncedPatches = patchCalls.where((c) => c['path'] == '/api/v1/sessions/ses-synced-1').toList();
        expect(ctrl.session.modelRef, 'prov-main/gpt-5.3-codex');
        expect(syncedPatches.any((c) => c['title'] == 'Renamed Here'), isTrue);
        expect(syncedPatches.any((c) => c['model_ref'] == 'prov-main/gpt-5.3-codex'), isTrue);
        expect(syncedPatches.any((c) => c['approval_policy'] == 'sandbox_auto'), isTrue);

        // Live node broadcast: session.created keeps lastAckedSeq == 0 before hydration.
        serverWs!.add(
          jsonEncode({
            'proto': 1,
            'event_id': 'ev-bc-1',
            'node_id': node.id,
            'session_id': '_node',
            'seq': 0,
            'ts_ms': DateTime.now().millisecondsSinceEpoch,
            'type': 'session.created',
            'payload': {
              'session': {
                'session_id': 'ses-live-2',
                'workspace_id': 'ws_main',
                'title': 'Created on Phone B',
                'state': 'idle',
                'last_seq': 12,
                'updated_at': 1766755400000,
              },
            },
          }),
        );
        await _waitFor(() => appState.sessions.any((s) => s.id == 'ses-live-2'));
        final createdLocal = await db.getWorkSession('ses-live-2');
        expect(createdLocal, isNotNull);
        expect(createdLocal!.lastAckedSeq, 0);

        // Live node broadcast: session.updated refreshes metadata.
        serverWs!.add(
          jsonEncode({
            'proto': 1,
            'event_id': 'ev-bc-2',
            'node_id': node.id,
            'session_id': '_node',
            'seq': 0,
            'ts_ms': DateTime.now().millisecondsSinceEpoch,
            'type': 'session.updated',
            'payload': {
              'session': {
                'session_id': 'ses-live-2',
                'workspace_id': 'ws_main',
                'title': 'Updated on Phone B',
                'state': 'idle',
                'last_seq': 12,
                'updated_at': 1766755405000,
              },
            },
          }),
        );
        await _waitFor(() => appState.sessions.any((s) => s.id == 'ses-live-2' && s.title == 'Updated on Phone B'));

        // Live node broadcast: session.archived removes locally.
        serverWs!.add(
          jsonEncode({
            'proto': 1,
            'event_id': 'ev-bc-3',
            'node_id': node.id,
            'session_id': '_node',
            'seq': 0,
            'ts_ms': DateTime.now().millisecondsSinceEpoch,
            'type': 'session.archived',
            'payload': {'session_id': 'ses-live-2'},
          }),
        );
        await _waitFor(() => !appState.sessions.any((s) => s.id == 'ses-live-2'));
        expect(await db.getWorkSession('ses-live-2'), isNull);

        // Deleting locally calls DELETE /api/v1/sessions/:sid on server.
        await appState.deleteSession('ses-synced-1');
        await _waitFor(() => archivedIds.contains('ses-synced-1'));
        expect(await db.getWorkSession('ses-synced-1'), isNull);
      }, _DirectHttpOverrides());
    });
  });
}
