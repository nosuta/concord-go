package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/communitylist"
	"github.com/nosuta/concord-go/pkg/ordering"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

func TestOrderedChannelsRespectsLegacyPosition(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()
	create := func(name string, pos int) {
		t.Helper()
		_, err := session.CreateChannel(ctx, community.ChannelDefinition{
			Name: name,
			Custom: map[string]json.RawMessage{
				ordering.LegacyKey: json.RawMessage(fmt.Sprintf(`{"position":%d}`, pos)),
			},
		}, 1_700_000_000_000)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
	}
	create("b", 2)
	create("a", 0)
	create("c", 1)

	names := channelNames(session, session.OrderedChannels())
	if got := strings.Join(names, ","); got != "a,c,b" {
		t.Fatalf("order = %q, want a,c,b (Armada legacy positions)", got)
	}
}

func TestMoveChannelReorders(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()
	for _, name := range []string{"one", "two", "three"} {
		if _, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: name}, 1_700_000_000_000); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
	}

	initial := session.OrderedChannels()
	if len(initial) != 3 {
		t.Fatalf("ordered channels = %d, want 3", len(initial))
	}
	last, first := initial[len(initial)-1], initial[0]
	if err := session.MoveChannel(ctx, last.ID, [32]byte{}, first.ID, 1_700_000_100_000); err != nil {
		t.Fatalf("move to front: %v", err)
	}
	ordered := session.OrderedChannels()
	if ordered[0].ID != last.ID {
		t.Fatalf("moved channel is not first: %v", channelNames(session, ordered))
	}

	// Every channel now carries a fractional index; moving again is one write.
	before := ordered[len(ordered)-2]
	if err := session.MoveChannel(ctx, last.ID, before.ID, [32]byte{}, 1_700_000_200_000); err != nil {
		t.Fatalf("move to back: %v", err)
	}
	ordered = session.OrderedChannels()
	if ordered[len(ordered)-1].ID != last.ID {
		t.Fatalf("moved channel is not last: %v", channelNames(session, ordered))
	}
	if pos := session.ActiveChannels()[0].Position(); !community.ValidRankKey(pos) {
		t.Fatalf("move did not persist a protocol position rank key: %q", pos)
	}
}

func TestMemberCannotMoveChannel(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, _ := c.AddAccount(nostr.SecretKey{3})
	ownerSession, err := c.CreateCommunity(owner, CommunityOptions{})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	ch, err := ownerSession.CreateChannel(context.Background(), community.ChannelDefinition{Name: "general"}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create channel: %v", err)
	}
	member, _ := c.AddAccount(nostr.SecretKey{4})
	memberSession, err := c.OpenSession(member, memberView(ownerSession.Access()))
	if err != nil {
		t.Fatalf("member session: %v", err)
	}
	// Fold the Control Plane so the channel definition (and its head) is
	// known; without it the move fails as an unknown channel before the
	// authority check.
	if _, err := memberSession.Sync(context.Background()); err != nil {
		t.Fatalf("member sync: %v", err)
	}
	if err := memberSession.AddChannel(ch); err != nil {
		t.Fatalf("add channel: %v", err)
	}
	if err := memberSession.MoveChannel(context.Background(), ch.ID, [32]byte{}, [32]byte{}, 2); !errors.Is(err, ErrNotStaff) {
		t.Fatalf("move = %v, want ErrNotStaff", err)
	}
}

func TestMoveCommunityReordersRail(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	c, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, err := c.AddAccount(nostr.SecretKey{3})
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	opts := CommunityOptions{Relays: []string{"wss://relay.example"}}
	first, err := c.CreateCommunity(owner, opts)
	if err != nil {
		t.Fatalf("create first: %v", err)
	}
	second, err := c.CreateCommunity(owner, opts)
	if err != nil {
		t.Fatalf("create second: %v", err)
	}
	if err := c.PublishCommunityList(ctx, owner, nostr.Now()); err != nil {
		t.Fatalf("publish list: %v", err)
	}

	// Move the second community to the top of the rail.
	if err := c.MoveCommunity(ctx, owner, second.CommunityID(), [32]byte{}, first.CommunityID(), nostr.Now()); err != nil {
		t.Fatalf("move community: %v", err)
	}
	if got := railOrderIDs(c, owner); len(got) != 2 || got[0] != second.CommunityID() {
		t.Fatalf("rail order = %x, want the moved community first", got)
	}
	if second.Order() == "" {
		t.Fatalf("moved community did not get an order key")
	}

	// The rail order persists across a restart from the same store.
	fresh, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new fresh client: %v", err)
	}
	freshOwner, err := fresh.AddAccount(nostr.SecretKey{3})
	if err != nil {
		t.Fatalf("add fresh account: %v", err)
	}
	if _, err := fresh.Restore(ctx); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if got := railOrderIDs(fresh, freshOwner); len(got) != 2 || got[0] != second.CommunityID() {
		t.Fatalf("restored rail order = %x, want the moved community first", got)
	}
}

