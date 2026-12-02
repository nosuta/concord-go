import 'package:material_ui/material_ui.dart';

/// NotificationBadge is the small red dot that marks a community or channel
/// with unread mentions (GUI-95). It is the conventional notification badge: a
/// filled circle pinned to the top-right corner of an icon. Callers position it
/// with [BadgedIcon] or a [Positioned] in a [Stack].
class NotificationBadge extends StatelessWidget {
  const NotificationBadge({super.key, this.size = 10, this.borderWidth = 1.5});

  /// Diameter of the dot.
  final double size;

  /// Width of the ring drawn around the dot in the surface color.
  final double borderWidth;

  @override
  Widget build(BuildContext context) {
    return Container(
      width: size,
      height: size,
      decoration: BoxDecoration(
        color: Theme.of(context).colorScheme.error,
        shape: BoxShape.circle,
        // A surface-colored ring separates the dot from the icon it overlaps,
        // so it stays legible on either a light or a dark icon.
        border: Border.all(
          color: Theme.of(context).colorScheme.surface,
          width: borderWidth,
        ),
      ),
    );
  }
}

/// BadgedIcon overlays a [NotificationBadge] on the top-right corner of [child]
/// when [showBadge] is true (GUI-95). The child keeps its own size and
/// alignment; the dot paints just outside its top-right corner, so a host must
/// not clip the overflowing pixels.
class BadgedIcon extends StatelessWidget {
  const BadgedIcon({
    super.key,
    required this.child,
    this.showBadge = false,
    this.badgeKey,
    this.badgeSize = 10,
  });

  final Widget child;
  final bool showBadge;

  /// Key for the badge dot, so tests can find one item's badge.
  final Key? badgeKey;

  final double badgeSize;

  @override
  Widget build(BuildContext context) {
    if (!showBadge) return child;
    return Stack(
      clipBehavior: Clip.none,
      children: [
        child,
        Positioned(
          top: -2,
          right: -2,
          child: NotificationBadge(key: badgeKey, size: badgeSize),
        ),
      ],
    );
  }
}
