import 'package:flutter/foundation.dart';
import 'package:flutter/services.dart';
import 'package:material_ui/material_ui.dart';
import 'package:video_player/video_player.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/blossom_media.dart';
import 'package:concord/features/community_media.dart';
import 'package:concord/l10n/app_localizations.dart';
import 'package:concord/platform/video_source.dart';

/// BlossomVideoView plays one inline Blossom video. The bytes are fetched and,
/// when the media is encrypted, decrypted by the Go worker through
/// [CommunityMediaCache]; the player then reads a platform-local source (a Blob
/// URL on Web, a temp file on native), so playback stays same-origin and the
/// ciphertext never reaches the UI. GIF-like renditions autoplay, loop, and
/// mute; a container the platform cannot decode falls back to a short
/// "unavailable" note. Tapping the picture toggles playback, and the corner
/// button opens [BlossomVideoFullscreen] over the chat.
class BlossomVideoView extends StatefulWidget {
  const BlossomVideoView({
    super.key,
    required this.media,
    this.mime = '',
    this.dim = '',
    this.onFailed,
    this.debugSourceFactory,
  });

  /// The blob reference (url plus optional decryption key/nonce/hash).
  final MediaRef media;

  /// Declared MIME (from a NIP-92 `imeta` tag), used for the Blob/temp file.
  final String mime;

  /// NIP-92 `dim` (`WxH`) when known, used to reserve the player's footprint
  /// while it loads instead of a fixed 16:9 placeholder.
  final String dim;

  /// Called once when the video could not be fetched or played, so the body can
  /// show the raw link again.
  final ValueChanged<String>? onFailed;

  /// Overrides how fetched bytes become a player. A widget test injects a
  /// controller backed by a fake video platform, since a temp file (native) or
  /// a Blob (Web) needs plugins the test binding does not provide.
  @visibleForTesting
  final Future<BytesVideoSource> Function(Uint8List bytes, String mime)?
  debugSourceFactory;

  /// Maximum rendered height.
  static const double maxHeight = 360;

  @override
  State<BlossomVideoView> createState() => _BlossomVideoViewState();
}

class _BlossomVideoViewState extends State<BlossomVideoView> {
  BytesVideoSource? _source;
  bool _loading = true;
  bool _failed = false;
  String? _reason;
  bool _reportedFailure = false;

  /// True while [BlossomVideoFullscreen] is on top. A [VideoPlayerController]
  /// owns exactly one platform view, and routes below an opaque route keep
  /// their state, so the inline player is replaced by a black box meanwhile —
  /// building two `VideoPlayer`s from one controller duplicates the view on Web.
  bool _fullscreen = false;
  late final bool _gifLike = isGifLikeUrl(widget.media.url);
  late final bool _unplayable = isUnplayableVideo(
    widget.media.url,
    mime: widget.mime,
  );

  @override
  void initState() {
    super.initState();
    if (_unplayable) {
      _loading = false;
      _reportFailure();
    } else {
      _load();
    }
  }

  @override
  void dispose() {
    // A fullscreen route still plays this controller; it is disposed once that
    // route closes instead (see [_openFullscreen]).
    if (!_fullscreen) _source?.dispose();
    super.dispose();
  }

  /// _openFullscreen enlarges the player, mirroring the image lightbox. The
  /// route keeps the inline view's controller, so playback position, volume and
  /// play state carry over without re-fetching or re-decrypting the media.
  Future<void> _openFullscreen() async {
    final source = _source;
    if (source == null || _fullscreen) return;
    setState(() => _fullscreen = true);
    await Navigator.of(context).push<void>(
      MaterialPageRoute<void>(
        fullscreenDialog: true,
        builder: (_) => BlossomVideoFullscreen(controller: source.controller),
      ),
    );
    if (!mounted) {
      // The inline view was disposed while fullscreen was open; it could not
      // release the source then, so release it now that the route is gone.
      await source.dispose();
      return;
    }
    setState(() => _fullscreen = false);
  }

