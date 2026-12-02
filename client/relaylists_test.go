package client

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/dm"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

func lastPublished(t *testing.T, pool *fakePool) nostr.Event {
	t.Helper()
	pool.mu.Lock()
	defer pool.mu.Unlock()
	if len(pool.published) == 0 {
		t.Fatal("nothing published")
	}
	return pool.published[len(pool.published)-1]
}

func relayMarkers(ev nostr.Event) map[string]string {
	out := map[string]string{}
	for _, tag := range ev.Tags {
		if len(tag) < 2 || tag[0] != "r" {
			continue
		}
		marker := ""
		if len(tag) > 2 {
			marker = tag[2]
		}
		out[tag[1]] = marker
	}
	return out
}

func TestPublishRelayListMarksReadWrite(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })

	key := nostr.SecretKey{21}
	pub := key.Public()
	c, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://config.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("add account: %v", err)
	}

	err = c.PublishRelayList(ctx, pub,
		[]string{"wss://read.example", "wss://both.example"},
		[]string{"wss://write.example", "wss://both.example"},
		1_700_000_000_123)
	if err != nil {
		t.Fatalf("PublishRelayList: %v", err)
	}
	ev := lastPublished(t, pool)
	if ev.Kind != nostr.KindRelayListMetadata {
		t.Fatalf("kind = %d, want 10002", ev.Kind)
	}
	if ev.CreatedAt != 1_700_000_000 {
		t.Fatalf("created_at = %d, want 1700000000", ev.CreatedAt)
	}
	if !ev.CheckID() || !ev.VerifySignature() {
		t.Fatal("relay list not validly signed")
	}
	if got := relayMarkers(ev); got["wss://write.example"] != "write" ||
		got["wss://read.example"] != "read" ||
		got["wss://both.example"] != "" {
		t.Fatalf("markers = %v", got)
	}
}

func TestPublishDmRelayList(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })

	key := nostr.SecretKey{22}
	pub := key.Public()
	c, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://config.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("add account: %v", err)
	}

	if err := c.PublishDmRelayList(ctx, pub, []string{"wss://dm1.example", "wss://dm2.example"}, 1_700_000_000_000); err != nil {
		t.Fatalf("PublishDmRelayList: %v", err)
	}
	ev := lastPublished(t, pool)
	if ev.Kind != dm.KindDMRelayList {
		t.Fatalf("kind = %d, want 10050", ev.Kind)
	}
	if got := dm.Relays(ev); len(got) != 2 || got[0] != "wss://dm1.example" || got[1] != "wss://dm2.example" {
		t.Fatalf("dm relays = %v", got)
	}
	if !ev.CheckID() || !ev.VerifySignature() {
		t.Fatal("DM relay list not validly signed")
	}
}

func TestSyncRelayListsNewestWins(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })

	key := nostr.SecretKey{23}
	pub := key.Public()

	old := nostr.Event{Kind: nostr.KindRelayListMetadata, PubKey: pub, CreatedAt: 1_000,
		Tags: nostr.Tags{{"r", "wss://old.example", "write"}}}
	if err := old.Sign(key); err != nil {
		t.Fatalf("sign old: %v", err)
	}
	newer := nostr.Event{Kind: nostr.KindRelayListMetadata, PubKey: pub, CreatedAt: 2_000,
		Tags: nostr.Tags{{"r", "wss://new-write.example", "write"}, {"r", "wss://new-read.example", "read"}}}
	if err := newer.Sign(key); err != nil {
		t.Fatalf("sign new: %v", err)
	}
	list := nostr.Event{Kind: dm.KindDMRelayList, PubKey: pub, CreatedAt: 2_500,
		Tags: nostr.Tags{{"relay", "wss://new-dm.example"}}}
	if err := list.Sign(key); err != nil {
		t.Fatalf("sign dm list: %v", err)
	}
	pool.store(old, newer, list)

	c, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://config.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("add account: %v", err)
	}

	got, err := c.SyncRelayLists(ctx, pub)
	if err != nil {
		t.Fatalf("SyncRelayLists: %v", err)
	}
	assertRelaysEqual(t, got.Write, []string{"wss://new-write.example"})
	assertRelaysEqual(t, got.Read, []string{"wss://new-read.example"})
	assertRelaysEqual(t, got.Dm, []string{"wss://new-dm.example"})
	if got.ReadAt != 2_000_000 || got.DmAt != 2_500_000 {
		t.Fatalf("timestamps = %d/%d, want 2000000/2500000", got.ReadAt, got.DmAt)
	}

	// An account with no lists yields empty sets, not an error.
	empty, err := c.SyncRelayLists(ctx, nostr.Generate().Public())
	if err != nil {
		t.Fatalf("SyncRelayLists with no events: %v", err)
	}
	if len(empty.Read)+len(empty.Write)+len(empty.Dm) != 0 || empty.ReadAt != 0 || empty.DmAt != 0 {
		t.Fatalf("empty account lists = %+v", empty)
	}
}

// TestPublishRelayListReachesCommunityRelays covers the same target set for the
// NIP-65 list: the list must be written to the open community's relays too, so
// the account's routing is discoverable where members already read.
func TestPublishRelayListReachesCommunityRelays(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	key := nostr.SecretKey{24}
	pub := key.Public()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://outbox.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("add account: %v", err)
	}
	access, err := community.NewAccess(pub)
	if err != nil {
		t.Fatalf("new access: %v", err)
	}
	if _, err := c.openSession(pub, access, []string{"wss://community.example"}, nil, nil); err != nil {
		t.Fatalf("open session: %v", err)
	}

	if err := c.PublishRelayList(ctx, pub,
		[]string{"wss://read.example"},
		[]string{"wss://write.example"},
		1_700_000_000_000); err != nil {
		t.Fatalf("PublishRelayList: %v", err)
	}
	for _, relay := range []string{"wss://outbox.example", "wss://community.example"} {
		if !pool.publishedTo(relay) {
			t.Errorf("relay list was not published to %s", relay)
		}
	}
}
