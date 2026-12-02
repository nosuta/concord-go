import 'package:fixnum/fixnum.dart';
import 'package:flutter/gestures.dart';
import 'package:material_ui/material_ui.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/data/concord_data.dart';
import 'package:concord/features/loading_status.dart';
import 'package:concord/features/app_shell.dart';
import 'package:concord/features/app_theme.dart';
import 'package:concord/features/hex_pattern_placeholder.dart';
import 'package:concord/features/nostr_key.dart';
import 'package:concord/features/timeline_view.dart';
import 'package:concord/features/user_avatar.dart';
import 'package:concord/l10n/app_localizations.dart';
import 'package:concord/pb/event.pb.dart';
import 'package:concord/pb/message.pb.dart' as msgpb;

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

Message _message(String id, String author, String content, int at) => Message(
  community: 'com',
  channel: 'chan',
  author: author,
  content: content,
  at: at,
  expiresAt: 0,
  id: id,
);

ThreadReply _reply(
  String id,
  String root,
  String author,
  String content,
  int at,
) => ThreadReply(
  community: 'com',
  channel: 'chan',
  author: author,
  content: content,
  at: at,
  expiresAt: 0,
  id: id,
  root: root,
  parent: root,
  rootAuthor: 'other',
  parentAuthor: 'other',
);

FakeConcordApi _api() => FakeConcordApi()
  ..activeAccount = 'me'
  ..communities = <Community>[community]
  ..channelsByCommunity['com'] = <Channel>[channel]
  ..historyByChannel['chan'] = <Message>[
    _message('m1', 'other', 'hello', 1000),
  ];

Widget _app(ConcordApi api) => MaterialApp(
  localizationsDelegates: AppLocalizations.localizationsDelegates,
  supportedLocales: AppLocalizations.supportedLocales,
  home: AppShell(
    api: api,
    onAccountChanged: () {},
    onThemeChanged: (_) {},
    onLocaleChanged: (_) {},
  ),
);

