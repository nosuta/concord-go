import 'package:material_ui/material_ui.dart';

/// UnreadIndicator is the shared left-edge status mark for the community rail
/// and the channel list (GUI-54, GUI-70). It is flush with the container's left
/// edge: an unread row shows a small half-disc (flat left, round right), the
/// open row a tall bar. Hovering an unread row on Web/desktop stretches it to
/// an in-between pill; a read, unselected row has no mark but grows one from
/// zero on hover. The bar wins when a row is both open and unread.
class UnreadIndicator extends StatelessWidget {
  const UnreadIndicator({
    super.key,
    required this.id,
    required this.prefix,
    required this.selected,
    required this.unread,
    required this.hovered,
  });

  /// The row's id, used to key the mark so tests can find a specific row's
  /// state.
  final String id;

  /// Key prefix ("rail", "channel", ...) so the rail and the channel list keep
  /// distinct widget keys even for the same id.
  final String prefix;

  final bool selected;
  final bool unread;
  final bool hovered;

  /// Visible width. The mark is pinned to the container's left edge, so only
  /// the right half of a rounded pill is drawn (a half-disc when unread).
  static const double width = 4;

  static const double _unreadHeight = 8;
  static const double _hoverHeight = 20;
  static const double _selectedHeight = 40;

  @override
  Widget build(BuildContext context) {
    final double height;
    final String key;
    if (selected) {
      height = _selectedHeight;
      key = '$prefix-active-$id';
    } else if (unread) {
      height = hovered ? _hoverHeight : _unreadHeight;
      key = '$prefix-unread-$id';
    } else {
      // A read, unselected row has no mark, but hovering on Web/desktop grows
      // one from zero to the in-between pill (GUI-54).
      height = hovered ? _hoverHeight : 0;
      key = '$prefix-hover-$id';
    }
    return SizedBox(
      width: width,
      child: Center(
        child: AnimatedContainer(
          key: Key(key),
          duration: const Duration(milliseconds: 150),
          curve: Curves.easeOut,
          width: width,
          height: height,
          decoration: BoxDecoration(
            color: Theme.of(context).colorScheme.onSurface,
            // Only the right corners are rounded so the mark stays flush with
            // the edge ("left filled"). At height 8 a 4px radius makes a clean
            // half-disc.
            borderRadius: const BorderRadius.only(
              topRight: Radius.circular(4),
              bottomRight: Radius.circular(4),
            ),
          ),
        ),
      ),
    );
  }
}
