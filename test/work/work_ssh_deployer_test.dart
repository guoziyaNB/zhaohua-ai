import 'dart:async';

import 'package:flutter_test/flutter_test.dart';
import 'package:mewhub/work/work_install_script.dart';
import 'package:mewhub/work/work_ssh_deployer.dart';

class _FakeSshSession implements SshSessionAdapter {
  _FakeSshSession({this.exitCodeValue = 0});

  final StreamController<String> _stdoutCtrl = StreamController<String>();
  final StreamController<String> _stderrCtrl = StreamController<String>();
  final int exitCodeValue;
  bool closed = false;

  @override
  Stream<String> get stdout => _stdoutCtrl.stream;

  @override
  Stream<String> get stderr => _stderrCtrl.stream;

  @override
  Future<int> get exitCode => Future<int>.value(exitCodeValue);

  void emitStdout(String chunk) {
    if (!_stdoutCtrl.isClosed) _stdoutCtrl.add(chunk);
  }

  void emitStderr(String chunk) {
    if (!_stderrCtrl.isClosed) _stderrCtrl.add(chunk);
  }

  Future<void> finish() async {
    if (!_stdoutCtrl.isClosed) await _stdoutCtrl.close();
    if (!_stderrCtrl.isClosed) await _stderrCtrl.close();
  }

  @override
  Future<void> close() async {
    closed = true;
    await finish();
  }
}

class _FakeSshTransport implements SshTransportAdapter {
  _FakeSshTransport(this._handler);

  final Future<SshSessionAdapter> Function(WorkSshDeployConfig config, String command) _handler;
  final List<String> commands = [];
  bool closed = false;

  @override
  Future<SshSessionAdapter> connectAndExecute(WorkSshDeployConfig config, String command) {
    commands.add(command);
    return _handler(config, command);
  }

  @override
  Future<void> close() async {
    closed = true;
  }
}

