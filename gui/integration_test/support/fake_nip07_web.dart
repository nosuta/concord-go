// Test-only fake NIP-07 signer.
//
// Installs a `window.nostr` backed by the CONCORD_SECRET so the NIP-07 code
// path (external account, Go->Dart reverse calls, per-wrap NIP-44) runs in the
// headless integration tests without a browser extension. The crypto runs in
// the Go worker through the gated DevSigner RPCs, so the fake is byte-compatible
// with a real extension. Never shipped to the app.
import 'dart:async';
import 'dart:js_interop';
import 'dart:js_interop_unsafe';

import 'package:concord/pb/app.godash.dart';
import 'package:concord/pb/app.pb.dart';

/// installFakeNip07 installs the fake `window.nostr` for [secret] (64-char hex).
Future<void> installFakeNip07(String secret) async {
  // Constructed lazily: installFakeNip07 runs before the app configures the
  // bridge, so the client (and its Transport) must not be built yet.
  late final AppRpcClient app = AppRpcClient();
  // The bridge is not necessarily ready when the fake is installed, so the
  // DevSigner gate is enabled lazily on the first call (by then the app has
  // initialized the worker).
  var enabled = false;
  Future<void> ensureEnabled() async {
    if (enabled) return;
    await app.enableDevSigner(EnableDevSignerRequest());
    enabled = true;
  }

  Future<JSString> getPublicKey() async {
    await ensureEnabled();
    final resp = await app.devGetPublicKey(DevGetPublicKeyRequest(secret: secret));
    return resp.pubkey.toJS;
  }

  Future<JSObject> signEvent(JSObject event) async {
    await ensureEnabled();
    final resp = await app.devSignEvent(
      DevSignEventRequest(secret: secret, event: _stringify(event)),
    );
    return _parse(resp.event);
  }

  Future<JSString> encrypt(JSString recipient, JSString plaintext) async {
    await ensureEnabled();
    final resp = await app.devNip44Encrypt(
      DevNip44EncryptRequest(
        secret: secret,
        recipient: recipient.toDart,
        plaintext: plaintext.toDart,
      ),
    );
    return resp.ciphertext.toJS;
  }

  Future<JSString> decrypt(JSString sender, JSString ciphertext) async {
    await ensureEnabled();
    final resp = await app.devNip44Decrypt(
      DevNip44DecryptRequest(
        secret: secret,
        sender: sender.toDart,
        ciphertext: ciphertext.toDart,
      ),
    );
    return resp.plaintext.toJS;
  }

  final nip44 = JSObject()
    ..setProperty(
      'encrypt'.toJS,
      ((JSString recipient, JSString plaintext) =>
          encrypt(recipient, plaintext).toJS).toJS,
    )
    ..setProperty(
      'decrypt'.toJS,
      ((JSString sender, JSString ciphertext) =>
          decrypt(sender, ciphertext).toJS).toJS,
    );

  final nostr = JSObject()
    ..setProperty('getPublicKey'.toJS, (() => getPublicKey().toJS).toJS)
    ..setProperty(
      'signEvent'.toJS,
      ((JSObject event) => signEvent(event).toJS).toJS,
    )
    ..setProperty('nip44'.toJS, nip44);

  globalContext.setProperty('nostr'.toJS, nostr);
}

JSObject _json() => globalContext.getProperty<JSObject>('JSON'.toJS);

String _stringify(JSAny value) =>
    _json().callMethod<JSString>('stringify'.toJS, value).toDart;

JSObject _parse(String json) =>
    _json().callMethod<JSObject>('parse'.toJS, json.toJS);
