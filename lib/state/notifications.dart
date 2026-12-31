import 'dart:io';
import 'dart:ui';

import 'package:flutter/foundation.dart';
import 'package:flutter_local_notifications/flutter_local_notifications.dart';

/// Local "reply finished" notifications. Permission is requested lazily,
/// only when the user turns the option on.
class Notifier {
  static final _plugin = FlutterLocalNotificationsPlugin();
  static bool _ready = false;

  static Future<void> init() async {
    if (_ready) return;
    try {
      const settings = InitializationSettings(
        android: AndroidInitializationSettings('@drawable/ic_stat_mewhub'),
        iOS: DarwinInitializationSettings(
          requestAlertPermission: false,
          requestBadgePermission: false,
          requestSoundPermission: false,
        ),
        macOS: DarwinInitializationSettings(
          requestAlertPermission: false,
          requestBadgePermission: false,
          requestSoundPermission: false,
        ),
        linux: LinuxInitializationSettings(defaultActionName: 'Open ZhaoHua AI'),
        windows: WindowsInitializationSettings(
          appName: 'ZhaoHua AI',
          appUserModelId: 'ZhaoHua.AI.Desktop.1',
          guid: '75928e0d-3980-41bd-b3c9-b85c8822913d',
        ),
      );
      await _plugin.initialize(settings: settings);
      _ready = true;
    } catch (_) {
      // Headless or unsupported desktop notification daemons must not crash the app.
    }
  }

  static Future<bool> requestPermission() async {
    try {
      await init();
      if (!_ready) return false;
      final android = _plugin.resolvePlatformSpecificImplementation<AndroidFlutterLocalNotificationsPlugin>();
      if (android != null) return await android.requestNotificationsPermission() ?? false;
      final ios = _plugin.resolvePlatformSpecificImplementation<IOSFlutterLocalNotificationsPlugin>();
      if (ios != null) return await ios.requestPermissions(alert: true, sound: true) ?? false;
      final macOS = _plugin.resolvePlatformSpecificImplementation<MacOSFlutterLocalNotificationsPlugin>();
      if (macOS != null) return await macOS.requestPermissions(alert: true, sound: true) ?? false;
      if (!kIsWeb && (Platform.isLinux || Platform.isWindows)) return true;
      return false;
    } catch (_) {
      return false;
    }
  }

  /// [accent] tints the small icon and app name, matching the chosen theme colour.
  static Future<void> showDone(
    String title,
    String body, {
    required String conversationId,
    required Color accent,
  }) async {
    try {
      await init();
      if (!_ready) return;
      await _plugin.show(
        id: _notificationId(conversationId),
        title: title,
        body: body.length > 120 ? '${body.substring(0, 120)}…' : body,
        notificationDetails: NotificationDetails(
          android: AndroidNotificationDetails(
            'reply',
            'Replies',
            channelDescription: 'Notifies when a reply finishes',
            importance: Importance.defaultImportance,
            icon: '@drawable/ic_stat_mewhub',
            color: accent,
          ),
          iOS: const DarwinNotificationDetails(presentAlert: false, presentBanner: false),
          macOS: const DarwinNotificationDetails(presentAlert: true, presentBanner: true, presentSound: true),
          linux: const LinuxNotificationDetails(),
          windows: const WindowsNotificationDetails(),
        ),
      );
    } catch (_) {}
  }

  static int _notificationId(String conversationId) =>
      conversationId.codeUnits.fold<int>(0, (hash, unit) => (hash * 31 + unit) & 0x7fffffff);
}
