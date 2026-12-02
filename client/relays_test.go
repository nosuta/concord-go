package client

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/communitylist"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

// relayListEvent builds and signs a NIP-65 kind 10002 event with the given
// (relay, marker) pairs.
func relayListEvent(t *testing.T, sk nostr.SecretKey, entries ...[2]string) nostr.Event {
	t.Helper()
	ev := nostr.Event{
		Kind:      nostr.KindRelayListMetadata,
		CreatedAt: nostr.Now(),
		Tags:      nostr.Tags{},
	}
	for _, entry := range entries {
		if entry[1] == "" {
			ev.Tags = append(ev.Tags, nostr.Tag{"r", entry[0]})
		} else {
			ev.Tags = append(ev.Tags, nostr.Tag{"r", entry[0], entry[1]})
		}
	}
	if err := ev.Sign(sk); err != nil {
		t.Fatalf("sign relay list: %v", err)
	}
	return ev
}

func TestRelayListParsesNIP65(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	key := nostr.SecretKey{11}
	pub := key.Public()
	pool.store(relayListEvent(t, key,
		[2]string{"wss://write.example", "write"},
		[2]string{"wss://read.example", "read"},
		[2]string{"wss://both.example", ""},
	))

	c, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://config.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	read, write, err := c.RelayList(ctx, pub)
	if err != nil {
		t.Fatalf("relay list: %v", err)
	}
	assertRelaysEqual(t, read, []string{"wss://read.example", "wss://both.example"})
	assertRelaysEqual(t, write, []string{"wss://write.example", "wss://both.example"})
}

// TestSyncRelayListsFallsBackToDiscovery asserts the discovery set is queried
// when the configured relays carry no relay list, and that the miss is reported
// as an empty list rather than an error.
func TestSyncRelayListsFallsBackToDiscovery(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	key := nostr.SecretKey{16}
	pub := key.Public()
	c, err := New(Config{
		Pool:            pool,
		Store:           mem,
		Relays:          []string{"wss://config.example"},
		DiscoveryRelays: []string{"wss://discover.example"},
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("add account: %v", err)
	}

	lists, err := c.SyncRelayLists(ctx, pub)
	if err != nil {
		t.Fatalf("sync relay lists (miss): %v", err)
	}
	if len(lists.Read)+len(lists.Write)+len(lists.Dm) != 0 {
		t.Fatalf("lists = %+v, want empty on a miss", lists)
	}
	if !pool.fetchedFrom("wss://discover.example") {
		t.Fatalf("discovery relay was not queried after the configured relays missed")
	}
}

// TestSyncRelayListsSkipsDiscoveryWhenFound asserts the discovery set stays out
// of the common case where the configured relays already carry both lists.
func TestSyncRelayListsSkipsDiscoveryWhenFound(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	key := nostr.SecretKey{17}
	pub := key.Public()
	pool.store(relayListEvent(t, key, [2]string{"wss://outbox.example", "write"}))
	dmEv := nostr.Event{
		Kind:      nostr.KindDMRelayList,
		CreatedAt: nostr.Now(),
		Tags:      nostr.Tags{{"relay", "wss://dm.example"}},
	}
	if err := dmEv.Sign(key); err != nil {
		t.Fatalf("sign dm relay list: %v", err)
	}
	pool.store(dmEv)

	c, err := New(Config{
		Pool:            pool,
		Store:           mem,
		Relays:          []string{"wss://config.example"},
		DiscoveryRelays: []string{"wss://discover.example"},
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("add account: %v", err)
	}
	lists, err := c.SyncRelayLists(ctx, pub)
	if err != nil {
		t.Fatalf("sync relay lists: %v", err)
	}
	assertRelaysEqual(t, lists.Write, []string{"wss://outbox.example"})
	assertRelaysEqual(t, lists.Dm, []string{"wss://dm.example"})
	if pool.fetchedFrom("wss://discover.example") {
		t.Fatalf("discovery relay was queried even though both lists were found")
	}
}

func TestPublishCommunityListUsesOutbox(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	key := nostr.SecretKey{12}
	pub := key.Public()
	pool.store(relayListEvent(t, key, [2]string{"wss://outbox.example", "write"}))

	c, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://config.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("add account: %v", err)
	}
	if _, err := c.CreateCommunity(pub, CommunityOptions{Relays: []string{"wss://community.example"}}); err != nil {
		t.Fatalf("create community: %v", err)
	}
	if err := c.PublishCommunityList(ctx, pub, nostr.Now()); err != nil {
		t.Fatalf("publish community list: %v", err)
	}
	for _, relay := range []string{"wss://config.example", "wss://outbox.example", "wss://community.example"} {
		if !pool.publishedTo(relay) {
			t.Errorf("community list was not published to %s", relay)
		}
	}
}

func TestSyncCommunityListFetchesFromOutbox(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	key := nostr.SecretKey{13}
	pub := key.Public()
	access, err := community.NewAccess(pub)
	if err != nil {
		t.Fatalf("new access: %v", err)
	}
	controlPK := [32]byte(access.ControlPK)
	fragment := communitylist.Fragment{
		Frags: 1,
		Entries: []communitylist.Entry{{
			CommunityID: access.Identity.ID,
			Current: communitylist.Snapshot{
				Owner:         [32]byte(access.Identity.Owner),
				OwnerSalt:     access.Identity.OwnerSalt,
				CommunityRoot: access.CommunityRoot,
				RootEpoch:     access.RootEpoch,
				ControlPK:     &controlPK,
				ControlRoot:   access.ControlRoot,
				Relays:        []string{"wss://community.example"},
			},
			AddedAt: 1_700_000_000,
		}},
	}
	ev, err := communitylist.EncodeEvent(fragment, 0, key, nostr.Now())
	if err != nil {
		t.Fatalf("encode list: %v", err)
	}
	pool.store(ev)
	pool.store(relayListEvent(t, key, [2]string{"wss://outbox.example", "write"}))

	c, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://config.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("add account: %v", err)
	}
	opened, err := c.SyncCommunityList(ctx, pub)
	if err != nil {
		t.Fatalf("sync community list: %v", err)
	}
	if len(opened) != 1 {
		t.Fatalf("opened %d sessions, want 1", len(opened))
	}
	if !pool.fetchedFrom("wss://outbox.example") {
		t.Errorf("community list was not fetched from the NIP-65 outbox")
	}
}

