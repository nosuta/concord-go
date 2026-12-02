import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/role_access_screen.dart';
import 'package:concord/l10n/app_localizations.dart';
import 'package:concord/l10n/app_localizations_en.dart';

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

const Role role = Role(
  id: 'role-1',
  name: 'Moderator',
  permissions: 0,
  position: 1,
  color: 0xEB459E,
  scopeServer: true,
  scopeChannel: '',
  rank: 'V',
);

Widget _host(FakeConcordApi api) => MaterialApp(
  localizationsDelegates: AppLocalizations.localizationsDelegates,
  supportedLocales: AppLocalizations.supportedLocales,
  home: RoleAccessScreen(api: api, community: community, role: role),
);

void main() {
  testWidgets('links a role to channels and categories', (tester) async {
    final api = FakeConcordApi()
      ..categoriesByCommunity[community.id] = const <Category>[
        Category(id: 'cat-1', name: 'Text'),
      ]
      ..channelsByCommunity[community.id] = const <Channel>[
        Channel(
          id: 'chan-1',
          name: 'general',
          private: false,
          epoch: 0,
          category: 'cat-1',
          syncCategory: 'cat-1',
        ),
        Channel(id: 'chan-2', name: 'random', private: false, epoch: 0),
      ]
      ..overwritesByChannel['cat-1'] = <ChannelOverwrite>[
        const ChannelOverwrite(
          kind: 'role',
          target: 'role-1',
          allow: 1 << 13,
          deny: 0,
        ),
      ];
    final l = AppLocalizationsEn();

    await tester.pumpWidget(_host(api));
    await tester.pumpAndSettle();

    expect(find.text('general'), findsOneWidget);
    expect(find.text('random'), findsOneWidget);
    expect(find.text('Text'), findsWidgets);
    // The synced channel reports the category it inherits.
    expect(find.textContaining(l.roleAccessInherits('Text')), findsOneWidget);

    // Editing the category writes the role overwrite at the category scope.
    await tester.tap(find.byKey(const Key('role-access-category-cat-1')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('overwrite-send-messages-allow')));
    await tester.pump();
    await tester.tap(find.byKey(const Key('overwrite-save')));
    await tester.pumpAndSettle();

    final saved = api.savedOverwrites.single;
    expect(saved.$1, community.id);
    expect(saved.$2, 'cat-1');
    expect(saved.$3, 'role');
    expect(saved.$4, role.id);
    expect(saved.$5, (1 << 13) | (1 << 14));
  });

  testWidgets('editing a synced channel edits its category scope', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..categoriesByCommunity[community.id] = const <Category>[
        Category(id: 'cat-1', name: 'Text'),
      ]
      ..channelsByCommunity[community.id] = const <Channel>[
        Channel(
          id: 'chan-1',
          name: 'general',
          private: false,
          epoch: 0,
          category: 'cat-1',
          syncCategory: 'cat-1',
        ),
      ];

    await tester.pumpWidget(_host(api));
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const Key('role-access-channel-chan-1')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('overwrite-view-channel-deny')));
    await tester.pump();
    await tester.tap(find.byKey(const Key('overwrite-save')));
    await tester.pumpAndSettle();

    final saved = api.savedOverwrites.single;
    expect(saved.$2, 'cat-1');
    expect(saved.$6, 1 << 13);
  });
}
