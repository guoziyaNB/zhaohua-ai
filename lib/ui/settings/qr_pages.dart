import 'dart:io';

import 'package:flutter/foundation.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:mobile_scanner/mobile_scanner.dart';

import '../../core/i18n.dart';
import '../theme.dart';
import '../widgets/common.dart';

/// Full-screen QR scanner on camera-capable platforms, or a paste fallback on Windows/Linux.
class QrScanPage extends StatefulWidget {
  const QrScanPage({super.key});

  @override
  State<QrScanPage> createState() => _QrScanPageState();
}

class _QrScanPageState extends State<QrScanPage> {
  static bool get _supportsScanner => !kIsWeb && (Platform.isAndroid || Platform.isIOS || Platform.isMacOS);
  static bool get _supportsTorch => !kIsWeb && (Platform.isAndroid || Platform.isIOS);

  MobileScannerController? _controller;
  TextEditingController? _textController;
  bool _done = false;
  String? _error;

  @override
  void initState() {
    super.initState();
    if (_supportsScanner) {
      _controller = MobileScannerController(formats: const [BarcodeFormat.qrCode]);
    } else {
      _textController = TextEditingController();
    }
  }

  @override
  void dispose() {
    _controller?.dispose();
    _textController?.dispose();
    super.dispose();
  }

  Future<void> _pasteFromClipboard() async {
    final data = await Clipboard.getData(Clipboard.kTextPlain);
    final text = data?.text;
    if (text == null || text.trim().isEmpty || !mounted) return;
    _textController?.text = text.trim();
    setState(() => _error = null);
  }

  void _submitText() {
    final text = _textController?.text.trim() ?? '';
    if (text.isEmpty) {
      setState(() => _error = t('请先粘贴二维码内容', 'Paste QR code text first'));
      return;
    }
    Navigator.pop(context, text);
  }

  @override
  Widget build(BuildContext context) {
    final controller = _controller;
    if (controller == null) return _buildDesktopFallback(context);

    final size = MediaQuery.sizeOf(context);
    final box = size.shortestSide * 0.68;
    final window = Rect.fromCenter(center: Offset(size.width / 2, size.height / 2 - 40), width: box, height: box);
    return Scaffold(
      backgroundColor: Colors.black,
      extendBodyBehindAppBar: true,
      appBar: AppBar(
        backgroundColor: Colors.transparent,
        foregroundColor: Colors.white,
        title: Text(t('扫描配置二维码', 'Scan config QR')),
        actions: [
          if (_supportsTorch)
            IconButton(
              tooltip: t('手电筒', 'Torch'),
              icon: const Icon(Icons.flashlight_on_rounded),
              onPressed: () => controller.toggleTorch(),
            ),
        ],
      ),
      body: Stack(
        children: [
          MobileScanner(
            controller: controller,
            scanWindow: window,
            onDetect: (capture) {
              if (_done) return;
              final v = capture.barcodes.map((b) => b.rawValue).whereType<String>().firstOrNull;
              if (v == null || v.isEmpty) return;
              _done = true;
              Navigator.pop(context, v);
            },
            errorBuilder: (context, error) => Center(
              child: Padding(
                padding: const EdgeInsets.all(32),
                child: Text(
                  t(
                    '无法打开相机：${error.errorCode.name}\n请在系统设置中允许 朝花 AI 使用相机。',
                    'Cannot open camera: ${error.errorCode.name}\nAllow camera access for ZhaoHua AI in system settings.',
                  ),
                  textAlign: TextAlign.center,
                  style: const TextStyle(color: Colors.white70),
                ),
              ),
            ),
          ),
          IgnorePointer(
            child: CustomPaint(
              size: Size.infinite,
              painter: MewScanOverlay(window, accent: Theme.of(context).colorScheme.primary),
            ),
          ),
          IgnorePointer(child: ScanLine(window: window)),
          Positioned(
            left: 24,
            right: 24,
            top: window.bottom + 24,
            child: Center(
              child: Container(
                padding: const EdgeInsets.symmetric(horizontal: 18, vertical: 10),
                decoration: BoxDecoration(
                  color: Colors.black.withValues(alpha: 0.56),
                  borderRadius: MewRadius.rPill,
                  border: Border.all(color: Colors.white.withValues(alpha: 0.14)),
                ),
                child: Text(
                  t('将二维码置于取景框内即可自动识别', 'Align the QR code inside the frame'),
                  textAlign: TextAlign.center,
                  style: const TextStyle(color: Colors.white, fontSize: 13.5, fontWeight: FontWeight.w500),
                ),
              ),
            ),
          ),
        ],
      ),
    );
  }

