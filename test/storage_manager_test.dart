import 'dart:convert';
import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:mewhub/ai/message.dart';
import 'package:mewhub/data/conversation.dart';
import 'package:mewhub/data/database.dart';
import 'package:mewhub/data/models_misc.dart';
import 'package:mewhub/data/storage_manager.dart';
import 'package:mewhub/work/work_models.dart';
import 'package:path/path.dart' as p;
import 'package:sqflite_common_ffi/sqflite_ffi.dart';

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();
  sqfliteFfiInit();
  databaseFactory = databaseFactoryFfi;

  group('LocalStorageManager and AppDatabase maintenance', () {
    late Directory tempDir;
    late Directory filesDir;
    late Directory avatarsDir;
    late Directory backgroundsDir;
    late Directory backupsDir;
    late Directory exportsDir;
    late AppDatabase db;

    setUp(() async {
      tempDir = await Directory.systemTemp.createTemp('mewhub_storage_mgr');
      filesDir = await Directory(p.join(tempDir.path, 'files')).create(recursive: true);
      avatarsDir = await Directory(p.join(tempDir.path, 'avatars')).create(recursive: true);
      backgroundsDir = await Directory(p.join(tempDir.path, 'backgrounds')).create(recursive: true);
      backupsDir = await Directory(p.join(tempDir.path, 'backups')).create(recursive: true);
      exportsDir = await Directory(p.join(tempDir.path, 'exports')).create(recursive: true);
      db = await AppDatabase.open(p.join(tempDir.path, 'mewhub.db'));
    });

    tearDown(() async {
      await db.close();
      await tempDir.delete(recursive: true);
    });

    test('formatStorageBytes handles negative, zero, and binary units', () {
      expect(formatStorageBytes(-10), '0 B');
      expect(formatStorageBytes(0), '0 B');
      expect(formatStorageBytes(512), '512 B');
      expect(formatStorageBytes(1024), '1.0 KB');
      expect(formatStorageBytes(1024 * 1024), '1.0 MB');
    });

    test('inspects breakdown, cleans orphan attachments safely, and clears exports', () async {
      final keepImg = File(p.join(filesDir.path, 'keep.png'))..writeAsBytesSync(List<int>.filled(100, 1));
      final favDoc = File(p.join(filesDir.path, 'fav.txt'))..writeAsBytesSync(List<int>.filled(50, 2));
      final orphanFile = File(p.join(filesDir.path, 'orphan.bin'))..writeAsBytesSync(List<int>.filled(200, 3));
      final nestedOrphan = File(p.join(filesDir.path, 'sub', 'orphan2.bin'))
        ..createSync(recursive: true)
        ..writeAsBytesSync(List<int>.filled(75, 4));
      final avatarFile = File(p.join(avatarsDir.path, 'a.png'))..writeAsBytesSync(List<int>.filled(20, 5));
      final bgFile = File(p.join(backgroundsDir.path, 'bg.png'))..writeAsBytesSync(List<int>.filled(30, 6));
      final backupFile = File(p.join(backupsDir.path, 'b.zip'))..writeAsBytesSync(List<int>.filled(40, 7));
      final exportFile = File(p.join(exportsDir.path, 'out.md'))..writeAsBytesSync(List<int>.filled(60, 8));
      File(p.join(exportsDir.path, 'nested', 'out2.md'))
        ..createSync(recursive: true)
        ..writeAsBytesSync(List<int>.filled(15, 9));

      // Save conversation referencing keep.png via relative path.
      final conv = Conversation(
        id: 'c1',
        assistantId: 'a1',
        title: 'With image',
        nodes: [
          MessageNode(
            messages: [
              ChatMessage(role: Role.user, parts: const [ImagePart('files/keep.png')]),
            ],
          ),
        ],
      );
      await db.saveConversation(conv);

      // Save favorite referencing fav.txt even though no conversation currently references it.
      await db.addFavorite(
        FavoriteItem(
          conversationId: 'deleted-conv',
          messageId: 'm-fav',
          snapshot: jsonEncode({
            'title': 'Fav',
            'assistantId': 'a1',
            'message': ChatMessage(
              id: 'm-fav',
              role: Role.user,
              parts: const [DocumentPart(path: 'files/fav.txt', fileName: 'fav.txt', mime: 'text/plain')],
            ).toJson(),
          }),
        ),
      );

      final before = await LocalStorageManager.inspect(
        db,
        filesDir: filesDir,
        avatarsDir: avatarsDir,
        backgroundsDir: backgroundsDir,
        backupsDir: backupsDir,
        exportsDir: exportsDir,
      );
      expect(before.filesCount, 4);
      expect(before.filesBytes, 425);
      expect(before.avatarsBytes, avatarFile.lengthSync());
      expect(before.backgroundsBytes, bgFile.lengthSync());
      expect(before.backupsBytes, backupFile.lengthSync());
      expect(before.exportsBytes, 75);
      expect(before.conversationCount, 1);
      expect(before.dbBytes, greaterThan(0));
      expect(before.totalBytes, greaterThan(before.dbBytes));

      final orphanResult = await LocalStorageManager.cleanOrphanAttachments(
        db,
        filesDir: filesDir,
        supportDir: tempDir,
      );
      expect(orphanResult.removedFiles, 2);
      expect(orphanResult.freedBytes, 275);
      expect(orphanResult.removedPaths, ['orphan.bin', 'sub/orphan2.bin']);
      expect(keepImg.existsSync(), isTrue);
      expect(favDoc.existsSync(), isTrue);
      expect(orphanFile.existsSync(), isFalse);
      expect(nestedOrphan.existsSync(), isFalse);

      final exportFileLen = exportFile.lengthSync();
      final exportResult = await LocalStorageManager.clearExports(exportsDir: exportsDir);
      expect(exportResult.removedFiles, 2);
      expect(exportResult.freedBytes, exportFileLen + 15);
      expect(exportsDir.existsSync(), isTrue);
      expect(exportsDir.listSync(), isEmpty);
    });

    test('supports bulk, empty, and age-based conversation deletion plus favorites cleanup', () async {
      final oldTime = DateTime(2024, 1, 1);
      final newTime = DateTime(2026, 12, 1);
      final cutoff = DateTime(2025, 6, 1);

      final emptyUnpinned = Conversation(
        id: 'empty-1',
        assistantId: 'a1',
        title: 'Empty',
        updatedAt: newTime,
        createdAt: newTime,
      );
      final emptyPinned = Conversation(
        id: 'empty-pin',
        assistantId: 'a1',
        title: 'Pinned Empty',
        pinned: true,
        updatedAt: oldTime,
        createdAt: oldTime,
      );
      final oldUnpinned = Conversation(
        id: 'old-1',
        assistantId: 'a1',
        title: 'Old',
        updatedAt: oldTime,
        createdAt: oldTime,
        nodes: [
          MessageNode(
            messages: [
              ChatMessage(role: Role.user, parts: const [TextPart('hi')]),
            ],
          ),
        ],
      );
      final bulkTarget = Conversation(
        id: 'bulk-1',
        assistantId: 'a1',
        title: 'Bulk',
        updatedAt: newTime,
        createdAt: newTime,
        nodes: [
          MessageNode(
            messages: [
              ChatMessage(role: Role.user, parts: const [TextPart('hello world')]),
            ],
          ),
        ],
      );

      for (final c in [emptyUnpinned, emptyPinned, oldUnpinned, bulkTarget]) {
        await db.saveConversation(c);
      }
      await db.addFavorite(FavoriteItem(conversationId: 'bulk-1', messageId: 'mb1', snapshot: '{}'));

      final entries = await db.conversationStorageEntries();
      expect(entries, hasLength(4));
      expect(entries.first.id, 'empty-pin');
      expect(entries.firstWhere((e) => e.id == 'bulk-1').messageCount, 1);
      expect(entries.firstWhere((e) => e.id == 'bulk-1').bytes, greaterThan(0));

      expect(await db.deleteEmptyConversations(), 1);
      expect(await db.getConversation('empty-1'), isNull);
      expect(await db.getConversation('empty-pin'), isNotNull);

      expect(await db.deleteConversationsOlderThan(cutoff, keepPinned: true), 1);
      expect(await db.getConversation('old-1'), isNull);
      expect(await db.getConversation('empty-pin'), isNotNull);

      expect(await db.deleteConversationsBulk(['bulk-1', 'bulk-1', '']), 1);
      expect(await db.getConversation('bulk-1'), isNull);
      expect(await db.favorites(), isEmpty);
    });

    test('clearLocalWorkEventsCache keeps work_nodes and pinned sessions, and VACUUM succeeds', () async {
      final node = WorkNode(id: 'n1', name: 'Server', address: '10.0.0.1');
      final sNormal = WorkSession(id: 's-norm', nodeId: 'n1', workspacePath: 'ws', lastAckedSeq: 5);
      final sPinned = WorkSession(id: 's-pin', nodeId: 'n1', workspacePath: 'ws', pinned: true, lastAckedSeq: 8);
      await db.saveWorkNode(node);
      await db.saveWorkSession(sNormal);
      await db.saveWorkSession(sPinned);
      await db.insertWorkEvents([
        WorkEvent(eventId: 'e1', nodeId: 'n1', sessionId: 's-norm', seq: 1, tsMs: 1, type: 'turn.started'),
        WorkEvent(eventId: 'e2', nodeId: 'n1', sessionId: 's-pin', seq: 1, tsMs: 2, type: 'turn.started'),
      ]);
      await db.enqueueWorkOutbox(
        const WorkOutboxItem(
          id: 'o1',
          sessionId: 's-norm',
          nodeId: 'n1',
          clientMsgId: 'cm1',
          kind: 'turn.start',
          payload: {},
          createdAtMs: 1,
        ),
      );
      await db.enqueueWorkOutbox(
        const WorkOutboxItem(
          id: 'o2',
          sessionId: 's-pin',
          nodeId: 'n1',
          clientMsgId: 'cm2',
          kind: 'turn.start',
          payload: {},
          createdAtMs: 2,
        ),
      );

      final countsBefore = await db.workCacheRowCounts();
      expect(countsBefore, (nodes: 1, sessions: 2, events: 2, outbox: 2));

      final cleared = await db.clearLocalWorkEventsCache();
      expect(cleared, (clearedEvents: 2, clearedSessions: 1));

      final countsAfter = await db.workCacheRowCounts();
      expect(countsAfter, (nodes: 1, sessions: 1, events: 0, outbox: 1));
      expect((await db.getWorkSession('s-pin'))?.lastAckedSeq, 0);

      final vacuumRes = await LocalStorageManager.vacuumDatabase(db);
      expect(vacuumRes.beforeBytes, greaterThan(0));
      expect(vacuumRes.afterBytes, greaterThan(0));
      expect(vacuumRes.freedBytes, greaterThanOrEqualTo(0));
    });
  });
}
