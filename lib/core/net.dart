import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:cryptography/cryptography.dart';
import 'package:http/http.dart' as http;
import 'package:http/io_client.dart';

import '../data/proxy_config.dart';

class ApiException implements Exception {
  ApiException(this.message, {this.status, this.body, this.cause, this.retryAfter});
  final String message;
  final int? status;
  final String? body;
  final Object? cause;
  final Duration? retryAfter;

  @override
  String toString() => status != null ? 'HTTP $status: $message' : message;
}

/// Cancels an in-flight request through package:http's `abortTrigger`.
class CancelToken {
  final _c = Completer<void>();
  bool get isCancelled => _c.isCompleted;
  Future<void> get future => _c.future;
  void cancel() {
    if (!_c.isCompleted) _c.complete();
  }
}

class NetConfig {
  static String userAgent = '';
  static String proxy = '';
  static Map<String, String> providerProxies = {};
  static Duration connectTimeout = const Duration(seconds: 30);
  static Duration responseTimeout = const Duration(seconds: 120);
}

/// Keeps streamed request bodies intact while combining caller cancellation
/// with the response timeout's abort signal.
class _AbortableRequest extends http.BaseRequest with http.Abortable {
  _AbortableRequest(this.original, this.abortTrigger) : super(original.method, original.url) {
    headers.addAll(original.headers);
    contentLength = original.contentLength;
    followRedirects = original.followRedirects;
    maxRedirects = original.maxRedirects;
    persistentConnection = original.persistentConnection;
  }

  final http.BaseRequest original;
  @override
  final Future<void>? abortTrigger;
  @override
  http.ByteStream finalize() {
    super.finalize();
    final body = original.finalize();
    headers.addAll(original.headers);
    return body;
  }
}

class Net {
  static final Map<String, http.Client> _clients = {};

  static void reconfigure() {
    for (final client in _clients.values) {
      client.close();
    }
    _clients.clear();
    // Keep the default client eagerly created so callers can install a scoped
    // HttpOverrides before reconfiguration (used by tests and embedded hosts).
    _clientFor(null);
  }

  static String _proxyFor(String? providerId) =>
      (providerId == null ? null : NetConfig.providerProxies[providerId]) ?? NetConfig.proxy;

  static http.Client _clientFor(String? providerId) {
    final proxyUrl = _proxyFor(providerId).trim();
    return _clients.putIfAbsent(proxyUrl, () => _build(proxyUrl));
  }

  static http.Client _build(String proxyUrl) {
    final hc = HttpClient()
      ..connectionTimeout = NetConfig.connectTimeout
      ..idleTimeout = const Duration(seconds: 30);
    if (proxyUrl.isNotEmpty) {
      _applyProxy(hc, proxyUrl, timeout: NetConfig.connectTimeout);
    }
    return IOClient(hc);
  }

  /// Creates a fresh, proxy-configured [HttpClient] that honors [HttpOverrides.current]
  /// so streamed uploads can control `bufferOutput = false` and never reuse stale
  /// keep-alive sockets.
  static HttpClient createRawHttpClient({String? providerId, Duration? connectTimeout, Duration? idleTimeout}) {
    final timeout = connectTimeout ?? NetConfig.connectTimeout;
    final hc = HttpClient()
      ..connectionTimeout = timeout
      ..idleTimeout = idleTimeout ?? const Duration(seconds: 30);
    final proxyUrl = _proxyFor(providerId).trim();
    if (proxyUrl.isNotEmpty) {
      _applyProxy(hc, proxyUrl, timeout: timeout);
    }
    return hc;
  }

