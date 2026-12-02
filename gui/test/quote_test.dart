import 'package:fixnum/fixnum.dart';
import 'package:flutter/gestures.dart';
import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/data/concord_data.dart';
import 'package:concord/features/app_shell.dart';
import 'package:concord/features/quote_block.dart';
import 'package:concord/features/thread_view.dart';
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

Message _message(
  String id,
  String author,
  String content,
  int at, {
  String quoteId = '',
  String quoteAuthor = '',
}) => Message(
  community: 'com',
  channel: 'chan',
  author: author,
  content: content,
  at: at,
  expiresAt: 0,
  id: id,
  quoteId: quoteId,
  quoteAuthor: quoteAuthor,
);

FakeConcordApi _api() => FakeConcordApi()
  ..activeAccount = 'me'
  ..communities = <Community>[community]
  ..channelsByCommunity['com'] = <Channel>[channel]
  ..profilesByPubkey['other'] = const Profile(
    pubkey: 'other',
    name: 'Alice',
    displayName: 'Alice',
    about: '',
    picture: '',
    nip05: '',
  );

Widget _timeline(ConcordApi api) => MaterialApp(
  localizationsDelegates: AppLocalizations.localizationsDelegates,
  supportedLocales: AppLocalizations.supportedLocales,
  home: Scaffold(
    body: TimelineView(api: api, community: community, channel: channel),
  ),
);

