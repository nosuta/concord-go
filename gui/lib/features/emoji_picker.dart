import 'package:material_ui/material_ui.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/loading_status.dart';
import 'package:concord/features/message_text.dart';
import 'package:concord/l10n/app_localizations.dart';

/// EmojiPickerButton is the composer's custom-emoji affordance: tapping it
/// opens a picker grouped by NIP-51 emoji pack. Selecting an emoji hands its
/// shortcode to [onSelected], which inserts `:shortcode:` into the field.
class EmojiPickerButton extends StatelessWidget {
  const EmojiPickerButton({
    super.key,
    required this.api,
    required this.onSelected,
    this.buttonKey,
  });

  final ConcordApi api;

  /// Called with the selected shortcode (without colons).
  final ValueChanged<String> onSelected;

  /// Key on the button so tests and hosts can target it.
  final Key? buttonKey;

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    return IconButton(
      key: buttonKey,
      tooltip: l.customEmoji,
      onPressed: () => _open(context),
      icon: const Icon(Icons.emoji_emotions_outlined),
    );
  }

  Future<void> _open(BuildContext context) async {
    final emoji = await showCustomEmojiPicker(context, api);
    if (emoji != null && emoji.shortcode.isNotEmpty) {
      onSelected(emoji.shortcode);
    }
  }
}

/// showCustomEmojiPicker opens the NIP-51 custom-emoji dialog and resolves to
/// the selected definition, or null when dismissed. The composer button and the
/// message reaction picker share it, so both offer the same small list of
/// favorite emoji packs instead of duplicating the dialog.
Future<EmojiFavorite?> showCustomEmojiPicker(
  BuildContext context,
  ConcordApi api,
) {
  return showDialog<EmojiFavorite>(
    context: context,
    builder: (_) => _EmojiPickerDialog(api: api),
  );
}

/// _EmojiPickerDialog is the modal custom-emoji list: one section per pack,
/// with a wrapped grid of image previews.
class _EmojiPickerDialog extends StatefulWidget {
  const _EmojiPickerDialog({required this.api});

  final ConcordApi api;

  @override
  State<_EmojiPickerDialog> createState() => _EmojiPickerDialogState();
}

class _EmojiPickerDialogState extends State<_EmojiPickerDialog> {
  late Future<List<EmojiPack>> _packs = widget.api.emojiPacks();

  void _retry() {
    setState(() => _packs = widget.api.emojiPacks(refresh: true));
  }

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    final theme = Theme.of(context);
    return Dialog(
      key: const Key('emoji-picker'),
      child: ConstrainedBox(
        constraints: const BoxConstraints(maxWidth: 480, maxHeight: 420),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            Padding(
              padding: const EdgeInsets.fromLTRB(16, 10, 8, 10),
              child: Row(
                children: [
                  Expanded(
                    child: Text(
                      l.customEmoji,
                      style: theme.textTheme.titleMedium,
                    ),
                  ),
                  IconButton(
                    tooltip: l.close,
                    onPressed: () => Navigator.of(context).pop(),
                    icon: const Icon(Icons.close, size: 20),
                  ),
                ],
              ),
            ),
            const Divider(height: 1),
            Flexible(
              child: FutureBuilder<List<EmojiPack>>(
                future: _packs,
                builder: (context, snapshot) {
                  if (snapshot.connectionState != ConnectionState.done) {
                    return Padding(
                      padding: const EdgeInsets.all(32),
                      child: LoadingStatus(
                        label: AppLocalizations.of(context).loadingEmoji,
                      ),
                    );
                  }
                  if (snapshot.hasError) {
                    return Padding(
                      padding: const EdgeInsets.all(24),
                      child: Column(
                        mainAxisSize: MainAxisSize.min,
                        children: [
                          Text(
                            l.actionFailed(l.customEmoji, '${snapshot.error}'),
                            textAlign: TextAlign.center,
                          ),
                          const SizedBox(height: 8),
                          TextButton(onPressed: _retry, child: Text(l.retry)),
                        ],
                      ),
                    );
                  }
                  final packs = snapshot.data ?? const <EmojiPack>[];
                  if (packs.isEmpty) {
                    return Padding(
                      padding: const EdgeInsets.all(24),
                      child: Text(
                        l.customEmojiEmpty,
                        textAlign: TextAlign.center,
                        style: theme.textTheme.bodyMedium?.copyWith(
                          color: theme.colorScheme.onSurfaceVariant,
                        ),
                      ),
                    );
                  }
                  return ListView(
                    padding: const EdgeInsets.fromLTRB(12, 10, 12, 12),
                    children: [
                      for (final pack in packs) _buildPack(context, pack),
                    ],
                  );
                },
              ),
            ),
          ],
        ),
      ),
    );
  }

  Widget _buildPack(BuildContext context, EmojiPack pack) {
    final l = AppLocalizations.of(context);
    final theme = Theme.of(context);
    final title = pack.isUnpacked
        ? l.customEmojiUnpacked
        : (pack.title.isNotEmpty ? pack.title : pack.address);
    return Padding(
      padding: const EdgeInsets.only(bottom: 12),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        mainAxisSize: MainAxisSize.min,
        children: [
          Padding(
            padding: const EdgeInsets.only(left: 4, bottom: 6),
            child: Text(
              title,
              maxLines: 1,
              overflow: TextOverflow.ellipsis,
              style: theme.textTheme.labelMedium?.copyWith(
                color: theme.colorScheme.onSurfaceVariant,
                fontWeight: FontWeight.bold,
              ),
            ),
          ),
          Wrap(
            spacing: 4,
            runSpacing: 4,
            children: [for (final emoji in pack.emojis) _buildEmoji(emoji)],
          ),
        ],
      ),
    );
  }

  Widget _buildEmoji(EmojiFavorite emoji) {
    return Tooltip(
      message: ':${emoji.shortcode}:',
      child: InkWell(
        key: Key('emoji-picker-emoji-${emoji.shortcode}'),
        borderRadius: BorderRadius.circular(6),
        onTap: () => Navigator.of(context).pop(emoji),
        child: Padding(
          padding: const EdgeInsets.all(4),
          child: CustomEmojiImage(
            shortcode: emoji.shortcode,
            url: emoji.url,
            size: 32,
          ),
        ),
      ),
    );
  }
}
