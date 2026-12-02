import 'dart:typed_data';
import 'dart:ui' show ImmutableBuffer, ImageDescriptor, Size;

/// BlossomMediaKind classifies an inline media URL by the widget it needs to
/// render: an image, a video player, or an audio player.
///
/// The extension sets mirror Armada (`src/lib/mediaUrls.ts`) so the two clients
/// agree on what counts as media and how it is played. `mpga`/`oga`/`weba` are
/// the mime-db-first synonyms Blossom servers pick when naming a
/// content-addressed blob from the upload's Content-Type.
enum BlossomMediaKind { image, video, audio }

const Set<String> _imageExts = <String>{
  'jpg',
  'jpeg',
  'png',
  'gif',
  'webp',
  'svg',
  'avif',
};

const Set<String> _videoExts = <String>{
  'mp4',
  'webm',
  'mov',
  'qt',
  'avi',
  'mkv',
  'flv',
};

const Set<String> _audioExts = <String>{
  'mp3',
  'mpga',
  'wav',
  'ogg',
  'oga',
  'flac',
  'm4a',
  'aac',
  'opus',
  'weba',
};

/// Video containers no browser/player can decode inline: they classify as video
/// (so they get a card) but the render path offers a download instead of a
/// `<video>` that fails to a "unavailable" placeholder.
const Set<String> _unplayableVideoExts = <String>{
  'avi',
  'flv',
  'wmv',
  'asf',
  'mpg',
  'mpeg',
  'vob',
  'rm',
  'rmvb',
  'divx',
};

/// MIME types for the same never-playable containers, matched when the type is
/// only known from a NIP-92 `imeta` `m` tag (extension-less Blossom URLs).
const List<String> _unplayableVideoMimePrefixes = <String>[
  'video/x-msvideo',
  'video/vnd.avi',
  'video/avi',
  'video/msvideo',
  'video/x-ms-wmv',
  'video/x-ms-asf',
  'video/x-flv',
  'video/flv',
  'video/mpeg',
  'video/divx',
];

/// mediaKind classifies [url] (optionally with a declared [mime] from a NIP-92
/// `imeta` tag) as image, video, or audio. A declared MIME wins over the URL
/// extension so an extension-less encrypted Blossom URL can still be classified
/// once Phase 4 carries the tag; otherwise the path extension decides. Returns
/// null for anything that is not media.
BlossomMediaKind? mediaKind(String url, {String? mime}) {
  final normalizedMime = mime?.toLowerCase().trim() ?? '';
  if (normalizedMime.startsWith('image/')) return BlossomMediaKind.image;
  if (normalizedMime.startsWith('video/')) return BlossomMediaKind.video;
  if (normalizedMime.startsWith('audio/')) return BlossomMediaKind.audio;
  switch (_extensionOf(url)) {
    case final ext when _imageExts.contains(ext):
      return BlossomMediaKind.image;
    case final ext when _videoExts.contains(ext):
      return BlossomMediaKind.video;
    case final ext when _audioExts.contains(ext):
      return BlossomMediaKind.audio;
    default:
      return null;
  }
}

/// mimeFromExt maps a lowercase file extension to a MIME type, matching Armada's
/// `mimeFromExt` so classification and any future `imeta` synthesis agree.
String mimeFromExt(String ext) {
  switch (ext.toLowerCase()) {
    case 'jpg':
    case 'jpeg':
      return 'image/jpeg';
    case 'png':
      return 'image/png';
    case 'gif':
      return 'image/gif';
    case 'webp':
      return 'image/webp';
    case 'svg':
      return 'image/svg+xml';
    case 'avif':
      return 'image/avif';
    case 'mp4':
      return 'video/mp4';
    case 'webm':
      return 'video/webm';
    case 'mov':
    case 'qt':
      return 'video/quicktime';
    case 'avi':
      return 'video/x-msvideo';
    case 'mkv':
      return 'video/x-matroska';
    case 'flv':
      return 'video/x-flv';
    case 'mp3':
    case 'mpga':
      return 'audio/mpeg';
    case 'wav':
      return 'audio/wav';
    case 'ogg':
    case 'oga':
      return 'audio/ogg';
    case 'flac':
      return 'audio/flac';
    case 'm4a':
      return 'audio/mp4';
    case 'aac':
      return 'audio/aac';
    case 'opus':
      return 'audio/opus';
    case 'weba':
      return 'audio/webm';
    default:
      return 'application/octet-stream';
  }
}

