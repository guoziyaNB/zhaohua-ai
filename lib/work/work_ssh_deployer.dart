import 'dart:async';
import 'dart:convert';

import 'package:dartssh2/dartssh2.dart';

import '../core/i18n.dart';
import '../core/net.dart';
import '../core/util.dart';
import 'work_crypto.dart';
import 'work_install_script.dart';
import 'work_models.dart';

/// Authentication mechanism used when connecting to a remote server over SSH2.
enum WorkSshAuthMode { password, privateKey }

/// Lifecycle stages reported during automated SSH Work Daemon deployment.
enum WorkSshDeployStage {
  connecting,
  probing,
  installingDeps,
  downloadingPack,
  configuringService,
  extractingPairing,
  autoPairing,
  completed,
  failed,
  cancelled,
}

/// Connection and installation options for [WorkSshDeployer].
class WorkSshDeployConfig {
  const WorkSshDeployConfig({
    required this.host,
    this.sshPort = 22,
    this.username = 'root',
    this.authMode = WorkSshAuthMode.password,
    this.password = '',
    this.privateKeyPem = '',
    this.passphrase = '',
    this.agent = WorkDeployAgent.codex,
    this._listenPort,
    this.domain = '',
    this.mirrorPrefix = '',
    this.withDocker = false,
    this.withDevTools = false,
    this.channel = 'stable',
    this.nodeName = '',
  });

  final String host;
  final int sshPort;
  final String username;
  final WorkSshAuthMode authMode;
  final String password;
  final String privateKeyPem;
  final String passphrase;
  final WorkDeployAgent agent;
  final int? _listenPort;
  final String domain;
  final String mirrorPrefix;
  final bool withDocker;
  final bool withDevTools;
  final String channel;
  final String nodeName;

  int get listenPort => (_listenPort != null && _listenPort > 0) ? _listenPort : agent.defaultPort;

  int get effectiveListenPort => listenPort > 0 ? listenPort : agent.defaultPort;
}

/// Streaming progress snapshot emitted by [WorkSshDeployer.deploy].
class WorkSshDeployProgress {
  const WorkSshDeployProgress({
    required this.stage,
    required this.progress,
    required this.statusText,
    this.logLines = const [],
    this.extractedPairUri,
    this.error,
  });

  final WorkSshDeployStage stage;
  final double progress;
  final String statusText;
  final List<String> logLines;
  final String? extractedPairUri;
  final String? error;

  bool get isTerminal =>
      stage == WorkSshDeployStage.completed ||
      stage == WorkSshDeployStage.failed ||
      stage == WorkSshDeployStage.cancelled;
}

/// Abstraction over an active SSH remote command execution channel.
abstract class SshSessionAdapter {
  Stream<String> get stdout;
  Stream<String> get stderr;
  Future<int> get exitCode;
  Future<void> close();
}

/// Abstraction over an SSH2 transport connection, injectable for unit tests.
abstract class SshTransportAdapter {
  Future<SshSessionAdapter> connectAndExecute(WorkSshDeployConfig config, String command);
  Future<void> close();
}

/// Default `dartssh2`-backed implementation of [SshTransportAdapter].
class DartSshTransportAdapter implements SshTransportAdapter {
  DartSshTransportAdapter({this.connectTimeout = const Duration(seconds: 20)});

  final Duration connectTimeout;
  SSHClient? _client;
  SSHSocket? _socket;

  Future<SSHClient> _ensureClient(WorkSshDeployConfig config) async {
    final existing = _client;
    if (existing != null) return existing;

    final host = config.host.trim();
    if (host.isEmpty) {
      throw ArgumentError('SSH host must not be empty');
    }
    final socket = await SSHSocket.connect(host, config.sshPort, timeout: connectTimeout);
    _socket = socket;

    List<SSHKeyPair>? identities;
    SSHPasswordRequestHandler? onPasswordRequest;
    SSHUserInfoRequestHandler? onUserInfoRequest;

    if (config.authMode == WorkSshAuthMode.privateKey) {
      final pem = config.privateKeyPem.trim();
      if (pem.isEmpty) {
        await socket.close();
        throw ArgumentError('SSH private key PEM must not be empty');
      }
      identities = SSHKeyPair.fromPem(pem, config.passphrase.isEmpty ? null : config.passphrase);
    } else {
      onPasswordRequest = () => config.password;
      onUserInfoRequest = (request) {
        if (request.prompts.isEmpty) return const <String>[];
        return List<String>.filled(request.prompts.length, config.password);
      };
    }

    final client = SSHClient(
      socket,
      username: config.username.trim().isEmpty ? 'root' : config.username.trim(),
      identities: identities,
      onPasswordRequest: onPasswordRequest,
      onUserInfoRequest: onUserInfoRequest,
      keepAliveInterval: const Duration(seconds: 15),
    );
    _client = client;
    return client;
  }