  static void _applyProxy(
    HttpClient hc,
    String proxyUrl, {
    SecurityContext? securityContext,
    bool Function(X509Certificate cert, String host, int port)? badCertificateCallback,
    required Duration timeout,
  }) {
    final endpoint = ProxyEndpoint.parse(proxyUrl);
    if (endpoint.protocol == ProxyProtocol.http) {
      hc.findProxy = (_) => 'PROXY ${endpoint.node}';
      if (endpoint.hasCredentials) {
        hc.authenticateProxy = (host, port, scheme, realm) async {
          if (host != endpoint.host || port != endpoint.port || scheme.toLowerCase() != 'basic') return false;
          hc.addProxyCredentials(
            host,
            port,
            realm ?? '',
            HttpClientBasicCredentials(endpoint.username, endpoint.password),
          );
          return true;
        };
      }
      return;
    }
    hc.findProxy = (_) => 'DIRECT';
    hc.connectionFactory = (uri, _, _) async {
      // For HTTPS proxies, verify the proxy's own TLS cert against the system trust
      // store (not the target Work node's pinned SecurityContext/badCertificateCallback).
      final Socket socket = endpoint.protocol == ProxyProtocol.https
          ? await SecureSocket.connect(endpoint.host, endpoint.port, timeout: timeout)
          : await Socket.connect(endpoint.host, endpoint.port, timeout: timeout);
      try {
        final reader = _SocketReader(socket);
        final targetPort = uri.hasPort ? uri.port : (uri.scheme == 'https' || uri.scheme == 'wss' ? 443 : 80);
        switch (endpoint.protocol) {
          case ProxyProtocol.https:
            await _httpConnectTunnel(reader, socket, endpoint, uri.host, targetPort).timeout(timeout);
          case ProxyProtocol.socks5:
            await _socks5Connect(reader, socket, endpoint, uri.host, targetPort).timeout(timeout);
          case ProxyProtocol.socks4:
            await _socks4Connect(reader, socket, endpoint, uri.host, targetPort).timeout(timeout);
          case ProxyProtocol.http:
            break;
        }
        if (uri.scheme == 'https' || uri.scheme == 'wss') {
          reader.pause();
          // SecureSocket.secure takes ownership of this socket while upgrading it to TLS.
          // ignore: close_sinks
          final secure = await SecureSocket.secure(
            socket,
            host: uri.host,
            context: securityContext,
            onBadCertificate: badCertificateCallback == null
                ? null
                : (cert) => badCertificateCallback(cert, uri.host, targetPort),
          ).timeout(timeout);
          return ConnectionTask.fromSocket<Socket>(Future<Socket>.value(secure), socket.destroy);
        }
        final wrapped = _SocksSocket(socket, reader);
        reader.forwardTo(wrapped.incoming);
        return ConnectionTask.fromSocket<Socket>(Future<Socket>.value(wrapped), wrapped.destroy);
      } catch (_) {
        socket.destroy();
        rethrow;
      }
    };
  }

  static Map<String, String> _withUa(Map<String, String> h) {
    if (NetConfig.userAgent.isNotEmpty && !h.keys.any((k) => k.toLowerCase() == 'user-agent')) {
      return {...h, 'User-Agent': NetConfig.userAgent};
    }
    return h;
  }

  static Future<http.StreamedResponse> sendRequest(
    http.BaseRequest req, {
    String? providerId,
    Duration? timeout,
  }) async {
    final limit = timeout ?? NetConfig.responseTimeout;
    final abort = CancelToken();
    final callerAbort = req is http.Abortable ? req.abortTrigger : null;
    final request = _AbortableRequest(
      req,
      callerAbort == null ? abort.future : Future.any([callerAbort, abort.future]),
    );
    try {
      final res = await _clientFor(providerId)
          .send(request)
          .timeout(
            limit,
            onTimeout: () {
              abort.cancel();
              throw TimeoutException('Timed out waiting for response headers', limit);
            },
          );
      // Reset the timeout whenever a chunk arrives so long responses can stream.
      final stream = res.stream.timeout(
        limit,
        onTimeout: (sink) {
          sink.addError(TimeoutException('Timed out waiting for response data', limit));
          abort.cancel();
          sink.close();
        },
      );
      if (res.statusCode < 200 || res.statusCode >= 300) {
        var text = '';
        try {
          text = await http.ByteStream(stream).bytesToString();
        } on http.RequestAbortedException {
          rethrow;
        } catch (_) {
          // Preserve a known HTTP status even when its error body stalls or
          // breaks. In particular, a 401 must not become a retryable timeout.
          abort.cancel();
        }
        throw ApiException(
          extractErrorMessage(text, res.reasonPhrase),
          status: res.statusCode,
          body: text,
          retryAfter: parseRetryAfter(res.headers['retry-after']),
        );
      }
      return http.StreamedResponse(
        stream,
        res.statusCode,
        headers: res.headers,
        reasonPhrase: res.reasonPhrase,
        request: res.request,
        contentLength: res.contentLength,
        isRedirect: res.isRedirect,
        persistentConnection: res.persistentConnection,
      );
    } on http.RequestAbortedException {
      rethrow;
    } on ApiException {
      rethrow;
    } catch (e) {
      throw ApiException(e.toString(), cause: e);
    }
  }

