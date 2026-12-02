import 'package:fixnum/fixnum.dart';
import 'package:flutter/gestures.dart';
import 'package:material_ui/material_ui.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hexpattern/hexpattern.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/data/concord_data.dart';
import 'package:concord/features/loading_status.dart';
import 'package:concord/features/app_theme.dart';
import 'package:concord/features/message_text.dart';
import 'package:concord/features/nostr_key.dart';
import 'package:concord/features/permissions.dart';
import 'package:concord/features/timeline_screen.dart';
import 'package:concord/features/timeline_view.dart';
import 'package:concord/features/user_avatar.dart';
import 'package:concord/l10n/app_localizations.dart';
import 'package:concord/pb/event.pb.dart';

import 'fake_concord_api.dart';

const Community community = Community(
  id: 'com',
  account: 'me',
  name: 'Test',
  description: '',
  relays: <String>[],
  messageExpiration: 0,
  owner: 'me',
);

const Channel channel = Channel(
  id: 'chan',
  name: 'general',
  private: false,
  epoch: 0,
);

Event liveMessage(String content, String id, {String channelId = 'chan'}) =>
    Event(
      message: MessageEvent(
        community: 'com',
        channel: channelId,
        author: 'other',
        content: content,
        at: Int64(0),
        id: id,
      ),
    );

Event liveTyping(String author, int until, {String channelId = 'chan'}) =>
    Event(
      typing: TypingEvent(
        community: 'com',
        channel: channelId,
        author: author,
        until: Int64(until),
      ),
    );

