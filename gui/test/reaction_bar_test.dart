import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/reaction_bar.dart';
import 'package:concord/l10n/app_localizations.dart';

import 'fake_concord_api.dart';

void main() {
  testWidgets('native and custom reaction glyphs have the same height', (
    tester,
  ) async {
    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(
          body: Builder(
            builder: (context) => Row(
              children: [
                SizedBox(
                  key: const Key('native'),
                  child: reactionGlyph(context, '👍', '', 16),
                ),
                SizedBox(
                  key: const Key('custom'),
                  child: reactionGlyph(
                    context,
                    'party',
                    'https://example.com/party.png',
                    16,
                  ),
                ),
              ],
            ),
          ),
        ),
      ),
    );

    // The native emoji's font line box is taller than its point size; it is
    // collapsed to the custom emoji image's square so reaction pills stay the
    // same height regardless of kind.
    expect(tester.getSize(find.byKey(const Key('native'))).height, 16);
    expect(tester.getSize(find.byKey(const Key('custom'))).height, 16);

    // The glyph is not clipped: the line box is collapsed to the point size and
    // overflow stays visible rather than being cut on the right/bottom.
    final native = tester.widget<Text>(find.text('👍'));
    expect(native.style?.height, 1);
    expect(native.overflow, TextOverflow.visible);
  });

  testWidgets('adds a favorite custom emoji as a reaction', (tester) async {
    final api = FakeConcordApi()
      ..emojiPackList = const <EmojiPack>[
        EmojiPack(
          title: 'Cats',
          address: '30030:aa:cats',
          emojis: <EmojiFavorite>[
            EmojiFavorite(
              shortcode: 'cat',
              url: 'https://example.com/cat.png',
              pack: 'Cats',
            ),
          ],
        ),
      ];
    ReactionOption? picked;
    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(
          body: Center(
            child: ReactionAddButton(
              api: api,
              options: reactionOptions(),
              onSelected: (option) => picked = option,
            ),
          ),
        ),
      ),
    );

    await tester.tap(find.byKey(const Key('message-reaction-add')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('message-reaction-custom')));
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('emoji-picker')), findsOneWidget);
    await tester.tap(find.byKey(const Key('emoji-picker-emoji-cat')));
    await tester.pumpAndSettle();

    // The picked favorite becomes a `:shortcode:` reaction carrying its NIP-30
    // URL, so the engine can attach the definition to the outgoing event.
    expect(picked, isNotNull);
    expect(picked!.key, ':cat:');
    expect(picked!.content, ':cat:');
    expect(picked!.url, 'https://example.com/cat.png');
  });
}
