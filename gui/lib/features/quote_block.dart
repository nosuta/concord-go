import 'package:material_ui/material_ui.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/app_theme.dart';
import 'package:concord/features/hover_menu.dart';
import 'package:concord/features/message_text.dart';
import 'package:concord/features/user_avatar.dart';

/// QuoteBlock is the shared rendering of a NIP-C7 inline quote above a message
/// body: the quoted author's small avatar and a single-line excerpt of the
/// quoted text, or a fallback label when the target is unknown. The quoted
/// author's name is not shown. [onTap] reveals the quoted message when the host
/// can jump to it.
class QuoteBlock extends StatelessWidget {
  const QuoteBlock({
    super.key,
    this.author = '',
    this.profile,
    required this.text,
    this.onTap,
    this.emojis = const <String, String>{},
  });

  /// The quoted author's pubkey, used to draw their avatar. Empty when unknown.
  final String author;

  /// The quoted author's profile, for the avatar image.
  final Profile? profile;

  /// The quoted excerpt, or the localized fallback label.
  final String text;

  /// Optional tap handler that jumps to the quoted message.
  final VoidCallback? onTap;

  /// The quoted message's NIP-30 custom emojis, keyed by shortcode to URL, so
  /// an excerpt renders them inline like the full body does.
  final Map<String, String> emojis;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final muted = AppTheme.muted(context);
    return HoverBuilder(
      builder: (context, hovering) {
        final block = Container(
          margin: const EdgeInsets.symmetric(vertical: 6),
          padding: const EdgeInsets.fromLTRB(8, 4, 8, 4),
          decoration: BoxDecoration(
            // The quote rests on the chat background so it reads as part of the
            // conversation; hovering lifts it a step, like a message row, which
            // is also the Material hover tint ([ColorScheme.surfaceContainer]).
            color: hovering ? scheme.surfaceContainer : scheme.surface,
            border: Border(left: BorderSide(color: scheme.onSurface, width: 1)),
            // borderRadius: BorderRadius.circular(8),
          ),
          child: Row(
            mainAxisAlignment: MainAxisAlignment.start,
            mainAxisSize: MainAxisSize.min,
            children: [
              if (author.isNotEmpty)
                UserAvatar(pubkey: author, profile: profile, radius: 9)
              else
                Icon(Icons.account_circle, size: 18, color: muted),
              const SizedBox(width: 6),
              Flexible(
                child: MessageBody(
                  content: text,
                  emojis: emojis,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: Theme.of(
                    context,
                  ).textTheme.bodySmall?.copyWith(color: muted),
                ),
              ),
            ],
          ),
        );
        if (onTap == null) return block;
        return InkWell(onTap: onTap, child: block);
      },
    );
  }
}
