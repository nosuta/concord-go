import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/emoji_picker.dart';
import 'package:concord/l10n/app_localizations.dart';

import 'fake_concord_api.dart';

void main() {
  late FakeConcordApi api;

  setUp(() {
    api = FakeConcordApi();
  });

  Widget wrap(Widget child) => MaterialApp(
    localizationsDelegates: AppLocalizations.localizationsDelegates,
    supportedLocales: AppLocalizations.supportedLocales,
    home: Scaffold(body: child),
  );

  testWidgets('groups favorites by pack and returns the selected shortcode', (
    tester,
  ) async {
    api.emojiPackList = const <EmojiPack>[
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
      EmojiPack(
        title: '',
        emojis: <EmojiFavorite>[
          EmojiFavorite(shortcode: 'star', url: 'https://example.com/star.png'),
        ],
      ),
    ];
    String? selected;
    await tester.pumpWidget(
      wrap(
        EmojiPickerButton(
          api: api,
          buttonKey: const Key('emoji-button'),
          onSelected: (shortcode) => selected = shortcode,
        ),
      ),
    );

    await tester.tap(find.byKey(const Key('emoji-button')));
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('emoji-picker')), findsOneWidget);
    expect(find.text('Cats'), findsOneWidget);
    expect(find.text('Other favorites'), findsOneWidget);

    await tester.tap(find.byKey(const Key('emoji-picker-emoji-cat')));
    await tester.pumpAndSettle();

    expect(selected, 'cat');
    expect(find.byKey(const Key('emoji-picker')), findsNothing);
  });

  testWidgets('shows the empty state when there are no favorites', (
    tester,
  ) async {
    await tester.pumpWidget(
      wrap(
        EmojiPickerButton(
          api: api,
          buttonKey: const Key('emoji-button'),
          onSelected: (_) {},
        ),
      ),
    );
    await tester.tap(find.byKey(const Key('emoji-button')));
    await tester.pumpAndSettle();

    expect(find.textContaining('favorite custom emoji'), findsOneWidget);
    expect(find.byKey(const Key('emoji-picker')), findsOneWidget);
  });
}
