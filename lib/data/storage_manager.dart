import 'dart:io';

import 'package:path/path.dart' as p;

import '../ai/message.dart';
import '../core/paths.dart';
import '../core/util.dart';
import 'database.dart';

/// Byte-count and row-count breakdown of local app storage.
class LocalStorageBreakdown {
  const LocalStorageBreakdown({
    this.dbBytes = 0,
    this.filesBytes = 0,
    this.filesCount = 0,
    this.avatarsBytes = 0,
    this.backgroundsBytes = 0,
    this.backupsBytes = 0,
    this.exportsBytes = 0,
    this.conversationCount = 0,
    this.workNodesCount = 0,
    this.workSessionsCount = 0,
    this.workEventsCount = 0,
    this.workOutboxCount = 0,
  });

  final int dbBytes;
  final int filesBytes;
  final int filesCount;
  final int avatarsBytes;
  final int backgroundsBytes;
  final int backupsBytes;
  final int exportsBytes;
  final int conversationCount;
  final int workNodesCount;
  final int workSessionsCount;
  final int workEventsCount;
  final int workOutboxCount;

  int get totalBytes => dbBytes + filesBytes + avatarsBytes + backgroundsBytes + backupsBytes + exportsBytes;
}

/// Summary returned after removing unreferenced attachment files from disk.
class OrphanCleanResult {
  const OrphanCleanResult({this.removedFiles = 0, this.freedBytes = 0, this.removedPaths = const []});

  final int removedFiles;
  final int freedBytes;
  final List<String> removedPaths;
}

/// Before/after SQLite database file sizes around a `VACUUM` operation.
class VacuumResult {
  const VacuumResult({required this.beforeBytes, required this.afterBytes});

  final int beforeBytes;
  final int afterBytes;

  int get freedBytes => beforeBytes > afterBytes ? beforeBytes - afterBytes : 0;
}

/// Formats byte sizes cleanly using binary units (`B`, `KB`, `MB`, `GB`, `TB`).
String formatStorageBytes(int bytes) => formatBytes(bytes < 0 ? 0 : bytes);

/// Manages inspection and safe cleanup of local SQLite, attachments, and exports.
class LocalStorageManager {
  const LocalStorageManager._();

  static Future<LocalStorageBreakdown> inspect(
    AppDatabase db, {
    Directory? filesDir,
    Directory? avatarsDir,
    Directory? backgroundsDir,
    Directory? backupsDir,
    Directory? exportsDir,
  }) async {
    final resolvedFiles = filesDir ?? AppPaths.files;
    final resolvedAvatars = avatarsDir ?? AppPaths.avatars;
    final resolvedBackgrounds = backgroundsDir ?? AppPaths.backgrounds;
    final resolvedBackups = backupsDir ?? AppPaths.backups;
    final resolvedExports = exportsDir ?? AppPaths.exports;

    final fileStats = await _dirStats(resolvedFiles);
    final avatarsStats = await _dirStats(resolvedAvatars);
    final backgroundsStats = await _dirStats(resolvedBackgrounds);
    final backupsStats = await _dirStats(resolvedBackups);
    final exportsStats = await _dirStats(resolvedExports);
    final dbBytes = await db.dbFileBytes();
    final convCount = await db.conversationCount();
    final workCounts = await db.workCacheRowCounts();

    return LocalStorageBreakdown(
      dbBytes: dbBytes,
      filesBytes: fileStats.bytes,
      filesCount: fileStats.count,
      avatarsBytes: avatarsStats.bytes,
      backgroundsBytes: backgroundsStats.bytes,
      backupsBytes: backupsStats.bytes,
      exportsBytes: exportsStats.bytes,
      conversationCount: convCount,
      workNodesCount: workCounts.nodes,
      workSessionsCount: workCounts.sessions,
      workEventsCount: workCounts.events,
      workOutboxCount: workCounts.outbox,
    );
  }

  static Future<({int removedFiles, int freedBytes})> clearExports({Directory? exportsDir}) async {
    final dir = exportsDir ?? AppPaths.exports;
    if (!await dir.exists()) {
      return (removedFiles: 0, freedBytes: 0);
    }
    var removedFiles = 0;
    var freedBytes = 0;
    await for (final entity in dir.list(followLinks: false)) {
      final stat = await entity.stat();
      if (stat.type == FileSystemEntityType.link) continue;
      if (entity is File) {
        final size = stat.size;
        await entity.delete();
        removedFiles++;
        freedBytes += size;
      } else if (entity is Directory) {
        final sub = await _dirStats(entity);
        await entity.delete(recursive: true);
        removedFiles += sub.count;
        freedBytes += sub.bytes;
      }
    }
    return (removedFiles: removedFiles, freedBytes: freedBytes);
  }

