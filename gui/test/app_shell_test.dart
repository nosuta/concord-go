import 'dart:convert';

import 'package:fixnum/fixnum.dart';
import 'package:flutter/gestures.dart';
import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/data/community_repository.dart';
import 'package:concord/data/concord_data.dart';
import 'package:concord/features/loading_status.dart';
import 'package:concord/features/app_shell.dart';
import 'package:concord/features/community_media.dart';
import 'package:concord/features/feature_flags.dart';
import 'package:concord/features/message_text.dart';
import 'package:concord/features/onboarding_screen.dart';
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

const Community communityB = Community(
  id: 'com2',
  account: 'me',
  name: 'Second',
  description: '',
  relays: <String>[],
  messageExpiration: 0,
  owner: 'me',
);

const Channel channelB = Channel(
  id: 'chan2',
  name: 'lobby',
  private: false,
  epoch: 0,
);

FakeConcordApi _api() => FakeConcordApi()
  ..activeAccount = 'me'
  ..communities = <Community>[community]
  ..channelsByCommunity['com'] = <Channel>[channel]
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
  ];

Widget _app(
  ConcordApi api, {
  String? initialInvite,
  VoidCallback? onInviteHandled,
}) => MaterialApp(
  localizationsDelegates: AppLocalizations.localizationsDelegates,
  supportedLocales: AppLocalizations.supportedLocales,
  home: AppShell(
    api: api,
    initialInvite: initialInvite,
    onInviteHandled: onInviteHandled,
    onAccountChanged: () {},
    onThemeChanged: (_) {},
    onLocaleChanged: (_) {},
  ),
);

/// discoveredVector is a public Discover listing used by the portrait
/// navigation tests (the section content needs at least one card).
const DiscoveredCommunity discoveredVector = DiscoveredCommunity(
  link: 'https://app.example/invite/naddr1xyz#frag',
  linkSigner: 'signer',
  inviter: 'inviter',
  eventId: 'event',
  createdAt: 0,
  resolved: true,
  error: '',
  removed: false,
  community: 'discovered',
  name: 'Vector Community',
  description: 'A private place to talk.',
  icon: null,
  banner: null,
  relays: <String>['wss://relay.ditto.pub'],
  owner: 'inviter',
  channelCount: 2,
  expiresAt: 0,
);

