import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:flutter/material.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:mewhub/ai/message.dart';
import 'package:mewhub/ai/provider.dart';
import 'package:mewhub/ai/provider_config.dart';
import 'package:mewhub/ai/providers/openai_responses.dart';
import 'package:mewhub/chat/chat_controller.dart';
import 'package:mewhub/core/i18n.dart';
import 'package:mewhub/core/net.dart';
import 'package:mewhub/core/paths.dart';
import 'package:mewhub/data/assistant.dart';
import 'package:mewhub/data/conversation.dart';
import 'package:mewhub/data/database.dart';
import 'package:mewhub/data/settings.dart';
import 'package:mewhub/state/settings_store.dart';
import 'package:mewhub/tools/mcp.dart';
import 'package:mewhub/ui/chat/composer.dart';
import 'package:mewhub/ui/settings/model_edit_sheet.dart';
import 'package:mewhub/ui/theme.dart';

class _MemoryDb implements AppDatabase {
  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

class _CapturedRequest {
  _CapturedRequest(this.uri, this.headers, this.body);
  final Uri uri;
  final Map<String, String> headers;
  final Map<String, dynamic> body;
}

class _ScriptedReply {
  _ScriptedReply(this.statusCode, this.body, {this.contentType = 'text/event-stream'});
  final int statusCode;
  final String body;
  final String contentType;
}

class _StubHttpOverrides extends HttpOverrides {
  _StubHttpOverrides(this.handler);
  final _ScriptedReply Function(_CapturedRequest req, int callIndex) handler;
  final List<_CapturedRequest> requests = [];

  @override
  HttpClient createHttpClient(SecurityContext? context) => _StubHttpClient(this);
}

class _StubHttpClient extends Fake implements HttpClient {
  _StubHttpClient(this._owner);
  final _StubHttpOverrides _owner;

  @override
  Duration? connectionTimeout;

  @override
  Duration idleTimeout = const Duration(seconds: 30);

  @override
  bool autoUncompress = true;

  @override
  set badCertificateCallback(bool Function(X509Certificate cert, String host, int port)? callback) {}

  @override
  set findProxy(String Function(Uri url)? f) {}

  @override
  Future<HttpClientRequest> openUrl(String method, Uri url) async => _StubHttpClientRequest(_owner, method, url);

  @override
  void close({bool force = false}) {}
}

class _StubHttpClientRequest extends Fake implements HttpClientRequest {
  _StubHttpClientRequest(this._owner, this.method, this.uri);
  final _StubHttpOverrides _owner;

  @override
  final String method;

  @override
  final Uri uri;

  @override
  bool followRedirects = true;

  @override
  int maxRedirects = 5;

  @override
  bool persistentConnection = true;

  @override
  int contentLength = -1;

  @override
  bool bufferOutput = true;

  @override
  final HttpHeaders headers = _StubHttpHeaders();

  final BytesBuilder _bytes = BytesBuilder(copy: false);

  @override
  Future<void> addStream(Stream<List<int>> stream) async {
    await for (final chunk in stream) {
      _bytes.add(chunk);
    }
  }

  @override
  void add(List<int> data) => _bytes.add(data);

  @override
  Future<void> flush() async {}

  @override
  Future<HttpClientResponse> close() async {
    final raw = utf8.decode(_bytes.takeBytes());
    final mapHeaders = <String, String>{};
    headers.forEach((name, values) => mapHeaders[name] = values.join(','));
    final captured = _CapturedRequest(uri, mapHeaders, raw.isEmpty ? {} : jsonDecode(raw) as Map<String, dynamic>);
    final index = _owner.requests.length;
    _owner.requests.add(captured);
    final reply = _owner.handler(captured, index);
    return _StubHttpClientResponse(reply);
  }
}

class _StubHttpHeaders extends Fake implements HttpHeaders {
  final Map<String, List<String>> _values = {};

  @override
  void set(String name, Object value, {bool preserveHeaderCase = false}) {
    _values[name.toLowerCase()] = [value.toString()];
  }

  @override
  void add(String name, Object value, {bool preserveHeaderCase = false}) {
    _values.putIfAbsent(name.toLowerCase(), () => []).add(value.toString());
  }

  @override
  void removeAll(String name) => _values.remove(name.toLowerCase());

