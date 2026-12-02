import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/data/concord_data.dart';
import 'package:concord/features/discover_screen.dart';
import 'package:concord/l10n/app_localizations.dart';

import 'fake_concord_api.dart';

const String _inviter =
    'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa';
const String _communityId =
    'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb';

DiscoveredCommunity _community({
  String name = 'Vector Community',
  String description = 'A private place to talk.',
  String inviter = _inviter,
  String linkSigner = 'signer',
  String communityId = _communityId,
  List<String> relays = const <String>['wss://relay.ditto.pub'],
}) => DiscoveredCommunity(
  link: 'https://app.example/invite/naddr1xyz#frag',
  linkSigner: linkSigner,
  inviter: inviter,
  eventId: 'event',
  createdAt: 0,
  resolved: true,
  error: '',
  removed: false,
  community: communityId,
  name: name,
  description: description,
  icon: null,
  banner: null,
  relays: relays,
  owner: inviter,
  channelCount: 2,
  expiresAt: 0,
);

Widget _app(
  ConcordApi api, {
  ValueChanged<DiscoveredCommunity>? onJoin,
  ValueChanged<String>? onOpen,
}) => MaterialApp(
  localizationsDelegates: AppLocalizations.localizationsDelegates,
  supportedLocales: AppLocalizations.supportedLocales,
  home: Scaffold(
    body: DiscoverScreen(
      api: api,
      section: DiscoverSection.communities,
      onJoin: (community) async => onJoin?.call(community),
      onOpen: (id) => onOpen?.call(id),
    ),
  ),
);

void main() {
  setUp(ConcordData.clear);

  testWidgets('renders a community card from the streamed listing', (
    tester,
  ) async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..discoverCommunities = <DiscoveredCommunity>[_community()];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    expect(api.listDiscoverCalls, 1);
    expect(find.text('Vector Community'), findsOneWidget);
    expect(find.text('A private place to talk.'), findsOneWidget);
    expect(find.text('relay.ditto.pub'), findsOneWidget);
    expect(find.textContaining('Invited by'), findsOneWidget);
    expect(find.text('2 channels'), findsOneWidget);
    expect(find.text('Join'), findsOneWidget);
    // No banner pointer means no banner area at all.
    expect(find.byType(AspectRatio), findsNothing);
  });

  testWidgets('search filters the loaded directory', (tester) async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..discoverCommunities = <DiscoveredCommunity>[
        _community(name: 'Vector Community'),
        _community(
          name: 'Nostr Talk',
          linkSigner: 'signer2',
          communityId:
              'cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc',
        ),
      ];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();
    expect(find.text('Vector Community'), findsOneWidget);
    expect(find.text('Nostr Talk'), findsOneWidget);

    await tester.enterText(find.byKey(const Key('discover-search')), 'nostr');
    await tester.pumpAndSettle();
    expect(find.text('Nostr Talk'), findsOneWidget);
    expect(find.text('Vector Community'), findsNothing);

    await tester.enterText(find.byKey(const Key('discover-search')), 'zzz');
    await tester.pumpAndSettle();
    expect(find.textContaining('No communities match'), findsOneWidget);
  });

  testWidgets('inviter uses the resolved profile name', (tester) async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..discoverCommunities = <DiscoveredCommunity>[_community()]
      ..profilesByPubkey[_inviter] = const Profile(
        pubkey: _inviter,
        name: 'alice',
        displayName: 'Alice',
        about: '',
        picture: '',
        nip05: '',
      );

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();
    // The inviter profiles are batched behind a short debounce.
    await tester.pump(const Duration(milliseconds: 300));
    await tester.pumpAndSettle();

    expect(find.text('Invited by Alice'), findsOneWidget);
  });

  testWidgets('Join confirms then reports the listing', (tester) async {
    DiscoveredCommunity? joined;
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..discoverCommunities = <DiscoveredCommunity>[_community()];

    await tester.pumpWidget(
      _app(api, onJoin: (community) => joined = community),
    );
    await tester.pumpAndSettle();

    await tester.tap(find.text('Join'));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('discover-join-confirm')), findsOneWidget);
    await tester.tap(find.byKey(const Key('discover-join-confirm')));
    await tester.pumpAndSettle();

    expect(joined, isNotNull);
    expect(joined!.name, 'Vector Community');
  });

  testWidgets('an already-joined community offers Open', (tester) async {
    String? opened;
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..discoverCommunities = <DiscoveredCommunity>[_community()]
      ..communities = const <Community>[
        Community(
          id: _communityId,
          account: 'me',
          name: 'Vector Community',
          description: '',
          relays: <String>[],
          messageExpiration: 0,
          owner: 'me',
        ),
      ];

    await tester.pumpWidget(_app(api, onOpen: (id) => opened = id));
    await tester.pumpAndSettle();

    expect(find.text('Join'), findsNothing);
    await tester.tap(find.byKey(const Key('discover-open-signer')));
    await tester.pumpAndSettle();
    expect(opened, _communityId);
  });

  testWidgets('empty directory shows the empty state', (tester) async {
    final api = FakeConcordApi()..activeAccount = 'me';

    await tester.pumpWidget(_app(api));
    // An empty stream is auto-retried (the engine may not be ready right after
    // login); let the retry budget expire before the empty state settles.
    for (var i = 0; i <= 6; i++) {
      await tester.pump(const Duration(milliseconds: 1600));
    }
    await tester.pumpAndSettle();

    expect(find.textContaining('No public communities'), findsOneWidget);
  });
}
