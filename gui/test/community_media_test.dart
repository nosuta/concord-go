import 'dart:typed_data';

import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hexpattern/hexpattern.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/community_media.dart';
import 'package:concord/pb/community.pb.dart';

/// _MediaApi returns a scripted sequence of results, one per call, so a test
/// can make the first fetch fail and a later one succeed.
class _MediaApi extends ConcordApi {
  _MediaApi(this._results);

  final List<Uint8List?> _results;
  int calls = 0;

  @override
  Future<Uint8List?> getMedia(MediaRef pointer) async {
    final result = _results[calls.clamp(0, _results.length - 1)];
    calls++;
    return result;
  }
}

void main() {
  test('Community.fromProto maps CORD-02 media pointers', () {
    final info =
        CommunityInfo(
            id: 'com',
            account: 'me',
            name: 'Test',
            description: '',
            owner: 'me',
          )
          ..icon = MediaPointer(
            url: 'https://blob.example/icon',
            key: 'aa',
            nonce: 'bb',
            hash: 'cc',
          );

    final community = Community.fromProto(info);
    expect(community.icon?.url, 'https://blob.example/icon');
    expect(community.icon?.encrypted, isTrue);
    expect(community.banner, isNull);
  });

  test(
    'a failed fetch is retried after the cooldown, a success is cached',
    () async {
      final png = Uint8List.fromList(<int>[1, 2, 3]);
      final api = _MediaApi(<Uint8List?>[null, png]);
      CommunityMediaCache.api = api;
      CommunityMediaCache.clear();
      addTearDown(CommunityMediaCache.clear);
      const pointer = MediaRef(
        url: 'https://blob.example/x',
        key: 'k',
        nonce: 'n',
      );

      // The first fetch misses and is not cached as a permanent result.
      expect(await CommunityMediaCache.load(pointer), isNull);
      expect(api.calls, 1);

      // Within the cooldown a rebuild resolves cheaply without refetching.
      expect(await CommunityMediaCache.load(pointer), isNull);
      expect(api.calls, 1);

      // After the cooldown it retries and now succeeds.
      CommunityMediaCache.clearFailures();
      expect(await CommunityMediaCache.load(pointer), png);
      expect(api.calls, 2);

      // Successful bytes are cached: no further fetch.
      expect(await CommunityMediaCache.load(pointer), png);
      expect(api.calls, 2);
    },
  );

  test(
    'a changed media hash refetches, so an icon/banner update lands',
    () async {
      final first = Uint8List.fromList(<int>[1]);
      final second = Uint8List.fromList(<int>[2]);
      final api = _MediaApi(<Uint8List?>[first, second]);
      CommunityMediaCache.api = api;
      CommunityMediaCache.clear();
      addTearDown(CommunityMediaCache.clear);
      const oldPointer = MediaRef(
        url: 'https://blob.example/icon',
        key: 'k',
        nonce: 'n',
        hash: 'cc',
      );
      const newPointer = MediaRef(
        url: 'https://blob.example/icon',
        key: 'k',
        nonce: 'n',
        hash: 'dd',
      );

      expect(await CommunityMediaCache.load(oldPointer), first);
      // The unchanged pointer is served from cache.
      expect(await CommunityMediaCache.load(oldPointer), first);
      expect(api.calls, 1);

      // The same URL with a new content hash is a distinct cache key, so the
      // updated media is fetched instead of the stale bytes.
      expect(await CommunityMediaCache.load(newPointer), second);
      expect(api.calls, 2);
    },
  );

  testWidgets('a community with no banner reserves no space (GUI-48)', (
    tester,
  ) async {
    const community = Community(
      id: 'com',
      account: 'me',
      name: 'Test',
      description: '',
      relays: <String>[],
      messageExpiration: 0,
      owner: 'me',
    );

    await tester.pumpWidget(
      const MaterialApp(
        home: Scaffold(
          body: Column(children: [CommunityBanner(community: community)]),
        ),
      ),
    );
    await tester.pump();

    expect(find.byType(Image), findsNothing);
    expect(tester.getSize(find.byType(CommunityBanner)).height, 0);
  });

  testWidgets('a banner that fails to load also reserves no space (GUI-48)', (
    tester,
  ) async {
    CommunityMediaCache.api = _MediaApi(<Uint8List?>[null]);
    CommunityMediaCache.clear();
    addTearDown(CommunityMediaCache.clear);
    const community = Community(
      id: 'com',
      account: 'me',
      name: 'Test',
      description: '',
      relays: <String>[],
      messageExpiration: 0,
      owner: 'me',
      banner: MediaRef(
        url: 'https://blob.example/banner',
        key: 'k',
        nonce: 'n',
      ),
    );

    await tester.pumpWidget(
      const MaterialApp(
        home: Scaffold(
          body: Column(children: [CommunityBanner(community: community)]),
        ),
      ),
    );
    await tester.pumpAndSettle();

    expect(find.byType(Image), findsNothing);
    expect(tester.getSize(find.byType(CommunityBanner)).height, 0);
  });

  testWidgets(
    'a community without an icon shows the key-shape placeholder (GUI-52)',
    (tester) async {
      CommunityMediaCache.api = null;
      CommunityMediaCache.clear();
      addTearDown(CommunityMediaCache.clear);
      const community = Community(
        id: '3bf0c63fcb93463407af97a5e5ee64fa883d107ef9e558472c4eb9aaaefa459d',
        account: 'me',
        name: 'Test',
        description: '',
        relays: <String>[],
        messageExpiration: 0,
        owner: 'me',
      );

      await tester.pumpWidget(
        const MaterialApp(
          home: Scaffold(body: CommunityIcon(community: community, size: 48)),
        ),
      );
      await tester.pump();

      expect(find.byType(HexPattern), findsOneWidget);
      expect(find.byType(Image), findsNothing);
    },
  );
}