  /// _reportFailure tells the body once that the video cannot be displayed, so
  /// it restores the raw link. Deferred to after the frame because it can be
  /// called from build/initState.
  void _reportFailure() {
    if (_reportedFailure) return;
    _reportedFailure = true;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted) widget.onFailed?.call(widget.media.url);
    });
  }

  Future<void> _load() async {
    try {
      final bytes = await CommunityMediaCache.load(widget.media);
      if (!mounted) return;
      if (bytes == null || bytes.isEmpty) {
        debugPrint(
          '[BlossomVideoView] fetch empty for ${widget.media.url} '
          '(encrypted=${widget.media.encrypted})',
        );
        setState(() {
          _loading = false;
          _failed = true;
          _reason = 'fetch returned no bytes';
        });
        _reportFailure();
        return;
      }
      final createSource = widget.debugSourceFactory ?? createBytesVideoSource;
      final source = await createSource(bytes, widget.mime);
      if (!mounted) {
        await source.dispose();
        return;
      }
      if (_gifLike) {
        await source.controller.setLooping(true);
        await source.controller.setVolume(0);
        await source.controller.play();
      }
      setState(() {
        _source = source;
        _loading = false;
      });
    } catch (error) {
      debugPrint(
        '[BlossomVideoView] play failed for ${widget.media.url} '
        '(mime=${widget.mime}): $error',
      );
      if (!mounted) return;
      setState(() {
        _loading = false;
        _failed = true;
        _reason = '$error';
      });
      _reportFailure();
    }
  }

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    if (_loading) return _placeholder(context);
    final source = _source;
    if (_failed || _unplayable || source == null) {
      // Surface the failure reason in debug builds so a web/device issue is
      // diagnosable without a debugger.
      final label = kDebugMode && _reason != null
          ? '${l.mediaUnavailable} ($_reason)'
          : l.mediaUnavailable;
      return _unavailable(context, label);
    }
    final controller = source.controller;
    final ratio = controller.value.aspectRatio;
    final aspect = ratio.isFinite && ratio > 0 ? ratio : 16 / 9;
    if (_fullscreen) {
      // Keep the footprint (the lightbox is opaque, so nothing of this is
      // visible) but release the platform view to the fullscreen route.
      return ConstrainedBox(
        constraints: const BoxConstraints(
          maxHeight: BlossomVideoView.maxHeight,
        ),
        child: AspectRatio(
          aspectRatio: aspect,
          child: Container(color: Colors.black),
        ),
      );
    }
    return ConstrainedBox(
      constraints: const BoxConstraints(maxHeight: BlossomVideoView.maxHeight),
      child: ClipRRect(
        borderRadius: BorderRadius.circular(8),
        child: AspectRatio(
          aspectRatio: aspect,
          child: MouseRegion(
            cursor: SystemMouseCursors.click,
            child: GestureDetector(
              key: const Key('video-surface'),
              // Opaque so a tap anywhere in the frame toggles playback, also
              // where the picture itself does not report a hit. The fullscreen
              // button is hit-tested first and keeps its own tap.
              behavior: HitTestBehavior.opaque,
              onTap: () => controller.value.isPlaying
                  ? controller.pause()
                  : controller.play(),
              child: Stack(
                alignment: Alignment.bottomCenter,
                children: [
                  VideoPlayer(controller),
                  // GIF-like renditions autoplay muted and loop, so they skip
                  // the play toggle and scrubber but keep the fullscreen entry.
                  if (!_gifLike) _Controls(controller: controller),
                  Positioned(
                    top: 4,
                    right: 4,
                    child: IconButton(
                      key: const Key('video-open-fullscreen'),
                      tooltip: l.videoFullscreen,
                      onPressed: _openFullscreen,
                      icon: const Icon(Icons.fullscreen, size: 20),
                      style: IconButton.styleFrom(
                        foregroundColor: Colors.white,
                        backgroundColor: Colors.black54,
                        minimumSize: const Size(32, 32),
                        padding: EdgeInsets.zero,
                        tapTargetSize: MaterialTapTargetSize.shrinkWrap,
                      ),
                    ),
                  ),
                ],
              ),
            ),
          ),
        ),
      ),
    );
  }

  /// _placeholder reserves the player's footprint while loading. A known
  /// NIP-92 [dim] gives the real aspect ratio, so the timeline does not jump
  /// from 16:9 to the video's ratio once it initializes.
  Widget _placeholder(BuildContext context) {
    final dim = parseMediaDim(widget.dim);
    final ratio = dim == null ? 16 / 9 : dim.width / dim.height;
    return ConstrainedBox(
      constraints: const BoxConstraints(maxHeight: BlossomVideoView.maxHeight),
      child: AspectRatio(
        aspectRatio: ratio,
        child: Container(
          color: Theme.of(context).colorScheme.surfaceContainerHighest,
          alignment: Alignment.center,
          child: const SizedBox(
            height: 22,
            width: 22,
            child: CircularProgressIndicator(strokeWidth: 2),
          ),
        ),
      ),
    );
  }

  Widget _unavailable(BuildContext context, String label) {
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 10),
      decoration: BoxDecoration(
        color: Theme.of(context).colorScheme.surfaceContainerHighest,
        borderRadius: BorderRadius.circular(8),
      ),
      child: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          Icon(
            Icons.videocam_off,
            size: 18,
            color: Theme.of(context).colorScheme.onSurfaceVariant,
          ),
          const SizedBox(width: 8),
          Text(label, style: Theme.of(context).textTheme.bodySmall),
        ],
      ),
    );
  }
}

