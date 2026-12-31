import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:flutter/foundation.dart';
import 'package:http/http.dart' as http;
import 'package:package_info_plus/package_info_plus.dart';
import 'package:path/path.dart' as p;
import 'package:xml/xml.dart';

import 'net.dart';
import 'paths.dart';

const latestReleaseApi = 'https://api.github.com/repos/mizaawa/mewhub/releases/latest';
const latestReleaseWebUrl = 'https://github.com/mizaawa/mewhub/releases/latest';
const releasesAtomUrl = 'https://github.com/mizaawa/mewhub/releases.atom';

final _appReleaseTagPattern = RegExp(
  r'^v?(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$',
  caseSensitive: false,
);
final _lenientVersionPattern = RegExp(
  r'^v?(\d+)(?:\.(\d+))?(?:\.(\d+))?(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$',
  caseSensitive: false,
);
final _digitsOnlyPattern = RegExp(r'^\d+$');
final _releaseTagPathPattern = RegExp(r'^/mizaawa/mewhub/releases/tag/([^/?#]+)/?$');
final _htmlCommentPattern = RegExp(r'<!--[\s\S]*?-->');
final _htmlScriptStylePattern = RegExp(r'<(script|style)\b[^>]*>[\s\S]*?</\1>', caseSensitive: false);
final _htmlTablePattern = RegExp(r'<table\b[^>]*>[\s\S]*?</table>', caseSensitive: false);
final _htmlHeadingBlockPattern = RegExp(r'<h[1-6]\b[^>]*>[\s\S]*?</h[1-6]>', caseSensitive: false);
final _htmlTagPattern = RegExp(r'<[^>]+>');
final _htmlEntityPattern = RegExp(r'&(?:#(\d+)|#x([0-9a-fA-F]+)|(amp|lt|gt|quot|apos|nbsp));');
final _downloadHeadingPattern = RegExp(
  r'^#{1,6}\s*(?:downloads?|assets?|checksums?|sha-?256|下载|安装包|校验)\b',
  caseSensitive: false,
);
final _markdownTableDividerPattern = RegExp(r'^\|?\s*:?-{2,}:?\s*(?:\|\s*:?-{2,}:?\s*)+\|?$');
final _horizontalRulePattern = RegExp(r'^(?:[-*_]\s*){3,}$');
final _bulletPrefixPattern = RegExp(r'^(?:[-*+]\s+|•\s*|\d+[.)]\s+|>\s+)');
final _markdownLinkPattern = RegExp(r'\[([^\]]+)\]\([^)]+\)');
final _markdownImagePattern = RegExp(r'!\[[^\]]*\]\([^)]+\)');
final _whitespacePattern = RegExp(r'\s+');

class ReleaseUpdate {
  const ReleaseUpdate({required this.version, required this.notes, required this.url, this.publishedAt, this.title});

  final String version;
  final String notes;
  final Uri url;
  final DateTime? publishedAt;
  final String? title;

  String get displayVersion =>
      version.startsWith('v') || version.startsWith('V') ? 'v${version.substring(1)}' : 'v$version';

  /// Extracts the first concise human-readable line from [notes].
  String get summaryLine {
    final cleaned = notes
        .replaceAll(_htmlCommentPattern, '')
        .replaceAll(_htmlScriptStylePattern, '')
        .replaceAll(_htmlTablePattern, '\n')
        .replaceAllMapped(
          _htmlHeadingBlockPattern,
          (m) => '\n# ${m.group(0)!.replaceAll(_htmlTagPattern, ' ').replaceAll(_whitespacePattern, ' ').trim()}\n',
        );
    var inCodeFence = false;
    var inDownloadSection = false;
    for (final rawLine in cleaned.split(RegExp(r'\r?\n'))) {
      var line = rawLine.trim();
      if (line.isEmpty) continue;
      if (line.startsWith('```')) {
        inCodeFence = !inCodeFence;
        continue;
      }
      if (inCodeFence) continue;
      if (line.startsWith('#')) {
        inDownloadSection = _downloadHeadingPattern.hasMatch(line);
        continue;
      }
      if (inDownloadSection) continue;
      if (_horizontalRulePattern.hasMatch(line)) continue;
      if (line.startsWith('|') || _markdownTableDividerPattern.hasMatch(line)) continue;

      line = _decodeHtmlEntities(line.replaceAll(_htmlTagPattern, ' ')).trim();
      if (line.isEmpty) continue;
      line = line.replaceAll(_markdownImagePattern, '');
      line = line.replaceAllMapped(_markdownLinkPattern, (m) => m.group(1) ?? '');
      line = line.replaceFirst(_bulletPrefixPattern, '');
      line = line.replaceAll('**', '').replaceAll('__', '').replaceAll('`', '');
      line = line.replaceAll(_whitespacePattern, ' ').trim();
      if (line.isEmpty) continue;
      if (RegExp(r'^[\p{P}\p{S}]+$', unicode: true).hasMatch(line)) continue;
      return line;
    }
    return '';
  }