  /// Sends [req] via the proxy-configured client without throwing on non-2xx
  /// statuses, preserving redirect settings so callers can inspect 302/304/403.
  static Future<http.StreamedResponse> sendRaw(http.BaseRequest req, {String? providerId, Duration? timeout}) async {
    final limit = timeout ?? NetConfig.responseTimeout;
    final abort = CancelToken();
    final callerAbort = req is http.Abortable ? req.abortTrigger : null;
    final request = _AbortableRequest(
      req,
      callerAbort == null ? abort.future : Future.any([callerAbort, abort.future]),
    );
    final updatedHeaders = _withUa(Map<String, String>.of(request.headers));
    request.headers.addAll(updatedHeaders);
    final res = await _clientFor(providerId)
        .send(request)
        .timeout(
          limit,
          onTimeout: () {
            abort.cancel();
            throw TimeoutException('Timed out waiting for response headers', limit);
          },
        );
    // Reset the timeout whenever a chunk arrives so long responses can stream.
    final stream = res.stream.timeout(
      limit,
      onTimeout: (sink) {
        sink.addError(TimeoutException('Timed out waiting for response data', limit));
        abort.cancel();
        sink.close();
      },
    );
    return http.StreamedResponse(
      stream,
      res.statusCode,
      headers: res.headers,
      reasonPhrase: res.reasonPhrase,
      request: res.request,
      contentLength: res.contentLength,
      isRedirect: res.isRedirect,
      persistentConnection: res.persistentConnection,
    );
  }

  /// Sends a request and returns the streamed response. Throws [ApiException] for non-2xx.
  static Future<http.StreamedResponse> send(
    String method,
    Uri url, {
    Map<String, String> headers = const {},
    String? body,
    CancelToken? cancel,
    String? providerId,
    Duration? timeout,
  }) {
    final req = http.AbortableRequest(method, url, abortTrigger: cancel?.future)..headers.addAll(_withUa(headers));
    if (body != null) req.bodyBytes = utf8.encode(body);
    return sendRequest(req, providerId: providerId, timeout: timeout);
  }

  /// Sends a raw binary body (uploads).
  static Future<http.StreamedResponse> sendBytes(
    String method,
    Uri url,
    List<int> bytes, {
    Map<String, String> headers = const {},
    String? providerId,
  }) {
    final req = http.AbortableRequest(method, url)
      ..headers.addAll(_withUa(headers))
      ..bodyBytes = bytes;
    return sendRequest(req, providerId: providerId);
  }

  static Future<String> text(
    String method,
    Uri url, {
    Map<String, String> headers = const {},
    String? body,
    CancelToken? cancel,
    Duration? timeout,
    String? providerId,
  }) async {
    final res = await send(
      method,
      url,
      headers: headers,
      body: body,
      cancel: cancel,
      providerId: providerId,
      timeout: timeout,
    );
    return res.stream.bytesToString();
  }

  static Future<dynamic> json(
    String method,
    Uri url, {
    Map<String, String> headers = const {},
    Object? body,
    CancelToken? cancel,
    Duration? timeout,
    String? providerId,
  }) async {
    final s = await text(
      method,
      url,
      headers: {'Content-Type': 'application/json', ...headers},
      body: body == null ? null : (body is String ? body : jsonEncode(body)),
      cancel: cancel,
      timeout: timeout,
      providerId: providerId,
    );
    if (s.trim().isEmpty) return null;
    return jsonDecode(s);
  }

