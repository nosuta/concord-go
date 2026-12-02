package client

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

// anchorFixture creates a community with a published genesis and returns its
// invite bundle, as a real create flow would.
func anchorFixture(t *testing.T, pool *fakePool) (*Client, *Session, invite.Bundle) {
	t.Helper()
	ownerClient, err := New(Config{Pool: pool, Store: store.NewMemStore()})
	if err != nil {
		t.Fatalf("owner client: %v", err)
	}
	owner, err := ownerClient.AddAccount(nostr.SecretKey{3})
	if err != nil {
		t.Fatalf("owner account: %v", err)
	}
	session, err := ownerClient.CreateCommunity(owner, CommunityOptions{Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := session.PublishGenesis(context.Background(), "Testville", 1_700_000_000_000); err != nil {
		t.Fatalf("publish genesis: %v", err)
	}
	access := session.Access()
	controlPK := access.ControlPK
	bundle := invite.Bundle{
		CommunityID:   access.Identity.ID,
		Owner:         access.Identity.Owner,
		OwnerSalt:     access.Identity.OwnerSalt,
		CommunityRoot: access.CommunityRoot,
		RootEpoch:     access.RootEpoch,
		ControlPK:     &controlPK,
		Relays:        []string{"wss://relay.example"},
	}
	return ownerClient, session, bundle
}

// TestJoinRejectsForgedRoot covers CORD-05 §1's genesis anchor: a bundle that
// keeps a real community's id and owner but swaps in an attacker-chosen root
// cannot open the owner's genesis, so the join must be refused.
func TestJoinRejectsForgedRoot(t *testing.T) {
	pool := newFakePool()
	_, ownerSession, bundle := anchorFixture(t, pool)
	bundle.CommunityRoot = [32]byte{0xaa}

	joinerClient, err := New(Config{Pool: pool, Store: store.NewMemStore()})
	if err != nil {
		t.Fatalf("joiner client: %v", err)
	}
	joiner, _ := joinerClient.AddAccount(nostr.SecretKey{4})
	if _, err := joinerClient.Join(context.Background(), joiner, bundle, 1_700_000_002_000); !errors.Is(err, ErrBundleAnchor) {
		t.Fatalf("join with forged root = %v, want ErrBundleAnchor", err)
	}
	if _, ok := joinerClient.SessionFor(joiner, ownerSession.CommunityID()); ok {
		t.Fatal("a forged bundle must not open a session")
	}
}

// TestJoinDefersWithoutAnchorRead checks the absence rule: when the genesis
// cannot be read (no relay to ask), the join defers rather than admitting the
// bundle.
func TestJoinDefersWithoutAnchorRead(t *testing.T) {
	pool := newFakePool()
	_, _, bundle := anchorFixture(t, pool)
	bundle.Relays = nil

	joinerClient, err := New(Config{Pool: pool, Store: store.NewMemStore()})
	if err != nil {
		t.Fatalf("joiner client: %v", err)
	}
	joiner, _ := joinerClient.AddAccount(nostr.SecretKey{4})
	if _, err := joinerClient.Join(context.Background(), joiner, bundle, 1_700_000_002_000); !errors.Is(err, ErrBundleAnchor) {
		t.Fatalf("join without an anchor read = %v, want ErrBundleAnchor", err)
	}
}

// TestJoinUsesLinkHintsForAnchor covers a bundle whose own relay list is empty
// or stale: the link's relay hints still reach the control plane, so a valid
// invite is not rejected with a false anchor failure.
func TestJoinUsesLinkHintsForAnchor(t *testing.T) {
	pool := newFakePool()
	_, ownerSession, bundle := anchorFixture(t, pool)
	bundle.Relays = nil
	bundle.Hints = []string{"wss://relay.example"}

	joinerClient, err := New(Config{Pool: pool, Store: store.NewMemStore()})
	if err != nil {
		t.Fatalf("joiner client: %v", err)
	}
	joiner, _ := joinerClient.AddAccount(nostr.SecretKey{4})
	session, err := joinerClient.Join(context.Background(), joiner, bundle, 1_700_000_002_000)
	if err != nil {
		t.Fatalf("join with link hints = %v", err)
	}
	if session.CommunityID() != ownerSession.CommunityID() {
		t.Fatal("joined the wrong community")
	}
}

// TestJoinRefusesMovedHeldBase covers the held-base rule: a bundle for a
// Community the client already holds may only vend missing channel keys, never
// move community_root, control_pk or root_epoch.
func TestJoinRefusesMovedHeldBase(t *testing.T) {
	pool := newFakePool()
	_, ownerSession, bundle := anchorFixture(t, pool)
	access := ownerSession.Access()

	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	joinerClient, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("joiner client: %v", err)
	}
	joiner, _ := joinerClient.AddAccount(nostr.SecretKey{4})
	encoded, err := encodeAccess(access)
	if err != nil {
		t.Fatalf("encode held access: %v", err)
	}
	if err := mem.PutBlob(context.Background(), accessKey(access.Identity.ID, joiner), encoded); err != nil {
		t.Fatalf("store held access: %v", err)
	}
	if _, ok := joinerClient.loadAccess(context.Background(), access.Identity.ID, joiner); !ok {
		t.Fatal("held access was not loadable")
	}

	moved := bundle
	moved.RootEpoch++
	if _, err := joinerClient.Join(context.Background(), joiner, moved, 1_700_000_002_000); !errors.Is(err, ErrBundleBase) {
		t.Fatalf("join with a moved base = %v, want ErrBundleBase", err)
	}
}

// TestJoinFillsMissingChannelKeysForHeldCommunity lets a held membership's
// bundle fill gaps: an unknown Channel is added, a newer private epoch wins,
// and an older vended key never replaces the held one (CORD-05 §1).
func TestJoinFillsMissingChannelKeysForHeldCommunity(t *testing.T) {
	pool := newFakePool()
	_, ownerSession, bundle := anchorFixture(t, pool)
	access := ownerSession.Access()

	heldKey := [32]byte{0xb1}
	olderKey := [32]byte{0xb2}
	newKey := [32]byte{0xb3}
	heldID := [32]byte{0x01}
	freshID := [32]byte{0x02}

	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	joinerClient, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("joiner client: %v", err)
	}
	joiner, _ := joinerClient.AddAccount(nostr.SecretKey{4})
	encoded, err := encodeAccess(access)
	if err != nil {
		t.Fatalf("encode held access: %v", err)
	}
	if err := mem.PutBlob(context.Background(), accessKey(access.Identity.ID, joiner), encoded); err != nil {
		t.Fatalf("store held access: %v", err)
	}
	channels, err := json.Marshal([]channelRecord{
		{ID: hex.EncodeToString(heldID[:]), Private: true, Key: hex.EncodeToString(heldKey[:]), Epoch: 2},
	})
	if err != nil {
		t.Fatalf("encode held channels: %v", err)
	}
	if err := mem.PutBlob(context.Background(), channelsKey(access.Identity.ID, joiner), channels); err != nil {
		t.Fatalf("store held channels: %v", err)
	}
	bundle.Channels = []invite.Channel{
		{ID: heldID, Key: olderKey, Epoch: 1}, // older: held key must win
		{ID: freshID, Key: newKey, Epoch: 1},  // gap: vended
	}

	session, err := joinerClient.Join(context.Background(), joiner, bundle, 1_700_000_002_000)
	if err != nil {
		t.Fatalf("join held community: %v", err)
	}
	got := map[[32]byte]community.Channel{}
	for _, ch := range session.Channels() {
		got[ch.ID] = ch
	}
	if ch, ok := got[heldID]; !ok || ch.Key == nil || *ch.Key != heldKey || ch.Epoch != 2 {
		t.Fatalf("held channel = %#v, want its epoch-2 key", ch)
	}
	if ch, ok := got[freshID]; !ok || ch.Key == nil || *ch.Key != newKey || ch.Epoch != 1 {
		t.Fatalf("vended gap = %#v, want the bundle's key", ch)
	}
}