void main() {
  setUp(ConcordData.clear);

  test('Message maps the NIP-C7 quote fields from proto and event', () {
    final fromProto = Message.fromProto(
      msgpb.ChatMessage(
        community: 'c',
        channel: 'h',
        author: 'a',
        content: 'hi',
        at: Int64(10),
        id: 'q1',
        quoteId: 'orig',
        quoteAuthor: 'bob',
      ),
    );
    expect(fromProto.quoteId, 'orig');
    expect(fromProto.quoteAuthor, 'bob');

    final fromEvent = Message.fromEvent(
      MessageEvent(
        community: 'c',
        channel: 'h',
        author: 'a',
        content: 'hi',
        at: Int64(10),
        id: 'q1',
        quoteId: 'orig',
      ),
    );
    expect(fromEvent.quoteId, 'orig');
    expect(fromEvent.quoteAuthor, '');
  });

  testWidgets("a quoted message renders the author's avatar and an excerpt", (
    tester,
  ) async {
    final api = _api();
    api.historyByChannel['chan'] = <Message>[
      _message('m1', 'other', 'original text', 1000),
      _message(
        'm2',
        'me',
        'my reply',
        2000,
        quoteId: 'm1',
        quoteAuthor: 'other',
      ),
    ];

    await tester.pumpWidget(_timeline(api));
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('message-quote-m2')), findsOneWidget);
    // The excerpt resolves from the loaded original: it appears in both the
    // original row and the quote block.
    expect(find.text('original text'), findsNWidgets(2));
    // The quote shows the quoted author's avatar, not their name (which only
    // appears once, as the original row's header).
    expect(
      find.descendant(
        of: find.byKey(const Key('message-quote-m2')),
        matching: find.byType(UserAvatar),
      ),
      findsOneWidget,
    );
    expect(find.text('Alice'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('paints the quote on the chat background with an onSurface bar', (
    tester,
  ) async {
    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(body: QuoteBlock(text: 'original text')),
      ),
    );

    final scheme = Theme.of(tester.element(find.byType(QuoteBlock)))
        .colorScheme;
    BoxDecoration decorationOf() {
      final container = tester.widget<Container>(
        find.descendant(
          of: find.byType(QuoteBlock),
          matching: find.byType(Container),
        ).first,
      );
      return container.decoration! as BoxDecoration;
    }

    // At rest the quote matches the chat background, so it reads as part of the
    // conversation rather than as a card.
    expect(decorationOf().color, scheme.surface);
    final border = decorationOf().border! as Border;
    expect(border.left.width, 1);
    expect(border.left.color, scheme.onSurface);

    // Hovering lifts it one step, the same tint Material uses for hover.
    final gesture = await tester.createGesture(kind: PointerDeviceKind.mouse);
    await gesture.addPointer(location: Offset.zero);
    addTearDown(gesture.removePointer);
    await gesture.moveTo(tester.getCenter(find.byType(QuoteBlock)));
    await tester.pumpAndSettle();
    expect(decorationOf().color, scheme.surfaceContainer);
  }, variant: TargetPlatformVariant.only(TargetPlatform.macOS));

  testWidgets('a quote whose original is outside the window falls back', (
    tester,
  ) async {
    final api = _api();
    api.historyByChannel['chan'] = <Message>[
      _message(
        'm2',
        'me',
        'my reply',
        2000,
        quoteId: 'missing',
        quoteAuthor: 'other',
      ),
    ];

    await tester.pumpWidget(_timeline(api));
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('message-quote-m2')), findsOneWidget);
    expect(find.text('Quoted message'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('quoting a message arms the composer and sends the q target', (
    tester,
  ) async {
    final api = _api();
    api.historyByChannel['chan'] = <Message>[
      _message('m1', 'other', 'hello', 1000),
    ];

    await tester.pumpWidget(_timeline(api));
    await tester.pumpAndSettle();

    // On touch platforms a plain tap opens the actions sheet.
    await tester.tap(find.text('hello'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Quote'));
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('timeline-quote-preview')), findsOneWidget);
    expect(find.text('hello'), findsNWidgets(2));

    await tester.enterText(find.byKey(const Key('timeline-input')), 'quoting');
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('timeline-send')));
    await tester.pumpAndSettle();

    expect(api.sentQuoteIds.last, 'm1');
    expect(api.sentQuoteAuthors.last, 'other');
    // The pending quote clears after sending.
    expect(find.byKey(const Key('timeline-quote-preview')), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  }, variant: TargetPlatformVariant.only(TargetPlatform.android));

  test('thread title skips a leading NIP-C7 quote reference', () {
    expect(threadTitle('nostr:nevent1abc\nreal body', 'deleted'), 'real body');
    expect(threadTitle('nevent1abc', 'deleted'), 'nevent1abc');
    expect(threadTitle('hello\nworld', 'deleted'), 'hello');
    expect(threadTitle('', 'deleted'), 'deleted');
  });

  testWidgets('tapping a quote jumps to and highlights the quoted message', (
    tester,
  ) async {
    final api = _api();
    api.historyByChannel['chan'] = <Message>[
      _message('m1', 'other', 'needle', 1000),
      _message('m2', 'me', 'filler', 1500),
      _message(
        'm3',
        'me',
        'quoting',
        2000,
        quoteId: 'm1',
        quoteAuthor: 'other',
      ),
    ];

    await tester.pumpWidget(_timeline(api));
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const Key('message-quote-m3')));
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('timeline-highlight-m1')), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('a quote jump turns the floating button into back', (
    tester,
  ) async {
    final api = _api();
    api.historyByChannel['chan'] = <Message>[
      for (var i = 0; i < 30; i++)
        _message('m$i', 'other', 'message $i', 1000 * (i + 1)),
      _message(
        'q1',
        'me',
        'quoting the oldest',
        40000,
        quoteId: 'm0',
        quoteAuthor: 'other',
      ),
    ];

    await tester.pumpWidget(_timeline(api));
    await tester.pumpAndSettle();

    final scroll = tester.widget<ListView>(find.byType(ListView)).controller!;
    final start = scroll.offset;
    final button = find.byKey(const Key('timeline-jump-to-bottom'));

    await tester.tap(find.byKey(const Key('message-quote-q1')));
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('timeline-highlight-m0')), findsOneWidget);
    expect(scroll.offset, greaterThan(start + 100));
    // The jump landed away from the newest message, and the button now walks
    // back instead of jumping to the bottom.
    expect(button.hitTestable(), findsOneWidget);
    expect(
      find.descendant(of: button, matching: find.byIcon(Icons.u_turn_left)),
      findsOneWidget,
    );

    await tester.tap(button);
    await tester.pumpAndSettle();

    expect(scroll.offset, closeTo(start, 1));
    // At the newest message again, the button returns to jump-to-latest and
    // fades out.
    expect(button.hitTestable(), findsNothing);
    expect(
      find.descendant(of: button, matching: find.byIcon(Icons.arrow_downward)),
      findsOneWidget,
    );

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('quote hops stack so back walks through every position', (
    tester,
  ) async {
    final api = _api();
    api.historyByChannel['chan'] = <Message>[
      _message('m0', 'other', 'the oldest post', 1000),
      for (var i = 1; i <= 20; i++)
        _message('m$i', 'other', 'message $i', 1000 * (i + 1)),
      _message(
        'q1',
        'me',
        'quoting the oldest',
        22000,
        quoteId: 'm0',
        quoteAuthor: 'other',
      ),
      _message(
        'q2',
        'me',
        'quoting the relay',
        23000,
        quoteId: 'q1',
        quoteAuthor: 'me',
      ),
    ];

    await tester.pumpWidget(_timeline(api));
    await tester.pumpAndSettle();

    final scroll = tester.widget<ListView>(find.byType(ListView)).controller!;
    final start = scroll.offset;
    final button = find.byKey(const Key('timeline-jump-to-bottom'));

    // Hop 1: the outermost quote jumps to its parent.
    await tester.tap(find.byKey(const Key('message-quote-q2')));
    await tester.pumpAndSettle();
    final firstHop = scroll.offset;
    expect(firstHop, greaterThan(start));

    // Hop 2: the parent's own quote jumps further up.
    await tester.tap(find.byKey(const Key('message-quote-q1')));
    await tester.pumpAndSettle();
    final secondHop = scroll.offset;
    expect(secondHop, greaterThan(firstHop + 100));

    // Back walks the hops in reverse, staying in back mode until the stack is
    // empty.
    await tester.tap(button);
    await tester.pumpAndSettle();
    expect(scroll.offset, closeTo(firstHop, 1));
    expect(
      find.descendant(of: button, matching: find.byIcon(Icons.u_turn_left)),
      findsOneWidget,
    );

    await tester.tap(button);
    await tester.pumpAndSettle();
    expect(scroll.offset, closeTo(start, 1));
    expect(button.hitTestable(), findsNothing);
    expect(
      find.descendant(of: button, matching: find.byIcon(Icons.arrow_downward)),
      findsOneWidget,
    );

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('a thread renders quotes on its root and replies', (
    tester,
  ) async {
    final api = _api();
    api.historyByChannel['chan'] = <Message>[
      _message('orig0', 'other', 'quoted root text', 500),
      _message('orig1', 'other', 'quoted reply text', 600),
    ];
    api.threadRepliesByRoot['m1'] = <ThreadReply>[
      ThreadReply(
        community: 'com',
        channel: 'chan',
        author: 'other',
        content: 'a reply',
        at: 2000,
        expiresAt: 0,
        id: 'r1',
        root: 'm1',
        parent: 'm1',
        rootAuthor: 'other',
        parentAuthor: 'other',
        quoteId: 'orig1',
        quoteAuthor: 'other',
      ),
    ];
    final root = _message(
      'm1',
      'other',
      'root body',
      1000,
      quoteId: 'orig0',
      quoteAuthor: 'other',
    );

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(
          body: ThreadView(
            api: api,
            community: community,
            channel: channel,
            root: root,
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('thread-quote-m1')), findsOneWidget);
    expect(find.byKey(const Key('thread-quote-r1')), findsOneWidget);
    expect(find.text('quoted root text'), findsOneWidget);
    expect(find.text('quoted reply text'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });
}