  @override
  Future<SshSessionAdapter> connectAndExecute(WorkSshDeployConfig config, String command) async {
    final client = await _ensureClient(config);
    final session = await client.execute(command);
    return _DartSshSessionAdapter(session);
  }

  @override
  Future<void> close() async {
    final client = _client;
    _client = null;
    if (client != null) {
      try {
        await client.close();
      } catch (_) {}
    }
    final socket = _socket;
    _socket = null;
    if (socket != null) {
      try {
        await socket.close();
      } catch (_) {}
    }
  }
}

class _DartSshSessionAdapter implements SshSessionAdapter {
  _DartSshSessionAdapter(this._session)
    : stdout = _session.stdout.cast<List<int>>().transform(const Utf8Decoder(allowMalformed: true)),
      stderr = _session.stderr.cast<List<int>>().transform(const Utf8Decoder(allowMalformed: true));

  final SSHSession _session;

  @override
  final Stream<String> stdout;

  @override
  final Stream<String> stderr;

  @override
  Future<int> get exitCode async {
    await _session.done;
    return _session.exitCode ?? 0;
  }

  @override
  Future<void> close() async {
    try {
      _session.close();
    } catch (_) {}
  }
}

/// Pure Dart SSH2 deployer that installs `mewhubd` remotely, streams live logs,
/// extracts the pairing URI, and optionally invokes auto-pairing.
class WorkSshDeployer {
  WorkSshDeployer({
    SshTransportAdapter Function()? adapterFactory,
    this.connectTimeout = const Duration(seconds: 20),
    this.maxLogLines = 300,
  }) : _adapterFactory = adapterFactory ?? (() => DartSshTransportAdapter(connectTimeout: connectTimeout));

  static final RegExp pairUriPattern = RegExp(r'mewhub://pair/v1\?d=[A-Za-z0-9_\-+=%.]+');
  static const _fallbackMirrorPrefix = 'https://ghfast.top/';

  final SshTransportAdapter Function() _adapterFactory;
  final Duration connectTimeout;
  final int maxLogLines;

  bool _cancelled = false;
  SshSessionAdapter? _activeSession;
  SshTransportAdapter? _activeAdapter;

  /// Requests cancellation of the currently running deployment.
  void cancel() {
    _cancelled = true;
    final session = _activeSession;
    _activeSession = null;
    if (session != null) {
      unawaited(session.close());
    }
    final adapter = _activeAdapter;
    _activeAdapter = null;
    if (adapter != null) {
      unawaited(adapter.close());
    }
  }

