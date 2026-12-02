import 'package:material_ui/material_ui.dart';
import 'package:flutter/scheduler.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/hex_pattern_placeholder.dart';

/// UserAvatar renders one author's kind-0 avatar. It shows the deterministic
/// Nostr "key shape" for the pubkey only while there is no picture, or when the
/// picture fails to load. Once a picture is set the placeholder leaves the tree,
/// so a transparent PNG does not reveal it underneath (GUI-52).
class UserAvatar extends StatefulWidget {
  const UserAvatar({
    super.key,
    required this.pubkey,
    this.profile,
    this.radius = 16,
    this.imageOverride,
  });

  final String pubkey;
  final Profile? profile;
  final double radius;

  /// imageOverride replaces the profile picture's [NetworkImage] in tests, so a
  /// successfully-resolving image can be simulated without the network.
  @visibleForTesting
  final ImageProvider? imageOverride;

  @override
  State<UserAvatar> createState() => _UserAvatarState();
}

class _UserAvatarState extends State<UserAvatar> {
  /// _failed records that the picture's image stream errored, so the key-shape
  /// placeholder takes over instead of leaving an empty circle.
  bool _failed = false;

  /// _failedUrls remembers picture URLs that errored this session, so a rebuild
  /// (a scroll, a list churn) does not re-attempt a known-bad fetch. Avatars are
  /// static, so a failed URL rarely recovers, and a burst of failing CORS
  /// fetches on a large directory is what starved the Web main thread
  /// (WEB_WASM_NOTES §11). A reload starts fresh.
  static final Set<String> _failedUrls = <String>{};

  @override
  void didUpdateWidget(covariant UserAvatar oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.pubkey != widget.pubkey ||
        oldWidget.profile?.picture != widget.profile?.picture ||
        oldWidget.imageOverride != widget.imageOverride) {
      _failed = false;
    }
  }

  @override
  Widget build(BuildContext context) {
    final picture = widget.profile?.picture ?? '';
    final provider =
        widget.imageOverride ??
        (picture.isNotEmpty && !_failedUrls.contains(picture)
            ? NetworkImage(picture)
            : null);
    final hasPicture = provider != null && !_failed;
    return CircleAvatar(
      radius: widget.radius,
      // A transparent background keeps PNG transparency and avoids an M3
      // primaryContainer disc behind avatars with padding or alpha (GUI-46).
      backgroundColor: Colors.transparent,
      foregroundImage: hasPicture ? provider : null,
      onForegroundImageError: hasPicture
          ? (_, _) {
              _failedUrls.add(picture);
              // The listener can fire during paint, so defer the state change to
              // avoid "build scheduled during frame" (a post-frame setState).
              if (!mounted || _failed) return;
              SchedulerBinding.instance.addPostFrameCallback((_) {
                if (mounted && !_failed) setState(() => _failed = true);
              });
              SchedulerBinding.instance.scheduleFrame();
            }
          : null,
      // No placeholder while a picture is set: it would show through the
      // transparent regions of the image (GUI-52).
      child: hasPicture
          ? null
          : HexPatternPlaceholder(seed: widget.pubkey, size: widget.radius * 2),
    );
  }
}

/// resetUserAvatarFailures clears the session failed-URL memo, for tests.
@visibleForTesting
void resetUserAvatarFailures() => _UserAvatarState._failedUrls.clear();