  static Future<OrphanCleanResult> cleanOrphanAttachments(
    AppDatabase db, {
    Directory? filesDir,
    Directory? supportDir,
  }) async {
    final dir = filesDir ?? AppPaths.files;
    if (!await dir.exists()) {
      return const OrphanCleanResult();
    }
    final rootPath = p.normalize(p.absolute(dir.path));
    final effectiveSupport = p.normalize(p.absolute((supportDir ?? dir.parent).path));
    final referenced = await _collectReferencedAttachmentPaths(db, filesRoot: rootPath, supportRoot: effectiveSupport);

    var removedFiles = 0;
    var freedBytes = 0;
    final removedPaths = <String>[];

    await for (final entity in dir.list(recursive: true, followLinks: false)) {
      if (entity is! File) continue;
      final entityType = await FileSystemEntity.type(entity.path, followLinks: false);
      if (entityType != FileSystemEntityType.file) continue;

      final absPath = p.normalize(p.absolute(entity.path));
      if (!p.isWithin(rootPath, absPath)) continue;
      if (referenced.contains(absPath)) continue;

      final size = await entity.length();
      await entity.delete();
      removedFiles++;
      freedBytes += size;
      removedPaths.add(p.relative(absPath, from: rootPath).replaceAll(r'\', '/'));
    }

    removedPaths.sort();
    return OrphanCleanResult(removedFiles: removedFiles, freedBytes: freedBytes, removedPaths: removedPaths);
  }

  static Future<VacuumResult> vacuumDatabase(AppDatabase db) async {
    final before = await db.dbFileBytes();
    await db.vacuum();
    final after = await db.dbFileBytes();
    return VacuumResult(beforeBytes: before, afterBytes: after);
  }

  static Future<Set<String>> _collectReferencedAttachmentPaths(
    AppDatabase db, {
    required String filesRoot,
    required String supportRoot,
  }) async {
    final out = <String>{};

    void recordRaw(String raw) {
      final trimmed = raw.trim();
      if (trimmed.isEmpty ||
          trimmed.startsWith('http://') ||
          trimmed.startsWith('https://') ||
          trimmed.startsWith('data:') ||
          trimmed.startsWith('asset:')) {
        return;
      }
      if (p.isAbsolute(trimmed)) {
        final norm = p.normalize(trimmed);
        out.add(norm);
        final idx = norm.replaceAll(r'\', '/').indexOf('/files/');
        if (idx >= 0) {
          out.add(p.normalize(p.join(supportRoot, norm.replaceAll(r'\', '/').substring(idx + 1))));
        }
        return;
      }
      final normalizedRel = trimmed.replaceAll(r'\', '/');
      out.add(p.normalize(p.join(supportRoot, normalizedRel)));
      out.add(p.normalize(p.join(filesRoot, normalizedRel)));
    }

    void recordMessage(ChatMessage msg) {
      for (final part in msg.parts) {
        if (part is ImagePart) {
          recordRaw(part.url);
        } else if (part is DocumentPart) {
          recordRaw(part.path);
        }
      }
    }

    await for (final conv in db.allConversations()) {
      for (final node in conv.nodes) {
        for (final msg in node.messages) {
          recordMessage(msg);
        }
      }
    }

    final favs = await db.favorites();
    for (final fav in favs) {
      final snap = asMap(tryJsonDecode(fav.snapshot));
      final msgJson = asMap(snap['message']);
      if (msgJson.isEmpty) continue;
      recordMessage(ChatMessage.fromJson(msgJson));
    }

    return out;
  }

  static Future<({int bytes, int count})> _dirStats(Directory dir) async {
    if (!await dir.exists()) return (bytes: 0, count: 0);
    var bytes = 0;
    var count = 0;
    await for (final entity in dir.list(recursive: true, followLinks: false)) {
      if (entity is! File) continue;
      final entityType = await FileSystemEntity.type(entity.path, followLinks: false);
      if (entityType != FileSystemEntityType.file) continue;
      bytes += await entity.length();
      count++;
    }
    return (bytes: bytes, count: count);
  }
}
