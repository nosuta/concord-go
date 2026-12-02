import 'package:flutter_test/flutter_test.dart';

import 'package:concord/api/concord_api.dart';
import 'package:concord/features/nostr_key.dart';

void main() {
  group('shortNpub (GUI-52)', () {
    // Vectors produced by the engine's nip19.EncodeNpub, so the local bech32
    // encoder is checked against the protocol implementation.
    test('renders the first 7 bech32 data chars of an npub', () {
      expect(
        shortNpub(
          '3bf0c63fcb93463407af97a5e5ee64fa883d107ef9e558472c4eb9aaaefa459d',
        ),
        '80cvv07',
      );
      expect(
        shortNpub(
          '79be667ef9dcbbac55a06295ce870b07029bfcdb2dce28d959f2815b16f81798',
        ),
        '0xlxvlh',
      );
    });

    test('falls back to shortHex for a malformed key', () {
      expect(shortNpub('abcd'), 'abcd');
      expect(shortNpub('bbbbbbbbbbbbbbbb'), 'bbbbbbbbbbbb…');
      expect(shortNpub(''), '');
    });
  });

  group('encodeNpub / decodeNip19Pubkey (GUI-62)', () {
    const hex =
        '3bf0c63fcb93463407af97a5e5ee64fa883d107ef9e558472c4eb9aaaefa459d';
    const npub =
        'npub180cvv07tjdrrgpa0j7j7tmnyl2yr6yr7l8j4s3evf6u64th6gkwsyjh6w6';

    test('encodes the engine-verified npub vector', () {
      expect(encodeNpub(hex), npub);
    });

    test('round-trips through decode', () {
      expect(decodeNip19Pubkey(encodeNpub(hex)), hex);
    });

    test('returns a malformed key unchanged', () {
      expect(encodeNpub('abcd'), 'abcd');
    });
  });

  group('decodeNsec', () {
    // Vectors produced by the engine's nip19.EncodeNsec, so the local bech32
    // decoder is checked against the protocol implementation.
    const nsec =
        'nsec1aked00cp8fd6c29qa2asff9lfyt3nt7p99rlzxzv75t2c3xdss8qtug6l3';
    const hex =
        'edb2d7bf013a5bac28a0eabb04a4bf491719afc12947f1184cf516ac44cd840e';

    test('decodes an engine-verified nsec vector to its 64-hex form', () {
      expect(decodeNsec(nsec), hex);
    });

    test('round-trips through encodeNsec', () {
      expect(encodeNsec(hex), nsec);
      expect(decodeNsec(encodeNsec(hex)), hex);
    });

    test('returns a malformed key unchanged', () {
      expect(encodeNsec('cafe'), 'cafe');
    });

    test('rejects garbage and non-nsec bech32 codes', () {
      expect(decodeNsec(''), isNull);
      expect(decodeNsec('cafe'), isNull);
      expect(decodeNsec('nsec1testsecret'), isNull);
      // A valid npub is a well-formed bech32 code but not a secret key.
      expect(
        decodeNsec(
          'npub180cvv07tjdrrgpa0j7j7tmnyl2yr6yr7l8j4s3evf6u64th6gkwsyjh6w6',
        ),
        isNull,
      );
    });
  });

  group('authorLabel (GUI-52)', () {
    const profile = Profile(
      pubkey: 'x',
      name: 'alice',
      displayName: 'Alice',
      about: '',
      picture: '',
      nip05: '',
    );

    test('returns the profile label and flags it as a real name', () {
      final result = authorLabel('x', profile);
      expect(result.name, 'Alice');
      expect(result.placeholder, isFalse);
    });

    test('returns the npub placeholder when there is no profile label', () {
      final result = authorLabel(
        '3bf0c63fcb93463407af97a5e5ee64fa883d107ef9e558472c4eb9aaaefa459d',
        null,
      );
      expect(result.name, '80cvv07');
      expect(result.placeholder, isTrue);
    });
  });
}
