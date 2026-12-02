/// bytes_video_source turns decrypted media bytes into a playable
/// [VideoPlayerController]. The implementation is platform-specific: Web
/// creates an object URL for a Blob, native writes a temporary file. Conditional
/// export keeps `dart:io` out of the Web build and `package:web` out of native.
library;

export 'video_source_io.dart'
    if (dart.library.js_interop) 'video_source_web.dart';
