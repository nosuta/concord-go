package client

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/communitylist"
	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

// TestCommunityListReadsStockRelays covers CORD-02 §8: the Community List is
// read from the member's own relays *and* the stock dictionary relays. After
// adopting a remote NIP-65 list the configured relays can be only that write
// set, so the stock relays are what keep the memberships reachable.
func TestCommunityListReadsStockRelays(t *testing.T) {
	pool := newFakePool()
	c, err := New(Config{
		Pool:   pool,
		Store:  store.NewMemStore(),
		Relays: []string{"wss://write.example"},
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	sk := nostr.Generate()
	if _, err := c.AddAccount(sk); err != nil {
		t.Fatalf("AddAccount: %v", err)
	}
	keyer, ok := c.accountSigner(sk.Public())
	if !ok {
		t.Fatal("no signer for the account")
	}
	if _, err := c.fetchCommunityList(context.Background(), sk.Public(), keyer); err != nil {
		t.Fatalf("fetchCommunityList: %v", err)
	}
	pool.mu.Lock()
	fetches := make([][]string, len(pool.fetchURLs))
	for i, urls := range pool.fetchURLs {
		fetches[i] = append([]string(nil), urls...)
	}
	pool.mu.Unlock()
	if len(fetches) < 2 {
		t.Fatalf("got %d fetches, want a NIP-65 lookup and a list fetch", len(fetches))
	}
	// Both the cold NIP-65 discovery and the Community List read must include
	// the stock relays; otherwise a stale outbox burns the sync's whole budget.
	for i, urls := range fetches {
		seen := map[string]bool{}
		for _, url := range urls {
			seen[url] = true
		}
		for _, stock := range invite.StockRelays {
			if !seen[stock] {
				t.Errorf("fetch[%d] relays %v missing stock relay %s", i, urls, stock)
			}
		}
	}
}

func TestPublishCommunityListRoundTrip(t *testing.T) {
	pool := newFakePool()
	publisherStore := store.NewMemStore()
	t.Cleanup(func() { _ = publisherStore.Close() })
	ctx := context.Background()

	key := nostr.SecretKey{8}
	pub := key.Public()

	publisher, err := New(Config{Pool: pool, Store: publisherStore, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new publisher: %v", err)
	}
	if _, err := publisher.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("add external account: %v", err)
	}
	session, err := publisher.CreateCommunity(pub, CommunityOptions{Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("create community: %v", err)
	}
	channel, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "secret", Private: true}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create channel: %v", err)
	}
	if err := publisher.PublishCommunityList(ctx, pub, nostr.Now()); err != nil {
		t.Fatalf("publish community list: %v", err)
	}

	// A fresh device with the same key and an empty store learns the
	// membership from the published list alone.
	freshStore := store.NewMemStore()
	t.Cleanup(func() { _ = freshStore.Close() })
	fresh, err := New(Config{Pool: pool, Store: freshStore, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new fresh client: %v", err)
	}
	if _, err := fresh.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("add external account: %v", err)
	}
	opened, err := fresh.SyncCommunityList(ctx, pub)
	if err != nil {
		t.Fatalf("sync community list: %v", err)
	}
	if len(opened) != 1 {
		t.Fatalf("opened %d sessions, want 1", len(opened))
	}
	if got := opened[0].CommunityID(); got != session.CommunityID() {
		t.Fatalf("adopted community %x, want %x", got, session.CommunityID())
	}
	var found bool
	for _, ch := range opened[0].Channels() {
		if ch.ID == channel.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("private channel %x not restored from the list", channel.ID)
	}
}

func TestSyncCommunityListAdoptsRelaysForOpenSession(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })

	key := nostr.SecretKey{9}
	pub := key.Public()
	access, err := community.NewAccess(pub)
	if err != nil {
		t.Fatalf("new access: %v", err)
	}
	controlPK := [32]byte(access.ControlPK)
	snapshot := communitylist.Snapshot{
		Owner:         [32]byte(access.Identity.Owner),
		OwnerSalt:     access.Identity.OwnerSalt,
		CommunityRoot: access.CommunityRoot,
		RootEpoch:     access.RootEpoch,
		ControlPK:     &controlPK,
		ControlRoot:   access.ControlRoot,
		Relays:        []string{"wss://community.example"},
		Name:          "Remote",
	}
	fragment := communitylist.Fragment{
		Frags: 1,
		Entries: []communitylist.Entry{{
			CommunityID: access.Identity.ID,
			Current:     snapshot,
			AddedAt:     1_700_000_000,
		}},
	}
	ev, err := communitylist.EncodeEvent(fragment, 0, key, nostr.Now())
	if err != nil {
		t.Fatalf("encode list: %v", err)
	}
	pool.store(ev)

	// The session is opened first with the configured relays only, as Restore
	// does when no community relays were persisted yet.
	c, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://configured.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("add external account: %v", err)
	}
	session, err := c.OpenSession(pub, access)
	if err != nil {
		t.Fatalf("open session: %v", err)
	}
	if containsRelay(session.Relays(), "wss://community.example") {
		t.Fatalf("session relays already include the community relay: %v", session.Relays())
	}

	// Syncing the Community List must point the existing session at the
	// community's relays, not open a second session.
	opened, err := c.SyncCommunityList(context.Background(), pub)
	if err != nil {
		t.Fatalf("sync community list: %v", err)
	}
	if len(opened) != 0 {
		t.Fatalf("opened %d sessions, want 0 (already open)", len(opened))
	}
	if !containsRelay(session.Relays(), "wss://community.example") {
		t.Fatalf("session relays = %v, want the community relay adopted", session.Relays())
	}
	if !containsRelay(session.Relays(), "wss://configured.example") {
		t.Fatalf("session relays = %v, want the configured relay kept", session.Relays())
	}
	// The list entry's name is seeded so the UI can show it before the Control
	// Plane is folded, and persisted for the next restore.
	if meta, ok := session.Metadata(); !ok || meta.Name != "Remote" {
		t.Fatalf("metadata = %#v, %v; want the seeded name Remote", meta, ok)
	}
	// A fresh client over the same store restores the persisted name hint.
	fresh, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://configured.example"}})
	if err != nil {
		t.Fatalf("new fresh client: %v", err)
	}
	if _, err := fresh.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("add fresh account: %v", err)
	}
	freshOpened, err := fresh.Restore(context.Background())
	if err != nil {
		t.Fatalf("fresh restore: %v", err)
	}
	if len(freshOpened) != 1 {
		t.Fatalf("fresh restore opened %d sessions, want 1", len(freshOpened))
	}
	if meta, ok := freshOpened[0].Metadata(); !ok || meta.Name != "Remote" {
		t.Fatalf("restored metadata = %#v, %v; want the persisted name Remote", meta, ok)
	}
}

