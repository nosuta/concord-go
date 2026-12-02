package client

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

// TestHistorySpansRekey covers reading a channel's history across a CORD-06
// refound, including a restart: messages sent before the rotation live under
// the old epoch's Chat Plane address, so History (and "load older") must include
// the retained superseded scope, not only the current one.
func TestHistorySpansRekey(t *testing.T) {
	ctx := context.Background()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: newFakePool(), Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, err := c.AddAccount(nostr.SecretKey{3})
	if err != nil {
		t.Fatalf("add account: %v", err)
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
	if _, err := session.Refound(ctx, RefoundOptions{At: 1_700_000_010_000}); err != nil {
		t.Fatalf("refound: %v", err)
	}
	if _, err := session.SendMessage(ctx, ch.ID, "after", 1_700_000_011_000); err != nil {
		t.Fatalf("send after: %v", err)
	}

	assertBothEpochs := func(t *testing.T, s *Session) {
		t.Helper()
		messages, err := s.History(ctx, ch.ID, 0)
		if err != nil {
			t.Fatalf("history: %v", err)
		}
		got := map[string]bool{}
		for _, m := range messages {
			got[m.Content] = true
		}
		if !got["before"] || !got["after"] {
			t.Fatalf("history = %v, want both before (old epoch) and after (new epoch)", messages)
		}
	}
	assertBothEpochs(t, session)

	// A restart must keep the superseded epoch's keys so its history stays
	// readable; the scopes are persisted with the session.
	c2, err := New(Config{Pool: newFakePool(), Store: mem})
	if err != nil {
		t.Fatalf("new client 2: %v", err)
	}
	if _, err := c2.AddAccount(nostr.SecretKey{3}); err != nil {
		t.Fatalf("add account 2: %v", err)
	}
	restored, err := c2.Restore(ctx)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if len(restored) != 1 {
		t.Fatalf("restored %d sessions, want 1", len(restored))
	}
	assertBothEpochs(t, restored[0])
}
