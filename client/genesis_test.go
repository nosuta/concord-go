package client

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

func TestPublishGenesis(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, _ := c.AddAccount(nostr.SecretKey{3})
	session, err := c.CreateCommunity(owner, CommunityOptions{Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, ok := session.Metadata(); ok {
		t.Fatalf("fresh community already has metadata")
	}

	ch, err := session.PublishGenesis(context.Background(), "Testville", 1_700_000_000_000)
	if err != nil {
		t.Fatalf("publish genesis: %v", err)
	}
	meta, ok := session.Metadata()
	if !ok || meta.Name != "Testville" {
		t.Fatalf("metadata = %#v, ok = %v", meta, ok)
	}
	if len(meta.Relays) != 1 || meta.Relays[0] != "wss://relay.example" {
		t.Fatalf("metadata relays = %v", meta.Relays)
	}
	if ch.Private || session.ChannelName(ch.ID) != DefaultGenesisChannel {
		t.Fatalf("genesis channel = %#v, name = %q", ch, session.ChannelName(ch.ID))
	}
	active := session.ActiveChannels()
	if len(active) != 1 || active[0].Name != DefaultGenesisChannel {
		t.Fatalf("active channels = %#v", active)
	}
}

// TestPublishGenesisToleratesRejectingRelay covers the create regression: a
// relay that rejects the genesis editions (here with an auth-required error)
// must not block or fail a fresh community, as long as another relay accepted
// them.
func TestPublishGenesisToleratesRejectingRelay(t *testing.T) {
	const bad = "wss://relay.reject.example"
	pool := &partialPool{fakePool: newFakePool(), failing: bad}
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, _ := c.AddAccount(nostr.SecretKey{9})
	relays := []string{bad, "wss://relay.good.example"}
	session, err := c.CreateCommunity(owner, CommunityOptions{Relays: relays})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	if _, err := session.PublishGenesis(context.Background(), "Resilient", 1_700_000_000_000); err != nil {
		t.Fatalf("genesis with one rejecting relay = %v, want success", err)
	}
	meta, ok := session.Metadata()
	if !ok || meta.Name != "Resilient" {
		t.Fatalf("metadata = %#v, ok = %v", meta, ok)
	}
	active := session.ActiveChannels()
	if len(active) != 1 || active[0].Name != DefaultGenesisChannel {
		t.Fatalf("active channels = %#v", active)
	}
}