/// isGifLikeUrl reports whether a video URL is really a silent, looping GIF
/// rendition: known GIF-CDN hosts (Tenor/Giphy share the `.mp4`/`.webm`
/// rendition rather than the `.gif`) or the `.gif.mp4` / `.gif.webm` filename
/// convention. These autoplay, loop, and mute rather than showing video chrome.
bool isGifLikeUrl(String url) {
  final uri = Uri.tryParse(url);
  if (uri == null) return false;
  final host = uri.host.toLowerCase();
  if (host == 'tenor.com' ||
      host.endsWith('.tenor.com') ||
      host == 'giphy.com' ||
      host.endsWith('.giphy.com')) {
    return true;
  }
  return RegExp(r'\.gif\.(mp4|webm)$', caseSensitive: false).hasMatch(uri.path);
}

/// isUnplayableVideo reports whether a video URL/MIME is a container that
/// cannot play inline, so the render path should offer a download instead of a
/// failing player. The declared MIME is checked first (extension-less Blossom
/// URLs), then the URL extension.
bool isUnplayableVideo(String url, {String? mime}) {
  final normalizedMime = mime?.toLowerCase().trim() ?? '';
  if (normalizedMime.isNotEmpty &&
      _unplayableVideoMimePrefixes.any(normalizedMime.startsWith)) {
    return true;
  }
  return _unplayableVideoExts.contains(_extensionOf(url));
}

/// _extensionOf returns the lowercase extension of the URL's last path segment,
/// or an empty string when there is none (extension-less Blossom blobs).
String _extensionOf(String url) {
  final uri = Uri.tryParse(url);
  final path = uri?.path.isNotEmpty == true ? uri!.path : url;
  final segment = path.split('/').last;
  final dot = segment.lastIndexOf('.');
  if (dot <= 0 || dot == segment.length - 1) return '';
  return segment.substring(dot + 1).toLowerCase();
}

/// The NIP-92 `dim` form: `<width>x<height>`, with a plain or typographic
/// multiplication sign between the two numbers.
final RegExp _dimPattern = RegExp(r'^\s*(\d+)\s*[xX×]\s*(\d+)\s*$');

/// parseMediaDim parses a NIP-92 `dim` value (`WxH`, e.g. `1280x720`) into its
/// pixel width and height. Returns null when the value is absent or malformed.
({int width, int height})? parseMediaDim(String dim) {
  final match = _dimPattern.firstMatch(dim);
  if (match == null) return null;
  final width = int.tryParse(match.group(1)!);
  final height = int.tryParse(match.group(2)!);
  if (width == null || height == null || width <= 0 || height <= 0) return null;
  return (width: width, height: height);
}

/// imageSizeFromBytes reads an encoded image's pixel size from its header
/// without decoding the pixels. Returns null when the bytes are not an image
/// Flutter can parse (or are an unsupported format such as SVG).
Future<Size?> imageSizeFromBytes(Uint8List bytes) async {
  ImmutableBuffer? buffer;
  ImageDescriptor? descriptor;
  try {
    buffer = await ImmutableBuffer.fromUint8List(bytes);
    descriptor = await ImageDescriptor.encoded(buffer);
    return Size(descriptor.width.toDouble(), descriptor.height.toDouble());
  } catch (_) {
    return null;
  } finally {
    descriptor?.dispose();
    buffer?.dispose();
  }
}

/// imageDimFromBytes reads an encoded image's pixel size and returns it as a
/// NIP-92 `dim` (`WxH`), so the sender can reserve the image's footprint in
/// every client before the bytes arrive. Header-only: it does not decode the
/// pixels. Returns an empty string when the bytes are not an image Flutter can
/// parse (the receiver then falls back to a fixed placeholder).
Future<String> imageDimFromBytes(Uint8List bytes) async {
  final size = await imageSizeFromBytes(bytes);
  if (size == null) return '';
  return '${size.width.round()}x${size.height.round()}';
}

/// mediaDisplaySize returns the size media declared as [dim] occupies once laid
/// out in a chat column: limited to [maxWidth], then its height capped at
/// [maxHeight], keeping the aspect ratio. This mirrors how `Image.memory` sizes
/// itself under those constraints, so a loading placeholder that uses the result
/// reserves the final footprint and the message does not jump when the bytes
/// arrive (a NIP-92 `dim` is the intrinsic pixel size, not the display size).
/// Returns null when [dim] is unknown/malformed or [maxWidth] is unbounded.
Size? mediaDisplaySize(
  String dim, {
  required double maxWidth,
  required double maxHeight,
}) {
  final parsed = parseMediaDim(dim);
  if (parsed == null || !maxWidth.isFinite || maxWidth <= 0) return null;
  var width = parsed.width.toDouble();
  var height = parsed.height.toDouble();
  if (width > maxWidth) {
    height *= maxWidth / width;
    width = maxWidth;
  }
  if (height > maxHeight) {
    width *= maxHeight / height;
    height = maxHeight;
  }
  return Size(width, height);
}