  Widget _buildDesktopFallback(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final mew = MewThemeColors.of(context);
    final tt = Theme.of(context).textTheme;
    return Scaffold(
      appBar: AppBar(title: Text(t('粘贴二维码内容', 'Paste QR content'))),
      body: Center(
        child: SingleChildScrollView(
          padding: const EdgeInsets.all(24),
          child: ConstrainedBox(
            constraints: const BoxConstraints(maxWidth: 560),
            child: Container(
              padding: const EdgeInsets.all(24),
              decoration: BoxDecoration(
                color: mew.cardSurface,
                borderRadius: MewRadius.rXl,
                border: Border.all(color: mew.cardBorder),
                boxShadow: MewShadows.soft(context),
              ),
              child: Column(
                mainAxisSize: MainAxisSize.min,
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: [
                  Row(
                    children: [
                      const IconBadge(Icons.qr_code_2_rounded, size: 44),
                      const SizedBox(width: 14),
                      Expanded(
                        child: Column(
                          crossAxisAlignment: CrossAxisAlignment.start,
                          children: [
                            Text(t('桌面端文本导入', 'Desktop text import'), style: tt.titleMedium),
                            const SizedBox(height: 2),
                            Text(
                              t(
                                '当前平台暂不支持相机扫码，请直接粘贴二维码文本内容。',
                                'Camera scanning is not available on this platform. Paste the QR text directly.',
                              ),
                              style: tt.bodySmall?.copyWith(color: scheme.onSurfaceVariant),
                            ),
                          ],
                        ),
                      ),
                    ],
                  ),
                  const SizedBox(height: 20),
                  TextField(
                    key: const ValueKey('qr-desktop-input'),
                    controller: _textController,
                    minLines: 5,
                    maxLines: 10,
                    autofocus: true,
                    onChanged: (_) {
                      if (_error != null) setState(() => _error = null);
                    },
                    decoration: InputDecoration(
                      labelText: t('二维码内容', 'QR content'),
                      hintText: t('粘贴从其他设备复制的二维码文本或链接…', 'Paste QR text or link copied from another device…'),
                      errorText: _error,
                      alignLabelWithHint: true,
                    ),
                  ),
                  const SizedBox(height: 18),
                  Row(
                    children: [
                      OutlinedButton.icon(
                        onPressed: _pasteFromClipboard,
                        icon: const Icon(Icons.content_paste_rounded, size: 18),
                        label: Text(t('从剪贴板粘贴', 'Paste')),
                      ),
                      const Spacer(),
                      FilledButton.icon(
                        key: const ValueKey('qr-desktop-submit'),
                        onPressed: _submitText,
                        icon: const Icon(Icons.check_rounded, size: 18),
                        label: Text(t('解析并导入', 'Use content')),
                      ),
                    ],
                  ),
                ],
              ),
            ),
          ),
        ),
      ),
    );
  }
}

/// Dims everything outside the scan window and draws refined corner viewfinder brackets.
class MewScanOverlay extends CustomPainter {
  MewScanOverlay(this.window, {this.accent = Colors.white});
  final Rect window;
  final Color accent;