func railOrderIDs(c *Client, account nostr.PubKey) [][32]byte {
	var out [][32]byte
	for _, s := range c.OrderedSessions() {
		if s.Account() == account {
			out = append(out, s.CommunityID())
		}
	}
	return out
}

// TestMoveChannelSkipsUnfoldedHeldChannel guards the backfill path: a channel
// whose key material is held but whose Control Plane edition is not folded
// (a stale persisted key) must not fail the whole reorder.
func TestMoveChannelSkipsUnfoldedHeldChannel(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()
	a, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "a"}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create a: %v", err)
	}
	b, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "b"}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create b: %v", err)
	}
	stale := community.Channel{ID: [32]byte{0xAA}}
	if err := session.AddChannel(stale); err != nil {
		t.Fatalf("add stale held channel: %v", err)
	}
	if err := session.MoveChannel(ctx, b.ID, [32]byte{}, a.ID, 1_700_000_100_000); err != nil {
		t.Fatalf("move: %v", err)
	}
	if got := session.OrderedChannels(); got[0].ID != b.ID {
		t.Fatalf("moved channel is not first: %v", channelNames(session, got))
	}
}

// TestMoveCommunityPublishesBestEffort guards that a relay rejecting the
// Community List publish does not fail the rail reorder: the order is persisted
// locally and reaches whichever relays accept it.
func TestMoveCommunityPublishesBestEffort(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	c, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, err := c.AddAccount(nostr.SecretKey{3})
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	opts := CommunityOptions{Relays: []string{"wss://relay.example"}}
	first, err := c.CreateCommunity(owner, opts)
	if err != nil {
		t.Fatalf("create first: %v", err)
	}
	second, err := c.CreateCommunity(owner, opts)
	if err != nil {
		t.Fatalf("create second: %v", err)
	}
	pool.failPublishes(errors.New("auth-required: authenticate to publish events"))

	if err := c.MoveCommunity(ctx, owner, second.CommunityID(), [32]byte{}, first.CommunityID(), nostr.Now()); err != nil {
		t.Fatalf("move community must not fail on a relay publish error: %v", err)
	}
	if got := railOrderIDs(c, owner); len(got) != 2 || got[0] != second.CommunityID() {
		t.Fatalf("rail order not applied locally: %x", got)
	}
}

// TestSeedCommunityOrderLastWriterWins guards that a background Community List
// sync applies the newest rail order (with a deterministic tiebreak), and that
// an older remote entry cannot revert a newer local reorder.
func TestSeedCommunityOrderLastWriterWins(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, err := c.AddAccount(nostr.SecretKey{3})
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	local, err := c.CreateCommunity(owner, CommunityOptions{})
	if err != nil {
		t.Fatalf("create local: %v", err)
	}
	local.setOrder("a1", 100)

	// An older remote edit must not clobber the newer local one.
	c.seedCommunityOrder(ctx, local, communitylist.Entry{
		CommunityID: local.CommunityID(),
		Custom: map[string]json.RawMessage{
			ordering.Key:   json.RawMessage(`"a0"`),
			ordering.AtKey: json.RawMessage(`50`),
		},
	})
	if got := local.Order(); got != "a1" {
		t.Fatalf("older remote clobbered local order = %q, want a1", got)
	}

	// A remote edit with the same timestamp must not replace the local one: a
	// merged/stale fragment with an equal timestamp is not "newer".
	c.seedCommunityOrder(ctx, local, communitylist.Entry{
		CommunityID: local.CommunityID(),
		Custom: map[string]json.RawMessage{
			ordering.Key:   json.RawMessage(`"a0"`),
			ordering.AtKey: json.RawMessage(`100`),
		},
	})
	if got := local.Order(); got != "a1" {
		t.Fatalf("equal-timestamp remote replaced local = %q, want a1", got)
	}

	// A newer remote edit from another device wins.
	c.seedCommunityOrder(ctx, local, communitylist.Entry{
		CommunityID: local.CommunityID(),
		Custom: map[string]json.RawMessage{
			ordering.Key:   json.RawMessage(`"a0"`),
			ordering.AtKey: json.RawMessage(`150`),
		},
	})
	if got := local.Order(); got != "a0" {
		t.Fatalf("newer remote not applied = %q, want a0", got)
	}

	// A session with no order still adopts the remote one.
	fresh, err := c.CreateCommunity(owner, CommunityOptions{})
	if err != nil {
		t.Fatalf("create fresh: %v", err)
	}
	c.seedCommunityOrder(ctx, fresh, communitylist.Entry{
		CommunityID: fresh.CommunityID(),
		Custom: map[string]json.RawMessage{
			ordering.Key:   json.RawMessage(`"Zz"`),
			ordering.AtKey: json.RawMessage(`10`),
		},
	})
	if got := fresh.Order(); got != "Zz" {
		t.Fatalf("fresh order = %q, want Zz", got)
	}
}

func channelNames(session *Session, channels []community.Channel) []string {
	out := make([]string, 0, len(channels))
	for _, ch := range channels {
		out = append(out, session.ChannelName(ch.ID))
	}
	return out
}