  Map<String, dynamic> toJson() => {
    'version': version,
    'notes': notes,
    'url': url.toString(),
    if (publishedAt != null) 'publishedAt': publishedAt!.toUtc().toIso8601String(),
    if (title != null) 'title': title,
  };

  static ReleaseUpdate? fromJson(Map<String, dynamic> json) {
    final version = (json['version'] as String?)?.trim() ?? '';
    final rawUrl = (json['url'] as String?)?.trim() ?? '';
    final uri = Uri.tryParse(rawUrl);
    if (!isValidAppReleaseTag(version) || !_isValidReleaseUri(uri)) return null;
    final notes = json['notes'] is String ? json['notes'] as String : '';
    final rawPublished = json['publishedAt'];
    final publishedAt = rawPublished is String ? DateTime.tryParse(rawPublished) : null;
    final rawTitle = json['title'] is String ? (json['title'] as String).trim() : null;
    return ReleaseUpdate(
      version: version,
      notes: notes,
      url: uri!,
      publishedAt: publishedAt,
      title: rawTitle == null || rawTitle.isEmpty ? null : rawTitle,
    );
  }

  @override
  bool operator ==(Object other) =>
      identical(this, other) ||
      other is ReleaseUpdate &&
          other.version == version &&
          other.notes == notes &&
          other.url == url &&
          other.publishedAt?.toUtc() == publishedAt?.toUtc() &&
          other.title == title;

  @override
  int get hashCode => Object.hash(version, notes, url, publishedAt?.toUtc(), title);
}

enum ReleaseCheckStatus { updateAvailable, upToDate, notModified, failed }

class ReleaseCheckResult {
  const ReleaseCheckResult({required this.status, this.update, this.etag, this.installedVersion});

  final ReleaseCheckStatus status;
  final ReleaseUpdate? update;
  final String? etag;
  final String? installedVersion;
}

/// Validates that [tag] is a strict SemVer app release tag (rejecting `work-v*`
/// and malformed tags).
bool isValidAppReleaseTag(String tag) {
  final trimmed = tag.trim();
  if (trimmed.isEmpty) return false;
  final match = _appReleaseTagPattern.firstMatch(trimmed);
  if (match == null) return false;
  final prerelease = match.group(4);
  if (prerelease != null && prerelease.split('.').any((part) => part.isEmpty)) {
    return false;
  }
  return true;
}

/// Compares two SemVer strings on `(major, minor, patch)` and prerelease
/// precedence, ignoring build metadata (`+...`).
int compareReleaseVersions(String a, String b) {
  final first = _parseSemVer(a);
  final second = _parseSemVer(b);
  for (var i = 0; i < 3; i++) {
    final diff = first.core[i].compareTo(second.core[i]);
    if (diff != 0) return diff;
  }
  final preA = first.prerelease;
  final preB = second.prerelease;
  if (preA.isEmpty && preB.isEmpty) return 0;
  if (preA.isEmpty) return 1;
  if (preB.isEmpty) return -1;
  final count = preA.length < preB.length ? preA.length : preB.length;
  for (var i = 0; i < count; i++) {
    final idA = preA[i];
    final idB = preB[i];
    if (idA == idB) continue;
    final numA = _digitsOnlyPattern.hasMatch(idA);
    final numB = _digitsOnlyPattern.hasMatch(idB);
    if (numA && numB) {
      final cmp = _compareNumericIdentifiers(idA, idB);
      if (cmp != 0) return cmp;
      continue;
    }
    if (numA != numB) return numA ? -1 : 1;
    final cmp = idA.compareTo(idB);
    if (cmp != 0) return cmp;
  }
  return preA.length.compareTo(preB.length);
}

