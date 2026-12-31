import 'dart:io';

import 'package:flutter/foundation.dart';
import 'package:flutter_tts/flutter_tts.dart';

import '../data/settings.dart';

/// System text-to-speech with markdown stripped.
class TtsService extends ChangeNotifier {
  static bool get isSupported => !kIsWeb && !Platform.isLinux;

  FlutterTts? _tts;
  String? speakingId;
  bool _init = false;

  Future<bool> _ensure() async {
    if (!isSupported) return false;
    if (_init && _tts != null) return true;
    try {
      final tts = _tts ??= FlutterTts();
      if (!kIsWeb && Platform.isIOS) {
        await tts.setSharedInstance(true);
        await tts.setIosAudioCategory(IosTextToSpeechAudioCategory.playback, [
          IosTextToSpeechAudioCategoryOptions.mixWithOthers,
          IosTextToSpeechAudioCategoryOptions.duckOthers,
        ]);
      }
      tts.setCompletionHandler(_done);
      tts.setCancelHandler(_done);
      tts.setErrorHandler((_) => _done());
      _init = true;
      return true;
    } catch (_) {
      return false;
    }
  }

  void _done() {
    if (speakingId == null) return;
    speakingId = null;
    notifyListeners();
  }

  Future<void> toggle(String id, String text, TtsSettings s) async {
    if (!isSupported) return;
    if (!await _ensure()) return;
    final tts = _tts;
    if (tts == null) return;
    if (speakingId == id) {
      await stop();
      return;
    }
    try {
      await tts.stop();
      speakingId = id;
      notifyListeners();
      if (s.language.isNotEmpty) await tts.setLanguage(s.language);
      await tts.setSpeechRate(s.rate);
      await tts.setPitch(s.pitch);
      await tts.speak(clean(text, onlyQuoted: s.onlyQuoted));
    } catch (_) {
      _done();
    }
  }

  Future<void> stop() async {
    if (!isSupported || _tts == null) {
      _done();
      return;
    }
    try {
      await _tts?.stop();
    } catch (_) {}
    _done();
  }

  static String clean(String text, {bool onlyQuoted = false}) {
    var s = text;
    if (onlyQuoted) {
      final q = RegExp(r'["“「『]([^"”」』]+)["”」』]').allMatches(s).map((m) => m.group(1)).join('\n');
      if (q.isNotEmpty) s = q;
    }
    return s
        .replaceAll(RegExp(r'```[\s\S]*?```'), ' ')
        .replaceAllMapped(RegExp(r'`([^`]*)`'), (m) => m.group(1)!)
        .replaceAll(RegExp(r'!\[[^\]]*\]\([^)]*\)'), '')
        .replaceAllMapped(RegExp(r'\[([^\]]+)\]\([^)]*\)'), (m) => m.group(1)!)
        .replaceAll(RegExp(r'[#>*_~|]'), '')
        .replaceAll(RegExp(r'\n{2,}'), '\n')
        .trim();
  }
}
