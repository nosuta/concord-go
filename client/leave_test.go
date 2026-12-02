package client

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

// TestLeaveCommunityPublishesLeaveAndTombstone covers GUI-10: leaving must
// publish the Guestbook Leave, retire the membership with a Community List
// tombstone, and drop the session locally so another device of the same key
// does not re-adopt it.
func TestLeaveCommunityPublishesLeaveAndTombstone(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	sk := nostr.Generate()
	pub := sk.Public()
	c, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://relay.example"}})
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
	if err := c.PublishCommunityList(ctx, pub, 1_700_000_000); err != nil {
		t.Fatalf("publish community list: %v", err)
	}

	// A separate device with the same key learns the membership first.
	before := store.NewMemStore()
	t.Cleanup(func() { _ = before.Close() })
	beforeClient, err := New(Config{Pool: pool, Store: before, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new before client: %v", err)
	}
	if _, err := beforeClient.AddAccount(sk); err != nil {
		t.Fatalf("add before account: %v", err)
	}
	opened, err := beforeClient.SyncCommunityList(ctx, pub)
	if err != nil {
		t.Fatalf("sync before leave: %v", err)
	}
	if len(opened) != 1 {
		t.Fatalf("opened %d sessions before leave, want 1", len(opened))
	}

	publishedBefore := pool.publishedCount()
	if err := c.LeaveCommunity(ctx, pub, id, 1_700_000_100_000); err != nil {
		t.Fatalf("leave community: %v", err)
	}
	if pool.publishedCount() <= publishedBefore {
		t.Fatal("leave published nothing")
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

	// The published list now carries a tombstone and no entry.
	keyer, ok := c.accountSigner(pub)
	if !ok {
		t.Fatal("account signer missing")
	}
	merged, err := c.fetchCommunityList(ctx, pub, keyer)
	if err != nil {
		t.Fatalf("fetch community list: %v", err)
	}
	if len(merged.Entries) != 0 {
		t.Fatalf("merged list has %d entries after leave, want 0", len(merged.Entries))
	}
	if len(merged.Tombstones) != 1 || merged.Tombstones[0].CommunityID != id {
		t.Fatalf("tombstones = %+v, want one for %x", merged.Tombstones, id)
	}

	// A brand-new device must not re-adopt the left community.
	after := store.NewMemStore()
	t.Cleanup(func() { _ = after.Close() })
	afterClient, err := New(Config{Pool: pool, Store: after, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new after client: %v", err)
	}
	if _, err := afterClient.AddAccount(sk); err != nil {
		t.Fatalf("add after account: %v", err)
	}
	opened, err = afterClient.SyncCommunityList(ctx, pub)
	if err != nil {
		t.Fatalf("sync after leave: %v", err)
	}
	if len(opened) != 0 {
		t.Fatalf("opened %d sessions after leave, want 0", len(opened))
	}
}

// TestForgetAccountRetiresEveryMembership covers GUI-15: deleting a local
// account must retire all of its community memberships with tombstones and
// drop the sessions, so other devices of the key stop re-adopting them.
func TestForgetAccountRetiresEveryMembership(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	sk := nostr.Generate()
	pub := sk.Public()
	c, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddAccount(sk); err != nil {
		t.Fatalf("add account: %v", err)
	}
	first, err := c.CreateCommunity(pub, CommunityOptions{Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("create first community: %v", err)
	}
	second, err := c.CreateCommunity(pub, CommunityOptions{Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("create second community: %v", err)
	}
	if err := c.PublishCommunityList(ctx, pub, 1_700_000_000); err != nil {
		t.Fatalf("publish community list: %v", err)
	}

	if err := c.ForgetAccount(ctx, pub, 1_700_000_100_000); err != nil {
		t.Fatalf("forget account: %v", err)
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

	keyer, ok := c.accountSigner(pub)
	if !ok {
		t.Fatal("account signer missing")
	}
	merged, err := c.fetchCommunityList(ctx, pub, keyer)
	if err != nil {
		t.Fatalf("fetch community list: %v", err)
	}
	if len(merged.Entries) != 0 {
		t.Fatalf("merged list has %d entries after forget, want 0", len(merged.Entries))
	}
	if len(merged.Tombstones) != 2 {
		t.Fatalf("tombstones = %d, want 2", len(merged.Tombstones))
	}
	want := map[[32]byte]bool{first.CommunityID(): true, second.CommunityID(): true}
	for _, tombstone := range merged.Tombstones {
		if !want[tombstone.CommunityID] {
			t.Fatalf("unexpected tombstone for %x", tombstone.CommunityID)
		}
	}

	// A fresh device must not re-adopt either community.
	after := store.NewMemStore()
	t.Cleanup(func() { _ = after.Close() })
	afterClient, err := New(Config{Pool: pool, Store: after, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new after client: %v", err)
	}
	if _, err := afterClient.AddAccount(sk); err != nil {
		t.Fatalf("add after account: %v", err)
	}
	opened, err := afterClient.SyncCommunityList(ctx, pub)
	if err != nil {
		t.Fatalf("sync after forget: %v", err)
	}
	if len(opened) != 0 {
		t.Fatalf("opened %d sessions after forget, want 0", len(opened))
	}
}

// TestLeaveCommunityUnknownAccount reports ErrNoAccount before touching relays.
func TestLeaveCommunityUnknownAccount(t *testing.T) {
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: newFakePool(), Store: mem, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	sk := nostr.Generate()
	if err := c.LeaveCommunity(context.Background(), sk.Public(), [32]byte{1}, 1); err != ErrNoAccount {
		t.Fatalf("err = %v, want ErrNoAccount", err)
	}
}
