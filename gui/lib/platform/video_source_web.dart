/// Web implementation of bytes-backed video playback. The decrypted bytes are
/// wrapped in a Blob whose object URL is handed to the player, which also keeps
/// playback same-origin (so the app's COEP `require-corp` never blocks it).
library;

import 'dart:js_interop';
import 'dart:typed_data';

import 'package:video_player/video_player.dart';
import 'package:web/web.dart' as web;

/// BytesVideoSource is an initialized player plus the object URL to revoke.
/// Call [dispose] when the view goes away.
class BytesVideoSource {
  BytesVideoSource(this.controller, this._url);

  final VideoPlayerController controller;
  final String _url;

  Future<void> dispose() async {
    await controller.dispose();
    web.URL.revokeObjectURL(_url);
  }
}

/// createBytesVideoSource wraps [bytes] in a Blob and initializes a
/// [VideoPlayerController] for its object URL. [mime] labels the Blob so the
/// browser picks the right decoder.
Future<BytesVideoSource> createBytesVideoSource(
  Uint8List bytes,
  String mime,
) async {
  final blob = web.Blob(
    <JSAny>[bytes.toJS].toJS,
    web.BlobPropertyBag(type: mime.isEmpty ? 'video/mp4' : mime),
  );
  final url = web.URL.createObjectURL(blob);
  final controller = VideoPlayerController.networkUrl(Uri.parse(url));
  await controller.initialize();
  return BytesVideoSource(controller, url);
}