  /// Deploys the MewHub Work Daemon onto the target SSH host and emits live
  /// [WorkSshDeployProgress] snapshots until completion, failure, or cancellation.
  Stream<WorkSshDeployProgress> deploy(
    WorkSshDeployConfig config, {
    Future<void> Function(String pairUri, String? nodeName)? onPairUriReady,
    bool Function(String nodeId)? hasExistingSecret,
  }) async* {
    _cancelled = false;
    final logLines = <String>[];
    String? extractedPairUri;
    var stage = WorkSshDeployStage.connecting;
    var progress = 0.05;
    var statusText = 'Connecting to ${config.host.trim()}:${config.sshPort}...';

    void appendLine(String raw) {
      final cleaned = raw.replaceAll(RegExp(r'\x1B\[[0-9;]*[A-Za-z]'), '').trimRight();
      if (cleaned.isEmpty) return;
      logLines.add(cleaned);
      if (logLines.length > maxLogLines) {
        logLines.removeRange(0, logLines.length - maxLogLines);
      }
      final match = pairUriPattern.firstMatch(cleaned);
      if (match != null) {
        extractedPairUri = match.group(0);
      }
    }

    WorkSshDeployProgress snapshot({String? error}) => WorkSshDeployProgress(
      stage: stage,
      progress: progress.clamp(0.0, 1.0),
      statusText: statusText,
      logLines: List<String>.unmodifiable(logLines),
      extractedPairUri: extractedPairUri,
      error: error,
    );

    final effectiveUser = config.username.trim().isEmpty ? 'root' : config.username.trim();
    if (effectiveUser != 'root') {
      appendLine(
        t(
          '[mewhub-ssh] 提示：当前以非 root 用户 "$effectiveUser" 连接；可能需要免密 sudo（NOPASSWD）或改用 root 登录。',
          '[mewhub-ssh] Warning: connecting as non-root user "$effectiveUser"; passwordless sudo (NOPASSWD) or root login may be required.',
        ),
      );
    }

    yield snapshot();

    final adapter = _adapterFactory();
    _activeAdapter = adapter;
    try {
      final installCmd = buildDeployCommand(config);
      final session = await adapter.connectAndExecute(config, installCmd);
      _activeSession = session;

      if (_cancelled) {
        stage = WorkSshDeployStage.cancelled;
        statusText = 'Deployment cancelled';
        yield snapshot();
        return;
      }

      stage = WorkSshDeployStage.probing;
      progress = 0.12;
      statusText = 'Connected. Running remote installer...';
      yield snapshot();

      final lineController = StreamController<String>();
      var doneCount = 0;

      void markStreamDone() {
        doneCount++;
        if (doneCount >= 2 && !lineController.isClosed) {
          unawaited(lineController.close());
        }
      }

      final stdoutSub = session.stdout
          .transform(const LineSplitter())
          .listen(
            (line) {
              if (!lineController.isClosed) lineController.add(line);
            },
            onError: (Object err) {
              if (!lineController.isClosed) lineController.add('[stderr] $err');
            },
            onDone: markStreamDone,
          );
      final stderrSub = session.stderr
          .transform(const LineSplitter())
          .listen(
            (line) {
              if (!lineController.isClosed) lineController.add(line);
            },
            onError: (Object err) {
              if (!lineController.isClosed) lineController.add('[stderr] $err');
            },
            onDone: markStreamDone,
          );

      try {
        await for (final line in lineController.stream) {
          if (_cancelled) {
            stage = WorkSshDeployStage.cancelled;
            statusText = 'Deployment cancelled';
            yield snapshot();
            return;
          }
          appendLine(line);
          final next = _classifyStage(line, currentStage: stage, currentProgress: progress);
          stage = next.stage;
          progress = next.progress;
          statusText = next.statusText;
          yield snapshot();
        }
      } finally {
        await stdoutSub.cancel();
        await stderrSub.cancel();
        if (!lineController.isClosed) {
          unawaited(lineController.close());
        }
      }

      final exitCode = await session.exitCode;
      await session.close();
      _activeSession = null;

      if (_cancelled) {
        stage = WorkSshDeployStage.cancelled;
        statusText = 'Deployment cancelled';
        yield snapshot();
        return;
      }

      if (exitCode != 0) {
        final msg = formatActionableError(
          'Installer exited with code $exitCode',
          exitCode: exitCode,
          recentLogs: logLines,
          username: effectiveUser,
          sshPort: config.sshPort,
        );
        stage = WorkSshDeployStage.failed;
        statusText = 'Installer exited with code $exitCode';
        yield snapshot(error: msg);
        return;
      }

      if (extractedPairUri == null) {
        stage = WorkSshDeployStage.extractingPairing;
        progress = 0.88;
        statusText = 'Fetching pairing URI for ${config.agent.displayName}...';
        yield snapshot();

        final pairCmd = buildPairCommand(agent: config.agent);
        final pairOutput = await _executeAndCollect(adapter, config, pairCmd);
        for (final line in const LineSplitter().convert(pairOutput)) {
          appendLine(line);
        }
      }

      if (_cancelled) {
        stage = WorkSshDeployStage.cancelled;
        statusText = 'Deployment cancelled';
        yield snapshot();
        return;
      }

      if (extractedPairUri != null) {
        final parsed = _tryParsePairPayload(extractedPairUri!);
        if (parsed != null && parsed.accessSecret.trim().isEmpty) {
          final existingNodeId = parsed.nodeId.trim();
          final keepExisting = existingNodeId.isNotEmpty && (hasExistingSecret?.call(existingNodeId) ?? false);
          if (!keepExisting) {
            stage = WorkSshDeployStage.extractingPairing;
            progress = 0.91;
            statusText = 'Rotating access secret for ${config.agent.displayName}...';
            yield snapshot();

            final rotateCmd = buildPairCommand(agent: config.agent, rotate: true);
            final rotateOutput = await _executeAndCollect(adapter, config, rotateCmd);
            for (final line in const LineSplitter().convert(rotateOutput)) {
              appendLine(line);
            }

            if (_cancelled) {
              stage = WorkSshDeployStage.cancelled;
              statusText = 'Deployment cancelled';
              yield snapshot();
              return;
            }

            final rotated = _tryParsePairPayload(extractedPairUri!);
            if (rotated != null && rotated.accessSecret.trim().isNotEmpty) {
              // mewhubd caches access_secret_hash in memory; restart it to apply the rotated secret.
              final reloadCmd =
                  '(command -v systemctl >/dev/null 2>&1 && '
                  'systemctl restart ${config.agent.systemdUnit} >/dev/null 2>&1 && '
                  'for i in 1 2 3 4 5 6 7 8 9 10; do '
                  'curl -fsSk https://127.0.0.1:${config.effectiveListenPort}/healthz >/dev/null 2>&1 && break; '
                  'curl -fsS http://127.0.0.1:${config.effectiveListenPort}/healthz >/dev/null 2>&1 && break; '
                  'sleep 0.5; done) || true';
              await _executeAndCollect(adapter, config, reloadCmd);
            }
          }
        }
      }

      if (_cancelled) {
        stage = WorkSshDeployStage.cancelled;
        statusText = 'Deployment cancelled';
        yield snapshot();
        return;
      }

      final pairUri = extractedPairUri;
      String? pairError;
      if (pairUri != null && onPairUriReady != null) {
        stage = WorkSshDeployStage.autoPairing;
        progress = 0.94;
        statusText = 'Auto-pairing node with ZhaoHua AI...';
        yield snapshot();
        final resolvedName = config.nodeName.trim().isEmpty ? null : config.nodeName.trim();
        try {
          await onPairUriReady(pairUri, resolvedName);
        } catch (e) {
          pairError = e.toString().trim();
        }
      }

      stage = WorkSshDeployStage.completed;
      progress = 1.0;
      if (pairError != null) {
        statusText = 'Deployment completed (auto-pairing failed)';
        yield snapshot(error: pairError);
      } else {
        statusText = pairUri != null ? 'Deployment and pairing completed' : 'Deployment completed';
        yield snapshot();
      }
    } catch (e) {
      if (_cancelled) {
        stage = WorkSshDeployStage.cancelled;
        statusText = 'Deployment cancelled';
        yield snapshot();
        return;
      }
      final errText = formatActionableError(e, recentLogs: logLines, username: effectiveUser, sshPort: config.sshPort);
      stage = WorkSshDeployStage.failed;
      statusText = 'Deployment failed';
      yield snapshot(error: errText);
    } finally {
      _activeSession = null;
      _activeAdapter = null;
      await adapter.close();
    }
  }

