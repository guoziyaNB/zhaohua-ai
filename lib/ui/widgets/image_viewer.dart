import 'dart:io';

import 'package:file_picker/file_picker.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter/material.dart';
import 'package:gal/gal.dart';
import 'package:share_plus/share_plus.dart';

import '../../ai/encoding.dart';
import '../../core/i18n.dart';
import '../../core/net.dart';
import '../../core/paths.dart';
import 'common.dart';

/// Resolves a stored image reference (sandbox path / data uri / http url) to an ImageProvider.
ImageProvider imageProviderFor(String url) {
  if (url.startsWith('data:')) {
    final bytes = MediaEncoder.decodeDataUri(url);
    if (bytes != null) return MemoryImage(bytes);
  }
  if (url.startsWith('http://') || url.startsWith('https://')) return NetworkImage(url);
  return FileImage(File(AppPaths.resolve(url)));
}

Future<Uint8List?> imageBytesFor(String url) async {
  if (url.startsWith('data:')) return MediaEncoder.decodeDataUri(url);
  if (url.startsWith('http://') || url.startsWith('https://')) {
    return Uint8List.fromList(await Net.bytes(Uri.parse(url)));
  }
  final f = File(AppPaths.resolve(url));
  return await f.exists() ? f.readAsBytes() : null;
}

class NetworkImageTile extends StatelessWidget {
  const NetworkImageTile({super.key, required this.url, this.maxHeight = 320});
  final String url;
  final double maxHeight;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return Padding(
      padding: const EdgeInsets.symmetric(vertical: 6),
      child: GestureDetector(
        onTap: () => openImageViewer(context, url),
        child: ClipRRect(
          borderRadius: BorderRadius.circular(14),
          child: ConstrainedBox(
            constraints: BoxConstraints(maxHeight: maxHeight),
            child: Image(
              image: imageProviderFor(url),
              fit: BoxFit.contain,
              frameBuilder: (context, child, frame, sync) => AnimatedOpacity(
                opacity: frame == null && !sync ? 0 : 1,
                duration: const Duration(milliseconds: 350),
                child: child,
              ),
              errorBuilder: (context, e, st) => Container(
                height: 80,
                color: scheme.surfaceContainerHigh,
                child: Icon(Icons.broken_image_outlined, color: scheme.onSurfaceVariant),
              ),
            ),
          ),
        ),
      ),
    );
  }
}

void openImageViewer(BuildContext context, String url) {
  Navigator.of(context).push(
    PageRouteBuilder<void>(
      opaque: false,
      barrierColor: Colors.black87,
      transitionDuration: const Duration(milliseconds: 320),
      pageBuilder: (context, a, b) => FadeTransition(
        opacity: a,
        child: _ImageViewer(url: url),
      ),
    ),
  );
}

class _ImageViewer extends StatelessWidget {
  const _ImageViewer({required this.url});
  final String url;

  static bool get _isDesktop => !kIsWeb && (Platform.isWindows || Platform.isLinux || Platform.isMacOS);

  Future<void> _save(BuildContext context) async {
    try {
      final bytes = await imageBytesFor(url);
      if (bytes == null) throw Exception('no data');
      if (_isDesktop) {
        final uri = await FilePicker.saveFile(
          dialogTitle: t('保存图片', 'Save image'),
          fileName: 'mewhub_${DateTime.now().millisecondsSinceEpoch}.png',
          bytes: bytes,
          mimeType: 'image/png',
        );
        if (uri != null && context.mounted) toast(context, t('已保存图片', 'Image saved'));
        return;
      }
      if (!await Gal.hasAccess(toAlbum: false)) {
        if (!await Gal.requestAccess(toAlbum: false)) throw Exception(t('没有相册权限', 'Photo access denied'));
      }
      await Gal.putImageBytes(bytes, name: 'mewhub_${DateTime.now().millisecondsSinceEpoch}');
      if (context.mounted) toast(context, t('已保存到相册', 'Saved to Photos'));
    } catch (e) {
      if (context.mounted) toast(context, '$e', error: true);
    }
  }

  Future<void> _share(BuildContext context) async {
    if (!kIsWeb && Platform.isLinux) {
      await _save(context);
      return;
    }
    try {
      final bytes = await imageBytesFor(url);
      if (bytes == null) return;
      final f = File('${AppPaths.exports.path}/image_${DateTime.now().millisecondsSinceEpoch}.png');
      await f.writeAsBytes(bytes);
      Rect? origin;
      if (context.mounted) {
        final ro = context.findRenderObject();
        if (ro is RenderBox) origin = ro.localToGlobal(Offset.zero) & ro.size;
      }
      await SharePlus.instance.share(ShareParams(files: [XFile(f.path)], sharePositionOrigin: origin));
    } catch (e) {
      if (context.mounted) toast(context, '$e', error: true);
    }
  }

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      backgroundColor: Colors.transparent,
      body: Stack(
        fit: StackFit.expand,
        children: [
          Positioned.fill(
            child: GestureDetector(
              onTap: () => Navigator.pop(context),
              child: InteractiveViewer(
                maxScale: 6,
                child: SizedBox(
                  key: const ValueKey('image-viewer-image-box'),
                  width: MediaQuery.sizeOf(context).width,
                  height: MediaQuery.sizeOf(context).height,
                  child: Image(image: imageProviderFor(url), fit: BoxFit.contain),
                ),
              ),
            ),
          ),
          SafeArea(
            child: Padding(
              padding: const EdgeInsets.all(8),
              child: Row(
                children: [
                  IconButton.filledTonal(
                    onPressed: () => Navigator.pop(context),
                    icon: const Icon(Icons.close_rounded),
                  ),
                  const Spacer(),
                  if (!(!kIsWeb && Platform.isLinux)) ...[
                    IconButton.filledTonal(onPressed: () => _share(context), icon: const Icon(Icons.ios_share_rounded)),
                    const SizedBox(width: 8),
                  ],
                  IconButton.filledTonal(onPressed: () => _save(context), icon: const Icon(Icons.download_rounded)),
                ],
              ),
            ),
          ),
        ],
      ),
    );
  }
}