({List<int> core, List<String> prerelease}) _parseSemVer(String raw) {
  final trimmed = raw.trim();
  final match = _appReleaseTagPattern.firstMatch(trimmed) ?? _lenientVersionPattern.firstMatch(trimmed);
  if (match == null) return (core: const [0, 0, 0], prerelease: const []);
  final core = [
    int.tryParse(match.group(1) ?? '') ?? 0,
    int.tryParse(match.group(2) ?? '') ?? 0,
    int.tryParse(match.group(3) ?? '') ?? 0,
  ];
  final pre = match.group(4);
  final prerelease = pre == null || pre.isEmpty ? const <String>[] : pre.split('.');
  return (core: core, prerelease: prerelease);
}

int _compareNumericIdentifiers(String a, String b) {
  final normA = a.replaceFirst(RegExp(r'^0+(?=\d)'), '');
  final normB = b.replaceFirst(RegExp(r'^0+(?=\d)'), '');
  if (normA.length != normB.length) return normA.length.compareTo(normB.length);
  return normA.compareTo(normB);
}

bool _isValidReleaseUri(Uri? uri) => uri != null && uri.scheme == 'https' && uri.host.toLowerCase() == 'github.com';

String? _header(Map<String, String> headers, String name) {
  final direct = headers[name];
  if (direct != null) return direct;
  final lower = name.toLowerCase();
  for (final entry in headers.entries) {
    if (entry.key.toLowerCase() == lower) return entry.value;
  }
  return null;
}

String? _extractReleaseTagFromUri(Uri uri) {
  if (!_isValidReleaseUri(uri)) return null;
  final match = _releaseTagPathPattern.firstMatch(uri.path);
  if (match == null) return null;
  final raw = match.group(1)!;
  try {
    return Uri.decodeComponent(raw).trim();
  } catch (_) {
    return raw.trim();
  }
}

Future<void> _discardStream(http.StreamedResponse response) async {
  try {
    final sub = response.stream.listen((_) {});
    await sub.cancel();
  } catch (_) {}
}

Future<String> _loadInstalledVersion() async {
  try {
    return (await PackageInfo.fromPlatform()).version.trim();
  } catch (_) {
    return '';
  }
}

