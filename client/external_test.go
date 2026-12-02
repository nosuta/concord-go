package client

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/nostr"
)

// externalSigner simulates a NIP-07 extension: the engine sees only the
// pubkey, a SignEvent call, and NIP-44, never the secret.
type externalSigner struct{ sk nostr.SecretKey }

func (e externalSigner) GetPublicKey(context.Context) (nostr.PubKey, error) {
	return e.sk.Public(), nil
}

func (e externalSigner) SignEvent(_ context.Context, ev *nostr.Event) error {
	return ev.Sign(e.sk)
}

func (e externalSigner) Encrypt(_ context.Context, plaintext string, recipient nostr.PubKey) (string, error) {
	return localSigner{sk: e.sk}.Encrypt(context.Background(), plaintext, recipient)
}

func (e externalSigner) Decrypt(_ context.Context, ciphertext string, sender nostr.PubKey) (string, error) {
	return localSigner{sk: e.sk}.Decrypt(context.Background(), ciphertext, sender)
}

func TestExternalAccountSigns(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}

	key := nostr.SecretKey{3}
	pub, err := c.AddExternalAccount(key.Public(), externalSigner{sk: key})
	if err != nil {
		t.Fatalf("add external account: %v", err)
	}
	if _, ok := c.accountKey(pub); ok {
		t.Fatalf("external account exposed a raw secret")
	}
	if _, ok := c.accountSigner(pub); !ok {
		t.Fatalf("external account has no signer")
	}

	session, err := c.CreateCommunity(pub, CommunityOptions{Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("create community: %v", err)
	}
	if _, err := session.PublishGenesis(context.Background(), "Ext", 1_700_000_000_000); err != nil {
		t.Fatalf("publish genesis with external signer: %v", err)
	}
	if meta, ok := session.Metadata(); !ok || meta.Name != "Ext" {
		t.Fatalf("metadata = %#v, ok = %v", meta, ok)
	}

	// The published control wrap must carry a seal signed by the external key.
	pool.mu.Lock()
	published := append([]nostr.Event(nil), pool.published...)
	pool.mu.Unlock()
	if len(published) == 0 {
		t.Fatalf("nothing published")
	}
	keys, err := controlKeys(session.Access())
	if err != nil {
		t.Fatalf("control keys: %v", err)
	}
	set, err := keys.KeySet()
	if err != nil {
		t.Fatalf("key set: %v", err)
	}
	var opened stream.Opened
	found := false
	for _, wrap := range published {
		if candidate, err := stream.OpenEvent(wrap, set); err == nil {
			opened, found = candidate, true
			break
		}
	}
	if !found {
		t.Fatalf("no control wrap opened")
	}
	if opened.Seal.PubKey != pub || !opened.Seal.VerifySignature() {
		t.Fatalf("seal author/signature invalid: %s", opened.Seal.PubKey.Hex())
	}
	if opened.Rumor.PubKey != pub {
		t.Fatalf("rumor author = %s, want %s", opened.Rumor.PubKey.Hex(), pub.Hex())
	}
}

func TestExternalAccountSessionsRestoreAcrossClients(t *testing.T) {
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	pool := newFakePool()
	key := nostr.SecretKey{6}
	pub := key.Public()

	c1, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c1.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("add external account: %v", err)
	}
	if _, err := c1.CreateCommunity(pub, CommunityOptions{}); err != nil {
		t.Fatalf("create community: %v", err)
	}

	// A second client, as after a reload, restores the persisted session.
	c2, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c2.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("add external account: %v", err)
	}
	opened, err := c2.Restore(context.Background())
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if len(opened) != 1 {
		t.Fatalf("restored %d sessions, want 1", len(opened))
	}
	if got := opened[0].Account(); got != pub {
		t.Fatalf("restored account = %s, want %s", got.Hex(), pub.Hex())
	}
}

func TestExternalAccountCanRefound(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	key := nostr.SecretKey{4}
	pub, err := c.AddExternalAccount(key.Public(), externalSigner{sk: key})
	if err != nil {
		t.Fatalf("add external account: %v", err)
	}
	session, err := c.CreateCommunity(pub, CommunityOptions{})
	if err != nil {
		t.Fatalf("create community: %v", err)
	}
	// Genesis writes the first Control Plane head the refounding must compact.
	if _, err := session.PublishGenesis(context.Background(), "Ext", 1_700_000_000_000); err != nil {
		t.Fatalf("publish genesis with external signer: %v", err)
	}

	before := session.Access()
	to, err := session.Refound(context.Background(), RefoundOptions{At: 1_700_000_001_000})
	if err != nil {
		t.Fatalf("refound with external signer: %v", err)
	}
	if to.RootEpoch != before.RootEpoch+1 {
		t.Fatalf("refound epoch = %d, want %d", to.RootEpoch, before.RootEpoch+1)
	}
	if got := session.Access(); got.RootEpoch != to.RootEpoch {
		t.Fatalf("session did not adopt the new epoch: %d", got.RootEpoch)
	}
}
