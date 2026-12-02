import 'package:concord/api/concord_api.dart';

/// authorLabel resolves an author's display name and whether it is a
/// placeholder: the profile label when there is one, otherwise the npub
/// placeholder from [shortNpub] (GUI-52). Callers de-emphasize placeholders
/// (normal weight) and emphasize real names (bold).
({String name, bool placeholder}) authorLabel(String pubkey, Profile? profile) {
  final label = profile?.label ?? '';
  if (label.isNotEmpty) return (name: label, placeholder: false);
  return (name: shortNpub(pubkey), placeholder: true);
}

/// shortNpub renders a placeholder name from a pubkey: the first 7 characters
/// of its NIP-19 bech32 data part, i.e. the npub with the "npub1" prefix
/// stripped (GUI-52). It replaces the old `shortHex` name fallback.
///
/// Encoding the npub data part is a pure, synchronous function of a public key,
/// so it runs here instead of costing one `AccountService.EncodeNpub` round trip
/// per author. A malformed key (not 64 hex chars) falls back to [shortHex], so
/// test and truncated keys still render a stable label.
String shortNpub(String pubkey) {
  if (!_isHex64(pubkey)) return shortHex(pubkey);
  final data = _bech32Data(pubkey);
  if (data.length < 7) return shortHex(pubkey);
  return data.substring(0, 7);
}

/// encodeNpub renders a 64-hex public key as a full NIP-19 `npub1...` bech32
/// string, with its checksum. It is the inverse of [decodeNip19Pubkey] and lets
/// the composer embed a `nostr:npub1...` mention without an engine round trip.
/// A malformed key is returned unchanged so callers never build a broken code.
String encodeNpub(String pubkey) => _encodeBech32('npub', pubkey);

/// encodeNsec renders a 64-hex secret key as a NIP-19 `nsec` bech32 string with
/// its checksum. It is the inverse of [decodeNsec] and exists so callers that
/// hold a raw hex key can feed the login form (which only accepts an nsec or a
/// bunker:// URI) without a round trip. A malformed key is returned unchanged so
/// callers never build a broken code.
String encodeNsec(String secretHex) => _encodeBech32('nsec', secretHex);

/// _encodeBech32 renders a 64-hex key as a NIP-19 bech32 code for [hrp]
/// (`npub` or `nsec`), returning it unchanged when it is not 64 hex chars.
String _encodeBech32(String hrp, String hexKey) {
  if (!_isHex64(hexKey)) return hexKey;
  final data = _convertBits(_hexToBytes(hexKey), 8, 5, true);
  final values = <int>[...data, 0, 0, 0, 0, 0, 0];
  final checksum = _polymod(<int>[..._hrpExpand(hrp), ...values]) ^ 1;
  final buffer = StringBuffer('${hrp}1');
  for (final value in data) {
    buffer.write(_charset[value]);
  }
  for (var i = 0; i < 6; i++) {
    buffer.write(_charset[(checksum >> (5 * (5 - i))) & 31]);
  }
  return buffer.toString();
}

/// decodeNip19Pubkey decodes a NIP-19 `npub` or `nprofile` bech32 code into a
/// 32-byte hex public key, or returns null when the code is malformed (bad
/// checksum, wrong length, or not a profile code). It is the inverse of
/// [shortNpub]'s encoding and lets the GUI resolve a `nostr:` mention (NIP-27)
/// without an engine round trip.
String? decodeNip19Pubkey(String code) {
  final decoded = _bech32Decode(code.trim().toLowerCase());
  if (decoded == null) return null;
  final (hrp, data) = decoded;
  if (hrp != 'npub' && hrp != 'nprofile') return null;
  final List<int> bytes;
  try {
    bytes = _convertBits(data, 5, 8, false);
  } catch (_) {
    return null;
  }
  if (hrp == 'npub') {
    return bytes.length == 32 ? _bytesToHex(bytes) : null;
  }
  // nprofile is a TLV list; type 0 is the 32-byte public key.
  var i = 0;
  while (i + 2 <= bytes.length) {
    final type = bytes[i];
    final length = bytes[i + 1];
    if (i + 2 + length > bytes.length) return null;
    if (type == 0 && length == 32) {
      return _bytesToHex(bytes.sublist(i + 2, i + 2 + 32));
    }
    i += 2 + length;
  }
  return null;
}