/// BlossomVideoFullscreen shows one chat video enlarged over a black backdrop,
/// the video counterpart of `BlossomLightbox`. It renders the inline view's
/// already-initialized controller, so opening it never refetches or re-decrypts
/// and playback simply continues; the inline view stops drawing its own
/// `VideoPlayer` while this route is on top (a controller has one platform
/// view). Escape or the close button returns to the chat.
class BlossomVideoFullscreen extends StatelessWidget {
  const BlossomVideoFullscreen({super.key, required this.controller});

  final VideoPlayerController controller;

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    final ratio = controller.value.aspectRatio;
    final aspect = ratio.isFinite && ratio > 0 ? ratio : 16 / 9;
    return CallbackShortcuts(
      // Escape closes the player like the close button. A PageRoute is not
      // barrier-dismissible, so Flutter's built-in Escape -> DismissIntent does
      // nothing inside a fullscreen page route; bind the key here.
      bindings: <ShortcutActivator, VoidCallback>{
        const SingleActivator(LogicalKeyboardKey.escape): () =>
            Navigator.of(context).maybePop(),
      },
      child: Focus(
        autofocus: true,
        child: Scaffold(
          backgroundColor: Colors.black,
          body: SafeArea(
            child: Stack(
              children: [
                Positioned.fill(
                  child: Center(
                    child: AspectRatio(
                      aspectRatio: aspect,
                      child: GestureDetector(
                        behavior: HitTestBehavior.opaque,
                        // A tap anywhere on the picture toggles playback, as in
                        // most video players; the chrome stops its own hits.
                        onTap: () => controller.value.isPlaying
                            ? controller.pause()
                            : controller.play(),
                        child: VideoPlayer(controller),
                      ),
                    ),
                  ),
                ),
                Positioned.fill(
                  child: _Controls(
                    controller: controller,
                    toggleKey: const Key('video-fullscreen-play-toggle'),
                    progressPadding: const EdgeInsets.fromLTRB(12, 8, 12, 8),
                  ),
                ),
                Positioned(
                  top: 8,
                  right: 8,
                  child: IconButton(
                    key: const Key('video-fullscreen-close'),
                    icon: const Icon(Icons.close, color: Colors.white),
                    tooltip: l.close,
                    onPressed: () => Navigator.of(context).maybePop(),
                  ),
                ),
              ],
            ),
          ),
        ),
      ),
    );
  }
}

/// _Controls is the minimal video chrome: a centre play toggle while paused and
/// a scrubber. While the video is playing the centre stays clear so the picture
/// is unobstructed; tapping the picture pauses it and brings the toggle back.
/// GIF-like renditions skip the chrome inline (they autoplay muted and loop).
class _Controls extends StatelessWidget {
  const _Controls({
    required this.controller,
    this.toggleKey = const Key('video-play-toggle'),
    this.progressPadding = const EdgeInsets.symmetric(
      horizontal: 8,
      vertical: 6,
    ),
  });

  final VideoPlayerController controller;

  /// The play/pause button's key; the fullscreen route uses its own so the two
  /// controls stay distinguishable in tests.
  final Key toggleKey;

  final EdgeInsets progressPadding;

  @override
  Widget build(BuildContext context) {
    return ValueListenableBuilder<VideoPlayerValue>(
      valueListenable: controller,
      builder: (context, value, _) => Stack(
        children: [
          // Playback owns the whole picture: an always-on pause icon sat in the
          // middle of every playing video and covered the content.
          if (!value.isPlaying)
            Center(
              child: IconButton.filledTonal(
                key: toggleKey,
                icon: const Icon(Icons.play_arrow),
                onPressed: controller.play,
              ),
            ),
          Align(
            alignment: Alignment.bottomCenter,
            child: VideoProgressIndicator(
              controller,
              allowScrubbing: true,
              padding: progressPadding,
            ),
          ),
        ],
      ),
    );
  }
}
