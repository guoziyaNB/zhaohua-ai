import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:flutter/widgets.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:mewhub/core/net.dart';
import 'package:mewhub/core/paths.dart';
import 'package:mewhub/core/release_update.dart';
import 'package:mewhub/data/database.dart';
import 'package:mewhub/data/proxy_config.dart';
import 'package:mewhub/state/app_state.dart';
import 'package:mewhub/state/settings_store.dart';
import 'package:sqflite_common_ffi/sqflite_ffi.dart';

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();

  test('default distribution does not check upstream even on forced refresh', () async {
    final controller = ReleaseUpdateController(versionLoader: () async => '1.0.0');
    addTearDown(controller.dispose);
    await controller.init();
    expect(controller.hasReleaseFeed, isFalse);
    expect(await controller.refresh(force: true), isNull);
    expect(controller.lastStatus, isNull);
  });

  setUpAll(() {
    sqfliteFfiInit();
    databaseFactory = databaseFactoryFfi;
  });

  group('isValidAppReleaseTag', () {
    test('accepts strict SemVer app release tags', () {
      expect(isValidAppReleaseTag('v2.0.1'), isTrue);
      expect(isValidAppReleaseTag('V2.0.1'), isTrue);
      expect(isValidAppReleaseTag('2.0.1'), isTrue);
      expect(isValidAppReleaseTag('v2.0.1-beta.1'), isTrue);
      expect(isValidAppReleaseTag('2.0.1+20001'), isTrue);
      expect(isValidAppReleaseTag('v2.0.1-rc.1+build.42'), isTrue);
    });

    test('rejects work-v* and malformed tags', () {
      expect(isValidAppReleaseTag('work-v2.0.1'), isFalse);
      expect(isValidAppReleaseTag('work-v0.1.0'), isFalse);
      expect(isValidAppReleaseTag(''), isFalse);
      expect(isValidAppReleaseTag('v2.0'), isFalse);
      expect(isValidAppReleaseTag('release-2.0.1'), isFalse);
      expect(isValidAppReleaseTag('v2.0.1-'), isFalse);
      expect(isValidAppReleaseTag('v2.0.1-beta..1'), isFalse);
      expect(isValidAppReleaseTag('v2.0.1.4'), isFalse);
      expect(isValidAppReleaseTag('latest'), isFalse);
    });
  });

  group('compareReleaseVersions', () {
    test('compares major, minor, patch and v prefix', () {
      expect(compareReleaseVersions('v2.0.1', '2.0.0'), greaterThan(0));
      expect(compareReleaseVersions('2.1.0', '2.0.9'), greaterThan(0));
      expect(compareReleaseVersions('3.0.0', '2.9.9'), greaterThan(0));
      expect(compareReleaseVersions('v2.0.1', '2.0.1'), 0);
      expect(compareReleaseVersions('V2.0.1', 'v2.0.1'), 0);
      expect(compareReleaseVersions('1.9.9', '2.0.0'), lessThan(0));
    });

    test('applies SemVer prerelease precedence and ignores build metadata', () {
      expect(compareReleaseVersions('2.0.0', '2.0.0-beta.1'), greaterThan(0));
      expect(compareReleaseVersions('2.0.0-beta.1', '2.0.0'), lessThan(0));
      expect(compareReleaseVersions('2.0.0-beta.10', '2.0.0-beta.2'), greaterThan(0));
      expect(compareReleaseVersions('2.0.0-alpha', '2.0.0-alpha.1'), lessThan(0));
      expect(compareReleaseVersions('2.0.0-1', '2.0.0-alpha'), lessThan(0));
      expect(compareReleaseVersions('2.0.0-rc.1', '2.0.0-beta.99'), greaterThan(0));
      expect(compareReleaseVersions('2.0.0+100', '2.0.0+200'), 0);
      expect(compareReleaseVersions('2.0.0-beta.1+build.1', '2.0.0-beta.1+build.2'), 0);
      expect(compareReleaseVersions('v2.0.1', '2.0.0+20000'), greaterThan(0));
    });
  });

  group('ReleaseUpdate', () {
    test('formats displayVersion consistently', () {
      final url = Uri.parse('https://github.com/mizaawa/mewhub/releases/tag/v2.0.1');
      expect(ReleaseUpdate(version: 'v2.0.1', notes: '', url: url).displayVersion, 'v2.0.1');
      expect(ReleaseUpdate(version: 'V2.0.1', notes: '', url: url).displayVersion, 'v2.0.1');
      expect(ReleaseUpdate(version: '2.0.1', notes: '', url: url).displayVersion, 'v2.0.1');
    });

    test('extracts concise summaryLine skipping headers, tables, download sections, and HTML', () {
      final url = Uri.parse('https://github.com/mizaawa/mewhub/releases/tag/v2.0.1');
      final update = ReleaseUpdate(
        version: 'v2.0.1',
        notes: '''
<!-- release comment -->
## MewHub 2.0.1

## Downloads
- Android APK

### Assets
| File | SHA256 |
| --- | --- |
| mewhub.apk | abcdef |

<h2>Highlights</h2>
- Fixed **sidebar** `update`   prompt
- Added proxy fallback
''',
        url: url,
      );
      expect(update.summaryLine, 'Fixed sidebar update prompt');

      final bulletStyles = ReleaseUpdate(version: 'v2.0.1', notes: '\n\n• **Faster** startup\n', url: url);
      expect(bulletStyles.summaryLine, 'Faster startup');

      final starBullet = ReleaseUpdate(version: 'v2.0.1', notes: ' * Added `ETag` caching', url: url);
      expect(starBullet.summaryLine, 'Added ETag caching');

      final emptyNotes = ReleaseUpdate(
        version: 'v2.0.1',
        notes: '## MewHub 2.0.1\n\n| File | SHA |\n| --- | --- |\n| a.apk | 123 |\n<br/>',
        url: url,
      );
      expect(emptyNotes.summaryLine, isEmpty);
    });

    test('supports JSON roundtrip, equality, and validates url/tag', () {
      final original = ReleaseUpdate(
        version: 'v2.0.1',
        notes: '- Fix updater',
        url: Uri.parse('https://github.com/mizaawa/mewhub/releases/tag/v2.0.1'),
        publishedAt: DateTime.utc(2026, 12, 26, 12, 0),
        title: 'MewHub 2.0.1',
      );
      final decoded = ReleaseUpdate.fromJson(original.toJson());
      expect(decoded, original);
      expect(decoded.hashCode, original.hashCode);

      expect(
        ReleaseUpdate.fromJson({
          'version': 'work-v2.0.1',
          'notes': 'bad tag',
          'url': 'https://github.com/mizaawa/mewhub/releases/tag/work-v2.0.1',
        }),
        isNull,
      );
      expect(
        ReleaseUpdate.fromJson({
          'version': 'v2.0.1',
          'notes': 'insecure',
          'url': 'http://github.com/mizaawa/mewhub/releases/tag/v2.0.1',
        }),
        isNull,
      );
      expect(
        ReleaseUpdate.fromJson({
          'version': 'v2.0.1',
          'notes': 'wrong host',
          'url': 'https://evil.example/mizaawa/mewhub/releases/tag/v2.0.1',
        }),
        isNull,
      );
    });
  });

  group('fetchReleaseUpdate', () {
    test('primary 200 returns updateAvailable when newer and upToDate otherwise', () async {
      final client = MockClient((req) async {
        expect(req.url.toString(), latestReleaseApi);
        expect(req.headers['Accept'], 'application/vnd.github+json');
        expect(req.headers['User-Agent'], 'MewHub');
        expect(req.headers['X-GitHub-Api-Version'], '2022-11-28');
        return http.Response(
          jsonEncode({
            'tag_name': 'v2.0.1',
            'name': 'MewHub 2.0.1',
            'body': '## MewHub 2.0.1\n- Fixed update card',
            'html_url': 'https://github.com/mizaawa/mewhub/releases/tag/v2.0.1',
            'published_at': '2026-12-26T10:00:00Z',
            'draft': false,
            'prerelease': false,
          }),
          200,
          headers: {'etag': '"abc-123"'},
        );
      });

      final available = await fetchReleaseUpdate(client: client, currentVersion: '2.0.0');
      expect(available.status, ReleaseCheckStatus.updateAvailable);
      expect(available.etag, '"abc-123"');
      expect(available.installedVersion, '2.0.0');
      expect(available.update?.version, 'v2.0.1');
      expect(available.update?.title, 'MewHub 2.0.1');
      expect(available.update?.publishedAt, DateTime.utc(2026, 12, 26, 10, 0));
      expect(available.update?.summaryLine, 'Fixed update card');

      final current = await fetchReleaseUpdate(client: client, currentVersion: '2.0.1');
      expect(current.status, ReleaseCheckStatus.upToDate);
      expect(current.update, isNull);
      expect(current.etag, '"abc-123"');
    });

    test('sends If-None-Match and returns notModified on 304', () async {
      String? sentIfNoneMatch;
      final client = MockClient((req) async {
        sentIfNoneMatch = req.headers['If-None-Match'];
        return http.Response('', 304, headers: {'etag': '"etag-v2"'});
      });

      final result = await fetchReleaseUpdate(client: client, currentVersion: '2.0.0', etag: '"etag-v1"');
      expect(sentIfNoneMatch, '"etag-v1"');
      expect(result.status, ReleaseCheckStatus.notModified);
      expect(result.etag, '"etag-v2"');
      expect(result.update, isNull);
    });

    test('skips draft and prerelease API responses to web redirect fallback', () async {
      for (final flag in ['draft', 'prerelease']) {
        final seen = <String>[];
        final client = MockClient.streaming((req, _) async {
          seen.add(req.url.toString());
          if (req.url.toString() == latestReleaseApi) {
            final body = jsonEncode({
              'tag_name': 'v2.1.0',
              'html_url': 'https://github.com/mizaawa/mewhub/releases/tag/v2.1.0',
              'body': 'Should be skipped',
              flag: true,
            });
            return http.StreamedResponse(Stream.value(utf8.encode(body)), 200);
          }
          if (req.url.toString() == latestReleaseWebUrl) {
            expect(req.followRedirects, isFalse);
            return http.StreamedResponse(
              const Stream.empty(),
              302,
              headers: {'location': '/mizaawa/mewhub/releases/tag/v2.0.1'},
            );
          }
          return http.StreamedResponse(const Stream.empty(), 404);
        });

        final result = await fetchReleaseUpdate(client: client, currentVersion: '2.0.0');
        expect(result.status, ReleaseCheckStatus.updateAvailable);
        expect(result.update?.version, 'v2.0.1');
        expect(result.update?.url.toString(), 'https://github.com/mizaawa/mewhub/releases/tag/v2.0.1');
        expect(seen, [latestReleaseApi, latestReleaseWebUrl, releasesAtomUrl]);
      }
    });

    test('falls back on 403 rate limit to 302 redirect and targeted Atom enrichment ignoring work-v*', () async {
      const atomXml = '''<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <entry>
    <title>Work Server work-v0.9.0</title>
    <updated>2026-12-26T20:00:00Z</updated>
    <link rel="alternate" type="text/html" href="https://github.com/mizaawa/mewhub/releases/tag/work-v0.9.0"/>
    <content type="html">&lt;p&gt;Wrong work server notes&lt;/p&gt;</content>
  </entry>
  <entry>
    <title>MewHub v2.0.1</title>
    <updated>2026-12-26T18:30:00Z</updated>
    <link rel="alternate" type="text/html" href="https://github.com/mizaawa/mewhub/releases/tag/v2.0.1"/>
    <content type="html">&lt;h2&gt;MewHub 2.0.1&lt;/h2&gt;&lt;ul&gt;&lt;li&gt;Fixed &lt;strong&gt;proxy&lt;/strong&gt; &amp;amp; rate limits&lt;/li&gt;&lt;li&gt;Added &lt;code&gt;ETag&lt;/code&gt;&lt;/li&gt;&lt;/ul&gt;&lt;table&gt;&lt;tr&gt;&lt;td&gt;app.apk&lt;/td&gt;&lt;/tr&gt;&lt;/table&gt;</content>
  </entry>
</feed>''';

      final client = MockClient.streaming((req, _) async {
        if (req.url.toString() == latestReleaseApi) {
          return http.StreamedResponse(Stream.value(utf8.encode('{"message":"rate limit"}')), 403);
        }
        if (req.url.toString() == latestReleaseWebUrl) {
          expect(req.followRedirects, isFalse);
          return http.StreamedResponse(
            const Stream.empty(),
            302,
            headers: {'location': 'https://github.com/mizaawa/mewhub/releases/tag/v2.0.1'},
          );
        }
        if (req.url.toString() == releasesAtomUrl) {
          return http.StreamedResponse(Stream.value(utf8.encode(atomXml)), 200);
        }
        return http.StreamedResponse(const Stream.empty(), 404);
      });

      final result = await fetchReleaseUpdate(client: client, currentVersion: '2.0.0');
      expect(result.status, ReleaseCheckStatus.updateAvailable);
      expect(result.update?.version, 'v2.0.1');
      expect(result.update?.title, 'MewHub v2.0.1');
      expect(result.update?.publishedAt, DateTime.utc(2026, 12, 26, 18, 30));
      expect(result.update?.notes, isNot(contains('Wrong work server notes')));
      expect(result.update?.notes, isNot(contains('app.apk')));
      expect(result.update?.summaryLine, 'Fixed proxy & rate limits');
    });

    test('handles proxy-followed 200 fallback using response.request.url', () async {
      final client = MockClient.streaming((req, _) async {
        if (req.url.toString() == latestReleaseApi) {
          return http.StreamedResponse(const Stream.empty(), 429);
        }
        if (req.url.toString() == latestReleaseWebUrl) {
          return http.StreamedResponse(
            const Stream.empty(),
            200,
            request: http.Request('GET', Uri.parse('https://github.com/mizaawa/mewhub/releases/tag/v2.0.2')),
          );
        }
        return http.StreamedResponse(const Stream.empty(), 503);
      });

      final result = await fetchReleaseUpdate(client: client, currentVersion: '2.0.0');
      expect(result.status, ReleaseCheckStatus.updateAvailable);
      expect(result.update?.version, 'v2.0.2');
      expect(result.update?.notes, isEmpty);
      expect(result.update?.url.toString(), 'https://github.com/mizaawa/mewhub/releases/tag/v2.0.2');
    });

    test('returns failed when both primary and fallback fail', () async {
      final client = MockClient((_) async => throw const SocketException('offline'));
      final result = await fetchReleaseUpdate(client: client, currentVersion: '2.0.0');
      expect(result.status, ReleaseCheckStatus.failed);
      expect(result.update, isNull);
      expect(result.installedVersion, '2.0.0');
    });
  });

  group('ReleaseUpdateController', () {
    late Directory tempDir;

    setUp(() async {
      tempDir = await Directory.systemTemp.createTemp('mewhub_release_ctrl_');
    });

    tearDown(() async {
      // Windows can briefly retain cache entries after a background write.
      for (var attempt = 0; await tempDir.exists(); attempt++) {
        try {
          await tempDir.delete(recursive: true);
          break;
        } on FileSystemException catch (e) {
          if (!Platform.isWindows || !{32, 145}.contains(e.osError?.errorCode) || attempt >= 8) rethrow;
          await Future<void>.delayed(const Duration(milliseconds: 50));
        }
      }
    });

    ReleaseUpdate makeUpdate(String version) => ReleaseUpdate(
      version: version,
      notes: '- Notes for $version',
      url: Uri.parse('https://github.com/mizaawa/mewhub/releases/tag/$version'),
    );

    test('loads valid disk cache and drops stale cached version', () async {
      final cacheFile = File('${tempDir.path}/cache.json');
      final now = DateTime.utc(2026, 12, 26, 12, 0);
      await cacheFile.writeAsString(
        jsonEncode({
          'etag': '"cached-etag"',
          'lastSuccessAt': now.toIso8601String(),
          'update': makeUpdate('v2.0.1').toJson(),
        }),
      );

      var fetchCalls = 0;
      final freshController = ReleaseUpdateController(
        cacheFile: cacheFile,
        versionLoader: () async => '2.0.0',
        clock: () => now.add(const Duration(minutes: 5)),
        fetcher: ({etag}) async {
          fetchCalls++;
          return const ReleaseCheckResult(status: ReleaseCheckStatus.failed);
        },
      );
      await freshController.init();
      await Future<void>.delayed(Duration.zero);
      expect(freshController.availableUpdate?.version, 'v2.0.1');
      expect(freshController.hasCheckedSuccessfully, isTrue);
      expect(fetchCalls, 0);
      freshController.dispose();

      // Upgrading installed version to 2.0.1 should drop the stale cached update and re-check.
      var staleFetchEtag = 'unset';
      final staleController = ReleaseUpdateController(
        cacheFile: cacheFile,
        versionLoader: () async => '2.0.1',
        clock: () => now.add(const Duration(minutes: 5)),
        fetcher: ({etag}) async {
          staleFetchEtag = etag ?? 'null';
          return const ReleaseCheckResult(status: ReleaseCheckStatus.upToDate, installedVersion: '2.0.1');
        },
      );
      await staleController.init();
      await Future<void>.delayed(Duration.zero);
      expect(staleController.availableUpdate, isNull);
      expect(staleFetchEtag, 'null');
      staleController.dispose();
    });

    test('deduplicates concurrent checkIfNeeded and refresh calls', () async {
      final completer = Completer<ReleaseCheckResult>();
      var calls = 0;
      final controller = ReleaseUpdateController(
        cacheFile: File('${tempDir.path}/dedupe.json'),
        versionLoader: () async => '2.0.0',
        fetcher: ({etag}) {
          calls++;
          return completer.future;
        },
      );

      final f1 = controller.checkIfNeeded();
      final f2 = controller.checkIfNeeded();
      final f3 = controller.refresh();
      expect(controller.isChecking, isTrue);
      await Future<void>.delayed(Duration.zero);
      expect(calls, 1);

      completer.complete(
        ReleaseCheckResult(
          status: ReleaseCheckStatus.updateAvailable,
          update: makeUpdate('v2.0.1'),
          etag: '"e1"',
          installedVersion: '2.0.0',
        ),
      );
      final results = await Future.wait([f1, f2, f3]);
      expect(calls, 1);
      expect(results.every((r) => r?.version == 'v2.0.1'), isTrue);
      expect(controller.isChecking, isFalse);
      controller.dispose();
    });

    test('respects freshTtl and failureCooldown while never clearing cached update on failure', () async {
      var now = DateTime.utc(2026, 12, 26, 12, 0);
      var calls = 0;
      var nextResult = ReleaseCheckResult(
        status: ReleaseCheckStatus.updateAvailable,
        update: makeUpdate('v2.0.1'),
        etag: '"etag-1"',
        installedVersion: '2.0.0',
      );
      final seenEtags = <String?>[];
      final controller = ReleaseUpdateController(
        cacheFile: File('${tempDir.path}/cooldown.json'),
        versionLoader: () async => '2.0.0',
        clock: () => now,
        freshTtl: const Duration(minutes: 30),
        failureCooldown: const Duration(seconds: 30),
        fetcher: ({etag}) async {
          calls++;
          seenEtags.add(etag);
          return nextResult;
        },
      );

      await controller.checkIfNeeded();
      expect(calls, 1);
      expect(controller.availableUpdate?.version, 'v2.0.1');

      // Within freshTtl: skipped.
      now = now.add(const Duration(minutes: 10));
      await controller.checkIfNeeded();
      expect(calls, 1);

      // Past freshTtl, transient failure preserves availableUpdate.
      now = now.add(const Duration(minutes: 25));
      nextResult = const ReleaseCheckResult(status: ReleaseCheckStatus.failed, installedVersion: '2.0.0');
      await controller.checkIfNeeded();
      expect(calls, 2);
      expect(seenEtags.last, '"etag-1"');
      expect(controller.lastStatus, ReleaseCheckStatus.failed);
      expect(controller.availableUpdate?.version, 'v2.0.1');

      // Within failureCooldown: skipped.
      now = now.add(const Duration(seconds: 10));
      await controller.checkIfNeeded();
      expect(calls, 2);

      // onNetworkConfigChanged bypasses cooldown and forces refresh without etag.
      nextResult = const ReleaseCheckResult(
        status: ReleaseCheckStatus.notModified,
        etag: '"etag-2"',
        installedVersion: '2.0.0',
      );
      controller.onNetworkConfigChanged();
      await Future<void>.delayed(Duration.zero);
      expect(calls, 3);
      expect(seenEtags.last, isNull);
      expect(controller.availableUpdate?.version, 'v2.0.1');
      expect(controller.lastCheckedAt, now);

      controller.dispose();
    });

    test('notModified preserves existing cached update and refreshes lastCheckedAt', () async {
      var now = DateTime.utc(2026, 12, 26, 12, 0);
      var call = 0;
      final controller = ReleaseUpdateController(
        cacheFile: File('${tempDir.path}/not_mod.json'),
        versionLoader: () async => '2.0.0',
        clock: () => now,
        fetcher: ({etag}) async {
          call++;
          if (call == 1) {
            return ReleaseCheckResult(
              status: ReleaseCheckStatus.updateAvailable,
              update: makeUpdate('v2.0.3'),
              etag: '"v203"',
              installedVersion: '2.0.0',
            );
          }
          expect(etag, '"v203"');
          return const ReleaseCheckResult(status: ReleaseCheckStatus.notModified, installedVersion: '2.0.0');
        },
      );

      await controller.refresh();
      final firstCheck = controller.lastCheckedAt;
      now = now.add(const Duration(hours: 1));
      await controller.checkIfNeeded();
      expect(controller.availableUpdate?.version, 'v2.0.3');
      expect(controller.lastCheckedAt, isNot(firstCheck));
      expect(controller.lastCheckedAt, now);
      controller.dispose();
    });

    test('dispose during in-flight check does not throw', () async {
      final completer = Completer<ReleaseCheckResult>();
      final controller = ReleaseUpdateController(
        cacheFile: File('${tempDir.path}/dispose.json'),
        versionLoader: () async => '2.0.0',
        fetcher: ({etag}) => completer.future,
      );
      final future = controller.refresh();
      controller.dispose();
      completer.complete(
        ReleaseCheckResult(
          status: ReleaseCheckStatus.updateAvailable,
          update: makeUpdate('v2.0.9'),
          installedVersion: '2.0.0',
        ),
      );
      await future;
      // Calling hooks after dispose is a safe no-op.
      controller.onAppResumed();
      controller.onNetworkConfigChanged();
    });
  });

  group('Net.sendRaw', () {
    test('returns non-2xx responses without throwing and respects followRedirects = false', () async {
      final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
      addTearDown(() async {
        await server.close(force: true);
      });
      server.listen((req) async {
        if (req.uri.path == '/forbidden') {
          req.response
            ..statusCode = HttpStatus.forbidden
            ..write('rate limited');
        } else if (req.uri.path == '/latest') {
          req.response
            ..statusCode = HttpStatus.found
            ..headers.set(HttpHeaders.locationHeader, '/target');
        } else {
          req.response
            ..statusCode = HttpStatus.ok
            ..write('followed');
        }
        await req.response.close();
      });

      final prevProxy = NetConfig.proxy;
      try {
        await HttpOverrides.runWithHttpOverrides(() async {
          NetConfig.proxy = '';
          Net.reconfigure();

          final forbiddenReq = http.Request('GET', Uri.parse('http://127.0.0.1:${server.port}/forbidden'));
          final forbiddenRes = await Net.sendRaw(forbiddenReq, timeout: const Duration(seconds: 5));
          expect(forbiddenRes.statusCode, HttpStatus.forbidden);
          expect(await forbiddenRes.stream.bytesToString(), 'rate limited');

          final redirectReq = http.Request('GET', Uri.parse('http://127.0.0.1:${server.port}/latest'))
            ..followRedirects = false;
          final redirectRes = await Net.sendRaw(redirectReq, timeout: const Duration(seconds: 5));
          expect(redirectRes.statusCode, HttpStatus.found);
          expect(redirectRes.headers['location'], '/target');
          await redirectRes.stream.drain<void>();
        }, _RealHttpOverrides());
      } finally {
        NetConfig.proxy = prevProxy;
        Net.reconfigure();
      }
    });
  });

  group('AppState releaseUpdates wiring', () {
    test('triggers force refresh when default proxy changes and check on resume', () async {
      final root = await Directory.systemTemp.createTemp('mewhub_app_state_upd_');
      AppPaths.support = root;
      AppPaths.cache = root;
      FlutterSecureStorage.setMockInitialValues({});
      final store = await SettingsStore.load();
      final db = await AppDatabase.open('${root.path}/mewhub.db');
      final calls = <(String?, bool)>[];
      var checkCount = 0;
      final controller = ReleaseUpdateController(
        cacheFile: File('${root.path}/release_cache.json'),
        versionLoader: () async => '2.0.0',
        fetcher: ({etag}) async {
          checkCount++;
          calls.add((etag, etag == null));
          return const ReleaseCheckResult(status: ReleaseCheckStatus.upToDate, etag: '"e1"', installedVersion: '2.0.0');
        },
      );
      final app = AppState(store: store, db: db, releaseUpdates: controller);
      final prevProxy = NetConfig.proxy;
      addTearDown(() async {
        NetConfig.proxy = prevProxy;
        Net.reconfigure();
        app.dispose();
        await store.flush();
        store.dispose();
        await db.close();
        if (await root.exists()) await root.delete(recursive: true);
      });

      await app.init();
      await controller.checkIfNeeded();
      expect(checkCount, 1);

      // Resuming within freshTtl skips network.
      app.didChangeAppLifecycleState(AppLifecycleState.resumed);
      await controller.checkIfNeeded();
      expect(checkCount, 1);

      // Changing default proxy triggers forced refresh without etag.
      store.update(
        (s) => s.copyWith(
          proxies: [ProxyConfig(id: 'p1', name: 'Local', url: 'http://127.0.0.1:7890')],
          defaultProxyId: 'p1',
        ),
      );
      await controller.checkIfNeeded();
      expect(checkCount, 2);
      expect(calls.last.$1, isNull);
    });
  });
}

class _RealHttpOverrides extends HttpOverrides {}
