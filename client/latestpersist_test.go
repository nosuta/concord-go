package client

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// TestLatestMessageAtUsesPersistedWatermark proves the persisted unread
// watermark: once a channel has been scanned, a later session answers the same
// "newest message" from the stored blob without re-querying or decrypting, as
// long as the channel's newest stored wrap is unchanged. The wraps are
// corrupted (same ids) so a rescan's decrypt would fail and report nothing.
func TestLatestMessageAtUsesPersistedWatermark(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	writer, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new writer: %v", err)
	}
	owner, _ := writer.AddAccount(nostr.SecretKey{33})
	channelID := [32]byte{7}
	ws, err := writer.CreateCommunity(owner, CommunityOptions{
		Channels: []community.Channel{{ID: channelID}},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	at := wire.Millis(1_700_000_000_000)
	if _, err := ws.SendMessage(ctx, channelID, "hi", at); err != nil {
		t.Fatalf("send: %v", err)
	}

	reader := func(t *testing.T) *Session {
		t.Helper()
		c, err := New(Config{Pool: pool, Store: mem})
		if err != nil {
			t.Fatalf("new reader: %v", err)
		}
		if _, err := c.AddAccount(nostr.SecretKey{33}); err != nil {
			t.Fatalf("reader add account: %v", err)
		}
		opened, err := c.Restore(ctx)
		if err != nil {
			t.Fatalf("restore: %v", err)
		}
		return opened[0]
	}

	first := reader(t)
	got, ok, err := first.LatestMessageAt(ctx, channelID)
	if err != nil || !ok {
		t.Fatalf("first latest = %v, %v, %v", got, ok, err)
	}
	if _, ok, err := mem.Blob(ctx, latestPersistKey(first.account, first.communityID)); err != nil || !ok {
		t.Fatalf("watermark not persisted (ok=%v err=%v)", ok, err)
	}

	// Corrupt the stored chat wraps in place: same ids (so the watermark's
	// bound still matches), undecryptable content.
	scopes := first.chatScopesFor(channelID)
	if len(scopes) == 0 {
		t.Fatal("no chat scope")
	}
	scope := first.scope(scopes[0].address)
	wraps, err := mem.Query(ctx, scope, store.Query{})
	if err != nil {
		t.Fatalf("query wraps: %v", err)
	}
	if len(wraps) == 0 {
		t.Fatal("no stored chat wraps")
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
	got2, ok2, err := second.LatestMessageAt(ctx, channelID)
	if err != nil || !ok2 {
		t.Fatalf("restored latest = %v, %v, %v (watermark not used)", got2, ok2, err)
	}
	if got2 != got {
		t.Fatalf("restored latest = %d, want %d", got2, got)
	}
}
