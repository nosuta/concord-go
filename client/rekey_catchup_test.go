package client

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// offlineRefoundFixture builds a public channel, refounds the community twice
// while a member device is closed, then posts "after" under the current epoch.
// It returns the owner session, the member's own client (a separate store, as a
// second device would have) and the stale access material that device restores.
func offlineRefoundFixture(t *testing.T) (*Session, community.Channel, *Client, nostr.PubKey, community.Access) {
	t.Helper()
	ctx := context.Background()
	pool := newFakePool()
	ownerStore := store.NewMemStore()
	memberStore := store.NewMemStore()
	t.Cleanup(func() {
		_ = ownerStore.Close()
		_ = memberStore.Close()
	})
	c, err := New(Config{Pool: pool, Store: ownerStore})
	if err != nil {
		t.Fatalf("owner client: %v", err)
	}
	memberClient, err := New(Config{Pool: pool, Store: memberStore})
	if err != nil {
		t.Fatalf("member client: %v", err)
	}
	ownerKey := nostr.SecretKey{3}
	owner, err := c.AddAccount(ownerKey)
	if err != nil {
		t.Fatalf("owner account: %v", err)
	}
	memberKey := nostr.SecretKey{4}
	member, err := memberClient.AddAccount(memberKey)
	if err != nil {
		t.Fatalf("member account: %v", err)
	}
	session, err := c.CreateCommunity(owner, CommunityOptions{})
	if err != nil {
		t.Fatalf("create community: %v", err)
	}
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "general"}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create channel: %v", err)
	}
	if _, err := session.SendMessage(ctx, ch.ID, "before", 1_700_000_001_000); err != nil {
		t.Fatalf("send before: %v", err)
	}
	stale := memberView(session.Access())
	// Two rotations, so a catch-up that only follows one epoch is caught.
	for i := int64(0); i < 2; i++ {
		if i > 0 {
			// A refounding compacts the current epoch's Control Plane, so the
			// second one needs the heads the first rotation published: fold
			// them as a real client does between rotations.
			if _, err := session.SyncState(ctx); err != nil {
				t.Fatalf("sync before refound %d: %v", i, err)
			}
		}
		if _, err := session.Refound(ctx, RefoundOptions{
			Members: []nostr.PubKey{owner, member},
			Staff:   []nostr.PubKey{owner},
			At:      wire.Millis(1_700_000_010_000 + i*10_000),
		}); err != nil {
			t.Fatalf("refound %d: %v", i, err)
		}
	}
	if _, err := session.SendMessage(ctx, ch.ID, "after", 1_700_000_030_000); err != nil {
		t.Fatalf("send after: %v", err)
	}
	return session, ch, memberClient, member, stale
}

// historyContents collects a channel's stored messages by content.
func historyContents(t *testing.T, s *Session, channel [32]byte) map[string]bool {
	t.Helper()
	messages, err := s.History(context.Background(), channel, 0)
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	out := map[string]bool{}
	for _, m := range messages {
		out[m.Content] = true
	}
	return out
}

// TestSyncChannelAdoptsMissedRefounds covers a channel-only frontend (no Run,
// no SyncState): opening a channel after the app was closed across two
// refoundings must adopt both rotations before deriving the Chat Plane, or the
// catch-up fetches the outgoing epoch and the new posts stay invisible.
func TestSyncChannelAdoptsMissedRefounds(t *testing.T) {
	owner, ch, memberClient, member, stale := offlineRefoundFixture(t)
	ctx := context.Background()
	memberSession, err := memberClient.OpenSession(member, stale)
	if err != nil {
		t.Fatalf("member session: %v", err)
	}
	// The member learned the channel id before the rotations; a public channel
	// needs no key material.
	if err := memberSession.AddChannel(community.Channel{ID: ch.ID}); err != nil {
		t.Fatalf("member channel: %v", err)
	}
	if _, err := memberSession.SyncChannel(ctx, ch.ID); err != nil {
		t.Fatalf("sync channel: %v", err)
	}
	if got, want := memberSession.Access().RootEpoch, owner.Access().RootEpoch; got != want {
		t.Fatalf("root epoch = %d, want %d", got, want)
	}
	if got := historyContents(t, memberSession, ch.ID); !got["after"] {
		t.Fatalf("history = %v, want the post made under the new epoch", got)
	}
}