void main() {
  setUp(ConcordData.clear);

  test('ThreadReply maps the proto and live event shapes', () {
    final proto = msgpb.ThreadReply(
      community: 'c',
      channel: 'h',
      author: 'a',
      content: 'hi',
      at: Int64(10),
      expiresAt: Int64(0),
      id: 'r1',
      root: 'root1',
      parent: 'parent1',
      rootAuthor: 'ra',
      parentAuthor: 'pa',
    );
    final fromProto = ThreadReply.fromProto(proto);
    expect(fromProto.root, 'root1');
    expect(fromProto.parent, 'parent1');
    expect(fromProto.key, 'r1');

    final fromEvent = ThreadReply.fromEvent(
      ThreadReplyEvent(
        community: 'c',
        channel: 'h',
        author: 'a',
        content: 'hi',
        at: Int64(10),
        id: 'r1',
        root: 'root1',
      ),
    );
    expect(fromEvent.content, 'hi');
    expect(fromEvent.parentAuthor, '');
  });

  testWidgets('tapping a message opens the thread in the content pane, not a '
      'new route', (tester) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api();

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('thread-view')), findsNothing);
    expect(find.byKey(const Key('timeline-input')), findsOneWidget);

    await tester.tap(find.text('hello'));
    await tester.pumpAndSettle();

    // The thread replaces the timeline in the same pane: no full-screen push.
    expect(find.byKey(const Key('thread-view')), findsOneWidget);
    expect(find.byKey(const Key('thread-root')), findsOneWidget);
    expect(find.byKey(const Key('timeline-input')), findsNothing);
    expect(find.byKey(const Key('thread-close')), findsOneWidget);
    // The header labels the thread with the comment icon and the root's text.
    expect(find.byIcon(Icons.forum_outlined), findsWidgets);
    expect(find.text('hello'), findsWidgets);

    await tester.tap(find.byKey(const Key('thread-close')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('thread-view')), findsNothing);
    expect(find.byKey(const Key('timeline-input')), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('thread OP shows subscribe, comment count and reaction pills', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api();
    api.threadRepliesByRoot['m1'] = <ThreadReply>[
      _reply('r1', 'm1', 'alice', 'a', 1100),
    ];
    api.reactionsByTarget['m1'] = const <Reaction>[
      Reaction(key: '👍', url: '', count: 2, mine: false, reactors: <String>[]),
    ];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();
    // The timeline shows both the root message row and its grouped thread
    // preview, so target the first 'hello' to open the thread.
    await tester.tap(find.text('hello').first);
    await tester.pumpAndSettle();

    final root = find.byKey(const Key('thread-root'));
    expect(root, findsOneWidget);
    // The subscribe affordance sits at the OP's top-right (action wired later).
    expect(
      find.descendant(
        of: root,
        matching: find.byKey(const Key('thread-subscribe')),
      ),
      findsOneWidget,
    );
    // The deterministic key shape and short npub sit under the author name (the
    // avatar's own placeholder is a second one).
    expect(
      find.descendant(of: root, matching: find.byType(HexPatternPlaceholder)),
      findsWidgets,
    );
    // The meta line shows the comment count ...
    expect(
      find.descendant(of: root, matching: find.text('1 comment')),
      findsOneWidget,
    );
    // ... and the root's reactions render as pills.
    expect(find.descendant(of: root, matching: find.text('2')), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('thread OP name takes its role colour', (tester) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api()
      ..roleList = <Role>[
        const Role(
          id: 'mod',
          name: 'Mods',
          permissions: 0,
          position: 1,
          color: 0x00FF00,
          scopeServer: true,
          scopeChannel: '',
        ),
      ]
      ..membersByCommunity['com'] = <Member>[
        const Member(
          pubkey: 'other',
          present: true,
          kicked: false,
          roleIds: <String>['mod'],
        ),
      ]
      ..profilesByPubkey['other'] = const Profile(
        pubkey: 'other',
        name: 'alice',
        displayName: 'Alice',
        about: '',
        picture: '',
        nip05: '',
      );
    api.threadRepliesByRoot['m1'] = <ThreadReply>[
      _reply('r1', 'm1', 'bob', 'a', 1100),
    ];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();
    await tester.tap(find.text('hello').first);
    await tester.pumpAndSettle();

    // The OP is not a reply author: its roles must still be fetched so the
    // name is coloured by them instead of the roleless default.
    final name = tester.widget<Text>(
      find.descendant(
        of: find.byKey(const Key('thread-root')),
        matching: find.text('Alice'),
      ),
    );
    expect(name.style?.color, const Color(0xFF00FF00));

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('thread reuses the profiles the chat already resolved', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api()
      ..profilesByPubkey['other'] = const Profile(
        pubkey: 'other',
        name: 'alice',
        displayName: 'Alice',
        about: '',
        picture: '',
        nip05: '',
      );

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();
    // The chat resolves the OP's name while it renders the timeline.
    expect(find.text('Alice'), findsOneWidget);
    final before = api.profileRequests.length;

    await tester.tap(find.text('hello').first);
    await tester.pumpAndSettle();

    // The thread shares the channel's profile map, so it paints the OP with a
    // name immediately and does not ask the engine for the same author again.
    final root = find.byKey(const Key('thread-root'));
    expect(
      find.descendant(of: root, matching: find.text('Alice')),
      findsOneWidget,
    );
    expect(api.profileRequests.skip(before), isNot(contains('other')));

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('a channel catch-up fills the thread without a spinner', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api();
    api.threadRepliesByRoot['m1'] = <ThreadReply>[];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();
    await tester.tap(find.text('hello').first);
    await tester.pumpAndSettle();
    expect(find.text('No replies yet'), findsOneWidget);

    // The store-first page had no replies; the background catch-up behind the
    // RPC stored one and announced it. The thread reloads silently: the reply
    // appears while the root stays painted (no full-page spinner).
    api.threadRepliesByRoot['m1'] = <ThreadReply>[
      _reply('r1', 'm1', 'alice', 'late comment', 1100),
    ];
    api.events.add(
      Event(
        sync: SyncEvent(
          community: 'com',
          channel: 'chan',
          stored: 1,
          cursor: Int64(1100),
        ),
      ),
    );
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('thread-reply-r1')), findsOneWidget);
    expect(find.byKey(const Key('thread-root')), findsOneWidget);
    expect(find.byType(LoadingStatus), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('thread comment shows reactions and can be quoted', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api();
    api.threadRepliesByRoot['m1'] = <ThreadReply>[
      _reply('r1', 'm1', 'alice', 'first comment', 1100),
    ];
    api.reactionsByTarget['r1'] = const <Reaction>[
      Reaction(key: '👍', url: '', count: 1, mine: false, reactors: <String>[]),
    ];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();
    await tester.tap(find.text('hello').first);
    await tester.pumpAndSettle();

    // The comment renders its own reaction pill.
    final reply = find.byKey(const Key('thread-reply-r1'));
    expect(reply, findsOneWidget);
    expect(
      find.descendant(of: reply, matching: find.text('1')),
      findsOneWidget,
    );

    // Hovering reveals the comment's quote affordance; tapping it arms the
    // composer with a quote of that comment.
    final gesture = await tester.createGesture(kind: PointerDeviceKind.mouse);
    await gesture.addPointer(location: Offset.zero);
    addTearDown(gesture.removePointer);
    await gesture.moveTo(tester.getCenter(reply));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('thread-reply-quote-r1')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('thread-quote-preview')), findsOneWidget);

    // Sending carries the quote target (NIP-C7 q tag).
    await tester.enterText(find.byKey(const Key('thread-input')), 'my reply');
    await tester.pumpAndSettle();
    await tester.sendKeyEvent(LogicalKeyboardKey.enter);
    await tester.pumpAndSettle();
    final sent = api.threadRepliesByRoot['m1']!.last;
    expect(sent.content, 'my reply');
    expect(sent.quoteId, 'r1');
    expect(sent.quoteAuthor, 'alice');

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  }, variant: TargetPlatformVariant.only(TargetPlatform.macOS));

  testWidgets('tapping a comment reaction lists who reacted', (tester) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api();
    api.threadRepliesByRoot['m1'] = <ThreadReply>[
      _reply('r1', 'm1', 'alice', 'first comment', 1100),
    ];
    api.reactionsByTarget['r1'] = const <Reaction>[
      Reaction(
        key: '👍',
        url: '',
        count: 2,
        mine: false,
        reactors: <String>['bob', 'carol'],
      ),
    ];
    api.profilesByPubkey['bob'] = const Profile(
      pubkey: 'bob',
      name: 'bob',
      displayName: 'Bob',
      about: '',
      picture: '',
      nip05: '',
    );
    api.profilesByPubkey['carol'] = const Profile(
      pubkey: 'carol',
      name: 'carol',
      displayName: 'Carol',
      about: '',
      picture: '',
      nip05: '',
    );

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();
    await tester.tap(find.text('hello').first);
    await tester.pumpAndSettle();

    // Tapping the comment's pill lists its reactors instead of reacting again.
    await tester.tap(find.byKey(const Key('message-reaction-👍')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('reactor-bob')), findsOneWidget);
    expect(find.byKey(const Key('reactor-carol')), findsOneWidget);
    expect(find.text('Bob'), findsOneWidget);
    expect(find.text('Carol'), findsOneWidget);
    expect(api.sentReactions, isEmpty);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  }, variant: TargetPlatformVariant.only(TargetPlatform.macOS));

  testWidgets('long-press a comment opens its actions sheet on touch', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api();
    api.threadRepliesByRoot['m1'] = <ThreadReply>[
      _reply('r1', 'm1', 'alice', 'first comment', 1100),
    ];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();
    await tester.tap(find.text('hello').first);
    await tester.pumpAndSettle();

    await tester.longPress(
      find.byKey(const Key('thread-reply-r1')),
      warnIfMissed: false,
    );
    await tester.pumpAndSettle();
    expect(find.text('Quote'), findsOneWidget);
    await tester.tap(find.text('Quote'));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('thread-quote-preview')), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  }, variant: TargetPlatformVariant.only(TargetPlatform.android));

  testWidgets('a live reaction updates a comment pill', (tester) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api();
    api.threadRepliesByRoot['m1'] = <ThreadReply>[
      _reply('r1', 'm1', 'alice', 'first comment', 1100),
    ];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();
    await tester.tap(find.text('hello').first);
    await tester.pumpAndSettle();

    final reply = find.byKey(const Key('thread-reply-r1'));
    expect(find.descendant(of: reply, matching: find.text('1')), findsNothing);

    // A reaction arrives live (the engine tallies it; the fake exposes the
    // resulting summary).
    api.reactionsByTarget['r1'] = const <Reaction>[
      Reaction(key: '🎉', url: '', count: 1, mine: false, reactors: <String>[]),
    ];
    api.events.add(
      Event(
        reaction: ReactionEvent(
          community: 'com',
          channel: 'chan',
          target: 'r1',
          author: 'other',
          id: 'react1',
          key: '🎉',
          at: Int64(1200),
        ),
      ),
    );
    // The thread refetches tallies on a debounce.
    await tester.pump(const Duration(milliseconds: 250));
    await tester.pumpAndSettle();

    expect(
      find.descendant(of: reply, matching: find.text('1')),
      findsOneWidget,
    );

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('subscribing and commenting follow a thread', (tester) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api();
    api.threadRepliesByRoot['m1'] = <ThreadReply>[
      _reply('r1', 'm1', 'alice', 'first comment', 1100),
    ];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();
    await tester.tap(find.text('hello').first);
    await tester.pumpAndSettle();

    // Subscribing flips the button and records the follow.
    expect(find.byKey(const Key('thread-subscribe')), findsOneWidget);
    await tester.tap(find.byKey(const Key('thread-subscribe')));
    await tester.pumpAndSettle();
    expect(api.isThreadSubscribed('com', 'chan', 'm1'), isTrue);
    expect(find.text('Subscribed'), findsOneWidget);

    // Unsubscribing removes it.
    await tester.tap(find.byKey(const Key('thread-subscribe')));
    await tester.pumpAndSettle();
    expect(api.isThreadSubscribed('com', 'chan', 'm1'), isFalse);

    // Commenting follows the thread automatically.
    await tester.enterText(find.byKey(const Key('thread-input')), 'my reply');
    await tester.pumpAndSettle();
    await tester.sendKeyEvent(LogicalKeyboardKey.enter);
    await tester.pumpAndSettle();
    expect(api.isThreadSubscribed('com', 'chan', 'm1'), isTrue);
    // The follow clears the thread's unread marker up to the new reply.
    final sub = api.threadSubscription('com', 'chan', 'm1');
    expect(sub, isNotNull);
    expect(sub!.readAt, greaterThan(0));

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  }, variant: TargetPlatformVariant.only(TargetPlatform.macOS));

  testWidgets('channel list shows a followed thread with an unread badge', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api();
    api.threadSubscriptions['com/chan/m1'] = const ThreadSubscription(
      community: 'com',
      channel: 'chan',
      root: 'm1',
      rootAuthor: 'other',
      title: 'hello',
      rootAt: 1000,
      readAt: 0,
    );
    api.threadSummariesByRoot['m1'] = const ThreadSummary(
      root: 'm1',
      count: 2,
      lastAt: 5000,
      lastAuthor: 'alice',
    );

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    // The followed thread appears under its channel with an unread mark.
    expect(find.byKey(const Key('thread-sub-m1')), findsOneWidget);
    expect(find.byKey(const Key('thread-unread-m1')), findsOneWidget);

    // Tapping it opens the thread in the content pane.
    await tester.tap(find.byKey(const Key('thread-sub-m1')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('thread-view')), findsOneWidget);

    // Opening clears the badge.
    expect(find.byKey(const Key('thread-unread-m1')), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('sending in the composer appends the reply', (tester) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api();

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();
    await tester.tap(find.text('hello'));
    await tester.pumpAndSettle();

    await tester.enterText(
      find.byKey(const Key('thread-input')),
      'first reply',
    );
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('thread-send')));
    await tester.pumpAndSettle();

    expect(api.sentThreadReplies, contains('first reply'));
    expect(find.text('first reply'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  // The thread reply bar mirrors the chat composer: an attach button, the
  // chrome-free surface bar, and a send button that appears with input.
  testWidgets('reply composer matches the chat composer affordances', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api();

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();
    await tester.tap(find.text('hello'));
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('thread-attach')), findsOneWidget);
    final bar = find.byKey(const Key('thread-composer'));
    expect(bar, findsOneWidget);
    final theme = Theme.of(tester.element(bar));
    expect(tester.widget<ColoredBox>(bar).color, theme.colorScheme.surface);

    await tester.enterText(find.byKey(const Key('thread-input')), 'hi');
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('thread-send')), findsOneWidget);
    // Same quiet surface chip as the chat send button (not primary/onPrimary).
    final send = find.byKey(const Key('thread-send'));
    final context = tester.element(send);
    expect(
      tester
          .widget<Material>(
            find.descendant(of: send, matching: find.byType(Material)).first,
          )
          .color,
      AppTheme.controlSurface(context),
    );
    expect(
      IconTheme.of(tester.element(find.byIcon(Icons.send))).color,
      AppTheme.onControlSurface(context),
    );

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('long-press opens the message actions on touch platforms', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api();

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    await tester.longPress(find.text('hello'));
    await tester.pumpAndSettle();
    expect(find.text('Pin message'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  }, variant: TargetPlatformVariant.only(TargetPlatform.android));

  testWidgets('a root with replies shows the reply-count chip', (tester) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api();
    api.threadRepliesByRoot['m1'] = <ThreadReply>[
      _reply('r1', 'm1', 'other', 'one', 1100),
      _reply('r2', 'm1', 'other', 'two', 1200),
    ];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('message-replies-m1')), findsOneWidget);
    expect(find.text('2 replies'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('groups consecutive replies and splits on a top-level message', (
    tester,
  ) async {
    final api = _api();
    api.historyByChannel['chan'] = <Message>[
      _message('m1', 'other', 'root', 1000),
      _message('m2', 'other', 'middle', 3000),
    ];
    api.threadRepliesByRoot['m1'] = <ThreadReply>[
      _reply('r1', 'm1', 'other', 'a', 1100),
      _reply('r2', 'm1', 'other', 'b', 1200),
      // After the top-level m2, so a second group.
      _reply('r3', 'm1', 'other', 'c', 3100),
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

    final aggregates = find.byWidgetPredicate(
      (widget) =>
          widget.key is ValueKey<String> &&
          (widget.key! as ValueKey<String>).value.startsWith(
            'thread-aggregate-m1',
          ),
    );
    expect(aggregates, findsNWidgets(2));

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('grouped replies preview the OP and show commenter avatars', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(600, 800));
    final api = _api();
    final mentioned =
        'npub180cvv07tjdrrgpa0j7j7tmnyl2yr6yr7l8j4s3evf6u64th6gkwsyjh6w6';
    api.profilesByPubkey[decodeNip19Pubkey(mentioned)!] = const Profile(
      pubkey: '',
      name: 'Alice',
      displayName: '',
      about: '',
      picture: '',
      nip05: '',
    );
    api.historyByChannel['chan'] = <Message>[
      _message(
        'm1',
        'other',
        'see nostr:$mentioned for the original post',
        1000,
      ),
    ];
    api.threadRepliesByRoot['m1'] = <ThreadReply>[
      _reply('r1', 'm1', 'alice', 'a', 1100),
      _reply('r2', 'm1', 'bob', 'b', 1200),
      _reply('r3', 'm1', 'carol', 'c', 1300),
      _reply('r4', 'm1', 'dave', 'd', 1400),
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

    final aggregate = find.byKey(const Key('thread-aggregate-m1-r1'));
    expect(aggregate, findsOneWidget);
    // The first line previews the OP content and renders the raw
    // `nostr:npub...` mention as `@name`.
    expect(
      find.descendant(
        of: aggregate,
        matching: find.textContaining('the original post', findRichText: true),
      ),
      findsOneWidget,
    );
    expect(
      find.descendant(
        of: aggregate,
        matching: find.textContaining('@Alice', findRichText: true),
      ),
      findsOneWidget,
    );
    // The second line shows the thread's total reply count ...
    expect(
      find.descendant(of: aggregate, matching: find.text('4')),
      findsOneWidget,
    );
    // ... the OP avatar plus the first three commenter avatars ...
    expect(
      find.descendant(of: aggregate, matching: find.byType(UserAvatar)),
      findsNWidgets(4),
    );
    // ... and a `+k` badge for the remaining commenters.
    expect(
      find.descendant(of: aggregate, matching: find.text('+1')),
      findsOneWidget,
    );

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('Call View survives entering and leaving a thread', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api()
      ..settings = const AppSettings(
        relays: <String>[],
        theme: 'system',
        broker: 'https://broker.example',
      );
    api.channelsByCommunity['com'] = <Channel>[
      const Channel(
        id: 'chan',
        name: 'general',
        private: false,
        epoch: 0,
        voiceParticipants: <String>['alicepubkeyalice'],
      ),
    ];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('voice-join-chan')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('call-panel')), findsOneWidget);

    await tester.tap(find.text('hello'));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('thread-view')), findsOneWidget);
    expect(find.byKey(const Key('call-panel')), findsOneWidget);

    await tester.tap(find.byKey(const Key('thread-close')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('call-panel')), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('replaces the reply composer without SEND_MESSAGES', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api();
    api.channelsByCommunity['com'] = const <Channel>[
      Channel(
        id: 'chan',
        name: 'general',
        private: false,
        epoch: 0,
        permissions: 0,
      ),
    ];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();
    // Posting is denied, but the thread is still readable; opening it swaps the
    // reply composer for the read-only notice.
    expect(find.byKey(const Key('timeline-read-only')), findsOneWidget);
    await tester.tap(find.text('hello'));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('thread-view')), findsOneWidget);
    expect(find.byKey(const Key('thread-read-only')), findsOneWidget);
    expect(find.byKey(const Key('thread-composer')), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });
}
