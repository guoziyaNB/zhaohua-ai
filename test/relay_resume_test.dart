import 'dart:async';
import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:mewhub/core/net.dart';
import 'package:mewhub/core/relay_resume.dart';

void main() {
  test('only the fixed HTTPS relay is eligible', () {
    expect(isZhaohuaRelay('https://newapi.zhaohua.fun/v1'), isTrue);
    expect(isZhaohuaRelay('https://newapi.zhaohua.fun:443/v1'), isTrue);
    for (final url in [
      'http://newapi.zhaohua.fun/v1',
      'https://newapi.zhaohua.fun.evil.test/v1',
      'https://newapi.zhaohua.fun:8443/v1',
      'https://user@newapi.zhaohua.fun/v1',
      'https://newapi.zhaohua.fun/v1?token=x',
      'https://newapi.zhaohua.fun/v1#fragment',
    ]) {
      expect(isZhaohuaRelay(url), isFalse, reason: url);
    }
  });

  test('transient errors back off no more than three continuations', () {
    final error = ApiException('bad gateway', status: 502);
    expect(relayResumeDelay(error, 0), const Duration(seconds: 5));
    expect(relayResumeDelay(error, 1), const Duration(seconds: 10));
    expect(relayResumeDelay(error, 2), const Duration(seconds: 20));
    expect(relayResumeDelay(error, 3), isNull);
    expect(relayResumeDelay(TimeoutException('timeout'), 0), const Duration(seconds: 5));
    expect(relayResumeDelay(const SocketException('connection reset'), 0), const Duration(seconds: 5));
  });

  test('explicit rate limits honor retry-after and unknown 429 fails closed', () {
    expect(relayResumeDelay(ApiException('too many requests', status: 429), 0), const Duration(seconds: 30));
    expect(
      relayResumeDelay(ApiException('rate limit', status: 429, retryAfter: const Duration(seconds: 90)), 0),
      const Duration(seconds: 90),
    );
    expect(
      relayResumeDelay(ApiException('rate limit', status: 429, retryAfter: const Duration(minutes: 6)), 0),
      isNull,
    );
    expect(relayResumeDelay(ApiException('upstream', status: 429), 0), isNull);
  });

  test('balance, permanent and ambiguous errors do not resume', () {
    for (final error in [
      ApiException('余额不足', status: 502),
      ApiException('insufficient_quota', status: 500),
      ApiException('payment required', status: 402),
      ApiException('invalid API key', status: 401),
      ApiException('unknown', status: 400),
      ApiException('content filter', status: 503),
      ApiException('done'),
    ]) {
      expect(relayResumeDelay(error, 0), isNull, reason: '$error');
    }
  });
}
