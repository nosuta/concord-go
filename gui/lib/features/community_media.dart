import 'dart:async';
import 'dart:typed_data';

import 'package:material_ui/material_ui.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/hex_pattern_placeholder.dart';

/// CommunityMediaCache fetches and decrypts CORD-02 §6 community media (icon,
/// banner). The fetch and the AES work happen in the Go worker
/// (`CommunityService.GetMedia`), so the Dart UI thread only renders the
/// bytes; a Dart-side pointycastle decrypt froze the screen for large banners
/// (GUI-29). Results (including misses) are cached per URL so a rebuild does
/// not refetch.
class CommunityMediaCache {
  CommunityMediaCache._();

  /// api is the repository the cache calls. It is set once at app startup
  /// (main.dart). Null (e.g. a bare widget test) makes load resolve to empty,
  /// so callers render their fallback.
  static ConcordApi? api;

  /// _retryAfter is how long a failed fetch is remembered before a rebuild
  /// retries it. A transient fetch/RPC failure must not hide the media for the
  /// rest of the session; a permanent miss stays cheap because a rebuild
  /// within the cooldown still resolves to empty.
  static const Duration _retryAfter = Duration(seconds: 20);

  static final Map<String, Future<Uint8List?>> _futures =
      <String, Future<Uint8List?>>{};
  static final Map<String, DateTime> _failedAt = <String, DateTime>{};

  /// _key identifies a fetch by its full reference. Two references can share a
  /// URL but differ by key/nonce (an encrypted chat attachment versus the same
  /// Blossom URL pasted in the body as plaintext), so caching by URL alone would
  /// hand one the other's bytes (the ciphertext) and break playback/render.
  static String _key(MediaRef pointer) =>
      '${pointer.url}\u0000${pointer.key}\u0000${pointer.nonce}\u0000${pointer.hash}';

  /// load resolves a pointer to image bytes, or null when absent/unreadable.
  static Future<Uint8List?> load(MediaRef? pointer) {
    final client = api;
    if (pointer == null || pointer.isEmpty || client == null) {
      return Future<Uint8List?>.value();
    }
    final key = _key(pointer);
    final failedAt = _failedAt[key];
    if (failedAt != null && DateTime.now().difference(failedAt) < _retryAfter) {
      return Future<Uint8List?>.value();
    }
    return _futures.putIfAbsent(key, () {
      final future = client.getMedia(pointer);
      // Evict a miss or an error once it settles so a later rebuild retries;
      // successful bytes stay cached. The original future is still returned to
      // the caller, so the error is observed (and does not go unhandled).
      future.then(
        (bytes) {
          if (bytes == null || bytes.isEmpty) {
            _failedAt[key] = DateTime.now();
            _futures.remove(key);
          }
        },
        onError: (_) {
          _failedAt[key] = DateTime.now();
          _futures.remove(key);
        },
      );
      return future;
    });
  }

  /// clear drops every cached result, for tests and logout.
  static void clear() {
    _futures.clear();
    _failedAt.clear();
  }

  /// clearFailures drops the retry cooldowns so a test can force a retry
  /// without waiting out [_retryAfter].
  @visibleForTesting
  static void clearFailures() {
    _failedAt.clear();
  }
}

/// CommunityIcon renders a community's CORD-02 §6 icon, falling back to the
/// community's initial.
class CommunityIcon extends StatelessWidget {
  const CommunityIcon({super.key, required this.community, this.size = 40});

  final Community community;
  final double size;

  @override
  Widget build(BuildContext context) {
    return FutureBuilder<Uint8List?>(
      future: CommunityMediaCache.load(community.icon),
      builder: (context, snapshot) {
        final bytes = snapshot.data;
        if (bytes != null) {
          return ClipRRect(
            borderRadius: BorderRadius.circular(size * 0.32),
            child: Image.memory(
              bytes,
              width: size,
              height: size,
              fit: BoxFit.cover,
              gaplessPlayback: true,
              errorBuilder: (_, _, _) => _fallback(),
            ),
          );
        }
        return _fallback();
      },
    );
  }

  Widget _fallback() {
    // The placeholder is drawn on a transparent background so a selected
    // community looks the same as the others (GUI-55).
    return HexPatternPlaceholder(
      seed: community.id,
      size: size,
      borderRadius: BorderRadius.circular(size * 0.32),
    );
  }
}

/// CommunityBanner renders a community's CORD-02 §6 banner over [height].
///
/// A community with no banner pointer reserves no space at all. The old
/// gradient placeholder read as a real banner and pushed the channel list down,
/// so it was removed (GUI-48); a pointer whose bytes are missing or fail to
/// fetch is treated the same way.
class CommunityBanner extends StatelessWidget {
  const CommunityBanner({super.key, required this.community, this.height = 96});

  final Community community;
  final double height;

  @override
  Widget build(BuildContext context) {
    final pointer = community.banner;
    if (pointer == null) return const SizedBox.shrink();
    return FutureBuilder<Uint8List?>(
      future: CommunityMediaCache.load(pointer),
      builder: (context, snapshot) {
        final bytes = snapshot.data;
        if (bytes == null) return const SizedBox.shrink();
        return SizedBox(
          height: height,
          width: double.infinity,
          child: Image.memory(
            bytes,
            fit: BoxFit.cover,
            gaplessPlayback: true,
            errorBuilder: (_, _, _) => const SizedBox.shrink(),
          ),
        );
      },
    );
  }
}
