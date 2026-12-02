import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/pb/message.pb.dart' as msgpb;

void main() {
  group('shortHex', () {
    test('truncates long values with an ellipsis', () {
      expect(shortHex('0123456789abcdef'), '0123456789ab…');
    });

    test('keeps short values intact', () {
      expect(shortHex('abcd'), 'abcd');
    });
  });

  group('MediaAttachment', () {
    test('parses a NIP-92 imeta attachment from the wire', () {
      final message = Message.fromProto(
        msgpb.ChatMessage(
          media: <msgpb.Media>[
            msgpb.Media(
              url: 'https://blossom.ditto.pub/c48b.jpeg',
              mime: 'image/jpeg',
              key: 'c412',
              nonce: '597f',
              hash: '4d42',
              fallbacks: <String>['https://blossom.primal.net/c48b'],
            ),
          ],
        ),
      );

      expect(message.media, hasLength(1));
      final media = message.media.single;
      expect(media.url, 'https://blossom.ditto.pub/c48b.jpeg');
      expect(media.mime, 'image/jpeg');
      expect(media.encrypted, isTrue);
      expect(media.fallbacks, hasLength(1));
      expect(media.ref.key, 'c412');
      expect(media.ref.nonce, '597f');
      expect(media.ref.hash, '4d42');
    });

    test('a plaintext attachment is not marked encrypted', () {
      const media = MediaAttachment(url: 'https://blossom.example/plain.png');
      expect(media.encrypted, isFalse);
      expect(media.isEmpty, isFalse);
    });
  });

  group('Message', () {
    test('key prefers the rumor id', () {
      const message = Message(
        community: 'c',
        channel: 'h',
        author: 'a',
        content: 'hi',
        at: 10,
        expiresAt: 0,
        id: 'deadbeef',
      );
      expect(message.key, 'deadbeef');
    });

    test('key falls back to author/time/content for a just-sent message', () {
      const message = Message(
        community: 'c',
        channel: 'h',
        author: 'a',
        content: 'hi',
        at: 10,
        expiresAt: 0,
        id: '',
      );
      expect(message.key, 'a:10:hi');
    });

    test('time converts unix milliseconds', () {
      const message = Message(
        community: 'c',
        channel: 'h',
        author: 'a',
        content: 'hi',
        at: 1700000000000,
        expiresAt: 0,
        id: '',
      );
      expect(message.time.millisecondsSinceEpoch, 1700000000000);
    });
  });

  group('Channel', () {
    test('displayName prefers the name and falls back to short id', () {
      const named = Channel(id: 'x', name: 'general', private: false, epoch: 0);
      expect(named.displayName, 'general');
      const unnamed = Channel(
        id: '0123456789abcdef',
        name: '',
        private: true,
        epoch: 0,
      );
      expect(unnamed.displayName, '0123456789ab…');
    });
  });

  group('Community', () {
    test('displayName prefers the name and falls back to short id', () {
      const named = Community(
        id: 'x',
        account: 'a',
        name: 'Concord',
        description: '',
        relays: <String>[],
        messageExpiration: 0,
        owner: 'o',
      );
      expect(named.displayName, 'Concord');

      const unnamed = Community(
        id: '0123456789abcdef',
        account: 'a',
        name: '',
        description: '',
        relays: <String>[],
        messageExpiration: 0,
        owner: 'o',
      );
      expect(unnamed.displayName, '0123456789ab…');
    });
  });

  group('Profile', () {
    test('label prefers the display name, then the name', () {
      const both = Profile(
        pubkey: 'p',
        name: 'alice',
        displayName: 'Alice',
        about: '',
        picture: '',
        nip05: '',
      );
      expect(both.label, 'Alice');

      const named = Profile(
        pubkey: 'p',
        name: 'alice',
        displayName: '',
        about: '',
        picture: '',
        nip05: '',
      );
      expect(named.label, 'alice');

      const empty = Profile(
        pubkey: 'p',
        name: '',
        displayName: '',
        about: '',
        picture: '',
        nip05: '',
      );
      expect(empty.label, '');
    });
  });

  group('SyncStatus', () {
    test('isRunning reflects the per-community map', () {
      const status = SyncStatus(
        droppedEvents: 3,
        running: <String, bool>{'c1': true, 'c2': false},
      );
      expect(status.droppedEvents, 3);
      expect(status.isRunning('c1'), isTrue);
      expect(status.isRunning('c2'), isFalse);
      expect(status.isRunning('missing'), isFalse);
    });

    test('online reflects connected relays', () {
      const offline = SyncStatus(
        droppedEvents: 0,
        running: <String, bool>{},
        relays: <RelayState>[RelayState(url: 'wss://a', connected: false)],
      );
      expect(offline.online, isFalse);
      expect(offline.connectedRelays, 0);

      const online = SyncStatus(
        droppedEvents: 0,
        running: <String, bool>{},
        relays: <RelayState>[
          RelayState(url: 'wss://a', connected: true),
          RelayState(url: 'wss://b', connected: false),
        ],
      );
      expect(online.online, isTrue);
      expect(online.connectedRelays, 1);
    });

    test('online is false with no relays configured', () {
      const empty = SyncStatus(droppedEvents: 0, running: <String, bool>{});
      expect(empty.online, isFalse);
    });
  });
}
