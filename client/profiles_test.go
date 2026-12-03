package client

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

// relayPool is a URL-indexed fake relay set, so a test can model a profile that
// lives only on the author's outbox while the relay list is on the community
// relay. The shared fakePool ignores relay URLs and cannot express that.
type relayPool struct {
	mu      sync.Mutex
	byURL   map[string][]nostr.Event
	fetched [][]string
}

func newRelayPool() *relayPool { return &relayPool{byURL: map[string][]nostr.Event{}} }

func (p *relayPool) add(url string, events ...nostr.Event) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.byURL[url] = append(p.byURL[url], events...)
}

func (p *relayPool) SubscribeMany(context.Context, []string, nostr.Filter, nostr.SubscriptionOptions) chan nostr.RelayEvent {
	ch := make(chan nostr.RelayEvent)
	close(ch)
	return ch
}

func (p *relayPool) PublishMany(context.Context, []string, nostr.Event) chan nostr.PublishResult {
	out := make(chan nostr.PublishResult)
	close(out)
	return out
}

func (p *relayPool) FetchMany(ctx context.Context, urls []string, filter nostr.Filter, _ nostr.SubscriptionOptions) chan nostr.RelayEvent {
	p.mu.Lock()
	p.fetched = append(p.fetched, append([]string(nil), urls...))
	var events []nostr.Event
	for _, url := range urls {
		events = append(events, p.byURL[url]...)
	}
	p.mu.Unlock()

	out := make(chan nostr.RelayEvent)
	go func() {
		defer close(out)
		for _, evt := range events {
			if !filter.Matches(evt) {
				continue
			}
			select {
			case out <- nostr.RelayEvent{Event: evt}:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out
}

func (p *relayPool) fetchedFrom(relay string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, urls := range p.fetched {
		for _, url := range urls {
			if url == relay {
				return true
			}
		}
	}
	return false
}

// profileEvent builds and signs a kind-0 metadata event.
func profileEvent(t *testing.T, sk nostr.SecretKey, fields map[string]string, createdAt nostr.Timestamp) nostr.Event {
	t.Helper()
	content, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("marshal profile: %v", err)
	}
	ev := nostr.Event{Kind: nostr.KindProfileMetadata, CreatedAt: createdAt, Content: string(content)}
	if err := ev.Sign(sk); err != nil {
		t.Fatalf("sign profile: %v", err)
	}
	return ev
}

func TestFetchProfilesParsesNewest(t *testing.T) {
	pool := newFakePool()
	ctx := context.Background()

	alice := nostr.SecretKey{21}
	bob := nostr.SecretKey{22}
	pool.store(
		profileEvent(t, alice, map[string]string{"name": "alice-old"}, nostr.Timestamp(100)),
		profileEvent(t, alice, map[string]string{
			"name":         "alice",
			"display_name": "Alice A",
			"about":        "hi",
			"picture":      "https://example.com/a.png",
			"nip05":        "alice@example.com",
		}, nostr.Timestamp(200)),
		profileEvent(t, bob, map[string]string{"name": "bob"}, nostr.Timestamp(150)),
	)

	c, err := New(Config{Pool: pool, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}

	profiles, err := c.FetchProfiles(ctx, []nostr.PubKey{alice.Public(), bob.Public(), alice.Public()})
	if err != nil {
		t.Fatalf("fetch profiles: %v", err)
	}
	if len(profiles) != 2 {
		t.Fatalf("profiles = %d, want 2", len(profiles))
	}

	byKey := map[nostr.PubKey]Profile{}
	for _, p := range profiles {
		byKey[p.PubKey] = p
	}
	got := byKey[alice.Public()]
	if got.Name != "alice" || got.DisplayName != "Alice A" || got.Picture != "https://example.com/a.png" {
		t.Fatalf("alice profile = %#v", got)
	}
	if got.Label() != "Alice A" {
		t.Fatalf("alice label = %q, want display name", got.Label())
	}
	if byKey[bob.Public()].Label() != "bob" {
		t.Fatalf("bob label = %q", byKey[bob.Public()].Label())
	}
}

// TestProfileCacheDropsRawForOtherAuthors guards the Web heap: a cached
// profile keeps the full kind-0 JSON only when the client owns the key and may
// republish it. Other authors' raw bodies would double every profile's memory.
func TestProfileCacheDropsRawForOtherAuthors(t *testing.T) {
	pool := newFakePool()
	ctx := context.Background()
	me := nostr.SecretKey{30}
	other := nostr.SecretKey{31}
	pool.store(
		profileEvent(t, me, map[string]string{"name": "me", "about": "my bio"}, nostr.Timestamp(10)),
		profileEvent(t, other, map[string]string{"name": "other", "about": "their bio"}, nostr.Timestamp(10)),
	)
	c, err := New(Config{Pool: pool, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddAccount(me); err != nil {
		t.Fatalf("add account: %v", err)
	}
	if _, err := c.FetchProfiles(ctx, []nostr.PubKey{me.Public(), other.Public()}); err != nil {
		t.Fatalf("fetch profiles: %v", err)
	}
	c.profileMu.Lock()
	mine := c.profileCache[me.Public()].profile.raw
	theirs := c.profileCache[other.Public()].profile.raw
	c.profileMu.Unlock()
	if mine == "" {
		t.Error("own account lost the raw profile body needed for republishing")
	}
	if theirs != "" {
		t.Error("other author retained the raw profile body")
	}
}

// profileEventContent builds and signs a kind-0 metadata event from a raw JSON
// body, so a test can use non-string fields (e.g. the NIP-24 "bot" flag).
func profileEventContent(t *testing.T, sk nostr.SecretKey, content string, createdAt nostr.Timestamp) nostr.Event {
	t.Helper()
	ev := nostr.Event{Kind: nostr.KindProfileMetadata, CreatedAt: createdAt, Content: content}
	if err := ev.Sign(sk); err != nil {
		t.Fatalf("sign profile: %v", err)
	}
	return ev
}

func TestFetchProfilesParsesBotFlag(t *testing.T) {
	pool := newFakePool()
	ctx := context.Background()

	robot := nostr.SecretKey{28}
	human := nostr.SecretKey{29}
	pool.store(
		profileEventContent(t, robot, `{"name":"helper","bot":true}`, nostr.Timestamp(10)),
		profileEventContent(t, human, `{"name":"alice","bot":false}`, nostr.Timestamp(10)),
	)

	c, err := New(Config{Pool: pool, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}

	profiles, err := c.FetchProfiles(ctx, []nostr.PubKey{robot.Public(), human.Public()})
	if err != nil {
		t.Fatalf("fetch profiles: %v", err)
	}
	byKey := map[nostr.PubKey]Profile{}
	for _, p := range profiles {
		byKey[p.PubKey] = p
	}
	if !byKey[robot.Public()].Bot {
		t.Fatalf("robot bot = false, want true")
	}
	if byKey[human.Public()].Bot {
		t.Fatalf("human bot = true, want false")
	}
}

func TestFetchProfilesIgnoresForgedEvent(t *testing.T) {
	pool := newFakePool()
	ctx := context.Background()
	key := nostr.SecretKey{23}

	forged := profileEvent(t, key, map[string]string{"name": "honest"}, nostr.Timestamp(10))
	forged.Content = `{"name":"forged"}`
	pool.store(forged)

	c, err := New(Config{Pool: pool, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	profiles, err := c.FetchProfiles(ctx, []nostr.PubKey{key.Public()})
	if err != nil {
		t.Fatalf("fetch profiles: %v", err)
	}
	if len(profiles) != 0 {
		t.Fatalf("profiles = %#v, want none for a forged event", profiles)
	}
}

func TestFetchProfilesCaches(t *testing.T) {
	pool := newFakePool()
	ctx := context.Background()
	key := nostr.SecretKey{24}
	pool.store(profileEvent(t, key, map[string]string{"name": "cached"}, nostr.Timestamp(10)))

	c, err := New(Config{Pool: pool, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.FetchProfiles(ctx, []nostr.PubKey{key.Public()}); err != nil {
		t.Fatalf("first fetch: %v", err)
	}
	pool.mu.Lock()
	first := len(pool.fetchURLs)
	pool.mu.Unlock()

	profiles, err := c.FetchProfiles(ctx, []nostr.PubKey{key.Public()})
	if err != nil {
		t.Fatalf("second fetch: %v", err)
	}
	if len(profiles) != 1 || profiles[0].Name != "cached" {
		t.Fatalf("cached profiles = %#v", profiles)
	}
	pool.mu.Lock()
	second := len(pool.fetchURLs)
	pool.mu.Unlock()
	if second != first {
		t.Fatalf("second fetch queried relays: %d -> %d", first, second)
	}
}

func TestFetchProfilesCachesMiss(t *testing.T) {
	pool := newFakePool()
	ctx := context.Background()
	key := nostr.SecretKey{27}

	c, err := New(Config{Pool: pool, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if profiles, err := c.FetchProfiles(ctx, []nostr.PubKey{key.Public()}); err != nil || len(profiles) != 0 {
		t.Fatalf("first fetch = %#v, %v; want none", profiles, err)
	}
	pool.mu.Lock()
	first := len(pool.fetchURLs)
	pool.mu.Unlock()

	if profiles, err := c.FetchProfiles(ctx, []nostr.PubKey{key.Public()}); err != nil || len(profiles) != 0 {
		t.Fatalf("second fetch = %#v, %v; want none", profiles, err)
	}
	pool.mu.Lock()
	second := len(pool.fetchURLs)
	pool.mu.Unlock()
	if second != first {
		t.Fatalf("miss was re-fetched: %d -> %d", first, second)
	}
}

func TestSessionFetchProfilesUsesSessionRelays(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()
	owner := nostr.SecretKey{25}
	other := nostr.SecretKey{26}
	pool.store(profileEvent(t, other, map[string]string{"name": "other"}, nostr.Timestamp(10)))

	c, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://config.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	pub, err := c.AddAccount(owner)
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	session, err := c.CreateCommunity(pub, CommunityOptions{Relays: []string{"wss://community.example"}})
	if err != nil {
		t.Fatalf("create community: %v", err)
	}

	profiles, err := session.FetchProfiles(ctx, []nostr.PubKey{other.Public()})
	if err != nil {
		t.Fatalf("session fetch profiles: %v", err)
	}
	if len(profiles) != 1 || profiles[0].Name != "other" {
		t.Fatalf("profiles = %#v", profiles)
	}
	if !pool.fetchedFrom("wss://community.example") {
		t.Fatalf("profile fetch did not use the session relay")
	}
}

// storeOutboxProfile puts an author's kind-10002 on the community relay and
// their kind-0 only on the outbox it names, so a lookup only succeeds after the
// second hop.
func storeOutboxProfile(t *testing.T, pool *relayPool, key nostr.SecretKey) {
	t.Helper()
	pool.add(
		"wss://community.example",
		relayListEvent(t, key, [2]string{"wss://outbox.example", "write"}),
	)
	pool.add(
		"wss://outbox.example",
		profileEvent(t, key, map[string]string{"name": "outboxed"}, nostr.Timestamp(10)),
	)
}

func TestFetchProfilesResolvesOwnProfileFromOutbox(t *testing.T) {
	pool := newRelayPool()
	ctx := context.Background()
	key := nostr.SecretKey{33}
	storeOutboxProfile(t, pool, key)

	c, err := New(Config{Pool: pool, Relays: []string{"wss://community.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddExternalAccount(key.Public(), externalSigner{sk: key}); err != nil {
		t.Fatalf("add account: %v", err)
	}

	// The client's own metadata is resolved from its outbox too: the profile
	// editor republishes what it loads, so a miss here could clear fields the
	// user cannot see.
	profiles, err := c.FetchProfiles(ctx, []nostr.PubKey{key.Public()})
	if err != nil {
		t.Fatalf("fetch profiles: %v", err)
	}
	if len(profiles) != 1 || profiles[0].Name != "outboxed" {
		t.Fatalf("profiles = %#v, want the own outbox profile", profiles)
	}
	if !pool.fetchedFrom("wss://outbox.example") {
		t.Fatalf("own outbox was not queried")
	}
}

// TestFetchProfilesPersistsAndRestores covers the L2 profile cache: a fetched
// snapshot survives into a new client over the same store, so a restart paints
// names without a relay round-trip.
func TestFetchProfilesPersistsAndRestores(t *testing.T) {
	ctx := context.Background()
	key := nostr.SecretKey{41}
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })

	pool := newFakePool()
	pool.store(profileEvent(t, key, map[string]string{"name": "persisted"}, nostr.Timestamp(10)))

	c, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.FetchProfiles(ctx, []nostr.PubKey{key.Public()}); err != nil {
		t.Fatalf("first fetch: %v", err)
	}
	pool.mu.Lock()
	first := len(pool.fetchURLs)
	pool.mu.Unlock()
	if first == 0 {
		t.Fatalf("first fetch did not query relays")
	}

	// A second client over the same store models a restart: the persisted
	// snapshot is served immediately, with no relay query.
	restarted, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new restarted client: %v", err)
	}
	profiles, err := restarted.FetchProfiles(ctx, []nostr.PubKey{key.Public()})
	if err != nil {
		t.Fatalf("restored fetch: %v", err)
	}
	if len(profiles) != 1 || profiles[0].Name != "persisted" {
		t.Fatalf("restored profiles = %#v, want the persisted snapshot", profiles)
	}
	pool.mu.Lock()
	second := len(pool.fetchURLs)
	pool.mu.Unlock()
	if second != first {
		t.Fatalf("restored fetch queried relays: %d -> %d", first, second)
	}
}

// TestFetchProfilesRefreshesStaleInBackground covers the lazy update: a stale
// persisted snapshot is served immediately, then refreshed in the background
// and announced with a ProfilesEvent.
func TestFetchProfilesRefreshesStaleInBackground(t *testing.T) {
	ctx := context.Background()
	key := nostr.SecretKey{42}
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })

	stale := encodeProfileRecord(profileCacheEntry{
		profile: Profile{PubKey: key.Public(), Name: "old"},
		at:      time.Now().Add(-2 * profileTTL),
	})
	raw, err := json.Marshal(stale)
	if err != nil {
		t.Fatalf("marshal stale: %v", err)
	}
	if err := mem.PutBlob(ctx, profileBlobKey(key.Public()), raw); err != nil {
		t.Fatalf("seed stale snapshot: %v", err)
	}

	pool := newFakePool()
	pool.store(profileEvent(t, key, map[string]string{"name": "new"}, nostr.Timestamp(20)))

	c, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	sub := c.Subscribe()
	defer sub.Close()

	profiles, err := c.FetchProfiles(ctx, []nostr.PubKey{key.Public()})
	if err != nil {
		t.Fatalf("first fetch: %v", err)
	}
	if len(profiles) != 1 || profiles[0].Name != "old" {
		t.Fatalf("first fetch = %#v, want the stale snapshot served immediately", profiles)
	}

	select {
	case ev := <-sub.Events():
		profilesEvent, ok := ev.(ProfilesEvent)
		if !ok {
			t.Fatalf("event = %T, want ProfilesEvent", ev)
		}
		if len(profilesEvent.PubKeys) != 1 || profilesEvent.PubKeys[0] != key.Public() {
			t.Fatalf("ProfilesEvent keys = %v, want [%s]", profilesEvent.PubKeys, key.Public())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("background refresh published no ProfilesEvent")
	}

	profiles, err = c.FetchProfiles(ctx, []nostr.PubKey{key.Public()})
	if err != nil {
		t.Fatalf("second fetch: %v", err)
	}
	if len(profiles) != 1 || profiles[0].Name != "new" {
		t.Fatalf("second fetch = %#v, want the refreshed profile", profiles)
	}
}