  /// Executes a short diagnostic or management command (status, doctor, logs, restart).
  Future<String> runQuickCommand(WorkSshDeployConfig config, String command) async {
    final adapter = _adapterFactory();
    try {
      return await _executeAndCollect(adapter, config, command);
    } finally {
      await adapter.close();
    }
  }

  /// Queries remote daemon status for the specified [agent] instance.
  Future<String> fetchStatus(WorkSshDeployConfig config, {WorkDeployAgent? agent}) =>
      runQuickCommand(config, buildStatusCommand(agent: agent ?? config.agent));

  /// Runs remote environment diagnostics (`mewhubctl doctor`) for [agent].
  Future<String> runDoctor(WorkSshDeployConfig config, {WorkDeployAgent? agent}) =>
      runQuickCommand(config, buildDoctorCommand(agent: agent ?? config.agent));

  /// Tails remote systemd journal logs for [agent]'s watchdog unit.
  Future<String> fetchLogs(WorkSshDeployConfig config, {WorkDeployAgent? agent, int lines = 80}) =>
      runQuickCommand(config, buildLogsCommand(agent: agent ?? config.agent, lines: lines));

  /// Restarts the remote systemd service for [agent].
  Future<String> restartService(WorkSshDeployConfig config, {WorkDeployAgent? agent}) =>
      runQuickCommand(config, buildRestartCommand(agent: agent ?? config.agent));

