import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/data/concord_data.dart';

import 'fake_concord_api.dart';

const Community _community = Community(
  id: 'com',
  account: 'a',
  name: 'A',
  description: '',
  relays: <String>[],
  messageExpiration: 0,
  owner: 'a',
);

void main() {
  setUp(ConcordData.clear);

  test('of swaps to a fresh container when the active account changes', () {
    final api = FakeConcordApi()..activeAccount = 'a';
    final first = ConcordData.of(api);
    first.communities.setCommunities(const <Community>[_community]);
    expect(ConcordData.of(api).communities.communities, hasLength(1));

    // Switching accounts (a NIP-07 login) must not leak the previous account's
    // repositories into the new one.
    api.activeAccount = 'b';
    final second = ConcordData.of(api);
    expect(identical(first, second), isFalse);
    expect(second.account, 'b');
    expect(second.communities.communities, isEmpty);
  });
}