// TestSyncStateAdoptsMissedRefounds covers the app-start path: a state sync on
// a session stuck several epochs behind must adopt every rotation, then fold
// the compacted current-epoch Control Plane so the channel and its new posts
// become visible.
func TestSyncStateAdoptsMissedRefounds(t *testing.T) {
	owner, ch, memberClient, member, stale := offlineRefoundFixture(t)
	ctx := context.Background()
	memberSession, err := memberClient.OpenSession(member, stale)
	if err != nil {
		t.Fatalf("member session: %v", err)
	}
	if _, err := memberSession.SyncState(ctx); err != nil {
		t.Fatalf("sync state: %v", err)
	}
	if got, want := memberSession.Access().RootEpoch, owner.Access().RootEpoch; got != want {
		t.Fatalf("root epoch = %d, want %d", got, want)
	}
	// The compacted new-epoch Control Plane carries the channel definition, so
	// the pass adopts it even though the member held no channel list.
	if name := memberSession.ChannelName(ch.ID); name == "" {
		t.Fatal("channel not adopted from the new epoch")
	}
	if _, err := memberSession.SyncChannel(ctx, ch.ID); err != nil {
		t.Fatalf("sync channel: %v", err)
	}
	if got := historyContents(t, memberSession, ch.ID); !got["after"] {
		t.Fatalf("history = %v, want the post made under the new epoch", got)
	}
}

// TestRunAdoptsMissedRefoundsAndRefillsState covers the live-start path: Run
// adopts the rotations it missed before subscribing, then folds the current
// epoch's Control Plane so roles, metadata and channel definitions are present
// for a frontend that only starts Run.
func TestRunAdoptsMissedRefoundsAndRefillsState(t *testing.T) {
	owner, ch, memberClient, member, stale := offlineRefoundFixture(t)
	memberSession, err := memberClient.OpenSession(member, stale)
	if err != nil {
		t.Fatalf("member session: %v", err)
	}
	sub := memberClient.Subscribe()
	defer sub.Close()
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- memberSession.Run(runCtx) }()

	// Wait on the bus rather than polling Access, which is deliberately read
	// without the session lock.
	wantEpoch := owner.Access().RootEpoch
	deadline := time.After(5 * time.Second)
	caughtUp := false
	for !caughtUp {
		select {
		case ev := <-sub.Events():
			refounded, ok := ev.(RefoundedEvent)
			if ok && refounded.Community == memberSession.CommunityID() && refounded.Epoch == wantEpoch {
				caughtUp = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for the epoch catch-up")
		}
	}
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	waitFor("channel adopted from the new epoch", func() bool {
		return memberSession.ChannelName(ch.ID) != ""
	})
	cancel()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("run: %v", err)
	}
}

// TestAdoptPendingRekeysLeavesUpToDateSessionAlone checks the common path: the
// walk follows every pending rotation once, then stops.
func TestAdoptPendingRekeysLeavesUpToDateSessionAlone(t *testing.T) {
	owner, _, memberClient, member, stale := offlineRefoundFixture(t)
	ctx := context.Background()
	memberSession, err := memberClient.OpenSession(member, stale)
	if err != nil {
		t.Fatalf("member session: %v", err)
	}
	n, err := memberSession.AdoptPendingRekeys(ctx)
	if err != nil {
		t.Fatalf("adopt pending: %v", err)
	}
	if n != 2 {
		t.Fatalf("adopted %d epochs, want 2", n)
	}
	// A second walk has nothing left to follow.
	n, err = memberSession.AdoptPendingRekeys(ctx)
	if err != nil || n != 0 {
		t.Fatalf("second walk = %d, %v; want 0, nil", n, err)
	}
	if got, want := memberSession.Access().RootEpoch, owner.Access().RootEpoch; got != want {
		t.Fatalf("root epoch = %d, want %d", got, want)
	}
}