/// decodeNsec decodes a NIP-19 `nsec` bech32 secret key into its 64-hex form,
/// or returns null when the code is malformed (bad checksum, wrong length, or
/// not a secret code). It is the inverse of the engine's `nip19.EncodeNsec` and
/// lets the login form reject anything that is not a real nsec before it
/// reaches the engine, instead of silently accepting garbage.
String? decodeNsec(String code) {
  final decoded = _bech32Decode(code.trim().toLowerCase());
  if (decoded == null) return null;
  final (hrp, data) = decoded;
  if (hrp != 'nsec') return null;
  final List<int> bytes;
  try {
    bytes = _convertBits(data, 5, 8, false);
  } catch (_) {
    return null;
  }
  return bytes.length == 32 ? _bytesToHex(bytes) : null;
}

/// _bech32Decode splits a bech32 string into its human-readable part and its
/// 5-bit data values (checksum stripped), verifying the BIP-173 checksum. It
/// returns null for anything malformed. NIP-19 uses plain bech32, not bech32m.
(String, List<int>)? _bech32Decode(String value) {
  final separator = value.lastIndexOf('1');
  if (separator < 1 || separator + 7 > value.length) return null;
  final hrp = value.substring(0, separator);
  final data = <int>[];
  for (final unit in value.substring(separator + 1).codeUnits) {
    final index = _charset.indexOf(String.fromCharCode(unit));
    if (index < 0) return null;
    data.add(index);
  }
  if (_polymod(<int>[..._hrpExpand(hrp), ...data]) != 1) return null;
  return (hrp, data.sublist(0, data.length - 6));
}

/// _polymod is the BIP-173 bech32 checksum function.
int _polymod(List<int> values) {
  const generators = <int>[
    0x3b6a57b2,
    0x26508e6d,
    0x1ea119fa,
    0x3d4233dd,
    0x2a1462b3,
  ];
  var checksum = 1;
  for (final value in values) {
    final top = checksum >> 25;
    checksum = ((checksum & 0x1ffffff) << 5) ^ value;
    for (var i = 0; i < 5; i++) {
      if (((top >> i) & 1) == 1) checksum ^= generators[i];
    }
  }
  return checksum;
}

/// _hrpExpand expands the human-readable part for checksum verification.
List<int> _hrpExpand(String hrp) {
  final out = <int>[];
  for (final unit in hrp.codeUnits) {
    out.add(unit >> 5);
  }
  out.add(0);
  for (final unit in hrp.codeUnits) {
    out.add(unit & 31);
  }
  return out;
}

String _bytesToHex(List<int> bytes) {
  final buffer = StringBuffer();
  for (final byte in bytes) {
    buffer.write(byte.toRadixString(16).padLeft(2, '0'));
  }
  return buffer.toString();
}

/// _bech32Data returns the npub's bech32 data symbols (the characters after
/// "npub1"), which depend only on the key and not on the checksum.
String _bech32Data(String hexKey) {
  final data = _convertBits(_hexToBytes(hexKey), 8, 5, true);
  final buffer = StringBuffer();
  for (final value in data) {
    buffer.write(_charset[value]);
  }
  return buffer.toString();
}

bool _isHex64(String value) =>
    value.length == 64 && RegExp(r'^[0-9a-fA-F]+$').hasMatch(value);

List<int> _hexToBytes(String hex) {
  final out = <int>[];
  for (var i = 0; i < hex.length; i += 2) {
    out.add(int.parse(hex.substring(i, i + 2), radix: 16));
  }
  return out;
}

/// The bech32 charset (BIP-173), matching the NIP-19 encoding the engine uses
/// (`nip19.EncodeNpub`). Kept local so the GUI does not depend on the engine for
/// a display-only string.
const String _charset = 'qpzry9x8gf2tvdw0s3jn54khce6mua7l';

/// _convertBits regroups a byte list into 5-bit bech32 symbols, padding the
/// final group when [pad] is set.
List<int> _convertBits(List<int> data, int fromBits, int toBits, bool pad) {
  var acc = 0;
  var bits = 0;
  final out = <int>[];
  final maxValue = (1 << toBits) - 1;
  final maxAcc = (1 << (fromBits + toBits - 1)) - 1;
  for (final value in data) {
    if (value < 0 || (value >> fromBits) != 0) {
      throw ArgumentError('invalid bech32 data value: $value');
    }
    acc = ((acc << fromBits) | value) & maxAcc;
    bits += fromBits;
    while (bits >= toBits) {
      bits -= toBits;
      out.add((acc >> bits) & maxValue);
    }
  }
  if (pad) {
    if (bits > 0) {
      out.add((acc << (toBits - bits)) & maxValue);
    }
  } else if (bits >= fromBits || ((acc << (toBits - bits)) & maxValue) != 0) {
    throw ArgumentError('invalid bech32 padding');
  }
  return out;
}
