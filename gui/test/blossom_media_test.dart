import 'dart:convert' show base64Decode;
import 'dart:ui' show Size;

import 'package:flutter_test/flutter_test.dart';

import 'package:concord/features/blossom_media.dart';

const String _sha =
    '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef';

void main() {
  group('mediaKind', () {
    test('classifies image extensions case-insensitively', () {
      expect(
        mediaKind('https://blossom.example/$_sha.png'),
        BlossomMediaKind.image,
      );
      expect(
        mediaKind('https://blossom.example/$_sha.JPG'),
        BlossomMediaKind.image,
      );
      expect(
        mediaKind('https://blossom.example/$_sha.webp?v=1'),
        BlossomMediaKind.image,
      );
      expect(
        mediaKind('https://blossom.example/$_sha.svg'),
        BlossomMediaKind.image,
      );
    });

    test('classifies video and audio extensions', () {
      expect(mediaKind('https://b.example/$_sha.mp4'), BlossomMediaKind.video);
      expect(mediaKind('https://b.example/$_sha.webm'), BlossomMediaKind.video);
      expect(mediaKind('https://b.example/$_sha.mp3'), BlossomMediaKind.audio);
      expect(mediaKind('https://b.example/$_sha.weba'), BlossomMediaKind.audio);
      expect(mediaKind('https://b.example/$_sha.ogg'), BlossomMediaKind.audio);
    });

    test('a declared MIME wins over the extension', () {
      expect(
        mediaKind('https://b.example/$_sha', mime: 'image/png'),
        BlossomMediaKind.image,
      );
      expect(
        mediaKind('https://b.example/$_sha', mime: 'video/mp4'),
        BlossomMediaKind.video,
      );
      expect(
        mediaKind('https://b.example/$_sha', mime: 'audio/mpeg'),
        BlossomMediaKind.audio,
      );
      // A declared image MIME beats a misleading extension.
      expect(
        mediaKind('https://b.example/$_sha.bin', mime: 'IMAGE/GIF'),
        BlossomMediaKind.image,
      );
    });

    test('returns null for non-media and extension-less URLs', () {
      expect(mediaKind('https://example.com/page'), isNull);
      expect(mediaKind('https://blossom.example/$_sha'), isNull);
      expect(mediaKind('mailto:a@b.com'), isNull);
    });
  });

  group('mimeFromExt', () {
    test('maps media extensions to MIME types', () {
      expect(mimeFromExt('jpeg'), 'image/jpeg');
      expect(mimeFromExt('PNG'), 'image/png');
      expect(mimeFromExt('mp4'), 'video/mp4');
      expect(mimeFromExt('mov'), 'video/quicktime');
      expect(mimeFromExt('mpga'), 'audio/mpeg');
      expect(mimeFromExt('oga'), 'audio/ogg');
      expect(mimeFromExt('weba'), 'audio/webm');
    });

    test('falls back to octet-stream for unknown extensions', () {
      expect(mimeFromExt('xyz'), 'application/octet-stream');
    });
  });

  group('isGifLikeUrl', () {
    test('is true for GIF-CDN hosts and subdomains', () {
      expect(isGifLikeUrl('https://media.tenor.com/abc.mp4'), isTrue);
      expect(isGifLikeUrl('https://media1.giphy.com/abc.webm'), isTrue);
      expect(isGifLikeUrl('https://c.tenor.com/x'), isTrue);
    });

    test('is true for the .gif.mp4 convention', () {
      expect(isGifLikeUrl('https://example.com/cat.gif.mp4'), isTrue);
      expect(isGifLikeUrl('https://example.com/cat.gif.webm'), isTrue);
    });

    test('is false for a lookalike host and a plain video', () {
      expect(isGifLikeUrl('https://nottenor.com/abc.mp4'), isFalse);
      expect(isGifLikeUrl('https://example.com/abc.mp4'), isFalse);
    });
  });

  group('isUnplayableVideo', () {
    test('is true for browser-incompatible containers', () {
      expect(isUnplayableVideo('https://b.example/$_sha.avi'), isTrue);
      expect(isUnplayableVideo('https://b.example/$_sha.flv'), isTrue);
    });

    test('is true for the matching MIME of an extension-less URL', () {
      expect(
        isUnplayableVideo('https://b.example/$_sha', mime: 'video/x-msvideo'),
        isTrue,
      );
    });

    test('is false for playable containers', () {
      expect(isUnplayableVideo('https://b.example/$_sha.mp4'), isFalse);
      expect(isUnplayableVideo('https://b.example/$_sha.webm'), isFalse);
    });
  });

  group('parseMediaDim', () {
    test('parses a NIP-92 WxH value', () {
      expect(parseMediaDim('1280x720'), (width: 1280, height: 720));
      expect(parseMediaDim(' 1080 × 1920 '), (width: 1080, height: 1920));
    });

    test('rejects missing or malformed values', () {
      expect(parseMediaDim(''), isNull);
      expect(parseMediaDim('1280'), isNull);
      expect(parseMediaDim('1280x'), isNull);
      expect(parseMediaDim('0x720'), isNull);
      expect(parseMediaDim('axb'), isNull);
    });
  });

  group('imageDimFromBytes', () {
    test('reads the pixel size of an encoded PNG header', () async {
      const onePixelPng =
          'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8'
          '/x8AAwMCAO+ip1sAAAAASUVORK5CYII=';
      expect(await imageDimFromBytes(base64Decode(onePixelPng)), '1x1');
    });

    test('returns an empty dim for bytes that are not an image', () async {
      expect(await imageDimFromBytes(base64Decode('aGVsbG8=')), '');
    });
  });

  group('mediaDisplaySize', () {
    test('caps the width first, preserving the aspect ratio', () {
      // A wide photo fills the column at its natural ratio.
      expect(
        mediaDisplaySize('4000x3000', maxWidth: 320, maxHeight: 320),
        const Size(320, 240),
      );
    });

    test('does not stretch an image narrower than the column', () {
      expect(
        mediaDisplaySize('100x50', maxWidth: 320, maxHeight: 320),
        const Size(100, 50),
      );
    });

    test('caps the height after the width', () {
      // A tall photo is limited by the height cap, not by the full width.
      expect(
        mediaDisplaySize('1000x4000', maxWidth: 320, maxHeight: 320),
        const Size(80, 320),
      );
    });

    test('returns null when the size or the width bound is unknown', () {
      expect(mediaDisplaySize('', maxWidth: 320, maxHeight: 320), isNull);
      expect(
        mediaDisplaySize(
          '4000x3000',
          maxWidth: double.infinity,
          maxHeight: 320,
        ),
        isNull,
      );
    });
  });
}