/// Checks GitHub for a newer published MewHub release using the REST API with
/// ETag support, falling back to the web redirect plus targeted Atom metadata.
Future<ReleaseCheckResult> fetchReleaseUpdate({
  http.Client? client,
  String? currentVersion,
  String? etag,
  Duration timeout = const Duration(seconds: 12),
}) async {
  var installed = currentVersion?.trim() ?? '';
  if (installed.isEmpty) {
    installed = await _loadInstalledVersion();
    if (installed.isEmpty) {
      return const ReleaseCheckResult(status: ReleaseCheckStatus.failed);
    }
  }

  Future<http.StreamedResponse> send(http.BaseRequest req, Duration limit) {
    if (client != null) {
      return client.send(req).timeout(limit);
    }
    return Net.sendRaw(req, timeout: limit);
  }

  // Primary: GitHub REST API with conditional ETag.
  try {
    final req = http.Request('GET', Uri.parse(latestReleaseApi))
      ..headers.addAll({
        'Accept': 'application/vnd.github+json',
        'User-Agent': 'MewHub',
        'X-GitHub-Api-Version': '2022-11-28',
        if (etag != null && etag.isNotEmpty) 'If-None-Match': etag,
      });
    final res = await send(req, timeout);
    final rawEtag = _header(res.headers, 'etag')?.trim();
    final respEtag = rawEtag == null || rawEtag.isEmpty ? null : rawEtag;
    if (res.statusCode == 304) {
      await _discardStream(res);
      return ReleaseCheckResult(
        status: ReleaseCheckStatus.notModified,
        etag: respEtag ?? etag,
        installedVersion: installed,
      );
    }
    if (res.statusCode == 200) {
      final bytes = await res.stream.toBytes().timeout(timeout);
      final data = jsonDecode(utf8.decode(bytes));
      if (data is Map<String, dynamic> && data['draft'] != true && data['prerelease'] != true) {
        final version = (data['tag_name'] as String?)?.trim() ?? '';
        final uri = Uri.tryParse((data['html_url'] as String?)?.trim() ?? '');
        if (isValidAppReleaseTag(version) && _isValidReleaseUri(uri)) {
          if (compareReleaseVersions(version, installed) > 0) {
            final publishedAt = data['published_at'] is String
                ? DateTime.tryParse(data['published_at'] as String)
                : null;
            final rawTitle = (data['name'] as String?)?.trim();
            final title = rawTitle == null || rawTitle.isEmpty ? null : rawTitle;
            final notes = (data['body'] as String?)?.trim() ?? '';
            return ReleaseCheckResult(
              status: ReleaseCheckStatus.updateAvailable,
              update: ReleaseUpdate(version: version, notes: notes, url: uri!, publishedAt: publishedAt, title: title),
              etag: respEtag,
              installedVersion: installed,
            );
          }
          return ReleaseCheckResult(status: ReleaseCheckStatus.upToDate, etag: respEtag, installedVersion: installed);
        }
      }
    } else {
      await _discardStream(res);
    }
  } catch (_) {
    // Fall through to web redirect fallback.
  }

  // Fallback: unauthenticated GitHub web redirect + targeted Atom enrichment.
  try {
    final webUri = Uri.parse(latestReleaseWebUrl);
    final req = http.Request('GET', webUri)
      ..followRedirects = false
      ..headers['User-Agent'] = 'MewHub';
    final res = await send(req, timeout);
    await _discardStream(res);

    String? tag;
    if (res.statusCode == 301 ||
        res.statusCode == 302 ||
        res.statusCode == 303 ||
        res.statusCode == 307 ||
        res.statusCode == 308) {
      final location = _header(res.headers, 'location')?.trim();
      if (location != null && location.isNotEmpty) {
        final resolved = webUri.resolve(location);
        tag = _extractReleaseTagFromUri(resolved);
      }
    } else if (res.statusCode == 200) {
      final finalUrl = res.request?.url;
      if (finalUrl != null) {
        tag = _extractReleaseTagFromUri(finalUrl);
      }
    }

    if (tag != null && isValidAppReleaseTag(tag)) {
      if (compareReleaseVersions(tag, installed) <= 0) {
        return ReleaseCheckResult(status: ReleaseCheckStatus.upToDate, installedVersion: installed);
      }
      final atomLimit = timeout < const Duration(seconds: 6) ? timeout : const Duration(seconds: 6);
      final atom = await _fetchAtomEntry(tag: tag, send: send, timeout: atomLimit);
      final tagUrl = Uri.parse('https://github.com/mizaawa/mewhub/releases/tag/${Uri.encodeComponent(tag)}');
      return ReleaseCheckResult(
        status: ReleaseCheckStatus.updateAvailable,
        update: ReleaseUpdate(
          version: tag,
          notes: atom?.notes ?? '',
          url: tagUrl,
          publishedAt: atom?.publishedAt,
          title: atom?.title,
        ),
        installedVersion: installed,
      );
    }
  } catch (_) {
    // Both primary and fallback failed.
  }

  return ReleaseCheckResult(status: ReleaseCheckStatus.failed, installedVersion: installed);
}