  static Future<({List<int> bytes, String? mime})> bytesWithType(
    Uri url, {
    Map<String, String> headers = const {},
    CancelToken? cancel,
    String? providerId,
  }) async {
    final res = await send('GET', url, headers: headers, cancel: cancel, providerId: providerId);
    final out = <int>[];
    await for (final c in res.stream) {
      out.addAll(c);
    }
    return (bytes: out, mime: res.headers['content-type']);
  }

  static Future<List<int>> bytes(Uri url, {Map<String, String> headers = const {}, CancelToken? cancel}) async =>
      (await bytesWithType(url, headers: headers, cancel: cancel)).bytes;

  /// Connects through a proxy and completes a tunnel to measure its latency.
  static Future<Duration> probeProxy(String proxyUrl, {Duration timeout = const Duration(seconds: 8)}) async {
    final endpoint = ProxyEndpoint.parse(proxyUrl);
    final sw = Stopwatch()..start();
    final Socket socket = endpoint.protocol == ProxyProtocol.https
        ? await SecureSocket.connect(endpoint.host, endpoint.port, timeout: timeout)
        : await Socket.connect(endpoint.host, endpoint.port, timeout: timeout);
    final reader = _SocketReader(socket);
    try {
      switch (endpoint.protocol) {
        case ProxyProtocol.socks5:
          await _socks5Connect(reader, socket, endpoint, 'example.com', 443).timeout(timeout);
        case ProxyProtocol.socks4:
          await _socks4Connect(reader, socket, endpoint, 'example.com', 443).timeout(timeout);
        case ProxyProtocol.http:
        case ProxyProtocol.https:
          await _httpConnectTunnel(reader, socket, endpoint, 'example.com', 443).timeout(timeout);
      }
      return sw.elapsed;
    } finally {
      await reader.dispose();
      socket.destroy();
    }
  }

  static String _formatAuthority(String host, int port) {
    final formatted = host.contains(':') && !host.startsWith('[') ? '[$host]' : host;
    return '$formatted:$port';
  }

  static Future<void> _httpConnectTunnel(
    _SocketReader reader,
    Socket socket,
    ProxyEndpoint endpoint,
    String targetHost,
    int targetPort,
  ) async {
    final authority = _formatAuthority(targetHost, targetPort);
    final auth = endpoint.hasCredentials
        ? 'Proxy-Authorization: Basic ${base64Encode(utf8.encode('${endpoint.username}:${endpoint.password}'))}\r\n'
        : '';
    socket.write('CONNECT $authority HTTP/1.1\r\nHost: $authority\r\n$auth\r\n');
    await socket.flush();

    // Read strictly up to the end of the header block so no post-200 tunnel bytes
    // (such as a TLS ServerHello) are consumed before upgrading the socket.
    final headerBytes = <int>[];
    const maxHeaderBytes = 16384;
    while (true) {
      if (headerBytes.length >= maxHeaderBytes) {
        throw const SocketException('Proxy CONNECT response headers exceeded limit');
      }
      final byte = await reader.readByte();
      headerBytes.add(byte);
      final len = headerBytes.length;
      if (len >= 4 &&
          headerBytes[len - 4] == 0x0d &&
          headerBytes[len - 3] == 0x0a &&
          headerBytes[len - 2] == 0x0d &&
          headerBytes[len - 1] == 0x0a) {
        break;
      }
      if (len >= 2 && headerBytes[len - 2] == 0x0a && headerBytes[len - 1] == 0x0a) {
        break;
      }
    }
    final responseText = latin1.decode(headerBytes);
    final status = const LineSplitter().convert(responseText).firstOrNull ?? '';
    if (!RegExp(r'^HTTP/\d(?:\.\d)? 200(?: |$)').hasMatch(status)) {
      throw SocketException('Proxy tunnel rejected: $status');
    }
  }

