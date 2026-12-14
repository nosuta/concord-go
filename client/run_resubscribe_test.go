package client

import (
	"context"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

// TestRunResubscribesAfterRelaysClose covers the live-subscription watchdog: a
// relay set that answers CLOSED on every plane must not end live delivery, or a
// long-lived frontend silently stops receiving messages (no new unread, no
// timeline updates) until the user reopens the community.
func TestRunResubscribesAfterRelaysClose(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, _ := c.AddAccount(nostr.SecretKey{3})
	channelID := [32]byte{7}
	session, err := c.CreateCommunity(owner, CommunityOptions{Channels: []community.Channel{{ID: channelID}}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	sub := c.Subscribe()
	defer sub.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = session.Run(ctx) }()
	pool.waitForSubscribers(t, 2) // state group + chat group

	// Every relay CLOSEs every subscription.
	pool.dropSubscribers()
	// Run backs off briefly, then rebuilds the whole set.
	waitForSubscribersAtLeast(t, pool, 2)

	wrap := chatWrap(t, session.Access(), session.Channels()[0], nostr.SecretKey{8}, "back online", c.Now())
	msg := awaitLiveMessage(t, pool, wrap, sub.Events())
	if msg.Content != "back online" || msg.Channel != channelID {
		t.Fatalf("message = %#v", msg)
	}
}

// TestRunResubscribesWhenOneGroupCloses covers the partial case: a single
// subscription group ending must rebuild the set too, otherwise the planes it
// carried (a channel's live updates and its unread) stop while the community
// stays open.
func TestRunResubscribesWhenOneGroupCloses(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, _ := c.AddAccount(nostr.SecretKey{3})
	channelID := [32]byte{7}
	session, err := c.CreateCommunity(owner, CommunityOptions{Channels: []community.Channel{{ID: channelID}}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	sub := c.Subscribe()
	defer sub.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = session.Run(ctx) }()
	pool.waitForSubscribers(t, 2)

	// One group's relays CLOSE; the other stays up.
	pool.dropOneSubscriber()
	// The set is rebuilt (the old subscriptions are replaced, so the count comes
	// back to the full set).
	waitForSubscribersAtLeast(t, pool, 2)

	wrap := chatWrap(t, session.Access(), session.Channels()[0], nostr.SecretKey{8}, "still here", c.Now())
	msg := awaitLiveMessage(t, pool, wrap, sub.Events())
	if msg.Content != "still here" {
		t.Fatalf("message = %#v", msg)
	}
}

// waitForSubscribersAtLeast waits until the fake pool holds at least n live
// subscription channels.
func waitForSubscribersAtLeast(t *testing.T, pool *fakePool, n int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if pool.subscriberCount() >= n {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d subscribers, have %d", n, pool.subscriberCount())
}

// awaitLiveMessage re-emits evt until it arrives as a MessageEvent. A rebuild
// that is still settling when the first emit lands would otherwise make the
// assertion flaky; re-emitting is harmless because ingest is idempotent.
func awaitLiveMessage(t *testing.T, pool *fakePool, evt nostr.Event, events <-chan Event) MessageEvent {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		pool.emit(evt)
		select {
		case ev, ok := <-events:
			if !ok {
				t.Fatalf("event channel closed")
			}
			if msg, isMessage := ev.(MessageEvent); isMessage {
				return msg
			}
		case <-time.After(100 * time.Millisecond):
		}
	}
	t.Fatalf("no live message after the resubscribe")
	return MessageEvent{}
}

// TestNextRunResubscribeDelay pins the backoff: a healthy attempt resets to the
// floor, while attempts that keep ending early double up to the ceiling so a
// relay that rejects every subscription is not hammered.
func TestNextRunResubscribeDelay(t *testing.T) {
	cases := []struct {
		delay  time.Duration
		lasted time.Duration
		want   time.Duration
	}{
		{runResubscribeMinDelay, 0, 2 * time.Second},
		{2 * time.Second, 0, 4 * time.Second},
		{runResubscribeMaxDelay, 0, runResubscribeMaxDelay},
		{runResubscribeMaxDelay, 0, runResubscribeMaxDelay},
		{8 * time.Second, runResubscribeHealthyAfter, runResubscribeMinDelay},
		{runResubscribeMaxDelay, time.Hour, runResubscribeMinDelay},
	}
	for _, tc := range cases {
		if got := nextRunResubscribeDelay(tc.delay, tc.lasted); got != tc.want {
			t.Fatalf("nextRunResubscribeDelay(%v, %v) = %v, want %v", tc.delay, tc.lasted, got, tc.want)
		}
	}
}

// TestRunStopsOnCancel keeps the cancellation path honest now that a settled
// subscription set no longer ends Run: cancel must still unwind it.
func TestRunStopsOnCancel(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, _ := c.AddAccount(nostr.SecretKey{3})
	session, err := c.CreateCommunity(owner, CommunityOptions{
		Channels: []community.Channel{{ID: [32]byte{7}}},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- session.Run(ctx) }()
	pool.waitForSubscribers(t, 2)
	pool.dropSubscribers()
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatalf("Run returned nil, want a cancellation error")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("Run did not stop on cancel")
	}
}