// TestPublishCommunityListPreservesCustom guards the CORD-02 §8 round-trip:
// republishing a membership this client reconstructs from a session must not
// drop the entry, snapshot, channel, or list-level custom fields another
// client wrote.
func TestPublishCommunityListPreservesCustom(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	key := nostr.SecretKey{6}
	pub := key.Public()
	access, err := community.NewAccess(pub)
	if err != nil {
		t.Fatalf("new access: %v", err)
	}
	controlPK := [32]byte(access.ControlPK)
	channelID := [32]byte{0x11}
	remote := communitylist.Fragment{
		Frags:  1,
		Custom: map[string]json.RawMessage{"listnote": json.RawMessage(`"keep"`)},
		Entries: []communitylist.Entry{{
			CommunityID: access.Identity.ID,
			Current: communitylist.Snapshot{
				Owner:         [32]byte(access.Identity.Owner),
				OwnerSalt:     access.Identity.OwnerSalt,
				CommunityRoot: access.CommunityRoot,
				RootEpoch:     access.RootEpoch,
				ControlPK:     &controlPK,
				ControlRoot:   access.ControlRoot,
				Relays:        []string{"wss://relay.example"},
				Name:          "remote",
				Custom:        map[string]json.RawMessage{"held_roots": json.RawMessage(`[{"epoch":0}]`)},
				Channels: []communitylist.Channel{{
					ID:     channelID,
					Key:    [32]byte{0x22},
					Epoch:  1,
					Name:   "secret",
					Custom: map[string]json.RawMessage{"armada.git": json.RawMessage(`{"repositories":[]}`)},
				}},
			},
			AddedAt: 1_700_000_000,
			Custom:  map[string]json.RawMessage{"invite_ref": json.RawMessage(`"naddr1keep"`)},
		}},
	}
	ev, err := communitylist.EncodeEvent(remote, 0, key, nostr.Now())
	if err != nil {
		t.Fatalf("encode list: %v", err)
	}
	pool.store(ev)

	c, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("add account: %v", err)
	}
	if _, err := c.SyncCommunityList(ctx, pub); err != nil {
		t.Fatalf("sync community list: %v", err)
	}

	before := pool.publishedCount()
	if err := c.PublishCommunityList(ctx, pub, nostr.Now()); err != nil {
		t.Fatalf("publish community list: %v", err)
	}

	pool.mu.Lock()
	published := append([]nostr.Event(nil), pool.published[before:]...)
	pool.mu.Unlock()
	if len(published) == 0 {
		t.Fatalf("publish community list published nothing")
	}
	var sawEntry, sawFrag, sawChannel bool
	for _, pe := range published {
		frag, _, err := communitylist.OpenEvent(pe, key)
		if err != nil {
			continue
		}
		if string(frag.Custom["listnote"]) == `"keep"` {
			sawFrag = true
		}
		for _, e := range frag.Entries {
			if e.CommunityID != access.Identity.ID {
				continue
			}
			sawEntry = true
			if got := string(e.Custom["invite_ref"]); got != `"naddr1keep"` {
				t.Errorf("entry invite_ref = %q, want preserved", got)
			}
			if got := string(e.Current.Custom["held_roots"]); got != `[{"epoch":0}]` {
				t.Errorf("snapshot held_roots = %q, want preserved", got)
			}
			for _, ch := range e.Current.Channels {
				if ch.ID == channelID && string(ch.Custom["armada.git"]) == `{"repositories":[]}` {
					sawChannel = true
				}
			}
		}
	}
	if !sawEntry || !sawFrag || !sawChannel {
		t.Fatalf("custom not fully preserved: entry=%v frag=%v channel=%v", sawEntry, sawFrag, sawChannel)
	}
}

