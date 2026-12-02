/// Web implementation of the NIP-07 browser signer. It bridges the engine's
/// Go->Dart reverse calls to window.nostr, so the secret never leaves the
/// extension.
library;

import 'dart:async';
import 'dart:js_interop';
import 'dart:js_interop_unsafe';

import 'package:concord/pb/signer.godash.dart';
import 'package:concord/pb/signer.pb.dart';

/// _nostr returns window.nostr when a NIP-07 extension is installed.
JSObject? _nostr() {
  final value = globalContext.getProperty<JSAny?>('nostr'.toJS);
  return value as JSObject?;
}

bool nip07Available() => _nostr() != null;

Future<String?> nip07PublicKey() async {
  final nostr = _nostr();
  if (nostr == null) return null;
  final promise =
      nostr.callMethod<JSAny?>('getPublicKey'.toJS) as JSPromise<JSAny?>;
  final value = await promise.toDart;
  return (value as JSString?)?.toDart;
}

JSObject _json() => globalContext.getProperty<JSObject>('JSON'.toJS);

JSObject _parse(String json) =>
    _json().callMethod<JSObject>('parse'.toJS, json.toJS);

String _stringify(JSAny value) =>
    _json().callMethod<JSString>('stringify'.toJS, value).toDart;

/// _WebNip07Signer answers the engine's Nip07ReverseService.SignEvent calls.
class _WebNip07Signer extends Nip07ReverseRpc {
  @override
  Future<SignEventResponse> signEvent(SignEventRequest request) async {
    final nostr = _nostr();
    if (nostr == null) {
      throw StateError('nip07: no browser extension');
    }
    final event = _parse(request.event);
    final promise =
        nostr.callMethod<JSAny?>('signEvent'.toJS, event) as JSPromise<JSAny?>;
    final signed = await promise.toDart;
    return SignEventResponse(event: _stringify(signed as JSAny));
  }

  /// _nip44 returns window.nostr.nip44, or throws when the extension lacks it
  /// (NIP-44 is optional in NIP-07).
  JSObject _nip44(JSObject nostr) {
    final nip44 = nostr.getProperty<JSObject?>('nip44'.toJS);
    if (nip44 == null) {
      throw StateError('nip07: extension does not support NIP-44');
    }
    return nip44;
  }

  @override
  Future<Nip44EncryptResponse> nip44Encrypt(Nip44EncryptRequest request) async {
    final nostr = _nostr();
    if (nostr == null) {
      throw StateError('nip07: no browser extension');
    }
    final promise = _nip44(nostr).callMethod<JSAny?>(
      'encrypt'.toJS,
      request.recipient.toJS,
      request.plaintext.toJS,
    ) as JSPromise<JSAny?>;
    final value = await promise.toDart;
    return Nip44EncryptResponse(ciphertext: (value as JSString).toDart);
  }

  @override
  Future<Nip44DecryptResponse> nip44Decrypt(Nip44DecryptRequest request) async {
    final nostr = _nostr();
    if (nostr == null) {
      throw StateError('nip07: no browser extension');
    }
    try {
      final promise = _nip44(nostr).callMethod<JSAny?>(
        'decrypt'.toJS,
        request.sender.toJS,
        request.ciphertext.toJS,
      ) as JSPromise<JSAny?>;
      final value = await promise.toDart;
      return Nip44DecryptResponse(plaintext: (value as JSString).toDart);
    } catch (error) {
      // The generated reverse handler turns a thrown error into an empty
      // response, so log it here — otherwise the engine only sees an empty
      // plaintext and the community list vanishes without a trace.
      print('nip07: nip44.decrypt failed: $error');
      rethrow;
    }
  }
}

bool _installed = false;

/// installNip07Signer registers the reverse handler once. It must run after
/// Bridge.configure so the generated handler can reach the bridge.
void installNip07Signer() {
  if (_installed) return;
  _installed = true;
  _WebNip07Signer();
}
