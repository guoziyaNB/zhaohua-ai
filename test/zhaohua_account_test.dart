import 'dart:convert';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:mewhub/data/zhaohua_account.dart';
import 'package:mewhub/ui/widgets/common.dart';

void main() {
  final payload = {
    'display_name': '朝花用户',
    'username': 'user1',
    'avatar': '',
    'wallet': {'status': 'available', 'currency': 'CNY', 'amount': '12.340000'},
    'today': {
      'status': 'available',
      'date': '2026-12-31',
      'timezone': 'Asia/Shanghai',
      'amount_usd': '0.120000',
      'tokens': 235,
    },
  };

  test('account data uses actual billed amount and wallet currency without estimating', () {
    final account = ZhaoHuaAccount.fromJson(payload);
    expect(account.name, '朝花用户');
    expect(account.wallet, 'CNY 12.340000');
    expect(account.today, 'USD 0.120000 · 235 Token');
    expect(
      ZhaoHuaAccount.fromJson({
        ...payload,
        'today': {'status': 'unavailable'},
      }).today,
      isNull,
    );
    expect(
      () => ZhaoHuaAccount.fromJson({
        ...payload,
        'today': {...payload['today']! as Map, 'tokens': -1},
      }),
      throwsFormatException,
    );
    expect(
      () => ZhaoHuaAccount.fromJson({
        ...payload,
        'today': {...payload['today']! as Map, 'amount_usd': 'nan'},
      }),
      throwsFormatException,
    );
    final withAvatar = ZhaoHuaAccount.fromJson({...payload, 'avatar': 'https://newapi.zhaohua.fun/avatars/user1.png'});
    expect(withAvatar.avatar, 'https://newapi.zhaohua.fun/avatars/user1.png');
    for (final unsafe in [
      'http://newapi.zhaohua.fun/avatars/user1.png',
      'https://evil.example/avatar.png',
      'https://user@newapi.zhaohua.fun/avatar.png',
      'https://newapi.zhaohua.fun/avatar.png?token=secret',
    ]) {
      expect(ZhaoHuaAccount.fromJson({...payload, 'avatar': unsafe}).avatar, isEmpty);
    }
  });

  testWidgets('remote avatar uses network image while local and emoji avatars stay unchanged', (tester) async {
    await tester.pumpWidget(
      const MaterialApp(
        home: Scaffold(
          body: AvatarView(value: 'https://newapi.zhaohua.fun/avatars/user1.png', fallback: '朝花用户'),
        ),
      ),
    );
    final image = tester.widget<Image>(find.byType(Image));
    final imageProvider = image.image;
    final provider = imageProvider is ResizeImage ? imageProvider.imageProvider : imageProvider;
    expect(provider, isA<NetworkImage>());
    expect((provider as NetworkImage).url, 'https://newapi.zhaohua.fun/avatars/user1.png');
    expect(image.errorBuilder, isNotNull);

    await tester.pumpWidget(
      const MaterialApp(
        home: Scaffold(
          body: AvatarView(value: '🐱', fallback: 'ZhaoHuaBot'),
        ),
      ),
    );
    expect(find.byType(Image), findsNothing);
    expect(find.text('🐱'), findsOneWidget);

    await tester.pumpWidget(
      const MaterialApp(
        home: Scaffold(
          body: AvatarView(value: '', fallback: '朝花用户'),
        ),
      ),
    );
    expect(find.byType(Image), findsNothing);
    expect(find.text('朝'), findsOneWidget);
  });

  test('requests fixed HTTPS endpoint with bearer key, never follows redirects', () async {
    final account = await queryZhaoHuaAccount(
      'sk-test',
      send: (request) async {
        expect(request.url.toString(), zhaohuaAccountUrl);
        expect(request.followRedirects, isFalse);
        expect(request.headers['Authorization'], 'Bearer sk-test');
        return http.StreamedResponse(Stream.value(utf8.encode(jsonEncode(payload))), 200);
      },
    );
    expect(account.wallet, 'CNY 12.340000');
    expect(() => queryZhaoHuaAccount('bad\nkey', send: (_) => throw StateError('sent')), throwsFormatException);
    expect(
      () => queryZhaoHuaAccount('sk-test', send: (_) async => http.StreamedResponse(const Stream.empty(), 302)),
      throwsFormatException,
    );
  });
}
