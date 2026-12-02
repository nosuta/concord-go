package client

import (
	"context"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// TestLoadIsIdempotent guards the incremental fold: once persisted history has
// been folded, a repeated Load must not re-emit events or change the folded
// view. Frontends call Load on every screen open, so re-folding the whole
// control history there made a community with many channels take seconds.
func TestLoadIsIdempotent(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	// A first client writes a community with two channels and some messages.
	writer, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new writer: %v", err)
	}
	owner, _ := writer.AddAccount(nostr.SecretKey{21})
	channelID := [32]byte{3}
	session, err := writer.CreateCommunity(owner, CommunityOptions{
		Channels: []community.Channel{{ID: channelID}},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	for i := 0; i < 3; i++ {
		if _, err := session.SendMessage(ctx, channelID, "hi", wire.Millis(1_700_000_000_000+int64(i))); err != nil {
			t.Fatalf("send: %v", err)
		}
	}
	if _, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "two"}, wire.Millis(1_700_000_001_000)); err != nil {
		t.Fatalf("create channel: %v", err)
	}

	// A second client over the same store starts with an unfolded session, so
	// its first Load folds persisted history and its second must be a no-op.
	reader, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new reader: %v", err)
	}
	if _, err := reader.AddAccount(nostr.SecretKey{21}); err != nil {
		t.Fatalf("reader add account: %v", err)
	}
	opened, err := reader.Restore(ctx)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if len(opened) != 1 {
		t.Fatalf("restored %d sessions, want 1", len(opened))
	}
	restored := opened[0]

	sub := reader.Subscribe()
	defer sub.Close()

	if err := restored.Load(ctx); err != nil {
		t.Fatalf("first load: %v", err)
	}
	drainEvents(sub.Events())

	channels := len(restored.Channels())
	if channels != 2 {
		t.Fatalf("folded channels = %d, want 2", channels)
	}

	if err := restored.Load(ctx); err != nil {
		t.Fatalf("second load: %v", err)
	}
	if err := restored.Load(ctx); err != nil {
		t.Fatalf("third load: %v", err)
	}
	select {
	case ev := <-sub.Events():
		t.Fatalf("repeated Load re-emitted %T", ev)
	case <-time.After(100 * time.Millisecond):
	}
	if got := len(restored.Channels()); got != channels {
		t.Fatalf("channels changed after repeated Load: %d -> %d", channels, got)
	}
}

// drainEvents reads until the bus has been quiet for a short interval.
func drainEvents(events <-chan Event) {
	for {
		select {
		case <-events:
		case <-time.After(50 * time.Millisecond):
			return
		}
	}
}

// pinnedNow is a fixed clock so "history" (older than the session) and "live"
// (at session open) messages are unambiguous in the backfill tests.
func pinnedNow() time.Time { return time.UnixMilli(1_700_000_000_000) }