  static Future<void> _socks4Connect(
    _SocketReader reader,
    Socket socket,
    ProxyEndpoint endpoint,
    String targetHost,
    int targetPort,
  ) async {
    if (targetPort < 1 || targetPort > 65535) {
      throw const SocketException('Invalid SOCKS4/4a destination port');
    }
    final userId = utf8.encode(endpoint.username);
    final address = InternetAddress.tryParse(targetHost);
    if (address != null && address.type == InternetAddressType.IPv6) {
      throw const SocketException('SOCKS4/4a does not support IPv6 destinations');
    }
    if (address != null && address.type == InternetAddressType.IPv4) {
      socket.add([0x04, 0x01, targetPort >> 8, targetPort & 0xff, ...address.rawAddress, ...userId, 0x00]);
    } else {
      final hostBytes = utf8.encode(targetHost);
      if (hostBytes.isEmpty || hostBytes.length > 255) {
        throw const SocketException('Invalid SOCKS4a destination host');
      }
      socket.add([
        0x04,
        0x01,
        targetPort >> 8,
        targetPort & 0xff,
        0x00,
        0x00,
        0x00,
        0x01,
        ...userId,
        0x00,
        ...hostBytes,
        0x00,
      ]);
    }
    await socket.flush();
    final reply = await reader.readBytes(8);
    if (reply[0] != 0x00 || reply[1] != 0x5a) {
      throw SocketException('SOCKS4/4a connection failed (0x${reply[1].toRadixString(16)})');
    }
  }

  static Future<void> _socks5Connect(
    _SocketReader reader,
    Socket socket,
    ProxyEndpoint endpoint,
    String targetHost,
    int targetPort,
  ) async {
    final methods = endpoint.hasCredentials ? const [0, 2] : const [0];
    socket.add([5, methods.length, ...methods]);
    await socket.flush();
    final version = await reader.readByte();
    final method = await reader.readByte();
    if (version != 5 || method == 0xff) throw const SocketException('SOCKS5 authentication method rejected');
    if (method == 2) {
      final user = utf8.encode(endpoint.username);
      final password = utf8.encode(endpoint.password);
      if (user.isEmpty || user.length > 255 || password.length > 255) {
        throw const SocketException('Invalid SOCKS5 username or password');
      }
      socket.add([1, user.length, ...user, password.length, ...password]);
      await socket.flush();
      if (await reader.readByte() != 1 || await reader.readByte() != 0) {
        throw const SocketException('SOCKS5 authentication failed');
      }
    } else if (method != 0) {
      throw const SocketException('SOCKS5 server selected an unsupported authentication method');
    }

    final address = InternetAddress.tryParse(targetHost);
    final List<int> addressBytes;
    final int addressType;
    if (address != null && address.type == InternetAddressType.IPv4) {
      addressBytes = address.rawAddress;
      addressType = 1;
    } else if (address != null && address.type == InternetAddressType.IPv6) {
      addressBytes = address.rawAddress;
      addressType = 4;
    } else {
      addressBytes = utf8.encode(targetHost);
      if (addressBytes.isEmpty || addressBytes.length > 255) throw const SocketException('Invalid SOCKS5 destination');
      addressType = 3;
    }
    socket.add([
      5,
      1,
      0,
      addressType,
      if (addressType == 3) addressBytes.length,
      ...addressBytes,
      targetPort >> 8,
      targetPort & 0xff,
    ]);
    await socket.flush();
    final response = await reader.readBytes(4);
    if (response[0] != 5 || response[1] != 0) throw SocketException('SOCKS5 connection failed (${response[1]})');
    final boundLength = switch (response[3]) {
      1 => 4,
      4 => 16,
      3 => await reader.readByte(),
      _ => throw const SocketException('Invalid SOCKS5 response address'),
    };
    await reader.readBytes(boundLength + 2);
  }
}

