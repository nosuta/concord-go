import 'package:material_ui/material_ui.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/app_theme.dart';
import 'package:concord/features/emoji_picker.dart';
import 'package:concord/features/nostr_key.dart';
import 'package:concord/features/user_avatar.dart';
import 'package:concord/l10n/app_localizations.dart';

/// ReactionOption is one choice in the reaction picker: the display key (an
/// emoji or a `:shortcode:`), the NIP-30 image URL for a custom emoji (empty for
/// a native one), and the NIP-25 content to publish.
class ReactionOption {
  const ReactionOption({
    required this.key,
    required this.content,
    this.url = '',
  });

  final String key;
  final String content;
  final String url;
}

/// _nativeReactions is the fixed picker palette; the reaction keys double as
/// their own content except 👍/👎, which publish as the canonical `+`/`-`.
const List<ReactionOption> _nativeReactions = <ReactionOption>[
  ReactionOption(key: '👍', content: '+'),
  ReactionOption(key: '❤️', content: '❤️'),
  ReactionOption(key: '😂', content: '😂'),
  ReactionOption(key: '🎉', content: '🎉'),
  ReactionOption(key: '😮', content: '😮'),
  ReactionOption(key: '😢', content: '😢'),
  ReactionOption(key: '🔥', content: '🔥'),
];

/// reactionOptions returns the picker's options: the fixed native set plus any
/// NIP-30 custom emojis the message defines (keyed by shortcode to URL).
List<ReactionOption> reactionOptions({
  Map<String, String> emojis = const <String, String>{},
}) {
  return <ReactionOption>[
    ..._nativeReactions,
    for (final entry in emojis.entries)
      ReactionOption(
        key: ':${entry.key}:',
        content: ':${entry.key}:',
        url: entry.value,
      ),
  ];
}

/// pickFavoriteReaction opens the account's custom-emoji picker ([showCustomEmojiPicker])
/// and returns the selected favorite as a reaction option (`:shortcode:` plus
/// its NIP-30 image URL), or null when the user dismisses it. A reaction names
/// its own emoji definition, so the emoji does not have to appear in the
/// reacted-to message.
Future<ReactionOption?> pickFavoriteReaction(
  BuildContext context,
  ConcordApi api,
) async {
  final emoji = await showCustomEmojiPicker(context, api);
  if (emoji == null || emoji.shortcode.isEmpty) return null;
  return ReactionOption(
    key: ':${emoji.shortcode}:',
    content: ':${emoji.shortcode}:',
    url: emoji.url,
  );
}

/// ReactionBar renders a message's NIP-25 reaction pills. Tapping a pill opens
/// the list of accounts that reacted with it ([showReactionReactors]); adding a
/// reaction stays behind the "add reaction" affordance ([ReactionAddButton]) and
/// the touch action sheet, per the host's layout.
class ReactionBar extends StatelessWidget {
  const ReactionBar({
    super.key,
    required this.reactions,
    required this.onShowReactors,
  });

  final List<Reaction> reactions;
  final ValueChanged<Reaction> onShowReactors;

  @override
  Widget build(BuildContext context) {
    if (reactions.isEmpty) return const SizedBox.shrink();
    return Padding(
      padding: const EdgeInsets.only(top: 8),
      child: Wrap(
        spacing: 4,
        runSpacing: 4,
        children: <Widget>[
          for (final reaction in reactions) _pill(context, reaction),
        ],
      ),
    );
  }

  Widget _pill(BuildContext context, Reaction reaction) {
    final scheme = Theme.of(context).colorScheme;
    final selected = reaction.mine;
    return InkWell(
      key: Key('message-reaction-${reaction.key}'),
      borderRadius: BorderRadius.circular(16),
      onTap: () => onShowReactors(reaction),
      child: Container(
        padding: const EdgeInsets.symmetric(horizontal: 4, vertical: 2),
        decoration: BoxDecoration(
          color: selected
              ? scheme.primaryContainer
              // : scheme.surfaceContainerHighest,
              : null,
          borderRadius: BorderRadius.circular(10),
          border: Border.all(
            color: selected ? scheme.primary : Theme.of(context).dividerColor,
          ),
        ),
        child: Row(
          mainAxisSize: MainAxisSize.min,
          children: [
            reactionGlyph(context, reaction.key, reaction.url, 16),
            const SizedBox(width: 3),
            Text(
              '${reaction.count}',
              style: Theme.of(context).textTheme.labelSmall?.copyWith(
                color: selected
                    ? scheme.onPrimaryContainer
                    : AppTheme.muted(context),
              ),
            ),
          ],
        ),
      ),
    );
  }
}

