import 'dart:async';
import 'dart:io';

import 'package:http/http.dart' as http;

import 'net.dart';

/// Only the explicitly configured ZhaoHua relay is eligible. No display-name
/// matching, redirects, alternate ports or credentials in the URL.
bool isZhaohuaRelay(String value) {
  if (RegExp(r'[\s\\?#]').hasMatch(value) ||
      !RegExp(r'^https://newapi\.zhaohua\.fun(?::443)?(?:/|$)', caseSensitive: false).hasMatch(value)) {
    return false;
  }
  final uri = Uri.tryParse(value);
  return uri != null &&
      uri.scheme == 'https' &&
      uri.host == 'newapi.zhaohua.fun' &&
      uri.port == 443 &&
      uri.userInfo.isEmpty &&
      !uri.hasQuery &&
      !uri.hasFragment;
}

/// Applied only to the terminal provider failure, after the ordinary stream
/// retry has finished. Never inspect assistant text or tool results.
Duration? relayResumeDelay(Object error, int attempts) {
  if (attempts >= 3) return null;
  int? status;
  Duration? retryAfter;
  String text;
  if (error is ApiException) {
    status = error.status;
    retryAfter = error.retryAfter;
    text = '${error.message} ${error.body ?? ''}';
  } else if (error is SocketException ||
      error is TimeoutException ||
      error is HttpException ||
      error is http.ClientException) {
    text = error.toString();
  } else {
    return null;
  }
  if (text.length > 32768) return null;
  final normalized = text.replaceAll(RegExp(r'[_\s-]+'), ' ').toLowerCase();
  if (RegExp(
    r'余额|餘額|额度|額度|配额|配額|欠费|欠費|充值|扣费|钱包|资金不足|令牌不足|代币不足|费用不足|用尽|耗尽|quota|balance|credit|billing|payment|insufficient|out of funds|budget|spending|usage limit|recharge|resource exhausted|unauthori[sz]ed|forbidden|invalid (?:api )?(?:key|token|credential)|authentication|access denied|context (?:length|window)|maximum context|content (?:filter|refused)|unsupported model|model not found|abort|cancel|鉴权|认证失败|密钥无效|无权|已取消|上下文过长|内容审核',
    caseSensitive: false,
  ).hasMatch(normalized)) {
    return null;
  }
  if ({400, 401, 402, 403, 404, 405, 413, 422}.contains(status) ||
      RegExp(r'\b(?:400|401|402|403|404|405|413|422)\b').hasMatch(normalized)) {
    return null;
  }
  final explicitRate = RegExp(r'rate limit|限流|too many requests|请求过于频繁|requests per (?:minute|second)|\b[rt]pm\b')
      .hasMatch(normalized);
  if (status == 429 && !explicitRate) return null;
  final rate = status == 429 || explicitRate;
  final transient =
      error is SocketException ||
      error is TimeoutException ||
      error is HttpException ||
      error is http.ClientException ||
      {408, 500, 502, 503, 504, 520, 521, 522, 523, 524, 529}.contains(status) ||
      RegExp(
        r'\b(?:econnreset|econnrefused|etimedout|epipe|eof|timeout|timed out|overloaded|bad gateway|service unavailable|internal server error|network error|fetch failed|socket hang up|connection (?:reset|closed|lost)|stream (?:closed|interrupted|ended prematurely)|temporarily unavailable|empty response)\b|超时|网络错误|网络异常|连接(?:断开|中断|重置|失败)|响应流中断|服务(?:暂时)?不可用|服务[器端]?(?:繁忙|过载)',
      ).hasMatch(normalized);
  if (!rate && !transient) return null;
  if (retryAfter != null && (retryAfter.isNegative || retryAfter > const Duration(minutes: 5))) return null;
  final base = Duration(seconds: (rate ? 30 : 5) * (1 << attempts));
  return retryAfter != null && retryAfter > base ? retryAfter : base;
}