Future<({String? title, DateTime? publishedAt, String notes})?> _fetchAtomEntry({
  required String tag,
  required Future<http.StreamedResponse> Function(http.BaseRequest req, Duration limit) send,
  required Duration timeout,
}) async {
  try {
    final req = http.Request('GET', Uri.parse(releasesAtomUrl))
      ..headers.addAll(const {'Accept': 'application/atom+xml, application/xml, text/xml', 'User-Agent': 'MewHub'});
    final res = await send(req, timeout);
    if (res.statusCode != 200) {
      await _discardStream(res);
      return null;
    }
    final bytes = await res.stream.toBytes().timeout(timeout);
    final document = XmlDocument.parse(utf8.decode(bytes, allowMalformed: true));
    final suffix = '/releases/tag/$tag';
    final encodedSuffix = '/releases/tag/${Uri.encodeComponent(tag)}';
    for (final entry in document.findAllElements('entry')) {
      final matchesTag = entry.findElements('link').any((link) {
        final href = link.getAttribute('href')?.trim();
        if (href == null || href.isEmpty) return false;
        final uri = Uri.tryParse(href);
        if (uri != null) {
          final path = uri.path.endsWith('/') ? uri.path.substring(0, uri.path.length - 1) : uri.path;
          return path.endsWith(suffix) || path.endsWith(encodedSuffix);
        }
        return href.endsWith(suffix) || href.endsWith(encodedSuffix);
      });
      if (!matchesTag) continue;
      final titleEl = entry.findElements('title').firstOrNull;
      final rawTitle = titleEl?.innerText.trim();
      final title = rawTitle == null || rawTitle.isEmpty ? null : rawTitle;
      final updatedEl = entry.findElements('updated').firstOrNull;
      final publishedAt = updatedEl == null ? null : DateTime.tryParse(updatedEl.innerText.trim());
      final contentEl = entry.findElements('content').firstOrNull;
      final notes = contentEl == null ? '' : _cleanAtomHtml(contentEl.innerText);
      return (title: title, publishedAt: publishedAt, notes: notes);
    }
  } catch (_) {
    // Enrichment is strictly best-effort.
  }
  return null;
}

String _cleanAtomHtml(String html) {
  if (html.trim().isEmpty) return '';
  var text = html
      .replaceAll(_htmlCommentPattern, '')
      .replaceAll(_htmlScriptStylePattern, '')
      .replaceAll(_htmlTablePattern, '\n');
  text = text.replaceAll(RegExp(r'<br\s*/?>', caseSensitive: false), '\n');
  text = text.replaceAll(RegExp(r'<li\b[^>]*>', caseSensitive: false), '\n- ');
  text = text.replaceAll(RegExp(r'<h[1-6]\b[^>]*>', caseSensitive: false), '\n## ');
  text = text.replaceAll(RegExp(r'</(?:p|div|li|h[1-6]|tr|ul|ol|blockquote)>', caseSensitive: false), '\n');
  text = text.replaceAllMapped(
    RegExp(r'<code\b[^>]*>(.*?)</code>', caseSensitive: false, dotAll: true),
    (m) => '`${m.group(1) ?? ''}`',
  );
  text = text.replaceAllMapped(
    RegExp(r'<(?:strong|b)\b[^>]*>(.*?)</(?:strong|b)>', caseSensitive: false, dotAll: true),
    (m) => '**${m.group(1) ?? ''}**',
  );
  text = text.replaceAll(_htmlTagPattern, '');
  text = _decodeHtmlEntities(text);
  final lines = [for (final line in text.split(RegExp(r'\r?\n'))) line.trim()];
  final normalized = lines.join('\n').replaceAll(RegExp(r'\n{3,}'), '\n\n').trim();
  return normalized;
}

String _decodeHtmlEntities(String input) => input.replaceAllMapped(_htmlEntityPattern, (match) {
  final decimal = match.group(1);
  if (decimal != null) {
    final code = int.tryParse(decimal);
    if (code != null && code >= 0 && code <= 0x10ffff) return String.fromCharCode(code);
  }
  final hex = match.group(2);
  if (hex != null) {
    final code = int.tryParse(hex, radix: 16);
    if (code != null && code >= 0 && code <= 0x10ffff) return String.fromCharCode(code);
  }
  return switch (match.group(3)) {
    'amp' => '&',
    'lt' => '<',
    'gt' => '>',
    'quot' => '"',
    'apos' => "'",
    'nbsp' => ' ',
    _ => match.group(0)!,
  };
});

/// Returns a newer published release, or null when offline or already current.
Future<ReleaseUpdate?> checkForReleaseUpdate({http.Client? client, String? currentVersion}) async {
  final result = await fetchReleaseUpdate(client: client, currentVersion: currentVersion);
  return result.update;
}

/// Manages release update state, disk caching, deduplication, and cooldowns
/// without allocating any background timers.
class ReleaseUpdateController extends ChangeNotifier {
  ReleaseUpdateController({
    this._fetcher,
    Future<String> Function()? versionLoader,
    File? cacheFile,
    DateTime Function()? clock,
    this._freshTtl = const Duration(minutes: 30),
    this._failureCooldown = const Duration(seconds: 30),
  }) : _versionLoader = versionLoader ?? _loadInstalledVersion,
       _cacheFileOverride = cacheFile,
       _clock = clock ?? DateTime.now;

