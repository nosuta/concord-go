import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/data/timeline_repository.dart';

import 'fake_concord_api.dart';

Message _message(String id, int at, {String channel = 'chan'}) => Message(
  community: 'com',
  channel: channel,
  author: 'other',
  content: id,
  at: at,
  expiresAt: 0,
  id: id,
);

void main() {
  test('ensure loads the page and is served fresh afterwards', () async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[
        _message('m1', 1),
        _message('m2', 2),
      ];
    final repo = TimelineRepository(api: api);
    addTearDown(repo.dispose);

    await repo.ensure('com', 'chan');
    expect(repo.state('com', 'chan')!.messages.map((m) => m.id), ['m1', 'm2']);
    final calls = api.historyCalls;
    await repo.ensure('com', 'chan');
    expect(api.historyCalls, calls);
  });

  test('append inserts in order and dedupes', () async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[_message('m1', 1), _message('m3', 3)];
    final repo = TimelineRepository(api: api);
    addTearDown(repo.dispose);

    await repo.ensure('com', 'chan');
    repo.append('com', 'chan', _message('m2', 2));
    expect(
      repo.state('com', 'chan')!.messages.map((m) => m.id),
      ['m1', 'm2', 'm3'],
    );
    // A duplicate is ignored.
    repo.append('com', 'chan', _message('m2', 2));
    expect(repo.state('com', 'chan')!.messages.length, 3);
  });

  test('loadOlder prepends the previous page', () async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[
        for (var i = 0; i < 60; i++) _message('m$i', i),
      ];
    final repo = TimelineRepository(api: api);
    addTearDown(repo.dispose);

    await repo.ensure('com', 'chan');
    expect(repo.state('com', 'chan')!.messages.length, TimelineRepository.pageSize);
    expect(repo.state('com', 'chan')!.hasMore, isTrue);
    await repo.loadOlder('com', 'chan');
    expect(repo.state('com', 'chan')!.messages.length, 60);
    expect(repo.state('com', 'chan')!.messages.first.id, 'm0');
  });

  test('refreshReactions stores the tallies', () async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[_message('m1', 1)]
      ..reactionsByTarget['m1'] = <Reaction>[
        const Reaction(
          key: '👍',
          url: '',
          count: 2,
          mine: false,
          reactors: <String>[],
        ),
      ];
    final repo = TimelineRepository(api: api);
    addTearDown(repo.dispose);

    await repo.ensure('com', 'chan');
    await repo.refreshReactions('com', 'chan');
    expect(repo.state('com', 'chan')!.reactions['m1']!.single.key, '👍');
  });

  test('ensure populates thread rows and reactions from the composite open', () async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[_message('m1', 1)]
      ..reactionsByTarget['m1'] = <Reaction>[
        const Reaction(
          key: '👍',
          url: '',
          count: 2,
          mine: false,
          reactors: <String>[],
        ),
      ]
      ..threadRepliesByRoot['m1'] = <ThreadReply>[
        const ThreadReply(
          community: 'com',
          channel: 'chan',
          author: 'other',
          content: 'a reply',
          at: 2,
          expiresAt: 0,
          id: 'r1',
          root: 'm1',
          parent: 'm1',
          rootAuthor: 'other',
          parentAuthor: 'other',
        ),
      ];
    final repo = TimelineRepository(api: api);
    addTearDown(repo.dispose);

    await repo.ensure('com', 'chan');
    final data = repo.state('com', 'chan')!;
    expect(data.threadCounts['m1'], 1);
    expect(data.reactions['m1']!.single.key, '👍');
  });

  test('clear drops every key', () async {
    final api = FakeConcordApi()
      ..activeAccount = 'me'
      ..historyByChannel['chan'] = <Message>[_message('m1', 1)];
    final repo = TimelineRepository(api: api);
    addTearDown(repo.dispose);

    await repo.ensure('com', 'chan');
    repo.clear();
    expect(repo.state('com', 'chan'), isNull);
  });
}
