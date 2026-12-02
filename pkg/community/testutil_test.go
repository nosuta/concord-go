package community

import (
	"context"
	"encoding/hex"
	"testing"

	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip44"
)

// testKeyer adapts a raw test secret to nostr.Keyer, mirroring how the engine
// wraps local accounts and how a NIP-07 extension would behave. It is defined
// here rather than imported from nostr/keyer so the test build does not pull
// that package's NIP-49 dependency.
type testKeyer struct{ sk nostr.SecretKey }

func (k testKeyer) GetPublicKey(context.Context) (nostr.PubKey, error) { return k.sk.Public(), nil }

func (k testKeyer) SignEvent(_ context.Context, ev *nostr.Event) error { return ev.Sign(k.sk) }

func (k testKeyer) Encrypt(_ context.Context, plaintext string, recipient nostr.PubKey) (string, error) {
	conv, err := nip44.GenerateConversationKey(recipient, k.sk)
	if err != nil {
		return "", err
	}
	return nip44.Encrypt(plaintext, conv)
}

func (k testKeyer) Decrypt(_ context.Context, ciphertext string, sender nostr.PubKey) (string, error) {
	conv, err := nip44.GenerateConversationKey(sender, k.sk)
	if err != nil {
		return "", err
	}
	return nip44.Decrypt(ciphertext, conv)
}

// keyOf wraps a raw test secret as a nostr.Keyer.
func keyOf(sk nostr.SecretKey) nostr.Keyer { return testKeyer{sk: sk} }

// hexOf renders a 32-byte id as the lowercase hex used on the wire.
func hexOf(id [32]byte) string { return hex.EncodeToString(id[:]) }

// testAuthor mints a fixed signing identity for rumor authors.
func testAuthor(t *testing.T) nostr.SecretKey {
	t.Helper()
	return nostr.SecretKey{9}
}

// ownerSecret is the identity the owner signs editions with.
func ownerSecret(t *testing.T, _ Access) nostr.SecretKey {
	t.Helper()
	return nostr.SecretKey{9}
}