void main() {
  setUp(ConcordData.clear);

  testWidgets('shows history, sends, and dedupes live messages', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[
        const Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'hello',
          at: 0,
          expiresAt: 0,
          id: 'm1',
        ),
      ]
      ..profilesByPubkey['other'] = const Profile(
        pubkey: 'other',
        name: 'other',
        displayName: 'Other User',
        about: '',
        picture: '',
        nip05: '',
      );

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('hello'), findsOneWidget);
    expect(find.text('Other User'), findsWidgets);

    await tester.enterText(find.byType(TextField), 'world');
    await tester.pumpAndSettle();
    await tester.tap(find.byIcon(Icons.send));
    await tester.pumpAndSettle();
    expect(api.sent, contains('world'));
    expect(find.text('world'), findsOneWidget);

    // A live copy of an already-loaded message is dropped by the dedupe set.
    api.events.add(liveMessage('hello', 'm1'));
    await tester.pump();
    await tester.pump();
    expect(find.text('hello'), findsOneWidget);

    // A live message from another channel is ignored.
    api.events.add(liveMessage('nope', 'm2', channelId: 'other'));
    await tester.pump();
    await tester.pump();
    expect(find.text('nope'), findsNothing);

    // A genuinely new live message is appended.
    api.events.add(liveMessage('fresh', 'm3'));
    await tester.pump();
    await tester.pump();
    expect(find.text('fresh'), findsOneWidget);

    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('shows a typing indicator and clears it on a message', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..profilesByPubkey['other'] = const Profile(
        pubkey: 'other',
        name: 'other',
        displayName: 'Other User',
        about: '',
        picture: '',
        nip05: '',
      );

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();

    final until = DateTime.now().millisecondsSinceEpoch + 8000;
    api.events.add(liveTyping('other', until));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('timeline-typing')), findsOneWidget);
    expect(find.textContaining('Other User'), findsWidgets);

    // A message from the author supersedes the indicator.
    api.events.add(liveMessage('hi there', 'm1'));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('timeline-typing')), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('sends a typing indicator while composing', (tester) async {
    final api = FakeConcordApi()..activeAccount = 'me';

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();

    await tester.enterText(find.byType(TextField), 'hey');
    await tester.pumpAndSettle();
    expect(api.sentTyping, contains('com/chan'));

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('loads older history on demand', (tester) async {
    final api = FakeConcordApi()..activeAccount = 'me';
    api.historyByChannel['chan'] = <Message>[
      for (var i = 0; i < 51; i++)
        Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'm$i',
          at: i,
          expiresAt: 0,
          id: 'm$i',
        ),
    ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();

    // Opens on the newest page (50 messages), so the oldest is not loaded and
    // the view starts at the bottom.
    expect(find.text('m50'), findsOneWidget);
    expect(find.text('m0'), findsNothing);

    // Scrolling to the top loads the older page automatically; the control is
    // gone once everything is loaded.
    await tester.drag(find.byType(ListView), const Offset(0, 10000));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('timeline-load-older')), findsNothing);
    expect(find.text('m0'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('loads older only after the scroll settles, not mid-drag', (
    tester,
  ) async {
    final api = FakeConcordApi()..activeAccount = 'me';
    api.historyByChannel['chan'] = <Message>[
      for (var i = 0; i < 51; i++)
        Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'm$i',
          at: i,
          expiresAt: 0,
          id: 'm$i',
        ),
    ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('m0'), findsNothing);

    // Drag to the top and hold: the older page must not load while the finger
    // is down (appending rows at the top mid-drag would disturb the gesture).
    final gesture = await tester.startGesture(
      tester.getCenter(find.byType(ListView)),
    );
    for (var i = 0; i < 10; i++) {
      await gesture.moveBy(const Offset(0, 1000));
      await tester.pump();
    }
    expect(find.text('m0'), findsNothing);

    // Releasing settles the scroll and loads the older page.
    await gesture.up();
    await tester.pumpAndSettle();
    expect(find.text('m0'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('keeps live messages in timestamp order', (tester) async {
    final api = FakeConcordApi()..activeAccount = 'me';
    api.historyByChannel['chan'] = <Message>[
      Message(
        community: 'com',
        channel: 'chan',
        author: 'other',
        content: 'newest',
        at: 3000,
        expiresAt: 0,
        id: 'n',
      ),
    ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();

    // Backfilled history arrives over the live stream out of order; the older
    // message must land above the newer one, not be appended below it.
    api.events.add(
      Event(
        message: MessageEvent(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'oldest',
          at: Int64(1000),
          id: 'o',
        ),
      ),
    );
    await tester.pump();
    await tester.pump();

    expect(find.text('oldest'), findsOneWidget);
    expect(
      tester.getTopLeft(find.text('oldest')).dy,
      lessThan(tester.getTopLeft(find.text('newest')).dy),
    );

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('a live message keeps the reading position when scrolled up', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(600, 500));
    final api = FakeConcordApi()..activeAccount = 'me';
    api.historyByChannel['chan'] = <Message>[
      for (var i = 0; i < 40; i++)
        Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'message $i',
          at: i * 1000,
          expiresAt: 0,
          id: 'm$i',
        ),
    ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(
          body: TimelineView(api: api, community: community, channel: channel),
        ),
      ),
    );
    await tester.pumpAndSettle();
    final controller = tester
        .widget<ListView>(find.byType(ListView))
        .controller!;
    expect(controller.offset, 0);

    // Scroll up to older messages.
    await tester.drag(find.byType(ListView), const Offset(0, 700));
    await tester.pumpAndSettle();
    final before = controller.offset;
    expect(before, greaterThan(0));

    // Remember the topmost visible message's screen position; the insertion
    // must not move it.
    final anchor = _topmostVisibleMessage(tester, 40);
    expect(anchor, isNotNull);
    final anchorText = anchor!;
    final anchorY = tester.getTopLeft(find.text(anchorText)).dy;

    // A new message arrives at the tail (the reversed list's bottom).
    api.events.add(
      Event(
        message: MessageEvent(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'live tail',
          at: Int64(41000),
          id: 'live',
        ),
      ),
    );
    await tester.pumpAndSettle();

    expect(tester.getTopLeft(find.text(anchorText)).dy, closeTo(anchorY, 1.0));
    expect(controller.offset, greaterThan(before));

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('reloads stored history on a sync event', (tester) async {
    final api = FakeConcordApi()..activeAccount = 'me';

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('late'), findsNothing);

    // Backfill is no longer emitted as MessageEvents (GUI-26); a finished sync
    // must make the timeline reopen the stored page.
    api.historyByChannel['chan'] = <Message>[
      const Message(
        community: 'com',
        channel: 'chan',
        author: 'other',
        content: 'late',
        at: 0,
        expiresAt: 0,
        id: 'late',
      ),
    ];
    api.events.add(
      Event(
        sync: SyncEvent(community: 'com', stored: 1, cursor: Int64(0)),
      ),
    );
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 350));
    await tester.pumpAndSettle();
    expect(find.text('late'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('pins a message, shows the pin bar, and unpins it', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[
        const Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'pin me',
          at: 0,
          expiresAt: 0,
          id: 'm1',
        ),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('timeline-pins')), findsNothing);

    // Pin through the per-message menu, revealed on hover (GUI-31).
    final menu = find.byKey(const Key('message-menu-m1'));
    final gesture = await tester.createGesture(kind: PointerDeviceKind.mouse);
    await gesture.addPointer(location: Offset.zero);
    addTearDown(gesture.removePointer);
    await gesture.moveTo(tester.getCenter(menu));
    await tester.pumpAndSettle();
    await tester.tap(menu);
    await tester.pumpAndSettle();
    await tester.tap(find.text('Pin message').last);
    await tester.pumpAndSettle();
    expect(api.pinnedMessages, contains('m1'));

    // The pin bar appears and opens the pinned list.
    expect(find.byKey(const Key('timeline-pins')), findsOneWidget);
    expect(find.text('1 pinned'), findsOneWidget);
    await tester.tap(find.byKey(const Key('timeline-pins')));
    await tester.pumpAndSettle();
    expect(find.text('pin me'), findsWidgets);

    // Unpin from the sheet.
    await tester.tap(find.byIcon(Icons.push_pin_outlined).last);
    await tester.pumpAndSettle();
    expect(api.unpinnedMessages, contains('m1'));
    expect(find.byKey(const Key('timeline-pins')), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  }, variant: TargetPlatformVariant.only(TargetPlatform.macOS));

  testWidgets('hides pin actions without PIN_MESSAGES', (tester) async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..permissionsResult = const CommunityPermissions(
        permissions: 0,
        owner: false,
      )
      ..historyByChannel['chan'] = <Message>[
        const Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'no pin',
          at: 0,
          expiresAt: 0,
          id: 'm1',
        ),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();

    final menu = find.byKey(const Key('message-menu-m1'));
    final gesture = await tester.createGesture(kind: PointerDeviceKind.mouse);
    await gesture.addPointer(location: Offset.zero);
    addTearDown(gesture.removePointer);
    await gesture.moveTo(tester.getCenter(menu));
    await tester.pumpAndSettle();
    await tester.tap(menu);
    await tester.pumpAndSettle();

    expect(find.text('Pin message'), findsNothing);
    expect(find.text('Unpin message'), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  }, variant: TargetPlatformVariant.only(TargetPlatform.macOS));

  testWidgets('hides the composer without SEND_MESSAGES', (tester) async {
    const readOnly = Channel(
      id: 'chan',
      name: 'announcements',
      private: false,
      epoch: 0,
      permissions: 0,
    );
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[
        const Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'read only',
          at: 0,
          expiresAt: 0,
          id: 'm1',
        ),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: readOnly),
      ),
    );
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('timeline-read-only')), findsOneWidget);
    expect(find.byKey(const Key('timeline-composer')), findsNothing);
    expect(find.byKey(const Key('timeline-input')), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('hides attach and reactions when their bits are denied', (
    tester,
  ) async {
    // Sending is allowed; attach and reactions are not.
    const limited = Channel(
      id: 'chan',
      name: 'general',
      private: false,
      epoch: 0,
      permissions: PermBits.sendMessages,
    );
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[
        const Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'limited',
          at: 0,
          expiresAt: 0,
          id: 'm1',
        ),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: limited),
      ),
    );
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('timeline-composer')), findsOneWidget);
    expect(find.byKey(const Key('timeline-attach')), findsNothing);

    final menu = find.byKey(const Key('message-menu-m1'));
    final gesture = await tester.createGesture(kind: PointerDeviceKind.mouse);
    await gesture.addPointer(location: Offset.zero);
    addTearDown(gesture.removePointer);
    await gesture.moveTo(tester.getCenter(menu));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('message-quote-action-m1')), findsOneWidget);
    expect(find.byKey(const Key('message-reaction-add')), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  }, variant: TargetPlatformVariant.only(TargetPlatform.macOS));

  testWidgets('renders a pinned message with links and its custom emoji', (
    tester,
  ) async {
    const bob =
        '0000000000000000000000000000000000000000000000000000000000000001';
    final bobNpub = encodeNpub(bob);
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..profilesByPubkey[bob] = const Profile(
        pubkey: bob,
        name: 'bob',
        displayName: 'Bob',
        about: '',
        picture: '',
        nip05: '',
      )
      ..pinsByChannel['chan'] = <PinnedMessage>[
        PinnedMessage(
          id: 'm1',
          community: 'com',
          channel: 'chan',
          author: 'other',
          content:
              'party :party: at https://example.com/longer/path/here and @$bobNpub',
          at: 0,
          edited: false,
          emojis: const <String, String>{
            'party': 'https://example.com/party.png',
          },
        ),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('timeline-pins')));
    await tester.pumpAndSettle();

    // The NIP-30 shortcode renders as the inline image (network failures in
    // tests make it fall back to the literal shortcode).
    expect(find.byType(CustomEmojiImage), findsOneWidget);
    // The URL is shortened, like in a message body.
    expect(find.textContaining('example.com/longer'), findsOneWidget);
    // A mention resolves to the author's kind-0 name.
    expect(find.textContaining('@Bob'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  }, variant: TargetPlatformVariant.only(TargetPlatform.macOS));

  testWidgets('tapping a pinned row jumps to the message in the timeline', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[
        const Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'pin me',
          at: 0,
          expiresAt: 0,
          id: 'm1',
        ),
      ]
      ..pinsByChannel['chan'] = <PinnedMessage>[
        const PinnedMessage(
          id: 'm1',
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'pin me',
          at: 0,
          edited: false,
        ),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('timeline-pins')));
    await tester.pumpAndSettle();

    // The row itself (not the unpin button) closes the sheet and moves the
    // timeline to the message.
    await tester.tap(find.byKey(const Key('pin-row-m1')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('timeline-highlight-m1')), findsOneWidget);
    expect(api.pinnedMessages, isNot(contains('m1')));

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  }, variant: TargetPlatformVariant.only(TargetPlatform.macOS));

  testWidgets('groups consecutive messages and adds date dividers', (
    tester,
  ) async {
    final now = DateTime.now();
    final t0 = DateTime(now.year, now.month, now.day, 9).millisecondsSinceEpoch;
    Message at(int offsetMs, String content, String id) => Message(
      community: 'com',
      channel: 'chan',
      author: 'other',
      content: content,
      at: t0 + offsetMs,
      expiresAt: 0,
      id: id,
    );
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[
        at(0, 'one', 'a1'),
        at(60000, 'two', 'a2'), // same author, within the group window
        at(10 * 60000, 'three', 'a3'), // same author, new group
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();

    expect(find.text('Today'), findsOneWidget);
    expect(find.text('one'), findsOneWidget);
    expect(find.text('two'), findsOneWidget);
    expect(find.text('three'), findsOneWidget);

    // Every post owns its hover toolbar now, including grouped continuations
    // (only the toolbar is unique per post; grouping still collapses the
    // avatar/name onto the group headers).
    expect(find.byKey(const Key('message-menu-a1')), findsOneWidget);
    expect(find.byKey(const Key('message-menu-a2')), findsOneWidget);
    expect(find.byKey(const Key('message-menu-a3')), findsOneWidget);
    expect(find.byType(UserAvatar), findsNWidgets(2));

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  }, variant: TargetPlatformVariant.only(TargetPlatform.macOS));

  testWidgets('a grouped continuation has its own working hover toolbar', (
    tester,
  ) async {
    final now = DateTime.now();
    final t0 = DateTime(now.year, now.month, now.day, 9).millisecondsSinceEpoch;
    Message at(int offsetMs, String content, String id) => Message(
      community: 'com',
      channel: 'chan',
      author: 'other',
      content: content,
      at: t0 + offsetMs,
      expiresAt: 0,
      id: id,
    );
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[
        at(0, 'one', 'a1'),
        at(60000, 'two', 'a2'), // same author, grouped under a1
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();

    // a2 is a continuation (no avatar/header), but revealing its own toolbar on
    // hover and opening the menu must work independently of a1 (GUI-31).
    final menu = find.byKey(const Key('message-menu-a2'));
    expect(menu, findsOneWidget);
    final gesture = await tester.createGesture(kind: PointerDeviceKind.mouse);
    await gesture.addPointer(location: Offset.zero);
    addTearDown(gesture.removePointer);
    await gesture.moveTo(tester.getCenter(menu));
    await tester.pumpAndSettle();
    await tester.tap(menu);
    await tester.pumpAndSettle();
    expect(find.text('Pin message'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  }, variant: TargetPlatformVariant.only(TargetPlatform.macOS));

  testWidgets('shows a continuation timestamp in the gutter on hover', (
    tester,
  ) async {
    final now = DateTime.now();
    final t0 = DateTime(now.year, now.month, now.day, 9).millisecondsSinceEpoch;
    Message at(int offsetMs, String content, String id) => Message(
      community: 'com',
      channel: 'chan',
      author: 'other',
      content: content,
      at: t0 + offsetMs,
      expiresAt: 0,
      id: id,
    );
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[
        at(0, 'one', 'a1'),
        at(60000, 'two', 'a2'), // same author, grouped under a1
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();

    // The group header carries its timestamp; the continuation does not until
    // the row is hovered, then it appears in the avatar gutter.
    expect(find.text('09:00'), findsOneWidget);
    expect(find.text('09:01'), findsNothing);

    final gesture = await tester.createGesture(kind: PointerDeviceKind.mouse);
    await gesture.addPointer(location: Offset.zero);
    addTearDown(gesture.removePointer);
    await gesture.moveTo(tester.getCenter(find.text('two')));
    await tester.pumpAndSettle();

    expect(find.text('09:01'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  }, variant: TargetPlatformVariant.only(TargetPlatform.macOS));

  testWidgets('shows a continuation timestamp always on touch platforms', (
    tester,
  ) async {
    final now = DateTime.now();
    final t0 = DateTime(now.year, now.month, now.day, 9).millisecondsSinceEpoch;
    Message at(int offsetMs, String content, String id) => Message(
      community: 'com',
      channel: 'chan',
      author: 'other',
      content: content,
      at: t0 + offsetMs,
      expiresAt: 0,
      id: id,
    );
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[
        at(0, 'one', 'a1'),
        at(60000, 'two', 'a2'), // same author, grouped under a1
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();

    // There is no hover on touch, so the continuation timestamp is shown
    // without any pointer interaction.
    expect(find.text('09:00'), findsOneWidget);
    expect(find.text('09:01'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  }, variant: TargetPlatformVariant.only(TargetPlatform.android));

  testWidgets('marks a CORD-06 key rotation in the timeline', (tester) async {
    final now = DateTime.now();
    final t0 = DateTime(now.year, now.month, now.day, 9).millisecondsSinceEpoch;
    Message at(int offsetMs, String content, String id) => Message(
      community: 'com',
      channel: 'chan',
      author: 'other',
      content: content,
      at: t0 + offsetMs,
      expiresAt: 0,
      id: id,
    );
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[
        at(0, 'before', 'b1'),
        at(60000, 'after', 'a1'),
      ]
      ..keyRotatedAtByChannel['chan'] = t0 + 30000;

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('timeline-key-rotated')), findsOneWidget);
    expect(find.text('Key rotated'), findsOneWidget);
    expect(find.text('before'), findsOneWidget);
    expect(find.text('after'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  }, variant: TargetPlatformVariant.only(TargetPlatform.macOS));

  testWidgets('opens message actions on tap on touch platforms (GUI-31)', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[
        const Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'tap me',
          at: 0,
          expiresAt: 0,
          id: 'm1',
        ),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();

    // The overflow trigger stays in the tree but is not revealed on touch; the
    // row tap opens the actions instead.
    await tester.tap(find.text('tap me'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Pin message').last);
    await tester.pumpAndSettle();
    expect(api.pinnedMessages, contains('m1'));

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  }, variant: TargetPlatformVariant.only(TargetPlatform.android));

  testWidgets('colors author names with their server role (GUI-42)', (
    tester,
  ) async {
    const modRole = Role(
      id: 'cccc',
      name: 'Mod',
      permissions: 0,
      position: 5,
      color: 0xff8800,
      scopeServer: true,
      scopeChannel: '',
    );
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..roleList = const <Role>[modRole]
      ..membersByCommunity['com'] = const <Member>[
        Member(
          pubkey: 'other',
          present: true,
          kicked: false,
          roleIds: <String>['cccc'],
        ),
      ]
      ..historyByChannel['chan'] = <Message>[
        const Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'hello',
          at: 0,
          expiresAt: 0,
          id: 'm1',
        ),
      ]
      ..profilesByPubkey['other'] = const Profile(
        pubkey: 'other',
        name: 'other',
        displayName: 'Other User',
        about: '',
        picture: '',
        nip05: '',
      );

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();

    final name = tester.widget<Text>(find.text('Other User').first);
    expect(name.style?.color, const Color(0xFFFF8800));
    // A real profile name is emphasized (bold, GUI-52).
    expect(name.style?.fontWeight, FontWeight.bold);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets(
    'never colors a role holder key shape with the role color (GUI-59)',
    (tester) async {
      // A real 64-char hex pubkey so the avatar renders the key shape rather than
      // a fallback.
      const author =
          '3bf0c63fcb93463407af97a5e5ee64fa883d107ef9e558472c4eb9aaaefa459d';
      const modRole = Role(
        id: 'cccc',
        name: 'Mod',
        permissions: 0,
        position: 5,
        color: 0xff8800,
        scopeServer: true,
        scopeChannel: '',
      );
      final api = FakeConcordApi()
        ..activeAccount = 'me'
        ..roleList = const <Role>[modRole]
        ..membersByCommunity['com'] = const <Member>[
          Member(
            pubkey: author,
            present: true,
            kicked: false,
            roleIds: <String>['cccc'],
          ),
        ]
        ..historyByChannel['chan'] = <Message>[
          const Message(
            community: 'com',
            channel: 'chan',
            author: author,
            content: 'hello',
            at: 0,
            expiresAt: 0,
            id: 'm1',
          ),
        ]
        ..profilesByPubkey[author] = const Profile(
          pubkey: author,
          name: 'other',
          displayName: 'Other User',
          about: '',
          picture: '',
          nip05: '',
        );

      await tester.pumpWidget(
        MaterialApp(
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: TimelineScreen(
            api: api,
            community: community,
            channel: channel,
          ),
        ),
      );
      await tester.pumpAndSettle();

      // The name keeps the role color, but the key-shape placeholder ignores it
      // and stays theme-colored (GUI-59).
      final name = tester.widget<Text>(find.text('Other User').first);
      expect(name.style?.color, const Color(0xFFFF8800));
      final patternFinder = find.byType(HexPattern);
      final pattern = tester.widget<HexPattern>(patternFinder);
      final placeholder = AppTheme.placeholder(tester.element(patternFinder));
      expect(pattern.start, placeholder);
      expect(pattern.end, placeholder);
      expect(pattern.start, isNot(const Color(0xFFFF8800)));

      await tester.pumpWidget(const SizedBox());
      await api.events.close();
      await api.presenceEvents.close();
    },
  );

  testWidgets(
    'colors the owner name with the theme owner color in chat (GUI-60)',
    (tester) async {
      // The shared community fixture's owner is 'me', so this author is the owner
      // even though they also hold a role: the owner color wins.
      const modRole = Role(
        id: 'cccc',
        name: 'Mod',
        permissions: 0,
        position: 5,
        color: 0xff8800,
        scopeServer: true,
        scopeChannel: '',
      );
      final api = FakeConcordApi()
        ..activeAccount = 'me'
        ..roleList = const <Role>[modRole]
        ..membersByCommunity['com'] = const <Member>[
          Member(
            pubkey: 'me',
            present: true,
            kicked: false,
            roleIds: <String>['cccc'],
          ),
        ]
        ..historyByChannel['chan'] = <Message>[
          const Message(
            community: 'com',
            channel: 'chan',
            author: 'me',
            content: 'hello',
            at: 0,
            expiresAt: 0,
            id: 'm1',
          ),
        ]
        ..profilesByPubkey['me'] = const Profile(
          pubkey: 'me',
          name: 'me',
          displayName: 'Owner User',
          about: '',
          picture: '',
          nip05: '',
        );

      await tester.pumpWidget(
        MaterialApp(
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: TimelineScreen(
            api: api,
            community: community,
            channel: channel,
          ),
        ),
      );
      await tester.pumpAndSettle();

      final finder = find.text('Owner User').first;
      final name = tester.widget<Text>(finder);
      expect(name.style?.color, AppTheme.owner(tester.element(finder)));
      expect(name.style?.color, isNot(const Color(0xFFFF8800)));

      await tester.pumpWidget(const SizedBox());
      await api.events.close();
      await api.presenceEvents.close();
    },
  );

  testWidgets('colors roleless author names with the theme foreground and key '
      'shapes theme-colored (GUI-52/59)', (tester) async {
    // A real 64-char hex pubkey: hexpattern requires that length, so a fake key
    // would fall back to an initial instead of the key shape.
    const author =
        '3bf0c63fcb93463407af97a5e5ee64fa883d107ef9e558472c4eb9aaaefa459d';
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..roleList = const <Role>[]
      ..membersByCommunity['com'] = const <Member>[
        Member(pubkey: author, present: true, kicked: false),
      ]
      ..historyByChannel['chan'] = <Message>[
        const Message(
          community: 'com',
          channel: 'chan',
          author: author,
          content: 'hello',
          at: 0,
          expiresAt: 0,
          id: 'm1',
        ),
      ]
      ..profilesByPubkey[author] = const Profile(
        pubkey: author,
        name: 'other',
        displayName: 'Other User',
        about: '',
        picture: '',
        nip05: '',
      );

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();

    // No role: the name follows the theme's onSurface foreground (the shadcn
    // neutral look), while the key-shape avatar uses the theme-aware
    // placeholder color (GUI-59), not the same value.
    final nameFinder = find.text('Other User').first;
    final name = tester.widget<Text>(nameFinder);
    expect(name.style?.color, AppTheme.members(tester.element(nameFinder)));
    final patternFinder = find.byType(HexPattern);
    final pattern = tester.widget<HexPattern>(patternFinder);
    final placeholder = AppTheme.placeholder(tester.element(patternFinder));
    expect(pattern.start, placeholder);
    expect(pattern.end, placeholder);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('de-emphasizes placeholder author names (GUI-52)', (
    tester,
  ) async {
    const author =
        '3bf0c63fcb93463407af97a5e5ee64fa883d107ef9e558472c4eb9aaaefa459d';
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      // No profile for the author, so the name is the npub placeholder.
      ..historyByChannel['chan'] = <Message>[
        const Message(
          community: 'com',
          channel: 'chan',
          author: author,
          content: 'hello',
          at: 0,
          expiresAt: 0,
          id: 'm1',
        ),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();

    final name = tester.widget<Text>(find.text(shortNpub(author)).first);
    expect(name.style?.fontWeight, FontWeight.normal);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('aligns the avatar top with the author name (GUI-50)', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[
        const Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'hello',
          at: 0,
          expiresAt: 0,
          id: 'm1',
        ),
      ]
      ..profilesByPubkey['other'] = const Profile(
        pubkey: 'other',
        name: 'other',
        displayName: 'Other User',
        about: '',
        picture: '',
        nip05: '',
      );

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();

    // The overflow trigger must not inflate the header row, and the avatar is
    // nudged a couple of pixels down from the name's top edge so the circle
    // reads as centred on the name rather than floating above it (GUI-59).
    final avatar = tester.getRect(find.byType(UserAvatar));
    final name = tester.getRect(find.text('Other User').first);
    final message = tester.getRect(find.text('hello'));
    expect(avatar.top - name.top, closeTo(2, 0.001));
    expect(name.bottom, message.top);
    expect(name.center.dy, lessThan(avatar.center.dy));

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets(
    'touch platforms reveal the send button only while typing (GUI-55)',
    (tester) async {
      final api = FakeConcordApi()..activeAccount = 'me';
      await tester.pumpWidget(
        MaterialApp(
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: TimelineScreen(
            api: api,
            community: community,
            channel: channel,
          ),
        ),
      );
      await tester.pumpAndSettle();

      // The composer is chrome-free: no border, an unfilled field (the bar
      // itself paints the background), and the button is hidden until there is
      // something to send.
      final input = find.byKey(const Key('timeline-input'));
      final field = tester.widget<TextField>(input);
      expect(field.decoration!.border, InputBorder.none);
      expect(field.decoration!.filled, isFalse);
      expect(find.byKey(const Key('timeline-send')), findsNothing);

      await tester.enterText(input, 'hey');
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('timeline-send')), findsOneWidget);

      // Sending clears the field and hides the button again.
      await tester.tap(find.byKey(const Key('timeline-send')));
      await tester.pumpAndSettle();
      expect(api.sent, contains('hey'));
      expect(find.byKey(const Key('timeline-send')), findsNothing);

      await tester.pumpWidget(const SizedBox());
      await api.events.close();
      await api.presenceEvents.close();
    },
  );

  testWidgets('sends favorite custom emoji with its NIP-30 definition', (
    tester,
  ) async {
    final api = FakeConcordApi()..activeAccount = 'me';
    api.emojiFavoriteList = const <EmojiFavorite>[
      EmojiFavorite(shortcode: 'party', url: 'https://example.com/party.png'),
      EmojiFavorite(shortcode: 'cat', url: 'https://example.com/cat.png'),
    ];
    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();

    // A manually typed favorite token is tagged on send; an unused favorite is
    // omitted.
    await tester.enterText(
      find.byKey(const Key('timeline-input')),
      'hi :party:',
    );
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('timeline-send')));
    await tester.pumpAndSettle();

    expect(api.sent.last, 'hi :party:');
    expect(api.sentEmojis.last, hasLength(1));
    expect(api.sentEmojis.last.single.shortcode, 'party');
    expect(api.sentEmojis.last.single.url, 'https://example.com/party.png');

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('opens the custom emoji picker and inserts a pack emoji', (
    tester,
  ) async {
    final api = FakeConcordApi()..activeAccount = 'me';
    api.emojiPackList = const <EmojiPack>[
      EmojiPack(
        title: 'Cats',
        address: '30030:aa:cats',
        emojis: <EmojiFavorite>[
          EmojiFavorite(shortcode: 'cat', url: 'https://example.com/cat.png'),
        ],
      ),
    ];
    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const Key('timeline-emoji')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('emoji-picker')), findsOneWidget);
    await tester.tap(find.byKey(const Key('emoji-picker-emoji-cat')));
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const Key('timeline-send')));
    await tester.pumpAndSettle();
    expect(api.sent.last, ':cat:');

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('message input is borderless and dims its bar while focused', (
    tester,
  ) async {
    final api = FakeConcordApi()..activeAccount = 'me';
    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();

    final input = find.byKey(const Key('timeline-input'));
    final decoration = tester.widget<TextField>(input).decoration!;
    // The global input theme's per-state borders must all be overridden, not
    // just `border`, or the outline comes back as soon as the field is focused.
    expect(decoration.border, InputBorder.none);
    expect(decoration.enabledBorder, InputBorder.none);
    expect(decoration.focusedBorder, InputBorder.none);
    expect(decoration.disabledBorder, InputBorder.none);
    expect(decoration.errorBorder, InputBorder.none);
    expect(decoration.focusedErrorBorder, InputBorder.none);
    expect(decoration.filled, isFalse);

    final theme = Theme.of(tester.element(input));
    Color barColor() => tester
        .widget<ColoredBox>(find.byKey(const Key('timeline-composer')))
        .color;
    expect(barColor(), theme.colorScheme.surface);
    await tester.tap(input);
    await tester.pumpAndSettle();
    // Same tint an InkWell message row paints on hover.
    expect(barColor(), theme.hoverColor);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('the send button is a quiet surface chip, not primary', (
    tester,
  ) async {
    final api = FakeConcordApi()..activeAccount = 'me';
    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();

    // The send affordance only exists while there is something to send.
    await tester.enterText(find.byKey(const Key('timeline-input')), 'hey');
    await tester.pumpAndSettle();

    final send = find.byKey(const Key('timeline-send'));
    final context = tester.element(send);
    final fill = tester.widget<Material>(
      find.descendant(of: send, matching: find.byType(Material)).first,
    );
    expect(fill.color, AppTheme.controlSurface(context));
    expect(
      IconTheme.of(tester.element(find.byIcon(Icons.send))).color,
      AppTheme.onControlSurface(context),
    );
    // Not the filled variant's primary block the theme used to draw.
    expect(fill.color, isNot(Theme.of(context).colorScheme.primary));

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  }, variant: TargetPlatformVariant.only(TargetPlatform.android));

  testWidgets('dismisses the keyboard after sending on touch (GUI-123)', (
    tester,
  ) async {
    final api = FakeConcordApi()..activeAccount = 'me';
    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();

    final input = find.byKey(const Key('timeline-input'));
    final editable = find.descendant(
      of: input,
      matching: find.byType(EditableText),
    );
    await tester.enterText(input, 'hey');
    await tester.pumpAndSettle();
    expect(tester.widget<EditableText>(editable).focusNode.hasFocus, isTrue);

    await tester.tap(find.byKey(const Key('timeline-send')));
    await tester.pumpAndSettle();
    expect(api.sent, contains('hey'));
    expect(tester.widget<EditableText>(editable).focusNode.hasFocus, isFalse);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  }, variant: TargetPlatformVariant.only(TargetPlatform.android));

  testWidgets(
    'dismisses the keyboard when tapping outside on touch (GUI-123)',
    (tester) async {
      final api = FakeConcordApi()..activeAccount = 'me';
      await tester.pumpWidget(
        MaterialApp(
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: TimelineScreen(
            api: api,
            community: community,
            channel: channel,
          ),
        ),
      );
      await tester.pumpAndSettle();

      final input = find.byKey(const Key('timeline-input'));
      final editable = find.descendant(
        of: input,
        matching: find.byType(EditableText),
      );
      await tester.tap(input);
      await tester.pumpAndSettle();
      expect(tester.widget<EditableText>(editable).focusNode.hasFocus, isTrue);

      // Any tap outside the composer's tap region (here the app bar) closes the
      // keyboard; Flutter's default only does this for pointer platforms.
      await tester.tap(find.byType(AppBar));
      await tester.pumpAndSettle();
      expect(tester.widget<EditableText>(editable).focusNode.hasFocus, isFalse);

      await tester.pumpWidget(const SizedBox());
      await api.events.close();
      await api.presenceEvents.close();
    },
    variant: TargetPlatformVariant.only(TargetPlatform.android),
  );

  testWidgets(
    'keeps the keyboard when scrolling the timeline on touch (GUI-123)',
    (tester) async {
      final api = FakeConcordApi()
        ..activeAccount = 'me'
        ..historyByChannel['chan'] = List<Message>.generate(
          30,
          (i) => Message(
            community: 'com',
            channel: 'chan',
            author: 'other',
            content: 'message $i',
            at: i,
            expiresAt: 0,
            id: 'm$i',
          ),
        );
      await tester.pumpWidget(
        MaterialApp(
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: TimelineScreen(
            api: api,
            community: community,
            channel: channel,
          ),
        ),
      );
      await tester.pumpAndSettle();

      final input = find.byKey(const Key('timeline-input'));
      final editable = find.descendant(
        of: input,
        matching: find.byType(EditableText),
      );
      await tester.tap(input);
      await tester.pumpAndSettle();
      expect(tester.widget<EditableText>(editable).focusNode.hasFocus, isTrue);

      // A drag starts with a pointer down outside the composer, but it is a
      // scroll, not a tap: the keyboard must stay open while reading.
      await tester.drag(find.byType(ListView).first, const Offset(0, 120));
      await tester.pumpAndSettle();
      expect(tester.widget<EditableText>(editable).focusNode.hasFocus, isTrue);

      await tester.pumpWidget(const SizedBox());
      await api.events.close();
      await api.presenceEvents.close();
    },
    variant: TargetPlatformVariant.only(TargetPlatform.android),
  );

  testWidgets(
    'keeps focus when tapping the composer controls on touch (GUI-123)',
    (tester) async {
      final api = FakeConcordApi()..activeAccount = 'me';
      await tester.pumpWidget(
        MaterialApp(
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: TimelineScreen(
            api: api,
            community: community,
            channel: channel,
          ),
        ),
      );
      await tester.pumpAndSettle();

      final input = find.byKey(const Key('timeline-input'));
      final editable = find.descendant(
        of: input,
        matching: find.byType(EditableText),
      );
      await tester.enterText(input, 'hey');
      await tester.pumpAndSettle();
      expect(tester.widget<EditableText>(editable).focusNode.hasFocus, isTrue);

      // The attach button is part of the composer's tap region, so pressing it
      // must not dismiss the field (the picker itself is out of scope here; the
      // tap is enough to exercise the tap-region grouping).
      await tester.tap(find.byKey(const Key('timeline-attach')));
      await tester.pump();
      expect(tester.widget<EditableText>(editable).focusNode.hasFocus, isTrue);

      await tester.pumpWidget(const SizedBox());
      await api.events.close();
      await api.presenceEvents.close();
    },
    variant: TargetPlatformVariant.only(TargetPlatform.android),
  );

  testWidgets('keeps focus after sending on web/desktop (GUI-123)', (
    tester,
  ) async {
    final api = FakeConcordApi()..activeAccount = 'me';
    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();

    final input = find.byKey(const Key('timeline-input'));
    final editable = find.descendant(
      of: input,
      matching: find.byType(EditableText),
    );
    await tester.enterText(input, 'hi');
    await tester.pumpAndSettle();
    await tester.tap(input);
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.enter);
    await tester.pumpAndSettle();
    expect(api.sent, contains('hi'));
    expect(tester.widget<EditableText>(editable).focusNode.hasFocus, isTrue);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  }, variant: TargetPlatformVariant.only(TargetPlatform.macOS));

  testWidgets('shows a jump-to-latest button while scrolled up (GUI-126)', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = List<Message>.generate(
        40,
        (i) => Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'message $i',
          at: i * 1000,
          expiresAt: 0,
          id: 'm$i',
        ),
      );

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();

    final button = find.byKey(const Key('timeline-jump-to-bottom'));
    // At the newest message the button is hidden.
    expect(button.hitTestable(), findsNothing);

    // Scrolling up fades the button in.
    await tester.drag(find.byType(ListView), const Offset(0, 400));
    await tester.pumpAndSettle();
    expect(button.hitTestable(), findsOneWidget);

    // Tapping it returns to the newest message and hides the button.
    await tester.tap(button);
    await tester.pumpAndSettle();
    expect(button.hitTestable(), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('the composer sends a NIP-27 mention as nostr:npub (GUI-62)', (
    tester,
  ) async {
    const fiatjaf =
        '3bf0c63fcb93463407af97a5e5ee64fa883d107ef9e558472c4eb9aaaefa459d';
    const npub =
        'npub180cvv07tjdrrgpa0j7j7tmnyl2yr6yr7l8j4s3evf6u64th6gkwsyjh6w6';
    final api = FakeConcordApi()..activeAccount = 'me';
    api.membersByCommunity['com'] = const <Member>[
      Member(pubkey: fiatjaf, present: true, kicked: false),
    ];
    api.profilesByPubkey[fiatjaf] = const Profile(
      pubkey: fiatjaf,
      name: 'fiatjaf',
      displayName: 'fiatjaf',
      about: '',
      picture: '',
      nip05: '',
    );
    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();

    await tester.enterText(find.byKey(const Key('timeline-input')), 'hey @fi');
    // Let the mention debounce elapse before the engine search resolves.
    await tester.pump(const Duration(milliseconds: 200));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('mention-suggestion-$fiatjaf')));
    await tester.pumpAndSettle();

    // The input shows the name, not the raw code.
    expect(find.text('@fiatjaf'), findsOneWidget);

    await tester.tap(find.byKey(const Key('timeline-send')));
    await tester.pumpAndSettle();

    // The wire content carries the NIP-27 URI, not `@fiatjaf`.
    expect(api.sent, contains('hey nostr:$npub'));

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('web/desktop hide the send button and send on Enter (GUI-55)', (
    tester,
  ) async {
    final api = FakeConcordApi()..activeAccount = 'me';
    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();

    await tester.enterText(find.byKey(const Key('timeline-input')), 'hi');
    await tester.pumpAndSettle();
    // Keyboard platforms never show the on-screen button.
    expect(find.byKey(const Key('timeline-send')), findsNothing);

    // Plain Enter sends.
    await tester.tap(find.byKey(const Key('timeline-input')));
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.enter);
    await tester.pumpAndSettle();
    expect(api.sent, contains('hi'));

    // Shift+Enter does not send: it is left to the newline shortcut.
    await tester.enterText(find.byKey(const Key('timeline-input')), 'line');
    await tester.pump();
    await tester.sendKeyDownEvent(LogicalKeyboardKey.shiftLeft);
    await tester.sendKeyEvent(LogicalKeyboardKey.enter);
    await tester.sendKeyUpEvent(LogicalKeyboardKey.shiftLeft);
    await tester.pumpAndSettle();
    expect(api.sent, isNot(contains('line')));

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  }, variant: TargetPlatformVariant.only(TargetPlatform.macOS));

  testWidgets('renders an invite preview card for a message link (GUI-58)', (
    tester,
  ) async {
    const ref =
        'https://app.example/invite/naddr1qqqsyqcyq5rqwzqfpg9scrgwpugpzysn#tok';
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[
        const Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'join $ref',
          at: 0,
          expiresAt: 0,
          id: 'm1',
        ),
      ];
    api.referencePreviews[ref] = const ReferencePreview(
      kind: ReferenceKind.invite,
      title: 'Vector Community',
      subtitle: '',
      author: '',
      eventKind: 0,
      community:
          '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef',
      icon: null,
      expiresAt: 0,
      channelCount: 0,
    );

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();

    expect(find.text('Vector Community'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('opens at the anchor message and highlights it', (tester) async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[
        const Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'one',
          at: 1,
          expiresAt: 0,
          id: 'm1',
        ),
        const Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'two',
          at: 2,
          expiresAt: 0,
          id: 'm2',
        ),
        const Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'three',
          at: 3,
          expiresAt: 0,
          id: 'm3',
        ),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(
          body: TimelineView(
            api: api,
            community: community,
            channel: channel,
            anchorId: 'm2',
            anchorAt: 2,
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('timeline-highlight-m2')), findsOneWidget);
    expect(find.text('two'), findsOneWidget);
    expect(find.text('one'), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('shows NIP-25 reaction pills and lists their reactors', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[
        const Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'hello',
          at: 0,
          expiresAt: 0,
          id: 'm1',
        ),
      ]
      ..reactionsByTarget['m1'] = <Reaction>[
        const Reaction(
          key: '👍',
          url: '',
          count: 2,
          mine: false,
          reactors: <String>['a', 'b'],
        ),
      ]
      ..profilesByPubkey['other'] = const Profile(
        pubkey: 'other',
        name: 'other',
        displayName: 'Other User',
        about: '',
        picture: '',
        nip05: '',
      )
      ..profilesByPubkey['a'] = const Profile(
        pubkey: 'a',
        name: 'alice',
        displayName: 'Alice',
        about: '',
        picture: '',
        nip05: '',
      )
      ..profilesByPubkey['b'] = const Profile(
        pubkey: 'b',
        name: 'bob',
        displayName: 'Bob',
        about: '',
        picture: '',
        nip05: '',
      );

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(
          body: TimelineView(api: api, community: community, channel: channel),
        ),
      ),
    );
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('message-reaction-👍')), findsOneWidget);
    expect(find.text('2'), findsOneWidget);

    // Tapping a pill lists the accounts behind it instead of reacting again.
    await tester.tap(find.byKey(const Key('message-reaction-👍')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('reactor-a')), findsOneWidget);
    expect(find.byKey(const Key('reactor-b')), findsOneWidget);
    expect(find.text('Alice'), findsOneWidget);
    expect(find.text('Bob'), findsOneWidget);
    expect(api.sentReactions, isEmpty);
    // Not our reaction, so there is nothing to retract.
    expect(find.byKey(const Key('reaction-remove')), findsNothing);

    // Dismiss the sheet by tapping the barrier above it.
    await tester.tapAt(const Offset(200, 20));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('reactor-a')), findsNothing);

    // On touch the picker lives in the actions sheet (a tap on the row opens it
    // when no thread handler is wired).
    await tester.tap(find.text('hello'));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('sheet-reaction-🎉')), findsOneWidget);
    await tester.tap(find.byKey(const Key('sheet-reaction-🎉')));
    await tester.pumpAndSettle();
    expect(api.sentReactions, contains('🎉'));

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('adds a favorite custom emoji reaction from the touch sheet', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[
        const Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'hello',
          at: 0,
          expiresAt: 0,
          id: 'm1',
        ),
      ]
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

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(
          body: TimelineView(api: api, community: community, channel: channel),
        ),
      ),
    );
    await tester.pumpAndSettle();

    // The touch sheet lists the native choices plus a custom-emoji entry that
    // opens the account's NIP-51 favorites, so a message need not define the
    // emoji for it to be usable as a reaction.
    await tester.tap(find.text('hello'));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('reaction-custom-add')));
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('emoji-picker')), findsOneWidget);
    await tester.tap(find.byKey(const Key('emoji-picker-emoji-cat')));
    await tester.pumpAndSettle();

    expect(api.sentReactions, contains(':cat:'));
    expect(find.byKey(const Key('reaction-custom-add')), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('retracts our own reaction from the reactor list', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[
        const Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'hello',
          at: 0,
          expiresAt: 0,
          id: 'm1',
        ),
      ]
      ..reactionsByTarget['m1'] = <Reaction>[
        const Reaction(
          key: '👍',
          url: '',
          count: 3,
          mine: true,
          reactors: <String>['a', 'me', 'b'],
          mineId: 'r-me',
        ),
      ]
      ..profilesByPubkey['me'] = const Profile(
        pubkey: 'me',
        name: 'me',
        displayName: 'Me',
        about: '',
        picture: '',
        nip05: '',
      );

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(
          body: TimelineView(api: api, community: community, channel: channel),
        ),
      ),
    );
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const Key('message-reaction-👍')));
    await tester.pumpAndSettle();
    expect(find.text('You'), findsOneWidget);

    // The sheet keeps retraction one tap away (the pill no longer toggles).
    await tester.tap(find.byKey(const Key('reaction-remove')));
    await tester.pumpAndSettle();
    expect(api.sentReactions, isEmpty);
    expect(find.text('2'), findsOneWidget);
    expect(find.byKey(const Key('message-reaction-👍')), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('quote and react triggers live in the hover header', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[
        const Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'hello',
          at: 0,
          expiresAt: 0,
          id: 'm1',
        ),
      ]
      ..profilesByPubkey['other'] = const Profile(
        pubkey: 'other',
        name: 'other',
        displayName: 'Other User',
        about: '',
        picture: '',
        nip05: '',
      );

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(
          body: TimelineView(api: api, community: community, channel: channel),
        ),
      ),
    );
    await tester.pumpAndSettle();

    final quote = find.byKey(const Key('message-quote-action-m1'));
    expect(quote, findsOneWidget);
    expect(find.byKey(const Key('message-reaction-add')), findsOneWidget);

    // Reveal the header triggers (they fade in on hover) and quote a message.
    final gesture = await tester.createGesture(kind: PointerDeviceKind.mouse);
    await gesture.addPointer(location: Offset.zero);
    addTearDown(gesture.removePointer);
    await gesture.moveTo(tester.getCenter(quote));
    await tester.pumpAndSettle();
    await tester.tap(quote);
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('timeline-quote-preview')), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  }, variant: TargetPlatformVariant.only(TargetPlatform.macOS));

  testWidgets('copies the decrypted event JSON from the message menu', (
    tester,
  ) async {
    final copied = <String>[];
    tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
      SystemChannels.platform,
      (call) async {
        if (call.method == 'Clipboard.setData') {
          copied.add((call.arguments as Map)['text'] as String);
        }
        return null;
      },
    );
    addTearDown(
      () => tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
        SystemChannels.platform,
        null,
      ),
    );

    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[
        const Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'hello',
          at: 0,
          expiresAt: 0,
          id: 'm1',
        ),
      ]
      ..rawEventsByTarget['m1'] = '{"kind":9,"content":"hello"}'
      ..profilesByPubkey['other'] = const Profile(
        pubkey: 'other',
        name: 'other',
        displayName: 'Other User',
        about: '',
        picture: '',
        nip05: '',
      );

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(
          body: TimelineView(api: api, community: community, channel: channel),
        ),
      ),
    );
    await tester.pumpAndSettle();

    final menu = find.byKey(const Key('message-menu-m1'));
    final gesture = await tester.createGesture(kind: PointerDeviceKind.mouse);
    await gesture.addPointer(location: Offset.zero);
    addTearDown(gesture.removePointer);
    await gesture.moveTo(tester.getCenter(menu));
    await tester.pumpAndSettle();
    await tester.tap(menu);
    await tester.pumpAndSettle();
    await tester.tap(find.text('Copy Event JSON').last);
    await tester.pumpAndSettle();

    expect(copied, contains('{"kind":9,"content":"hello"}'));

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  }, variant: TargetPlatformVariant.only(TargetPlatform.macOS));

  testWidgets('copies the message text from the message menu', (tester) async {
    final copied = <String>[];
    tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
      SystemChannels.platform,
      (call) async {
        if (call.method == 'Clipboard.setData') {
          copied.add((call.arguments as Map)['text'] as String);
        }
        return null;
      },
    );
    addTearDown(
      () => tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
        SystemChannels.platform,
        null,
      ),
    );

    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[
        const Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'hello world',
          at: 0,
          expiresAt: 0,
          id: 'm1',
        ),
      ]
      ..profilesByPubkey['other'] = const Profile(
        pubkey: 'other',
        name: 'other',
        displayName: 'Other User',
        about: '',
        picture: '',
        nip05: '',
      );

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(
          body: TimelineView(api: api, community: community, channel: channel),
        ),
      ),
    );
    await tester.pumpAndSettle();

    final menu = find.byKey(const Key('message-menu-m1'));
    final gesture = await tester.createGesture(kind: PointerDeviceKind.mouse);
    await gesture.addPointer(location: Offset.zero);
    addTearDown(gesture.removePointer);
    await gesture.moveTo(tester.getCenter(menu));
    await tester.pumpAndSettle();
    await tester.tap(menu);
    await tester.pumpAndSettle();

    // Copy text sits above Copy Event JSON.
    expect(
      tester.getTopLeft(find.text('Copy text').last).dy,
      lessThan(tester.getTopLeft(find.text('Copy Event JSON').last).dy),
    );

    await tester.tap(find.text('Copy text').last);
    await tester.pumpAndSettle();

    expect(copied, contains('hello world'));

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  }, variant: TargetPlatformVariant.only(TargetPlatform.macOS));

  testWidgets('restores the scroll position when a channel is remounted', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(600, 400));
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[
        for (var i = 0; i < 80; i++)
          Message(
            community: 'com',
            channel: 'chan',
            author: 'other',
            content: 'message number $i',
            at: i * 1000,
            expiresAt: 0,
            id: 'm$i',
          ),
      ];

    Widget view() => MaterialApp(
      localizationsDelegates: AppLocalizations.localizationsDelegates,
      supportedLocales: AppLocalizations.supportedLocales,
      home: Scaffold(
        body: TimelineView(api: api, community: community, channel: channel),
      ),
    );

    ScrollController controller() =>
        tester.widget<ListView>(find.byType(ListView)).controller!;

    await tester.pumpWidget(view());
    await tester.pumpAndSettle();

    // A cold open lands on the newest message. The timeline is reversed, so
    // the newest message is offset 0 (the list's bottom).
    expect(controller().offset, 0);
    expect(controller().offset, controller().position.minScrollExtent);

    // Scroll up, away from the bottom.
    await tester.drag(find.byType(ListView), const Offset(0, 300));
    await tester.pumpAndSettle();
    final saved = controller().offset;
    expect(saved, greaterThan(0));
    expect(saved, lessThan(controller().position.maxScrollExtent));

    // Remount the same channel: the L1 snapshot restores the position instead
    // of snapping back to the top.
    await tester.pumpWidget(const SizedBox());
    await tester.pumpWidget(view());
    await tester.pumpAndSettle();
    expect(controller().offset, closeTo(saved, 1.0));

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('cold open lands on the newest message after a background sync', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(600, 400));
    final api = FakeConcordApi()..activeAccount = 'me';

    Widget view() => MaterialApp(
      localizationsDelegates: AppLocalizations.localizationsDelegates,
      supportedLocales: AppLocalizations.supportedLocales,
      home: Scaffold(
        body: TimelineView(api: api, community: community, channel: channel),
      ),
    );

    ScrollController controller() =>
        tester.widget<ListView>(find.byType(ListView)).controller!;

    // The store-first first page is empty; the tail arrives on a Sync event.
    await tester.pumpWidget(view());
    await tester.pumpAndSettle();
    api.historyByChannel['chan'] = <Message>[
      for (var i = 0; i < 80; i++)
        Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'message number $i',
          at: i * 1000,
          expiresAt: 0,
          id: 'm$i',
        ),
    ];
    api.events.add(
      Event(
        sync: SyncEvent(community: 'com', stored: 80, cursor: Int64.ZERO),
      ),
    );
    await tester.pump(const Duration(milliseconds: 350));
    await tester.pumpAndSettle();

    expect(find.text('message number 79'), findsOneWidget);
    expect(controller().offset, 0);
    expect(controller().offset, controller().position.minScrollExtent);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets(
    'an empty channel shows loading until the catch-up reports back',
    (tester) async {
      final api = FakeConcordApi()..activeAccount = 'me';

      await tester.pumpWidget(
        MaterialApp(
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: Scaffold(
            body: TimelineView(
              api: api,
              community: community,
              channel: channel,
            ),
          ),
        ),
      );
      // Let the post-frame store-first load complete: it returns empty.
      await tester.pump();
      await tester.pump();

      // Empty, but the channel catch-up has not reported back: loading, not the
      // empty-state text.
      expect(find.byType(LoadingStatus), findsOneWidget);
      expect(find.text('Syncing messages from relays…'), findsOneWidget);
      expect(find.text('No messages yet'), findsNothing);

      // The catch-up finished with nothing stored: now it is genuinely empty.
      api.events.add(
        Event(
          sync: SyncEvent(
            community: 'com',
            channel: channel.id,
            stored: 0,
            cursor: Int64.ZERO,
          ),
        ),
      );
      await tester.pump();
      await tester.pump();
      expect(find.text('No messages yet'), findsOneWidget);
      expect(find.byType(LoadingStatus), findsNothing);

      await tester.pumpWidget(const SizedBox());
      await api.events.close();
      await api.presenceEvents.close();
    },
  );

  testWidgets(
    'a community-level sync does not clear a channel cold-open loading',
    (tester) async {
      final api = FakeConcordApi()..activeAccount = 'me';

      await tester.pumpWidget(
        MaterialApp(
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: Scaffold(
            body: TimelineView(
              api: api,
              community: community,
              channel: channel,
            ),
          ),
        ),
      );
      await tester.pump();
      await tester.pump();
      expect(find.byType(LoadingStatus), findsOneWidget);

      // A community-level state sync (no channel) storing nothing is not this
      // channel's catch-up: selecting a community emits these, and they must not
      // clear the channel's cold-open loading state.
      api.events.add(
        Event(
          sync: SyncEvent(community: 'com', stored: 0, cursor: Int64.ZERO),
        ),
      );
      await tester.pump();
      expect(find.text('No messages yet'), findsNothing);
      expect(find.byType(LoadingStatus), findsOneWidget);

      // This channel's own catch-up reports nothing stored: now it is empty.
      api.events.add(
        Event(
          sync: SyncEvent(
            community: 'com',
            channel: channel.id,
            stored: 0,
            cursor: Int64.ZERO,
          ),
        ),
      );
      await tester.pump();
      await tester.pump();
      expect(find.text('No messages yet'), findsOneWidget);
      expect(find.byType(LoadingStatus), findsNothing);

      await tester.pumpWidget(const SizedBox());
      await api.events.close();
      await api.presenceEvents.close();
    },
  );

  testWidgets('keeps loading when the catch-up stored a tail not yet loaded', (
    tester,
  ) async {
    final api = FakeConcordApi()..activeAccount = 'me';

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(
          body: TimelineView(api: api, community: community, channel: channel),
        ),
      ),
    );
    // The store-first page is empty; the catch-up has not reported back.
    await tester.pump();
    await tester.pump();
    expect(find.byType(LoadingStatus), findsOneWidget);

    // The catch-up stored a tail (history exists) but the debounced reload has
    // not landed it yet: the empty state must not flash in the meantime.
    api.historyByChannel['chan'] = <Message>[
      const Message(
        community: 'com',
        channel: 'chan',
        author: 'other',
        content: 'late tail',
        at: 1000,
        expiresAt: 0,
        id: 'late',
      ),
    ];
    api.events.add(
      Event(
        sync: SyncEvent(
          community: 'com',
          channel: channel.id,
          stored: 1,
          cursor: Int64.ZERO,
        ),
      ),
    );
    await tester.pump();
    expect(find.text('No messages yet'), findsNothing);
    expect(find.byType(LoadingStatus), findsOneWidget);

    // After the reload the tail is shown.
    await tester.pump(const Duration(milliseconds: 350));
    await tester.pumpAndSettle();
    expect(find.text('late tail'), findsOneWidget);
    expect(find.text('No messages yet'), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('opens the member sheet from the name, avatar, and mention', (
    tester,
  ) async {
    // A prior test in this file may have cached a mention-label miss for this
    // key; drop the cache so the mention resolves to its profile here.
    MentionLabelCache.clear();
    const mentionHex =
        '3bf0c63fcb93463407af97a5e5ee64fa883d107ef9e558472c4eb9aaaefa459d';
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[
        Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'nostr:${encodeNpub(mentionHex)}',
          at: 0,
          expiresAt: 0,
          id: 'm1',
        ),
      ]
      ..profilesByPubkey['other'] = const Profile(
        pubkey: 'other',
        name: 'other',
        displayName: 'Other User',
        about: 'Other bio',
        picture: '',
        nip05: '',
      )
      ..profilesByPubkey[mentionHex] = const Profile(
        pubkey: mentionHex,
        name: 'mentioned',
        displayName: 'Mentioned',
        about: 'Mention bio',
        picture: '',
        nip05: '',
      )
      // The author's role lives in the engine's by-pubkey lookup, not in the
      // member panel's cached page — the sheet must still resolve it (bug: a
      // chat author with a coloured name showed as roleless in the sheet).
      ..roleList = const <Role>[
        Role(
          id: 'cccc',
          name: 'Mod',
          permissions: 0,
          position: 5,
          color: 0xff8800,
          scopeServer: true,
          scopeChannel: '',
        ),
      ]
      ..membersByCommunity['com'] = const <Member>[
        Member(
          pubkey: 'other',
          present: true,
          kicked: false,
          roleIds: <String>['cccc'],
        ),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: channel),
      ),
    );
    await tester.pumpAndSettle();

    final l = AppLocalizations.of(tester.element(find.byType(TimelineScreen)));

    // Every author entry point opens the member sheet: the same profile header
    // plus the staff actions the member list offers.
    await tester.tap(find.text('Other User'));
    await tester.pumpAndSettle();
    expect(find.text('Other bio'), findsOneWidget);
    expect(find.text(l.grantRoles), findsOneWidget);
    expect(find.text(l.kick), findsOneWidget);
    // Dismiss the sheet via the barrier.
    await tester.tapAt(const Offset(10, 10));
    await tester.pumpAndSettle();
    expect(find.text('Other bio'), findsNothing);

    await tester.tap(find.byType(UserAvatar).first);
    await tester.pumpAndSettle();
    expect(find.text('Other bio'), findsOneWidget);
    expect(find.text(l.grantRoles), findsOneWidget);
    expect(find.text(l.kick), findsOneWidget);
    // The sheet resolves the author's role from the engine's by-pubkey lookup,
    // so it matches the coloured chat name even though the member panel has
    // not loaded that member into its cached page.
    expect(
      find.byKey(const Key('sheet-role-badge-other-cccc')),
      findsOneWidget,
    );
    for (final name in tester.widgetList<Text>(find.text('Other User'))) {
      expect(name.style?.color, const Color(0xFFFF8800));
    }
    await tester.tapAt(const Offset(10, 10));
    await tester.pumpAndSettle();

    await tester.tap(find.text('@Mentioned'));
    await tester.pumpAndSettle();
    expect(find.text('Mention bio'), findsOneWidget);
    expect(find.text(l.grantRoles), findsOneWidget);
    expect(find.text(l.setNickname), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('forum channel opens its titled-post feed and sends a subject', (
    tester,
  ) async {
    const forum = Channel(
      id: 'forum',
      name: 'discussions',
      private: false,
      epoch: 0,
      view: 'forum',
    );
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['forum'] = <Message>[
        const Message(
          community: 'com',
          channel: 'forum',
          author: 'other',
          content: 'untitled body',
          at: 1000,
          expiresAt: 0,
          id: 'u1',
        ),
        const Message(
          community: 'com',
          channel: 'forum',
          author: 'other',
          content: 'post body',
          at: 2000,
          expiresAt: 0,
          id: 'p1',
          subject: 'Release notes',
        ),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: forum),
      ),
    );
    await tester.pumpAndSettle();

    // The feed is the default view: only subject-bearing roots appear.
    expect(find.text('Release notes'), findsOneWidget);
    expect(find.text('post body'), findsOneWidget);
    expect(find.text('untitled body'), findsNothing);

    // The plain timeline remains available as the alternate view.
    await tester.tap(find.byKey(const Key('timeline-forum-timeline')));
    await tester.pumpAndSettle();
    expect(find.text('untitled body'), findsOneWidget);
    await tester.tap(find.byKey(const Key('timeline-forum-posts')));
    await tester.pumpAndSettle();
    expect(find.text('untitled body'), findsNothing);

    // New posts come from the feed's New Post dialog, which needs a title.
    await tester.tap(find.byKey(const Key('forum-new-post')));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.byKey(const Key('forum-post-body')),
      'next body',
    );
    await tester.pumpAndSettle();
    expect(
      tester
          .widget<FilledButton>(find.byKey(const Key('forum-post-create')))
          .onPressed,
      isNull,
    );
    await tester.enterText(
      find.byKey(const Key('forum-post-title')),
      'Next post',
    );
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('forum-post-create')));
    await tester.pumpAndSettle();
    expect(api.sentSubjects, contains('Next post'));
    expect(api.sent, contains('next body'));
  });

  testWidgets('forum feed orders posts by latest activity', (tester) async {
    const forum = Channel(
      id: 'forum',
      name: 'discussions',
      private: false,
      epoch: 0,
      view: 'forum',
    );
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['forum'] = <Message>[
        const Message(
          community: 'com',
          channel: 'forum',
          author: 'other',
          content: 'older body',
          at: 1000,
          expiresAt: 0,
          id: 'p-old',
          subject: 'Older post',
        ),
        const Message(
          community: 'com',
          channel: 'forum',
          author: 'other',
          content: 'newer body',
          at: 2000,
          expiresAt: 0,
          id: 'p-new',
          subject: 'Newer post',
        ),
      ];
    // A fresh reply floats the older post above the newer root.
    api.threadRepliesByRoot['p-old'] = <ThreadReply>[
      const ThreadReply(
        community: 'com',
        channel: 'forum',
        author: 'other',
        content: 'reply',
        at: 5000,
        expiresAt: 0,
        id: 'r1',
        root: 'p-old',
        parent: 'p-old',
        rootAuthor: 'other',
        parentAuthor: 'other',
      ),
    ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: forum),
      ),
    );
    await tester.pumpAndSettle();

    final older = tester.getTopLeft(find.text('Older post')).dy;
    final newer = tester.getTopLeft(find.text('Newer post')).dy;
    expect(older, lessThan(newer));
    expect(find.text('1 reply'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('forum feed pages past a page with no titled posts', (
    tester,
  ) async {
    const forum = Channel(
      id: 'forum',
      name: 'discussions',
      private: false,
      epoch: 0,
      view: 'forum',
    );
    final api = FakeConcordApi()..activeAccount = 'me';
    api.historyByChannel['forum'] = <Message>[
      const Message(
        community: 'com',
        channel: 'forum',
        author: 'other',
        content: 'old post body',
        at: 1000,
        expiresAt: 0,
        id: 'p0',
        subject: 'Old post',
      ),
      for (var i = 1; i <= 54; i++)
        Message(
          community: 'com',
          channel: 'forum',
          author: 'other',
          content: 'chatter $i',
          at: 1000 + i,
          expiresAt: 0,
          id: 'm$i',
        ),
    ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: TimelineScreen(api: api, community: community, channel: forum),
      ),
    );
    await tester.pumpAndSettle();

    // The newest page is all chatter; the feed keeps paging back to the post.
    expect(find.text('Old post'), findsOneWidget);
    expect(find.textContaining('chatter 54'), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('a forum anchor opens the plain timeline', (tester) async {
    const forum = Channel(
      id: 'forum',
      name: 'discussions',
      private: false,
      epoch: 0,
      view: 'forum',
    );
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['forum'] = <Message>[
        const Message(
          community: 'com',
          channel: 'forum',
          author: 'other',
          content: 'untitled body',
          at: 1000,
          expiresAt: 0,
          id: 'u1',
        ),
        const Message(
          community: 'com',
          channel: 'forum',
          author: 'other',
          content: 'post body',
          at: 2000,
          expiresAt: 0,
          id: 'p1',
          subject: 'Release notes',
        ),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(
          body: TimelineView(
            api: api,
            community: community,
            channel: forum,
            anchorId: 'u1',
            anchorAt: 1000,
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();

    // The mention target is untitled, so the feed would hide it; the anchor
    // opens the plain timeline instead.
    expect(find.text('untitled body'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('follows a live forum view change without remounting', (
    tester,
  ) async {
    const chat = Channel(id: 'chan', name: 'general', private: false, epoch: 0);
    const forum = Channel(
      id: 'chan',
      name: 'general',
      private: false,
      epoch: 0,
      view: 'forum',
    );
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[
        const Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'untitled body',
          at: 1000,
          expiresAt: 0,
          id: 'u1',
        ),
        const Message(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'post body',
          at: 2000,
          expiresAt: 0,
          id: 'p1',
          subject: 'Release notes',
        ),
      ];

    Widget host(Channel target) => MaterialApp(
      localizationsDelegates: AppLocalizations.localizationsDelegates,
      supportedLocales: AppLocalizations.supportedLocales,
      home: Scaffold(
        body: TimelineView(api: api, community: community, channel: target),
      ),
    );

    await tester.pumpWidget(host(chat));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('timeline-forum-mode')), findsNothing);
    expect(find.text('untitled body'), findsOneWidget);

    // The app shell keeps the selected Channel fresh; the same state follows
    // the new presentation hint instead of staying in chat mode.
    await tester.pumpWidget(host(forum));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('timeline-forum-mode')), findsOneWidget);
    expect(find.text('untitled body'), findsNothing);
    expect(find.text('Release notes'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });
}

/// _topmostVisibleMessage returns the text of the topmost `message N` row whose
/// top is inside the viewport, or null when none is built.
String? _topmostVisibleMessage(WidgetTester tester, int count) {
  String? best;
  var bestY = double.infinity;
  for (var i = 0; i < count; i++) {
    final finder = find.text('message $i');
    if (finder.evaluate().isEmpty) continue;
    final y = tester.getTopLeft(finder).dy;
    if (y < 0 || y >= bestY) continue;
    best = 'message $i';
    bestY = y;
  }
  return best;
}
