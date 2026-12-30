package client

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// warmupFixture publishes a community with one public channel and some chat
// messages, then returns a fresh client (empty store, same account) that has
// not yet learned anything — the fresh-device case the warm-up exists for.
func warmupFixture(t *testing.T, messages int) (*Client, nostr.SecretKey, *Session, *store.MemStore) {
	t.Helper()
	ctx := context.Background()
	pool := newFakePool()
	publisherStore := store.NewMemStore()
	t.Cleanup(func() { _ = publisherStore.Close() })

	key := nostr.SecretKey{8}
	pub := key.Public()
	publisher, err := New(Config{Pool: pool, Store: publisherStore, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new publisher: %v", err)
	}
	if _, err := publisher.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("add account: %v", err)
	}
	session, err := publisher.CreateCommunity(pub, CommunityOptions{Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("create community: %v", err)
	}
	channel, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "general"}, wire.Millis(1_700_000_000_000))
	if err != nil {
		t.Fatalf("create channel: %v", err)
	}
	for i := 0; i < messages; i++ {
		if _, err := session.SendMessage(ctx, channel.ID, "hi", wire.Millis(1_700_000_001_000+int64(i))); err != nil {
			t.Fatalf("send: %v", err)
		}
	}
	if err := publisher.PublishCommunityList(ctx, pub, nostr.Now()); err != nil {
		t.Fatalf("publish list: %v", err)
	}

	freshStore := store.NewMemStore()
	t.Cleanup(func() { _ = freshStore.Close() })
	fresh, err := New(Config{Pool: pool, Store: freshStore, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new fresh: %v", err)
	}
	if _, err := fresh.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("fresh add account: %v", err)
	}
	return fresh, key, session, freshStore
}

// controlScope returns the session's real Control Plane scope.
func controlScope(t *testing.T, s *Session) planeScope {
	t.Helper()
	scopes, err := s.scopes()
	if err != nil {
		t.Fatalf("scopes: %v", err)
	}
	for _, sc := range scopes {
		if sc.plane == community.PlaneControl && !sc.dissolved && !sc.rekey {
			return sc
		}
	}
	t.Fatal("no control scope")
	return planeScope{}
}

// TestWarmupCommunitiesSweepsStateAndChannels proves P2-A: a fresh device that
// never navigated anywhere learns its memberships from the Community List,
// sweeps and folds their state planes (persisting the opened-rumor cache P0-B
// reads), and pulls each channel's newest page into the store.
func TestWarmupCommunitiesSweepsStateAndChannels(t *testing.T) {
	ctx := context.Background()
	const messages = 3
	fresh, key, publisherSession, freshStore := warmupFixture(t, messages)
	pub := key.Public()

	result, err := fresh.WarmupCommunities(ctx, pub, WarmupOptions{})
	if err != nil {
		t.Fatalf("warmup: %v", err)
	}
	if result.Communities != 1 {
		t.Fatalf("communities = %d, want 1", result.Communities)
	}
	if result.Channels != 1 {
		t.Fatalf("channels = %d, want 1", result.Channels)
	}
	if result.Messages != messages {
		t.Fatalf("messages = %d, want %d", result.Messages, messages)
	}

	session, ok := fresh.Session(publisherSession.CommunityID())
	if !ok {
		t.Fatal("warmup did not open the membership")
	}
	if got := len(session.ActiveChannels()); got != 1 {
		t.Fatalf("folded channels = %d, want 1", got)
	}
	control := controlScope(t, session)
	rows, err := freshStore.QueryScopes(ctx, []store.ScopeQuery{{Scope: session.scope(control.address), Query: store.Query{}}})
	if err != nil {
		t.Fatalf("query warmed rumors: %v", err)
	}
	cached := 0
	for _, row := range rows[0] {
		if row.HasRumor {
			cached++
		}
	}
	if cached == 0 {
		t.Fatal("warmup did not cache any control rumors in the store")
	}

	// A second client over the same store restores and loads the community
	// entirely from disk: the warm-up made it real locally.
	reopened, err := New(Config{Pool: newFakePool(), Store: freshStore})
	if err != nil {
		t.Fatalf("new reopened: %v", err)
	}
	if _, err := reopened.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("reopened add account: %v", err)
	}
	restored, err := reopened.Restore(ctx)
	if err != nil {
		t.Fatalf("reopened restore: %v", err)
	}
	if len(restored) != 1 {
		t.Fatalf("reopened restored %d sessions, want 1", len(restored))
	}
	if err := restored[0].Load(ctx); err != nil {
		t.Fatalf("reopened load: %v", err)
	}
	if got := len(restored[0].ActiveChannels()); got != 1 {
		t.Fatalf("reopened channels = %d, want 1", got)
	}
}

