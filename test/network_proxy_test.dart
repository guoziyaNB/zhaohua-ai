import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:flutter/material.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:mewhub/core/i18n.dart';
import 'package:mewhub/core/net.dart';
import 'package:mewhub/core/paths.dart';
import 'package:mewhub/data/proxy_config.dart';
import 'package:mewhub/data/settings.dart';
import 'package:mewhub/state/settings_store.dart';
import 'package:mewhub/ui/pages/misc_settings.dart';
import 'package:mewhub/ui/settings/provider_detail_page.dart';
import 'package:mewhub/ui/theme.dart';
import 'package:provider/provider.dart';

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();

  tearDown(() {
    NetConfig.proxy = '';
    NetConfig.providerProxies = {};
    Net.reconfigure();
  });

  group('ProxyEndpoint', () {
    test('accepts HTTP, HTTPS, SOCKS5/5h, SOCKS4/4a URLs, IPv6, and legacy host:port', () {
      final http = ProxyEndpoint.parse('user:p%40ss@proxy.example:8080');
      final https = ProxyEndpoint.parse('https://alice:s%3Aecret@tls-proxy.example');
      final socks = ProxyEndpoint.parse('socks5://user:pass@127.0.0.1:1080');
      final socks5h = ProxyEndpoint.parse('socks5h://[::1]:1081');
      final socks4 = ProxyEndpoint.parse('socks4://user@127.0.0.1');
      final socks4a = ProxyEndpoint.parse('socks4a://bob@127.0.0.1:1088');
      final legacy = ProxyEndpoint.parse('127.0.0.1:7890');

      expect(http.protocol, ProxyProtocol.http);
      expect(http.username, 'user');
      expect(http.password, 'p@ss');
      expect(http.schemeLabel, 'HTTP');

      expect(https.protocol, ProxyProtocol.https);
      expect(https.port, 443);
      expect(https.username, 'alice');
      expect(https.password, 's:ecret');
      expect(https.schemeLabel, 'HTTPS');

      expect(socks.protocol, ProxyProtocol.socks5);
      expect(socks.node, '127.0.0.1:1080');
      expect(socks.schemeLabel, 'SOCKS5');

      expect(socks5h.protocol, ProxyProtocol.socks5);
      expect(socks5h.host, '::1');
      expect(socks5h.port, 1081);
      expect(socks5h.node, '[::1]:1081');
      expect(socks5h.schemeLabel, 'SOCKS5H');

      expect(socks4.protocol, ProxyProtocol.socks4);
      expect(socks4.port, 1080);
      expect(socks4.username, 'user');
      expect(socks4.schemeLabel, 'SOCKS4');

      expect(socks4a.protocol, ProxyProtocol.socks4);
      expect(socks4a.port, 1088);
      expect(socks4a.username, 'bob');
      expect(socks4a.schemeLabel, 'SOCKS4A');

      expect(legacy.port, 7890);
      expect(ProxyConfig(name: '', url: 'socks5://127.0.0.1:1080').displayName, '127.0.0.1:1080');
    });

    test('rejects unsupported schemes and proxy paths', () {
      expect(() => ProxyEndpoint.parse('ftp://proxy.example:21'), throwsFormatException);
      expect(() => ProxyEndpoint.parse('http://proxy.example:8080/path'), throwsFormatException);
    });
  });

  test('provider proxy selection round-trips with settings', () {
    final initial = AppSettings.initial();
    final proxy = ProxyConfig(id: 'proxy-1', name: 'Tokyo', url: 'socks5://127.0.0.1:1080');
    final provider = initial.providers.first.copyWith(proxyId: proxy.id);
    final settings = initial.copyWith(proxies: [proxy], defaultProxyId: proxy.id, providers: [provider]);
    final restored = AppSettings.fromJson(jsonDecode(jsonEncode(settings.toJson())) as Map<String, dynamic>);

    expect(restored.defaultProxyId, proxy.id);
    expect(restored.proxies.single.url, proxy.url);
    expect(restored.providers.single.proxyId, proxy.id);
  });

  test('provider requests use their assigned HTTP proxy and other requests use the default', () async {
    await _realHttp(() async {
      final defaultProxy = await _FakeHttpProxy.start('default');
      final providerProxy = await _FakeHttpProxy.start('provider');
      addTearDown(defaultProxy.close);
      addTearDown(providerProxy.close);
      NetConfig.proxy = defaultProxy.url;
      NetConfig.providerProxies = {'p1': providerProxy.url};
      Net.reconfigure();

      expect(await Net.text('GET', Uri.parse('http://target.invalid/default')), 'default');
      expect(await Net.text('GET', Uri.parse('http://target.invalid/provider'), providerId: 'p1'), 'provider');
      expect(defaultProxy.paths, ['/default']);
      expect(providerProxy.paths, ['/provider']);
    });
  });

  test('HTTP proxy authentication respects the proxy challenge realm', () async {
    await _realHttp(() async {
      final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
      final authHeaders = <String?>[];
      server.listen((request) async {
        final authorization = request.headers.value(HttpHeaders.proxyAuthorizationHeader);
        authHeaders.add(authorization);
        if (authorization == 'Basic ${base64Encode(utf8.encode('proxy-user:proxy-pass'))}') {
          request.response.write('authenticated');
        } else {
          request.response.statusCode = HttpStatus.proxyAuthenticationRequired;
          request.response.headers.set(HttpHeaders.proxyAuthenticateHeader, 'Basic realm="fixture"');
        }
        await request.response.close();
      });
      addTearDown(() => server.close(force: true));
      NetConfig.proxy = 'http://proxy-user:proxy-pass@127.0.0.1:${server.port}';
      Net.reconfigure();

      expect(await Net.text('GET', Uri.parse('http://target.invalid/auth')), 'authenticated');
      expect(authHeaders, [null, 'Basic ${base64Encode(utf8.encode('proxy-user:proxy-pass'))}']);
    });
  });

  test('SOCKS5 client tunnels an HTTP request through the selected proxy', () async {
    await _realHttp(() async {
      final target = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
      target.listen((request) async {
        request.response.write('through-socks');
        await request.response.close();
      });
      addTearDown(() => target.close(force: true));

      final proxy = await ServerSocket.bind(InternetAddress.loopbackIPv4, 0);
      final requests = <String>[];
      proxy.listen((client) async {
        try {
          final reader = _SocketBuffer(client);
          final greeting = await reader.readBytes(2);
          await reader.readBytes(greeting[1]);
          client.add([5, 0]);
          await client.flush();

          final header = await reader.readBytes(4);
          final host = switch (header[3]) {
            1 => InternetAddress.fromRawAddress(Uint8List.fromList(await reader.readBytes(4))).address,
            4 => InternetAddress.fromRawAddress(Uint8List.fromList(await reader.readBytes(16))).address,
            3 => utf8.decode(await reader.readBytes((await reader.readBytes(1)).single)),
            _ => throw StateError('Unexpected SOCKS address type ${header[3]}'),
          };
          final portBytes = await reader.readBytes(2);
          final port = portBytes[0] * 256 + portBytes[1];
          requests.add('$host:$port');
          final upstream = await Socket.connect(host, port);
          client.add([5, 0, 0, 1, 127, 0, 0, 1, 0, 0]);
          await client.flush();
          reader.forwardTo(upstream);
          upstream.listen(client.add, onError: (Object _, StackTrace _) => client.destroy(), onDone: client.close);
        } catch (_) {
          client.destroy();
        }
      });
      addTearDown(() => proxy.close());
      NetConfig.proxy = 'socks5://127.0.0.1:${proxy.port}';
      Net.reconfigure();

      final body = await Net.text('GET', Uri.parse('http://127.0.0.1:${target.port}/hello'));
      expect(body, 'through-socks');
      expect(requests, ['127.0.0.1:${target.port}']);
    });
  });

  test('proxy probe measures a successful HTTP CONNECT tunnel', () async {
    final proxy = await ServerSocket.bind(InternetAddress.loopbackIPv4, 0);
    final requests = <String>[];
    proxy.listen((socket) async {
      final lines = socket.cast<List<int>>().transform(utf8.decoder).transform(const LineSplitter());
      requests.add(await lines.first);
      socket.write('HTTP/1.1 200 Connection Established\r\n\r\n');
      await socket.flush();
    });
    addTearDown(() => proxy.close());

    final elapsed = await Net.probeProxy('http://127.0.0.1:${proxy.port}', timeout: const Duration(seconds: 2));
    expect(elapsed.inMicroseconds, greaterThanOrEqualTo(0));
    expect(requests, ['CONNECT example.com:443 HTTP/1.1']);
  });

  test('authenticated SOCKS5 proxy tunnels HTTPS with certificate verification', () async {
    await _realHttp(() async {
      const certificate = 'test/fixtures/proxy_tls/cert.pem';
      SecurityContext.defaultContext.setTrustedCertificates(certificate);
      final context = SecurityContext()
        ..useCertificateChain(certificate)
        ..usePrivateKey('test/fixtures/proxy_tls/key.pem');
      final target = await HttpServer.bindSecure(InternetAddress.loopbackIPv4, 0, context);
      target.listen((request) async {
        request.response.write('authenticated-https');
        await request.response.close();
      });
      addTearDown(() => target.close(force: true));
      final proxy = await ServerSocket.bind(InternetAddress.loopbackIPv4, 0);
      final credentials = <String>[];
      final destinations = <String>[];
      proxy.listen((client) async {
        try {
          final reader = _SocketBuffer(client);
          final greeting = await reader.readBytes(2);
          await reader.readBytes(greeting[1]);
          client.add([5, 2]);
          await client.flush();
          final auth = await reader.readBytes(2);
          final username = utf8.decode(await reader.readBytes(auth[1]));
          final password = utf8.decode(await reader.readBytes((await reader.readBytes(1)).single));
          credentials.add('$username:$password');
          client.add([1, 0]);
          await client.flush();
          final header = await reader.readBytes(4);
          final host = switch (header[3]) {
            1 => InternetAddress.fromRawAddress(Uint8List.fromList(await reader.readBytes(4))).address,
            3 => utf8.decode(await reader.readBytes((await reader.readBytes(1)).single)),
            _ => throw StateError('Unexpected address type'),
          };
          final port = await reader.readBytes(2);
          destinations.add('$host:${port[0] * 256 + port[1]}');
          final upstream = await Socket.connect(InternetAddress.loopbackIPv4, target.port);
          client.add([5, 0, 0, 1, 127, 0, 0, 1, 0, 0]);
          await client.flush();
          reader.forwardTo(upstream);
          upstream.listen(client.add, onError: (Object _, StackTrace _) => client.destroy(), onDone: client.close);
        } catch (_) {
          client.destroy();
        }
      });
      addTearDown(() => proxy.close());
      NetConfig.providerProxies = {'tls-provider': 'socks5://user:p%40ss@127.0.0.1:${proxy.port}'};
      Net.reconfigure();
      final body = await Net.text(
        'GET',
        Uri.parse('https://localhost:${target.port}/models'),
        providerId: 'tls-provider',
      ).timeout(const Duration(seconds: 10));
      expect(body, 'authenticated-https');
      expect(credentials, ['user:p@ss']);
      expect(destinations, ['localhost:${target.port}']);
    });
  });

  test('HTTPS proxy performs TLS CONNECT with Basic auth and nests inner HTTPS cleanly', () async {
    await _realHttp(() async {
      const certificate = 'test/fixtures/proxy_tls/cert.pem';
      SecurityContext.defaultContext.setTrustedCertificates(certificate);
      final context = SecurityContext()
        ..useCertificateChain(certificate)
        ..usePrivateKey('test/fixtures/proxy_tls/key.pem');
      final target = await HttpServer.bindSecure(InternetAddress.loopbackIPv4, 0, context);
      target.listen((request) async {
        request.response.write('nested-https-ok');
        await request.response.close();
      });
      addTearDown(() => target.close(force: true));

      final proxy = await SecureServerSocket.bind(InternetAddress.loopbackIPv4, 0, context);
      final connectLines = <String>[];
      final authHeaders = <String?>[];
      proxy.listen((client) async {
        try {
          final reader = _SocketBuffer(client);
          final headerText = await reader.readHttpHeaders();
          final lines = const LineSplitter().convert(headerText);
          connectLines.add(lines.first);
          String? auth;
          for (final line in lines.skip(1)) {
            if (line.toLowerCase().startsWith('proxy-authorization:')) {
              auth = line.substring(line.indexOf(':') + 1).trim();
            }
          }
          authHeaders.add(auth);
          final expectedAuth = 'Basic ${base64Encode(utf8.encode('tlsuser:tlspass'))}';
          if (auth != expectedAuth) {
            client.write('HTTP/1.1 407 Proxy Authentication Required\r\n\r\n');
            await client.flush();
            client.destroy();
            return;
          }
          final upstream = await Socket.connect(InternetAddress.loopbackIPv4, target.port);
          client.write('HTTP/1.1 200 Connection Established\r\n\r\n');
          await client.flush();
          reader.forwardTo(upstream);
          upstream.listen(client.add, onError: (Object _, StackTrace _) => client.destroy(), onDone: client.close);
        } catch (_) {
          client.destroy();
        }
      });
      addTearDown(proxy.close);

      NetConfig.providerProxies = {'https-proxy': 'https://tlsuser:tlspass@127.0.0.1:${proxy.port}'};
      Net.reconfigure();
      final body = await Net.text(
        'GET',
        Uri.parse('https://localhost:${target.port}/nested'),
        providerId: 'https-proxy',
      ).timeout(const Duration(seconds: 10));
      expect(body, 'nested-https-ok');
      expect(connectLines.first, 'CONNECT localhost:${target.port} HTTP/1.1');
      expect(authHeaders.first, 'Basic ${base64Encode(utf8.encode('tlsuser:tlspass'))}');

      final elapsed = await Net.probeProxy(
        'https://tlsuser:tlspass@127.0.0.1:${proxy.port}',
        timeout: const Duration(seconds: 5),
      );
      expect(elapsed.inMicroseconds, greaterThanOrEqualTo(0));
      expect(connectLines.last, 'CONNECT example.com:443 HTTP/1.1');
    });
  });

  test('SOCKS5h proxy sends ATYP=0x03 for remote domain resolution', () async {
    await _realHttp(() async {
      final target = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
      target.listen((request) async {
        request.response.write('through-socks5h');
        await request.response.close();
      });
      addTearDown(() => target.close(force: true));

      final proxy = await ServerSocket.bind(InternetAddress.loopbackIPv4, 0);
      final atypValues = <int>[];
      final destinations = <String>[];
      proxy.listen((client) async {
        try {
          final reader = _SocketBuffer(client);
          final greeting = await reader.readBytes(2);
          await reader.readBytes(greeting[1]);
          client.add([5, 0]);
          await client.flush();
          final header = await reader.readBytes(4);
          atypValues.add(header[3]);
          final hostLen = (await reader.readBytes(1)).single;
          final host = utf8.decode(await reader.readBytes(hostLen));
          final portBytes = await reader.readBytes(2);
          final port = portBytes[0] * 256 + portBytes[1];
          destinations.add('$host:$port');
          final upstream = await Socket.connect(InternetAddress.loopbackIPv4, target.port);
          client.add([5, 0, 0, 1, 127, 0, 0, 1, 0, 0]);
          await client.flush();
          reader.forwardTo(upstream);
          upstream.listen(client.add, onError: (Object _, StackTrace _) => client.destroy(), onDone: client.close);
        } catch (_) {
          client.destroy();
        }
      });
      addTearDown(proxy.close);

      NetConfig.proxy = 'socks5h://127.0.0.1:${proxy.port}';
      Net.reconfigure();
      final body = await Net.text('GET', Uri.parse('http://localhost:${target.port}/remote-dns'));
      expect(body, 'through-socks5h');
      expect(atypValues, [3]);
      expect(destinations, ['localhost:${target.port}']);
    });
  });

  test('SOCKS4 and SOCKS4a proxies tunnel IPv4 and domain requests and support probing', () async {
    await _realHttp(() async {
      final target = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
      target.listen((request) async {
        request.response.write('through-socks4');
        await request.response.close();
      });
      addTearDown(() => target.close(force: true));

      final proxy = await ServerSocket.bind(InternetAddress.loopbackIPv4, 0);
      final recorded = <({List<int> dstIp, String userId, String? domain, int port})>[];
      proxy.listen((client) async {
        try {
          final reader = _SocketBuffer(client);
          final header = await reader.readBytes(8);
          expect(header[0], 0x04);
          expect(header[1], 0x01);
          final port = header[2] * 256 + header[3];
          final dstIp = header.sublist(4, 8);
          final userId = await reader.readNullTerminated();
          String? domain;
          if (dstIp[0] == 0 && dstIp[1] == 0 && dstIp[2] == 0 && dstIp[3] != 0) {
            domain = await reader.readNullTerminated();
          }
          recorded.add((dstIp: dstIp, userId: userId, domain: domain, port: port));
          client.add([0x00, 0x5a, 0x00, 0x00, 127, 0, 0, 1]);
          await client.flush();
          if (domain == 'example.com' && port == 443) {
            return;
          }
          final upstream = await Socket.connect(InternetAddress.loopbackIPv4, target.port);
          reader.forwardTo(upstream);
          upstream.listen(client.add, onError: (Object _, StackTrace _) => client.destroy(), onDone: client.close);
        } catch (_) {
          client.destroy();
        }
      });
      addTearDown(proxy.close);

      NetConfig.proxy = 'socks4://alice@127.0.0.1:${proxy.port}';
      Net.reconfigure();
      expect(await Net.text('GET', Uri.parse('http://127.0.0.1:${target.port}/v4')), 'through-socks4');
      expect(recorded.last.dstIp, [127, 0, 0, 1]);
      expect(recorded.last.userId, 'alice');
      expect(recorded.last.domain, isNull);

      NetConfig.proxy = 'socks4a://bob@127.0.0.1:${proxy.port}';
      Net.reconfigure();
      expect(await Net.text('GET', Uri.parse('http://localhost:${target.port}/v4a')), 'through-socks4');
      expect(recorded.last.dstIp, [0, 0, 0, 1]);
      expect(recorded.last.userId, 'bob');
      expect(recorded.last.domain, 'localhost');

      final elapsed = await Net.probeProxy(
        'socks4a://bob@127.0.0.1:${proxy.port}',
        timeout: const Duration(seconds: 5),
      );
      expect(elapsed.inMicroseconds, greaterThanOrEqualTo(0));
      expect(recorded.last.domain, 'example.com');
      expect(recorded.last.port, 443);
    });
  });

  group('proxy settings UI', () {
    late Directory temp;
    late SettingsStore store;

    setUp(() async {
      temp = await Directory.systemTemp.createTemp('mewhub_proxy_test');
      AppPaths.support = temp;
      AppPaths.cache = temp;
      FlutterSecureStorage.setMockInitialValues({});
      store = await SettingsStore.load();
      store.update((settings) => settings.copyWith(language: AppLang.zh));
      await store.flush();
      I18n.apply(AppLang.zh);
    });

    tearDown(() async {
      await temp.delete(recursive: true);
    });

    Widget app(Widget page, {bool dark = false}) => ChangeNotifierProvider.value(
      value: store,
      child: MaterialApp(
        theme: dark ? MewTheme.dark(0) : MewTheme.light(0),
        home: page,
        routes: {'/settings/network/proxies': (_) => const ProxyManagerPage()},
      ),
    );

    for (final dark in [false, true]) {
      testWidgets('proxy list supports add, default, rename, and delete; dark=$dark', (tester) async {
        await tester.pumpWidget(app(const ProxyManagerPage(), dark: dark));
        await tester.pumpAndSettle();
        await tester.tap(find.byTooltip('添加代理'));
        await tester.pumpAndSettle();
        await tester.enterText(find.widgetWithText(TextFormField, '代理地址'), 'socks5://127.0.0.1:1080');
        await tester.tap(find.text('保存'));
        await tester.runAsync(store.flush);
        await tester.pumpAndSettle();
        expect(store.value.proxies.single.displayName, '127.0.0.1:1080');
        await tester.tap(find.text('127.0.0.1:1080'));
        await tester.runAsync(store.flush);
        await tester.pumpAndSettle();
        expect(store.value.defaultProxyId, store.value.proxies.single.id);
        final badge = tester.widget<Container>(
          find.ancestor(of: find.text('默认'), matching: find.byType(Container)).first,
        );
        final theme = Theme.of(tester.element(find.text('默认')));
        expect((badge.decoration! as BoxDecoration).color, theme.colorScheme.primaryContainer);
        await tester.tap(find.byTooltip('管理代理'));
        await tester.pumpAndSettle();
        await tester.tap(find.text('编辑'));
        await tester.pumpAndSettle();
        await tester.enterText(find.widgetWithText(TextFormField, '名称（可选）'), 'Tokyo');
        await tester.tap(find.text('保存'));
        await tester.runAsync(store.flush);
        await tester.pumpAndSettle();
        expect(find.text('Tokyo'), findsOneWidget);
        final proxyId = store.value.proxies.single.id;
        await tester.runAsync(() async {
          store.upsertProvider(store.value.providers.first.copyWith(proxyId: proxyId));
          await store.flush();
        });
        await tester.pump();
        await tester.tap(find.byTooltip('管理代理'));
        await tester.pumpAndSettle();
        await tester.tap(find.text('删除'));
        await tester.pumpAndSettle();
        await tester.tap(find.widgetWithText(FilledButton, '确定'));
        await tester.runAsync(store.flush);
        await tester.pumpAndSettle();
        expect(store.value.proxies, isEmpty);
        expect(store.value.defaultProxyId, isEmpty);
        expect(store.value.providers.first.proxyId, isEmpty);
        expect(find.text('还没有代理'), findsOneWidget);
        expect(tester.takeException(), isNull);
      });
    }

    testWidgets('network HTTP proxy entry opens a manageable proxy list', (tester) async {
      await tester.pumpWidget(app(const NetworkSettingsPage()));
      await tester.pumpAndSettle();
      await tester.tap(find.text('HTTP 代理'));
      await tester.pumpAndSettle();
      expect(find.text('已保存的代理'), findsOneWidget);
      expect(find.text('还没有代理'), findsOneWidget);
      expect(tester.takeException(), isNull);
    });

    testWidgets('provider can choose a saved proxy or jump to proxy settings when empty', (tester) async {
      final provider = store.value.providers.first;
      await tester.pumpWidget(app(ProviderDetailPage(providerId: provider.id)));
      await tester.pumpAndSettle();
      await tester.tap(find.text('HTTP 代理'));
      await tester.pumpAndSettle();
      expect(find.text('还没有代理'), findsOneWidget);
      await tester.tap(find.text('去设置'));
      await tester.pumpAndSettle();
      expect(find.text('已保存的代理'), findsOneWidget);
      expect(tester.takeException(), isNull);
    });

    testWidgets('provider can select a saved proxy', (tester) async {
      final provider = store.value.providers.first;
      final proxy = ProxyConfig(id: 'saved-proxy', name: 'Tokyo', url: 'socks5://127.0.0.1:1080');
      await tester.runAsync(() async {
        store.update((s) => s.copyWith(language: AppLang.zh, proxies: [proxy]));
        await store.flush();
      });
      await tester.pumpWidget(app(ProviderDetailPage(providerId: provider.id)));
      await tester.pumpAndSettle();
      await tester.scrollUntilVisible(find.text('HTTP 代理'), 300, scrollable: find.byType(Scrollable).first);
      await tester.tap(find.text('HTTP 代理'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Tokyo').last);
      await tester.runAsync(store.flush);
      await tester.pump();
      expect(store.value.providers.firstWhere((e) => e.id == provider.id).proxyId, proxy.id);
    });
  });
}

Future<T> _realHttp<T>(Future<T> Function() action) => HttpOverrides.runWithHttpOverrides(action, _RealHttpOverrides());

class _RealHttpOverrides extends HttpOverrides {}

class _FakeHttpProxy {
  _FakeHttpProxy(this.server);

  final HttpServer server;
  final paths = <String>[];
  String get url => 'http://127.0.0.1:${server.port}';

  static Future<_FakeHttpProxy> start(String body) async {
    final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
    final proxy = _FakeHttpProxy(server);
    server.listen((request) async {
      final path = request.uri.path;
      proxy.paths.add(path);
      request.response.write(body);
      await request.response.close();
    });
    return proxy;
  }

  Future<void> close() => server.close(force: true);
}

class _SocketBuffer {
  _SocketBuffer(this.socket) {
    _subscription = socket.listen(
      (data) {
        if (_destination case final destination?) {
          destination.add(data);
        } else {
          _buffer.addAll(data);
          _ready?.complete();
          _ready = null;
        }
      },
      onDone: () {
        _ready?.complete();
        unawaited(_subscription.cancel());
      },
    );
  }

  final Socket socket;
  final _buffer = <int>[];
  late final StreamSubscription<Uint8List> _subscription;
  Completer<void>? _ready;
  Socket? _destination;

  Future<List<int>> readBytes(int length) async {
    while (_buffer.length < length) {
      final ready = _ready = Completer<void>();
      await ready.future;
    }
    return List.generate(length, (_) => _buffer.removeAt(0));
  }

  Future<String> readNullTerminated() async {
    final bytes = <int>[];
    while (true) {
      final next = (await readBytes(1)).single;
      if (next == 0) return utf8.decode(bytes);
      bytes.add(next);
    }
  }

  Future<String> readHttpHeaders() async {
    final bytes = <int>[];
    while (true) {
      bytes.add((await readBytes(1)).single);
      final len = bytes.length;
      if (len >= 4 &&
          bytes[len - 4] == 0x0d &&
          bytes[len - 3] == 0x0a &&
          bytes[len - 2] == 0x0d &&
          bytes[len - 1] == 0x0a) {
        return latin1.decode(bytes);
      }
    }
  }

  void forwardTo(Socket destination) {
    _destination = destination;
    if (_buffer.isNotEmpty) {
      destination.add(_buffer);
      _buffer.clear();
    }
  }
}