  @override
  void paint(Canvas canvas, Size size) {
    const rVal = 30.0;
    final r = RRect.fromRectAndRadius(window, const Radius.circular(rVal));
    final path = Path()
      ..addRect(Offset.zero & size)
      ..addRRect(r)
      ..fillType = PathFillType.evenOdd;
    canvas.drawPath(path, Paint()..color = Colors.black.withValues(alpha: 0.58));

    // Delicate frame outline.
    canvas.drawRRect(
      r,
      Paint()
        ..color = Colors.white.withValues(alpha: 0.28)
        ..style = PaintingStyle.stroke
        ..strokeWidth = 1.2,
    );

    // Crisp corner brackets.
    const arm = 26.0;
    final bracketPaint = Paint()
      ..color = Color.lerp(Colors.white, accent, 0.35)!
      ..style = PaintingStyle.stroke
      ..strokeWidth = 3.2
      ..strokeCap = StrokeCap.round;

    final left = window.left;
    final right = window.right;
    final top = window.top;
    final bottom = window.bottom;

    // Top-left
    canvas.drawPath(
      Path()
        ..moveTo(left, top + rVal + arm * 0.5)
        ..lineTo(left, top + rVal)
        ..arcToPoint(Offset(left + rVal, top), radius: const Radius.circular(rVal))
        ..lineTo(left + rVal + arm * 0.5, top),
      bracketPaint,
    );
    // Top-right
    canvas.drawPath(
      Path()
        ..moveTo(right - rVal - arm * 0.5, top)
        ..lineTo(right - rVal, top)
        ..arcToPoint(Offset(right, top + rVal), radius: const Radius.circular(rVal))
        ..lineTo(right, top + rVal + arm * 0.5),
      bracketPaint,
    );
    // Bottom-right
    canvas.drawPath(
      Path()
        ..moveTo(right, bottom - rVal - arm * 0.5)
        ..lineTo(right, bottom - rVal)
        ..arcToPoint(Offset(right - rVal, bottom), radius: const Radius.circular(rVal))
        ..lineTo(right - rVal - arm * 0.5, bottom),
      bracketPaint,
    );
    // Bottom-left
    canvas.drawPath(
      Path()
        ..moveTo(left + rVal + arm * 0.5, bottom)
        ..lineTo(left + rVal, bottom)
        ..arcToPoint(Offset(left, bottom - rVal), radius: const Radius.circular(rVal))
        ..lineTo(left, bottom - rVal - arm * 0.5),
      bracketPaint,
    );
  }

  @override
  bool shouldRepaint(MewScanOverlay old) => old.window != window || old.accent != accent;
}

/// Sweeping luminous scan line inside the viewfinder (respects reduced motion).
class ScanLine extends StatefulWidget {
  const ScanLine({super.key, required this.window});
  final Rect window;

  @override
  State<ScanLine> createState() => _ScanLineState();
}

class _ScanLineState extends State<ScanLine> with SingleTickerProviderStateMixin {
  late final _c = AnimationController(vsync: this, duration: const Duration(milliseconds: 1800));

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    final reduce = MediaQuery.disableAnimationsOf(context);
    if (reduce) {
      _c.stop();
    } else if (!_c.isAnimating) {
      _c.repeat(reverse: true);
    }
  }

  @override
  void dispose() {
    _c.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    if (MediaQuery.disableAnimationsOf(context)) return const SizedBox.shrink();
    final primary = Theme.of(context).colorScheme.primary;
    return AnimatedBuilder(
      animation: _c,
      builder: (context, _) {
        final w = widget.window;
        final y = w.top + 14 + (w.height - 28) * Curves.easeInOut.transform(_c.value);
        return Stack(
          children: [
            Positioned(
              left: w.left + 16,
              width: w.width - 32,
              top: y,
              height: 2.5,
              child: DecoratedBox(
                decoration: BoxDecoration(
                  borderRadius: MewRadius.rPill,
                  gradient: LinearGradient(
                    colors: [Colors.transparent, primary, Colors.white, primary, Colors.transparent],
                  ),
                  boxShadow: [BoxShadow(color: primary.withValues(alpha: 0.6), blurRadius: 8)],
                ),
              ),
            ),
          ],
        );
      },
    );
  }
}
