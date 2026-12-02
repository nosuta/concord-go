package client

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

// gatedPool accepts publishes until reject is set. A test uses it to publish a
// membership, then make the subsequent leave tombstone fail while the relay
// still serves the pre-leave Community List — the reported reappearance
// scenario.
type gatedPool struct {
	*fakePool
	mu     sync.Mutex
	reject bool
}

func (p *gatedPool) setReject(reject bool) {
	p.mu.Lock()
	p.reject = reject
	p.mu.Unlock()
}

func (p *gatedPool) PublishMany(ctx context.Context, urls []string, evt nostr.Event) chan nostr.PublishResult {
	p.mu.Lock()
	reject := p.reject
	p.mu.Unlock()
	if !reject {
		return p.fakePool.PublishMany(ctx, urls, evt)
	}
	out := make(chan nostr.PublishResult, len(urls))
	for _, url := range urls {
		out <- nostr.PublishResult{
			RelayURL: url,
			Error:    errors.New("msg: blocked: kind unallowed"),
		}
	}
	close(out)
	return out
}

// TestSyncCommunityListDoesNotReAdoptLocallyLeftCommunity covers the
// reappearance regression: the leave tombstone publish fails, so the relay
// still serves the pre-leave list; the local tombstone must stop the next
// background SyncCommunityList from re-adopting the community.
func TestSyncCommunityListDoesNotReAdoptLocallyLeftCommunity(t *testing.T) {
	pool := &gatedPool{fakePool: newFakePool()}
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	sk := nostr.Generate()
	pub := sk.Public()
	relays := []string{"wss://relay.example"}
	c, err := New(Config{Pool: pool, Store: mem, Relays: relays})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddAccount(sk); err != nil {
		t.Fatalf("add account: %v", err)
	}
	session, err := c.CreateCommunity(pub, CommunityOptions{Relays: relays})
	if err != nil {
		t.Fatalf("create community: %v", err)
	}
	id := session.CommunityID()
	if err := c.PublishCommunityList(ctx, pub, 1_700_000_000); err != nil {
		t.Fatalf("publish community list: %v", err)
	}

	// The relay now rejects the leave tombstone, so it keeps the pre-leave list.
	pool.setReject(true)
	if err := c.LeaveCommunity(ctx, pub, id, 1_700_000_100_000); err != nil {
		t.Fatalf("leave community: %v", err)
	}

	// A fresh client (same key, same store, same relay) must not re-adopt it.
	restarted, err := New(Config{Pool: pool, Store: mem, Relays: relays})
	if err != nil {
		t.Fatalf("new restarted client: %v", err)
	}
	if _, err := restarted.AddAccount(sk); err != nil {
		t.Fatalf("add restarted account: %v", err)
	}
	opened, err := restarted.SyncCommunityList(ctx, pub)
	if err != nil {
		t.Fatalf("sync community list: %v", err)
	}
	if len(opened) != 0 {
		t.Fatalf("re-adopted %d sessions after leave, want 0", len(opened))
	}
}

// TestOpenSessionRefusedAfterLeave confirms the hard guard: once a community
// is left, no open path (here the public OpenSession, which Restore and a
// manual open use) can bring it back without an explicit rejoin.
func TestOpenSessionRefusedAfterLeave(t *testing.T) {
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	sk := nostr.Generate()
	pub := sk.Public()
	relays := []string{"wss://relay.example"}
	c, err := New(Config{Pool: newFakePool(), Store: mem, Relays: relays})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddAccount(sk); err != nil {
		t.Fatalf("add account: %v", err)
	}
	session, err := c.CreateCommunity(pub, CommunityOptions{Relays: relays})
	if err != nil {
		t.Fatalf("create community: %v", err)
	}
	if _, err := session.PublishGenesis(ctx, "Testville", 1_700_000_000_000); err != nil {
		t.Fatalf("publish genesis: %v", err)
	}
	access := session.Access()
	id := session.CommunityID()
	if err := c.LeaveCommunity(ctx, pub, id, 1_700_000_100_000); err != nil {
		t.Fatalf("leave community: %v", err)
	}

	if _, err := c.OpenSession(pub, access); !errors.Is(err, ErrCommunityLeft) {
		t.Fatalf("OpenSession after leave = %v, want ErrCommunityLeft", err)
	}
}

// TestLocalTombstoneClearedOnRejoin confirms an explicit rejoin clears the
// local leave tombstone, so the remote membership is adopted again.
func TestLocalTombstoneClearedOnRejoin(t *testing.T) {
	pool := &gatedPool{fakePool: newFakePool()}
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	sk := nostr.Generate()
	pub := sk.Public()
	relays := []string{"wss://relay.example"}
	c, err := New(Config{Pool: pool, Store: mem, Relays: relays})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddAccount(sk); err != nil {
		t.Fatalf("add account: %v", err)
	}
	session, err := c.CreateCommunity(pub, CommunityOptions{Relays: relays})
	if err != nil {
		t.Fatalf("create community: %v", err)
	}
	if _, err := session.PublishGenesis(ctx, "Testville", 1_700_000_000_000); err != nil {
		t.Fatalf("publish genesis: %v", err)
	}
	access := session.Access()
	id := session.CommunityID()
	if err := c.PublishCommunityList(ctx, pub, 1_700_000_000); err != nil {
		t.Fatalf("publish community list: %v", err)
	}

	// Leave while the relay rejects the tombstone, then rejoin from a bundle.
	pool.setReject(true)
	if err := c.LeaveCommunity(ctx, pub, id, 1_700_000_100_000); err != nil {
		t.Fatalf("leave community: %v", err)
	}
	pool.setReject(false)
	controlPK := access.ControlPK
	bundle := invite.Bundle{
		CommunityID:   access.Identity.ID,
		Owner:         access.Identity.Owner,
		OwnerSalt:     access.Identity.OwnerSalt,
		CommunityRoot: access.CommunityRoot,
		RootEpoch:     access.RootEpoch,
		ControlPK:     &controlPK,
		Relays:        relays,
	}
	if _, err := c.Join(ctx, pub, bundle, 1_700_000_200_000); err != nil {
		t.Fatalf("rejoin: %v", err)
	}

	restarted, err := New(Config{Pool: pool, Store: mem, Relays: relays})
	if err != nil {
		t.Fatalf("new restarted client: %v", err)
	}
	if _, err := restarted.AddAccount(sk); err != nil {
		t.Fatalf("add restarted account: %v", err)
	}
	opened, err := restarted.SyncCommunityList(ctx, pub)
	if err != nil {
		t.Fatalf("sync community list: %v", err)
	}
	if len(opened) != 1 {
		t.Fatalf("re-adopted %d sessions after rejoin, want 1", len(opened))
	}
}
