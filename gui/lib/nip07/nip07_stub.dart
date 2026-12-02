/// Non-web fallback for the NIP-07 browser signer. Native targets have no
/// window.nostr, so every call reports the feature as unavailable.
library;

bool nip07Available() => false;

Future<String?> nip07PublicKey() async => null;

/// installNip07Signer is a no-op off the web.
void installNip07Signer() {}