func containsRelay(relays []string, want string) bool {
	for _, relay := range relays {
		if relay == want {
			return true
		}
	}
	return false
}

func TestSyncCommunityListAdoptsMembership(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })

	key := nostr.SecretKey{7}
	pub := key.Public()
	access, err := community.NewAccess(pub)
	if err != nil {
		t.Fatalf("new access: %v", err)
	}

	// A community list fragment, as another client of the same key would
	// have published it.
	controlPK := [32]byte(access.ControlPK)
	snapshot := communitylist.Snapshot{
		Owner:         [32]byte(access.Identity.Owner),
		OwnerSalt:     access.Identity.OwnerSalt,
		CommunityRoot: access.CommunityRoot,
		RootEpoch:     access.RootEpoch,
		ControlPK:     &controlPK,
		ControlRoot:   access.ControlRoot,
		Relays:        []string{"wss://relay.example"},
		Name:          "remote",
	}
	fragment := communitylist.Fragment{
		Frags: 1,
		Entries: []communitylist.Entry{{
			CommunityID: access.Identity.ID,
			Current:     snapshot,
			AddedAt:     1_700_000_000,
		}},
	}
	ev, err := communitylist.EncodeEvent(fragment, 0, key, nostr.Now())
	if err != nil {
		t.Fatalf("encode list: %v", err)
	}
	pool.store(ev)

	c, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("add external account: %v", err)
	}
	opened, err := c.SyncCommunityList(context.Background(), pub)
	if err != nil {
		t.Fatalf("sync community list: %v", err)
	}
	if len(opened) != 1 {
		t.Fatalf("opened %d sessions, want 1", len(opened))
	}
	if got := opened[0].CommunityID(); got != access.Identity.ID {
		t.Fatalf("adopted community %x, want %x", got, access.Identity.ID)
	}
	if _, ok := opened[0].Metadata(); !ok {
		// Metadata only exists after a control edition is folded; a bare
		// membership still opens, so this is informational only.
		t.Logf("no metadata yet (expected for a bare membership)")
	}
}
