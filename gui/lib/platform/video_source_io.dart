/// Native implementation of bytes-backed video playback. The decrypted bytes
/// are written to a temporary file (the player needs a file path) that is
/// deleted when the source is released.
library;

import 'dart:io';
import 'dart:typed_data';

import 'package:path_provider/path_provider.dart';
import 'package:video_player/video_player.dart';

/// BytesVideoSource is an initialized player plus the cleanup of its backing
/// temporary file. Call [dispose] when the view goes away.
class BytesVideoSource {
  BytesVideoSource(this.controller, this._file);

  final VideoPlayerController controller;
  final File _file;

  Future<void> dispose() async {
    await controller.dispose();
    try {
      await _file.delete();
    } catch (_) {
      // Best effort: the temp dir is cleaned by the OS anyway.
    }
  }
}

/// createBytesVideoSource writes [bytes] to a temp file and initializes a
/// [VideoPlayerController] for it. [mime] picks the file extension so the
/// platform decoder recognizes the container.
Future<BytesVideoSource> createBytesVideoSource(
  Uint8List bytes,
  String mime,
) async {
  final directory = await getTemporaryDirectory();
  final file = File(
    '${directory.path}/concord-video-'
    '${DateTime.now().microsecondsSinceEpoch}${_extForMime(mime)}',
  );
  await file.writeAsBytes(bytes, flush: true);
  final controller = VideoPlayerController.file(file);
  await controller.initialize();
  return BytesVideoSource(controller, file);
}

String _extForMime(String mime) {
  switch (mime.toLowerCase()) {
    case 'video/webm':
      return '.webm';
    case 'video/quicktime':
      return '.mov';
    case 'video/x-matroska':
      return '.mkv';
    default:
      return '.mp4';
  }
}