  @override
  void forEach(void Function(String name, List<String> values) action) {
    _values.forEach(action);
  }

  @override
  String? value(String name) => _values[name.toLowerCase()]?.firstOrNull;

  @override
  List<String>? operator [](String name) => _values[name.toLowerCase()];

  @override
  set contentType(ContentType? type) {
    if (type == null) {
      _values.remove('content-type');
    } else {
      _values['content-type'] = [type.toString()];
    }
  }

  @override
  ContentType? get contentType {
    final raw = value('content-type');
    return raw == null ? null : ContentType.parse(raw);
  }

  @override
  set chunkedTransferEncoding(bool value) {}

  @override
  set contentLength(int value) {}

  @override
  set persistentConnection(bool value) {}
}

class _StubHttpClientResponse extends Stream<List<int>> implements HttpClientResponse {
  _StubHttpClientResponse(this._reply);
  final _ScriptedReply _reply;

  @override
  int get statusCode => _reply.statusCode;

  @override
  String get reasonPhrase => _reply.statusCode == 200 ? 'OK' : 'Bad Request';

  @override
  int get contentLength => utf8.encode(_reply.body).length;

  @override
  HttpClientResponseCompressionState get compressionState => HttpClientResponseCompressionState.notCompressed;

  @override
  bool get isRedirect => false;

  @override
  bool get persistentConnection => false;

  @override
  List<RedirectInfo> get redirects => const [];

  @override
  List<Cookie> get cookies => const [];

  @override
  X509Certificate? get certificate => null;

  @override
  HttpConnectionInfo? get connectionInfo => null;

  @override
  late final HttpHeaders headers = _StubHttpHeaders()..contentType = ContentType.parse(_reply.contentType);

  @override
  StreamSubscription<List<int>> listen(
    void Function(List<int> event)? onData, {
    Function? onError,
    void Function()? onDone,
    bool? cancelOnError,
  }) =>
      Stream<List<int>>.value(utf8.encode(_reply.body))
          .listen(onData, onError: onError, onDone: onDone, cancelOnError: cancelOnError);

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

String _responsesOkSse(String text) {
  final itemDone = jsonEncode({
    'type': 'response.output_item.done',
    'item': {'type': 'reasoning_deadline', 'id': 'rd_1'},
  });
  final clockDone = jsonEncode({
    'type': 'response.output_item.done',
    'item': {'type': 'clock_call', 'id': 'clk_1'},
  });
  final clockOutDone = jsonEncode({
    'type': 'response.output_item.done',
    'item': {'type': 'clock_call_output', 'id': 'clk_out_1'},
  });
  final reminderDone = jsonEncode({
    'type': 'response.output_item.done',
    'item': {'type': 'current_time_reminder', 'id': 'rem_1'},
  });
  final delta = jsonEncode({'type': 'response.output_text.delta', 'delta': text});
  final done = jsonEncode({
    'type': 'response.completed',
    'response': {'status': 'completed'},
  });
  return 'data: $itemDone\n\ndata: $clockDone\n\ndata: $clockOutDone\n\ndata: $reminderDone\n\n'
      'data: $delta\n\ndata: $done\n\ndata: [DONE]\n\n';
}

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();