/// showReactionReactors opens the bottom sheet that lists the accounts behind
/// one reaction pill: their avatar and display name, newest reaction first (the
/// engine's order), with the current account marked "You". Tapping a row opens
/// that account's profile. When the current account is among the reactors the
/// sheet also offers to retract its own reaction, so removing a reaction stays
/// one tap away after the pill moved to showing the list.
Future<void> showReactionReactors(
  BuildContext context, {
  required Reaction reaction,
  required String self,
  required Profile? Function(String pubkey) profileOf,
  required Future<void> Function(String pubkey) onOpenProfile,
  Future<void> Function()? onRemove,
}) async {
  final l = AppLocalizations.of(context);
  await showModalBottomSheet<void>(
    context: context,
    builder: (sheetContext) {
      final theme = Theme.of(sheetContext);
      return SafeArea(
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxHeight: 420),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              Padding(
                padding: const EdgeInsets.fromLTRB(20, 16, 20, 10),
                child: Row(
                  children: [
                    reactionGlyph(sheetContext, reaction.key, reaction.url, 22),
                    const SizedBox(width: 8),
                    Text(l.reactions, style: theme.textTheme.titleMedium),
                    const Spacer(),
                    Text(
                      '${reaction.count}',
                      style: theme.textTheme.labelMedium?.copyWith(
                        color: AppTheme.muted(sheetContext),
                      ),
                    ),
                  ],
                ),
              ),
              const Divider(height: 1),
              Flexible(
                child: ListView.builder(
                  shrinkWrap: true,
                  itemCount: reaction.reactors.length,
                  itemBuilder: (context, index) {
                    final pubkey = reaction.reactors[index];
                    final profile = profileOf(pubkey);
                    final label = authorLabel(pubkey, profile);
                    return ListTile(
                      key: Key('reactor-$pubkey'),
                      leading: UserAvatar(
                        pubkey: pubkey,
                        profile: profile,
                        radius: 18,
                      ),
                      title: Text(label.name),
                      trailing: pubkey == self ? Text(l.you) : null,
                      onTap: () {
                        Navigator.of(sheetContext).pop();
                        onOpenProfile(pubkey);
                      },
                    );
                  },
                ),
              ),
              if (onRemove != null && reaction.mine) ...[
                const Divider(height: 1),
                ListTile(
                  key: const Key('reaction-remove'),
                  leading: const Icon(Icons.delete_outline),
                  title: Text(l.removeReaction),
                  onTap: () {
                    Navigator.of(sheetContext).pop();
                    onRemove();
                  },
                ),
              ],
            ],
          ),
        ),
      );
    },
  );
}

/// reactionGlyph renders a reaction key: a custom emoji's image when it has a
/// URL, the literal key text otherwise (and as the image's error fallback).
Widget reactionGlyph(
  BuildContext context,
  String key,
  String url,
  double size,
) {
  if (url.isEmpty) {
    // Match the custom emoji image's height so reaction pills do not grow
    // taller for a native emoji than for a custom one. `height: 1` collapses
    // the emoji font's taller line box to the point size (the glyph itself is
    // unchanged), so nothing is clipped; the width stays intrinsic so the
    // glyph sits naturally instead of being pushed sideways in a fixed box.
    return SizedBox(
      height: size,
      child: Text(
        key,
        style: TextStyle(fontSize: size, height: 1),
        overflow: TextOverflow.visible,
        softWrap: false,
      ),
    );
  }
  return SizedBox(
    width: size,
    height: size,
    child: Image.network(
      url,
      width: size,
      height: size,
      fit: BoxFit.contain,
      gaplessPlayback: true,
      errorBuilder: (context, error, stackTrace) =>
          Text(key, style: TextStyle(fontSize: size)),
    ),
  );
}