class _SocketReader {
  _SocketReader(this.socket) {
    _subscription = socket.listen(
      (data) {
        if (_forwarding) {
          _output?.add(data);
        } else {
          _pending.addAll(data);
          _wake?.complete();
          _wake = null;
        }
      },
      onError: (Object error, StackTrace stack) {
        _error = error;
        _output?.addError(error, stack);
        _wake?.complete();
        _wake = null;
      },
      onDone: () {
        _closed = true;
        _output?.close();
        _wake?.complete();
        _wake = null;
      },
    );
  }

  final Socket socket;
  final List<int> _pending = [];
  late final StreamSubscription<Uint8List> _subscription;
  Completer<void>? _wake;
  StreamController<Uint8List>? _output;
  Object? _error;
  bool _closed = false;
  bool _forwarding = false;

  Future<int> readByte() async {
    while (_pending.isEmpty) {
      if (_error != null) throw _error!;
      if (_closed) throw const SocketException('Proxy closed the connection');
      final wake = _wake = Completer<void>();
      await wake.future;
    }
    return _pending.removeAt(0);
  }

  Future<List<int>> readBytes(int count) async => [for (var i = 0; i < count; i++) await readByte()];

  void pause() => _subscription.pause();

  void forwardTo(StreamController<Uint8List> output) {
    _output = output;
    _forwarding = true;
    if (_pending.isNotEmpty) {
      output.add(Uint8List.fromList(_pending));
      _pending.clear();
    }
    if (_closed) output.close();
  }

  Future<void> dispose() => _subscription.cancel();
}

class _SocksSocket extends Stream<Uint8List> implements Socket {
  _SocksSocket(this._socket, this._reader) : incoming = StreamController<Uint8List>(sync: true);

  final Socket _socket;
  final _SocketReader _reader;
  final StreamController<Uint8List> incoming;

  @override
  StreamSubscription<Uint8List> listen(
    void Function(Uint8List)? onData, {
    Function? onError,
    void Function()? onDone,
    bool? cancelOnError,
  }) => incoming.stream.listen(onData, onError: onError, onDone: onDone, cancelOnError: cancelOnError);
  @override
  Encoding get encoding => _socket.encoding;
  @override
  set encoding(Encoding value) => _socket.encoding = value;
  @override
  void add(List<int> data) => _socket.add(data);
  @override
  void addError(Object error, [StackTrace? stackTrace]) => _socket.addError(error, stackTrace);
  @override
  Future<void> addStream(Stream<List<int>> stream) => _socket.addStream(stream);
  @override
  Future<void> close() => _socket.close();
  @override
  Future<void> get done => _socket.done;
  @override
  Future<void> flush() => _socket.flush();
  @override
  void write(Object? object) => _socket.write(object);
  @override
  void writeAll(Iterable<Object?> objects, [String separator = '']) => _socket.writeAll(objects, separator);
  @override
  void writeCharCode(int charCode) => _socket.writeCharCode(charCode);
  @override
  void writeln([Object? object = '']) => _socket.writeln(object);
  @override
  void destroy() {
    incoming.close();
    _socket.destroy();
    _reader.dispose();
  }

  @override
  bool setOption(SocketOption option, bool enabled) => _socket.setOption(option, enabled);
  @override
  Uint8List getRawOption(RawSocketOption option) => _socket.getRawOption(option);
  @override
  void setRawOption(RawSocketOption option) => _socket.setRawOption(option);
  @override
  int get port => _socket.port;
  @override
  int get remotePort => _socket.remotePort;
  @override
  InternetAddress get address => _socket.address;
  @override
  InternetAddress get remoteAddress => _socket.remoteAddress;
}

Duration? parseRetryAfter(String? value, {DateTime? now}) {
  if (value == null || value.trim().isEmpty) return null;
  final seconds = int.tryParse(value.trim());
  if (seconds != null) return seconds < 0 ? Duration.zero : Duration(seconds: seconds);
  try {
    final date = HttpDate.parse(value);
    final delay = date.difference(now ?? DateTime.now().toUtc());
    return delay.isNegative ? Duration.zero : delay;
  } on FormatException {
    return null;
  } on HttpException {
    return null;
  }
}