  group('ModelConfig reasoningLevels defaults, JSON & GPT detection', () {
    test('defaults to kDefaultModelReasoningLevels, round-trips JSON, and handles legacy JSON', () {
      final defaultModel = ModelConfig(modelId: 'claude-sonnet-4-6');
      expect(defaultModel.reasoningLevels, kDefaultModelReasoningLevels);
      expect(defaultModel.effectiveReasoningLevels, [
        ReasoningLevel.low,
        ReasoningLevel.medium,
        ReasoningLevel.high,
        ReasoningLevel.xhigh,
      ]);

      final custom = ModelConfig(
        modelId: 'gpt-6.3-astra',
        displayName: 'GPT 6.3 Astra',
        abilities: {ModelAbility.tool, ModelAbility.reasoning},
        reasoningLevels: {ReasoningLevel.high, ReasoningLevel.max, ReasoningLevel.persistent},
      );
      final encoded = custom.toJson();
      expect(encoded['reasoningLevels'], ['high', 'max', 'persistent']);

      final decoded = ModelConfig.fromJson(encoded);
      expect(decoded.reasoningLevels, {ReasoningLevel.high, ReasoningLevel.max, ReasoningLevel.persistent});
      expect(decoded.effectiveReasoningLevels, [ReasoningLevel.high, ReasoningLevel.max, ReasoningLevel.persistent]);

      final legacy = ModelConfig.fromJson({'modelId': 'legacy-model', 'displayName': 'Legacy'});
      expect(legacy.reasoningLevels, kDefaultModelReasoningLevels);
      expect(legacy.effectiveReasoningLevels, [
        ReasoningLevel.low,
        ReasoningLevel.medium,
        ReasoningLevel.high,
        ReasoningLevel.xhigh,
      ]);
    });

    test('non-GPT omits persistent; GPT ids and display names include persistent after max', () {
      final nonGpt = ModelConfig(modelId: 'claude-sonnet-4-6', displayName: 'Claude Sonnet 4.6');
      expect(nonGpt.isGptModel, isFalse);
      expect(nonGpt.configurableReasoningOptions, [
        ReasoningLevel.low,
        ReasoningLevel.medium,
        ReasoningLevel.high,
        ReasoningLevel.xhigh,
        ReasoningLevel.max,
      ]);

      for (final model in [
        ModelConfig(modelId: 'gpt-6.3-astra'),
        ModelConfig(modelId: 'openai/gpt-5.6-sol'),
        ModelConfig(modelId: 'custom-gateway-model', displayName: 'GPT Custom'),
      ]) {
        expect(model.isGptModel, isTrue, reason: '${model.modelId} / ${model.displayName}');
        expect(model.configurableReasoningOptions, [
          ReasoningLevel.low,
          ReasoningLevel.medium,
          ReasoningLevel.high,
          ReasoningLevel.xhigh,
          ReasoningLevel.max,
          ReasoningLevel.persistent,
        ]);
      }
    });
  });

