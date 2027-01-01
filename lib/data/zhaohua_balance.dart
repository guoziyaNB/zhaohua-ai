import 'dart:async';
import 'dart:convert';

import 'package:flutter/foundation.dart' show visibleForTesting;
import 'package:http/http.dart' as http;

import '../core/net.dart';

const zhaohuaBalanceRoot = 'https://newapi.zhaohua.fun/user/balance';
const zhaohuaBalanceV1 = 'https://newapi.zhaohua.fun/v1/user/balance';
const _limit = 32768;
const _deadline = Duration(seconds: 12);

Future<http.StreamedResponse> Function(http.BaseRequest request, {String? providerId, Duration? timeout})? _sendRaw =
    Net.sendRaw;

@visibleForTesting
set debugZhaoHuaBalanceSender(
  Future<http.StreamedResponse> Function(http.BaseRequest request, {String? providerId, Duration? timeout})? sender,
) => _sendRaw = sender ?? Net.sendRaw;

typedef BalanceSender = Future<http.StreamedResponse> Function(http.BaseRequest request, CancelToken cancel);

class ZhaoHuaBalanceException implements Exception {
  const ZhaoHuaBalanceException(this.code);
  final String code;
  @override
  String toString() => 'Balance query failed: $code';
}

/// A currency amount is deliberately retained as a decimal string: currencies
/// cannot be added together and parsing through double loses precision.
class ZhaoHuaBalance {
  const ZhaoHuaBalance(this.available, this.rows);
  final bool available;
  final List<ZhaoHuaBalanceRow> rows;

  String get display =>
      rows.isEmpty ? '不可用 / Unavailable' : rows.map((r) => '${r.currency} ${r.totalBalance}').join(' · ');
}

class ZhaoHuaBalanceRow {
  const ZhaoHuaBalanceRow(this.currency, this.totalBalance, this.grantedBalance, this.toppedUpBalance);
  final String currency;
  final String totalBalance;
  final String grantedBalance;
  final String toppedUpBalance;
}

ZhaoHuaBalance parseZhaoHuaBalance(Object? value) {
  if (value is! Map || value['is_available'] is! bool || value['balance_infos'] is! List) {
    throw const ZhaoHuaBalanceException('format');
  }
  final available = value['is_available'] as bool;
  final input = value['balance_infos'] as List;
  if (input.length > 32 || (available && input.isEmpty)) throw const ZhaoHuaBalanceException('format');
  final currencyPattern = RegExp(r'^[A-Z]{3}$');
  final amountPattern = RegExp(r'^-?\d{1,24}(?:\.\d{1,18})?$');
  final rows = <ZhaoHuaBalanceRow>[];
  for (final row in input) {
    if (row is! Map ||
        row['currency'] is! String ||
        !currencyPattern.hasMatch(row['currency'] as String) ||
        row['total_balance'] is! String ||
        !amountPattern.hasMatch(row['total_balance'] as String) ||
        row['granted_balance'] is! String ||
        !amountPattern.hasMatch(row['granted_balance'] as String) ||
        row['topped_up_balance'] is! String ||
        !amountPattern.hasMatch(row['topped_up_balance'] as String)) {
      throw const ZhaoHuaBalanceException('format');
    }
    rows.add(
      ZhaoHuaBalanceRow(
        row['currency'] as String,
        row['total_balance'] as String,
        row['granted_balance'] as String,
        row['topped_up_balance'] as String,
      ),
    );
  }
  return ZhaoHuaBalance(available, rows);
}

Future<ZhaoHuaBalance> queryZhaoHuaBalance({
  required String key,
  required String balanceUrl,
  String? providerId,
  BalanceSender? send,
}) async {
  final trimmed = key.trim();
  if ((balanceUrl != zhaohuaBalanceRoot && balanceUrl != zhaohuaBalanceV1) ||
      !RegExp(r'^[\x21-\x7e]{1,2048}$').hasMatch(trimmed)) {
    throw const ZhaoHuaBalanceException('invalid');
  }
  final cancel = CancelToken();
  final request = http.AbortableRequest('GET', Uri.parse(balanceUrl), abortTrigger: cancel.future)
    ..followRedirects = false
    ..headers.addAll({'Authorization': 'Bearer $trimmed', 'Accept': 'application/json', 'Cache-Control': 'no-store'});
  Future<http.StreamedResponse> defaultSend(http.BaseRequest req, CancelToken token) =>
      _sendRaw!(req, providerId: providerId, timeout: _deadline);
  try {
    return await (() async {
      final response = await (send ?? defaultSend)(request, cancel);
      if (response.statusCode < 200 || response.statusCode >= 300) {
        final code = switch (response.statusCode) {
          401 => 'auth',
          403 => 'denied',
          404 => 'path',
          429 => 'rate',
          >= 300 && < 400 => 'redirect',
          _ => 'service',
        };
        throw ZhaoHuaBalanceException(code);
      }
      final bytes = <int>[];
      await for (final chunk in response.stream) {
        if (bytes.length + chunk.length > _limit) throw const ZhaoHuaBalanceException('format');
        bytes.addAll(chunk);
      }
      try {
        return parseZhaoHuaBalance(jsonDecode(utf8.decode(bytes)));
      } on FormatException {
        throw const ZhaoHuaBalanceException('format');
      }
    })().timeout(_deadline);
  } on TimeoutException {
    throw const ZhaoHuaBalanceException('timeout');
  } on ZhaoHuaBalanceException {
    rethrow;
  } catch (_) {
    throw const ZhaoHuaBalanceException('network');
  } finally {
    cancel.cancel();
  }
}