String extractErrorMessage(String body, String? fallback) {
  try {
    final j = jsonDecode(body);
    if (j is Map) {
      final e = j['error'];
      if (e is Map && e['message'] != null) return e['message'].toString();
      if (e is String) return e;
      if (j['message'] != null) return j['message'].toString();
      if (j['detail'] != null) return j['detail'].toString();
    }
    if (j is List && j.isNotEmpty && j.first is Map) {
      final e = (j.first as Map)['error'];
      if (e is Map && e['message'] != null) return e['message'].toString();
    }
  } catch (_) {}
  final trimmed = body.trim();
  if (trimmed.isEmpty) return fallback ?? 'Request failed';
  return trimmed.length > 500 ? '${trimmed.substring(0, 500)}...' : trimmed;
}

// ------------------------------------------------------------ Work TLS / SPKI

/// Normalizes an SPKI SHA-256 pin to unpadded base64url (stripping optional
/// `sha256/` or `sha256:` prefixes and padding).
String normalizeSpkiPin(String pin) {
  var value = pin.trim();
  final lower = value.toLowerCase();
  if (lower.startsWith('sha256/') || lower.startsWith('sha256:')) {
    value = value.substring(7).trim();
  }
  return value.replaceAll('+', '-').replaceAll('/', '_').replaceAll('=', '');
}

/// Constant-time equality check between two SPKI SHA-256 pins.
bool spkiPinsEqual(String a, String b) {
  final left = normalizeSpkiPin(a);
  final right = normalizeSpkiPin(b);
  if (left.isEmpty || left.length != right.length) return false;
  var diff = 0;
  for (var i = 0; i < left.length; i++) {
    diff |= left.codeUnitAt(i) ^ right.codeUnitAt(i);
  }
  return diff == 0;
}

/// Extracts the raw DER-encoded SubjectPublicKeyInfo TLV from an X.509
/// certificate in DER format.
Uint8List extractSpkiDer(Uint8List der) {
  final cert = _readDerElement(der, 0, der.length);
  if (cert.tag != 0x30) throw const FormatException('Invalid X.509 certificate: expected outer SEQUENCE');

  final tbs = _readDerElement(der, cert.contentStart, cert.end);
  if (tbs.tag != 0x30) throw const FormatException('Invalid X.509 certificate: expected TBSCertificate SEQUENCE');

  var offset = tbs.contentStart;
  final first = _readDerElement(der, offset, tbs.end);
  // Skip optional explicit [0] version tag (present on v2/v3 certificates).
  if (first.tag == 0xa0) {
    offset = first.end;
  }

  // Skip serialNumber, signature, issuer, validity, subject (5 fields).
  for (var i = 0; i < 5; i++) {
    final field = _readDerElement(der, offset, tbs.end);
    offset = field.end;
  }

  final spki = _readDerElement(der, offset, tbs.end);
  if (spki.tag != 0x30) {
    throw const FormatException('Invalid X.509 certificate: expected SubjectPublicKeyInfo SEQUENCE');
  }
  return Uint8List.sublistView(der, spki.start, spki.end);
}

/// Extracts the SubjectPublicKeyInfo from a DER-encoded X.509 certificate and
/// returns its SHA-256 digest encoded as unpadded base64url.
String extractSpkiSha256(Uint8List der) {
  final spki = extractSpkiDer(der);
  final digest = Sha256().toSync().hashSync(spki).bytes;
  return base64UrlEncode(digest).replaceAll('=', '');
}

/// Formats an SPKI SHA-256 pin (base64url or `sha256/...`) into a concise
/// human-verifiable fingerprint such as `A1B2-C3D4-E5F6-7890`.
String formatShortFingerprint(String spkiBase64Url) {
  final normalized = normalizeSpkiPin(spkiBase64Url);
  if (normalized.isEmpty) return '';
  List<int> bytes;
  try {
    bytes = base64Url.decode(base64Url.normalize(normalized));
  } on FormatException {
    bytes = Sha256().toSync().hashSync(utf8.encode(normalized)).bytes;
  }
  final take = bytes.length < 8 ? bytes.length : 8;
  final hex = StringBuffer();
  for (var i = 0; i < take; i++) {
    hex.write(bytes[i].toRadixString(16).padLeft(2, '0').toUpperCase());
  }
  final raw = hex.toString();
  final groups = <String>[];
  for (var i = 0; i < raw.length; i += 4) {
    final end = i + 4 > raw.length ? raw.length : i + 4;
    groups.add(raw.substring(i, end));
  }
  return groups.join('-');
}