  static final ReleaseUpdateController shared = ReleaseUpdateController();

  final Future<ReleaseCheckResult> Function({String? etag})? _fetcher;
  final Future<String> Function() _versionLoader;
  final File? _cacheFileOverride;
  final DateTime Function() _clock;
  final Duration _freshTtl;
  final Duration _failureCooldown;

  ReleaseUpdate? _availableUpdate;
  String? _installedVersion;
  bool _versionLoadAttempted = false;
  String? _etag;
  bool _isChecking = false;
  DateTime? _lastSuccessAt;
  DateTime? _lastAttemptAt;
  ReleaseCheckStatus? _lastStatus;
  Future<void>? _initFuture;
  Future<ReleaseUpdate?>? _inFlight;
  bool _disposed = false;

  // Upstream app builds are incompatible. Skip their cache and network feed.
  bool get hasReleaseFeed => _fetcher != null;

  ReleaseUpdate? get availableUpdate => _availableUpdate;
  String? get installedVersion => _installedVersion;
  bool get isChecking => _isChecking;
  bool get hasCheckedSuccessfully => _lastSuccessAt != null;
  DateTime? get lastCheckedAt => _lastSuccessAt;
  ReleaseCheckStatus? get lastStatus => _lastStatus;

  Future<void> init() {
    if (_disposed) return Future<void>.value();
    return _initFuture ??= _runInit();
  }

  Future<void> _runInit() async {
    await _ensureInstalledVersion();
    if (_disposed || !hasReleaseFeed) return;
    final loaded = await _loadCache();
    if (_disposed) return;
    if (loaded) _notify();
    unawaited(checkIfNeeded());
  }

  Future<ReleaseUpdate?> checkIfNeeded() {
    if (_disposed || !hasReleaseFeed) return Future<ReleaseUpdate?>.value(_availableUpdate);
    final active = _inFlight;
    if (active != null) return active;
    final now = _clock();
    final lastSuccess = _lastSuccessAt;
    if (lastSuccess != null && !now.isBefore(lastSuccess) && now.difference(lastSuccess) < _freshTtl) {
      return Future<ReleaseUpdate?>.value(_availableUpdate);
    }
    final lastAttempt = _lastAttemptAt;
    if (lastAttempt != null &&
        _lastStatus == ReleaseCheckStatus.failed &&
        !now.isBefore(lastAttempt) &&
        now.difference(lastAttempt) < _failureCooldown) {
      return Future<ReleaseUpdate?>.value(_availableUpdate);
    }
    return refresh();
  }

  Future<ReleaseUpdate?> refresh({bool force = false}) {
    if (_disposed || !hasReleaseFeed) return Future<ReleaseUpdate?>.value(_availableUpdate);
    final active = _inFlight;
    if (active != null) return active;
    final future = _runRefresh(force: force);
    _inFlight = future;
    return future;
  }

  Future<ReleaseUpdate?> _runRefresh({required bool force}) async {
    _isChecking = true;
    _notify();
    try {
      await _ensureInstalledVersion();
      if (_disposed) return _availableUpdate;
      _lastAttemptAt = _clock();
      final requestEtag = force ? null : _etag;
      ReleaseCheckResult result;
      try {
        final custom = _fetcher;
        result = custom != null
            ? await custom(etag: requestEtag)
            : await fetchReleaseUpdate(currentVersion: _installedVersion, etag: requestEtag);
      } catch (_) {
        result = ReleaseCheckResult(status: ReleaseCheckStatus.failed, installedVersion: _installedVersion);
      }
      if (_disposed) return _availableUpdate;
      final resolvedVersion = result.installedVersion?.trim();
      if (resolvedVersion != null && resolvedVersion.isNotEmpty) {
        _installedVersion = resolvedVersion;
      }
      _lastStatus = result.status;
      final now = _clock();
      switch (result.status) {
        case ReleaseCheckStatus.updateAvailable:
          final update = result.update;
          if (update != null && _isNewerThanInstalled(update.version)) {
            _availableUpdate = update;
          } else {
            _availableUpdate = null;
          }
          final nextEtag = result.etag?.trim();
          _etag = nextEtag == null || nextEtag.isEmpty ? null : nextEtag;
          _lastSuccessAt = now;
          await _saveCache();
        case ReleaseCheckStatus.upToDate:
          _availableUpdate = null;
          final nextEtag = result.etag?.trim();
          _etag = nextEtag == null || nextEtag.isEmpty ? null : nextEtag;
          _lastSuccessAt = now;
          await _saveCache();
        case ReleaseCheckStatus.notModified:
          if (_availableUpdate != null && !_isNewerThanInstalled(_availableUpdate!.version)) {
            _availableUpdate = null;
          }
          final nextEtag = result.etag?.trim();
          if (nextEtag != null && nextEtag.isNotEmpty) {
            _etag = nextEtag;
          }
          _lastSuccessAt = now;
          await _saveCache();
        case ReleaseCheckStatus.failed:
          // Preserve any previously known update across transient failures.
          break;
      }
      return _availableUpdate;
    } finally {
      _isChecking = false;
      _inFlight = null;
      _notify();
    }
  }

