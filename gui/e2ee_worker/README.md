# e2ee_worker — patched LiveKit web E2EE worker

Vendored from `livekit_client` **2.13.0**, directory `web/` of the package
(`https://github.com/livekit/client-sdk-flutter`, MIT). It is compiled to
`../web/e2ee.worker.dart.js`, which the Flutter web target loads as the E2EE
worker (livekit_client's README requires this asset for web E2EE).

## Why it is patched

CORD-07's media layer (and the native WebRTC frame cryptor our clients target)
derives frame keys with **HKDF-SHA256**, salt `LKFrameEncryptionKey`, 128 zero
info bytes, at **128 bits**. The unpatched worker hard-codes **PBKDF2**
(`e2ee.keyhandler.dart`), so it does not key a sender the same way
(`FrameCryptorStateDecryptionFailed`; livekit/client-sdk-flutter#974). The
length is left at the stock **128**, which is exactly what native derives —
under the project's 128-bit policy all of our targets (web / native / bot) now
agree. Armada's 256 is intentionally not interoperable.

Patch applied to the vendored sources:

- `e2ee.keyhandler.dart`, `e2ee.utils.dart`: `PBKDF2` → `HKDF`.
- `e2ee.keyhandler.dart` `deriveKeys`: AES-GCM length stays at the stock
  `128` (matches the native 128-bit default).

## Regenerate the compiled worker

```sh
cd gui
dart compile js e2ee_worker/e2ee.worker.dart -o web/e2ee.worker.dart.js -m
```

Keep this directory in sync with `livekit_client` when upgrading the package.
