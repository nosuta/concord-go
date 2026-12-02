package client

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// TestObservedControlAuthorAppearsInMemberlist covers CORD-02 §5's observed
// authors: the owner signs the genesis Control Plane editions but never posts a
// Guestbook Join, so the fold alone would leave the creator out of their own
// member list. Publishing any valid edition makes the actor observably present.
func TestObservedControlAuthorAppearsInMemberlist(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, _ := c.AddAccount(nostr.SecretKey{3})
	session, err := c.CreateCommunity(owner, CommunityOptions{Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if got := session.Members(); len(got) != 0 {
		t.Fatalf("members before genesis = %v, want none", got)
	}

	if _, err := session.PublishGenesis(context.Background(), "Testville", 1_700_000_000_000); err != nil {
		t.Fatalf("publish genesis: %v", err)
	}
	got := session.Members()
	if len(got) != 1 || got[0] != owner {
		t.Fatalf("members after genesis = %v, want [owner %s]", got, owner.Hex())
	}
}

// TestObservedChatAuthorAppearsInMemberlist covers the other observed-authors
// path: an author who publishes a Chat Plane rumor is present even if their
// Join was never delivered.
func TestObservedChatAuthorAppearsInMemberlist(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "general"}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create channel: %v", err)
	}
	memberKey := nostr.SecretKey{7}
	member := memberKey.Public()
	if containsPubKey(session.Members(), member) {
		t.Fatalf("member present before publishing")
	}

	keys, err := community.ChatKeys(session.Access(), ch)
	if err != nil {
		t.Fatalf("chat keys: %v", err)
	}
	wrap := chatWrap(t, session.Access(), ch, memberKey, "hi", 1_700_000_001_000)
	opened, err := stream.OpenEvent(wrap, keys.ReadView())
	if err != nil {
		t.Fatalf("open chat: %v", err)
	}
	if err := session.ApplyOpened(ctx, community.PlaneChat, ch.ID, opened); err != nil {
		t.Fatalf("apply chat: %v", err)
	}
	if !containsPubKey(session.Members(), member) {
		t.Fatalf("observed chat author missing from memberlist: %v", session.Members())
	}
}

// TestObservationDoesNotResurrectDeparted guards the forward-only rule: a
// message older than a member's Leave must not re-add them, while activity
// newer than the Leave legitimately re-enters them (CORD-02 §5).
func TestObservationDoesNotResurrectDeparted(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "general"}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create channel: %v", err)
	}
	memberKey := nostr.SecretKey{7}
	member := memberKey.Public()

	joinAt := wire.Millis(1_700_000_100_000)
	applyGuestbook := func(content string, at wire.Millis) {
		t.Helper()
		rumor := guestbookRumor(t, memberKey, community.KindJoinLeave, content, at)
		wrap := guestbookWrap(t, session.Access(), rumor, memberKey)
		if err := session.ApplyOpened(ctx, community.PlaneGuestbook, [32]byte{}, openGuestbook(t, session.Access(), wrap)); err != nil {
			t.Fatalf("apply %s: %v", content, err)
		}
	}
	applyGuestbook("join", joinAt)
	leaveAt := joinAt + 1000
	applyGuestbook("leave", leaveAt)
	if containsPubKey(session.Members(), member) {
		t.Fatalf("member still present after leave")
	}

	applyChat := func(at wire.Millis) {
		t.Helper()
		keys, err := community.ChatKeys(session.Access(), ch)
		if err != nil {
			t.Fatalf("chat keys: %v", err)
		}
		wrap := chatWrap(t, session.Access(), ch, memberKey, "x", at)
		opened, err := stream.OpenEvent(wrap, keys.ReadView())
		if err != nil {
			t.Fatalf("open chat: %v", err)
		}
		if err := session.ApplyOpened(ctx, community.PlaneChat, ch.ID, opened); err != nil {
			t.Fatalf("apply chat: %v", err)
		}
	}
	applyChat(leaveAt - 500)
	if containsPubKey(session.Members(), member) {
		t.Fatalf("stale message resurrected a departed member")
	}
	applyChat(leaveAt + 500)
	if !containsPubKey(session.Members(), member) {
		t.Fatalf("fresh activity did not re-enter the member")
	}
}