  /// Performs a loopback `POST /api/v1/auth/connect` over SSH against
  /// `127.0.0.1:<port>` so device pairing can succeed even when the external
  /// daemon port is blocked by a host or cloud firewall.
  ///
  /// Tries HTTPS (`-k` for self-signed loopback certificates) first when
  /// [useTls] is `true`, falling back to plain HTTP if loopback TLS fails.
  Future<Map<String, dynamic>> loopbackConnect(
    WorkSshDeployConfig config, {
    required String accessSecret,
    required String deviceId,
    required String deviceName,
    required String platform,
    required String ed25519Pub,
    required String x25519Pub,
    int? listenPort,
    bool useTls = true,
  }) async {
    final port = (listenPort != null && listenPort > 0) ? listenPort : config.effectiveListenPort;
    final payload = jsonEncode({
      'access_secret': accessSecret.trim(),
      'device_id': deviceId,
      'name': deviceName,
      'platform': platform,
      'ed25519_pub': ed25519Pub,
      'x25519_pub': x25519Pub,
    });
    final cmd = buildLoopbackConnectCommand(port: port, requestJson: payload, useTls: useTls);
    final raw = await runQuickCommand(config, cmd);
    final markerIdx = raw.lastIndexOf(_loopbackHttpMarker);
    if (markerIdx < 0) {
      throw ApiException('Loopback connect returned unexpected output on 127.0.0.1:$port', body: raw.trim());
    }
    final body = raw.substring(0, markerIdx).trim();
    final codeRaw = raw.substring(markerIdx + _loopbackHttpMarker.length).trim().split(RegExp(r'\s+')).first;
    final statusCode = int.tryParse(codeRaw) ?? 0;
    if (statusCode == 0) {
      throw ApiException('Loopback connect failed: daemon unreachable on 127.0.0.1:$port', body: body);
    }
    if (statusCode < 200 || statusCode >= 300) {
      throw ApiException(extractErrorMessage(body, 'HTTP $statusCode'), status: statusCode, body: body);
    }
    return asMap(jsonDecode(body));
  }

  static const _loopbackHttpMarker = '__MEWHUB_HTTP__:';

  /// Builds a shell command executing a loopback `POST /api/v1/auth/connect`
  /// with the JSON payload passed via stdin heredoc (avoiding argv secret exposure).
  static String buildLoopbackConnectCommand({required int port, required String requestJson, bool useTls = true}) {
    final first = useTls ? 'https' : 'http';
    final second = useTls ? 'http' : 'https';
    final firstFlags = first == 'https' ? '-sSk' : '-sS';
    final secondFlags = second == 'https' ? '-sSk' : '-sS';
    final safeJson = requestJson.replaceAll('\r', '').replaceAll('\n', '');
    const delimiter = 'MEWHUB_CONNECT_EOF';
    return "payload=\$(cat <<'$delimiter'\n$safeJson\n$delimiter\n)\n"
        'out=\$(curl $firstFlags --connect-timeout 5 --max-time 15 '
        "-X POST -H 'Content-Type: application/json' "
        '--data-binary "\$payload" '
        "-w '\\n$_loopbackHttpMarker%{http_code}' "
        "'$first://127.0.0.1:$port/api/v1/auth/connect' 2>/dev/null || true)\n"
        "code=\$(printf '%s' \"\$out\" | sed -n 's/^$_loopbackHttpMarker//p' | tail -n 1)\n"
        "if [ -z \"\$code\" ] || [ \"\$code\" = '000' ]; then "
        'out=\$(curl $secondFlags --connect-timeout 5 --max-time 15 '
        "-X POST -H 'Content-Type: application/json' "
        '--data-binary "\$payload" '
        "-w '\\n$_loopbackHttpMarker%{http_code}' "
        "'$second://127.0.0.1:$port/api/v1/auth/connect' 2>/dev/null || true); "
        'fi\n'
        "printf '%s\\n' \"\$out\"";
  }

  /// Builds a pairing URI lookup command isolated to [agent] so deploying
  /// Claude Code (`:8445`) or OpenCode (`:8447`) never reads Codex CLI (`:8443`)'s pairing card.
  static String buildPairCommand({WorkDeployAgent agent = WorkDeployAgent.codex, bool rotate = false}) =>
      _buildCtlCommand(rotate ? 'pair --rotate' : 'pair', agent: agent);