void main() {
  setUp(ConcordData.clear);
  // Feature flags are mutable so the preserved Discover/Inbox paths stay
  // testable. Reset them so a test that opts in cannot leak into another.
  tearDown(() {
    discoverFeatureEnabled = false;
    inboxFeatureEnabled = false;
  });

  testWidgets('wide layout shows rail, channels, members, and a timeline', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api();

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    // Rail + channel sidebar + member panel, with a channel auto-selected
    // (GUI-32: no Home button, no "All messages" placeholder).
    expect(find.byKey(const Key('shell-home')), findsNothing);
    expect(find.byKey(const Key('rail-com')), findsOneWidget);
    // One account/settings bar spans the rail and the channel list (GUI-33).
    expect(find.byKey(const Key('account-bar')), findsOneWidget);
    expect(find.byKey(const Key('rail-account')), findsNothing);
    expect(find.byKey(const Key('sidebar-account')), findsNothing);
    expect(find.widgetWithText(ListTile, 'general'), findsOneWidget);
    expect(find.text('No members'), findsOneWidget);
    expect(find.byKey(const Key('timeline-input')), findsOneWidget);
    expect(find.text('hello'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('account bar shows the active account name and avatar', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api()
      ..profilesByPubkey['me'] = const Profile(
        pubkey: 'me',
        name: 'me',
        displayName: 'Me Myself',
        about: '',
        picture: 'https://example.com/me.png',
        nip05: '',
      );

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    // The bar resolves the account's own kind-0 and shows the display name
    // instead of the shortened npub.
    expect(api.profileRequests, contains('me'));
    expect(
      find.descendant(
        of: find.byKey(const Key('account-bar')),
        matching: find.text('Me Myself'),
      ),
      findsOneWidget,
    );

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('reorders the community rail by long-press dragging', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    const other = Community(
      id: 'com2',
      account: 'me',
      name: 'Other',
      description: '',
      relays: <String>[],
      messageExpiration: 0,
      owner: 'me',
    );
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..communities = <Community>[community, other]
      ..channelsByCommunity['com'] = <Channel>[channel]
      ..channelsByCommunity['com2'] = const <Channel>[];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();
    expect(api.communities.first.id, 'com');

    // Long-press the second community, then drag it above the first.
    final gesture = await tester.startGesture(
      tester.getCenter(find.byKey(const Key('rail-reorder-com2'))),
    );
    await tester.pump(const Duration(milliseconds: 600));
    await gesture.moveBy(const Offset(0, -120));
    await tester.pump();
    await gesture.up();
    await tester.pumpAndSettle();

    expect(api.movedCommunities, contains('com2'));
    expect(api.communities.first.id, 'com2');

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('rail community icon is a square 48x48 tile (GUI-45)', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api();

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    final icon = find.descendant(
      of: find.byKey(const Key('rail-com')),
      matching: find.byType(CommunityIcon),
    );
    expect(icon, findsOneWidget);
    final size = tester.getSize(icon);
    expect(size.width, 48);
    expect(size.height, 48);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('restores the last opened channel on launch (GUI-32)', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api()
      ..lastView = const LastViewRef(community: 'com', channel: 'chan2')
      ..channelsByCommunity['com'] = const <Channel>[
        Channel(id: 'chan', name: 'general', private: false, epoch: 0),
        Channel(id: 'chan2', name: 'random', private: false, epoch: 0),
      ]
      ..historyByChannel['chan2'] = const <Message>[
        Message(
          community: 'com',
          channel: 'chan2',
          author: 'other',
          content: 'restored',
          at: 0,
          expiresAt: 0,
          id: 'm2',
        ),
      ];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    expect(find.text('restored'), findsOneWidget);
    expect(find.text('hello'), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets(
    'narrow layout pages between the channel list and chat (GUI-37)',
    (tester) async {
      await tester.binding.setSurfaceSize(const Size(600, 800));
      final api = _api();

      await tester.pumpWidget(_app(api));
      await tester.pumpAndSettle();

      // Page 0 is the rail + channel list. The selected chat is loaded up front
      // on the adjacent page (allowImplicitScrolling) but is off-screen.
      expect(find.byKey(const Key('shell-home')), findsNothing);
      expect(find.byKey(const Key('rail-com')), findsOneWidget);
      expect(find.byKey(const Key('channel-chan')), findsOneWidget);
      expect(
        find.byKey(const Key('timeline-input')).hitTestable(),
        findsNothing,
      );

      // Tapping a channel pages to the chat.
      await tester.tap(find.byKey(const Key('channel-chan')));
      await tester.pumpAndSettle();
      expect(
        find.byKey(const Key('timeline-input')).hitTestable(),
        findsOneWidget,
      );
      expect(find.byKey(const Key('narrow-members')), findsOneWidget);
      expect(find.text('hello'), findsWidgets);

      // Swiping back returns to the channel list.
      await tester.drag(find.byType(PageView), const Offset(500, 0));
      await tester.pumpAndSettle();
      expect(
        find.byKey(const Key('timeline-input')).hitTestable(),
        findsNothing,
      );
      expect(
        find.byKey(const Key('channel-new')).hitTestable(),
        findsOneWidget,
      );

      await tester.pumpWidget(const SizedBox());
      await api.events.close();
      await api.presenceEvents.close();
      await tester.binding.setSurfaceSize(null);
    },
  );

  testWidgets('narrow restores the last channel on the chat page (GUI-37)', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(600, 800));
    final api = _api()
      ..lastView = const LastViewRef(community: 'com', channel: 'chan');

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    // The restored last view opens on the chat page, not the channel list.
    expect(
      find.byKey(const Key('timeline-input')).hitTestable(),
      findsOneWidget,
    );
    expect(find.text('hello'), findsWidgets);

    // The back affordance returns to the channel list.
    await tester.tap(find.byType(BackButton));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('channel-new')).hitTestable(), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('Android system back returns the portrait chat to the list', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(600, 800));
    final api = _api();

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const Key('channel-chan')));
    await tester.pumpAndSettle();
    expect(
      find.byKey(const Key('timeline-input')).hitTestable(),
      findsOneWidget,
    );

    // The system back must page back to the channel list, not exit the app.
    await tester.binding.handlePopRoute();
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('timeline-input')).hitTestable(), findsNothing);
    expect(find.byKey(const Key('channel-new')).hitTestable(), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('Android system back closes an open thread', (tester) async {
    await tester.binding.setSurfaceSize(const Size(600, 800));
    final api = _api();

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const Key('channel-chan')));
    await tester.pumpAndSettle();
    await tester.tap(find.text('hello'));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('thread-view')), findsOneWidget);

    // The system back returns to the channel chat, not the OS home.
    await tester.binding.handlePopRoute();
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('thread-view')), findsNothing);
    expect(
      find.byKey(const Key('timeline-input')).hitTestable(),
      findsOneWidget,
    );

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('swiping back from an open thread returns to the chat', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(600, 800));
    final api = _api();

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const Key('channel-chan')));
    await tester.pumpAndSettle();
    await tester.tap(find.text('hello'));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('thread-view')), findsOneWidget);

    // A right swipe on the thread follows the finger and closes it back to the
    // chat; it must not page past the chat to the channel list.
    await tester.drag(find.byType(Dismissible), const Offset(400, 0));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('thread-view')), findsNothing);
    expect(
      find.byKey(const Key('timeline-input')).hitTestable(),
      findsOneWidget,
    );
    expect(find.byKey(const Key('channel-new')).hitTestable(), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('finger swiping the channel list opens the chat (GUI-37)', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(600, 800));
    final api = _api();

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    // With no thread open the PageView keeps the finger-following swipe: a
    // left drag on the channel list reveals the chat.
    await tester.drag(
      find.byKey(const Key('channel-chan')),
      const Offset(-400, 0),
    );
    await tester.pumpAndSettle();
    expect(
      find.byKey(const Key('timeline-input')).hitTestable(),
      findsOneWidget,
    );

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets(
    'narrow channel list shows the active bar and clears unread on open (GUI-72)',
    (tester) async {
      await tester.binding.setSurfaceSize(const Size(600, 800));
      final api = _api()
        ..channelsByCommunity['com'] = const <Channel>[
          Channel(id: 'chan', name: 'general', private: false, epoch: 0),
          Channel(
            id: 'chan2',
            name: 'random',
            private: false,
            epoch: 0,
            lastMessageAt: 500,
          ),
        ]
        ..readMarkers['com/chan2'] = 100;

      await tester.pumpWidget(_app(api));
      await tester.pumpAndSettle();

      // The auto-selected channel shows the active bar; the other is unread.
      expect(find.byKey(const Key('channel-active-chan')), findsOneWidget);
      expect(find.byKey(const Key('channel-unread-chan2')), findsOneWidget);

      // Opening the unread channel pages to the chat...
      await tester.tap(find.byKey(const Key('channel-chan2')));
      await tester.pumpAndSettle();
      expect(
        find.byKey(const Key('timeline-input')).hitTestable(),
        findsOneWidget,
      );

      // ...and returning to the list clears its unread and moves the bar.
      await tester.tap(find.byType(BackButton));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('channel-unread-chan2')), findsNothing);
      expect(find.byKey(const Key('channel-active-chan2')), findsOneWidget);

      await tester.pumpWidget(const SizedBox());
      await api.events.close();
      await api.presenceEvents.close();
      await tester.binding.setSurfaceSize(null);
    },
  );

  testWidgets('a fresh account shows the community empty state', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = FakeConcordApi()..activeAccount = 'me';

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    // Discover and Inbox are gated off, so a new identity lands on a plain
    // empty state with the create/join entry points instead of a fallback
    // workspace. The rail still has its add button.
    expect(find.text('No communities yet'), findsOneWidget);
    expect(find.byKey(const Key('empty-create-community')), findsOneWidget);
    expect(find.byKey(const Key('empty-join-community')), findsOneWidget);
    expect(find.byKey(const Key('rail-add-community')), findsOneWidget);
    expect(find.byKey(const Key('rail-inbox')), findsNothing);
    expect(find.byKey(const Key('rail-discover')), findsNothing);
    expect(find.byKey(const Key('inbox-screen')), findsNothing);
    expect(find.byKey(const Key('account-bar')), findsOneWidget);
    expect(find.byKey(const Key('settings-bar')), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('spins until the community rail is confirmed empty', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    // A fresh store: the local rail is empty, but the engine has not finished
    // fetching the account's Community List, so the account may still have
    // communities (a login with an existing identity and an empty database).
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..communitiesPending = true;

    await tester.pumpWidget(_app(api));
    // Not pumpAndSettle: the startup spinner animates for as long as the list
    // stays unconfirmed.
    await tester.pump();
    await tester.pump();

    expect(find.byType(LoadingStatus), findsOneWidget);
    expect(find.text('Loading your communities…'), findsOneWidget);
    expect(find.text('No communities yet'), findsNothing);

    // The fetch settles with no memberships: the retry re-lists and the
    // confirmed empty account lands on the create/join empty state.
    api.communitiesPending = false;
    await tester.pump(CommunityRepository.pendingRetry);
    await tester.pumpAndSettle();
    expect(find.byType(LoadingStatus), findsNothing);
    expect(find.text('No communities yet'), findsOneWidget);
    expect(api.listCommunitiesCalls, greaterThanOrEqualTo(2));

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('rail has no Discover or Inbox entries by default', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api();

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    // Both workspaces are retired from the rail; communities and the add button
    // are the only entries, and the chat workspace still opens normally.
    expect(find.byKey(const Key('rail-inbox')), findsNothing);
    expect(find.byKey(const Key('rail-discover')), findsNothing);
    expect(find.byKey(const Key('rail-com')), findsOneWidget);
    expect(find.byKey(const Key('rail-add-community')), findsOneWidget);
    expect(find.byKey(const Key('inbox-screen')), findsNothing);
    expect(find.byKey(const Key('discover-section-communities')), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets(
    'a fresh account opens portrait Discover on the content (new identity)',
    (tester) async {
      discoverFeatureEnabled = true;
      await tester.binding.setSurfaceSize(const Size(600, 800));
      final api = FakeConcordApi()
        ..activeAccount = 'me'
        ..discoverCommunities = <DiscoveredCommunity>[discoveredVector];

      await tester.pumpWidget(_app(api));
      await tester.pumpAndSettle();

      // A new identity has no community to land in, so Discover is the first
      // workspace; portrait opens its content (the cards) straight away instead
      // of the section list, which would be a dead-end first screen.
      expect(
        find.byKey(const Key('discover-search')).hitTestable(),
        findsOneWidget,
      );
      expect(
        find.byKey(const Key('discover-section-communities')).hitTestable(),
        findsNothing,
      );

      // Back returns to the section list.
      await tester.tap(find.byType(BackButton));
      await tester.pumpAndSettle();
      expect(
        find.byKey(const Key('discover-section-communities')).hitTestable(),
        findsOneWidget,
      );

      await tester.pumpWidget(const SizedBox());
      await api.events.close();
      await api.presenceEvents.close();
      await tester.binding.setSurfaceSize(null);
    },
  );

  testWidgets('portrait Discover crosses to the section content on tap', (
    tester,
  ) async {
    discoverFeatureEnabled = true;
    await tester.binding.setSurfaceSize(const Size(600, 800));
    final api = _api()
      ..discoverCommunities = <DiscoveredCommunity>[discoveredVector];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    // The rail's Discover icon opens the workspace on the section list.
    await tester.tap(find.byKey(const Key('rail-discover')));
    await tester.pumpAndSettle();
    expect(
      find.byKey(const Key('discover-section-communities')).hitTestable(),
      findsOneWidget,
    );
    expect(
      find.byKey(const Key('discover-search')).hitTestable(),
      findsNothing,
    );

    // Tapping the (only) section crosses to its content.
    await tester.tap(find.byKey(const Key('discover-section-communities')));
    await tester.pumpAndSettle();
    expect(
      find.byKey(const Key('discover-search')).hitTestable(),
      findsOneWidget,
    );
    expect(find.text('Vector Community'), findsWidgets);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('rail Inbox icon opens and closes the Inbox view (GUI-77)', (
    tester,
  ) async {
    inboxFeatureEnabled = true;
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api();

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('inbox-screen')), findsNothing);

    // The top-of-rail Inbox icon switches to Inbox and marks itself active.
    await tester.tap(find.byKey(const Key('rail-inbox')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('inbox-screen')), findsOneWidget);
    expect(find.byKey(const Key('inbox-list')), findsOneWidget);
    expect(find.byKey(const Key('rail-inbox-active-inbox')), findsOneWidget);

    // Tapping a community returns to its chat.
    await tester.tap(find.byKey(const Key('rail-com')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('inbox-screen')), findsNothing);
    expect(find.byKey(const Key('rail-active-com')), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('opening a Direct Invite in the Inbox shows its card', (
    tester,
  ) async {
    inboxFeatureEnabled = true;
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    // A Direct Invite has no link: its stable id is the community id. Selecting
    // it must key off the id, not the (empty) link.
    const id = 'direct-community-hex';
    final api = _api()
      ..inboxInviteList = const <InboxInvite>[
        InboxInvite(
          id: id,
          kind: 'direct',
          link: '',
          signer: '',
          relays: <String>[],
          from: 'other',
          at: 1000,
          handled: false,
        ),
      ];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('rail-inbox')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('inbox-list')), findsOneWidget);

    await tester.tap(find.byKey(const Key('inbox-invite-$id')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('inbox-invite-view')), findsOneWidget);

    // Opening marks it handled by id, not by a (empty) link.
    expect(api.inviteHandled.last.link, id);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('does not reload the community rail on Sync events', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api();

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();
    final baseline = api.listCommunitiesCalls;

    // An empty channel list makes the sidebar sync, and the engine emits a
    // Sync event. Reloading the whole community list on it closes a feedback
    // loop that saturates the RPC channel on Web (GUI-27).
    api.events.add(
      Event(
        sync: SyncEvent(community: 'com', stored: 0, cursor: Int64.ZERO),
      ),
    );
    await tester.pump(const Duration(milliseconds: 500));
    expect(api.listCommunitiesCalls, baseline);

    // A Ready event (a session was just adopted) still refreshes the rail.
    api.events.add(
      Event(
        ready: ReadyEvent(community: 'com', account: 'me'),
      ),
    );
    await tester.pump(const Duration(milliseconds: 500));
    expect(api.listCommunitiesCalls, baseline + 1);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('refreshes the open community banner when metadata arrives', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api();
    const banner = MediaRef(
      url: 'https://blob.example/banner',
      key: 'k',
      nonce: 'n',
      hash: 'h',
    );
    // 1x1 transparent PNG; the bytes only need to render, not be meaningful.
    api.mediaByUrl[banner.url] = base64Decode(
      'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==',
    );
    CommunityMediaCache.api = api;
    addTearDown(CommunityMediaCache.clear);

    // The initial community carries no media (metadata has not folded yet).
    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();
    final before = tester.widgetList(find.byType(Image)).length;

    // Metadata folds and the community list now carries the banner.
    const withBanner = Community(
      id: 'com',
      account: 'me',
      name: 'Test',
      description: '',
      relays: <String>[],
      messageExpiration: 0,
      owner: 'me',
      banner: banner,
    );
    api.communities = <Community>[withBanner];
    api.events.add(
      Event(
        ready: ReadyEvent(community: 'com', account: 'me'),
      ),
    );
    await tester.pump(const Duration(milliseconds: 500));
    await tester.pumpAndSettle();

    // The sidebar banner reads the refreshed community and fetches its bytes.
    expect(api.mediaRequests, contains(banner.url));
    expect(tester.widgetList(find.byType(Image)).length, greaterThan(before));

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets(
    'shows a live voice channel and joins its call inline (GUI-20/35)',
    (tester) async {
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
      expect(find.byIcon(Icons.volume_up), findsOneWidget);
      expect(find.byKey(const Key('voice-join-chan')), findsOneWidget);

      // A presence join on a quiet channel turns it live too.
      expect(find.byKey(const Key('voice-join-other')), findsNothing);

      // Joining shows the inline call area above the timeline and starts it.
      expect(find.byKey(const Key('call-panel')), findsNothing);
      await tester.tap(find.byKey(const Key('voice-join-chan')));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('call-panel')), findsOneWidget);
      expect(find.text('Call · general'), findsOneWidget);
      expect(api.joinedCalls, contains('sfu-fake'));

      // The header's hanging-up button reads as an end action.
      final callEnd = tester.widget<Icon>(
        find.descendant(
          of: find.byKey(const Key('call-toggle')),
          matching: find.byIcon(Icons.call_end),
        ),
      );
      expect(
        callEnd.color,
        Theme.of(
          tester.element(find.byKey(const Key('call-toggle'))),
        ).colorScheme.error,
      );

      // Tapping the call view focuses it: the panel takes the content pane while
      // the header (with the red end-call button) stays reachable.
      await tester.tap(find.byKey(const Key('call-view')));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('call-panel-maximized')), findsOneWidget);
      expect(find.byKey(const Key('call-panel')), findsNothing);
      expect(find.byKey(const Key('call-toggle')), findsOneWidget);

      // Tapping it again restores the inline strip above the timeline.
      await tester.tap(find.byKey(const Key('call-view')));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('call-panel')), findsOneWidget);
      expect(find.byKey(const Key('call-panel-maximized')), findsNothing);

      await tester.pumpWidget(const SizedBox());
      await api.events.close();
      await api.presenceEvents.close();
      await tester.binding.setSurfaceSize(null);
    },
  );

  testWidgets('maximizing a call in portrait keeps the header reachable', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(600, 800));
    final api = _api()
      ..settings = const AppSettings(
        relays: <String>[],
        theme: 'system',
        broker: 'https://broker.example',
      );

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    // Page 0 is the list; open the channel's chat and start a call there.
    await tester.tap(find.byKey(const Key('channel-chan')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('call-toggle')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('call-panel')), findsOneWidget);

    await tester.tap(find.byKey(const Key('call-view')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('call-panel-maximized')), findsOneWidget);
    expect(find.byKey(const Key('call-toggle')), findsOneWidget);

    await tester.tap(find.byKey(const Key('call-view')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('call-panel')), findsOneWidget);
    expect(find.byKey(const Key('call-panel-maximized')), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('names live voice participants with their avatar', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    const alice =
        'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa';
    final api = _api();
    api.channelsByCommunity['com'] = const <Channel>[
      Channel(
        id: 'chan',
        name: 'general',
        private: false,
        epoch: 0,
        voiceParticipants: <String>[alice],
      ),
    ];
    api.profilesByPubkey[alice] = const Profile(
      pubkey: alice,
      name: 'alice',
      displayName: 'Alice',
      about: '',
      picture: 'https://example.com/alice.png',
      nip05: '',
    );

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    // The subtitle avatar under the channel name uses the resolved kind-0, not
    // the key-shape placeholder.
    final tile = find.byKey(const Key('channel-chan'));
    final avatars = tester
        .widgetList<UserAvatar>(
          find.descendant(of: tile, matching: find.byType(UserAvatar)),
        )
        .whereType<UserAvatar>();
    expect(
      avatars.any((a) => a.profile?.picture == 'https://example.com/alice.png'),
      isTrue,
    );

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets(
    'keeps a call running across communities and shows it in the account bar '
    '(GUI-35/38)',
    (tester) async {
      await tester.binding.setSurfaceSize(const Size(1200, 800));
      const other = Community(
        id: 'com2',
        account: 'me',
        name: 'Other',
        description: '',
        relays: <String>[],
        messageExpiration: 0,
        owner: 'me',
      );
      final api = FakeConcordApi()
        ..activeAccount = 'me'
        ..communities = <Community>[community, other]
        ..channelsByCommunity['com'] = <Channel>[channel]
        ..channelsByCommunity['com2'] = const <Channel>[
          Channel(id: 'chan2', name: 'general2', private: false, epoch: 0),
        ]
        ..settings = const AppSettings(
          relays: <String>[],
          theme: 'system',
          broker: 'https://broker.example',
        );

      await tester.pumpWidget(_app(api));
      await tester.pumpAndSettle();

      // Start a call in the first community.
      await tester.tap(find.byKey(const Key('call-toggle')));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('call-panel')), findsOneWidget);
      expect(find.byKey(const Key('call-status')), findsOneWidget);
      expect(api.joinedCalls, contains('sfu-fake'));

      // Switching community hides the inline panel but keeps the call alive and
      // shows its status in the account bar.
      await tester.tap(find.byKey(const Key('rail-com2')));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('call-panel')), findsNothing);
      expect(find.byKey(const Key('call-status')), findsOneWidget);
      expect(find.text('In call · general'), findsOneWidget);
      expect(api.leftCalls, isEmpty);

      // Tapping the status returns to the call's channel.
      await tester.tap(find.text('In call · general'));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('call-panel')), findsOneWidget);

      // Hanging up ends the call.
      await tester.tap(find.byKey(const Key('call-hangup')));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('call-status')), findsNothing);
      expect(find.byKey(const Key('call-panel')), findsNothing);
      expect(api.leftCalls, contains('chan'));

      await tester.pumpWidget(const SizedBox());
      await api.events.close();
      await api.presenceEvents.close();
      await tester.binding.setSurfaceSize(null);
    },
  );

  testWidgets('marks a channel live when a presence join arrives (GUI-20)', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api();

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('voice-join-chan')), findsNothing);

    api.events.add(
      Event(
        presence: PresenceEvent(
          community: 'com',
          channel: 'chan',
          author: 'bobpubkeybobpubkey',
          joined: true,
          identity: 'sfu-9',
          broker: 'https://broker.example',
          at: Int64.ZERO,
          verified: true,
        ),
      ),
    );
    await tester.pump();
    await tester.pump();
    expect(find.byIcon(Icons.volume_up), findsOneWidget);
    expect(find.byKey(const Key('voice-join-chan')), findsOneWidget);

    // Leaving clears the indicator.
    api.events.add(
      Event(
        presence: PresenceEvent(
          community: 'com',
          channel: 'chan',
          author: 'bobpubkeybobpubkey',
          joined: false,
        ),
      ),
    );
    await tester.pump();
    await tester.pump();
    expect(find.byKey(const Key('voice-join-chan')), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('reveals the channel row menu on hover (GUI-31)', (tester) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api();

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    final menu = find.byKey(const Key('channel-menu-chan'));
    expect(menu, findsOneWidget);

    final gesture = await tester.createGesture(kind: PointerDeviceKind.mouse);
    await gesture.addPointer(location: Offset.zero);
    addTearDown(gesture.removePointer);
    await gesture.moveTo(tester.getCenter(menu));
    await tester.pumpAndSettle();

    await tester.tap(menu);
    await tester.pumpAndSettle();
    expect(find.text('Edit channel'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  }, variant: TargetPlatformVariant.only(TargetPlatform.macOS));

  testWidgets(
    'account menu offers profile actions, switching, and settings (GUI-23)',
    (tester) async {
      await tester.binding.setSurfaceSize(const Size(1200, 800));
      final api = _api()
        ..accounts = <String>['me', 'other']
        ..exportNpubValue = 'npub1share';

      await tester.pumpWidget(_app(api));
      await tester.pumpAndSettle();

      await tester.tap(find.byKey(const Key('account-bar')));
      await tester.pumpAndSettle();

      // The reference layout: unsupported actions are present but disabled.
      expect(find.text('Edit profile'), findsOneWidget);
      expect(find.text('Set status'), findsOneWidget);
      expect(find.text('Share your profile'), findsOneWidget);
      expect(find.text('Wallet'), findsOneWidget);
      expect(find.text('Add another account'), findsOneWidget);
      expect(find.text('Log out'), findsOneWidget);
      expect(find.byKey(const Key('account-add')), findsOneWidget);
      expect(find.byKey(const Key('account-settings')), findsOneWidget);
      // Edit profile is backed by the engine now; status and wallet are not.
      final editTile = tester.widget<ListTile>(
        find.ancestor(
          of: find.text('Edit profile'),
          matching: find.byType(ListTile),
        ),
      );
      expect(editTile.enabled, isTrue);

      // Share your profile surfaces the npub for copying.
      await tester.ensureVisible(
        find.byKey(const Key('account-share-profile')),
      );
      await tester.tap(find.byKey(const Key('account-share-profile')));
      await tester.pumpAndSettle();
      expect(find.text('Your profile'), findsOneWidget);
      expect(find.text('npub1share'), findsOneWidget);

      await tester.pumpWidget(const SizedBox());
      await api.events.close();
      await api.presenceEvents.close();
      await tester.binding.setSurfaceSize(null);
    },
  );

  testWidgets('account menu shows the active account profile inline', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api();

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const Key('account-bar')));
    await tester.pumpAndSettle();
    // The account menu shows the profile inline, not behind a second tap.
    expect(find.byKey(const Key('profile-copy-npub')), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('account menu edits the kind-0 profile', (tester) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api()
      ..profilesByPubkey['me'] = const Profile(
        pubkey: 'me',
        name: 'me-name',
        displayName: 'Me',
        about: 'bio',
        picture: '',
        nip05: '',
      );

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const Key('account-bar')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('account-edit-profile')));
    await tester.pumpAndSettle();

    // The editor seeds its fields from the resolved metadata.
    expect(find.byKey(const Key('edit-profile-save')), findsOneWidget);
    final nameField = tester.widget<TextField>(
      find.byKey(const Key('edit-profile-name')),
    );
    expect(nameField.controller!.text, 'me-name');

    await tester.enterText(
      find.byKey(const Key('edit-profile-display-name')),
      'New Name',
    );
    await tester.enterText(
      find.byKey(const Key('edit-profile-about')),
      'New bio',
    );
    await tester.tap(find.byKey(const Key('edit-profile-save')));
    await tester.pumpAndSettle();

    expect(api.publishedProfiles, hasLength(1));
    final published = api.publishedProfiles.single;
    expect(published.pubkey, 'me');
    expect(published.name, 'me-name');
    expect(published.displayName, 'New Name');
    expect(published.about, 'New bio');
    expect(find.text('Profile updated'), findsOneWidget);

    // The editor popped back to the workspace and the account bar repaints with
    // the cached profile.
    expect(find.byKey(const Key('edit-profile-save')), findsNothing);
    expect(find.text('New Name'), findsWidgets);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('account menu logs out any account (GUI-23)', (tester) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api()..accounts = <String>['me', 'other'];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    // A non-active account carries its own log out button; the active account
    // uses the standalone row and is not repeated in the switch list.
    await tester.tap(find.byKey(const Key('account-bar')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('account-logout-other')), findsOneWidget);
    expect(find.byKey(const Key('account-logout')), findsOneWidget);
    expect(find.byKey(const Key('account-me')), findsNothing);

    await tester.ensureVisible(find.byKey(const Key('account-logout-other')));
    await tester.tap(find.byKey(const Key('account-logout-other')));
    await tester.pumpAndSettle();
    expect(find.text('Log out this account?'), findsOneWidget);
    await tester.tap(find.byKey(const Key('logout-confirm')));
    await tester.pumpAndSettle();

    expect(api.loggedOutAccounts, <String>['other']);
    expect(api.deletedAccounts, isEmpty);
    expect(api.accounts, <String>['me']);

    // Let the "Logged out" snack bar clear before reopening the menu, since it
    // overlays the account bar at the bottom of the workspace pane.
    await tester.pump(const Duration(seconds: 4));
    await tester.pumpAndSettle();

    // The standalone row logs out the active account.
    await tester.tap(find.byKey(const Key('account-bar')));
    await tester.pumpAndSettle();
    await tester.ensureVisible(find.byKey(const Key('account-logout')));
    await tester.tap(find.byKey(const Key('account-logout')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('logout-confirm')));
    await tester.pumpAndSettle();

    expect(api.loggedOutAccounts, <String>['other', 'me']);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('add-account opens the onboarding screen and logs in (GUI-78)', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api()..accounts = <String>['me'];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const Key('account-bar')));
    await tester.pumpAndSettle();
    await tester.ensureVisible(find.byKey(const Key('account-add')));
    await tester.tap(find.byKey(const Key('account-add')));
    await tester.pumpAndSettle();

    // Add another account reuses the first-run identity screen, so it carries
    // the same generate/import/NIP-07 affordances as onboarding.
    expect(find.byType(OnboardingScreen), findsOneWidget);

    // A bunker:// value routes to loginBunker instead of importSecret.
    await tester.enterText(
      find.byType(TextField),
      'bunker://abc?relay=wss://relay.example',
    );
    await tester.pump();
    await tester.tap(find.widgetWithText(OutlinedButton, 'Log in'));
    await tester.pumpAndSettle();

    expect(api.loggedInBunkers, <String>[
      'bunker://abc?relay=wss://relay.example',
    ]);
    // Success closes the screen and returns to the shell.
    expect(find.byType(OnboardingScreen), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('add-account generate matches the first-run identity flow', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api()..accounts = <String>['me'];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const Key('account-bar')));
    await tester.pumpAndSettle();
    await tester.ensureVisible(find.byKey(const Key('account-add')));
    await tester.tap(find.byKey(const Key('account-add')));
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const Key('onboarding-generate')));
    await tester.pumpAndSettle();

    // Generate runs the same action as first-run onboarding, and the curated
    // defaults are not reseeded for an account that already exists.
    expect(api.generateIdentityCalls, 1);
    expect(api.savedSettings, isNull);
    expect(find.byType(OnboardingScreen), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets(
    'community menu reaches settings, invites, and moderation (GUI-23)',
    (tester) async {
      await tester.binding.setSurfaceSize(const Size(1200, 800));
      final api = _api();

      await tester.pumpWidget(_app(api));
      await tester.pumpAndSettle();

      await tester.tap(find.byKey(const Key('community-menu')));
      await tester.pumpAndSettle();
      expect(find.text('Mark all as read'), findsOneWidget);
      expect(find.text('Community settings'), findsOneWidget);
      expect(find.text('Invite people'), findsOneWidget);
      expect(find.text('Moderation'), findsOneWidget);
      expect(find.text('Mute community'), findsOneWidget);
      expect(find.text('Leave community'), findsOneWidget);

      // Community settings opens the staff screen.
      await tester.tap(find.text('Community settings'));
      await tester.pumpAndSettle();
      expect(find.text('Manage'), findsOneWidget);
      await tester.pageBack();
      await tester.pumpAndSettle();

      // Invite people with an empty recipient mints a link.
      await tester.tap(find.byKey(const Key('community-menu')));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Invite people'));
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const Key('prompt-confirm')));
      await tester.pumpAndSettle();
      expect(api.createdInvites, <String>['com']);
      expect(find.text(api.inviteLink), findsOneWidget);
      await tester.tap(find.text('Done'));
      await tester.pumpAndSettle();

      // A recipient npub sends a Direct Invite instead.
      await tester.tap(find.byKey(const Key('community-menu')));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Invite people'));
      await tester.pumpAndSettle();
      await tester.enterText(
        find.byKey(const Key('prompt-input')),
        'npub1directrecipient',
      );
      await tester.tap(find.byKey(const Key('prompt-confirm')));
      await tester.pumpAndSettle();
      expect(api.sentDirectInvites, <({String community, String recipient})>[
        (community: 'com', recipient: 'npub1directrecipient'),
      ]);

      await tester.pumpWidget(const SizedBox());
      await api.events.close();
      await api.presenceEvents.close();
      await tester.binding.setSurfaceSize(null);
    },
  );

  testWidgets('hides staff actions from a member without permission', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api()
      ..permissionsResult = const CommunityPermissions(
        permissions: 0,
        owner: false,
      );

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    // No staff entries in the community menu.
    await tester.tap(find.byKey(const Key('community-menu')));
    await tester.pumpAndSettle();
    expect(find.text('Community settings'), findsNothing);
    expect(find.text('Invite people'), findsNothing);
    // Reading the member list is not an action; moderation stays reachable.
    expect(find.text('Moderation'), findsOneWidget);
    expect(find.text('Mute community'), findsOneWidget);

    // No create affordance and no per-channel staff menu.
    expect(find.byKey(const Key('channel-new')), findsNothing);
    expect(find.byKey(const Key('channel-menu-chan')), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('hides call actions without CONNECT', (tester) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    const restricted = Channel(
      id: 'chan',
      name: 'general',
      private: false,
      epoch: 0,
      permissions: 0,
      voiceParticipants: <String>['other'],
    );
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..communities = <Community>[community]
      ..channelsByCommunity['com'] = <Channel>[restricted]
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
      ];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('channel-chan')));
    await tester.pumpAndSettle();

    // The channel still opens, but neither the header call button nor the
    // sidebar voice-join affordance is offered.
    expect(find.byKey(const Key('call-toggle')), findsNothing);
    expect(find.byKey(const Key('voice-join-chan')), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('falls back when the open channel is no longer visible', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api()
      ..channelsByCommunity['com'] = const <Channel>[
        Channel(id: 'chan', name: 'general', private: false, epoch: 0),
        Channel(id: 'other', name: 'random', private: false, epoch: 0),
      ];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('channel-active-chan')), findsOneWidget);

    // A later list omits the open channel (its VIEW_CHANNEL was revoked). The
    // shell must not keep a denied timeline open.
    api.channelsByCommunity['com'] = const <Channel>[
      Channel(id: 'other', name: 'random', private: false, epoch: 0),
    ];
    api.events.add(
      Event(
        sync: SyncEvent(community: 'com', stored: 1, cursor: Int64.ZERO),
      ),
    );
    await tester.pump(const Duration(milliseconds: 400));
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('channel-active-other')), findsOneWidget);
    expect(find.byKey(const Key('channel-active-chan')), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('marks all channels read and toggles mute (GUI-23)', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api()
      ..channelsByCommunity['com'] = const <Channel>[
        Channel(id: 'chan', name: 'general', private: false, epoch: 0),
        Channel(
          id: 'chan2',
          name: 'random',
          private: false,
          epoch: 0,
          lastMessageAt: 500,
        ),
      ]
      ..readMarkers['com/chan2'] = 100;

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();
    // The open channel gets the active bar; chan2 has a message newer than its
    // read marker, so it is unread.
    expect(find.byKey(const Key('channel-active-chan')), findsOneWidget);
    expect(find.byKey(const Key('channel-unread-chan2')), findsOneWidget);

    // Muting hides the badge; unmuting brings it back.
    await tester.tap(find.byKey(const Key('community-menu')));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Mute community'));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('channel-unread-chan2')), findsNothing);

    await tester.tap(find.byKey(const Key('community-menu')));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Unmute community'));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('channel-unread-chan2')), findsOneWidget);

    // Mark all as read persists the marker and clears the badge.
    await tester.tap(find.byKey(const Key('community-menu')));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Mark all as read'));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('channel-unread-chan')), findsNothing);
    expect(find.byKey(const Key('channel-unread-chan2')), findsNothing);
    expect(api.readMarkers['com/chan2'], greaterThan(500));

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('rail marks the open community and unread communities (GUI-54)', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    const other = Community(
      id: 'other',
      account: 'me',
      name: 'Other',
      description: '',
      relays: <String>[],
      messageExpiration: 0,
      owner: 'me',
      unread: true,
    );
    final api = _api()
      ..communities = <Community>[community, other]
      ..channelsByCommunity['com'] = const <Channel>[
        Channel(id: 'chan', name: 'general', private: false, epoch: 0),
        Channel(
          id: 'chan2',
          name: 'random',
          private: false,
          epoch: 0,
          lastMessageAt: 500,
        ),
      ]
      ..channelsByCommunity['other'] = const <Channel>[
        Channel(id: 'chano', name: 'general', private: false, epoch: 0),
      ]
      ..readMarkers['com/chan2'] = 100;

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    // The open community gets the bar; a community with unread channels gets a
    // dot. A store-derived unread community is flagged without opening it.
    expect(find.byKey(const Key('rail-active-com')), findsOneWidget);
    expect(find.byKey(const Key('rail-unread-other')), findsOneWidget);
    // The open community shows the bar, not its own dot.
    expect(find.byKey(const Key('rail-unread-com')), findsNothing);
    // Shapes (GUI-54): the unread mark is a 4-wide half-disc; the bar is a
    // 4-wide 40-tall pill. Both are flush with the rail's left edge.
    expect(
      tester.getSize(find.byKey(const Key('rail-unread-other'))),
      const Size(4, 8),
    );
    expect(
      tester.getSize(find.byKey(const Key('rail-active-com'))),
      const Size(4, 40),
    );

    // Switching moves the bar; opening the unread community clears its dot
    // (its channels are now read).
    await tester.tap(find.byKey(const Key('rail-other')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('rail-active-other')), findsOneWidget);
    expect(find.byKey(const Key('rail-unread-other')), findsNothing);
    // The previously open community keeps its live unread dot even though its
    // snapshot said it was read.
    expect(find.byKey(const Key('rail-unread-com')), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('badges communities and channels with unread mentions (GUI-95)', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    const other = Community(
      id: 'other',
      account: 'me',
      name: 'Other',
      description: '',
      relays: <String>[],
      messageExpiration: 0,
      owner: 'me',
    );
    final api = _api()
      ..communities = <Community>[community, other]
      ..channelsByCommunity['com'] = const <Channel>[
        Channel(id: 'chan', name: 'general', private: false, epoch: 0),
        Channel(id: 'chan2', name: 'random', private: false, epoch: 0),
      ]
      ..channelsByCommunity['other'] = const <Channel>[
        Channel(id: 'chano', name: 'general', private: false, epoch: 0),
      ]
      ..inboxMentionList = const <InboxMention>[
        InboxMention(
          community: 'com',
          channel: 'chan2',
          author: 'other',
          content: 'hey nostr:npub1me',
          at: 500,
          id: 'm1',
        ),
      ];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    // The mention is in chan2, not the auto-selected chan, so the community
    // icon and the chan2 row both carry a red notification badge.
    expect(find.byKey(const Key('rail-mention-com')), findsOneWidget);
    expect(find.byKey(const Key('channel-mention-chan2')), findsOneWidget);
    expect(find.byKey(const Key('channel-mention-chan')), findsNothing);
    expect(find.byKey(const Key('rail-mention-other')), findsNothing);

    // Opening the mentioned channel clears both badges.
    await tester.tap(find.text('random'));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('channel-mention-chan2')), findsNothing);
    expect(find.byKey(const Key('rail-mention-com')), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets(
    'does not badge mentions older than the channel read marker (GUI-95)',
    (tester) async {
      await tester.binding.setSurfaceSize(const Size(1200, 800));
      final api = _api()
        ..channelsByCommunity['com'] = const <Channel>[
          Channel(id: 'chan', name: 'general', private: false, epoch: 0),
          Channel(id: 'chan2', name: 'random', private: false, epoch: 0),
        ]
        ..readMarkers['com/chan2'] = 200
        ..inboxMentionList = const <InboxMention>[
          InboxMention(
            community: 'com',
            channel: 'chan2',
            author: 'other',
            content: 'already read',
            at: 100,
            id: 'm1',
          ),
        ];

      await tester.pumpWidget(_app(api));
      await tester.pumpAndSettle();

      expect(find.byKey(const Key('rail-mention-com')), findsNothing);
      expect(find.byKey(const Key('channel-mention-chan2')), findsNothing);

      await tester.pumpWidget(const SizedBox());
      await api.events.close();
      await api.presenceEvents.close();
      await tester.binding.setSurfaceSize(null);
    },
  );

  testWidgets(
    'a message in a closed community marks the rail unread (GUI-68)',
    (tester) async {
      await tester.binding.setSurfaceSize(const Size(1200, 800));
      const other = Community(
        id: 'other',
        account: 'me',
        name: 'Other',
        description: '',
        relays: <String>[],
        messageExpiration: 0,
        owner: 'me',
      );
      final api = _api()
        ..communities = <Community>[community, other]
        ..channelsByCommunity['other'] = const <Channel>[
          Channel(id: 'chano', name: 'general', private: false, epoch: 0),
        ];

      await tester.pumpWidget(_app(api));
      await tester.pumpAndSettle();

      // com is open and read: no dot.
      expect(find.byKey(const Key('rail-unread-com')), findsNothing);

      // Switch to other; com is now closed and still read.
      await tester.tap(find.byKey(const Key('rail-other')));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('rail-unread-com')), findsNothing);

      // A new message in the closed community flags it unread.
      api.events.add(
        Event(
          message: MessageEvent(
            community: 'com',
            channel: 'chan',
            author: 'other',
            content: 'new',
            at: Int64(1000),
            id: 'm2',
          ),
        ),
      );
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('rail-unread-com')), findsOneWidget);

      await tester.pumpWidget(const SizedBox());
      await api.events.close();
      await api.presenceEvents.close();
      await tester.binding.setSurfaceSize(null);
    },
  );

  testWidgets('grows the rail unread dot on hover (GUI-54)', (tester) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    const other = Community(
      id: 'other',
      account: 'me',
      name: 'Other',
      description: '',
      relays: <String>[],
      messageExpiration: 0,
      owner: 'me',
      unread: true,
    );
    final api = _api()..communities = <Community>[community, other];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    final before = tester.getSize(find.byKey(const Key('rail-unread-other')));
    expect(before, const Size(4, 8));

    final gesture = await tester.createGesture(kind: PointerDeviceKind.mouse);
    await gesture.addPointer(location: Offset.zero);
    addTearDown(gesture.removePointer);
    await gesture.moveTo(tester.getCenter(find.byKey(const Key('rail-other'))));
    await tester.pumpAndSettle();

    // Hovering stretches the half-disc to the in-between pill: taller than the
    // dot, shorter than the selected bar.
    final after = tester.getSize(find.byKey(const Key('rail-unread-other')));
    expect(after.height, 20);
    expect(after.width, 4);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  }, variant: TargetPlatformVariant.only(TargetPlatform.macOS));

  testWidgets('grows a read community indicator from zero on hover (GUI-54)', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    const other = Community(
      id: 'other',
      account: 'me',
      name: 'Other',
      description: '',
      relays: <String>[],
      messageExpiration: 0,
      owner: 'me',
    );
    final api = _api()..communities = <Community>[community, other];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    // A read, unselected community has no mark at rest.
    final rest = find.byKey(const Key('rail-hover-other'));
    expect(rest, findsOneWidget);
    expect(tester.getSize(rest).height, 0);

    final gesture = await tester.createGesture(kind: PointerDeviceKind.mouse);
    await gesture.addPointer(location: Offset.zero);
    addTearDown(gesture.removePointer);
    await gesture.moveTo(tester.getCenter(find.byKey(const Key('rail-other'))));
    await tester.pump();
    // Mid-animation the pill is between zero and the in-between height.
    await tester.pump(const Duration(milliseconds: 75));
    final mid = tester.getSize(rest).height;
    expect(mid, greaterThan(0));
    expect(mid, lessThan(20));

    await tester.pumpAndSettle();
    expect(tester.getSize(rest).height, 20);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  }, variant: TargetPlatformVariant.only(TargetPlatform.macOS));

  testWidgets('rail add entry creates and joins (GUI-24/GUI-77)', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = FakeConcordApi()..activeAccount = 'me';

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    // Joining from the rail's add menu reaches the engine with the invite.
    await tester.tap(find.byKey(const Key('rail-add-community')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('rail-add-join')));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.byKey(const Key('prompt-input')),
      'https://x/invite/abc#f',
    );
    await tester.tap(find.byKey(const Key('prompt-confirm')));
    await tester.pumpAndSettle();
    expect(api.joinedLinks, <String>['https://x/invite/abc#f']);

    // Creating a community opens it in the workspace.
    await tester.tap(find.byKey(const Key('rail-add-community')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('rail-add-create')));
    await tester.pumpAndSettle();
    await tester.enterText(find.byKey(const Key('prompt-input')), 'Crew');
    await tester.tap(find.byKey(const Key('prompt-confirm')));
    // The workspace then loads with no channels yet, whose progress spinner
    // never settles; pump a fixed amount instead of pumpAndSettle.
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 50));
    expect(api.createdCommunities, <String>['Crew']);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('creating a community collects relays with Use Outbox', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..settings = const AppSettings(
        relays: <String>['wss://out.example'],
        theme: 'system',
      );

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const Key('rail-add-community')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('rail-add-create')));
    await tester.pumpAndSettle();

    await tester.enterText(find.byKey(const Key('prompt-input')), 'Crew');
    // "Use Outbox" appends the configured Outbox relays to the textarea.
    await tester.tap(find.byKey(const Key('new-community-use-outbox')));
    await tester.pumpAndSettle();
    expect(
      tester
          .widget<TextField>(find.byKey(const Key('new-community-relays')))
          .controller!
          .text,
      'wss://out.example',
    );

    await tester.tap(find.byKey(const Key('prompt-confirm')));
    // The workspace then loads with no channels yet, whose progress spinner
    // never settles; pump a fixed amount instead of pumpAndSettle.
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 50));
    expect(api.createdCommunities, <String>['Crew']);
    expect(api.createdCommunityRelays, <List<String>>[
      <String>['wss://out.example'],
    ]);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets(
    'new-community dialog keeps Use Outbox reachable on short screens',
    (tester) async {
      // A phone with the keyboard up leaves little vertical room for the dialog.
      // Its content must scroll rather than overflow onto the actions row, where
      // Cancel would paint over Use Outbox and swallow the tap (Android bug).
      await tester.binding.setSurfaceSize(const Size(600, 400));
      final api = FakeConcordApi()
        ..activeAccount = 'me'
        ..settings = const AppSettings(
          relays: <String>['wss://out.example'],
          theme: 'system',
        );

      await tester.pumpWidget(_app(api));
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const Key('rail-add-community')));
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const Key('rail-add-create')));
      await tester.pumpAndSettle();

      final useOutbox = find.byKey(const Key('new-community-use-outbox'));
      expect(useOutbox, findsOneWidget);
      await tester.scrollUntilVisible(
        useOutbox,
        -50,
        scrollable: find
            .ancestor(of: useOutbox, matching: find.byType(Scrollable))
            .first,
      );
      await tester.pumpAndSettle();
      await tester.tap(useOutbox);
      await tester.pumpAndSettle();
      expect(
        tester
            .widget<TextField>(find.byKey(const Key('new-community-relays')))
            .controller!
            .text,
        'wss://out.example',
      );
      // The tap must have reached Use Outbox instead of dismissing via Cancel.
      expect(find.byKey(const Key('prompt-confirm')), findsOneWidget);

      await tester.pumpWidget(const SizedBox());
      await api.events.close();
      await api.presenceEvents.close();
      await tester.binding.setSurfaceSize(null);
    },
  );

  testWidgets('creating a community validates the relay text', (tester) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = FakeConcordApi()..activeAccount = 'me';

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const Key('rail-add-community')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('rail-add-create')));
    await tester.pumpAndSettle();

    await tester.enterText(find.byKey(const Key('prompt-input')), 'Crew');
    await tester.enterText(
      find.byKey(const Key('new-community-relays')),
      'not-a-relay',
    );
    await tester.tap(find.byKey(const Key('prompt-confirm')));
    await tester.pumpAndSettle();

    // The dialog stays open and the engine is never asked to create.
    expect(find.byKey(const Key('prompt-confirm')), findsOneWidget);
    expect(find.text('Not a relay URL: not-a-relay'), findsOneWidget);
    expect(api.createdCommunities, isEmpty);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('joining from an invite card switches to the community (GUI-58)', (
    tester,
  ) async {
    ReferencePreviewCache.clear();
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    const ref =
        'https://app.example/invite/naddr1qqqsyqcyq5rqwzqfpg9scrgwpugpzysn#tok';
    final api = _api()
      ..joinedCommunityId = 'joined-crew'
      ..joinedCommunityName = 'Joined Crew'
      ..joinAddsCommunity = true;
    api.historyByChannel['chan'] = <Message>[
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
      title: 'Crew Community',
      subtitle: '',
      author: '',
      eventKind: 0,
      community:
          '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef',
      icon: null,
      expiresAt: 0,
      channelCount: 0,
    );

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();
    expect(find.byType(ReferenceCardView), findsOneWidget);

    await tester.tap(find.byKey(const Key('reference-card-action')));
    await tester.pumpAndSettle();
    await tester.tap(
      find.descendant(
        of: find.byType(AlertDialog),
        matching: find.widgetWithText(FilledButton, 'Join'),
      ),
    );
    // The joined community has no channels yet, so its progress spinner never
    // settles; pump fixed frames instead of pumpAndSettle.
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 50));
    await tester.pump(const Duration(milliseconds: 50));

    expect(api.joinedLinks, <String>[ref]);
    // The shell switched to the joined community: its name now heads the
    // channel sidebar (GUI-58 feedback).
    expect(find.text('Joined Crew'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('URL invite route opens the join dialog and joins', (
    tester,
  ) async {
    ReferencePreviewCache.clear();
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    const ref =
        'https://app.example/invite/naddr1qqqsyqcyq5rqwzqfpg9scrgwpugpzysn#tok';
    final api = _api()
      ..joinedCommunityId = 'routed-crew'
      ..joinedCommunityName = 'Routed Crew'
      ..joinAddsCommunity = true;
    api.referencePreviews[ref] = const ReferencePreview(
      kind: ReferenceKind.invite,
      title: 'Routed Crew',
      subtitle: '',
      author: '',
      eventKind: 0,
      community:
          '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef',
      icon: null,
      expiresAt: 0,
      channelCount: 0,
    );
    var handled = 0;

    await tester.pumpWidget(
      _app(api, initialInvite: ref, onInviteHandled: () => handled++),
    );
    await tester.pumpAndSettle();

    // The URL route resolves the bundle and shows the same card as an in-chat
    // invite link; nothing was joined just by opening the URL.
    expect(find.byType(AlertDialog), findsOneWidget);
    expect(find.byType(ReferenceCardView), findsOneWidget);
    expect(api.joinedLinks, isEmpty);

    await tester.tap(find.byKey(const Key('reference-card-action')));
    await tester.pumpAndSettle();
    await tester.tap(
      find.descendant(
        of: find.byType(AlertDialog).last,
        matching: find.widgetWithText(FilledButton, 'Join'),
      ),
    );
    // The joined community has no channels yet, so its progress spinner never
    // settles; pump fixed frames instead of pumpAndSettle.
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 300));
    await tester.pump(const Duration(milliseconds: 300));

    expect(api.joinedLinks, <String>[ref]);
    // Handling the route clears it, so a rebuild cannot reopen the dialog.
    expect(handled, 1);
    expect(find.byType(AlertDialog), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('URL invite route can join when the preview fails', (
    tester,
  ) async {
    ReferencePreviewCache.clear();
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    const ref =
        'https://app.example/invite/naddr1qqqsyqcyq5rqwzqfpg9scrgwpugpzysn#tok';
    final api = _api()
      ..joinedCommunityId = 'routed-fallback'
      ..joinedCommunityName = 'Routed Fallback'
      ..joinAddsCommunity = true;
    api.referencePreviews[ref] = const ReferencePreview(
      kind: ReferenceKind.invite,
      title: '',
      subtitle: '',
      author: '',
      eventKind: 0,
      community: '',
      icon: null,
      expiresAt: 0,
      channelCount: 0,
      error: 'relay timeout',
    );
    var handled = 0;

    await tester.pumpWidget(
      _app(api, initialInvite: ref, onInviteHandled: () => handled++),
    );
    await tester.pumpAndSettle();

    // No preview is available (slow/cold relay, expired, ...). The user can
    // retry or join anyway; joinLink resolves with its longer deadline.
    expect(
      find.text(
        'This invite could not be loaded. It may be expired, revoked, or unreachable.',
      ),
      findsOneWidget,
    );
    expect(find.text('relay timeout'), findsOneWidget);
    expect(find.widgetWithText(TextButton, 'Retry'), findsOneWidget);

    await tester.tap(find.widgetWithText(FilledButton, 'Join'));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 300));
    await tester.pump(const Duration(milliseconds: 300));

    expect(api.joinedLinks, <String>[ref]);
    expect(handled, 1);
    expect(find.byType(AlertDialog), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('invite to a joined community shows Open and switches (GUI-58)', (
    tester,
  ) async {
    ReferencePreviewCache.clear();
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    const ref =
        'https://app.example/invite/naddr1qqqsyqcyq5rqwzqfpg9scrgwpugpzysn#tok';
    const second = Community(
      id: 'com2',
      account: 'me',
      name: 'Second',
      description: '',
      relays: <String>[],
      messageExpiration: 0,
      owner: 'me',
    );
    final api = _api()..communities = <Community>[community, second];
    api.historyByChannel['chan'] = <Message>[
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
      title: 'Second',
      subtitle: '',
      author: '',
      eventKind: 0,
      community: 'com2',
      icon: null,
      expiresAt: 0,
      channelCount: 0,
    );

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    // Already a member: the action is Open, and it does not join again.
    expect(find.widgetWithText(FilledButton, 'Open'), findsOneWidget);
    await tester.tap(find.byKey(const Key('reference-card-action')));
    // The opened community has no channels yet, so its progress spinner never
    // settles; pump fixed frames instead of pumpAndSettle.
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 50));
    await tester.pump(const Duration(milliseconds: 50));

    expect(api.joinedLinks, isEmpty);
    expect(find.text('Second'), findsWidgets);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('community A -> B -> A reuses the L1 cache without refetching', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api()
      ..communities = <Community>[community, communityB]
      ..channelsByCommunity['com2'] = <Channel>[channelB]
      ..historyByChannel['chan2'] = <Message>[
        const Message(
          community: 'com2',
          channel: 'chan2',
          author: 'other',
          content: 'hi b',
          at: 0,
          expiresAt: 0,
          id: 'b1',
        ),
      ]
      ..membersByCommunity['com'] = const <Member>[
        Member(pubkey: 'me', present: true, kicked: false),
      ]
      ..membersByCommunity['com2'] = const <Member>[
        Member(pubkey: 'me', present: true, kicked: false),
      ];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    // Visit B, then return to A; then bounce A -> B -> A again.
    await tester.tap(find.byKey(const Key('rail-com2')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('rail-com')));
    await tester.pumpAndSettle();

    final channels = api.listChannelsCalls;
    final history = api.historyCalls;
    final members = api.listMemberPageCalls;

    await tester.tap(find.byKey(const Key('rail-com2')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('rail-com')));
    await tester.pumpAndSettle();

    // The fresh L1 snapshots serve both communities: no channel/history/member
    // RPC is re-issued, and no loading spinner appears.
    expect(api.listChannelsCalls, channels);
    expect(api.historyCalls, history);
    expect(api.listMemberPageCalls, members);
    expect(find.byType(LoadingStatus), findsNothing);
    expect(find.text('hello'), findsWidgets);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('reopens the last channel per community from cache (no spinner)', (
    tester,
  ) async {
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    const general = Channel(
      id: 'c0',
      name: 'general',
      private: false,
      epoch: 0,
    );
    const chat = Channel(id: 'c1', name: 'chat', private: false, epoch: 0);
    final api = _api()
      ..communities = <Community>[community, communityB]
      ..channelsByCommunity['com'] = <Channel>[general, chat]
      ..channelsByCommunity['com2'] = <Channel>[channelB]
      ..historyByChannel['c1'] = <Message>[
        const Message(
          community: 'com',
          channel: 'c1',
          author: 'other',
          content: 'cached chat',
          at: 0,
          expiresAt: 0,
          id: 'x1',
        ),
      ]
      ..historyByChannel['chan2'] = <Message>[
        const Message(
          community: 'com2',
          channel: 'chan2',
          author: 'other',
          content: 'hi b',
          at: 0,
          expiresAt: 0,
          id: 'b1',
        ),
      ]
      ..membersByCommunity['com'] = const <Member>[
        Member(pubkey: 'me', present: true, kicked: false),
      ]
      ..membersByCommunity['com2'] = const <Member>[
        Member(pubkey: 'me', present: true, kicked: false),
      ];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    // Open the non-first channel in community A.
    await tester.tap(find.byKey(const Key('channel-c1')));
    await tester.pumpAndSettle();
    expect(find.text('cached chat'), findsWidgets);

    // Visit B, then return to A. A must reopen the remembered channel (not the
    // first), from cache, with no progress indicator.
    await tester.tap(find.byKey(const Key('rail-com2')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('rail-com')));
    await tester.pumpAndSettle();

    expect(find.byType(LoadingStatus), findsNothing);
    expect(find.text('cached chat'), findsWidgets);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });

  testWidgets('rail Discover lists public communities and joins one', (
    tester,
  ) async {
    discoverFeatureEnabled = true;
    await tester.binding.setSurfaceSize(const Size(1200, 800));
    final api = _api()
      ..discoverCommunities = <DiscoveredCommunity>[
        const DiscoveredCommunity(
          link: 'https://app.example/invite/naddr1xyz#frag',
          linkSigner: 'signer',
          inviter: 'inviter',
          eventId: 'event',
          createdAt: 0,
          resolved: true,
          error: '',
          removed: false,
          community: 'discovered',
          name: 'Vector Community',
          description: 'A private place to talk.',
          icon: null,
          banner: null,
          relays: <String>['wss://relay.ditto.pub'],
          owner: 'inviter',
          channelCount: 2,
          expiresAt: 0,
        ),
      ]
      ..joinAddsCommunity = true
      ..joinedCommunityId = 'discovered'
      ..joinedCommunityName = 'Vector Community'
      ..channelsByCommunity['discovered'] = <Channel>[channel];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    // The rail's Discover icon switches the workspace; the section list and the
    // card grid replace the channel list and chat.
    await tester.tap(find.byKey(const Key('rail-discover')));
    await tester.pumpAndSettle();
    expect(
      find.byKey(const Key('discover-section-communities')),
      findsOneWidget,
    );
    expect(find.text('Vector Community'), findsOneWidget);

    // Join opens a confirmation; approving joins the link and switches to it.
    await tester.tap(find.byKey(const Key('discover-join-signer')));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('discover-join-confirm')), findsOneWidget);
    await tester.tap(find.byKey(const Key('discover-join-confirm')));
    await tester.pumpAndSettle();

    expect(
      api.joinedLinks,
      contains('https://app.example/invite/naddr1xyz#frag'),
    );
    expect(find.byKey(const Key('rail-discovered')), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
    await tester.binding.setSurfaceSize(null);
  });
}
