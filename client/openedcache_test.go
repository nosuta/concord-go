package client

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

// TestFoldStoredUsesStoredRumors proves the P0-B optimization: once a state
// plane's wraps have been folded, a later session folds from the rumors
// cached in the store instead of re-opening (and re-verifying) the stored
// wraps. The store's wraps are corrupted before the cached session loads
// — a fold that tried to open them would skip them and yield no channels, so a
// non-empty fold can only have come from the cached rumors.
func TestFoldStoredUsesStoredRumors(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	// The writer mints a community with one channel definition edition.
	writer, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new writer: %v", err)
	}
	owner, _ := writer.AddAccount(nostr.SecretKey{31})
	session, err := writer.CreateCommunity(owner, CommunityOptions{})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "general"}, 1_700_000_000_000); err != nil {
		t.Fatalf("create channel: %v", err)
	}

	// Open a fresh client over the same store so its fold runs from the store
	// (the writer already folded its own editions in memory). This is the pass
	// that populates the opened-rumor cache.
	reader := func(t *testing.T) *Session {
		t.Helper()
		c, err := New(Config{Pool: pool, Store: mem})
		if err != nil {
			t.Fatalf("new reader: %v", err)
		}
		if _, err := c.AddAccount(nostr.SecretKey{31}); err != nil {
			t.Fatalf("reader add account: %v", err)
		}
		opened, err := c.Restore(ctx)
		if err != nil {
			t.Fatalf("restore: %v", err)
		}
		if len(opened) != 1 {
			t.Fatalf("restored %d sessions, want 1", len(opened))
		}
		return opened[0]
	}

	first := reader(t)
	var control planeScope
	scopes, err := first.scopes()
	if err != nil {
		t.Fatalf("scopes: %v", err)
	}
	for _, sc := range scopes {
		// Special scopes default to PlaneControl (plane 0); the real Control
		// scope is the one that is none of dissolution, rekey or access.
		if sc.plane == community.PlaneControl && !sc.dissolved && !sc.rekey && !sc.access {
			control = sc
		}
	}
	if control.address == nostr.ZeroPK {
		t.Fatal("no control scope")
	}
	if err := first.Load(ctx); err != nil {
		t.Fatalf("first load: %v", err)
	}
	wantChannels := len(first.ActiveChannels())
	if wantChannels == 0 {
		t.Fatal("first fold produced no channels; fixture is wrong")
	}
	// The fold must have cached the decrypted rumors in the store column.
	scope := first.scope(control.address)
	cachedRows, err := mem.QueryScopes(ctx, []store.ScopeQuery{{Scope: scope, Query: store.Query{}}})
	if err != nil {
		t.Fatalf("query cached rumors: %v", err)
	}
	if len(cachedRows[0]) == 0 {
		t.Fatal("no control rows after first fold")
	}
	for _, row := range cachedRows[0] {
		if !row.HasRumor {
			t.Fatalf("control wrap %s has no cached rumor after fold", row.Event.ID)
		}
	}
	// Drop the persisted fold snapshot so this test exercises the stored
	// rumors specifically; otherwise a Load would restore the snapshot instead.
	if err := mem.DeleteBlob(ctx, foldSnapshotKey(first.account, first.communityID)); err != nil {
		t.Fatalf("delete fold snapshot: %v", err)
	}

	// Corrupt every stored control wrap in place: same id (so the key and query
	// still match), invalid content and signature, so stream.OpenEvent fails.
	// (MemStore.Put keeps the cached rumor, like a re-put in sqlitestore.)
	wraps, err := mem.Query(ctx, scope, store.Query{})
	if err != nil {
		t.Fatalf("query control wraps: %v", err)
	}
	if len(wraps) == 0 {
		t.Fatal("no stored control wraps")
	}
	for _, wrap := range wraps {
		broken := wrap
		broken.Content = "not the real rumor"
		broken.Sig = [64]byte{}
		if err := mem.Put(ctx, store.Event{Scope: scope, Event: broken}); err != nil {
			t.Fatalf("corrupt wrap: %v", err)
		}
	}

	// With the cache intact, the fold still recovers the channel.
	cached := reader(t)
	if err := cached.Load(ctx); err != nil {
		t.Fatalf("cached load: %v", err)
	}
	if got := len(cached.ActiveChannels()); got != wantChannels {
		t.Fatalf("cached fold channels = %d, want %d (cache not used)", got, wantChannels)
	}

	// Without the cached rumors, the corrupted wraps cannot be opened, so the
	// fold is empty. This is the control that proves the corruption really
	// defeats the uncached path. Deleting and re-putting each wrap drops its
	// cached rumor. Drop the fold snapshot too: the cached load above
	// re-persisted it, and a restore would sidestep the corrupted wraps.
	for _, wrap := range wraps {
		if err := mem.Delete(ctx, scope, wrap.ID); err != nil {
			t.Fatalf("delete wrap: %v", err)
		}
		broken := wrap
		broken.Content = "not the real rumor"
		broken.Sig = [64]byte{}
		if err := mem.Put(ctx, store.Event{Scope: scope, Event: broken}); err != nil {
			t.Fatalf("re-put broken wrap: %v", err)
		}
	}
	if err := mem.DeleteBlob(ctx, foldSnapshotKey(first.account, first.communityID)); err != nil {
		t.Fatalf("delete fold snapshot: %v", err)
	}
	uncached := reader(t)
	if err := uncached.Load(ctx); err != nil {
		t.Fatalf("uncached load: %v", err)
	}
	if got := len(uncached.ActiveChannels()); got != 0 {
		t.Fatalf("uncached fold channels = %d, want 0 (corruption should defeat it)", got)
	}
}