  /// Builds an agent-scoped `mewhubctl <subcommand>` command with home-root fallback.
  static String _buildCtlCommand(String subcommand, {WorkDeployAgent agent = WorkDeployAgent.codex}) {
    final flag = agent.wire;
    final home = agent.defaultHomeRoot;
    if (agent != WorkDeployAgent.codex) {
      final alias = 'mewhubctl-$flag';
      return '([ -x $home/current/bin/mewhubctl ] && $home/current/bin/mewhubctl --home $home --agent $flag $subcommand) || '
          '(command -v $alias >/dev/null 2>&1 && $alias $subcommand) || '
          '(command -v mewhubctl >/dev/null 2>&1 && mewhubctl --agent $flag $subcommand) || '
          '([ -x "\$HOME/.local/bin/mewhubctl" ] && "\$HOME/.local/bin/mewhubctl" --agent $flag $subcommand)';
    }
    return '([ -x $home/current/bin/mewhubctl ] && $home/current/bin/mewhubctl --home $home --agent $flag $subcommand) || '
        '(command -v mewhubctl >/dev/null 2>&1 && mewhubctl --agent $flag $subcommand) || '
        '(command -v mewhubctl >/dev/null 2>&1 && mewhubctl $subcommand) || '
        '([ -x "\$HOME/.local/bin/mewhubctl" ] && "\$HOME/.local/bin/mewhubctl" --agent $flag $subcommand)';
  }

  /// Builds a remote `status` command targeting [agent].
  static String buildStatusCommand({WorkDeployAgent agent = WorkDeployAgent.codex}) =>
      _buildCtlCommand('status', agent: agent);

  /// Builds a remote `doctor` command targeting [agent].
  static String buildDoctorCommand({WorkDeployAgent agent = WorkDeployAgent.codex}) =>
      _buildCtlCommand('doctor', agent: agent);

  /// Builds a `journalctl` log tail command targeting [agent]'s systemd unit.
  static String buildLogsCommand({WorkDeployAgent agent = WorkDeployAgent.codex, int lines = 80}) {
    final safeLines = lines.clamp(10, 1000);
    return 'journalctl -u ${agent.systemdUnit} -n $safeLines --no-pager';
  }

  /// Builds a `systemctl restart` command targeting [agent]'s systemd unit.
  static String buildRestartCommand({WorkDeployAgent agent = WorkDeployAgent.codex}) =>
      'systemctl restart ${agent.systemdUnit}';

  /// Builds the remote shell installer command, adding a mirror download fallback
  /// when no explicit [WorkSshDeployConfig.mirrorPrefix] was configured.
  static String buildDeployCommand(WorkSshDeployConfig config) {
    final rawMirror = config.mirrorPrefix.trim();
    final normalizedMirror = rawMirror.isEmpty ? '' : (rawMirror.endsWith('/') ? rawMirror : '$rawMirror/');
    final port = config.effectiveListenPort;
    final args = <String>[
      '--agent ${config.agent.wire}',
      '--port $port',
      if (config.domain.trim().isNotEmpty) '--domain ${_shellQuote(config.domain.trim())}',
      if (normalizedMirror.isNotEmpty) '--mirror ${_shellQuote(normalizedMirror)}',
      if (config.channel.trim().isNotEmpty && config.channel.trim().toLowerCase() != 'stable')
        '--channel ${_shellQuote(config.channel.trim().toLowerCase())}',
      if (config.withDocker) '--with-docker',
      if (config.withDevTools) '--with-dev-tools',
      '--non-interactive',
    ];

    final primaryUrl = normalizedMirror.isEmpty ? installScriptUrl : '$normalizedMirror$installScriptUrl';
    final fallbackUrl = '$_fallbackMirrorPrefix$installScriptUrl';
    if (normalizedMirror.isNotEmpty) {
      return 'bash -c \'set -euo pipefail; tmp=\$(mktemp); trap "rm -f \$tmp" EXIT; '
          'curl -fsSL ${_shellQuote(primaryUrl)} -o "\$tmp"; '
          'bash "\$tmp" ${args.join(' ')}\'';
    }
    return 'bash -c \'set -euo pipefail; tmp=\$(mktemp); trap "rm -f \$tmp" EXIT; '
        'if curl -fsSL ${_shellQuote(primaryUrl)} -o "\$tmp"; then '
        'bash "\$tmp" ${args.join(' ')}; '
        'else '
        'echo "[mewhub-install] Direct download failed; retrying via mirror $_fallbackMirrorPrefix..."; '
        'curl -fsSL ${_shellQuote(fallbackUrl)} -o "\$tmp"; '
        'bash "\$tmp" ${args.join(' ')} --mirror ${_shellQuote(_fallbackMirrorPrefix)}; '
        'fi\'';
  }

