package client

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/nosuta/concord-go/pkg/ckdf"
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

// TestHistoryReadsPublishedChannelHistory covers CORD-03 §2: a Channel's
// metadata publishes its earlier Chat Planes as direct group secrets, so a
// fresh joiner at the current root epoch can read pre-refounding messages.
func TestHistoryReadsPublishedChannelHistory(t *testing.T) {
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
	ownerKey := nostr.SecretKey{3}
	owner, err := c.AddAccount(ownerKey)
	if err != nil {
		t.Fatalf("owner account: %v", err)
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
	access := session.Access()
	epoch := access.RootEpoch
	derived, err := ckdf.NewGroupKey(community.LabelChannel, access.CommunityRoot[:], ch.ID[:], &epoch)
	if err != nil {
		t.Fatalf("derive old chat group: %v", err)
	}
	historyRaw, err := json.Marshal([]any{[]any{epoch, hex.EncodeToString(derived.SecretKey[:])}})
	if err != nil {
		t.Fatalf("marshal history: %v", err)
	}
	if _, err := session.UpdateChannel(ctx, ch.ID, community.ChannelDefinition{
		Name:  "general",
		Extra: map[string]json.RawMessage{community.HistoryField: historyRaw},
	}, 1_700_000_002_000); err != nil {
		t.Fatalf("publish history: %v", err)
	}
	if _, err := session.Refound(ctx, RefoundOptions{At: 1_700_000_010_000}); err != nil {
		t.Fatalf("refound: %v", err)
	}
	if _, err := session.SendMessage(ctx, ch.ID, "after", 1_700_000_011_000); err != nil {
		t.Fatalf("send after: %v", err)
	}

	// A fresh device joining at the new root epoch holds only the new root;
	// the earlier plane comes solely from the Channel's published history.
	memberClient, err := New(Config{Pool: pool, Store: memberStore})
	if err != nil {
		t.Fatalf("member client: %v", err)
	}
	memberKey := nostr.SecretKey{4}
	member, err := memberClient.AddAccount(memberKey)
	if err != nil {
		t.Fatalf("member account: %v", err)
	}
	fresh, err := memberClient.OpenSession(member, memberView(session.Access()))
	if err != nil {
		t.Fatalf("fresh session: %v", err)
	}
	if _, err := fresh.SyncState(ctx); err != nil {
		t.Fatalf("fresh state sync: %v", err)
	}
	meta, ok := fresh.ChannelMetadata(ch.ID)
	if !ok || len(meta.Extra[community.HistoryField]) == 0 {
		t.Fatalf("channel metadata lost published history: %+v (ok=%v)", meta, ok)
	}
	if _, err := fresh.SyncChannel(ctx, ch.ID); err != nil {
		t.Fatalf("fresh channel sync: %v", err)
	}
	got := historyContents(t, fresh, ch.ID)
	if !got["before"] || !got["after"] {
		t.Fatalf("fresh joiner history = %v, want both published-history before and current after", got)
	}
}
