import 'dart:io';

import 'package:file_picker/file_picker.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:path/path.dart' as p;
import 'package:path_provider/path_provider.dart';
import 'package:share_plus/share_plus.dart';

import '../core/i18n.dart';
import '../core/paths.dart';

/// Cross-platform helper for saving and sharing downloaded remote Work files.
abstract final class WorkFileDownloader {
  static bool get _isDesktop =>
      !kIsWeb &&
      (defaultTargetPlatform == TargetPlatform.windows ||
          defaultTargetPlatform == TargetPlatform.linux ||
          defaultTargetPlatform == TargetPlatform.macOS);

  /// Saves [bytes] under [filename] using the platform save dialog (desktop)
  /// or system Files / SAF picker (mobile), falling back to the Downloads or
  /// Documents directory on [MissingPluginException].
  ///
  /// Returns the saved URI/path string, or `null` when cancelled or failed.
  static Future<String?> saveBytes(
    BuildContext context, {
    required String filename,
    required Uint8List bytes,
    String mimeType = 'application/octet-stream',
  }) async {
    final safeName = _sanitizeFilename(filename);
    try {
      final uri = await FilePicker.saveFile(
        fileName: safeName,
        bytes: bytes,
        mimeType: mimeType,
        dialogTitle: _isDesktop ? t('保存文件', 'Save file') : null,
      );
      if (uri == null) return null;
      final savedLocation = uri.scheme == 'file' ? uri.toFilePath() : uri.toString();
      if (uri.scheme == 'file') {
        final target = File(savedLocation);
        if (!await target.exists()) {
          await target.parent.create(recursive: true);
          await target.writeAsBytes(bytes, flush: true);
        }
      }
      if (context.mounted) {
        _showToast(context, t('已保存 $safeName', 'Saved $safeName'));
      }
      return savedLocation;
    } on MissingPluginException {
      if (!context.mounted) return null;
      return _saveFallbackToDisk(context, safeName, bytes);
    } catch (e) {
      if (context.mounted) {
        _showToast(context, t('保存失败：$e', 'Save failed: $e'), error: true);
      }
      return null;
    }
  }

  /// Writes [bytes] to a temporary file and opens the platform share sheet.
  /// On Linux (where `share_plus` does not support file sharing), falls back
  /// cleanly to [saveBytes].
  static Future<void> shareBytes(
    BuildContext context, {
    required String filename,
    required Uint8List bytes,
    String mimeType = 'application/octet-stream',
  }) async {
    final safeName = _sanitizeFilename(filename);
    if (!kIsWeb && defaultTargetPlatform == TargetPlatform.linux) {
      await saveBytes(context, filename: safeName, bytes: bytes, mimeType: mimeType);
      return;
    }
    try {
      Rect? origin;
      if (context.mounted) {
        final ro = context.findRenderObject();
        if (ro is RenderBox && ro.hasSize) {
          origin = ro.localToGlobal(Offset.zero) & ro.size;
        }
      }
      final tempFile = await _writeTempFile(safeName, bytes);
      await SharePlus.instance.share(
        ShareParams(
          files: [XFile(tempFile.path, name: safeName, mimeType: mimeType)],
          fileNameOverrides: [safeName],
          sharePositionOrigin: origin,
        ),
      );
    } on UnimplementedError {
      if (context.mounted) {
        await saveBytes(context, filename: safeName, bytes: bytes, mimeType: mimeType);
      }
    } on MissingPluginException {
      if (context.mounted) {
        await _saveFallbackToDisk(context, safeName, bytes);
      }
    } catch (e) {
      if (context.mounted) {
        _showToast(context, t('分享失败：$e', 'Share failed: $e'), error: true);
      }
    }
  }

  static Future<String?> _saveFallbackToDisk(BuildContext context, String safeName, Uint8List bytes) async {
    try {
      Directory? dir;
      try {
        dir = await getDownloadsDirectory();
      } catch (_) {}
      dir ??= await getApplicationDocumentsDirectory();
      await dir.create(recursive: true);
      final target = await _uniqueTargetFile(dir, safeName);
      await target.writeAsBytes(bytes, flush: true);
      if (context.mounted) {
        _showToast(context, t('已保存到 ${target.path}', 'Saved to ${target.path}'));
      }
      return target.path;
    } catch (e) {
      if (context.mounted) {
        _showToast(context, t('保存失败：$e', 'Save failed: $e'), error: true);
      }
      return null;
    }
  }

  static Future<File> _writeTempFile(String safeName, Uint8List bytes) async {
    Directory baseDir;
    try {
      baseDir = await getTemporaryDirectory();
    } catch (_) {
      baseDir = AppPaths.exports;
    }
    final dir = Directory(p.join(baseDir.path, 'mewhub_downloads'));
    await dir.create(recursive: true);
    final file = File(p.join(dir.path, safeName));
    await file.writeAsBytes(bytes, flush: true);
    return file;
  }

  static Future<File> _uniqueTargetFile(Directory dir, String safeName) async {
    var candidate = File(p.join(dir.path, safeName));
    if (!await candidate.exists()) return candidate;
    final stem = p.basenameWithoutExtension(safeName);
    final ext = p.extension(safeName);
    for (var i = 1; i < 1000; i++) {
      candidate = File(p.join(dir.path, '$stem ($i)$ext'));
      if (!await candidate.exists()) return candidate;
    }
    return File(p.join(dir.path, '${stem}_${DateTime.now().millisecondsSinceEpoch}$ext'));
  }