// TestWarmupCommunitiesCapsChannels bounds the channel pulls so a pathologically
// large membership cannot spend the whole warm-up on decryption.
func TestWarmupCommunitiesCapsChannels(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	publisherStore := store.NewMemStore()
	t.Cleanup(func() { _ = publisherStore.Close() })

	key := nostr.SecretKey{12}
	pub := key.Public()
	publisher, err := New(Config{Pool: pool, Store: publisherStore, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new publisher: %v", err)
	}
	if _, err := publisher.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("add account: %v", err)
	}
	session, err := publisher.CreateCommunity(pub, CommunityOptions{Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("create community: %v", err)
	}
	for i := 0; i < 3; i++ {
		if _, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "c"}, wire.Millis(1_700_000_000_000+int64(i))); err != nil {
			t.Fatalf("create channel: %v", err)
		}
	}
	if err := publisher.PublishCommunityList(ctx, pub, nostr.Now()); err != nil {
		t.Fatalf("publish list: %v", err)
	}

	freshStore := store.NewMemStore()
	t.Cleanup(func() { _ = freshStore.Close() })
	fresh, err := New(Config{Pool: pool, Store: freshStore, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new fresh: %v", err)
	}
	if _, err := fresh.AddExternalAccount(pub, externalSigner{sk: key}); err != nil {
		t.Fatalf("fresh add account: %v", err)
	}

	result, err := fresh.WarmupCommunities(ctx, pub, WarmupOptions{MaxChannels: 2})
	if err != nil {
		t.Fatalf("warmup: %v", err)
	}
	if result.Channels != 2 {
		t.Fatalf("channels = %d, want 2 (cap)", result.Channels)
	}
}

func TestWarmupRequiresDependencies(t *testing.T) {
	ctx := context.Background()
	pub := nostr.SecretKey{1}.Public()

	noStore, err := New(Config{})
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if _, err := noStore.WarmupCommunities(ctx, pub, WarmupOptions{}); err != ErrNoStore {
		t.Fatalf("no store: err = %v, want ErrNoStore", err)
	}

	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	noPool, err := New(Config{Store: mem})
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if _, err := noPool.WarmupCommunities(ctx, pub, WarmupOptions{}); err != ErrNoPool {
		t.Fatalf("no pool: err = %v, want ErrNoPool", err)
	}
}

// TestWarmupCommunitiesOnly proves the launch warm-up can be limited to the one
// membership the frontend is about to open. Folding every membership at once is
// the largest startup allocation burst, and on a Web client the resulting wasm
// high-water mark never goes back down.
func TestWarmupCommunitiesOnly(t *testing.T) {
	ctx := context.Background()
	const messages = 1
	fresh, key, first, _ := warmupFixture(t, messages)
	pub := key.Public()

	second, err := first.client.CreateCommunity(pub, CommunityOptions{Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("create second community: %v", err)
	}
	if err := first.client.PublishCommunityList(ctx, pub, nostr.Now()); err != nil {
		t.Fatalf("publish list: %v", err)
	}

	result, err := fresh.WarmupCommunities(ctx, pub, WarmupOptions{
		Only: first.CommunityID(),
	})
	if err != nil {
		t.Fatalf("warmup: %v", err)
	}
	if result.Communities != 1 {
		t.Fatalf("communities = %d, want 1", result.Communities)
	}
	warmed, ok := fresh.Session(first.CommunityID())
	if !ok {
		t.Fatal("requested membership was not opened")
	}
	if got := len(warmed.ActiveChannels()); got != 1 {
		t.Fatalf("requested channels = %d, want 1", got)
	}

	// The other membership may be opened by the list sync, but it must not have
	// been folded: that is what the caller saves by passing Only.
	other, ok := fresh.Session(second.CommunityID())
	if !ok {
		return
	}
	if got := len(other.ActiveChannels()); got != 0 {
		t.Fatalf("unrequested channels = %d, want 0 (folded despite Only)", got)
	}
}
