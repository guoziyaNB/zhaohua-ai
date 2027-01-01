import 'dart:async';
import 'dart:convert';

import 'package:http/http.dart' as http;

import '../core/net.dart';
import 'provider_branding.dart';

const zhaohuaAccountUrl = 'https://newapi.zhaohua.fun/api/usage/me/today';

class ZhaoHuaAccount {
  const ZhaoHuaAccount({required this.name, required this.avatar, required this.wallet, required this.today});
  final String name;
  final String avatar;
  final String? wallet;
  final String? today;

  static String? amount(Object? raw) {
    if (raw is! Map || raw['status'] != 'available') {
      return null;
    }
    final value = raw['amount'] ?? raw['amount_usd'];
    final currency = raw['currency'] ?? (raw.containsKey('amount_usd') ? 'USD' : null);
    if (value is! String ||
        !RegExp(r'^-?\d{1,24}(?:\.\d{1,18})?$').hasMatch(value) ||
        currency is! String ||
        !{'CNY', 'USD'}.contains(currency)) {
      return null;
    }
    return '$currency $value';
  }

  factory ZhaoHuaAccount.fromJson(Object? value) {
    if (value is! Map || value['wallet'] is! Map || value['today'] is! Map) {
      throw const FormatException('account format');
    }
    final name = value['display_name'] is String && (value['display_name'] as String).trim().isNotEmpty
        ? (value['display_name'] as String).trim()
        : value['username'] is String
        ? (value['username'] as String).trim()
        : '';
    if (name.isEmpty || name.length > 80) {
      throw const FormatException('account name');
    }
    final avatar = value['avatar'] is String ? value['avatar'] as String : '';
    final avatarUri = Uri.tryParse(avatar);
    final safeAvatar =
        avatarUri != null &&
            avatarUri.scheme == 'https' &&
            avatarUri.host == zhaohuaWebsiteHost &&
            avatarUri.userInfo.isEmpty &&
            !avatarUri.hasQuery &&
            !avatarUri.hasFragment &&
            avatarUri.port == 443
        ? avatar
        : '';
    final today = value['today'] as Map;
    final day = today['date'];
    final zone = today['timezone'];
    if (today['status'] == 'available' &&
        (day is! String ||
            !RegExp(r'^\d{4}-\d\d-\d\d$').hasMatch(day) ||
            zone != 'Asia/Shanghai' ||
            today['tokens'] is! int ||
            (today['tokens'] as int) < 0)) {
      throw const FormatException('usage format');
    }
    final price = amount(today);
    final tokens = today['tokens'];
    if (today['status'] == 'available' && price == null) {
      throw const FormatException('usage amount');
    }
    return ZhaoHuaAccount(
      name: name,
      avatar: safeAvatar,
      wallet: amount(value['wallet']),
      today: price == null ? null : '$price · ${tokens as int} Token',
    );
  }
}

Future<ZhaoHuaAccount> queryZhaoHuaAccount(
  String key, {
  String? providerId,
  Future<http.StreamedResponse> Function(http.BaseRequest)? send,
}) async {
  final trimmed = key.trim();
  if (!RegExp(r'^[\x21-\x7e]{1,2048}$').hasMatch(trimmed)) {
    throw const FormatException('invalid key');
  }
  final cancel = CancelToken();
  final req = http.AbortableRequest('GET', Uri.parse(zhaohuaAccountUrl), abortTrigger: cancel.future)
    ..followRedirects = false
    ..headers.addAll({'Authorization': 'Bearer $trimmed', 'Accept': 'application/json', 'Cache-Control': 'no-store'});
  try {
    final response =
        await (send?.call(req) ?? Net.sendRaw(req, providerId: providerId, timeout: const Duration(seconds: 12)))
            .timeout(const Duration(seconds: 12));
    if (response.statusCode != 200) {
      throw const FormatException('account unavailable');
    }
    final bytes = <int>[];
    await for (final chunk in response.stream.timeout(const Duration(seconds: 12))) {
      if (bytes.length + chunk.length > 32768) {
        throw const FormatException('oversized account');
      }
      bytes.addAll(chunk);
    }
    return ZhaoHuaAccount.fromJson(jsonDecode(utf8.decode(bytes)));
  } finally {
    cancel.cancel();
  }
}
