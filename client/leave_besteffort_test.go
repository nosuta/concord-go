package client

import (
	"context"
	"errors"
	"testing"

	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

// partialPool fails publishes to one relay and accepts the rest, so a test can
// prove a leave is not blocked by a single rejecting relay (for example one
// demanding a NIP-42 auth this account cannot satisfy).
type partialPool struct {
	*fakePool
	failing string
}

func (p *partialPool) PublishMany(_ context.Context, urls []string, evt nostr.Event) chan nostr.PublishResult {
	p.fakePool.mu.Lock()
	p.fakePool.published = append(p.fakePool.published, evt)
	p.fakePool.stored = append(p.fakePool.stored, evt)
	failing := p.failing
	p.fakePool.mu.Unlock()
	out := make(chan nostr.PublishResult, len(urls))
	for _, url := range urls {
		if url == failing {
			out <- nostr.PublishResult{
				RelayURL: url,
				Error:    errors.New("auth-required: authenticate to publish events"),
			}
			continue
		}
		out <- nostr.PublishResult{RelayURL: url}
	}
	close(out)
	return out
}

// TestLeaveCommunityToleratesFailingRelay covers the leave regression: a relay
// that rejects the Guestbook Leave and the Community List tombstone (here with
// an auth-required error) must not block leaving, as long as another relay
// accepted them.
func TestLeaveCommunityToleratesFailingRelay(t *testing.T) {
	const bad = "wss://relay.oxprivacy.online"
	pool := &partialPool{fakePool: newFakePool(), failing: bad}
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	sk := nostr.Generate()
	pub := sk.Public()
	relays := []string{bad, "wss://relay.good.example"}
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

	if err := c.LeaveCommunity(ctx, pub, id, 1_700_000_100_000); err != nil {
		t.Fatalf("LeaveCommunity with one failing relay = %v, want success", err)
	}
	if _, ok := c.SessionFor(pub, id); ok {
		t.Fatal("session still open after leave")
	}

	// The tombstone reached the good relay and the membership is retired.
	keyer, ok := c.accountSigner(pub)
	if !ok {
		t.Fatal("account signer missing")
	}
	merged, err := c.fetchCommunityList(ctx, pub, keyer)
	if err != nil {
		t.Fatalf("fetch community list: %v", err)
	}
	if len(merged.Entries) != 0 || len(merged.Tombstones) != 1 {
		t.Fatalf("list after leave = %d entries / %d tombstones, want 0/1",
			len(merged.Entries), len(merged.Tombstones))
	}
}

// rejectAllPool rejects every publish, modelling a relay that does not support
// Concord (`msg: blocked: kind unallowed`) or demands an auth this account
// cannot satisfy. It never stores an event.
type rejectAllPool struct{ *fakePool }

func (p *rejectAllPool) PublishMany(_ context.Context, urls []string, evt nostr.Event) chan nostr.PublishResult {
	p.fakePool.mu.Lock()
	p.fakePool.published = append(p.fakePool.published, evt)
	p.fakePool.mu.Unlock()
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

// TestLeaveCommunitySucceedsWhenEveryRelayRejects covers the unsupported-relay
// regression: when no relay accepts the Guestbook Leave or the Community List
// tombstone, the local leave must still happen, so the community does not
// reappear after a reload.
func TestLeaveCommunitySucceedsWhenEveryRelayRejects(t *testing.T) {
	pool := &rejectAllPool{fakePool: newFakePool()}
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	sk := nostr.Generate()
	pub := sk.Public()
	relays := []string{"wss://unsupported.example"}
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

	if err := c.LeaveCommunity(ctx, pub, id, 1_700_000_100_000); err != nil {
		t.Fatalf("LeaveCommunity with every relay rejecting = %v, want success", err)
	}
	if _, ok := c.SessionFor(pub, id); ok {
		t.Fatal("session still open after leave")
	}
	restored, err := c.Restore(ctx)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if len(restored) != 0 {
		t.Fatalf("restore reopened %d sessions after leave, want 0", len(restored))
	}
}

// TestLeaveCommunitySucceedsWithCancelledContext covers the deadline hazard: a
// rejecting or slow relay can consume the caller's whole budget (the GUI passes
// a 20s leave timeout), and the local cleanup must still complete. The caller's
// context is already cancelled here.
func TestLeaveCommunitySucceedsWithCancelledContext(t *testing.T) {
	pool := &rejectAllPool{fakePool: newFakePool()}
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })

	sk := nostr.Generate()
	pub := sk.Public()
	relays := []string{"wss://unsupported.example"}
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

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.LeaveCommunity(ctx, pub, id, 1_700_000_100_000); err != nil {
		t.Fatalf("LeaveCommunity with a cancelled context = %v, want success", err)
	}
	if _, ok := c.SessionFor(pub, id); ok {
		t.Fatal("session still open after leave")
	}
}

// TestLeaveCommunityOffline confirms leaving works without a relay pool: it is
// a local decision, so the local records are dropped and no error is returned.
func TestLeaveCommunityOffline(t *testing.T) {
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	sk := nostr.Generate()
	pub := sk.Public()
	c, err := New(Config{Store: mem, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddAccount(sk); err != nil {
		t.Fatalf("add account: %v", err)
	}
	session, err := c.CreateCommunity(pub, CommunityOptions{Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("create community: %v", err)
	}
	id := session.CommunityID()

	if err := c.LeaveCommunity(ctx, pub, id, 1_700_000_100_000); err != nil {
		t.Fatalf("offline LeaveCommunity = %v, want success", err)
	}
	if _, ok := c.SessionFor(pub, id); ok {
		t.Fatal("session still open after offline leave")
	}
}

// TestForgetAccountSucceedsWhenEveryRelayRejects mirrors the leave regression
// for account deletion: dropping the local records must not depend on a relay
// accepting the tombstones.
func TestForgetAccountSucceedsWhenEveryRelayRejects(t *testing.T) {
	pool := &rejectAllPool{fakePool: newFakePool()}
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	sk := nostr.Generate()
	pub := sk.Public()
	relays := []string{"wss://unsupported.example"}
	c, err := New(Config{Pool: pool, Store: mem, Relays: relays})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddAccount(sk); err != nil {
		t.Fatalf("add account: %v", err)
	}
	if _, err := c.CreateCommunity(pub, CommunityOptions{Relays: relays}); err != nil {
		t.Fatalf("create community: %v", err)
	}

	if err := c.ForgetAccount(ctx, pub, 1_700_000_100_000); err != nil {
		t.Fatalf("ForgetAccount with every relay rejecting = %v, want success", err)
	}
	if len(c.Sessions()) != 0 {
		t.Fatalf("sessions after forget = %d, want 0", len(c.Sessions()))
	}
	restored, err := c.Restore(ctx)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if len(restored) != 0 {
		t.Fatalf("restore reopened %d sessions after forget, want 0", len(restored))
	}
}
