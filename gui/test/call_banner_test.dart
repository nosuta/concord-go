import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/app_theme.dart';
import 'package:concord/features/call_banner.dart';
import 'package:concord/l10n/app_localizations.dart';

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
  name: 'voice',
  private: false,
  epoch: 0,
);

const String _alice =
    'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa';
const String _bob =
    'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb';
const String _carol =
    'cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc';
const String _dave =
    'dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd';
const String _erin =
    'eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee';

Profile _profile(String pubkey, String name) => Profile(
  pubkey: pubkey,
  name: name,
  displayName: name,
  about: '',
  picture: '',
  nip05: '',
);

CallParticipant _member(String author) => CallParticipant(
  author: author,
  identity: 'sfu-$author',
  broker: 'https://broker.example',
  at: 0,
  verified: true,
);

Presence _presence(String author, {required bool joined}) => Presence(
  community: 'com',
  channel: 'chan',
  author: author,
  joined: joined,
  identity: 'sfu-$author',
  broker: 'https://broker.example',
  verified: true,
);

void main() {
  late FakeConcordApi api;
  late int joins;

  setUp(() {
    api = FakeConcordApi()..activeAccount = 'me';
    joins = 0;
  });

  tearDown(() async {
    await api.presenceEvents.close();
    await api.events.close();
  });

  Future<void> pumpBanner(WidgetTester tester) async {
    await tester.pumpWidget(
      MaterialApp(
        theme: AppTheme.light,
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(
          body: CallBanner(
            api: api,
            community: community,
            channel: channel,
            onJoin: () => joins++,
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();
  }

  testWidgets('names the members already in the call', (tester) async {
    api.participantsByChannel['chan'] = <CallParticipant>[_member(_alice)];
    api.profilesByPubkey[_alice] = _profile(_alice, 'Alice');

    await pumpBanner(tester);

    expect(find.byKey(const Key('call-banner')), findsOneWidget);
    expect(find.text('Alice is in a call'), findsOneWidget);
    expect(find.text('Join call'), findsOneWidget);
  });

  testWidgets('lists several members, summarizing a large call', (
    tester,
  ) async {
    api.participantsByChannel['chan'] = <CallParticipant>[
      _member(_alice),
      _member(_bob),
      _member(_carol),
      _member(_dave),
      _member(_erin),
    ];
    for (final (pubkey, name) in <(String, String)>[
      (_alice, 'Alice'),
      (_bob, 'Bob'),
      (_carol, 'Carol'),
      (_dave, 'Dave'),
      (_erin, 'Erin'),
    ]) {
      api.profilesByPubkey[pubkey] = _profile(pubkey, name);
    }

    await pumpBanner(tester);

    // Alphabetical, capped at three names plus the remainder.
    expect(
      find.text('Alice, Bob, Carol and 2 more are in a call'),
      findsOneWidget,
    );
  });

  testWidgets('tapping the banner joins the call', (tester) async {
    api.participantsByChannel['chan'] = <CallParticipant>[_member(_alice)];
    api.profilesByPubkey[_alice] = _profile(_alice, 'Alice');
    await pumpBanner(tester);

    await tester.tap(find.byKey(const Key('call-banner-join')));
    await tester.pump();

    expect(joins, 1);
  });

  testWidgets('follows live presence: joins appear and the empty call hides', (
    tester,
  ) async {
    api.participantsByChannel['chan'] = <CallParticipant>[_member(_alice)];
    api.profilesByPubkey[_alice] = _profile(_alice, 'Alice');
    api.profilesByPubkey[_bob] = _profile(_bob, 'Bob');
    await pumpBanner(tester);
    expect(find.text('Alice is in a call'), findsOneWidget);

    api.presenceEvents.add(_presence(_bob, joined: true));
    await tester.pump();
    await tester.pumpAndSettle();
    expect(find.text('Alice, Bob are in a call'), findsOneWidget);

    api.presenceEvents.add(_presence(_alice, joined: false));
    api.presenceEvents.add(_presence(_bob, joined: false));
    await tester.pump();
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('call-banner')), findsNothing);
  });

  testWidgets('ignores another channel on a shared stream', (tester) async {
    await pumpBanner(tester);
    expect(find.byKey(const Key('call-banner')), findsNothing);

    api.presenceEvents.add(
      const Presence(
        community: 'com',
        channel: 'other',
        author: _alice,
        joined: true,
        identity: 'sfu-a',
        broker: '',
        verified: true,
      ),
    );
    await tester.pump();
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('call-banner')), findsNothing);

    api.presenceEvents.add(_presence(_alice, joined: true));
    await tester.pump();
    await tester.pumpAndSettle();
    // No profile yet: the member still shows up under the short key.
    expect(find.byKey(const Key('call-banner')), findsOneWidget);
  });
}