/// Creates a dedicated [HttpClient] for Work Mode HTTPS/WSS connections with
/// optional SPKI SHA-256 certificate pinning, TOFU probing, and per-node proxy
/// routing (including SOCKS5 TLS `onBadCertificate` forwarding).
HttpClient createWorkHttpClient({
  String? expectedSpkiPin,
  bool allowTofuProbe = false,
  void Function(String spkiPin)? onCertificateObserved,
  ProxyConfig? proxy,
  bool direct = false,
  Duration? connectTimeout,
}) {
  final timeout = connectTimeout ?? NetConfig.connectTimeout;
  final normalizedExpected = expectedSpkiPin == null ? '' : normalizeSpkiPin(expectedSpkiPin);
  final useCustomContext = normalizedExpected.isNotEmpty || allowTofuProbe;
  final securityContext = useCustomContext ? SecurityContext(withTrustedRoots: false) : null;

  bool handleBadCertificate(X509Certificate cert, String host, int port) {
    final String observed;
    try {
      observed = extractSpkiSha256(cert.der);
    } catch (_) {
      return false;
    }
    onCertificateObserved?.call(observed);
    if (normalizedExpected.isNotEmpty) {
      return spkiPinsEqual(observed, normalizedExpected);
    }
    return allowTofuProbe;
  }

  final hc = securityContext == null ? HttpClient() : HttpClient(context: securityContext);
  hc.connectionTimeout = timeout;
  hc.idleTimeout = const Duration(seconds: 30);
  hc.badCertificateCallback = handleBadCertificate;

  final proxyUrl = proxy?.url.trim() ?? '';
  if (proxyUrl.isNotEmpty) {
    Net._applyProxy(
      hc,
      proxyUrl,
      securityContext: securityContext,
      badCertificateCallback: handleBadCertificate,
      timeout: timeout,
    );
  } else if (direct) {
    hc.findProxy = (_) => 'DIRECT';
  }

  return hc;
}

class _DerElement {
  const _DerElement({required this.tag, required this.start, required this.contentStart, required this.end});

  final int tag;
  final int start;
  final int contentStart;
  final int end;
}

_DerElement _readDerElement(Uint8List bytes, int offset, int limit) {
  if (offset < 0 || offset >= limit) {
    throw const FormatException('Unexpected end of ASN.1 DER input');
  }
  final start = offset;
  final tag = bytes[offset++];
  if ((tag & 0x1f) == 0x1f) {
    // High-tag-number form.
    while (offset < limit && (bytes[offset] & 0x80) != 0) {
      offset++;
    }
    if (offset >= limit) throw const FormatException('Truncated ASN.1 DER tag');
    offset++;
  }
  if (offset >= limit) throw const FormatException('Truncated ASN.1 DER length');
  final firstLen = bytes[offset++];
  final int length;
  if (firstLen < 0x80) {
    length = firstLen;
  } else if (firstLen == 0x80) {
    throw const FormatException('Indefinite ASN.1 length is invalid in DER');
  } else {
    final count = firstLen & 0x7f;
    if (count > 4 || offset + count > limit) {
      throw const FormatException('Invalid ASN.1 DER length');
    }
    var acc = 0;
    for (var i = 0; i < count; i++) {
      acc = (acc << 8) | bytes[offset++];
    }
    length = acc;
  }
  final contentStart = offset;
  final end = contentStart + length;
  if (end > limit) {
    throw const FormatException('ASN.1 DER element exceeds buffer bounds');
  }
  return _DerElement(tag: tag, start: start, contentStart: contentStart, end: end);
}