  Future<String> _executeAndCollect(SshTransportAdapter adapter, WorkSshDeployConfig config, String command) async {
    final session = await adapter.connectAndExecute(config, command);
    final buf = StringBuffer();
    final done = Completer<void>();
    var remaining = 2;

    void onStreamDone() {
      remaining--;
      if (remaining <= 0 && !done.isCompleted) done.complete();
    }

    final outSub = session.stdout.listen(buf.write, onError: (_) {}, onDone: onStreamDone);
    final errSub = session.stderr.listen(buf.write, onError: (_) {}, onDone: onStreamDone);
    try {
      await done.future;
      await session.exitCode;
    } finally {
      await outSub.cancel();
      await errSub.cancel();
      await session.close();
    }
    return buf.toString();
  }

  ({WorkSshDeployStage stage, double progress, String statusText}) _classifyStage(
    String line, {
    required WorkSshDeployStage currentStage,
    required double currentProgress,
  }) {
    final lower = line.toLowerCase();
    if (pairUriPattern.hasMatch(line)) {
      return (
        stage: WorkSshDeployStage.extractingPairing,
        progress: currentProgress < 0.88 ? 0.88 : currentProgress,
        statusText: 'Extracted pairing URI',
      );
    }
    if (lower.contains('mewhub-install') || lower.contains('mewhubctl')) {
      if (lower.contains('detected platform') || lower.contains('target mewhub_home')) {
        return (
          stage: WorkSshDeployStage.probing,
          progress: currentProgress < 0.18 ? 0.18 : currentProgress,
          statusText: truncate(line, 96),
        );
      }
      if (lower.contains('installing missing packages') ||
          lower.contains('apparmor') ||
          lower.contains('installing docker') ||
          lower.contains('installing developer toolchains')) {
        return (
          stage: WorkSshDeployStage.installingDeps,
          progress: currentProgress < 0.34 ? 0.34 : currentProgress,
          statusText: truncate(line, 96),
        );
      }
      if (lower.contains('fetching workpack') ||
          lower.contains('downloading workpack') ||
          lower.contains('verified sha-256') ||
          lower.contains('installing offline bundle')) {
        return (
          stage: WorkSshDeployStage.downloadingPack,
          progress: currentProgress < 0.58 ? 0.58 : currentProgress,
          statusText: truncate(line, 96),
        );
      }
      if (lower.contains('handing off service installation') ||
          lower.contains('systemd') ||
          lower.contains('starting') ||
          lower.contains('service')) {
        return (
          stage: WorkSshDeployStage.configuringService,
          progress: currentProgress < 0.78 ? 0.78 : currentProgress,
          statusText: truncate(line, 96),
        );
      }
    }
    return (stage: currentStage, progress: currentProgress, statusText: truncate(line, 96));
  }