  group('ModelEditSheet custom controls & dynamic GPT Persistent', () {
    setUp(() {
      I18n.apply(AppLang.en);
    });

    testWidgets('uses custom switches (no FilterChip/SegmentedButton), toggles cleanly with pumpAndSettle', (
      tester,
    ) async {
      tester.view.physicalSize = const Size(412, 915);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);

      ModelConfig? saved;
      await tester.pumpWidget(
        MaterialApp(
          theme: MewTheme.light(0),
          home: Scaffold(
            body: Builder(
              builder: (ctx) => Center(
                child: ElevatedButton(
                  key: const ValueKey('open-sheet'),
                  onPressed: () async {
                    saved = await editModel(
                      ctx,
                      ModelConfig(
                        modelId: 'claude-sonnet-4-6',
                        displayName: 'Claude Sonnet 4.6',
                        abilities: {ModelAbility.tool, ModelAbility.reasoning},
                      ),
                    );
                  },
                  child: const Text('Open'),
                ),
              ),
            ),
          ),
        ),
      );
      await tester.tap(find.byKey(const ValueKey('open-sheet')));
      await tester.pumpAndSettle();

      expect(find.byType(FilterChip), findsNothing);
      expect(find.byType(SegmentedButton<ModelType>), findsNothing);

      await tester.tap(find.text('Image input'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Image output'));
      await tester.pumpAndSettle();

      await tester.tap(find.text('Save'));
      await tester.pumpAndSettle();

      expect(saved, isNotNull);
      expect(saved!.vision, isTrue);
      expect(saved!.imageOutput, isTrue);
      expect(tester.takeException(), isNull);
    });

    testWidgets('typing gpt reveals Persistent after Max; removing gpt hides it and sanitizes on save', (tester) async {
      tester.view.physicalSize = const Size(412, 915);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);

      ModelConfig? saved;
      await tester.pumpWidget(
        MaterialApp(
          theme: MewTheme.light(0),
          home: Scaffold(
            body: Builder(
              builder: (ctx) => Center(
                child: ElevatedButton(
                  key: const ValueKey('open-sheet'),
                  onPressed: () async {
                    saved = await editModel(
                      ctx,
                      ModelConfig(
                        modelId: 'claude-test',
                        displayName: 'Claude Test',
                        abilities: {ModelAbility.reasoning},
                      ),
                    );
                  },
                  child: const Text('Open'),
                ),
              ),
            ),
          ),
        ),
      );
      await tester.tap(find.byKey(const ValueKey('open-sheet')));
      await tester.pumpAndSettle();

      expect(find.byKey(const ValueKey('model-intensity-persistent')), findsNothing);

      final idField = find.byType(TextField).first;
      await tester.enterText(idField, 'gpt-6.3-astra');
      await tester.pumpAndSettle();

      final maxFinder = find.byKey(const ValueKey('model-intensity-max'));
      final persistentFinder = find.byKey(const ValueKey('model-intensity-persistent'));
      await tester.scrollUntilVisible(persistentFinder, 200, scrollable: find.byType(Scrollable).first);
      await tester.pumpAndSettle();
      expect(persistentFinder, findsOneWidget);
      final maxPos = tester.getTopLeft(maxFinder);
      final persistPos = tester.getTopLeft(persistentFinder);
      expect(persistPos.dy > maxPos.dy || (persistPos.dy == maxPos.dy && persistPos.dx > maxPos.dx), isTrue);

      // Select Persistent while model ID contains "gpt".
      await tester.tap(persistentFinder);
      await tester.pumpAndSettle();

      // Remove "gpt" from Model ID -> Persistent hides AND must be sanitized out on Save.
      await tester.scrollUntilVisible(find.text('Model ID'), -200, scrollable: find.byType(Scrollable).first);
      await tester.pumpAndSettle();
      await tester.enterText(find.byType(TextField).first, 'claude-renamed');
      await tester.pumpAndSettle();
      expect(find.byKey(const ValueKey('model-intensity-persistent')), findsNothing);

      await tester.tap(find.text('Save'));
      await tester.pumpAndSettle();
      expect(saved, isNotNull);
      expect(saved!.reasoningLevels, isNot(contains(ReasoningLevel.persistent)));
      expect(saved!.reasoningLevels, kDefaultModelReasoningLevels);
      expect(tester.takeException(), isNull);
    });

    testWidgets('Reset default restores {low, medium, high, xhigh} and last selected intensity cannot be unchecked', (
      tester,
    ) async {
      tester.view.physicalSize = const Size(412, 915);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);

      ModelConfig? saved;
      await tester.pumpWidget(
        MaterialApp(
          theme: MewTheme.light(0),
          home: Scaffold(
            body: Builder(
              builder: (ctx) => Center(
                child: ElevatedButton(
                  key: const ValueKey('open-sheet'),
                  onPressed: () async {
                    saved = await editModel(
                      ctx,
                      ModelConfig(
                        modelId: 'gpt-6.3-astra',
                        displayName: 'GPT 6.3 Astra',
                        abilities: {ModelAbility.reasoning},
                        reasoningLevels: {ReasoningLevel.high},
                      ),
                    );
                  },
                  child: const Text('Open'),
                ),
              ),
            ),
          ),
        ),
      );
      await tester.tap(find.byKey(const ValueKey('open-sheet')));
      await tester.pumpAndSettle();

      final highPill = find.byKey(const ValueKey('model-intensity-high'));
      await tester.scrollUntilVisible(highPill, 200, scrollable: find.byType(Scrollable).first);
      await Scrollable.ensureVisible(tester.element(highPill), alignment: 0.5);
      await tester.pumpAndSettle();

      // Attempt to uncheck the only remaining level (High) -> blocked.
      await tester.tap(highPill);
      await tester.pumpAndSettle();
      expect(find.text('1/6'), findsOneWidget);

      // Reset default -> restores {low, medium, high, xhigh} (4/6).
      final resetFinder = find.text('Reset default');
      await Scrollable.ensureVisible(tester.element(resetFinder), alignment: 0.5);
      await tester.pumpAndSettle();
      await tester.tap(resetFinder);
      await tester.pumpAndSettle();
      expect(find.text('4/6'), findsOneWidget);

      await tester.tap(find.text('Save'));
      await tester.pumpAndSettle();
      expect(saved, isNotNull);
      expect(saved!.reasoningLevels, kDefaultModelReasoningLevels);
      expect(tester.takeException(), isNull);
    });
  });

