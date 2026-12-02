import 'package:flutter/services.dart';
import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/mention_field.dart';
import 'package:concord/features/message_text.dart';
import 'package:concord/features/nostr_key.dart';
import 'package:concord/l10n/app_localizations.dart';

import 'fake_concord_api.dart';

const String _fiatjaf =
    '3bf0c63fcb93463407af97a5e5ee64fa883d107ef9e558472c4eb9aaaefa459d';
const String _npub =
    'npub180cvv07tjdrrgpa0j7j7tmnyl2yr6yr7l8j4s3evf6u64th6gkwsyjh6w6';
// No profile: the fallback label is shortNpub = '0xlxvlh'.
const String _anon =
    '79be667ef9dcbbac55a06295ce870b07029bfcdb2dce28d959f2815b16f81798';

void main() {
  late FakeConcordApi api;
  late MentionController controller;
  late FocusNode focus;

  setUp(() {
    api = FakeConcordApi()
      ..membersByCommunity['com'] = const <Member>[
        Member(pubkey: _fiatjaf, present: true, kicked: false),
        Member(pubkey: _anon, present: true, kicked: false),
      ]
      ..profilesByPubkey[_fiatjaf] = const Profile(
        pubkey: _fiatjaf,
        name: 'fiatjaf',
        displayName: 'fiatjaf',
        about: '',
        picture: '',
        nip05: '',
      );
    controller = MentionController();
    focus = FocusNode();
  });

  tearDown(() {
    controller.dispose();
    focus.dispose();
  });

  Future<void> pumpField(WidgetTester tester) async {
    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(
          body: MentionField(
            controller: controller,
            focusNode: focus,
            api: api,
            community: 'com',
            fieldKey: const Key('mention-input'),
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();
  }

  // Type into the field and let the mention debounce elapse before the engine
  // search resolves.
  Future<void> enterMention(WidgetTester tester, String text) async {
    await tester.enterText(find.byKey(const Key('mention-input')), text);
    await tester.pump(const Duration(milliseconds: 200));
    await tester.pumpAndSettle();
  }

  testWidgets('dismisses focus on an outside tap on touch platforms', (
    tester,
  ) async {
    await pumpField(tester);

    final input = find.byKey(const Key('mention-input'));
    await tester.tap(input);
    await tester.pumpAndSettle();
    expect(focus.hasFocus, isTrue);

    // Below the field (and its tap region) but inside the app's tap surface.
    await tester.tapAt(tester.getBottomLeft(input) + const Offset(20, 80));
    await tester.pumpAndSettle();
    expect(focus.hasFocus, isFalse);
  }, variant: TargetPlatformVariant.only(TargetPlatform.android));

  testWidgets('suggests members by name and inserts an npub mention', (
    tester,
  ) async {
    await pumpField(tester);

    await enterMention(tester, 'hi @fi');

    expect(find.byKey(const Key('mention-suggestions')), findsOneWidget);
    expect(find.text('fiatjaf'), findsOneWidget);

    await tester.tap(find.byKey(const Key('mention-suggestion-$_fiatjaf')));
    await tester.pumpAndSettle();

    // The field shows the name; the wire content carries the NIP-27 URI.
    expect(find.text('@fiatjaf'), findsOneWidget);
    expect(controller.text.contains('@fi'), isFalse);
    expect(controller.wireContent.trim(), 'hi nostr:$_npub');
  });

  testWidgets('matches a profileless member by shortened npub', (tester) async {
    await pumpField(tester);

    await enterMention(tester, '@0xlxvlh');

    expect(find.byKey(const Key('mention-suggestion-$_anon')), findsOneWidget);
    expect(find.text('0xlxvlh'), findsOneWidget);

    await tester.tap(find.byKey(const Key('mention-suggestion-$_anon')));
    await tester.pumpAndSettle();

    expect(controller.wireContent.trim(), 'nostr:${encodeNpub(_anon)}');
  });

  testWidgets('shows no suggestions for a query that matches nothing', (
    tester,
  ) async {
    await pumpField(tester);

    await enterMention(tester, '@zzzz');

    expect(find.byKey(const Key('mention-suggestions')), findsNothing);
  });

  testWidgets('dismisses the list once the mention is picked', (tester) async {
    await pumpField(tester);

    await enterMention(tester, '@fia');
    expect(find.byKey(const Key('mention-suggestions')), findsOneWidget);

    await tester.tap(find.byKey(const Key('mention-suggestion-$_fiatjaf')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('mention-suggestions')), findsNothing);
  });

  testWidgets('suggests favorite custom emoji and inserts its token', (
    tester,
  ) async {
    api.emojiFavoriteList = const <EmojiFavorite>[
      EmojiFavorite(
        shortcode: 'party',
        url: 'https://example.com/party.png',
        pack: 'Packs',
      ),
      EmojiFavorite(shortcode: 'cat', url: 'https://example.com/cat.png'),
    ];
    await pumpField(tester);

    await enterMention(tester, 'hi :par');
    expect(find.byKey(const Key('mention-suggestion-party')), findsOneWidget);
    expect(find.text('Packs'), findsOneWidget);

    await tester.tap(find.byKey(const Key('mention-suggestion-party')));
    await tester.pumpAndSettle();

    // The wire content carries the NIP-30 token; the input renders the image.
    expect(controller.wireContent.trim(), 'hi :party:');
    expect(find.byType(CustomEmojiImage), findsOneWidget);
  });

  testWidgets('a lone colon opens the favorites list', (tester) async {
    api.emojiFavoriteList = const <EmojiFavorite>[
      EmojiFavorite(shortcode: 'cat', url: 'https://example.com/cat.png'),
    ];
    await pumpField(tester);

    await enterMention(tester, ':');
    expect(find.byKey(const Key('mention-suggestion-cat')), findsOneWidget);
  });

  group('custom emoji preview', () {
    setUp(() {
      api.emojiFavoriteList = const <EmojiFavorite>[
        EmojiFavorite(shortcode: 'party', url: 'https://example.com/party.png'),
      ];
    });

    testWidgets('renders a typed :shortcode: as the emoji inline', (
      tester,
    ) async {
      await pumpField(tester);
      await enterMention(tester, 'hi :party:');

      expect(find.byType(CustomEmojiImage), findsOneWidget);
      // The token left the editable text, so the field draws only the image;
      // the wire still carries the NIP-30 token.
      expect(controller.text, isNot(contains(':party:')));
      expect(controller.wireContent, 'hi :party:');
      // The caret stays at the end, so typing continues after the emoji.
      expect(controller.selection.extentOffset, controller.text.length);
    });

    testWidgets('keeps an unknown shortcode as literal text', (tester) async {
      await pumpField(tester);
      await enterMention(tester, 'hi :nope:');

      expect(find.byType(CustomEmojiImage), findsNothing);
      expect(controller.text, 'hi :nope:');
    });

    testWidgets('previews an emoji the picker inserts', (tester) async {
      await pumpField(tester);
      // The composer's emoji button inserts the raw token, like a paste.
      controller.insertText(':party:');
      await tester.pumpAndSettle();

      expect(find.byType(CustomEmojiImage), findsOneWidget);
      expect(controller.wireContent.trim(), ':party:');
    });

    testWidgets('deletes the emoji as one character', (tester) async {
      await pumpField(tester);
      await enterMention(tester, 'hi :party:');
      expect(find.byType(CustomEmojiImage), findsOneWidget);
      final before = controller.text.length;

      await tester.sendKeyEvent(LogicalKeyboardKey.backspace);
      await tester.pumpAndSettle();

      expect(controller.text.length, before - 1);
      expect(find.byType(CustomEmojiImage), findsNothing);
      expect(controller.wireContent, 'hi ');
    });

    testWidgets(
      'waits for a boundary when a longer favorite shares the prefix',
      (tester) async {
        api.emojiFavoriteList = const <EmojiFavorite>[
          EmojiFavorite(shortcode: 'sm', url: 'https://example.com/sm.png'),
          EmojiFavorite(
            shortcode: 'smile',
            url: 'https://example.com/smile.png',
          ),
        ];
        await pumpField(tester);

        // `:sm:` may still be on the way to `:smile:`, so it stays literal.
        await enterMention(tester, ':sm:');
        expect(find.byType(CustomEmojiImage), findsNothing);
        expect(controller.text, ':sm:');

        // A following space commits it as the shorter favorite.
        await enterMention(tester, ':sm: ');
        expect(find.byType(CustomEmojiImage), findsOneWidget);
        expect(controller.wireContent, ':sm: ');
      },
    );

    testWidgets('does not rewrite the head of a longer typed sequence', (
      tester,
    ) async {
      api.emojiFavoriteList = const <EmojiFavorite>[
        EmojiFavorite(shortcode: 'sm', url: 'https://example.com/sm.png'),
        EmojiFavorite(shortcode: 'smile', url: 'https://example.com/smile.png'),
      ];
      await pumpField(tester);

      await enterMention(tester, ':sm:ile:');
      expect(find.byType(CustomEmojiImage), findsNothing);
      expect(controller.text, ':sm:ile:');
    });

    test('keeps the caret and selection across the rewrite', () {
      const urls = <String, String>{'party': 'https://example.com/party.png'};
      const sentinel = '\uFDD0';
      final field = MentionController(text: ':party: ok');
      addTearDown(field.dispose);

      // End of ":party: ok": the caret follows the shorter text.
      field.selection = const TextSelection.collapsed(offset: 10);
      expect(field.previewCustomEmojis(urls), isTrue);
      expect(field.text, '$sentinel ok');
      expect(field.wireContent, ':party: ok');
      expect(field.selection.extentOffset, 4);

      // A caret inside the token lands just after the replacement.
      field.text = ':party: ok';
      field.selection = const TextSelection.collapsed(offset: 3);
      expect(field.previewCustomEmojis(urls), isTrue);
      expect(field.selection.extentOffset, 1);

      // A caret before the token does not move.
      field.text = 'hi :party:';
      field.selection = const TextSelection.collapsed(offset: 2);
      expect(field.previewCustomEmojis(urls), isTrue);
      expect(field.selection.extentOffset, 2);
    });
  });

  test('usedCustomEmojis keeps only tokens present in the content', () {
    const favorites = <EmojiFavorite>[
      EmojiFavorite(shortcode: 'party', url: 'https://example.com/a.png'),
      EmojiFavorite(shortcode: 'cat', url: 'https://example.com/b.png'),
      EmojiFavorite(shortcode: 'party', url: 'https://example.com/c.png'),
    ];
    final used = usedCustomEmojis('hi :party:', favorites);
    expect(used.length, 1);
    expect(used.single.shortcode, 'party');
    expect(used.single.url, 'https://example.com/a.png');
  });

  testWidgets('suggests a role and sends it as a role tag', (tester) async {
    api.roleList = const <Role>[
      Role(
        id: 'role1',
        name: 'Moderators',
        permissions: 0,
        position: 1,
        color: 0,
        scopeServer: true,
        scopeChannel: '',
        mentionable: true,
      ),
    ];
    await pumpField(tester);

    await enterMention(tester, 'hi @Mod');
    expect(find.byKey(const Key('mention-suggestion-role1')), findsOneWidget);
    await tester.tap(find.byKey(const Key('mention-suggestion-role1')));
    await tester.pumpAndSettle();

    // The field shows @Name (the text binding the engine checks), while the
    // wire payload carries both the name and the separate role id.
    expect(find.text('@Moderators'), findsOneWidget);
    expect(controller.wireContent, contains('@Moderators'));
    expect(controller.roleMentions, <String>['role1']);

    controller.clear();
    expect(controller.roleMentions, isEmpty);
  });

  test('insertText places a token at the caret with a trailing space', () {
    final text = MentionController(text: 'hello world');
    text.selection = const TextSelection.collapsed(offset: 5);
    text.insertText(':cat:');
    expect(text.text, 'hello:cat: world');
    expect(text.selection.extentOffset, 10);

    text.selection = TextSelection.collapsed(offset: text.text.length);
    text.insertText(':dog:');
    expect(text.text, 'hello:cat: world:dog: ');
    text.dispose();
  });

  test('a lone mention counts as content and survives clear', () {
    final mentioned = MentionController();
    mentioned.insertMention(
      start: 0,
      end: 0,
      candidate: const MentionCandidate(pubkey: _fiatjaf, label: 'fiatjaf'),
    );
    expect(mentioned.text, isNot('@fiatjaf'));
    expect(mentioned.hasContent, isTrue);
    expect(mentioned.wireContent.trim(), 'nostr:$_npub');

    mentioned.clear();
    expect(mentioned.wireContent, isEmpty);
    expect(mentioned.hasContent, isFalse);
    mentioned.dispose();
  });
}