  /// Maps raw SSH or installer failures (plus recent log lines) to crisp,
  /// actionable localized guidance while preserving the original error detail.
  static String formatActionableError(
    Object error, {
    int? exitCode,
    List<String> recentLogs = const [],
    String username = 'root',
    int sshPort = 22,
  }) {
    final raw = error.toString().trim();
    final tail = recentLogs.length > 40 ? recentLogs.sublist(recentLogs.length - 40) : recentLogs;
    final combined = <String>[raw, ...tail].join('\n').toLowerCase();
    final effectiveUser = username.trim().isEmpty ? 'root' : username.trim();
    final isNonRoot = effectiveUser != 'root';

    String? hint;
    if (combined.contains('authentication failed') ||
        combined.contains('auth fail') ||
        combined.contains('all authentication methods failed') ||
        combined.contains('sshauth') ||
        combined.contains('permission denied (publickey') ||
        combined.contains('permission denied (password') ||
        combined.contains('bad password') ||
        combined.contains('invalid passphrase') ||
        combined.contains('incorrect passphrase') ||
        combined.contains('sshkeypair') ||
        combined.contains('private key pem')) {
      hint = t(
        'SSH 认证失败：请检查用户名、密码或私钥（及私钥口令）是否正确，并确认服务器允许该认证方式。',
        'SSH authentication failed: check the username, password, or private key (and passphrase), and confirm the server allows that auth method.',
      );
    } else if (combined.contains('connection refused') ||
        combined.contains('econnrefused') ||
        combined.contains('failed host lookup') ||
        combined.contains('no route to host') ||
        combined.contains('network is unreachable') ||
        combined.contains('ehostunreach') ||
        combined.contains('enetunreach') ||
        (combined.contains('socketexception') && (combined.contains('timed out') || combined.contains('timeout'))) ||
        combined.contains('timeoutexception') ||
        (exitCode == null && (combined.contains('timed out') || combined.contains('connection reset')))) {
      hint = t(
        '无法连接到 SSH 端口 ($sshPort)：请检查服务器地址、端口、防火墙/安全组规则及 sshd 服务状态。',
        'Unable to reach SSH port ($sshPort): check the host address, SSH port, firewall/security group rules, and sshd status.',
      );
    } else if ((combined.contains('npm') ||
            combined.contains('registry.npmjs') ||
            combined.contains('@openai/codex') ||
            combined.contains('@anthropic-ai/claude-code') ||
            combined.contains('@opencode/cli') ||
            combined.contains('opencode-ai')) &&
        (combined.contains('etimedout') ||
            combined.contains('timed out') ||
            combined.contains('timeout') ||
            combined.contains('econnreset') ||
            combined.contains('enotfound') ||
            combined.contains('eai_again') ||
            combined.contains('network') ||
            combined.contains('fetch failed') ||
            combined.contains('err! code'))) {
      hint = t(
        'npm 安装超时或网络异常：请尝试配置加速镜像前缀、重试安装，或改用离线安装包部署。',
        'npm install timed out or hit a network error: try setting a mirror prefix, retrying, or deploying with an offline bundle.',
      );
    } else if (combined.contains('sudo:') ||
        combined.contains('a password is required') ||
        combined.contains('a terminal is required') ||
        combined.contains('not in the sudoers') ||
        combined.contains('no askpass program') ||
        combined.contains('must be run as root') ||
        (isNonRoot && (combined.contains('permission denied') || combined.contains('operation not permitted')))) {
      hint = t(
        '非 root 用户 "$effectiveUser" 权限不足：非交互 SSH 需要免密 sudo（NOPASSWD），请配置后重试或改用 root 登录。',
        'Insufficient privileges for non-root user "$effectiveUser": non-interactive SSH requires passwordless sudo (NOPASSWD). Configure NOPASSWD sudo or use root.',
      );
    } else if (combined.contains('curl:') ||
        combined.contains('failed to download') ||
        combined.contains('could not resolve host') ||
        combined.contains('connection timed out')) {
      hint = t(
        '下载安装脚本或资源失败：请检查服务器出站网络，或填写镜像前缀 / 改用离线安装包。',
        'Failed to download installer or bundle: check outbound network access, set a mirror prefix, or use an offline bundle.',
      );
    } else if (exitCode != null && isNonRoot) {
      hint = t(
        '提示：当前以非 root 用户 "$effectiveUser" 运行，请确认已配置免密 sudo（NOPASSWD）或改用 root 重试。',
        'Hint: running as non-root user "$effectiveUser". Ensure passwordless sudo (NOPASSWD) is configured or retry as root.',
      );
    }

    final base = raw.isNotEmpty
        ? raw
        : (exitCode != null ? 'Installer exited with code $exitCode' : 'Deployment failed');
    if (hint == null) return base;
    return '$base\n$hint';
  }

  static WorkPairPayload? _tryParsePairPayload(String pairUri) {
    try {
      return parsePairUri(pairUri);
    } on FormatException {
      return null;
    }
  }

  static String _shellQuote(String value) {
    if (RegExp(r'^[A-Za-z0-9_./:@%+=,-]+$').hasMatch(value)) {
      return value;
    }
    return "'${value.replaceAll("'", "'\"'\"'")}'";
  }
}
