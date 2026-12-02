import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/data/concord_data.dart';
import 'package:concord/features/inbox_screen.dart';
import 'package:concord/l10n/app_localizations.dart';

import 'fake_concord_api.dart';

/// peer is a valid 64-hex pubkey so the npub-short label path is exercised.
const String peer =
    '1111111111111111111111111111111111111111111111111111111111111111';

Widget _wrap(Widget child) => MaterialApp(
  localizationsDelegates: AppLocalizations.localizationsDelegates,
  supportedLocales: AppLocalizations.supportedLocales,
  home: Scaffold(body: child),
);

void main() {
  setUp(ConcordData.clear);

  testWidgets('InboxList lists one row per peer with an unread indicator', (
    tester,
  ) async {
    await tester.pumpWidget(
      _wrap(
        SizedBox(
          width: 280,
          child: InboxList(
            conversations: const <DmConversation>[
              DmConversation(
                peer: peer,
                lastAt: 1000,
                lastText: 'hello there',
                unread: true,
                muted: false,
              ),
            ],
            profiles: const <String, Profile>{},
            selectedPeer: null,
            onSelect: (_) {},
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('inbox-row-$peer')), findsOneWidget);
    expect(find.byKey(const Key('inbox-unread-$peer')), findsOneWidget);
    expect(find.text('hello there'), findsOneWidget);
  });

  testWidgets('InboxScreen dismisses the keyboard on an outside tap on touch', (
    tester,
  ) async {
    final api = FakeConcordApi()..activeAccount = 'me';
    await tester.pumpWidget(_wrap(InboxScreen(api: api, peer: peer)));
    await tester.pumpAndSettle();

    final input = find.byKey(const Key('inbox-input'));
    final editable = find.descendant(
      of: input,
      matching: find.byType(EditableText),
    );
    await tester.tap(input);
    await tester.pumpAndSettle();
    expect(tester.widget<EditableText>(editable).focusNode.hasFocus, isTrue);

    // The empty thread area above the composer is outside its tap region.
    await tester.tapAt(tester.getCenter(find.byKey(const Key('inbox-screen'))));
    await tester.pumpAndSettle();
    expect(tester.widget<EditableText>(editable).focusNode.hasFocus, isFalse);
  }, variant: TargetPlatformVariant.only(TargetPlatform.android));

  testWidgets('InboxScreen loads a thread, marks it read, and sends', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..dmMessagesByPeer[peer] = <DmMessage>[
        const DmMessage(
          id: 'm1',
          peer: peer,
          author: peer,
          content: 'hello from peer',
          at: 1000,
          outgoing: false,
        ),
      ];

    await tester.pumpWidget(_wrap(InboxScreen(api: api, peer: peer)));
    await tester.pumpAndSettle();

    expect(find.text('hello from peer'), findsOneWidget);
    expect(api.dmReadMarkers, isNotEmpty);

    await tester.enterText(find.byKey(const Key('inbox-input')), 'yo');
    await tester.tap(find.byKey(const Key('inbox-send')));
    await tester.pumpAndSettle();

    expect(api.sentDms, <String>['yo']);
    expect(find.text('yo'), findsOneWidget);
  });

  testWidgets('InboxList separates requests and offers a mute/block menu', (
    tester,
  ) async {
    final actions = <String>[];
    await tester.pumpWidget(
      _wrap(
        SizedBox(
          width: 280,
          child: InboxList(
            conversations: const <DmConversation>[
              DmConversation(
                peer: peer,
                lastAt: 1000,
                lastText: 'hi',
                unread: true,
                muted: false,
                request: true,
              ),
            ],
            profiles: const <String, Profile>{},
            selectedPeer: null,
            onSelect: (_) {},
            onToggleMute: (_) => actions.add('mute'),
            onToggleBlock: (_) => actions.add('block'),
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();

    expect(find.text('Requests'), findsOneWidget);
    await tester.tap(find.byKey(const Key('inbox-menu-$peer')));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Mute'));
    await tester.pumpAndSettle();
    expect(actions, <String>['mute']);
  });

  testWidgets('InboxScreen disables the composer for a blocked peer', (
    tester,
  ) async {
    final api = FakeConcordApi();
    await tester.pumpWidget(
      _wrap(InboxScreen(api: api, peer: peer, blocked: true)),
    );
    await tester.pumpAndSettle();
    final field = tester.widget<TextField>(
      find.byKey(const Key('inbox-input')),
    );
    expect(field.enabled, isFalse);
  });

  testWidgets('InboxList shows an invite row and InboxScreen joins it', (
    tester,
  ) async {
    const link = 'https://app.example/invite/naddr1abc#ABCDEF';
    const invite = InboxInvite(
      id: link,
      kind: 'link',
      link: link,
      signer: 'signer',
      relays: <String>[],
      from: '',
      at: 1000,
      handled: false,
    );
    final api = FakeConcordApi();
    InboxInvite? joined;

    await tester.pumpWidget(
      _wrap(
        SizedBox(
          width: 280,
          child: InboxList(
            conversations: const <DmConversation>[],
            profiles: const <String, Profile>{},
            selectedPeer: null,
            onSelect: (_) {},
            invites: const <InboxInvite>[invite],
            onSelectInvite: (_) {},
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('inbox-invite-$link')), findsOneWidget);

    await tester.pumpWidget(
      _wrap(
        InboxScreen(
          api: api,
          invite: invite,
          onJoinInvite: (value) async => joined = value,
        ),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('inbox-invite-view')), findsOneWidget);
    await tester.tap(find.byKey(const Key('inbox-invite-join')));
    await tester.pumpAndSettle();
    expect(joined?.id, link);
  });

  testWidgets(
    'InboxScreen shows the bundled release notes in the system view',
    (tester) async {
      final api = FakeConcordApi();
      await tester.pumpWidget(_wrap(InboxScreen(api: api, system: true)));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('inbox-system')), findsOneWidget);
      expect(find.textContaining('NIP-17'), findsWidgets);
    },
  );

  testWidgets('InboxList shows a fixed system row', (tester) async {
    var selected = false;
    await tester.pumpWidget(
      _wrap(
        SizedBox(
          width: 280,
          child: InboxList(
            conversations: const <DmConversation>[],
            profiles: const <String, Profile>{},
            selectedPeer: null,
            onSelect: (_) {},
            onSelectSystem: () => selected = true,
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('inbox-row-system')));
    await tester.pumpAndSettle();
    expect(selected, isTrue);
  });

  testWidgets('InboxList shows a fixed mentions row', (tester) async {
    var selected = false;
    await tester.pumpWidget(
      _wrap(
        SizedBox(
          width: 280,
          child: InboxList(
            conversations: const <DmConversation>[],
            profiles: const <String, Profile>{},
            selectedPeer: null,
            onSelect: (_) {},
            onSelectMentions: () => selected = true,
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('inbox-row-mentions')));
    await tester.pumpAndSettle();
    expect(selected, isTrue);
  });

  testWidgets('InboxScreen shows the mention box and opens a mention', (
    tester,
  ) async {
    final api = FakeConcordApi();
    InboxMention? opened;
    const mention = InboxMention(
      community: 'c',
      channel: 'ch',
      author: peer,
      content: 'hey you',
      at: 1000,
      id: 'm1',
    );
    await tester.pumpWidget(
      _wrap(
        InboxScreen(
          api: api,
          mentions: true,
          mentionList: const <InboxMention>[mention],
          onOpenMention: (value) => opened = value,
        ),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('inbox-mentions')), findsOneWidget);
    expect(find.text('hey you'), findsOneWidget);
    await tester.tap(find.byKey(const Key('inbox-mention-m1')));
    await tester.pumpAndSettle();
    expect(opened?.id, 'm1');
  });

  testWidgets('InboxList marks the system row unread for a new version', (
    tester,
  ) async {
    await tester.pumpWidget(
      _wrap(
        SizedBox(
          width: 280,
          child: InboxList(
            conversations: const <DmConversation>[],
            profiles: const <String, Profile>{},
            selectedPeer: null,
            onSelect: (_) {},
            onSelectSystem: () {},
            systemUnread: true,
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('inbox-unread-system')), findsOneWidget);
  });

  testWidgets('InboxList suppresses the unread mark for a muted conversation', (
    tester,
  ) async {
    await tester.pumpWidget(
      _wrap(
        SizedBox(
          width: 280,
          child: InboxList(
            conversations: const <DmConversation>[
              DmConversation(
                peer: peer,
                lastAt: 1000,
                lastText: 'hi',
                unread: true,
                muted: true,
              ),
            ],
            profiles: const <String, Profile>{},
            selectedPeer: null,
            onSelect: (_) {},
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('inbox-unread-$peer')), findsNothing);
  });

  testWidgets('InboxScreen shows the empty state without a peer', (
    tester,
  ) async {
    final api = FakeConcordApi();
    await tester.pumpWidget(_wrap(InboxScreen(api: api, peer: null)));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('inbox-screen')), findsOneWidget);
  });
}
