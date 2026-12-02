package client

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

func TestPublishProfilePublishesAndCaches(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	key := nostr.SecretKey{71}
	pub := key.Public()
	c, err := New(Config{Pool: pool, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("add account: %v", err)
	}
	sub := c.Subscribe()
	defer sub.Close()

	profile, err := c.PublishProfile(ctx, pub, ProfileDraft{
		Name:        " alice ",
		DisplayName: "Alice",
		About:       "hello",
		Picture:     "https://example/avatar.png",
		NIP05:       "alice@example.com",
	}, 1_700_000_000_500)
	if err != nil {
		t.Fatalf("PublishProfile: %v", err)
	}
	if profile.Name != "alice" || profile.DisplayName != "Alice" || profile.Bot {
		t.Fatalf("profile = %#v, want the trimmed draft", profile)
	}
	if profile.UpdatedAt != 1_700_000_000 {
		t.Fatalf("updated_at = %d, want 1700000000", profile.UpdatedAt)
	}

	ev := lastPublished(t, pool)
	if ev.Kind != nostr.KindProfileMetadata {
		t.Fatalf("kind = %d, want 0", ev.Kind)
	}
	if ev.CreatedAt != 1_700_000_000 {
		t.Fatalf("created_at = %d, want 1700000000", ev.CreatedAt)
	}
	if !ev.CheckID() || !ev.VerifySignature() {
		t.Fatal("profile event not validly signed")
	}
	var content map[string]string
	if err := json.Unmarshal([]byte(ev.Content), &content); err != nil {
		t.Fatalf("decode content: %v", err)
	}
	if content["name"] != "alice" || content["display_name"] != "Alice" ||
		content["about"] != "hello" || content["picture"] != "https://example/avatar.png" ||
		content["nip05"] != "alice@example.com" {
		t.Fatalf("content = %v", content)
	}

	// The new profile is cached, so the UI sees it without another relay hop.
	profiles, err := c.FetchProfiles(ctx, []nostr.PubKey{pub})
	if err != nil {
		t.Fatalf("FetchProfiles: %v", err)
	}
	if len(profiles) != 1 || profiles[0].DisplayName != "Alice" {
		t.Fatalf("profiles = %#v, want the published profile from cache", profiles)
	}
	select {
	case event := <-sub.Events():
		profilesEvent, ok := event.(ProfilesEvent)
		if !ok || len(profilesEvent.PubKeys) != 1 || profilesEvent.PubKeys[0] != pub {
			t.Fatalf("event = %#v, want ProfilesEvent for the account", event)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("publish announced no ProfilesEvent")
	}
}

func TestPublishProfilePreservesUnknownFields(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	key := nostr.SecretKey{72}
	pub := key.Public()

	// An existing profile carries fields this engine does not model and an
	// older name in the same second as the edit time.
	pool.store(profileEventContent(t, key,
		`{"name":"old","banner":"https://example/banner.png","lud16":"alice@ln.example","bot":true}`,
		nostr.Timestamp(1_700_000_000)))

	c, err := New(Config{Pool: pool, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("add account: %v", err)
	}

	profile, err := c.PublishProfile(ctx, pub, ProfileDraft{Name: "new"}, 1_700_000_000_100)
	if err != nil {
		t.Fatalf("PublishProfile: %v", err)
	}
	// The same-second edit must still replace the older event.
	if profile.UpdatedAt != 1_700_000_001 {
		t.Fatalf("updated_at = %d, want 1700000001", profile.UpdatedAt)
	}

	ev := lastPublished(t, pool)
	if ev.CreatedAt != 1_700_000_001 {
		t.Fatalf("created_at = %d, want 1700000001", ev.CreatedAt)
	}
	var content map[string]any
	if err := json.Unmarshal([]byte(ev.Content), &content); err != nil {
		t.Fatalf("decode content: %v", err)
	}
	if content["name"] != "new" {
		t.Fatalf("name = %v, want new", content["name"])
	}
	if content["banner"] != "https://example/banner.png" || content["lud16"] != "alice@ln.example" {
		t.Fatalf("unknown fields dropped: %v", content)
	}
	// A draft without the bot flag clears it, like any other absent field.
	if _, ok := content["bot"]; ok {
		t.Fatalf("bot kept = %v, want cleared", content["bot"])
	}
}

func TestPublishProfileClearsEmptyFields(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	key := nostr.SecretKey{73}
	pub := key.Public()
	pool.store(profileEvent(t, key, map[string]string{
		"name": "alice", "about": "bio", "picture": "https://example/old.png",
	}, nostr.Timestamp(10)))

	c, err := New(Config{Pool: pool, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("add account: %v", err)
	}

	if _, err := c.PublishProfile(ctx, pub, ProfileDraft{Name: "alice"}, 0); err != nil {
		t.Fatalf("PublishProfile: %v", err)
	}
	var content map[string]any
	if err := json.Unmarshal([]byte(lastPublished(t, pool).Content), &content); err != nil {
		t.Fatalf("decode content: %v", err)
	}
	if content["name"] != "alice" {
		t.Fatalf("name = %v, want alice", content["name"])
	}
	for _, key := range []string{"about", "picture"} {
		if _, ok := content[key]; ok {
			t.Fatalf("%s kept = %v, want cleared", key, content[key])
		}
	}
}

func TestPublishProfileMergesCachedContentWhenRelaysUnreadable(t *testing.T) {
	ctx := context.Background()
	key := nostr.SecretKey{75}
	pub := key.Public()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })

	// Resolve the profile once so its full kind-0 content is also persisted.
	pool := newFakePool()
	pool.store(profileEventContent(t, key,
		`{"name":"old","banner":"https://example/banner.png","lud16":"alice@ln.example"}`,
		nostr.Timestamp(10)))
	first, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if profiles, err := first.FetchProfiles(ctx, []nostr.PubKey{pub}); err != nil || len(profiles) != 1 {
		t.Fatalf("FetchProfiles = %#v, %v", profiles, err)
	}

	// A fresh client whose relays know nothing (an offline start, or relays that
	// stayed silent past the merge deadline) must still preserve the content it
	// last resolved, not publish the draft alone.
	offline := newFakePool()
	c, err := New(Config{Pool: offline, Store: mem, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("add account: %v", err)
	}

	if _, err := c.PublishProfile(ctx, pub, ProfileDraft{Name: "new"}, 0); err != nil {
		t.Fatalf("PublishProfile: %v", err)
	}
	content := decodeTestContent(t, lastPublished(t, offline).Content)
	if content["name"] != "new" ||
		content["banner"] != "https://example/banner.png" ||
		content["lud16"] != "alice@ln.example" {
		t.Fatalf("persisted content not merged: %v", content)
	}

	// The published content itself is now the fallback, so a further edit works
	// even if every relay stays silent.
	offline.mu.Lock()
	offline.stored = nil
	offline.mu.Unlock()
	if _, err := c.PublishProfile(ctx, pub, ProfileDraft{Name: "newer"}, 0); err != nil {
		t.Fatalf("PublishProfile second edit: %v", err)
	}
	content = decodeTestContent(t, lastPublished(t, offline).Content)
	if content["name"] != "newer" ||
		content["banner"] != "https://example/banner.png" ||
		content["lud16"] != "alice@ln.example" {
		t.Fatalf("in-memory content not merged: %v", content)
	}
}

func decodeTestContent(t *testing.T, content string) map[string]any {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal([]byte(content), &fields); err != nil {
		t.Fatalf("decode content: %v", err)
	}
	return fields
}

func TestPublishProfileRequiresAccountAndPool(t *testing.T) {
	ctx := context.Background()
	key := nostr.SecretKey{74}

	noPool, err := New(Config{})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := noPool.PublishProfile(ctx, key.Public(), ProfileDraft{}, 0); !errors.Is(err, ErrNoPool) {
		t.Fatalf("no pool err = %v, want ErrNoPool", err)
	}

	pool := newFakePool()
	c, err := New(Config{Pool: pool, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.PublishProfile(ctx, key.Public(), ProfileDraft{}, 0); !errors.Is(err, ErrNoAccount) {
		t.Fatalf("no account err = %v, want ErrNoAccount", err)
	}
}

// TestPublishProfileReachesCommunityRelays covers the publish target set: the
// profile update must reach the open community's relays as well as the account's
// configured outbox, so members can resolve the new name/avatar there without a
// per-author outbox lookup.
func TestPublishProfileReachesCommunityRelays(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	key := nostr.SecretKey{73}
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

	if _, err := c.PublishProfile(ctx, pub, ProfileDraft{Name: "alice"}, 1_700_000_000_000); err != nil {
		t.Fatalf("PublishProfile: %v", err)
	}
	for _, relay := range []string{"wss://outbox.example", "wss://community.example"} {
		if !pool.publishedTo(relay) {
			t.Errorf("profile was not published to %s", relay)
		}
	}
}
