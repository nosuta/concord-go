import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/data/discover_repository.dart';

import 'fake_concord_api.dart';

const String _inviter =
    'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa';

DiscoveredCommunity _community({
  required String signer,
  required String name,
  int at = 0,
  bool removed = false,
}) => DiscoveredCommunity(
  link: 'https://app.example/invite/$signer#frag',
  linkSigner: signer,
  inviter: _inviter,
  eventId: 'event-$signer',
  createdAt: at,
  resolved: !removed,
  error: '',
  removed: removed,
  community: 'community-$signer',
  name: name,
  description: '',
  icon: null,
  banner: null,
  relays: const <String>['wss://relay.example'],
  owner: _inviter,
  channelCount: 1,
  expiresAt: 0,
);

void main() {
  test('ensure loads the first page and loadMore appends the next', () async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..discoverCommunities = <DiscoveredCommunity>[
        _community(signer: 'a', name: 'Alpha', at: 10),
      ]
      ..discoverNextCursor = 5
      ..discoverMore = <DiscoveredCommunity>[
        _community(signer: 'b', name: 'Beta', at: 1),
      ];

    final repo = DiscoverRepository(api: api);
    repo.ensure();
    await pumpEventQueue();
    expect(repo.communities.map((c) => c.name), <String>['Alpha']);
    expect(repo.hasMore, isTrue);

    repo.loadMore();
    await pumpEventQueue();
    expect(repo.communities.map((c) => c.name), <String>['Alpha', 'Beta']);
    expect(repo.hasMore, isFalse);
    repo.dispose();
  });

  test('listings are ordered newest first regardless of arrival', () async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..discoverCommunities = <DiscoveredCommunity>[
        _community(signer: 'old', name: 'Old', at: 1),
        _community(signer: 'new', name: 'New', at: 9),
      ];

    final repo = DiscoverRepository(api: api);
    repo.ensure();
    await pumpEventQueue();
    expect(repo.communities.map((c) => c.name), <String>['New', 'Old']);
    repo.dispose();
  });

  test('search filters by name and reports no matches', () async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..discoverCommunities = <DiscoveredCommunity>[
        _community(signer: 'a', name: 'Alpha', at: 2),
        _community(signer: 'b', name: 'Beta', at: 1),
      ];

    final repo = DiscoverRepository(api: api);
    repo.ensure();
    await pumpEventQueue();

    repo.setQuery('beta');
    expect(repo.visible.map((c) => c.name), <String>['Beta']);
    repo.setQuery('zzz');
    expect(repo.visible, isEmpty);
    repo.setQuery('');
    expect(repo.visible.length, 2);
    repo.dispose();
  });

  test('a removed listing is dropped from the canonical set', () async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..discoverCommunities = <DiscoveredCommunity>[
        _community(signer: 'a', name: 'Alpha', at: 2),
        _community(signer: 'b', name: 'Beta', at: 1, removed: true),
      ];

    final repo = DiscoverRepository(api: api);
    repo.ensure();
    await pumpEventQueue();
    expect(repo.communities.map((c) => c.name), <String>['Alpha']);
    repo.dispose();
  });
}
