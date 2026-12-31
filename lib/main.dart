import 'dart:async';
import 'dart:io';

import 'package:flutter/foundation.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:provider/provider.dart';
import 'package:sqflite_common_ffi/sqflite_ffi.dart';

import 'app.dart';
import 'core/attachments.dart';
import 'core/paths.dart';
import 'data/database.dart';
import 'state/app_state.dart';
import 'state/settings_store.dart';
import 'state/tts.dart';
import 'ui/theme.dart';
import 'work/work.dart';

Future<void> main() async {
  WidgetsFlutterBinding.ensureInitialized();
  if (!kIsWeb && (Platform.isWindows || Platform.isLinux)) {
    sqfliteFfiInit();
    databaseFactory = databaseFactoryFfi;
  }
  if (!kIsWeb && Platform.isAndroid) {
    configureAndroidImagePicker();
  }
  if (!kIsWeb && (Platform.isAndroid || Platform.isIOS)) {
    await SystemChrome.setEnabledSystemUIMode(SystemUiMode.edgeToEdge);
    SystemChrome.setSystemUIOverlayStyle(
      mewSystemUiOverlayStyle(WidgetsBinding.instance.platformDispatcher.platformBrightness),
    );
  }

  await AppPaths.init();
  if (!kIsWeb && Platform.isAndroid) {
    await Attachments.recoverLostChatPhotos();
  }
  final store = await SettingsStore.load();
  final db = await AppDatabase.open();
  await db.recordAppLaunch();
  final app = AppState(store: store, db: db);
  await app.init();
  final workState = WorkAppState(store: store, db: db);
  await workState.init();

  runApp(
    MultiProvider(
      providers: [
        ChangeNotifierProvider.value(value: store),
        ChangeNotifierProvider.value(value: app),
        ChangeNotifierProvider.value(value: workState),
        ChangeNotifierProvider(create: (_) => TtsService()),
      ],
      child: const MewHubApp(),
    ),
  );
}
