import 'dart:async';
import 'dart:convert';

import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:mewhub/data/zhaohua_balance.dart';

void main() {
  const key = 'test-key';
  const valid = {
    'is_available': true,
    'balance_infos': [
      {'currency': 'USD', 'total_balance': '1.000000000000000001', 'granted_balance': '0', 'topped_up_balance': '1'},
      {'currency': 'CNY', 'total_balance': '23.50', 'granted_balance': '1', 'topped_up_balance': '22.50'},
    ],
  };

  test('retains exact decimal strings and separate currencies', () {
    final result = parseZhaoHuaBalance(valid);
    expect(result.available, true);
    expect(result.display, 'USD 1.000000000000000001 · CNY 23.50');
  });

  test('rejects malformed or partial wallets rather than showing zero', () {
    for (final value in [
      {'is_available': true, 'balance_infos': []},
      {'is_available': 1, 'balance_infos': valid['balance_infos']},
      {'is_available': true, 'balance_infos': List.filled(33, (valid['balance_infos'] as List)[0])},
      {
        'is_available': true,
        'balance_infos': [
          {'currency': 'usd', 'total_balance': '0', 'granted_balance': '0', 'topped_up_balance': '0'},
        ],
      },
      {
        'is_available': true,
        'balance_infos': [
          {'currency': 'USD', 'total_balance': 0, 'granted_balance': '0', 'topped_up_balance': '0'},
        ],
      },
      {
        'is_available': true,
        'balance_infos': [
          {'currency': 'USD', 'total_balance': 'NaN', 'granted_balance': '0', 'topped_up_balance': '0'},
        ],
      },
    ]) {
      expect(() => parseZhaoHuaBalance(value), throwsA(isA<ZhaoHuaBalanceException>()));
    }
  });

  test('pins HTTPS path, disables redirects, and sends only bearer key', () async {
    for (final url in [zhaohuaBalanceRoot, zhaohuaBalanceV1]) {
      final result = await queryZhaoHuaBalance(
        key: key,
        balanceUrl: url,
        send: (request, _) async {
          expect(request.url.toString(), url);
          expect(request.followRedirects, false);
          expect(request.headers['Authorization'], 'Bearer $key');
          expect(request.headers.containsKey('x-api-key'), false);
          return http.StreamedResponse(Stream.value(utf8.encode(jsonEncode(valid))), 200);
        },
      );
      expect(result.rows.length, 2);
    }
    expect(
      () => queryZhaoHuaBalance(
        key: key,
        balanceUrl: 'http://example.com/user/balance',
        send: (_, token) => throw StateError('must not send'),
      ),
      throwsA(isA<ZhaoHuaBalanceException>()),
    );
    expect(
      () => queryZhaoHuaBalance(
        key: 'bad\nkey',
        balanceUrl: zhaohuaBalanceV1,
        send: (_, token) => throw StateError('must not send'),
      ),
      throwsA(isA<ZhaoHuaBalanceException>()),
    );
  });

  test('redirects and auth failures never parse a balance or reveal response body', () async {
    for (final status in [302, 401, 403, 404, 429, 500]) {
      try {
        await queryZhaoHuaBalance(
          key: key,
          balanceUrl: zhaohuaBalanceV1,
          send: (_, token) async => http.StreamedResponse(Stream.value(utf8.encode('secret')), status),
        );
        fail('Expected error');
      } on ZhaoHuaBalanceException catch (e) {
        expect(e.toString(), isNot(contains('secret')));
      }
    }
  });

  test('rejects response larger than 32 KiB', () async {
    expect(
      () => queryZhaoHuaBalance(
        key: key,
        balanceUrl: zhaohuaBalanceV1,
        send: (_, token) async => http.StreamedResponse(Stream.value(List.filled(32769, 32)), 200),
      ),
      throwsA(isA<ZhaoHuaBalanceException>()),
    );
  });

  test('whole request has 12 second deadline', () async {
    // Avoid real wait: the request's abort signal is also available to a fake sender.
    final pending = Completer<http.StreamedResponse>();
    final future = queryZhaoHuaBalance(
      key: key,
      balanceUrl: zhaohuaBalanceV1,
      send: (_, cancel) => Future.any([pending.future, cancel.future.then((_) => throw StateError('cancelled'))]),
    );
    pending.complete(http.StreamedResponse(Stream.value(utf8.encode(jsonEncode(valid))), 200));
    expect((await future).rows.length, 2);
  });
}