  group('ChatController.effectiveReasoning clamping', () {
    late Directory tmp;

    setUp(() async {
      tmp = await Directory.systemTemp.createTemp('mewhub_ctrl_reason_');
      AppPaths.support = tmp;
      AppPaths.cache = tmp;
      FlutterSecureStorage.setMockInitialValues({});
    });

    tearDown(() => tmp.delete(recursive: true));

    test('clamps persistent and max down when switching to a model without them', () async {
      final store = await SettingsStore.load();
      addTearDown(store.dispose);

      final gptPersistent = ModelConfig(
        modelId: 'gpt-6.3-astra',
        abilities: {ModelAbility.reasoning},
        reasoningLevels: {ReasoningLevel.low, ReasoningLevel.medium, ReasoningLevel.high, ReasoningLevel.persistent},
      );
      final limitedModel = ModelConfig(
        modelId: 'claude-limited',
        abilities: {ModelAbility.reasoning},
        reasoningLevels: {ReasoningLevel.low, ReasoningLevel.medium, ReasoningLevel.high},
      );
      final provider = ProviderConfig(
        id: 'prov-1',
        name: 'Gateway',
        kind: ProviderKind.openai,
        useResponsesApi: true,
        baseUrl: 'https://gateway.example.test/v1',
        apiKey: 'sk-test-dummy',
        models: [gptPersistent, limitedModel],
      );

      store.update(
        (s) => s.copyWith(
          providers: [provider],
          lastReasoning: ReasoningLevel.persistent,
          assistants: [Assistant(id: 'a1', name: 'A1', reasoning: ReasoningLevel.persistent)],
          currentAssistantId: 'a1',
        ),
      );

      final ctrlGpt = ChatController(
        store: store,
        db: _MemoryDb(),
        mcp: McpManager(),
        conversation: Conversation(id: 'c1', assistantId: 'a1', modelId: gptPersistent.id),
      );
      addTearDown(ctrlGpt.dispose);
      expect(ctrlGpt.effectiveReasoning, ReasoningLevel.persistent);

      final ctrlLimited = ChatController(
        store: store,
        db: _MemoryDb(),
        mcp: McpManager(),
        conversation: Conversation(id: 'c2', assistantId: 'a1', modelId: limitedModel.id),
      );
      addTearDown(ctrlLimited.dispose);
      expect(ctrlLimited.effectiveReasoning, ReasoningLevel.high);

      store.update((s) => s.copyWith(lastReasoning: ReasoningLevel.max));
      expect(ctrlLimited.effectiveReasoning, ReasoningLevel.high);
    });
  });

  group('Chat Composer & ReasoningSheet dynamic stops', () {
    setUp(() {
      I18n.apply(AppLang.en);
    });

    testWidgets('shows only Auto + active model enabled levels and warm Persistent stop', (tester) async {
      final gptModel = ModelConfig(
        modelId: 'gpt-6.3-astra',
        displayName: 'GPT 6.3 Astra',
        abilities: {ModelAbility.reasoning},
        reasoningLevels: {ReasoningLevel.low, ReasoningLevel.high, ReasoningLevel.persistent},
      );
      final picked = <ReasoningLevel>[];
      await tester.pumpWidget(
        MaterialApp(
          theme: MewTheme.light(0),
          home: Scaffold(
            body: ReasoningSheet(
              initial: ReasoningLevel.persistent,
              levels: gptModel.selectableReasoningLevels,
              onChanged: picked.add,
            ),
          ),
        ),
      );
      await tester.pumpAndSettle();

      expect(find.text('Auto'), findsOneWidget);
      expect(find.text('Low'), findsOneWidget);
      expect(find.text('High'), findsOneWidget);
      // Header + stop both show "Persistent".
      expect(find.text('Persistent'), findsNWidgets(2));
      expect(find.text('GPT'), findsOneWidget);
      expect(find.byIcon(Icons.all_inclusive_rounded), findsWidgets);

      expect(find.text('Medium'), findsNothing);
      expect(find.text('XHigh'), findsNothing);
      expect(find.text('Max'), findsNothing);

      final slider = tester.widget<Slider>(find.byType(Slider));
      expect(slider.max, 3);
      expect(slider.divisions, 3);

      await tester.tap(find.text('Low'));
      await tester.pumpAndSettle();
      expect(picked, [ReasoningLevel.low]);
      expect(tester.takeException(), isNull);
    });

    testWidgets('Composer opens ReasoningSheet scoped to availableReasoningLevels', (tester) async {
      final model = ModelConfig(
        modelId: 'claude-compact',
        abilities: {ModelAbility.reasoning},
        reasoningLevels: {ReasoningLevel.low, ReasoningLevel.high},
      );
      await tester.pumpWidget(
        MaterialApp(
          theme: MewTheme.light(0),
          home: Scaffold(
            body: Align(
              alignment: Alignment.bottomCenter,
              child: Composer(
                settings: AppSettings.fromJson(const {}),
                generating: false,
                onSend: (_) async {},
                onStop: () {},
                modelLabel: 'claude-compact',
                providerLabel: 'Gateway',
                onPickModel: () {},
                searchEnabled: false,
                onToggleSearch: () {},
                reasoning: ReasoningLevel.high,
                onReasoning: (_) {},
                availableReasoningLevels: model.selectableReasoningLevels,
                supportsReasoning: true,
                supportsVision: false,
                onCompress: () {},
              ),
            ),
          ),
        ),
      );
      await tester.pumpAndSettle();

      await tester.tap(find.text('High'));
      await tester.pumpAndSettle();

      expect(find.text('Auto'), findsOneWidget);
      expect(find.text('Low'), findsOneWidget);
      expect(find.text('Medium'), findsNothing);
      expect(find.text('XHigh'), findsNothing);
      expect(find.text('Max'), findsNothing);
      expect(find.text('Persistent'), findsNothing);
      expect(tester.takeException(), isNull);
    });
  });

