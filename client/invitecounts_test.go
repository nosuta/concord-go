package client

import (
	"context"
	"reflect"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// TestInviteJoinCountsTallyAttribution folds two tagged joins and one untagged
// join into the Guestbook and checks the per-attribution tally, including a
// leave dropping a member.
func TestInviteJoinCountsTallyAttribution(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, _ := c.AddAccount(nostr.SecretKey{3})
	session, err := c.CreateCommunity(owner, CommunityOptions{})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	creatorKey := nostr.SecretKey{4}
	aliceKey := nostr.SecretKey{5}
	bobKey := nostr.SecretKey{6}
	creator := creatorKey.Public()

	apply := func(sk nostr.SecretKey, verb string, tags nostr.Tags, at wire.Millis) {
		t.Helper()
		rumor := nostr.Event{
			Kind:      community.KindJoinLeave,
			PubKey:    sk.Public(),
			CreatedAt: nostr.Timestamp(at / 1000),
			Content:   verb,
			Tags:      append(nostr.Tags{wire.MS(at)}, tags...),
		}
		rumor.ID = rumor.GetID()
		wrap := guestbookWrap(t, session.Access(), rumor, sk)
		if err := session.ApplyOpened(ctx, community.PlaneGuestbook, [32]byte{}, openGuestbook(t, session.Access(), wrap)); err != nil {
			t.Fatalf("apply %s: %v", verb, err)
		}
	}

	lobby := nostr.Tag{"invite", creator.Hex(), "lobby"}
	other := nostr.Tag{"invite", creator.Hex(), "other"}
	apply(aliceKey, "join", nostr.Tags{lobby}, 1_700_000_000_000)
	apply(bobKey, "join", nostr.Tags{lobby}, 1_700_000_001_000)
	apply(creatorKey, "join", nostr.Tags{other}, 1_700_000_002_000)
	apply(bobKey, "join", nostr.Tags{}, 1_700_000_003_000) // untagged rejoin

	counts := session.InviteJoinCounts()
	want := []InviteJoinCount{
		{Creator: creator, Label: "lobby", Members: 1, Total: 1},
		{Creator: creator, Label: "other", Members: 1, Total: 1},
	}
	if !reflect.DeepEqual(counts, want) {
		t.Fatalf("counts = %#v, want %#v", counts, want)
	}

	// Alice's Leave keeps the attribution for the cumulative total while the
	// current member count for "lobby" drops to zero.
	apply(aliceKey, "leave", nostr.Tags{}, 1_700_000_004_000)
	want = []InviteJoinCount{
		{Creator: creator, Label: "other", Members: 1, Total: 1},
		{Creator: creator, Label: "lobby", Members: 0, Total: 1},
	}
	if got := session.InviteJoinCounts(); !reflect.DeepEqual(got, want) {
		t.Fatalf("counts after leave = %#v, want %#v", got, want)
	}
}
