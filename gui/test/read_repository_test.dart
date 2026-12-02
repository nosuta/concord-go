import 'dart:async';

import 'package:flutter_test/flutter_test.dart';

import 'package:concord/data/read_repository.dart';

void main() {
  test('ensure loads once and serves the value while fresh', () async {
    var loads = 0;
    final repo = ReadRepository<String, int>(
      load: (key) async {
        loads++;
        return key.length;
      },
      freshFor: const Duration(minutes: 1),
    );
    addTearDown(repo.dispose);

    expect(await repo.ensure('ab'), 2);
    expect(await repo.ensure('ab'), 2);
    expect(loads, 1);
    expect(repo.peek('ab'), 2);
    expect(repo.isFresh('ab'), isTrue);
  });

  test('refresh always reloads and coalesces concurrent calls', () async {
    var loads = 0;
    final gate = Completer<int>();
    final repo = ReadRepository<String, int>(
      load: (key) {
        loads++;
        return gate.future;
      },
      freshFor: const Duration(minutes: 1),
    );
    addTearDown(repo.dispose);

    final a = repo.refresh('k');
    final b = repo.ensure('k');
    expect(loads, 1);
    gate.complete(7);
    expect(await a, 7);
    expect(await b, 7);
    expect(loads, 1);

    await repo.refresh('k');
    expect(loads, 2);
  });

  test('an empty value is served but never treated as fresh', () async {
    var loads = 0;
    final repo = ReadRepository<String, List<int>>(
      load: (key) async {
        loads++;
        return const <int>[];
      },
      freshFor: const Duration(minutes: 1),
      isEmpty: (value) => value.isEmpty,
    );
    addTearDown(repo.dispose);

    expect(await repo.ensure('k'), isEmpty);
    expect(repo.peek('k'), isEmpty);
    expect(repo.isFresh('k'), isFalse);
    // ensure refetches because the value is empty.
    await repo.ensure('k');
    expect(loads, 2);
  });

  test('put applies a live value and notifies listeners', () async {
    final repo = ReadRepository<String, int>(load: (key) async => 0);
    addTearDown(repo.dispose);
    var notifications = 0;
    repo.addListener(() => notifications++);

    repo.put('k', 42);
    expect(repo.peek('k'), 42);
    expect(repo.entry('k')!.status, ReadStatus.ready);
    expect(notifications, 1);
  });

  test('a failed load keeps the last value and records the error', () async {
    var fail = false;
    final repo = ReadRepository<String, int>(
      load: (key) async {
        if (fail) throw StateError('boom');
        return 5;
      },
      freshFor: const Duration(minutes: 1),
    );
    addTearDown(repo.dispose);

    await repo.ensure('k');
    fail = true;
    await expectLater(
      repo.refresh('k'),
      throwsA(isA<StateError>()),
    );
    expect(repo.entry('k')!.status, ReadStatus.error);
    expect(repo.peek('k'), 5);
  });

  test('evicts the least-recently-used key beyond maxEntries', () async {
    final repo = ReadRepository<int, int>(
      load: (key) async => key,
      maxEntries: 2,
    );
    addTearDown(repo.dispose);

    await repo.ensure(1);
    await repo.ensure(2);
    // Touch 1 so 2 becomes the least-recently-used.
    expect(repo.peek(1), 1);
    await repo.ensure(3);
    expect(repo.entry(2), isNull);
    expect(repo.entry(1), isNotNull);
    expect(repo.entry(3), isNotNull);
  });

  test('clear drops every key', () async {
    final repo = ReadRepository<String, int>(load: (key) async => 1);
    addTearDown(repo.dispose);
    await repo.ensure('k');
    repo.clear();
    expect(repo.peek('k'), isNull);
  });
}
