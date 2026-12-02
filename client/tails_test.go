package client

import (
	"context"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

// TestSyncChatTailsFeedsUnread covers the unread tail probe: a client that has
// never live-subscribed the community (no Run, no channel catch-up) must see a
// message that is already on the relays after one bounded probe, because that
// is what keeps the rail and channel list unread truthful.
func TestSyncChatTailsFeedsUnread(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	writerStore := store.NewMemStore()
	t.Cleanup(func() { _ = writerStore.Close() })
	writer, err := New(Config{Pool: pool, Store: writerStore})
	if err != nil {
		t.Fatalf("new writer: %v", err)
	}
	owner, _ := writer.AddAccount(nostr.SecretKey{3})
	channelA := [32]byte{7}
	channelB := [32]byte{8}
	ws, err := writer.CreateCommunity(owner, CommunityOptions{
		Channels: []community.Channel{{ID: channelA}, {ID: channelB}},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	at := writer.Now()
	if _, err := ws.SendMessage(ctx, channelA, "hello A", at); err != nil {
		t.Fatalf("send A: %v", err)
	}
	if _, err := ws.SendMessage(ctx, channelB, "hello B", at+1); err != nil {
		t.Fatalf("send B: %v", err)
	}

	// A second client with its own store shares the account key but not the
	// stored chat: open the community from the access material alone, as a
	// restart with an empty chat cache would.
	readerStore := store.NewMemStore()
	t.Cleanup(func() { _ = readerStore.Close() })
	reader, err := New(Config{Pool: pool, Store: readerStore})
	if err != nil {
		t.Fatalf("new reader: %v", err)
	}
	account, _ := reader.AddAccount(nostr.SecretKey{3})
	rs, err := reader.OpenSession(account, ws.Access())
	if err != nil {
		t.Fatalf("open session: %v", err)
	}
	for _, id := range [][32]byte{channelA, channelB} {
		if err := rs.AddChannel(community.Channel{ID: id}); err != nil {
			t.Fatalf("add channel: %v", err)
		}
	}
	// The miss is cached before the probe, so the probe must invalidate it.
	if _, ok, err := rs.LatestMessageAt(ctx, channelA); err != nil || ok {
		t.Fatalf("LatestMessageAt before probe = %v, %v; want no stored message", ok, err)
	}

	sub := reader.Subscribe()
	defer sub.Close()
	drainEvents(sub.Events())

	stored, err := rs.SyncChatTails(ctx, DefaultChatTailLimit)
	if err != nil {
		t.Fatalf("SyncChatTails: %v", err)
	}
	if stored < 2 {
		t.Fatalf("probe stored %d wraps, want both messages", stored)
	}
	if got, ok, err := rs.LatestMessageAt(ctx, channelA); err != nil || !ok || got != at {
		t.Fatalf("LatestMessageAt(A) = %v, %v, %v; want %v", got, ok, err, at)
	}
	if got, ok, err := rs.LatestMessageAt(ctx, channelB); err != nil || !ok || got != at+1 {
		t.Fatalf("LatestMessageAt(B) = %v, %v, %v; want %v", got, ok, err, at+1)
	}

	// A probe is not live traffic: replaying it as MessageEvents would show
	// hidden history in the timeline (GUI-26).
	select {
	case ev, ok := <-sub.Events():
		if !ok {
			t.Fatalf("event channel closed")
		}
		if _, isMessage := ev.(MessageEvent); isMessage {
			t.Fatalf("probe emitted %T", ev)
		}
	case <-time.After(100 * time.Millisecond):
	}

	// Idempotent: a second pass finds nothing new and leaves the cache alone.
	again, err := rs.SyncChatTails(ctx, DefaultChatTailLimit)
	if err != nil {
		t.Fatalf("second SyncChatTails: %v", err)
	}
	if again != 0 {
		t.Fatalf("second probe stored %d wraps, want 0", again)
	}

	// A message in the same wall-clock second as the scanned one must still move
	// the unread input: the wrap's created_at has second resolution, so the
	// persisted watermark's "newest wrap id unchanged" bound cannot be trusted
	// after the probe stores one (the probe drops it and the next scan reruns).
	next := at + 1
	if _, err := ws.SendMessage(ctx, channelA, "same second", next); err != nil {
		t.Fatalf("send same-second message: %v", err)
	}
	stored, err = rs.SyncChatTails(ctx, DefaultChatTailLimit)
	if err != nil || stored == 0 {
		t.Fatalf("same-second SyncChatTails = %d, %v; want one new wrap", stored, err)
	}
	if got, ok, err := rs.LatestMessageAt(ctx, channelA); err != nil || !ok || got != next {
		t.Fatalf("LatestMessageAt(A) = %v, %v, %v; want the same-second message %v", got, ok, err, next)
	}
}

// TestSyncChatTailsNeedsPool documents the probe's guard so a frontend timer can
// call it unconditionally on a purely local client.
func TestSyncChatTailsNeedsPool(t *testing.T) {
	ctx := context.Background()
	storeOnly, err := New(Config{Store: store.NewMemStore()})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, _ := storeOnly.AddAccount(nostr.SecretKey{5})
	session, err := storeOnly.CreateCommunity(owner, CommunityOptions{
		Channels: []community.Channel{{ID: [32]byte{1}}},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := session.SyncChatTails(ctx, 0); err != ErrNoPool {
		t.Fatalf("SyncChatTails without pool = %v, want ErrNoPool", err)
	}
}
