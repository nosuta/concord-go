package client

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// TestLoadRestoresFoldSnapshot proves the persisted fold: once a community has
// been folded, a later session restores the folded state (validated against the
// stored wrap ids) instead of re-folding every stored edition. The stored
// control wraps are corrupted before the second load — a fold would yield no
// channels, so a non-empty fold can only have come from the snapshot.
func TestLoadRestoresFoldSnapshot(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	writer, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new writer: %v", err)
	}
	owner, _ := writer.AddAccount(nostr.SecretKey{32})
	session, err := writer.CreateCommunity(owner, CommunityOptions{})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "general"}, wire.Millis(1_700_000_000_000)); err != nil {
		t.Fatalf("create channel: %v", err)
	}

	reader := func(t *testing.T) *Session {
		t.Helper()
		c, err := New(Config{Pool: pool, Store: mem})
		if err != nil {
			t.Fatalf("new reader: %v", err)
		}
		if _, err := c.AddAccount(nostr.SecretKey{32}); err != nil {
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
	if err := first.Load(ctx); err != nil {
		t.Fatalf("first load: %v", err)
	}
	want := len(first.ActiveChannels())
	if want == 0 {
		t.Fatal("fixture folded no channels")
	}
	if _, ok, err := mem.Blob(ctx, foldSnapshotKey(first.account, first.communityID)); err != nil || !ok {
		t.Fatalf("fold snapshot not written (ok=%v err=%v)", ok, err)
	}

	// Corrupt every stored control wrap in place: same id (so the digest still
	// matches), invalid content and signature, so folding would fail. A restore
	// does not read the content at all.
	scope := first.scope(controlScope(t, first).address)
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

	second := reader(t)
	if err := second.Load(ctx); err != nil {
		t.Fatalf("restored load: %v", err)
	}
	if got := len(second.ActiveChannels()); got != want {
		t.Fatalf("restored channels = %d, want %d (snapshot not used)", got, want)
	}
}
