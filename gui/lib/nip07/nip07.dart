/// NIP-07 browser-signer facade. The web build talks to window.nostr; every
/// other target gets the no-op stub.
library;

export 'nip07_stub.dart' if (dart.library.js_interop) 'nip07_web.dart';
