import 'package:fixnum/fixnum.dart';
import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/data/concord_data.dart';
import 'package:concord/features/app_theme.dart';
import 'package:concord/features/members_screen.dart';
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

  testWidgets('shows profile names for members', (tester) async {
    final api = FakeConcordApi()
      ..membersByCommunity['com'] = <Member>[
        const Member(pubkey: 'aaaaaaaaaaaaaaaa', present: true, kicked: false),
      ]
      ..profilesByPubkey['aaaaaaaaaaaaaaaa'] = const Profile(
        pubkey: 'aaaaaaaaaaaaaaaa',
        name: 'alice',
        displayName: 'Alice',
        about: '',
        picture: '',
        nip05: '',
      );

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: MembersScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('Alice'), findsOneWidget);

    await api.events.close();
  });

  testWidgets('shows the member profile inline in the action sheet', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..membersByCommunity['com'] = <Member>[
        const Member(pubkey: 'aaaaaaaaaaaaaaaa', present: true, kicked: false),
      ]
      ..profilesByPubkey['aaaaaaaaaaaaaaaa'] = const Profile(
        pubkey: 'aaaaaaaaaaaaaaaa',
        name: 'alice',
        displayName: 'Alice',
        about: 'loves flowers',
        picture: '',
        nip05: '',
      );

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: MembersScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();

    // Tapping the member opens the action sheet with the profile shown inline.
    await tester.tap(find.byKey(const Key('member-row-aaaaaaaaaaaaaaaa')));
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('profile-copy-npub')), findsOneWidget);
    expect(find.text('loves flowers'), findsOneWidget);
    expect(find.text('Alice'), findsWidgets);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
  });

  testWidgets('re-resolves profiles when the engine emits a ProfilesEvent', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..membersByCommunity['com'] = <Member>[
        const Member(pubkey: 'aaaaaaaaaaaaaaaa', present: true, kicked: false),
      ]
      ..profilesByPubkey['aaaaaaaaaaaaaaaa'] = const Profile(
        pubkey: 'aaaaaaaaaaaaaaaa',
        name: 'old',
        displayName: 'Old Name',
        about: '',
        picture: '',
        nip05: '',
      );

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: MembersScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('Old Name'), findsOneWidget);

    // The engine refreshed this author's kind-0 metadata in the background and
    // announced it; the panel must re-resolve it and repaint (lazy update).
    api.profilesByPubkey['aaaaaaaaaaaaaaaa'] = const Profile(
      pubkey: 'aaaaaaaaaaaaaaaa',
      name: 'new',
      displayName: 'New Name',
      about: '',
      picture: '',
      nip05: '',
    );
    api.events.add(
      Event(profiles: ProfilesEvent(pubkeys: <String>['aaaaaaaaaaaaaaaa'])),
    );
    await tester.pumpAndSettle();
    expect(find.text('New Name'), findsOneWidget);
    expect(find.text('Old Name'), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
  });

  testWidgets('falls back to a shortened key without a profile', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..membersByCommunity['com'] = <Member>[
        const Member(pubkey: 'bbbbbbbbbbbbbbbb', present: false, kicked: false),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: MembersScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();
    final name = tester.widget<Text>(find.text(shortHex('bbbbbbbbbbbbbbbb')));
    expect(find.text(shortHex('bbbbbbbbbbbbbbbb')), findsOneWidget);
    // A placeholder name is de-emphasized (normal weight, GUI-52).
    expect(name.style?.fontWeight, FontWeight.normal);

    await api.events.close();
  });

  testWidgets('coalesces a burst of edition events into one reload', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..membersByCommunity['com'] = <Member>[
        const Member(pubkey: 'aaaaaaaaaaaaaaaa', present: true, kicked: false),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: MembersScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();
    final baseline = api.listMemberPageCalls;

    // A first sync emits one Edition per control change; a reload per event
    // (three RPCs each) would stack up and starve the worker on Web (GUI-27).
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
    expect(api.listMemberPageCalls - baseline, 1);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('shows role badges and the owner badge', (tester) async {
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
        // 'me' is the community owner in the shared fixture.
        Member(pubkey: 'me', present: true, kicked: false),
        Member(
          pubkey: 'bbbbbbbbbbbbbbbb',
          present: true,
          kicked: false,
          roleIds: <String>['cccc'],
        ),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: MembersScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();

    expect(find.text('Owner'), findsOneWidget);
    // 'Mod' now appears both as the group header and as the member's badge
    // (GUI-40).
    expect(find.text('Mod'), findsWidgets);
    expect(
      find.byKey(const Key('role-badge-bbbbbbbbbbbbbbbb-cccc')),
      findsOneWidget,
    );

    // The member's name carries the role's CORD-04 color (GUI-41).
    final name = tester.widget<Text>(find.text(shortHex('bbbbbbbbbbbbbbbb')));
    expect(name.style?.color, const Color(0xFFFF8800));

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('colors the owner name with the theme owner color (GUI-60)', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..membersByCommunity['com'] = const <Member>[
        Member(pubkey: 'me', present: true, kicked: false),
      ]
      ..profilesByPubkey['me'] = const Profile(
        pubkey: 'me',
        name: 'me',
        displayName: 'Owner Name',
        about: '',
        picture: '',
        nip05: '',
      );

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: MembersScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();

    final finder = find.text('Owner Name');
    final name = tester.widget<Text>(finder);
    // The owner is black on light / white on dark (GUI-60), not a role color.
    expect(name.style?.color, AppTheme.owner(tester.element(finder)));

    await api.events.close();
  });

  testWidgets('shows a Bot badge for NIP-24 bot profiles (GUI-44)', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..membersByCommunity['com'] = const <Member>[
        Member(pubkey: 'me', present: true, kicked: false),
        Member(pubkey: 'bbbbbbbbbbbbbbbb', present: true, kicked: false),
      ]
      ..profilesByPubkey['bbbbbbbbbbbbbbbb'] = const Profile(
        pubkey: 'bbbbbbbbbbbbbbbb',
        name: 'helper',
        displayName: 'Helper',
        about: '',
        picture: '',
        nip05: '',
        bot: true,
      );

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: MembersScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();

    expect(find.byKey(const Key('bot-badge-bbbbbbbbbbbbbbbb')), findsOneWidget);
    expect(find.text('Bot'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets(
    'member sheet shows role and Bot badges with the role name color',
    (tester) async {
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
          Member(pubkey: 'me', present: true, kicked: false),
          Member(
            pubkey: 'bbbbbbbbbbbbbbbb',
            present: true,
            kicked: false,
            roleIds: <String>['cccc'],
          ),
        ]
        ..profilesByPubkey['bbbbbbbbbbbbbbbb'] = const Profile(
          pubkey: 'bbbbbbbbbbbbbbbb',
          name: 'helper',
          displayName: 'Helper',
          about: '',
          picture: '',
          nip05: '',
          bot: true,
        );

      await tester.pumpWidget(
        MaterialApp(
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: MembersScreen(api: api, community: community),
        ),
      );
      await tester.pumpAndSettle();

      await tester.tap(find.byKey(const Key('member-row-bbbbbbbbbbbbbbbb')));
      await tester.pumpAndSettle();

      expect(
        find.byKey(const Key('sheet-role-badge-bbbbbbbbbbbbbbbb-cccc')),
        findsOneWidget,
      );
      expect(
        find.byKey(const Key('sheet-bot-badge-bbbbbbbbbbbbbbbb')),
        findsOneWidget,
      );
      // Both the row and the sheet tint the name with the role color.
      final names = tester.widgetList<Text>(find.text('Helper'));
      expect(names.length, 2);
      for (final name in names) {
        expect(name.style?.color, const Color(0xFFFF8800));
      }

      await tester.tapAt(const Offset(10, 10));
      await tester.pumpAndSettle();
      await tester.pumpWidget(const SizedBox());
      await api.events.close();
      await api.presenceEvents.close();
    },
  );

  testWidgets('resolves profiles only for visible members (perf)', (
    tester,
  ) async {
    final members = <Member>[];
    final profiles = <String, Profile>{};
    for (var i = 0; i < 60; i++) {
      final key = i.toRadixString(16).padLeft(64, '0');
      members.add(Member(pubkey: key, present: true, kicked: false));
      profiles[key] = Profile(
        pubkey: key,
        name: 'm$i',
        displayName: 'Member $i',
        about: '',
        picture: '',
        nip05: '',
      );
    }
    final api = FakeConcordApi()
      ..membersByCommunity['com'] = members
      ..profilesByPubkey = profiles;

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: MembersScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();

    // Only the rows that fit the viewport were resolved, never all 60.
    expect(api.profileRequests, isNotEmpty);
    expect(api.profileRequests.length, lessThan(members.length));

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('pages the memberlist instead of loading it whole (perf)', (
    tester,
  ) async {
    // Above the grouping cap (5000) the panel must not load the whole list; it
    // pages instead.
    final members = <Member>[
      for (var i = 0; i < 5001; i++)
        Member(
          pubkey: i.toRadixString(16).padLeft(64, '0'),
          present: true,
          kicked: false,
        ),
    ];
    final api = FakeConcordApi()..membersByCommunity['com'] = members;

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: MembersScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();

    // The first page is bounded, not all 250 members.
    expect(api.memberPageRequests.first, <int>[0, 200]);

    // Scrolling to the bottom streams the remaining page.
    await tester.drag(find.byType(ListView), const Offset(0, -20000));
    await tester.pumpAndSettle();
    expect(
      api.memberPageRequests.any((r) => r[0] == 200 && r[1] == 200),
      isTrue,
      reason:
          'scrolling should request the next page at offset 200: '
          '${api.memberPageRequests}',
    );

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('resumes paging after a refresh at the list bottom', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..membersByCommunity['com'] = List<Member>.generate(
        400,
        (i) => Member(
          pubkey: i.toRadixString(16).padLeft(64, '0'),
          present: true,
          kicked: false,
        ),
      );

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: MembersScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();

    final list = find
        .descendant(
          of: find.byType(ListView),
          matching: find.byType(Scrollable),
        )
        .first;
    final state = tester.state<ScrollableState>(list);
    state.position.jumpTo(state.position.maxScrollExtent);
    await tester.pumpAndSettle();
    expect(
      api.memberPageRequests.any(
        (request) => request[0] == 200 && request[1] == 200,
      ),
      isTrue,
      reason:
          'scrolling to the end must load the next page: '
          '${api.memberPageRequests}',
    );

    // A sync refresh while still at the bottom resets to the first page. No
    // new scroll event arrives, but the second page must be requested again.
    final before = api.memberPageRequests.length;
    api.events.add(
      Event(
        edition: EditionEvent(
          community: 'com',
          entity: 'roles',
          version: Int64(1),
        ),
      ),
    );
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 350));
    await tester.pumpAndSettle();
    expect(
      api.memberPageRequests
          .skip(before)
          .any((request) => request[0] == 200 && request[1] == 200),
      isTrue,
      reason:
          'a refresh at the bottom must resume paging: '
          '${api.memberPageRequests}',
    );

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('keeps role grouping for a community above one page (GUI-64)', (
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
    final members = <Member>[
      for (var i = 0; i < 250; i++)
        Member(
          pubkey: i.toRadixString(16).padLeft(64, '0'),
          present: true,
          kicked: false,
          roleIds: i == 0 ? const <String>['cccc'] : const <String>[],
        ),
    ];
    final api = FakeConcordApi()
      ..roleList = const <Role>[modRole]
      ..membersByCommunity['com'] = members;

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: MembersScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();

    // Only the first page is fetched, yet the role section header shows because
    // the engine returns members in section order with group boundaries (GUI-64).
    expect(api.memberPageRequests.first, <int>[0, 200]);
    expect(
      api.memberPageRequests.any((r) => r[0] == 0 && r[1] == 250),
      isFalse,
      reason:
          'grouping must not require loading the whole list: '
          '${api.memberPageRequests}',
    );
    expect(find.text('Mod'), findsWidgets);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('filters members by the search query (perf)', (tester) async {
    const matchKey =
        'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa';
    const otherKey =
        'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb';
    final api = FakeConcordApi()
      ..membersByCommunity['com'] = const <Member>[
        Member(pubkey: matchKey, present: true, kicked: false),
        Member(pubkey: otherKey, present: true, kicked: false),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: MembersScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('member-row-$matchKey')), findsOneWidget);
    expect(find.byKey(const Key('member-row-$otherKey')), findsOneWidget);

    await tester.enterText(find.byKey(const Key('members-search')), 'aaaa');
    await tester.pump(const Duration(milliseconds: 350));
    await tester.pumpAndSettle();

    // The query reached the engine and only the matching member remains.
    expect(api.memberQueries.last, 'aaaa');
    expect(find.byKey(const Key('member-row-$matchKey')), findsOneWidget);
    expect(find.byKey(const Key('member-row-$otherKey')), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('member search is borderless and dims its bar while focused', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..membersByCommunity['com'] = <Member>[
        const Member(pubkey: 'aaaaaaaaaaaaaaaa', present: true, kicked: false),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: MembersScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();

    final search = find.byKey(const Key('members-search'));
    final decoration = tester.widget<TextField>(search).decoration!;
    expect(decoration.border, InputBorder.none);
    expect(decoration.enabledBorder, InputBorder.none);
    expect(decoration.focusedBorder, InputBorder.none);
    expect(decoration.disabledBorder, InputBorder.none);
    expect(decoration.errorBorder, InputBorder.none);
    expect(decoration.focusedErrorBorder, InputBorder.none);
    expect(decoration.filled, isFalse);

    final theme = Theme.of(tester.element(search));
    Color barColor() => tester
        .widget<ColoredBox>(find.byKey(const Key('members-search-bar')))
        .color;
    expect(barColor(), theme.colorScheme.surface);
    await tester.tap(search);
    await tester.pumpAndSettle();
    // Same tint an InkWell message row paints on hover.
    expect(barColor(), theme.hoverColor);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('staff can timeout a member', (tester) async {
    final l = AppLocalizationsEn();
    final api = FakeConcordApi()
      ..membersByCommunity['com'] = <Member>[
        const Member(pubkey: 'aaaaaaaaaaaaaaaa', present: true, kicked: false),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: MembersScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();

    // Timeout: open the member sheet and enter a unix-second deadline.
    await tester.tap(find.byKey(const Key('member-row-aaaaaaaaaaaaaaaa')));
    await tester.pumpAndSettle();
    await tester.tap(find.text(l.setTimeout));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.byKey(const Key('member-prompt-field')),
      '1900000000',
    );
    await tester.tap(find.text(l.save));
    await tester.pumpAndSettle();
    expect(api.timeouts, <(String, int)>[('aaaaaaaaaaaaaaaa', 1900000000)]);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('staff can nickname a member', (tester) async {
    final l = AppLocalizationsEn();
    final api = FakeConcordApi()
      ..membersByCommunity['com'] = <Member>[
        const Member(pubkey: 'aaaaaaaaaaaaaaaa', present: true, kicked: false),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: MembersScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const Key('member-row-aaaaaaaaaaaaaaaa')));
    await tester.pumpAndSettle();
    await tester.scrollUntilVisible(
      find.byKey(const Key('member-set-nickname')),
      100,
      scrollable: find
          .descendant(
            of: find.byType(BottomSheet),
            matching: find.byType(Scrollable),
          )
          .last,
    );
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('member-set-nickname')));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.byKey(const Key('member-prompt-field')),
      'Nick',
    );
    await tester.tap(find.text(l.save));
    await tester.pumpAndSettle();
    expect(api.nicknames, <(String, String)>[('aaaaaaaaaaaaaaaa', 'Nick')]);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });

  testWidgets('hides moderation actions the member may not apply', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..permissionsResult = const CommunityPermissions(
        permissions: 0,
        owner: false,
      )
      ..canActResult = 0
      ..membersByCommunity['com'] = <Member>[
        const Member(pubkey: 'aaaaaaaaaaaaaaaa', present: true, kicked: false),
      ];

    await tester.pumpWidget(
      MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: MembersScreen(api: api, community: community),
      ),
    );
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const Key('member-row-aaaaaaaaaaaaaaaa')));
    await tester.pumpAndSettle();

    // The profile sheet still opens; every moderation action is hidden.
    expect(find.byType(BottomSheet), findsOneWidget);
    expect(find.byKey(const Key('member-grant-roles')), findsNothing);
    expect(find.byKey(const Key('member-timeout')), findsNothing);
    expect(find.byKey(const Key('member-set-nickname')), findsNothing);
    expect(find.byKey(const Key('member-kick')), findsNothing);
    expect(find.byKey(const Key('member-ban')), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await api.events.close();
    await api.presenceEvents.close();
  });
}
