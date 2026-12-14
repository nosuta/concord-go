package client

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/giftwrap"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

// TestLiveGroupsCoalesceScopes pins the merge rule: scopes that differ only by
// address share one live subscription, chat scopes form their own group because
// they also carry ephemeral wraps, and every scope still lands in exactly one
// group.
func TestLiveGroupsCoalesceScopes(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, _ := c.AddAccount(nostr.SecretKey{3})
	session, err := c.CreateCommunity(owner, CommunityOptions{
		Channels: []community.Channel{{ID: [32]byte{7}}, {ID: [32]byte{8}}},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	scopes, err := session.scopes()
	if err != nil {
		t.Fatalf("scopes: %v", err)
	}
	if len(scopes) < 4 {
		t.Fatalf("scopes = %d, want at least control/guestbook/channels", len(scopes))
	}
	groups := session.liveGroups(context.Background(), scopes)
	if len(groups) != 2 {
		t.Fatalf("groups = %d, want 2 (state + chat)", len(groups))
	}

	var chat, state *liveGroup
	for _, g := range groups {
		ephemeral := false
		for _, kind := range g.kinds {
			if kind == giftwrap.KindEphemeralWrap {
				ephemeral = true
			}
		}
		if ephemeral {
			chat = g
		} else {
			state = g
		}
	}
	if chat == nil || state == nil {
		t.Fatalf("missing a group: chat=%v state=%v", chat != nil, state != nil)
	}
	if len(chat.kinds) != 2 || len(state.kinds) != 1 {
		t.Fatalf("kinds chat=%v state=%v", chat.kinds, state.kinds)
	}

	// Each scope appears exactly once, under its own address, and the authors
	// list has no duplicate (one REQ per address set).
	seenScopes := 0
	for _, g := range groups {
		if len(g.authors) != len(g.scopes) {
			t.Fatalf("authors = %d, addresses = %d", len(g.authors), len(g.scopes))
		}
		for _, list := range g.scopes {
			seenScopes += len(list)
		}
	}
	if seenScopes != len(scopes) {
		t.Fatalf("grouped scopes = %d, want %d", seenScopes, len(scopes))
	}
}

// TestLiveSubscriptionCountIsCoalesced covers the wiring: one running session
// opens a state subscription and a chat subscription, not one per plane/channel,
// and a channel's live message still arrives through the merged chat REQ.
func TestLiveSubscriptionCountIsCoalesced(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, _ := c.AddAccount(nostr.SecretKey{3})
	channelID := [32]byte{7}
	session, err := c.CreateCommunity(owner, CommunityOptions{
		Channels: []community.Channel{
			{ID: channelID}, {ID: [32]byte{8}}, {ID: [32]byte{9}},
			{ID: [32]byte{10}}, {ID: [32]byte{11}},
		},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	sub := c.Subscribe()
	defer sub.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = session.Run(ctx) }()
	pool.waitForSubscribers(t, 2)

	if got := pool.subscriberCount(); got != 2 {
		t.Fatalf("live subscriptions = %d, want 2", got)
	}
	filters := pool.subscribeFilterSnapshot()
	if len(filters) != 2 {
		t.Fatalf("filters = %d, want 2", len(filters))
	}
	chatAuthors, stateAuthors := 0, 0
	chatKinds := false
	for _, f := range filters {
		ephemeral := false
		for _, kind := range f.Kinds {
			if kind == giftwrap.KindEphemeralWrap {
				ephemeral = true
			}
		}
		if ephemeral {
			chatKinds = true
			chatAuthors = len(f.Authors)
		} else {
			stateAuthors = len(f.Authors)
		}
	}
	if !chatKinds {
		t.Fatal("no filter carried ephemeral wraps")
	}
	if chatAuthors != 5 || stateAuthors < 4 {
		t.Fatalf("authors chat=%d state=%d, want 5 and at least 4", chatAuthors, stateAuthors)
	}

	// The merged chat subscription still routes a channel's message to it.
	wrap := chatWrap(t, session.Access(), session.Channels()[0], nostr.SecretKey{8}, "coalesced", c.Now())
	pool.emit(wrap)
	if msg := receiveMessage(t, sub.Events()); msg.Content != "coalesced" {
		t.Fatalf("message = %#v", msg)
	}
}