  static String _sanitizeFilename(String raw) {
    final base = raw.trim().replaceAll('\\', '/').split('/').last;
    final cleaned = base.replaceAll(RegExp(r'[\x00-\x1F\x7F<>:"/\\|?*]'), '_').replaceAll(RegExp(r'^\.+'), '').trim();
    return cleaned.isEmpty ? 'download.bin' : cleaned;
  }

  static void _showToast(BuildContext context, String message, {bool error = false}) {
    final messenger = ScaffoldMessenger.maybeOf(context);
    if (messenger == null) return;
    messenger.hideCurrentSnackBar();
    messenger.showSnackBar(
      SnackBar(
        content: Text(message),
        behavior: SnackBarBehavior.floating,
        duration: Duration(milliseconds: error ? 3600 : 2200),
      ),
    );
  }
}

final _fencedCodeBlockPattern = RegExp(r'(```[\s\S]*?```|~~~[\s\S]*?~~~)');
final _inlineCodePattern = RegExp(r'`([^`\r\n]+)`');
final _windowsDrivePattern = RegExp(r'^[a-zA-Z]:');
final _forbiddenCharsPattern = RegExp(r'[\s\x00-\x1F\x7F;*?<>|"=!\$\(\)\{\}\[\]&\\]');
final _extWithLetterPattern = RegExp(r'^[A-Za-z0-9]*[A-Za-z][A-Za-z0-9]{0,11}$');

const _knownBareExtensions = <String>{
  'txt',
  'md',
  'markdown',
  'rst',
  'pdf',
  'rtf',
  'doc',
  'docx',
  'xls',
  'xlsx',
  'ppt',
  'pptx',
  'csv',
  'tsv',
  'json',
  'jsonl',
  'yaml',
  'yml',
  'toml',
  'xml',
  'ini',
  'cfg',
  'conf',
  'log',
  'sql',
  'db',
  'sqlite',
  'sqlite3',
  'html',
  'htm',
  'css',
  'scss',
  'less',
  'js',
  'mjs',
  'cjs',
  'jsx',
  'ts',
  'mts',
  'cts',
  'tsx',
  'dart',
  'py',
  'ipynb',
  'go',
  'rs',
  'java',
  'kt',
  'kts',
  'swift',
  'c',
  'cc',
  'cpp',
  'cxx',
  'h',
  'hpp',
  'cs',
  'rb',
  'php',
  'r',
  'vue',
  'svelte',
  'sh',
  'bash',
  'zsh',
  'fish',
  'bat',
  'ps1',
  'patch',
  'diff',
  'tex',
  'svg',
  'png',
  'jpg',
  'jpeg',
  'gif',
  'webp',
  'bmp',
  'ico',
  'avif',
  'mp3',
  'wav',
  'ogg',
  'flac',
  'm4a',
  'mp4',
  'mov',
  'mkv',
  'webm',
  'zip',
  'tar',
  'gz',
  'tgz',
  'bz2',
  'xz',
  '7z',
  'rar',
  'apk',
  'ipa',
  'dmg',
  'exe',
  'msi',
  'deb',
  'rpm',
  'wasm',
  'bin',
};

/// Extracts clean, safe relative file paths referenced in inline markdown
/// backtick code spans (for example `` `岳阳楼记.txt` `` or `` `src/app.dart` ``).
///
/// Excludes fenced code blocks, URLs, absolute paths, `..` traversal, commands
/// containing spaces or shell punctuation, flags, and bare extensions.
List<String> extractDownloadableFilePaths(String markdownText) {
  if (markdownText.isEmpty || !markdownText.contains('`')) return const [];
  final stripped = markdownText.replaceAll(_fencedCodeBlockPattern, '');
  final results = <String>[];
  final seen = <String>{};

  for (final match in _inlineCodePattern.allMatches(stripped)) {
    final raw = (match.group(1) ?? '').trim();
    if (!_isDownloadableRelativePath(raw)) continue;
    final normalized = raw.startsWith('./') ? raw.substring(2) : raw;
    if (seen.add(normalized)) {
      results.add(normalized);
    }
  }
  return results;
}

bool _isDownloadableRelativePath(String candidate) {
  if (candidate.isEmpty || candidate.length > 240) return false;
  if (candidate.startsWith('/') ||
      candidate.startsWith('\\') ||
      candidate.startsWith('~') ||
      candidate.startsWith('-') ||
      candidate.startsWith('#') ||
      candidate.startsWith('@') ||
      candidate.startsWith(':')) {
    return false;
  }
  if (candidate.endsWith('/')) return false;
  final lower = candidate.toLowerCase();
  if (lower.contains('://') || lower.startsWith('mailto:') || lower.startsWith('data:')) {
    return false;
  }
  if (_windowsDrivePattern.hasMatch(candidate)) return false;
  if (_forbiddenCharsPattern.hasMatch(candidate)) return false;

  final segments = candidate.split('/');
  for (var i = 0; i < segments.length; i++) {
    final seg = segments[i];
    if (seg.isEmpty) return false;
    if (seg == '..') return false;
    if (seg == '.' && i > 0) return false;
  }

  final filename = segments.last;
  if (filename == '.' || filename == '..') return false;
  final dotIdx = filename.lastIndexOf('.');
  if (dotIdx <= 0 || dotIdx >= filename.length - 1) return false;

  final ext = filename.substring(dotIdx + 1);
  if (!_extWithLetterPattern.hasMatch(ext)) return false;

  final hasDir = segments.length > 1 && !(segments.length == 2 && segments.first == '.');
  if (!hasDir && !_knownBareExtensions.contains(ext.toLowerCase())) {
    return false;
  }
  return true;
}