func TestSessionRelaysPersistAcrossRestore(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	key := nostr.SecretKey{14}
	pub := key.Public()

	c1, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://default.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c1.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("add account: %v", err)
	}
	created, err := c1.CreateCommunity(pub, CommunityOptions{Relays: []string{"wss://community.example"}})
	if err != nil {
		t.Fatalf("create community: %v", err)
	}

	// A fresh engine over the same store restores the session and its relays,
	// not the configured defaults.
	c2, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://default.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c2.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("add account: %v", err)
	}
	opened, err := c2.Restore(ctx)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if len(opened) != 1 {
		t.Fatalf("restored %d sessions, want 1", len(opened))
	}
	if got := opened[0].CommunityID(); got != created.CommunityID() {
		t.Fatalf("restored community %x, want %x", got, created.CommunityID())
	}
	assertRelaysEqual(t, opened[0].Relays(), []string{"wss://community.example"})
}

func TestSessionAdoptsMetadataRelays(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	key := nostr.SecretKey{15}
	pub := key.Public()

	c, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("add account: %v", err)
	}
	session, err := c.CreateCommunity(pub, CommunityOptions{Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("create community: %v", err)
	}
	if err := session.SetMetadata(ctx, community.Metadata{
		Name:   "Adopt",
		Relays: []string{"wss://community.example", "not-a-relay"},
	}, 1_700_000_000_000); err != nil {
		t.Fatalf("set metadata: %v", err)
	}
	assertRelaysEqual(t, session.Relays(), []string{"wss://relay.example", "wss://community.example"})
}

func assertRelaysEqual(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("relays = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("relays = %v, want %v", got, want)
		}
	}
}
