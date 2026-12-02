import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/channel_permissions_screen.dart';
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

const Channel channel = Channel(
  id: 'chan-1',
  name: 'general',
  private: false,
  epoch: 0,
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
  home: ChannelPermissionsScreen(
    api: api,
    community: community,
    channel: channel,
  ),
);

void main() {
  testWidgets('lists role overrides and saves allow/deny changes', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..roleList = const <Role>[role]
      ..overwritesByChannel[channel.id] = <ChannelOverwrite>[
        ChannelOverwrite(
          kind: 'role',
          target: role.id,
          allow: 1 << 13,
          deny: 1 << 14,
        ),
      ];
    final l = AppLocalizationsEn();

    await tester.pumpWidget(_host(api));
    await tester.pumpAndSettle();

    expect(find.text(l.channelPermissions), findsOneWidget);
    expect(find.text('Moderator'), findsOneWidget);
    expect(find.textContaining('${l.overwriteAllow}: 1'), findsOneWidget);

    await tester.tap(find.byKey(Key('overwrite-role-${role.id}')));
    await tester.pumpAndSettle();

    // Give send-messages and drop the view-channel allow.
    await tester.tap(find.byKey(const Key('overwrite-send-messages-allow')));
    await tester.tap(find.byKey(const Key('overwrite-view-channel-inherit')));
    await tester.pump();
    await tester.tap(find.byKey(const Key('overwrite-save')));
    await tester.pumpAndSettle();

    final saved = api.savedOverwrites.single;
    expect(saved.$1, community.id);
    expect(saved.$2, channel.id);
    expect(saved.$3, 'role');
    expect(saved.$4, role.id);
    expect(saved.$5, 1 << 14);
    expect(saved.$6, 0);
    expect(find.textContaining('${l.overwriteAllow}: 1'), findsOneWidget);
  });

  testWidgets('clearing an override publishes zero allow and deny', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..overwritesByChannel[channel.id] = const <ChannelOverwrite>[
        ChannelOverwrite(kind: 'everyone', target: '', allow: 0, deny: 1 << 14),
      ];

    await tester.pumpWidget(_host(api));
    await tester.pumpAndSettle();

    await tester.tap(find.byKey(const Key('overwrite-everyone')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('overwrite-clear')));
    await tester.tap(find.byKey(const Key('overwrite-save')));
    await tester.pumpAndSettle();

    final saved = api.savedOverwrites.single;
    expect(saved.$3, 'everyone');
    expect(saved.$4, '');
    expect(saved.$5, 0);
    expect(saved.$6, 0);
    expect(api.overwritesByChannel[channel.id], isEmpty);
  });
}