  void onNetworkConfigChanged() {
    if (_disposed) return;
    _lastAttemptAt = null;
    unawaited(refresh(force: true));
  }

  void onAppResumed() {
    if (_disposed) return;
    unawaited(checkIfNeeded());
  }

  bool _isNewerThanInstalled(String candidateVersion) {
    final installed = _installedVersion;
    if (installed == null || installed.isEmpty) return true;
    return compareReleaseVersions(candidateVersion, installed) > 0;
  }

  Future<void> _ensureInstalledVersion() async {
    if (_versionLoadAttempted && _installedVersion != null && _installedVersion!.isNotEmpty) return;
    _versionLoadAttempted = true;
    try {
      final loaded = (await _versionLoader()).trim();
      if (loaded.isNotEmpty) _installedVersion = loaded;
    } catch (_) {
      // Fall back to null when platform info is unavailable (e.g. unit tests).
    }
  }

  File? _resolveCacheFile() {
    if (_cacheFileOverride != null) return _cacheFileOverride;
    try {
      return File(p.join(AppPaths.cache.path, 'release_update_cache.json'));
    } catch (_) {
      return null;
    }
  }

  Future<bool> _loadCache() async {
    final file = _resolveCacheFile();
    if (file == null) return false;
    try {
      if (!await file.exists()) return false;
      final decoded = jsonDecode(await file.readAsString());
      if (decoded is! Map<String, dynamic>) return false;
      final rawEtag = decoded['etag'];
      final cachedEtag = rawEtag is String && rawEtag.trim().isNotEmpty ? rawEtag.trim() : null;
      final rawLastSuccess = decoded['lastSuccessAt'];
      final cachedSuccessAt = rawLastSuccess is String ? DateTime.tryParse(rawLastSuccess) : null;
      final rawUpdate = decoded['update'];
      final cachedUpdate = rawUpdate is Map<String, dynamic> ? ReleaseUpdate.fromJson(rawUpdate) : null;

      if (cachedUpdate != null && !_isNewerThanInstalled(cachedUpdate.version)) {
        // User has upgraded past the cached release; discard stale metadata.
        _availableUpdate = null;
        _etag = null;
        _lastSuccessAt = null;
        return false;
      }

      _etag = cachedEtag;
      _lastSuccessAt = cachedSuccessAt;
      if (cachedUpdate != null) {
        _availableUpdate = cachedUpdate;
        return true;
      }
      return false;
    } catch (_) {
      return false;
    }
  }

  Future<void> _saveCache() async {
    final file = _resolveCacheFile();
    if (file == null) return;
    try {
      await file.parent.create(recursive: true);
      final payload = <String, dynamic>{
        if (_etag != null && _etag!.isNotEmpty) 'etag': _etag,
        if (_lastSuccessAt != null) 'lastSuccessAt': _lastSuccessAt!.toUtc().toIso8601String(),
        if (_availableUpdate != null) 'update': _availableUpdate!.toJson(),
      };
      final tmp = File('${file.path}.tmp');
      await tmp.writeAsString(jsonEncode(payload), flush: true);
      await tmp.rename(file.path);
    } catch (_) {
      // Cache persistence is best-effort.
    }
  }

  void _notify() {
    if (!_disposed) notifyListeners();
  }

  @override
  void dispose() {
    _disposed = true;
    super.dispose();
  }
}
