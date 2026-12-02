import 'package:fixnum/fixnum.dart';
import 'package:flutter/foundation.dart' as foundation;
import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/data/concord_data.dart';
import 'package:concord/features/loading_status.dart';
import 'package:concord/features/channel_list_screen.dart';
import 'package:concord/features/channel_permissions_screen.dart';
import 'package:concord/l10n/app_localizations.dart';
import 'package:concord/l10n/app_localizations_en.dart';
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

void main() {
  setUp(ConcordData.clear);

  testWidgets('lists channels and creates a new one', (tester) async {
    final api = FakeConcordApi()
      ..channelsByCommunity['com'] = <Channel>[
        const Channel(id: 'c1', name: 'general', private: false, epoch: 0),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: ChannelListScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('general'), findsOneWidget);

    // The plus asks what to add; pick a channel.
    await tester.tap(find.byIcon(Icons.add));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('create-channel')));
    await tester.pumpAndSettle();
    await tester.enterText(find.byType(TextField), 'random');
    await tester.tap(find.text('Create'));
    await tester.pumpAndSettle();
    expect(find.text('random'), findsOneWidget);

    // Dispose the screen so its periodic status timer is cancelled.
    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('packs channel rows tightly without gaps', (tester) async {
    final api = FakeConcordApi()
      ..channelsByCommunity['com'] = <Channel>[
        const Channel(id: 'c1', name: 'general', private: false, epoch: 0),
        const Channel(id: 'c2', name: 'random', private: false, epoch: 0),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: ChannelListScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();

    // The navigation rows use the compact 40px floor instead of Material's
    // default 56px, and consecutive rows sit flush against each other.
    final first = tester.getRect(find.byKey(const Key('channel-c1')));
    final second = tester.getRect(find.byKey(const Key('channel-c2')));
    expect(first.height, 40);
    expect(second.height, 40);
    expect(second.top, first.bottom);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('creates a private channel from the new-channel dialog', (
    tester,
  ) async {
    final api = FakeConcordApi()..channelsByCommunity['com'] = <Channel>[];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: ChannelListScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const Key('channel-new')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('create-channel')));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.byKey(const Key('channel-name-input')),
      'secret',
    );
    await tester.tap(find.byKey(const Key('channel-private-input')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('channel-create-confirm')));
    await tester.pumpAndSettle();

    expect(api.channelsByCommunity['com']!.single.private, isTrue);
    expect(find.byIcon(Icons.lock), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('recovers dropped live events automatically', (tester) async {
    final api = FakeConcordApi()
      ..syncStatus = const SyncStatus(
        droppedEvents: 3,
        running: <String, bool>{},
      )
      ..channelsByCommunity['com'] = <Channel>[
        const Channel(id: 'c1', name: 'general', private: false, epoch: 0),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: ChannelListScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.byIcon(Icons.warning_amber), findsNothing);

    // The 5s status poll notices the drops and starts a full recovery sync on
    // its own — no button needs to be tapped. Once the counter resets the
    // warning clears by itself.
    final loadsBefore = api.listChannelsCalls;
    await tester.pump(const Duration(seconds: 5));
    await tester.pumpAndSettle();
    expect(api.syncFullCalls, <bool>[true]);
    // Recovery also reloads the list: a dropped notification is not new data,
    // so the sync may emit SyncEvent(stored: 0), which the sidebar ignores.
    expect(api.listChannelsCalls, greaterThan(loadsBefore));
    expect(find.byIcon(Icons.warning_amber), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('has no manual sync button', (tester) async {
    final api = FakeConcordApi()
      ..channelsByCommunity['com'] = <Channel>[
        const Channel(id: 'c1', name: 'general', private: false, epoch: 0),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: ChannelListScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();

    // State syncs on open and dropped events recover themselves, so the
    // channel list carries no "Sync now" affordance.
    expect(find.byIcon(Icons.sync), findsNothing);
    expect(api.syncFullCalls, isEmpty);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('badges unread channels and clears on open', (tester) async {
    final api = FakeConcordApi()
      ..channelsByCommunity['com'] = <Channel>[
        const Channel(id: 'c1', name: 'general', private: false, epoch: 0),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: ChannelListScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();
    // A channel never opened here starts unread, mirroring the community rail.
    expect(find.byKey(const Key('channel-unread-c1')), findsOneWidget);

    // A live message newer than the read marker keeps it unread.
    api.events.add(
      Event(
        message: MessageEvent(
          community: 'com',
          channel: 'c1',
          author: 'other',
          content: 'hi',
          at: Int64(1),
          id: 'x1',
        ),
      ),
    );
    await tester.pump();
    await tester.pump();
    expect(find.byKey(const Key('channel-unread-c1')), findsOneWidget);

    // Opening the channel clears its badge; returning keeps it clear.
    await tester.tap(find.text('general'));
    await tester.pumpAndSettle();
    await tester.pageBack();
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('channel-unread-c1')), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('seeds unread badges from stored message times', (tester) async {
    final api = FakeConcordApi()
      ..channelsByCommunity['com'] = <Channel>[
        const Channel(
          id: 'c1',
          name: 'general',
          private: false,
          epoch: 0,
          lastMessageAt: 500,
        ),
        const Channel(id: 'c2', name: 'quiet', private: false, epoch: 0),
      ];
    // c1 has a message newer than its read marker; c2 has no messages and has
    // never been opened, so both read as unread.
    api.readMarkers['com/c1'] = 100;

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: ChannelListScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('channel-unread-c1')), findsOneWidget);
    expect(find.byKey(const Key('channel-unread-c2')), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('stays read across a community re-entry', (tester) async {
    final api = FakeConcordApi()
      ..channelsByCommunity['com'] = <Channel>[
        const Channel(
          id: 'c1',
          name: 'general',
          private: false,
          epoch: 0,
          lastMessageAt: 500,
        ),
      ]
      ..historyByChannel['c1'] = <Message>[
        const Message(
          community: 'com',
          channel: 'c1',
          author: 'other',
          content: 'hi',
          at: 500,
          expiresAt: 0,
          id: 'm1',
        ),
      ];

    Widget app() => MaterialApp(
      localizationsDelegates: AppLocalizations.localizationsDelegates,
      supportedLocales: AppLocalizations.supportedLocales,
      home: ChannelListScreen(api: api, community: community),
    );

    await tester.pumpWidget(app());
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('channel-unread-c1')), findsOneWidget);

    // Opening the channel persists the read marker at the newest message.
    await tester.tap(find.text('general'));
    await tester.pumpAndSettle();
    await tester.pageBack();
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('channel-unread-c1')), findsNothing);

    // Re-entering the community reloads the list; the badge must stay gone.
    await tester.pumpWidget(const SizedBox());
    await tester.pumpWidget(app());
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('channel-unread-c1')), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('coalesces a burst of edition events into one reload', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..channelsByCommunity['com'] = <Channel>[
        const Channel(id: 'c1', name: 'general', private: false, epoch: 0),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: ChannelListScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();
    final baseline = api.listChannelsCalls;

    // A first sync emits one Edition per control change; the screen must fold
    // them into a single reload instead of one per event.
    for (var i = 0; i < 10; i++) {
      api.events.add(
        Event(
          edition: EditionEvent(
            community: 'com',
            entity: 'e$i',
            version: Int64(i),
          ),
        ),
      );
    }
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 350));
    await tester.pumpAndSettle();
    expect(api.listChannelsCalls - baseline, 1);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('hides channel permissions on a legacy community', (
    tester,
  ) async {
    foundation.debugDefaultTargetPlatformOverride = TargetPlatform.android;
    addTearDown(() => foundation.debugDefaultTargetPlatformOverride = null);
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..channelsByCommunity['com'] = <Channel>[
        const Channel(id: 'c1', name: 'general', private: false, epoch: 0),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: ChannelListScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();

    await tester.longPress(find.byIcon(Icons.tag));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('channel-actions-permissions')), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('opens channel permissions on a Roles v2 community', (
    tester,
  ) async {
    foundation.debugDefaultTargetPlatformOverride = TargetPlatform.android;
    addTearDown(() => foundation.debugDefaultTargetPlatformOverride = null);
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..permissionsResult = const CommunityPermissions(
        permissions: 0,
        owner: true,
        rolesV2: true,
      )
      ..channelsByCommunity['com'] = <Channel>[
        const Channel(id: 'c1', name: 'general', private: false, epoch: 0),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: ChannelListScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();

    await tester.longPress(find.byIcon(Icons.tag));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('channel-actions-permissions')));
    await tester.pumpAndSettle();

    expect(find.byType(ChannelPermissionsScreen), findsOneWidget);
    expect(find.text(AppLocalizationsEn().channelPermissions), findsWidgets);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('inherits a category permissions scope from channel edit', (
    tester,
  ) async {
    foundation.debugDefaultTargetPlatformOverride = TargetPlatform.android;
    addTearDown(() => foundation.debugDefaultTargetPlatformOverride = null);
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..permissionsResult = const CommunityPermissions(
        permissions: 0,
        owner: true,
        rolesV2: true,
      )
      ..categoriesByCommunity['com'] = const <Category>[
        Category(id: 'cat-1', name: 'Text'),
      ]
      ..channelsByCommunity['com'] = <Channel>[
        const Channel(
          id: 'c1',
          name: 'general',
          private: false,
          epoch: 0,
          category: 'cat-1',
        ),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: ChannelListScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();

    await tester.longPress(find.byIcon(Icons.tag));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('channel-actions-edit')));
    await tester.pumpAndSettle();

    final inherit = find.byKey(const Key('channel-inherit-category'));
    await tester.ensureVisible(inherit);
    await tester.tap(inherit);
    await tester.pump();
    await tester.tap(
      find.descendant(
        of: find.byType(AlertDialog),
        matching: find.text(AppLocalizationsEn().save),
      ),
    );
    await tester.pumpAndSettle();

    expect(api.syncsByChannel['c1'], 'cat-1');

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('makes a channel private and public from the actions sheet', (
    tester,
  ) async {
    // Touch layout: the row overflow menu lives behind a long press.
    foundation.debugDefaultTargetPlatformOverride = TargetPlatform.android;
    addTearDown(() => foundation.debugDefaultTargetPlatformOverride = null);
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..channelsByCommunity['com'] = <Channel>[
        const Channel(id: 'c1', name: 'general', private: false, epoch: 0),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: ChannelListScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();

    // The row action is the explicit key-rotating conversion, not an edit
    // switch (CORD-03 §2). The name itself is the reorder grip, so the row's
    // long press lands on the icon gutter.
    await tester.longPress(find.byIcon(Icons.tag));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('channel-actions-privacy')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('channel-privacy-confirm')));
    await tester.pumpAndSettle();
    expect(api.securityCalls, contains('private'));
    expect(find.byIcon(Icons.lock), findsOneWidget);

    // The same action now offers the reverse conversion.
    await tester.longPress(find.byIcon(Icons.lock));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('channel-actions-privacy')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('channel-privacy-confirm')));
    await tester.pumpAndSettle();
    expect(api.securityCalls, contains('public'));
    expect(find.byIcon(Icons.lock), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('edits a channel without an inline private switch', (
    tester,
  ) async {
    foundation.debugDefaultTargetPlatformOverride = TargetPlatform.android;
    addTearDown(() => foundation.debugDefaultTargetPlatformOverride = null);
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..channelsByCommunity['com'] = <Channel>[
        const Channel(id: 'c1', name: 'general', private: false, epoch: 0),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: ChannelListScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();

    await tester.longPress(find.byIcon(Icons.tag));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Edit channel'));
    await tester.pumpAndSettle();

    // Visibility is a key rotation, not an inline switch (CORD-03 §2).
    expect(find.text('Private'), findsNothing);
    expect(find.byKey(const Key('channel-make-private')), findsOneWidget);

    await tester.tap(find.byKey(const Key('channel-make-private')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('channel-privacy-confirm')));
    await tester.pumpAndSettle();

    expect(api.securityCalls, contains('private'));
    expect(find.byType(AlertDialog), findsNothing);
    expect(find.byIcon(Icons.lock), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('reorders a channel by long-press dragging its name', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..channelsByCommunity['com'] = <Channel>[
        const Channel(id: 'c1', name: 'general', private: false, epoch: 0),
        const Channel(id: 'c2', name: 'random', private: false, epoch: 0),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: ChannelListScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();

    // Long-press the second channel's name, then drag it above the first; the
    // engine is asked to mint an order key and the list reloads in the new
    // order.
    final gesture = await tester.startGesture(
      tester.getCenter(find.byKey(const Key('channel-drag-c2'))),
    );
    await tester.pump(const Duration(milliseconds: 600));
    await gesture.moveBy(const Offset(0, -120));
    await tester.pump();
    await gesture.up();
    await tester.pumpAndSettle();

    expect(api.movedChannels, contains('com/c2'));
    expect(api.channelsByCommunity['com']!.first.id, 'c2');

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('retries an empty channel list until channels arrive', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..channelsByCommunity['com'] = const <Channel>[];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: ChannelListScreen(api: api, community: community),
      ),
    );
    await tester.pump();
    await tester.pump();
    expect(find.text('general'), findsNothing);
    // While waiting for the Control Plane the screen shows a progress
    // indicator rather than "No channels yet".
    expect(find.byType(LoadingStatus), findsOneWidget);
    expect(find.text('Loading channels…'), findsOneWidget);

    // The Run loop finishes syncing the Control Plane and channels appear.
    api.channelsByCommunity['com'] = <Channel>[
      const Channel(id: 'c1', name: 'general', private: false, epoch: 0),
    ];
    await tester.pump(const Duration(seconds: 2));
    await tester.pump();
    expect(find.text('general'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('ignores Sync events while the channel list is still empty', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..channelsByCommunity['com'] = const <Channel>[];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: ChannelListScreen(api: api, community: community),
      ),
    );
    await tester.pump();
    await tester.pump();
    final baseline = api.listChannelsCalls;

    // The engine's empty-list recovery sync emits a Sync event. Reloading on
    // it would start another sync and spin forever (GUI-27); the 2s retry owns
    // the empty case, so the event must be ignored.
    api.events.add(
      Event(
        sync: SyncEvent(community: 'com', stored: 0, cursor: Int64.ZERO),
      ),
    );
    await tester.pump(const Duration(milliseconds: 350));
    await tester.pump();
    expect(api.listChannelsCalls, baseline);

    // The retry timer still drives a reload.
    await tester.pump(const Duration(seconds: 2));
    await tester.pump();
    expect(api.listChannelsCalls, baseline + 1);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('groups channels into collapsible categories', (tester) async {
    final api = FakeConcordApi()
      ..channelsByCommunity['com'] = <Channel>[
        const Channel(id: 'c0', name: 'general', private: false, epoch: 0),
        const Channel(
          id: 'c1',
          name: 'agora',
          private: false,
          epoch: 0,
          category: 'cat1',
        ),
        const Channel(
          id: 'c2',
          name: 'armada',
          private: false,
          epoch: 0,
          category: 'cat1',
        ),
        const Channel(
          id: 'c3',
          name: 'bitcoin',
          private: false,
          epoch: 0,
          category: 'cat2',
        ),
      ]
      ..categoriesByCommunity['com'] = <Category>[
        const Category(id: 'cat1', name: 'APPS'),
        const Category(id: 'cat2', name: 'PROTOCOLS & INFRA'),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: ChannelListScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('APPS'), findsOneWidget);
    expect(find.text('PROTOCOLS & INFRA'), findsOneWidget);
    // Category-less channels stand on their own: there is no synthetic group
    // label for them.
    expect(find.text('UNCATEGORIZED'), findsNothing);
    expect(find.text('general'), findsOneWidget);
    expect(find.text('agora'), findsOneWidget);
    expect(find.text('bitcoin'), findsOneWidget);

    // Collapsing APPS hides only its channels.
    await tester.tap(find.byKey(const Key('category-header-cat1')));
    await tester.pumpAndSettle();
    expect(find.text('agora'), findsNothing);
    expect(find.text('armada'), findsNothing);
    expect(find.text('bitcoin'), findsOneWidget);
    expect(find.text('general'), findsOneWidget);

    await tester.tap(find.byKey(const Key('category-header-cat1')));
    await tester.pumpAndSettle();
    expect(find.text('agora'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('creates a category and puts a new channel in it', (
    tester,
  ) async {
    final api = FakeConcordApi()..channelsByCommunity['com'] = <Channel>[];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: ChannelListScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();

    // Both creates live behind the footer's plus: pick a Category first.
    await tester.tap(find.byKey(const Key('channel-new')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('create-category')));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.byKey(const Key('category-name-input')),
      'LOUNGE',
    );
    await tester.tap(find.byKey(const Key('category-create-confirm')));
    await tester.pumpAndSettle();
    expect(api.createdCategories, <String>['LOUNGE']);
    expect(find.text('LOUNGE'), findsOneWidget);

    await tester.tap(find.byKey(const Key('channel-new')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('create-channel')));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.byKey(const Key('channel-name-input')),
      'memes',
    );
    await tester.tap(find.byKey(const Key('channel-category-input')));
    await tester.pumpAndSettle();
    await tester.tap(find.text('LOUNGE').last);
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('channel-create-confirm')));
    await tester.pumpAndSettle();
    // The create request carries the category; the engine assigns it in the
    // same RPC (the fake stores it on the created channel).
    expect(api.channelsByCommunity['com']!.single.category, 'category-LOUNGE');
    expect(find.text('memes'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('renames and deletes a category from its header menu', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..channelsByCommunity['com'] = <Channel>[
        const Channel(
          id: 'c1',
          name: 'agora',
          private: false,
          epoch: 0,
          category: 'cat1',
        ),
      ]
      ..categoriesByCommunity['com'] = <Category>[
        const Category(id: 'cat1', name: 'APPS'),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: ChannelListScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const Key('category-menu-cat1')));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Edit category'));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.byKey(const Key('category-name-input')),
      'APPS2',
    );
    await tester.tap(find.byKey(const Key('category-create-confirm')));
    await tester.pumpAndSettle();
    expect(find.text('APPS2'), findsOneWidget);

    await tester.tap(find.byKey(const Key('category-menu-cat1')));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Delete'));
    await tester.pumpAndSettle();
    // The menu item opens the confirmation; confirm it.
    await tester.tap(find.text('Delete'));
    await tester.pumpAndSettle();
    expect(api.deletedCategories, <String>['cat1']);
    expect(find.text('APPS2'), findsNothing);
    // The channel survives; with no Categories left the list is flat again,
    // with no synthetic group around it.
    expect(find.text('agora'), findsOneWidget);
    expect(find.text('UNCATEGORIZED'), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });
}