void main() {
  group('WorkSshDeployer.buildDeployCommand', () {
    test('builds default command with ghfast mirror fallback', () {
      const config = WorkSshDeployConfig(host: '203.0.113.10');
      final cmd = WorkSshDeployer.buildDeployCommand(config);

      expect(cmd, contains('curl -fsSL $installScriptUrl'));
      expect(cmd, contains('--port 8443'));
      expect(cmd, contains('--non-interactive'));
      expect(cmd, contains('https://ghfast.top/$installScriptUrl'));
      expect(cmd, contains('--mirror https://ghfast.top/'));
      expect(cmd, isNot(contains('--with-docker')));
      expect(cmd, isNot(contains('--with-dev-tools')));
      expect(cmd, isNot(contains('--channel')));
      expect(cmd, isNot(contains('--domain')));
    });

    test('builds customized command with explicit mirror and no fallback branch', () {
      const config = WorkSshDeployConfig(
        host: 'node.example.com',
        listenPort: 9443,
        domain: "my'box.example.com",
        mirrorPrefix: 'https://mirror.example.com',
        withDocker: true,
        withDevTools: true,
        channel: 'BETA',
      );
      final cmd = WorkSshDeployer.buildDeployCommand(config);

      expect(cmd, contains('https://mirror.example.com/$installScriptUrl'));
      expect(cmd, contains('--port 9443'));
      expect(cmd, contains("--domain 'my'\"'\"'box.example.com'"));
      expect(cmd, contains('--mirror https://mirror.example.com/'));
      expect(cmd, contains('--channel beta'));
      expect(cmd, contains('--with-docker'));
      expect(cmd, contains('--with-dev-tools'));
      expect(cmd, contains('--non-interactive'));
      expect(cmd, isNot(contains('Direct download failed')));
    });
  });

  group('WorkSshDeployer.deploy', () {
    test('tracks multi-stage progress, strips ANSI, trims logs, and calls onPairUriReady', () async {
      const pairUri = 'mewhub://pair/v1?d=eyJub2RlIjoiZGVtbyJ9.abc_123';
      late _FakeSshSession session;
      late _FakeSshTransport adapter;

      adapter = _FakeSshTransport((config, command) async {
        session = _FakeSshSession();
        unawaited(
          Future<void>.microtask(() async {
            session.emitStdout('\x1B[32m[mewhub-install] Detected platform: linux/amd64\x1B[0m\n');
            session.emitStdout('[mewhub-install] Installing missing packages: curl jq\n');
            session.emitStdout('[mewhub-install] Downloading WorkPack v2.1.0\n');
            session.emitStderr('[mewhub-install] Handing off service installation to systemd\n');
            session.emitStdout('Pair URI: $pairUri\n');
            session.emitStdout('Extra line 1\nExtra line 2\n');
            await session.finish();
          }),
        );
        return session;
      });

      String? pairedUri;
      String? pairedName;
      final deployer = WorkSshDeployer(adapterFactory: () => adapter, maxLogLines: 5);
      final events = await deployer
          .deploy(
            const WorkSshDeployConfig(host: '203.0.113.10', nodeName: '  Tokyo Box  '),
            onPairUriReady: (uri, nodeName) async {
              pairedUri = uri;
              pairedName = nodeName;
            },
          )
          .toList();

      expect(adapter.commands.length, 1);
      expect(adapter.closed, isTrue);
      expect(session.closed, isTrue);

      final stages = events.map((e) => e.stage).toSet();
      expect(stages, contains(WorkSshDeployStage.connecting));
      expect(stages, contains(WorkSshDeployStage.probing));
      expect(stages, contains(WorkSshDeployStage.installingDeps));
      expect(stages, contains(WorkSshDeployStage.downloadingPack));
      expect(stages, contains(WorkSshDeployStage.configuringService));
      expect(stages, contains(WorkSshDeployStage.extractingPairing));
      expect(stages, contains(WorkSshDeployStage.autoPairing));
      expect(events.last.stage, WorkSshDeployStage.completed);
      expect(events.last.progress, 1.0);
      expect(events.last.isTerminal, isTrue);
      expect(events.last.extractedPairUri, pairUri);
      expect(events.last.logLines.length, lessThanOrEqualTo(5));
      expect(events.any((e) => e.logLines.any((l) => l.contains('\x1B['))), isFalse);
      expect(pairedUri, pairUri);
      expect(pairedName, 'Tokyo Box');
    });

    test('falls back to mewhubctl pair when installer output omits pairing URI', () async {
      const pairUri = 'mewhub://pair/v1?d=ZmFsbGJhY2s%3D';
      final sessions = <_FakeSshSession>[];
      late _FakeSshTransport adapter;

      adapter = _FakeSshTransport((config, command) async {
        final session = _FakeSshSession();
        sessions.add(session);
        unawaited(
          Future<void>.microtask(() async {
            if (sessions.length == 1) {
              session.emitStdout('[mewhub-install] Detected platform: linux/arm64\n');
              session.emitStdout('[mewhub-install] systemd service started\n');
            } else {
              session.emitStdout('Pairing ready:\n$pairUri\n');
            }
            await session.finish();
          }),
        );
        return session;
      });

      String? pairedUri;
      String? pairedName;
      final deployer = WorkSshDeployer(adapterFactory: () => adapter);
      final events = await deployer
          .deploy(
            const WorkSshDeployConfig(host: '198.51.100.7'),
            onPairUriReady: (uri, name) async {
              pairedUri = uri;
              pairedName = name;
            },
          )
          .toList();

      expect(adapter.commands.length, 2);
      expect(adapter.commands[1], contains('mewhubctl pair'));
      expect(pairedUri, pairUri);
      expect(pairedName, isNull);
      expect(events.last.stage, WorkSshDeployStage.completed);
      expect(events.last.extractedPairUri, pairUri);
      expect(adapter.closed, isTrue);
    });

    test('completes gracefully without URI when mewhubctl pair emits no URI', () async {
      late _FakeSshTransport adapter;
      adapter = _FakeSshTransport((config, command) async {
        final session = _FakeSshSession();
        unawaited(
          Future<void>.microtask(() async {
            session.emitStdout('ok\n');
            await session.finish();
          }),
        );
        return session;
      });

      var pairCalled = false;
      final deployer = WorkSshDeployer(adapterFactory: () => adapter);
      final events = await deployer
          .deploy(const WorkSshDeployConfig(host: '198.51.100.8'), onPairUriReady: (_, _) async => pairCalled = true)
          .toList();

      expect(pairCalled, isFalse);
      expect(events.last.stage, WorkSshDeployStage.completed);
      expect(events.last.extractedPairUri, isNull);
      expect(events.last.statusText, 'Deployment completed');
    });

    test('cancels active deployment cleanly and closes session and adapter', () async {
      final session = _FakeSshSession();
      final adapter = _FakeSshTransport((_, _) async => session);
      final deployer = WorkSshDeployer(adapterFactory: () => adapter);

      final events = <WorkSshDeployProgress>[];
      final done = Completer<void>();
      final sub = deployer.deploy(const WorkSshDeployConfig(host: '198.51.100.9')).listen((ev) {
        events.add(ev);
        if (ev.stage == WorkSshDeployStage.probing && ev.logLines.isNotEmpty) {
          deployer.cancel();
        }
      }, onDone: done.complete);

      await Future<void>.delayed(Duration.zero);
      session.emitStdout('[mewhub-install] Detected platform: linux/amd64\n');
      await done.future.timeout(const Duration(seconds: 3));
      await sub.cancel();

      expect(events.last.stage, WorkSshDeployStage.cancelled);
      expect(events.last.isTerminal, isTrue);
      expect(session.closed, isTrue);
      expect(adapter.closed, isTrue);
    });

    test('propagates non-zero installer exit code as failed progress', () async {
      final adapter = _FakeSshTransport((_, _) async {
        final session = _FakeSshSession(exitCodeValue: 42);
        unawaited(
          Future<void>.microtask(() async {
            session.emitStderr('permission denied\n');
            await session.finish();
          }),
        );
        return session;
      });

      final deployer = WorkSshDeployer(adapterFactory: () => adapter);
      final events = await deployer.deploy(const WorkSshDeployConfig(host: '198.51.100.10')).toList();

      expect(events.last.stage, WorkSshDeployStage.failed);
      expect(events.last.error, contains('42'));
      expect(events.last.isTerminal, isTrue);
      expect(adapter.closed, isTrue);
    });

    test('propagates SSH connection exceptions as failed progress', () async {
      final adapter = _FakeSshTransport((_, _) async => throw StateError('Authentication failed'));
      final deployer = WorkSshDeployer(adapterFactory: () => adapter);
      final events = await deployer.deploy(const WorkSshDeployConfig(host: '198.51.100.11')).toList();

      expect(events.last.stage, WorkSshDeployStage.failed);
      expect(events.last.error, contains('Authentication failed'));
      expect(events.last.isTerminal, isTrue);
      expect(adapter.closed, isTrue);
    });
  });

  group('WorkSshDeployer.runQuickCommand', () {
    test('collects stdout and stderr and closes adapter', () async {
      final session = _FakeSshSession();
      final adapter = _FakeSshTransport((config, cmd) async {
        expect(cmd, 'mewhubctl status');
        unawaited(
          Future<void>.microtask(() async {
            session.emitStdout('active (running)\n');
            session.emitStderr('warn: demo\n');
            await session.finish();
          }),
        );
        return session;
      });

      final deployer = WorkSshDeployer(adapterFactory: () => adapter);
      final output = await deployer.runQuickCommand(
        const WorkSshDeployConfig(host: '203.0.113.20'),
        'mewhubctl status',
      );

      expect(output, contains('active (running)'));
      expect(output, contains('warn: demo'));
      expect(session.closed, isTrue);
      expect(adapter.closed, isTrue);
    });
  });
}