/// ReactionAddButton is the compact "add reaction" control: a small icon that
/// opens the picker ([options]). It is sized to a message header row on hover and
/// reused by the touch action sheet. When [api] is set the menu also offers the
/// account's custom emoji packs, matching the composer's emoji picker.
class ReactionAddButton extends StatelessWidget {
  const ReactionAddButton({
    super.key,
    required this.options,
    required this.onSelected,
    this.api,
    this.iconSize = 18,
  });

  final List<ReactionOption> options;
  final ValueChanged<ReactionOption> onSelected;

  /// api enables the custom-emoji menu entry; data is only fetched when the
  /// entry is chosen, so opening the menu never waits on relays.
  final ConcordApi? api;
  final double iconSize;

  @override
  Widget build(BuildContext context) {
    return SizedBox(
      height: iconSize,
      child: PopupMenuButton<ReactionOption>(
        key: const Key('message-reaction-add'),
        tooltip: AppLocalizations.of(context).react,
        padding: EdgeInsets.zero,
        icon: Icon(
          Icons.add_reaction_outlined,
          size: iconSize,
          color: AppTheme.muted(context),
        ),
        style: IconButton.styleFrom(
          minimumSize: Size.zero,
          padding: EdgeInsets.zero,
          tapTargetSize: MaterialTapTargetSize.shrinkWrap,
        ),
        itemBuilder: (context) => <PopupMenuEntry<ReactionOption>>[
          for (final option in options)
            PopupMenuItem<ReactionOption>(
              value: option,
              height: 40,
              child: Row(
                children: [
                  reactionGlyph(context, option.key, option.url, 20),
                  if (option.url.isNotEmpty) ...[
                    const SizedBox(width: 10),
                    Text(option.key),
                  ],
                ],
              ),
            ),
          if (api != null) ...[
            const PopupMenuDivider(),
            PopupMenuItem<ReactionOption>(
              key: const Key('message-reaction-custom'),
              value: const _CustomReactionOption(),
              height: 40,
              child: Row(
                children: [
                  const Icon(Icons.emoji_emotions_outlined, size: 20),
                  const SizedBox(width: 10),
                  Text(AppLocalizations.of(context).customEmoji),
                ],
              ),
            ),
          ],
        ],
        onSelected: (option) {
          if (option is _CustomReactionOption) {
            _pickCustom(context);
            return;
          }
          onSelected(option);
        },
      ),
    );
  }

  Future<void> _pickCustom(BuildContext context) async {
    final api = this.api;
    if (api == null) return;
    final option = await pickFavoriteReaction(context, api);
    if (option != null) onSelected(option);
  }
}

/// _CustomReactionOption is the menu sentinel that asks for the favorite-emoji
/// picker; it is consumed by [ReactionAddButton], never passed to its callback.
class _CustomReactionOption extends ReactionOption {
  const _CustomReactionOption() : super(key: '', content: '');
}

/// ReactionCustomButton is the touch action sheet's custom-emoji affordance: it
/// opens the same favorite picker as [ReactionAddButton]'s last menu entry, so
/// the sheet does not have to list every favorite inline.
class ReactionCustomButton extends StatelessWidget {
  const ReactionCustomButton({
    super.key,
    required this.api,
    required this.onSelected,
    this.iconSize = 20,
  });

  final ConcordApi api;
  final ValueChanged<ReactionOption> onSelected;
  final double iconSize;

  @override
  Widget build(BuildContext context) {
    return IconButton(
      key: const Key('reaction-custom-add'),
      tooltip: AppLocalizations.of(context).customEmoji,
      icon: Icon(Icons.emoji_emotions_outlined, size: iconSize),
      onPressed: () async {
        final option = await pickFavoriteReaction(context, api);
        if (option != null) onSelected(option);
      },
    );
  }
}