  group('OpenAiResponsesProvider persistent reasoning & clock tool handling', () {
    late HttpOverrides? prevOverrides;

    setUp(() {
      prevOverrides = HttpOverrides.current;
    });

    tearDown(() {
      HttpOverrides.global = prevOverrides;
      Net.reconfigure();
    });

    final gptModel = ModelConfig(
      modelId: 'gpt-6.3-astra',
      displayName: 'GPT 6.3 Astra',
      abilities: {ModelAbility.tool, ModelAbility.reasoning},
      reasoningLevels: {
        ReasoningLevel.low,
        ReasoningLevel.medium,
        ReasoningLevel.high,
        ReasoningLevel.max,
        ReasoningLevel.persistent,
      },
    );

    test('formats persistent deadline without effort and omits clock on non-api.openai.com gateways', () async {
      final stub = _StubHttpOverrides((_, _) => _ScriptedReply(200, _responsesOkSse('ok')));
      HttpOverrides.global = stub;
      Net.reconfigure();

      final provider = OpenAiResponsesProvider(
        ProviderConfig(
          id: 'gw',
          name: 'Gateway',
          kind: ProviderKind.openai,
          useResponsesApi: true,
          baseUrl: 'https://gateway.example.test/v1',
          apiKey: 'sk-dummy',
        ),
      );
      final chunks = await provider.stream([
        ChatMessage.text(Role.user, 'hello'),
      ], GenerationParams(model: gptModel, reasoning: ReasoningLevel.persistent)).toList();

      expect(chunks.whereType<TextDelta>().map((c) => c.text).join(), 'ok');
      expect(stub.requests, hasLength(1));
      final body = stub.requests.single.body;
      expect(body['reasoning'], {
        'experimental': {
          'persistent': {'deadline': '24h'},
        },
        'summary': 'auto',
      });
      expect((body['reasoning'] as Map).containsKey('effort'), isFalse);
      final tools = body['tools'] as List<dynamic>?;
      expect(tools == null || tools.every((t) => (t as Map)['type'] != 'clock'), isTrue);
    });

    test('attaches clock tool on api.openai.com and retries stripping clock on HTTP 400', () async {
      final stub = _StubHttpOverrides((_, callIndex) {
        if (callIndex == 0) {
          return _ScriptedReply(
            400,
            jsonEncode({
              'error': {'message': 'Unsupported tool type: clock', 'code': 'unsupported_tool_type'},
            }),
            contentType: 'application/json',
          );
        }
        return _ScriptedReply(200, _responsesOkSse('after-strip'));
      });
      HttpOverrides.global = stub;
      Net.reconfigure();

      final provider = OpenAiResponsesProvider(
        ProviderConfig(
          id: 'oa',
          name: 'OpenAI',
          kind: ProviderKind.openai,
          useResponsesApi: true,
          baseUrl: 'https://api.openai.com/v1',
          apiKey: 'sk-dummy',
        ),
      );
      final chunks = await provider.stream([
        ChatMessage.text(Role.user, 'hello'),
      ], GenerationParams(model: gptModel, reasoning: ReasoningLevel.persistent)).toList();

      expect(chunks.whereType<TextDelta>().map((c) => c.text).join(), 'after-strip');
      expect(stub.requests, hasLength(2));
      final firstTools = stub.requests[0].body['tools'] as List<dynamic>;
      expect(firstTools.any((t) => (t as Map)['type'] == 'clock'), isTrue);
      final secondTools = stub.requests[1].body['tools'] as List<dynamic>?;
      expect(secondTools == null || secondTools.every((t) => (t as Map)['type'] != 'clock'), isTrue);
      expect(stub.requests[1].body['reasoning'], {
        'experimental': {
          'persistent': {'deadline': '24h'},
        },
        'summary': 'auto',
      });
    });

    test('steps persistent down to max on HTTP 400 rejecting persistent reasoning', () async {
      final stub = _StubHttpOverrides((_, callIndex) {
        if (callIndex == 0) {
          return _ScriptedReply(
            400,
            jsonEncode({
              'error': {'message': 'Unknown parameter: reasoning.experimental.persistent'},
            }),
            contentType: 'application/json',
          );
        }
        return _ScriptedReply(200, _responsesOkSse('fallback-max'));
      });
      HttpOverrides.global = stub;
      Net.reconfigure();

      final provider = OpenAiResponsesProvider(
        ProviderConfig(
          id: 'oa',
          name: 'OpenAI',
          kind: ProviderKind.openai,
          useResponsesApi: true,
          baseUrl: 'https://api.openai.com/v1',
          apiKey: 'sk-dummy',
        ),
      );
      final chunks = await provider.stream([
        ChatMessage.text(Role.user, 'hello'),
      ], GenerationParams(model: gptModel, reasoning: ReasoningLevel.persistent)).toList();

      expect(chunks.whereType<TextDelta>().map((c) => c.text).join(), 'fallback-max');
      expect(stub.requests, hasLength(2));
      expect(stub.requests[1].body['reasoning'], {'effort': 'max', 'summary': 'auto'});
      final secondTools = stub.requests[1].body['tools'] as List<dynamic>?;
      expect(secondTools == null || secondTools.every((t) => (t as Map)['type'] != 'clock'), isTrue);
    });

    test('steps persistent down to max on HTTP 400 unsupported_tool_type when no clock tool was sent', () async {
      final stub = _StubHttpOverrides((_, callIndex) {
        if (callIndex == 0) {
          return _ScriptedReply(
            400,
            jsonEncode({
              'error': {
                'code': 'unsupported_tool_type',
                'message': 'The selected model or endpoint does not support this tool type. Check the tool definitions and endpoint capabilities.',
                'type': 'invalid_request_error',
              },
            }),
            contentType: 'application/json',
          );
        }
        return _ScriptedReply(200, _responsesOkSse('gateway-fallback-max'));
      });
      HttpOverrides.global = stub;
      Net.reconfigure();

      final provider = OpenAiResponsesProvider(
        ProviderConfig(
          id: 'gw',
          name: 'Gateway',
          kind: ProviderKind.openai,
          useResponsesApi: true,
          baseUrl: 'https://gateway.example.test/v1',
          apiKey: 'sk-dummy',
        ),
      );
      final chunks = await provider.stream([
        ChatMessage.text(Role.user, 'hello'),
      ], GenerationParams(model: gptModel, reasoning: ReasoningLevel.persistent)).toList();

      expect(chunks.whereType<TextDelta>().map((c) => c.text).join(), 'gateway-fallback-max');
      expect(stub.requests, hasLength(2));
      final firstTools = stub.requests[0].body['tools'] as List<dynamic>?;
      expect(firstTools == null || firstTools.every((t) => (t as Map)['type'] != 'clock'), isTrue);
      expect(stub.requests[1].body['reasoning'], {'effort': 'max', 'summary': 'auto'});
    });
  });
}
