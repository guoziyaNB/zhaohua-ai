import 'dart:convert';
import 'dart:io';

import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:mewhub/ai/provider_config.dart';
import 'package:mewhub/core/net.dart';
import 'package:mewhub/core/paths.dart';
import 'package:mewhub/data/database.dart';
import 'package:mewhub/data/settings.dart';
import 'package:mewhub/state/settings_store.dart';
import 'package:mewhub/work/work.dart';
import 'package:path/path.dart' as p;
import 'package:sqflite_common_ffi/sqflite_ffi.dart';

class _DirectHttpOverrides extends HttpOverrides {}

Future<void> _waitFor(bool Function() predicate, {Duration timeout = const Duration(seconds: 5)}) async {
  final deadline = DateTime.now().add(timeout);
  while (DateTime.now().isBefore(deadline)) {
    if (predicate()) return;
    await Future<void>.delayed(const Duration(milliseconds: 15));
  }
  fail('Timed out waiting for condition');
}

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();
  sqfliteFfiInit();
  databaseFactory = databaseFactoryFfi;

  group('Metrics and storage models', () {
    test('round-trips WorkNodeMetrics JSON cleanly', () {
      final json = <String, dynamic>{
        'ts_ms': 1735275600000,
        'hostname': 'prod-node-1',
        'os': 'linux',
        'arch': 'amd64',
        'kernel': '6.8.0-generic',
        'uptime_sec': 86400,
        'go_version': 'go1.24.0',
        'pack_version': '2.2.0',
        'codex_version': '0.45.0',
        'active_sessions': 3,
        'running_turns': 1,
        'process_rss_bytes': 42000000,
        'goroutines': 28,
        'cpu': {
          'usage_percent': 37.5,
          'cores': 8,
          'model': 'AMD EPYC 7B13',
          'load_1': 1.2,
          'load_5': 0.9,
          'load_15': 0.7,
        },
        'memory': {
          'total_bytes': 16000000000,
          'used_bytes': 8000000000,
          'available_bytes': 8000000000,
          'free_bytes': 4000000000,
          'used_percent': 50.0,
          'swap_total_bytes': 2000000000,
          'swap_used_bytes': 100000000,
        },
        'disk': {
          'mount_path': '/',
          'data_dir': '/var/lib/mewhub',
          'total_bytes': 100000000000,
          'used_bytes': 40000000000,
          'free_bytes': 60000000000,
          'used_percent': 40.0,
          'data_dir_bytes': 500000000,
        },
        'history': [
          {'ts_ms': 1735275595000, 'cpu_percent': 32.0, 'memory_percent': 49.5, 'disk_percent': 40.0},
          {'ts_ms': 1735275600000, 'cpu_percent': 37.5, 'memory_percent': 50.0, 'disk_percent': 40.0},
        ],
      };

      final metrics = WorkNodeMetrics.fromJson(json);
      expect(metrics.hostname, 'prod-node-1');
      expect(metrics.cpu.cores, 8);
      expect(metrics.cpu.load1, 1.2);
      expect(metrics.memory.usedPercent, 50.0);
      expect(metrics.disk.dataDirBytes, 500000000);
      expect(metrics.history, hasLength(2));
      expect(WorkNodeMetrics.fromJson(metrics.toJson()).cpu.model, 'AMD EPYC 7B13');
      expect(metrics.copyWith(goroutines: 42).goroutines, 42);
    });

    test('round-trips WorkStorageOverview, WorkCleanResult, and WorkPruneResult', () {
      final overview = WorkStorageOverview.fromJson({
        'data_dir_bytes': 1000,
        'db_bytes': 400,
        'blobs_bytes': 200,
        'blobs_count': 2,
        'runtimes_bytes': 100,
        'releases_bytes': 150,
        'staging_bytes': 50,
        'scratch_dir': '/data/scratch',
        'scratch_bytes': 100,
        'scratch_file_count': 3,
        'workspaces_total_bytes': 5000,
        'disk_total_bytes': 100000,
        'disk_free_bytes': 90000,
        'workspaces': [
          {
            'id': 'ws_1',
            'name': 'MewHub',
            'path': '/srv/mewhub',
            'exists': true,
            'size_bytes': 5000,
            'file_count': 120,
            'cache_bytes': 3000,
            'cache_dirs': ['node_modules', 'build'],
            'is_git_repo': true,
            'session_count': 4,
            'last_modified_ms': 1700000000000,
          },
        ],
        'scratch_files': [
          {'name': 'notes.txt', 'rel_path': 'notes.txt', 'size_bytes': 42, 'is_dir': false, 'modified_ms': 1700},
        ],
        'sessions': [
          {
            'session_id': 's_1',
            'title': 'Refactor',
            'workspace_id': 'ws_1',
            'workspace_name': 'MewHub',
            'state': 'idle',
            'archived': false,
            'event_count': 18,
            'approx_bytes': 4096,
            'updated_at_ms': 1700000001000,
          },
        ],
      });

      expect(overview.workspaces.single.cacheDirs, ['node_modules', 'build']);
      expect(overview.scratchFiles.single.relPath, 'notes.txt');
      expect(overview.sessions.single.approxBytes, 4096);
      expect(WorkStorageOverview.fromJson(overview.toJson()).scratchFileCount, 3);

      final clean = WorkCleanResult.fromJson({
        'freed_bytes': 2048,
        'removed_paths': ['web/node_modules'],
      });
      expect(clean.freedBytes, 2048);
      expect(clean.removedPaths, ['web/node_modules']);

      final prune = WorkPruneResult.fromJson({
        'freed_bytes': 8192,
        'purged_sessions': 2,
        'removed_blobs': 5,
        'vacuumed': true,
      });
      expect(prune.purgedSessions, 2);
      expect(prune.removedBlobs, 5);
      expect(prune.vacuumed, isTrue);
    });
  });

  group('Semver normalization, version status, and WorkUpdatePolicy', () {
    test('compareWorkSemver normalizes v-prefix, +build, 3 vs 4 parts, and prerelease', () {
      expect(compareWorkSemver('2.2.0', '2.2.0.0'), 0);
      expect(compareWorkSemver('v2.2.0+build.12', 'V2.2.0.0+99'), 0);
      expect(compareWorkSemver('2.2.0', '2.2.1'), lessThan(0));
      expect(compareWorkSemver('2.2.1.0', '2.2.0'), greaterThan(0));
      expect(compareWorkSemver('2.2.0-beta.1', '2.2.0'), lessThan(0));
      expect(compareWorkSemver('2.2.0-beta.2', '2.2.0-beta.10'), lessThan(0));
      expect(compareWorkSemver('2.2.0-alpha', '2.2.0-beta'), lessThan(0));
      expect(compareWorkSemver('2.2.0-1', '2.2.0-alpha'), lessThan(0));
      expect(compareWorkSemver('2.2.0', '2.2.0-rc.1'), greaterThan(0));
    });

    test('evaluateNodeVersionStatus covers every mismatch state', () {
      final unknown = evaluateNodeVersionStatus(clientVersion: '2.2.0', serverVersion: '  ');
      expect(unknown.kind, WorkVersionMismatchKind.unknown);
      expect(unknown.hasMismatch, isFalse);
      expect(unknown.canUpgradeServer, isFalse);

      final upToDate = evaluateNodeVersionStatus(
        clientVersion: '2.2.0',
        serverVersion: '2.2.0.0',
        cloudVersion: '2.2.0.0',
      );
      expect(upToDate.kind, WorkVersionMismatchKind.upToDate);
      expect(upToDate.hasMismatch, isFalse);

      final serverOld = evaluateNodeVersionStatus(clientVersion: '2.2.0', serverVersion: '2.1.0.0');
      expect(serverOld.kind, WorkVersionMismatchKind.serverOutdatedForClient);
      expect(serverOld.hasMismatch, isTrue);
      expect(serverOld.canUpgradeServer, isTrue);

      final cloudNew = evaluateNodeVersionStatus(
        clientVersion: '2.2.0',
        serverVersion: '2.2.0',
        cloudVersion: '2.3.0.0',
      );
      expect(cloudNew.kind, WorkVersionMismatchKind.cloudUpdateAvailable);
      expect(cloudNew.hasMismatch, isTrue);
      expect(cloudNew.canUpgradeServer, isTrue);

      final clientOldByServer = evaluateNodeVersionStatus(clientVersion: '2.1.0', serverVersion: '2.2.0');
      expect(clientOldByServer.kind, WorkVersionMismatchKind.clientOutdatedForServer);
      expect(clientOldByServer.hasMismatch, isTrue);
      expect(clientOldByServer.canUpgradeServer, isFalse);

      final clientOldByMin = evaluateNodeVersionStatus(
        clientVersion: '2.0.0',
        serverVersion: '2.0.0',
        minAppVersion: '2.2.0',
      );
      expect(clientOldByMin.kind, WorkVersionMismatchKind.clientOutdatedForServer);
      expect(clientOldByMin.summaryEn, contains('2.2.0'));
      expect(clientOldByMin.summaryZh, contains('2.2.0'));
    });

    test('WorkUpdatePolicy clamps interval to [6, 720] and WorkPackStatus parses v2.2 fields', () {
      expect(const WorkUpdatePolicy().checkIntervalHours, 24);
      expect(const WorkUpdatePolicy(checkIntervalHours: 0).checkIntervalHours, 24);
      expect(const WorkUpdatePolicy(checkIntervalHours: -5).checkIntervalHours, 24);
      expect(const WorkUpdatePolicy(checkIntervalHours: 2).checkIntervalHours, 6);
      expect(const WorkUpdatePolicy(checkIntervalHours: 1000).checkIntervalHours, 720);

      final parsedPolicy = WorkUpdatePolicy.fromJson({
        'auto_check_enabled': false,
        'auto_apply_enabled': true,
        'check_interval_hours': 3,
        'channel': '',
        'mirror_prefix': ' https://ghfast.top/ ',
      });
      expect(parsedPolicy.autoCheckEnabled, isFalse);
      expect(parsedPolicy.autoApplyEnabled, isTrue);
      expect(parsedPolicy.checkIntervalHours, 6);
      expect(parsedPolicy.channel, 'stable');
      expect(parsedPolicy.mirrorPrefix, 'https://ghfast.top/');

      final sameVersion = WorkPackStatus.fromJson({'current_version': '2.2.0', 'available_version': '2.2.0.0'});
      expect(sameVersion.updateAvailable, isFalse);
      expect(sameVersion.hasUpdate, isFalse);

      final status = WorkPackStatus.fromJson({
        'current_version': '2.1.0',
        'available_version': '2.2.0.0',
        'update_available': true,
        'min_app_version': '2.1.0',
        'last_check_at': 1000,
        'next_check_at': 2000,
        'etag': '"abc"',
        'rate_limited_until': 3000,
        'last_check_status': 'not_modified',
        'policy': parsedPolicy.toJson(),
      });
      expect(status.hasUpdate, isTrue);
      expect(status.minAppVersion, '2.1.0');
      expect(status.lastCheckAtMs, 1000);
      expect(status.nextCheckAtMs, 2000);
      expect(status.etag, '"abc"');
      expect(status.rateLimitedUntilMs, 3000);
      expect(status.lastCheckStatus, 'not_modified');
      expect(status.policy?.autoApplyEnabled, isTrue);

      final node = WorkNode(name: 'n', address: '127.0.0.1', packVersion: '2.2.0', availablePackVersion: '2.2.0.0');
      expect(node.hasPackUpdate, isFalse);
      expect(node.copyWith(availablePackVersion: '2.2.1.0').hasPackUpdate, isTrue);
    });
  });

  group('Codex native slash commands registry', () {
    test('excludes already-visualized controls from palette and search', () {
      const excluded = {
        'model',
        'effort',
        'reasoning',
        'approvals',
        'approval',
        'permissions',
        'sandbox',
        'policy',
        'ultra',
        'tier',
        'agents',
        'skills',
        'diff',
      };

      expect(kWorkNativeSlashCommands, hasLength(17));
      for (final cmd in kWorkNativeSlashCommands) {
        expect(excluded, isNot(contains(cmd.name)));
        for (final alias in cmd.aliases) {
          expect(excluded, isNot(contains(alias)));
        }
      }

      for (final q in ['model', 'effort', 'approvals', 'skills', 'agents', 'diff']) {
        final filtered = filterWorkSlashCommands(q);
        expect(filtered.any((c) => c.name == q), isFalse);
      }

      expect(filterWorkSlashCommands('/cmp').first.id, WorkSlashCommandId.compact);
      expect(filterWorkSlashCommands('rev').first.id, WorkSlashCommandId.review);
      expect(filterWorkSlashCommands('监控').first.id, WorkSlashCommandId.metrics);
    });

    test('parseWorkSlashInput classifies native, visualCompat, and passthrough commands', () {
      final effort = parseWorkSlashInput('/effort high');
      expect(effort.kind, WorkSlashInvocationKind.visualCompat);
      expect(effort.visualTarget, WorkVisualCompatTarget.reasoningEffort);
      expect(effort.args, 'high');

      final skills = parseWorkSlashInput('/skills');
      expect(skills.kind, WorkSlashInvocationKind.visualCompat);
      expect(skills.visualTarget, WorkVisualCompatTarget.skills);

      final diff = parseWorkSlashInput('/diff src/main.dart');
      expect(diff.kind, WorkSlashInvocationKind.visualCompat);
      expect(diff.visualTarget, WorkVisualCompatTarget.diff);

      final compact = parseWorkSlashInput('/compact');
      expect(compact.kind, WorkSlashInvocationKind.nativeCommand);
      expect(compact.command?.id, WorkSlashCommandId.compact);

      final review = parseWorkSlashInput('/review focus on security');
      expect(review.kind, WorkSlashInvocationKind.nativeCommand);
      expect(review.command?.id, WorkSlashCommandId.review);
      expect(review.args, 'focus on security');

      final custom = parseWorkSlashInput('/my-custom-skill arg1 arg2');
      expect(custom.kind, WorkSlashInvocationKind.skillOrPassthrough);
      expect(custom.commandName, 'my-custom-skill');
      expect(custom.args, 'arg1 arg2');
    });
  });

  group('WorkTransportClient & WorkAppState v2.2 endpoints', () {
    late Directory tempDir;
    late SettingsStore store;
    late AppDatabase db;

    setUp(() async {
      tempDir = await Directory.systemTemp.createTemp('mewhub_v22_core');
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

    test('dispatches v2.2 REST endpoints, handles fallback, and updates version status/events', () async {
      await HttpOverrides.runWithHttpOverrides(() async {
        final requests = <String>[];
        var return404ForUpgradeCheck = false;
        var livePackVersion = '2.1.0';
        var liveAvailableVersion = '2.2.0.0';
        var liveUpdateAvailable = true;
        WebSocket? serverWs;
        final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
        addTearDown(() async {
          await serverWs?.close();
          await server.close(force: true);
        });

        server.listen((req) async {
          requests.add('${req.method} ${req.uri.path}${req.uri.hasQuery ? '?${req.uri.query}' : ''}');
          if (req.uri.path == '/api/v1/ws') {
            serverWs = await WebSocketTransformer.upgrade(req);
            return;
          }
          final bodyText = await utf8.decoder.bind(req).join();
          final body = bodyText.isEmpty ? <String, dynamic>{} : jsonDecode(bodyText) as Map<String, dynamic>;
          req.response.headers.contentType = ContentType.json;

          switch ('${req.method} ${req.uri.path}') {
            case 'GET /api/v1/node/capabilities':
              req.response.write(
                jsonEncode({
                  'node_id': 'n1',
                  'node_name': 'Node 1',
                  'pack_version': livePackVersion,
                  'protocol_version': 1,
                  'pack_status': {
                    'current_version': livePackVersion,
                    'available_version': liveAvailableVersion,
                    'update_available': liveUpdateAvailable,
                    'min_app_version': '2.0.0',
                  },
                  'workspaces': const [],
                }),
              );
            case 'GET /api/v1/node/metrics':
              req.response.write(
                jsonEncode({
                  'hostname': 'lab-box',
                  'cpu': {'usage_percent': 25.0, 'cores': 4},
                  'memory': {'total_bytes': 1024, 'used_bytes': 512, 'used_percent': 50.0},
                  'disk': {'total_bytes': 2048, 'used_bytes': 1024, 'used_percent': 50.0},
                  'history': const [],
                }),
              );
            case 'GET /api/v1/storage/overview':
              req.response.write(jsonEncode({'db_bytes': 1234, 'scratch_file_count': 1}));
            case 'GET /api/v1/storage/scratch':
              req.response.write(
                jsonEncode({
                  'files': [
                    {'name': 'a.log', 'rel_path': 'a.log', 'size_bytes': 10, 'is_dir': false, 'modified_ms': 1},
                  ],
                }),
              );
            case 'GET /api/v1/storage/scratch/file':
              req.response.write(
                jsonEncode({'path': req.uri.queryParameters['path'], 'content': 'hello', 'size_bytes': 5}),
              );
            case 'DELETE /api/v1/storage/scratch':
              req.response.write(jsonEncode({'ok': true, 'freed_bytes': 10}));
            case 'POST /api/v1/storage/workspaces/ws1/clean':
              req.response.write(
                jsonEncode({
                  'freed_bytes': 999,
                  'removed_paths': ['build'],
                }),
              );
            case 'DELETE /api/v1/workspaces/ws1':
              req.response.write(
                jsonEncode({'deleted': true, 'files_deleted': req.uri.queryParameters['delete_files'] == '1'}),
              );
            case 'GET /api/v1/workspaces':
              req.response.write(jsonEncode({'workspaces': const []}));
            case 'GET /api/v1/skills':
              req.response.write(jsonEncode({'skills': const []}));
            case 'GET /api/v1/sessions':
              req.response.write(jsonEncode({'sessions': const []}));
            case 'POST /api/v1/storage/prune':
              req.response.write(
                jsonEncode({
                  'freed_bytes': 555,
                  'purged_sessions': 1,
                  'removed_blobs': 2,
                  'vacuumed': body['vacuum_db'],
                }),
              );
            case 'POST /api/v1/sessions/bulk-delete':
              req.response.write(
                jsonEncode({'deleted_count': (body['session_ids'] as List).length, 'freed_events': 7}),
              );
            case 'POST /api/v1/sessions/s1/compact':
              req.response.write(jsonEncode({'ok': true, 'mode': 'native'}));
            case 'POST /api/v1/sessions/s1/review':
              req.response.write(
                jsonEncode({'ok': true, 'mode': 'native', 'turn_id': 'rev-1', 'echo': body['base_branch']}),
              );
            case 'GET /api/v1/admin/update-policy':
              req.response.write(
                jsonEncode({
                  'policy': {
                    'auto_check_enabled': true,
                    'auto_apply_enabled': false,
                    'check_interval_hours': 24,
                    'channel': 'stable',
                    'mirror_prefix': '',
                  },
                  'pack_status': {'current_version': '2.1.0', 'available_version': '2.2.0.0', 'update_available': true},
                }),
              );
            case 'PUT /api/v1/admin/update-policy':
              req.response.write(
                jsonEncode({
                  'ok': true,
                  'policy': body,
                  'pack_status': {
                    'current_version': '2.1.0',
                    'available_version': '2.2.0.0',
                    'update_available': true,
                    'policy': body,
                  },
                }),
              );
            case 'POST /api/v1/admin/upgrade/check':
              if (return404ForUpgradeCheck) {
                req.response.statusCode = 404;
                req.response.write(jsonEncode({'error': 'not found'}));
              } else {
                req.response.write(
                  jsonEncode({
                    'current_version': '2.1.0',
                    'available_version': '2.2.0.0',
                    'update_available': true,
                    'last_check_status': 'not_modified',
                  }),
                );
              }
            case 'GET /api/v1/admin/pack/status':
              req.response.write(jsonEncode({'current_version': '2.1.0', 'available_version': '2.1.9'}));
            case 'POST /api/v1/admin/upgrade':
              livePackVersion = (body['target_version'] as String?) ?? '2.2.0.0';
              liveAvailableVersion = '';
              liveUpdateAvailable = false;
              req.response.write(
                jsonEncode({
                  'ok': true,
                  'pack_status': {
                    'current_version': livePackVersion,
                    'available_version': '',
                    'update_available': false,
                  },
                }),
              );
            default:
              req.response.statusCode = 404;
              req.response.write(jsonEncode({'error': 'unexpected route'}));
          }
          await req.response.close();
        });

        final node = WorkNode(
          id: 'n1',
          name: 'Node 1',
          address: '127.0.0.1',
          port: server.port,
          useTls: false,
          packVersion: '2.1.0',
        );
        final keys = await generateDeviceKeys(deviceId: 'dev-1');
        final secrets = WorkNodeSecrets(
          deviceId: keys.deviceId,
          deviceEd25519PrivB64: keys.ed25519PrivB64,
          deviceEd25519PubB64: keys.ed25519PubB64,
          accessToken: 'tok-1',
        );
        final work = WorkAppState(store: store, db: db);
        addTearDown(work.dispose);
        await work.saveNode(node, secrets: secrets);
        work.setClientAppVersionForTest('2.2.0');
        await work.init(autoConnect: false);
        await work.connectNode('n1');
        await _waitFor(() => work.packStatusFor('n1') != null);

        expect(work.versionStatusFor('n1').kind, WorkVersionMismatchKind.serverOutdatedForClient);
        expect(work.isVersionNoticeDismissed('n1', 'v2.1.0'), isFalse);
        work.dismissVersionNotice('n1', 'v2.1.0');
        expect(work.isVersionNoticeDismissed('n1', 'v2.1.0'), isTrue);

        final metrics = await work.fetchNodeMetrics('n1');
        expect(metrics.hostname, 'lab-box');
        expect(work.metricsFor('n1')?.cpu.cores, 4);

        final overview = await work.fetchStorageOverview('n1');
        expect(overview.dbBytes, 1234);
        final scratch = await work.listScratchFiles('n1');
        expect(scratch.single.name, 'a.log');
        final file = await work.readScratchFile('n1', 'a.log');
        expect(file.content, 'hello');
        await work.deleteScratchFile('n1', 'a.log');
        await work.clearAllScratchFiles('n1');

        final clean = await work.cleanWorkspaceCache('n1', 'ws1', categories: ['build']);
        expect(clean.freedBytes, 999);
        await work.deleteProjectWorkspace('ws1', deleteFiles: true);
        expect(requests, contains('DELETE /api/v1/workspaces/ws1?delete_files=1'));

        final prune = await work.pruneNodeStorage('n1', blobs: true, vacuumDb: true);
        expect(prune.vacuumed, isTrue);

        // Save local sessions/events and test compact/review/bulkDelete/clearLocalWorkCache.
        final s1 = WorkSession(id: 's1', nodeId: 'n1', workspacePath: 'ws1', title: 'S1');
        final s2 = WorkSession(id: 's2', nodeId: 'n1', workspacePath: 'ws1', title: 'Pinned', pinned: true);
        await db.saveWorkSession(s1);
        await db.saveWorkSession(s2);
        await db.insertWorkEvent(
          WorkEvent(eventId: 'e1', nodeId: 'n1', sessionId: 's1', seq: 1, tsMs: 1, type: 'turn.started'),
        );
        final controller = await work.openSession('s1');
        expect((await controller.compactContext())['mode'], 'native');
        expect((await controller.startCodeReview(baseBranch: 'main'))['echo'], 'main');
        expect((await work.compactSession('s1'))['mode'], 'native');
        expect((await work.reviewSession('s1', instructions: 'bugs'))['turn_id'], 'rev-1');

        final cleared = await work.clearLocalWorkCache();
        expect(cleared.clearedEvents, 1);
        expect(cleared.clearedSessions, 1);
        expect(await db.listWorkNodes(), hasLength(1));
        expect((await db.listWorkSessions()).map((s) => s.id), ['s2']);

        final bulk = await work.bulkDeleteSessions('n1', ['s2'], hardDelete: true);
        expect(bulk.deletedCount, 1);
        expect(bulk.freedEvents, 7);

        final policyRes = await work.fetchUpdatePolicy('n1');
        expect(policyRes.policy.checkIntervalHours, 24);
        final saved = await work.saveUpdatePolicy(
          'n1',
          policyRes.policy.copyWith(autoApplyEnabled: true, checkIntervalHours: 12),
        );
        expect(saved.policy.autoApplyEnabled, isTrue);
        expect(saved.policy.checkIntervalHours, 12);

        final checked = await work.checkNodeUpdate('n1', force: true);
        expect(checked.lastCheckStatus, 'not_modified');

        return404ForUpgradeCheck = true;
        final fallback = await work.checkNodeUpdate('n1', force: false);
        expect(fallback.availableVersion, '2.1.9');
        expect(requests.any((r) => r.startsWith('GET /api/v1/admin/pack/status?check=1')), isTrue);

        await work.triggerNodeUpgrade('n1', targetVersion: '2.2.0.0');
        expect(work.packStatusFor('n1')?.currentVersion, '2.2.0.0');
        expect(work.versionStatusFor('n1').kind, WorkVersionMismatchKind.upToDate);

        // Broadcast pack.update_available updates cached packStatus and node.
        serverWs!.add(
          jsonEncode({
            'type': 'pack.update_available',
            'session_id': '_node',
            'seq': 10,
            'ts_ms': DateTime.now().millisecondsSinceEpoch,
            'payload': {
              'pack_status': {'current_version': '2.2.0.0', 'available_version': '2.3.0.0', 'update_available': true},
            },
          }),
        );
        await _waitFor(() => work.versionStatusFor('n1').kind == WorkVersionMismatchKind.cloudUpdateAvailable);
        expect(work.packStatusFor('n1')?.availableVersion, '2.3.0.0');
      }, _DirectHttpOverrides());
    });
  });

  group('Pillar 7: unified 7-level effort, coding engines & skills query', () {
    test('WorkReasoningEffort exposes 7 ordered levels, concise labels, descriptions, and Ultra helpers', () {
      expect(WorkReasoningEffort.values, [
        WorkReasoningEffort.low,
        WorkReasoningEffort.medium,
        WorkReasoningEffort.high,
        WorkReasoningEffort.xhigh,
        WorkReasoningEffort.max,
        WorkReasoningEffort.persistent,
        WorkReasoningEffort.ultra,
      ]);
      expect(WorkReasoningEffort.values.map((e) => e.wire).toList(), [
        'low',
        'medium',
        'high',
        'xhigh',
        'max',
        'persistent',
        'ultra',
      ]);
      expect(WorkReasoningEffort.values.map((e) => e.label).toList(), [
        'Low',
        'Medium',
        'High',
        'xHigh',
        'Max',
        'Persistent',
        '✦ Ultra',
      ]);
      for (final effort in WorkReasoningEffort.values) {
        expect(effort.labelZh, effort.label);
        expect(effort.labelEn, effort.label);
        expect(effort.descZh, isNotEmpty);
        expect(effort.descEn, isNotEmpty);
        expect(effort.isUltra, effort == WorkReasoningEffort.ultra);
        expect(
          effort.impliedExecutionTier,
          effort == WorkReasoningEffort.ultra ? WorkExecutionTier.ultra : WorkExecutionTier.standard,
        );
      }
      expect(
        WorkReasoningEffort.effective(WorkReasoningEffort.medium, WorkExecutionTier.ultra),
        WorkReasoningEffort.ultra,
      );
      expect(
        WorkReasoningEffort.effective(WorkReasoningEffort.max, WorkExecutionTier.standard),
        WorkReasoningEffort.max,
      );
    });

    test('WorkReasoningEffort.fromWire handles legacy aliases and defaults to high', () {
      for (final lowAlias in ['none', 'off', 'disabled', 'minimal', 'min', 'low', ' LOW ']) {
        expect(WorkReasoningEffort.fromWire(lowAlias), WorkReasoningEffort.low, reason: lowAlias);
      }
      for (final medAlias in ['medium', 'med', 'middle', 'moddle', 'MODDLE']) {
        expect(WorkReasoningEffort.fromWire(medAlias), WorkReasoningEffort.medium, reason: medAlias);
      }
      expect(WorkReasoningEffort.fromWire('high'), WorkReasoningEffort.high);
      expect(WorkReasoningEffort.fromWire('xhigh'), WorkReasoningEffort.xhigh);
      expect(WorkReasoningEffort.fromWire('x_high'), WorkReasoningEffort.xhigh);
      expect(WorkReasoningEffort.fromWire('max'), WorkReasoningEffort.max);
      expect(WorkReasoningEffort.fromWire('ultra'), WorkReasoningEffort.ultra);
      expect(WorkReasoningEffort.fromWire(null), WorkReasoningEffort.high);
      expect(WorkReasoningEffort.fromWire(''), WorkReasoningEffort.high);
      expect(WorkReasoningEffort.fromWire('unknown-level'), WorkReasoningEffort.high);
    });

    test('defaults to high across WorkNode, WorkSession, and WorkPreferences', () {
      expect(WorkNode(name: 'n', address: '127.0.0.1').defaultReasoningEffort, WorkReasoningEffort.high);
      expect(WorkSession(nodeId: 'n1', workspacePath: 'ws1').reasoningEffort, WorkReasoningEffort.high);
      expect(const WorkPreferences().defaultReasoningEffort, 'high');
      expect(WorkPreferences.fromJson(const {}).defaultReasoningEffort, 'high');
      expect(WorkPreferences.fromJson(const {'defaultReasoningEffort': '   '}).defaultReasoningEffort, 'high');
    });

    test('WorkCodingEngine registry resolves built-in and custom engine IDs', () {
      expect(kWorkBuiltInCodingEngines, [
        WorkCodingEngine.codex,
        WorkCodingEngine.claudeCode,
        WorkCodingEngine.openCode,
      ]);
      expect(WorkCodingEngine.codex.available, isTrue);
      expect(WorkCodingEngine.codex.comingSoon, isFalse);
      expect(WorkCodingEngine.claudeCode.available, isTrue);
      expect(WorkCodingEngine.claudeCode.comingSoon, isFalse);
      expect(WorkCodingEngine.openCode.available, isTrue);
      expect(WorkCodingEngine.openCode.comingSoon, isFalse);

      expect(WorkCodingEngine.resolve(null).id, 'codex-appserver');
      expect(WorkCodingEngine.resolve('').id, 'codex-appserver');
      expect(WorkCodingEngine.resolve('codex-appserver').shortName, 'Codex CLI');
      expect(WorkCodingEngine.resolve('codex-exec').id, 'codex-appserver');
      expect(WorkCodingEngine.resolve('claude-code').shortName, 'Claude Code');
      expect(WorkCodingEngine.resolve('opencode').shortName, 'OpenCode');

      final custom = WorkCodingEngine.resolve('  my-agent  ');
      expect(custom.id, 'my-agent');
      expect(custom.shortName, 'my-agent');
      expect(custom.displayName, 'my-agent');
      expect(custom.available, isTrue);
      expect(custom.comingSoon, isFalse);
    });

    test('WorkNode.defaultEngineId parses aliases and round-trips through JSON and SQLite', () async {
      final tempDir = await Directory.systemTemp.createTemp('mewhub_v22_node');
      final db = await AppDatabase.open(p.join(tempDir.path, 'mewhub.db'));
      addTearDown(() async {
        await db.close();
        await tempDir.delete(recursive: true);
      });

      expect(WorkNode(name: 'n', address: '127.0.0.1').defaultEngineId, 'codex-appserver');
      expect(
        WorkNode.fromJson(const {'name': 'n', 'address': '127.0.0.1', 'default_engine_id': 'claude-code'})
            .defaultEngineId,
        'claude-code',
      );
      expect(
        WorkNode.fromJson(const {'name': 'n', 'address': '127.0.0.1', 'engine_id': 'custom-engine'}).defaultEngineId,
        'custom-engine',
      );

      final node = WorkNode(id: 'n-eng', name: 'Engine Node', address: '127.0.0.1', defaultEngineId: 'claude-code');
      expect(WorkNode.fromJson(node.toJson()).defaultEngineId, 'claude-code');
      expect(node.copyWith(defaultEngineId: 'custom-cli').defaultEngineId, 'custom-cli');

      await db.saveWorkNode(node);
      final loaded = await db.getWorkNode('n-eng');
      expect(loaded, isNotNull);
      expect(loaded!.defaultEngineId, 'claude-code');
      expect(loaded.defaultReasoningEffort, WorkReasoningEffort.high);
    });

    test('syncs Ultra effort/tier in WorkAppState & WorkSessionController and filters listSkills query', () async {
      final tempDir = await Directory.systemTemp.createTemp('mewhub_v22_p7');
      AppPaths.support = tempDir;
      AppPaths.cache = tempDir;
      FlutterSecureStorage.setMockInitialValues({});
      final store = await SettingsStore.load();
      final db = await AppDatabase.open(p.join(tempDir.path, 'mewhub.db'));
      addTearDown(() async {
        await db.close();
        store.dispose();
        await store.flush();
        await tempDir.delete(recursive: true);
      });

      await HttpOverrides.runWithHttpOverrides(() async {
        final requests = <String>[];
        final patches = <Map<String, dynamic>>[];
        final createdSessions = <Map<String, dynamic>>[];
        WebSocket? serverWs;
        final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
        addTearDown(() async {
          await serverWs?.close();
          await server.close(force: true);
        });

        server.listen((req) async {
          final rawUri = '${req.method} ${req.uri.path}${req.uri.hasQuery ? '?${req.uri.query}' : ''}';
          requests.add(rawUri);
          if (req.uri.path == '/api/v1/ws') {
            serverWs = await WebSocketTransformer.upgrade(req);
            serverWs!.listen((raw) {
              if (raw is! String || serverWs?.closeCode != null || serverWs?.readyState != WebSocket.open) return;
              final frame = jsonDecode(raw) as Map<String, dynamic>;
              final id = frame['id'];
              if (id != null && serverWs?.closeCode == null && serverWs?.readyState == WebSocket.open) {
                try {
                  serverWs?.add(jsonEncode({'type': 'rpc.result', 'id': id, 'ok': true, 'result': const {}}));
                } on StateError {
                  // Ignore late RPC acks when the test disposes the client socket.
                }
              }
            });
            return;
          }
          final bodyText = await utf8.decoder.bind(req).join();
          final body = bodyText.isEmpty ? <String, dynamic>{} : jsonDecode(bodyText) as Map<String, dynamic>;
          req.response.headers.contentType = ContentType.json;

          if (req.method == 'GET' && req.uri.path == '/api/v1/skills') {
            req.response.write(jsonEncode({'skills': const []}));
          } else if (req.method == 'GET' && req.uri.path == '/api/v1/node/capabilities') {
            req.response.write(jsonEncode({'node_id': 'n1', 'node_name': 'Node 1', 'protocol_version': 1}));
          } else if (req.method == 'GET' && req.uri.path == '/api/v1/workspaces') {
            req.response.write(jsonEncode({'workspaces': const []}));
          } else if (req.method == 'GET' && req.uri.path == '/api/v1/sessions') {
            req.response.write(jsonEncode({'sessions': const []}));
          } else if (req.method == 'POST' && req.uri.path == '/api/v1/sessions') {
            createdSessions.add(body);
            req.response.write(
              jsonEncode({
                'session_id': 'ses-ultra',
                'node_id': 'n1',
                'workspace_id': body['workspace_id'],
                'reasoning_effort': body['reasoning_effort'],
                'execution_tier': body['execution_tier'],
                'engine_id': body['engine_id'],
              }),
            );
          } else if (req.method == 'PATCH' && req.uri.path.startsWith('/api/v1/sessions/')) {
            patches.add(body);
            req.response.write(
              jsonEncode({
                'session': {'session_id': 'ses-ultra', ...body},
              }),
            );
          } else {
            req.response.statusCode = 404;
            req.response.write(jsonEncode({'error': 'not found'}));
          }
          await req.response.close();
        });

        final keys = await generateDeviceKeys(deviceId: 'dev-p7');
        final secrets = WorkNodeSecrets(
          deviceId: keys.deviceId,
          deviceEd25519PrivB64: keys.ed25519PrivB64,
          deviceEd25519PubB64: keys.ed25519PubB64,
          accessToken: 'tok-p7',
        );
        final node = WorkNode(
          id: 'n1',
          name: 'Node P7',
          address: '127.0.0.1',
          port: server.port,
          useTls: false,
          defaultReasoningEffort: WorkReasoningEffort.ultra,
          defaultExecutionTier: WorkExecutionTier.standard,
          defaultEngineId: 'claude-code',
        );

        final work = WorkAppState(store: store, db: db);
        addTearDown(work.dispose);
        await work.saveNode(node, secrets: secrets);
        expect(work.nodes.single.defaultExecutionTier, WorkExecutionTier.ultra);
        expect((await db.getWorkNode('n1'))!.defaultExecutionTier, WorkExecutionTier.ultra);

        await work.init(autoConnect: false);
        await work.connectNode('n1');
        final transport = work.transportForNode('n1')!;
        await _waitFor(() => transport.isConnected && requests.contains('GET /api/v1/sessions'));

        // listSkills omits empty, _none, and . workspace_id values.
        requests.clear();
        await transport.listSkills();
        await transport.listSkills(workspaceId: '');
        await transport.listSkills(workspaceId: '   ');
        await transport.listSkills(workspaceId: '_none');
        await transport.listSkills(workspaceId: '.');
        await transport.listSkills(workspaceId: 'ws-real');
        final skillRequests = requests.where((r) => r.startsWith('GET /api/v1/skills')).toList();
        expect(skillRequests, [
          'GET /api/v1/skills',
          'GET /api/v1/skills',
          'GET /api/v1/skills',
          'GET /api/v1/skills',
          'GET /api/v1/skills',
          'GET /api/v1/skills?workspace_id=ws-real',
        ]);

        // createSession propagates Ultra executionTier and node defaultEngineId.
        final ctrl = await work.createSession(nodeId: 'n1', workspacePath: 'ws-real');
        expect(createdSessions.single['reasoning_effort'], 'ultra');
        expect(createdSessions.single['execution_tier'], 'ultra');
        expect(createdSessions.single['engine_id'], 'claude-code');
        expect(ctrl.activeReasoningEffort, 'ultra');

        // Switching reasoning effort to max disables ultra tier locally and on server.
        await ctrl.updateReasoningEffort(WorkReasoningEffort.max);
        await _waitFor(() => patches.length == 1);
        expect(ctrl.session.reasoningEffort, WorkReasoningEffort.max);
        expect(ctrl.session.executionTier, WorkExecutionTier.standard);
        expect(ctrl.activeReasoningEffort, 'max');
        expect(patches.last['reasoning_effort'], 'max');
        expect(patches.last['execution_tier'], 'standard');

        // Switching execution tier to ultra syncs reasoningEffort to ultra.
        await ctrl.updateExecutionTier(WorkExecutionTier.ultra);
        await _waitFor(() => patches.length == 2);
        expect(ctrl.session.executionTier, WorkExecutionTier.ultra);
        expect(ctrl.session.reasoningEffort, WorkReasoningEffort.ultra);
        expect(ctrl.activeReasoningEffort, 'ultra');
        expect(patches.last['execution_tier'], 'ultra');
        expect(patches.last['reasoning_effort'], 'ultra');

        // Switching execution tier back to standard resets ultra reasoningEffort to high.
        await ctrl.updateExecutionTier(WorkExecutionTier.standard);
        await _waitFor(() => patches.length == 3);
        expect(ctrl.session.executionTier, WorkExecutionTier.standard);
        expect(ctrl.session.reasoningEffort, WorkReasoningEffort.high);
        expect(ctrl.activeReasoningEffort, 'high');
        expect(patches.last['execution_tier'], 'standard');
        expect(patches.last['reasoning_effort'], 'high');

        // Incoming turn.started event clears local override and updates activeReasoningEffort.
        await ctrl.applyIncomingEvent(
          const WorkEvent(
            eventId: 'ev-turn-xhigh',
            nodeId: 'n1',
            sessionId: 'ses-ultra',
            seq: 1,
            tsMs: 1000,
            type: 'turn.started',
            payload: {'reasoning_effort': 'xhigh'},
          ),
        );
        expect(ctrl.activeReasoningEffort, 'xhigh');
      }, _DirectHttpOverrides());
    });
  });

  group('Workspace editing, archiveSession, and hardDeleteSession', () {
    late Directory tempDir;
    late SettingsStore store;
    late AppDatabase db;

    setUp(() async {
      tempDir = await Directory.systemTemp.createTemp('mewhub_ws_core');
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

    test(
      'updateWorkspace and updateProjectWorkspace sync workspace cache, filter, sessions, and controllers',
      () async {
        await HttpOverrides.runWithHttpOverrides(() async {
          final patchRequests = <Map<String, dynamic>>[];
          final patchPaths = <String>[];
          WebSocket? serverWs;
          final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
          addTearDown(() async {
            await serverWs?.close();
            await server.close(force: true);
          });

          server.listen((req) async {
            if (req.uri.path == '/api/v1/ws') {
              serverWs = await WebSocketTransformer.upgrade(req);
              return;
            }
            final bodyText = await utf8.decoder.bind(req).join();
            final body = bodyText.isEmpty ? <String, dynamic>{} : jsonDecode(bodyText) as Map<String, dynamic>;
            req.response.headers.contentType = ContentType.json;

            if (req.method == 'GET' && req.uri.path == '/api/v1/node/capabilities') {
              req.response.write(jsonEncode({'node_id': 'n1', 'node_name': 'Node 1', 'protocol_version': 1}));
            } else if (req.method == 'GET' && req.uri.path == '/api/v1/workspaces') {
              req.response.write(
                jsonEncode({
                  'workspaces': [
                    {'id': 'ws1', 'name': 'Old Name', 'path': '/srv/old', 'is_git_repo': true, 'git_branch': 'main'},
                    {'id': 'ws2', 'name': 'Other', 'path': '/srv/other'},
                  ],
                }),
              );
            } else if (req.method == 'GET' && req.uri.path == '/api/v1/sessions') {
              req.response.write(
                jsonEncode({
                  'sessions': [
                    {
                      'session_id': 's-path',
                      'node_id': 'n1',
                      'workspace_path': '/srv/old',
                      'workspace_name': 'Old Name',
                      'title': 'By path',
                    },
                    {
                      'session_id': 's-id',
                      'node_id': 'n1',
                      'workspace_id': 'ws1',
                      'workspace_name': 'Old Name',
                      'title': 'By id',
                    },
                    {
                      'session_id': 's-other',
                      'node_id': 'n1',
                      'workspace_path': '/srv/other',
                      'workspace_name': 'Other',
                      'title': 'Unrelated',
                    },
                  ],
                }),
              );
            } else if (req.method == 'GET' && req.uri.path == '/api/v1/skills') {
              req.response.write(jsonEncode({'skills': const []}));
            } else if (req.method == 'PATCH' && req.uri.path.startsWith('/api/v1/workspaces/')) {
              patchPaths.add(req.uri.path);
              patchRequests.add(body);
              req.response.write(
                jsonEncode({
                  'workspace': {
                    'id': 'ws1',
                    'name': body['name'] ?? 'Old Name',
                    'path': body['path'] ?? '/srv/old',
                    'is_git_repo': true,
                    'git_branch': 'develop',
                  },
                }),
              );
            } else {
              req.response.statusCode = 404;
              req.response.write(jsonEncode({'error': 'not found'}));
            }
            await req.response.close();
          });

          final keys = await generateDeviceKeys(deviceId: 'dev-ws');
          final secrets = WorkNodeSecrets(
            deviceId: keys.deviceId,
            deviceEd25519PrivB64: keys.ed25519PrivB64,
            deviceEd25519PubB64: keys.ed25519PubB64,
            accessToken: 'tok-ws',
          );
          final node = WorkNode(id: 'n1', name: 'WS Node', address: '127.0.0.1', port: server.port, useTls: false);

          final work = WorkAppState(store: store, db: db);
          addTearDown(work.dispose);
          await work.saveNode(node, secrets: secrets);

          final sByPath = WorkSession(
            id: 's-path',
            nodeId: 'n1',
            workspacePath: '/srv/old',
            workspaceName: 'Old Name',
            title: 'By path',
          );
          final sById = WorkSession(
            id: 's-id',
            nodeId: 'n1',
            workspacePath: 'ws1',
            workspaceName: 'Old Name',
            title: 'By id',
          );
          final sOther = WorkSession(
            id: 's-other',
            nodeId: 'n1',
            workspacePath: '/srv/other',
            workspaceName: 'Other',
            title: 'Unrelated',
          );
          await db.saveWorkSession(sByPath);
          await db.saveWorkSession(sById);
          await db.saveWorkSession(sOther);

          await work.init(autoConnect: false);
          await work.connectNode('n1');
          await _waitFor(() => work.activeWorkspaces.length == 2 && work.sessions.length == 3);

          final dbOnly = WorkSession(
            id: 's-db-only',
            nodeId: 'n1',
            workspacePath: '/srv/old',
            workspaceName: 'Old Name',
            title: 'DB only',
          );
          await db.saveWorkSession(dbOnly);

          final pathController = await work.openSession('s-path');
          work.setWorkspaceFilter('/srv/old');
          var notifications = 0;
          work.addListener(() => notifications++);

          // Direct transport call trims non-null fields and omits empty/false optional fields.
          final transport = work.transportForNode('n1')!;
          final direct = await transport.updateWorkspace(
            'ws1',
            name: '  Trimmed  ',
            path: '   ',
            defaultEngine: '  codex-appserver  ',
            defaultModel: '',
            approvalPolicy: '  on-request  ',
          );
          expect(direct.name, 'Trimmed');
          expect(direct.gitBranch, 'develop');
          expect(patchPaths.last, '/api/v1/workspaces/ws1');
          expect(patchRequests.last, {
            'name': 'Trimmed',
            'default_engine': 'codex-appserver',
            'approval_policy': 'on-request',
          });

          // AppState call updates workspace cache, filter, in-memory/DB sessions, and active controller.
          final updated = await work.updateProjectWorkspace(
            'ws1',
            name: '  New Name  ',
            path: '  /srv/new  ',
            createIfMissing: true,
            defaultEngine: 'claude-code',
            defaultModel: 'claude-sonnet-4',
            approvalPolicy: 'never',
          );
          expect(patchRequests.last, {
            'name': 'New Name',
            'path': '/srv/new',
            'create_if_missing': true,
            'default_engine': 'claude-code',
            'default_model': 'claude-sonnet-4',
            'approval_policy': 'never',
          });
          expect(updated.name, 'New Name');
          expect(updated.path, '/srv/new');
          expect(work.activeWorkspaces.firstWhere((w) => w.id == 'ws1').name, 'New Name');
          expect(work.activeWorkspaces.firstWhere((w) => w.id == 'ws1').path, '/srv/new');
          expect(work.selectedWorkspaceFilter, 'ws1');
          expect(notifications, greaterThan(0));

          // Controller and in-memory sessions stay synchronized.
          expect(pathController.session.workspaceName, 'New Name');
          expect(pathController.session.workspacePath, '/srv/new');
          final memByPath = work.sessions.firstWhere((s) => s.id == 's-path');
          expect(memByPath.workspaceName, 'New Name');
          expect(memByPath.workspacePath, '/srv/new');
          final memById = work.sessions.firstWhere((s) => s.id == 's-id');
          expect(memById.workspaceName, 'New Name');
          expect(memById.workspacePath, 'ws1');
          final memOther = work.sessions.firstWhere((s) => s.id == 's-other');
          expect(memOther.workspaceName, 'Other');
          expect(memOther.workspacePath, '/srv/other');

          // SQLite rows (including DB-only session) are updated too.
          expect((await db.getWorkSession('s-path'))?.workspacePath, '/srv/new');
          expect((await db.getWorkSession('s-path'))?.workspaceName, 'New Name');
          expect((await db.getWorkSession('s-id'))?.workspacePath, 'ws1');
          expect((await db.getWorkSession('s-id'))?.workspaceName, 'New Name');
          expect((await db.getWorkSession('s-db-only'))?.workspacePath, '/srv/new');
          expect((await db.getWorkSession('s-db-only'))?.workspaceName, 'New Name');
          expect((await db.getWorkSession('s-other'))?.workspaceName, 'Other');
        }, _DirectHttpOverrides());
      },
    );

    test('archiveSession and hardDeleteSession handle online, 404/405 fallback, 500 error, and offline', () async {
      await HttpOverrides.runWithHttpOverrides(() async {
        final requests = <String>[];
        final bulkBodies = <Map<String, dynamic>>[];
        var bulkDeleteStatus = 200;
        WebSocket? serverWs;
        final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
        addTearDown(() async {
          await serverWs?.close();
          await server.close(force: true);
        });

        server.listen((req) async {
          requests.add('${req.method} ${req.uri.path}');
          if (req.uri.path == '/api/v1/ws') {
            serverWs = await WebSocketTransformer.upgrade(req);
            return;
          }
          final bodyText = await utf8.decoder.bind(req).join();
          final body = bodyText.isEmpty ? <String, dynamic>{} : jsonDecode(bodyText) as Map<String, dynamic>;
          req.response.headers.contentType = ContentType.json;

          if (req.method == 'GET' && req.uri.path == '/api/v1/node/capabilities') {
            req.response.write(jsonEncode({'node_id': 'n1', 'node_name': 'Node 1', 'protocol_version': 1}));
          } else if (req.method == 'GET' && req.uri.path == '/api/v1/workspaces') {
            req.response.write(jsonEncode({'workspaces': const []}));
          } else if (req.method == 'GET' && req.uri.path == '/api/v1/sessions') {
            req.response.write(
              jsonEncode({
                'sessions': [
                  for (final id in ['s-arch', 's-hard', 's-404', 's-405', 's-500', 's-off'])
                    {'session_id': id, 'node_id': 'n1', 'workspace_id': 'ws1', 'title': id},
                ],
              }),
            );
          } else if (req.method == 'GET' && req.uri.path == '/api/v1/skills') {
            req.response.write(jsonEncode({'skills': const []}));
          } else if (req.method == 'DELETE' && req.uri.path.startsWith('/api/v1/sessions/')) {
            req.response.write(jsonEncode({'archived': true}));
          } else if (req.method == 'POST' && req.uri.path == '/api/v1/sessions/bulk-delete') {
            bulkBodies.add(body);
            req.response.statusCode = bulkDeleteStatus;
            if (bulkDeleteStatus >= 400) {
              req.response.write(jsonEncode({'error': 'status $bulkDeleteStatus'}));
            } else {
              req.response.write(
                jsonEncode({'deleted_count': (body['session_ids'] as List).length, 'freed_events': 3}),
              );
            }
          } else {
            req.response.statusCode = 404;
            req.response.write(jsonEncode({'error': 'not found'}));
          }
          await req.response.close();
        });

        final keys = await generateDeviceKeys(deviceId: 'dev-del');
        final secrets = WorkNodeSecrets(
          deviceId: keys.deviceId,
          deviceEd25519PrivB64: keys.ed25519PrivB64,
          deviceEd25519PubB64: keys.ed25519PubB64,
          accessToken: 'tok-del',
        );
        final node = WorkNode(id: 'n1', name: 'Del Node', address: '127.0.0.1', port: server.port, useTls: false);

        final work = WorkAppState(store: store, db: db);
        addTearDown(work.dispose);
        await work.saveNode(node, secrets: secrets);

        for (final id in ['s-arch', 's-hard', 's-404', 's-405', 's-500', 's-off']) {
          await db.saveWorkSession(WorkSession(id: id, nodeId: 'n1', workspacePath: 'ws1', title: id));
        }

        await work.init(autoConnect: false);
        await work.connectNode('n1');
        await _waitFor(
          () => work.transportForNode('n1')?.isConnected == true && requests.contains('GET /api/v1/sessions'),
        );
        await work.syncRemoteSessions('n1', hydrateHistory: false);
        expect(work.sessions.length, 6);

        // archiveSession calls DELETE and removes locally without calling bulk-delete.
        await work.openSession('s-arch');
        expect(work.controllerForSession('s-arch'), isNotNull);
        await work.archiveSession('s-arch');
        expect(requests, contains('DELETE /api/v1/sessions/s-arch'));
        expect(bulkBodies, isEmpty);
        expect(work.sessions.any((s) => s.id == 's-arch'), isFalse);
        expect(work.controllerForSession('s-arch'), isNull);
        expect(await db.getWorkSession('s-arch'), isNull);

        // hardDeleteSession calls bulk-delete with hard_delete: true and removes locally.
        await work.openSession('s-hard');
        await work.hardDeleteSession('s-hard');
        expect(bulkBodies.last, {
          'session_ids': ['s-hard'],
          'hard_delete': true,
        });
        expect(work.sessions.any((s) => s.id == 's-hard'), isFalse);
        expect(work.controllerForSession('s-hard'), isNull);
        expect(await db.getWorkSession('s-hard'), isNull);

        // Legacy 404 fallback calls deleteSession (DELETE /api/v1/sessions/s-404) and removes locally.
        bulkDeleteStatus = 404;
        await work.hardDeleteSession('s-404');
        await _waitFor(() => requests.contains('DELETE /api/v1/sessions/s-404'));
        expect(work.sessions.any((s) => s.id == 's-404'), isFalse);
        expect(await db.getWorkSession('s-404'), isNull);

        // Legacy 405 fallback also falls back to deleteSession.
        bulkDeleteStatus = 405;
        await work.hardDeleteSession('s-405');
        await _waitFor(() => requests.contains('DELETE /api/v1/sessions/s-405'));
        expect(work.sessions.any((s) => s.id == 's-405'), isFalse);
        expect(await db.getWorkSession('s-405'), isNull);

        // Non-404/405 error rethrows without removing local session.
        bulkDeleteStatus = 500;
        await expectLater(work.hardDeleteSession('s-500'), throwsA(isA<ApiException>()));
        expect(work.sessions.any((s) => s.id == 's-500'), isTrue);
        expect(await db.getWorkSession('s-500'), isNotNull);

        // Offline fallback removes session cleanly without sending bulk-delete.
        final prevBulkCount = bulkBodies.length;
        await work.disconnectNode('n1');
        await work.hardDeleteSession('s-off');
        expect(bulkBodies.length, prevBulkCount);
        expect(work.sessions.any((s) => s.id == 's-off'), isFalse);
        expect(await db.getWorkSession('s-off'), isNull);
      }, _DirectHttpOverrides());
    });

    test('parses sync dedup models, legacy empty status, and dispatches resolveSyncConflict merge', () async {
      final ws = WorkWorkspaceInfo.fromJson(const {
        'id': 'ws-1',
        'name': 'Demo',
        'path': '/srv/demo',
        'default_engine': 'codex-appserver',
        'default_model': 'p1/gpt-5',
        'approval_policy': 'sandbox_auto',
      });
      expect(ws.defaultEngine, 'codex-appserver');
      expect(ws.defaultModel, 'p1/gpt-5');
      expect(ws.approvalPolicy, 'sandbox_auto');

      final conflict = WorkSyncConflict.fromJson(const {
        'entity_id': 'provider:p-a',
        'kind': 'provider',
        'existing_mask': 'sk-A***',
        'incoming_mask': 'sk-C***',
        'existing_device': 'phone-a',
        'incoming_device': 'phone-b',
        'detected_at': 1234,
        'shared_key_count': 1,
        'existing_key_count': 3,
        'incoming_key_count': 3,
        'new_key_count': 2,
      });
      expect(conflict.sharedKeyCount, 1);
      expect(conflict.existingKeyCount, 3);
      expect(conflict.incomingKeyCount, 3);
      expect(conflict.newKeyCount, 2);

      const emptyReport = WorkSyncMergeReport();
      expect(emptyReport.hasData, isFalse);

      final legacyStatus = WorkVaultSyncStatus.fromJson(const {});
      expect(legacyStatus.providers, isEmpty);
      expect(legacyStatus.totalKeyCount, 0);
      expect(legacyStatus.deviceCount, 0);
      expect(legacyStatus.conflicts, isEmpty);

      await HttpOverrides.runWithHttpOverrides(() async {
        final resolveCalls = <Map<String, dynamic>>[];
        var syncStatusCalls = 0;
        var returnLegacyStatus = false;
        WebSocket? serverWs;
        final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
        addTearDown(() async {
          await serverWs?.close();
          await server.close(force: true);
        });

        server.listen((req) async {
          if (req.uri.path == '/api/v1/ws') {
            serverWs = await WebSocketTransformer.upgrade(req);
            return;
          }
          final bodyText = await utf8.decoder.bind(req).join();
          final body = bodyText.isEmpty ? <String, dynamic>{} : jsonDecode(bodyText) as Map<String, dynamic>;
          req.response.headers.contentType = ContentType.json;

          if (req.method == 'GET' && req.uri.path == '/api/v1/node/capabilities') {
            req.response.write(jsonEncode({'node_id': 'n-sync', 'node_name': 'Sync Node', 'protocol_version': 1}));
          } else if (req.method == 'GET' && req.uri.path == '/api/v1/workspaces') {
            req.response.write(jsonEncode({'workspaces': const []}));
          } else if (req.method == 'GET' && req.uri.path == '/api/v1/skills') {
            req.response.write(jsonEncode({'skills': const []}));
          } else if (req.method == 'GET' && req.uri.path == '/api/v1/sessions') {
            req.response.write(jsonEncode({'sessions': const []}));
          } else if (req.method == 'GET' && req.uri.path == '/api/v1/sync/status') {
            syncStatusCalls++;
            if (returnLegacyStatus) {
              req.response.write(
                jsonEncode({
                  'summary': const {'mode': 'machine_sealed', 'revision': 2},
                }),
              );
            } else {
              req.response.write(
                jsonEncode({
                  'summary': {
                    'mode': 'machine_sealed',
                    'locked': false,
                    'revision': 5,
                    'provider_count': 1,
                    'total_key_count': 3,
                    'device_count': 2,
                    'conflict_count': 0,
                    'updated_at': 1700000000000,
                  },
                  'providers': [
                    {
                      'id': 'p-a',
                      'alias_ids': ['p-b'],
                      'name': 'Pool',
                      'kind': 'openai',
                      'base_url': 'https://api.openai.com/v1',
                      'key_count': 3,
                      'masked_keys': ['sk-A***', 'sk-B***', 'sk-C***'],
                      'key_fingerprints': [
                        workKeyFingerprint('sk-A'),
                        workKeyFingerprint('sk-B'),
                        workKeyFingerprint('sk-C'),
                      ],
                      'source_devices': ['phone-a', 'phone-b'],
                      'model_count': 2,
                    },
                  ],
                  'conflicts': const [],
                }),
              );
            }
          } else if (req.method == 'POST' && req.uri.path == '/api/v1/sync/conflicts/resolve') {
            resolveCalls.add(body);
            req.response.write(jsonEncode({'ok': true}));
          } else {
            req.response.statusCode = 404;
            req.response.write(jsonEncode({'error': 'not found'}));
          }
          await req.response.close();
        });

        final localProvider = ProviderConfig(
          id: 'p-b',
          kind: ProviderKind.openai,
          name: 'Pool',
          apiKey: 'sk-C, sk-D, sk-E',
          baseUrl: 'https://api.openai.com/v1',
        );
        store.update(
          (s) => s.copyWith(
            providers: [localProvider],
            work: const WorkPreferences(
              syncedProvidersByNode: {
                'n-sync': ['p-b'],
              },
            ),
          ),
        );

        final keys = await generateDeviceKeys(deviceId: 'dev-sync-v22');
        final secrets = WorkNodeSecrets(
          deviceId: keys.deviceId,
          deviceEd25519PrivB64: keys.ed25519PrivB64,
          deviceEd25519PubB64: keys.ed25519PubB64,
          accessToken: 'tok-sync',
        );
        final node = WorkNode(id: 'n-sync', name: 'Sync Node', address: '127.0.0.1', port: server.port, useTls: false);
        final work = WorkAppState(store: store, db: db);
        addTearDown(work.dispose);
        await work.saveNode(node, secrets: secrets);
        await work.init(autoConnect: false);
        await work.connectNode('n-sync');
        await _waitFor(() => work.syncStatusFor('n-sync') != null);

        final status = work.syncStatusFor('n-sync')!;
        expect(status.totalKeyCount, 3);
        expect(status.deviceCount, 2);
        expect(status.providers.single.aliasIds, ['p-b']);

        final overlap = work.cloudKeyOverlapFor('n-sync')!;
        expect(overlap.duplicateOnCloudKeys, 1);
        expect(overlap.newKeysToAdd, 2);
        expect(overlap.otherDeviceOnlyKeys, 2);
        expect(overlap.projectedTotalKeys, 5);

        final beforeCalls = syncStatusCalls;
        await work.resolveSyncConflict('n-sync', 'provider:p-a', 'merge');
        expect(resolveCalls.single, {'entity_id': 'provider:p-a', 'resolution': 'merge'});
        expect(syncStatusCalls, greaterThan(beforeCalls));

        returnLegacyStatus = true;
        final legacyFetched = await work.fetchSyncStatus('n-sync');
        expect(legacyFetched, isNotNull);
        expect(legacyFetched!.providers, isEmpty);
        expect(legacyFetched.totalKeyCount, 0);
      }, _DirectHttpOverrides());
    });
  });

  group('v2.2.1: version formatting, update progress lifecycle, and unlimited budget defaults', () {
    test('formatCleanWorkVersion normalizes leading v and strips trailing .0 on 4-part versions only', () {
      expect(formatCleanWorkVersion(''), '');
      expect(formatCleanWorkVersion('   '), '');
      expect(formatCleanWorkVersion('2.2.0.0'), 'v2.2.0');
      expect(formatCleanWorkVersion('v2.2.0.0'), 'v2.2.0');
      expect(formatCleanWorkVersion('V2.2.0.0'), 'v2.2.0');
      expect(formatCleanWorkVersion('vv2.2.0.0'), 'v2.2.0');
      expect(formatCleanWorkVersion('2.2.1'), 'v2.2.1');
      expect(formatCleanWorkVersion('v2.2.1'), 'v2.2.1');
      expect(formatCleanWorkVersion('2.2.0'), 'v2.2.0');
      expect(formatCleanWorkVersion('2.2.0.1'), 'v2.2.0.1');
      expect(formatCleanWorkVersion('2.2.0-beta.1'), 'v2.2.0-beta.1');
    });

    test('WorkUpdateProgress classifies isSuccess, isFailure, and isTerminal accurately', () {
      for (final stage in ['updated', 'completed', 'confirmed']) {
        final p = WorkUpdateProgress(stage: stage, progress: 1.0);
        expect(p.isSuccess, isTrue, reason: stage);
        expect(p.isFailure, isFalse, reason: stage);
        expect(p.isTerminal, isTrue, reason: stage);
      }
      for (final stage in ['failed', 'error']) {
        final p = WorkUpdateProgress(stage: stage, progress: 1.0, error: 'boom');
        expect(p.isSuccess, isFalse, reason: stage);
        expect(p.isFailure, isTrue, reason: stage);
        expect(p.isTerminal, isTrue, reason: stage);
      }
      for (final stage in ['rolled_back', 'idle']) {
        final p = WorkUpdateProgress(stage: stage);
        expect(p.isSuccess, isFalse, reason: stage);
        expect(p.isFailure, isFalse, reason: stage);
        expect(p.isTerminal, isTrue, reason: stage);
      }
      for (final stage in ['checking', 'downloading', 'verifying', 'switching', 'restarting']) {
        final p = WorkUpdateProgress(stage: stage, progress: 0.5);
        expect(p.isSuccess, isFalse, reason: stage);
        expect(p.isFailure, isFalse, reason: stage);
        expect(p.isTerminal, isFalse, reason: stage);
      }
    });

    test('WorkNode defaults budgetTurnUsd and budgetDailyUsd to 0.0 (unlimited)', () {
      final created = WorkNode(name: 'Default Node', address: '127.0.0.1');
      expect(created.budgetTurnUsd, 0.0);
      expect(created.budgetDailyUsd, 0.0);

      final parsed = WorkNode.fromJson(const {'name': 'Parsed Node', 'address': '127.0.0.1'});
      expect(parsed.budgetTurnUsd, 0.0);
      expect(parsed.budgetDailyUsd, 0.0);

      final explicit = WorkNode.fromJson(const {
        'name': 'Custom Budget',
        'address': '127.0.0.1',
        'budget_turn_usd': 3.5,
        'budget_daily_usd': 40.0,
      });
      expect(explicit.budgetTurnUsd, 3.5);
      expect(explicit.budgetDailyUsd, 40.0);
    });

    test('dismissUpdateProgress clears banner immediately and completed broadcast auto-dismisses', () async {
      final tempDir = await Directory.systemTemp.createTemp('mewhub_v221_upd');
      AppPaths.support = tempDir;
      AppPaths.cache = tempDir;
      FlutterSecureStorage.setMockInitialValues({});
      final store = await SettingsStore.load();
      final db = await AppDatabase.open(p.join(tempDir.path, 'mewhub.db'));
      addTearDown(() async {
        await db.close();
        store.dispose();
        await store.flush();
        await tempDir.delete(recursive: true);
      });

      await HttpOverrides.runWithHttpOverrides(() async {
        WebSocket? serverWs;
        final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
        addTearDown(() async {
          await serverWs?.close();
          await server.close(force: true);
        });

        server.listen((req) async {
          if (req.uri.path == '/api/v1/ws') {
            serverWs = await WebSocketTransformer.upgrade(req);
            return;
          }
          req.response.headers.contentType = ContentType.json;
          switch ('${req.method} ${req.uri.path}') {
            case 'GET /api/v1/node/capabilities':
              req.response.write(
                jsonEncode({
                  'node_id': 'n-upd',
                  'node_name': 'Upd Node',
                  'pack_version': '2.2.1',
                  'protocol_version': 1,
                  'workspaces': const [],
                }),
              );
            case 'GET /api/v1/workspaces':
              req.response.write(jsonEncode({'workspaces': const []}));
            case 'GET /api/v1/skills':
              req.response.write(jsonEncode({'skills': const []}));
            case 'GET /api/v1/sessions':
              req.response.write(jsonEncode({'sessions': const []}));
            case 'POST /api/v1/admin/upgrade/check':
              req.response.write(
                jsonEncode({'current_version': '2.0.1', 'available_version': '2.2.1', 'update_available': true}),
              );
            default:
              req.response.statusCode = 404;
              req.response.write(jsonEncode({'error': 'not found'}));
          }
          await req.response.close();
        });

        final keys = await generateDeviceKeys(deviceId: 'dev-upd-v221');
        final secrets = WorkNodeSecrets(
          deviceId: keys.deviceId,
          deviceEd25519PrivB64: keys.ed25519PrivB64,
          deviceEd25519PubB64: keys.ed25519PubB64,
          accessToken: 'tok-upd',
        );
        final work = WorkAppState(store: store, db: db);
        addTearDown(work.dispose);
        await work.saveNode(
          WorkNode(id: 'n-upd', name: 'Upd Node', address: '127.0.0.1', port: server.port, useTls: false),
          secrets: secrets,
        );
        await work.init(autoConnect: false);
        await work.connectNode('n-upd');
        await _waitFor(() => serverWs != null);

        // refreshNodeVersionStatus reconciles live binary version over stale updater-state.json.
        final reconciled = await work.refreshNodeVersionStatus('n-upd');
        expect(reconciled.currentVersion, '2.2.1');
        expect(reconciled.updateAvailable, isFalse);
        expect(work.nodes.single.packVersion, '2.2.1');

        // Manual dismiss removes an active progress banner immediately.
        serverWs!.add(
          jsonEncode({
            'type': 'pack.update_progress',
            'session_id': '_node',
            'seq': 1,
            'ts_ms': DateTime.now().millisecondsSinceEpoch,
            'payload': {'stage': 'downloading', 'progress': 0.4, 'version': '2.2.1'},
          }),
        );
        await _waitFor(() => work.updateProgressFor('n-upd')?.stage == 'downloading');
        work.dismissUpdateProgress('n-upd');
        expect(work.updateProgressFor('n-upd'), isNull);

        // Completed broadcast shows briefly then auto-dismisses so banners never get stuck.
        serverWs!.add(
          jsonEncode({
            'type': 'pack.update_progress',
            'session_id': '_node',
            'seq': 2,
            'ts_ms': DateTime.now().millisecondsSinceEpoch,
            'payload': {'stage': 'completed', 'progress': 1.0, 'version': '2.2.1'},
          }),
        );
        await _waitFor(() => work.updateProgressFor('n-upd')?.stage == 'completed');
        await _waitFor(() => work.updateProgressFor('n-upd') == null, timeout: const Duration(seconds: 5));
        expect(work.updateProgressFor('n-upd'), isNull);
      }, _DirectHttpOverrides());
    });
  });
}