// TestBackfillMessageEventsSuppressed guards GUI-26: folding a Chat rumor that
// predates the session (reloaded history or a relay backlog) must not emit a
// MessageEvent. A large community would otherwise flood the event bus and drop
// control events. History stays the way to read messages.
func TestBackfillMessageEventsSuppressed(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	now := pinnedNow()
	clock := func() time.Time { return now }

	writer, err := New(Config{Pool: pool, Store: mem, Now: clock})
	if err != nil {
		t.Fatalf("new writer: %v", err)
	}
	owner, _ := writer.AddAccount(nostr.SecretKey{41})
	channelID := [32]byte{9}
	ws, err := writer.CreateCommunity(owner, CommunityOptions{
		Channels: []community.Channel{{ID: channelID}},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	old := wire.Millis(now.UnixMilli() - int64(time.Hour/time.Millisecond))
	wrapOld, err := ws.SendMessage(ctx, channelID, "old", old)
	if err != nil {
		t.Fatalf("send old: %v", err)
	}
	wrapNew, err := ws.SendMessage(ctx, channelID, "new", wire.Millis(now.UnixMilli()))
	if err != nil {
		t.Fatalf("send new: %v", err)
	}

	reader, err := New(Config{Pool: pool, Store: mem, Now: clock})
	if err != nil {
		t.Fatalf("new reader: %v", err)
	}
	if _, err := reader.AddAccount(nostr.SecretKey{41}); err != nil {
		t.Fatalf("reader add account: %v", err)
	}
	opened, err := reader.Restore(ctx)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	rs := opened[0]
	if err := rs.Load(ctx); err != nil {
		t.Fatalf("load: %v", err)
	}
	sub := reader.Subscribe()
	defer sub.Close()
	drainEvents(sub.Events())

	keys, err := community.ChatKeys(rs.Access(), rs.Channels()[0])
	if err != nil {
		t.Fatalf("chat keys: %v", err)
	}

	backfilled, err := stream.OpenEvent(wrapOld, keys.ReadView())
	if err != nil {
		t.Fatalf("open backfill: %v", err)
	}
	if err := rs.ApplyOpened(ctx, community.PlaneChat, channelID, backfilled); err != nil {
		t.Fatalf("apply backfill: %v", err)
	}
	select {
	case ev := <-sub.Events():
		t.Fatalf("history emitted %T, want nothing", ev)
	case <-time.After(100 * time.Millisecond):
	}

	live, err := stream.OpenEvent(wrapNew, keys.ReadView())
	if err != nil {
		t.Fatalf("open live: %v", err)
	}
	if err := rs.ApplyOpened(ctx, community.PlaneChat, channelID, live); err != nil {
		t.Fatalf("apply live: %v", err)
	}
	msg := receiveMessage(t, sub.Events())
	if msg.Content != "new" {
		t.Fatalf("live message = %q, want new", msg.Content)
	}

	history, err := rs.History(ctx, channelID, 0)
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(history) != 2 {
		t.Fatalf("history = %d messages, want 2 (suppressed history must still be stored)", len(history))
	}
}

// TestSyncBackfillSuppressesMessages guards the foldStored path in Sync: a
// differential sync that reopens stored Chat Plane wraps must not emit
// MessageEvents, but must still leave History complete.
func TestSyncBackfillSuppressesMessages(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	now := pinnedNow()
	clock := func() time.Time { return now }

	writer, err := New(Config{Pool: pool, Store: mem, Now: clock})
	if err != nil {
		t.Fatalf("new writer: %v", err)
	}
	owner, _ := writer.AddAccount(nostr.SecretKey{42})
	channelID := [32]byte{11}
	ws, err := writer.CreateCommunity(owner, CommunityOptions{
		Channels: []community.Channel{{ID: channelID}},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	old := now.UnixMilli() - int64(time.Hour/time.Millisecond)
	for i := 0; i < 3; i++ {
		if _, err := ws.SendMessage(ctx, channelID, "hi", wire.Millis(old+int64(i))); err != nil {
			t.Fatalf("send: %v", err)
		}
	}

	reader, err := New(Config{Pool: pool, Store: mem, Now: clock})
	if err != nil {
		t.Fatalf("new reader: %v", err)
	}
	if _, err := reader.AddAccount(nostr.SecretKey{42}); err != nil {
		t.Fatalf("reader add account: %v", err)
	}
	opened, err := reader.Restore(ctx)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	rs := opened[0]
	if err := rs.Load(ctx); err != nil {
		t.Fatalf("load: %v", err)
	}
	sub := reader.Subscribe()
	defer sub.Close()
	drainEvents(sub.Events())

	if _, err := rs.Sync(ctx); err != nil {
		t.Fatalf("sync: %v", err)
	}
	for {
		select {
		case ev := <-sub.Events():
			if _, ok := ev.(MessageEvent); ok {
				t.Fatalf("Sync backfill emitted %T", ev)
			}
		case <-time.After(100 * time.Millisecond):
			goto done
		}
	}
done:
	history, err := rs.History(ctx, channelID, 0)
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(history) != 3 {
		t.Fatalf("history = %d messages, want 3", len(history))
	}
}

// TestSyncStateMarksLoaded guards the warm-open cost: a state sync folds every
// plane Load would fold, so it must mark the session loaded. Otherwise the next
// Load (ListMembers, communityInfo, a channel open) re-queries and
// JSON-decodes the whole stored scope, which on a large community is the slow
// part of a warm open.
func TestSyncStateMarksLoaded(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	writer, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new writer: %v", err)
	}
	owner, _ := writer.AddAccount(nostr.SecretKey{43})
	channelID := [32]byte{5}
	ws, err := writer.CreateCommunity(owner, CommunityOptions{
		Channels: []community.Channel{{ID: channelID}},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := ws.CreateChannel(ctx, community.ChannelDefinition{Name: "general"}, wire.Millis(1_700_000_000_000)); err != nil {
		t.Fatalf("create channel: %v", err)
	}

	reader, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new reader: %v", err)
	}
	if _, err := reader.AddAccount(nostr.SecretKey{43}); err != nil {
		t.Fatalf("reader add account: %v", err)
	}
	opened, err := reader.Restore(ctx)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	rs := opened[0]
	if rs.loaded {
		t.Fatal("a restored session must start unfolded")
	}
	if _, err := rs.SyncState(ctx); err != nil {
		t.Fatalf("sync state: %v", err)
	}
	if !rs.loaded {
		t.Fatal("SyncState did not mark the session loaded")
	}
	if err := rs.Load(ctx); err != nil {
		t.Fatalf("load after sync: %v", err)
	}
	if got := len(rs.ActiveChannels()); got == 0 {
		t.Fatal("folded channels missing after a state sync")
	}
}
