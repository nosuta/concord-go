package client

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

func TestCreateAndUpdateChannel(t *testing.T) {
	c, session := newOwnerSession(t)
	ctx := context.Background()

	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "general", Private: true}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create channel: %v", err)
	}
	if !ch.Private || ch.Key == nil || ch.Epoch != 0 {
		t.Fatalf("channel = %#v", ch)
	}
	active := session.ActiveChannels()
	if len(active) != 1 || active[0].ChannelID != ch.ID || active[0].Name != "general" {
		t.Fatalf("active channels = %#v", active)
	}

	// Flipping to public drops the key; flipping back mints a new epoch.
	public, err := session.UpdateChannel(ctx, ch.ID, community.ChannelDefinition{Name: "general", Private: false}, 1_700_000_001_000)
	if err != nil {
		t.Fatalf("update to public: %v", err)
	}
	if public.Private || public.Key != nil {
		t.Fatalf("public channel = %#v", public)
	}
	privatised, err := session.UpdateChannel(ctx, ch.ID, community.ChannelDefinition{Name: "renamed", Private: true}, 1_700_000_002_000)
	if err != nil {
		t.Fatalf("update to private: %v", err)
	}
	if !privatised.Private || privatised.Key == nil || privatised.Epoch != 1 {
		t.Fatalf("privatised channel = %#v", privatised)
	}
	if active := session.ActiveChannels(); active[0].Name != "renamed" {
		t.Fatalf("rename not folded: %#v", active)
	}

	// Three accepted channel editions (create, public, private).
	var channelEditions int
	for _, e := range session.AuditLog() {
		if e.VSK == community.VSKChannel {
			channelEditions++
		}
	}
	if channelEditions != 3 {
		t.Fatalf("channel editions = %d, want 3", channelEditions)
	}
	_ = c
}

func TestDeleteChannelIsTerminal(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "temp"}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := session.DeleteChannel(ctx, ch.ID, 1_700_000_001_000); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if active := session.ActiveChannels(); len(active) != 0 {
		t.Fatalf("deleted channel still active: %#v", active)
	}
	// A later edit must be refused: deletion is terminal (CORD-03 §2).
	if _, err := session.UpdateChannel(ctx, ch.ID, community.ChannelDefinition{Name: "revive"}, 1_700_000_002_000); err == nil {
		t.Fatalf("editing a deleted channel should fail")
	}
}

// TestUpdateChannelPreservesCustom guards the custom round-trip (CORD-03 §2):
// a rename or visibility flip that restates only the fields it owns must not
// drop client-specific keys another client wrote (order, ngit metadata, ...).
func TestUpdateChannelPreservesCustom(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()

	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{
		Name: "general",
		Custom: map[string]json.RawMessage{
			"armada.git":   json.RawMessage(`{"repositories":[]}`),
			"nosuta/order": json.RawMessage(`"a1"`),
		},
	}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := session.UpdateChannel(ctx, ch.ID, community.ChannelDefinition{Name: "renamed"}, 1_700_000_001_000); err != nil {
		t.Fatalf("update: %v", err)
	}
	active := session.ActiveChannels()
	if len(active) != 1 {
		t.Fatalf("active channels = %#v", active)
	}
	if got := string(active[0].Custom["armada.git"]); got != `{"repositories":[]}` {
		t.Fatalf("armada.git custom = %q, want preserved", got)
	}
	if got := string(active[0].Custom["nosuta/order"]); got != `"a1"` {
		t.Fatalf("nosuta/order custom = %q, want preserved", got)
	}
}

// TestUpdateChannelPreservesUnknownFields guards the top-level half of the
// round-trip (CORD-03 §2, CORD-02 §6): fields this client does not interpret,
// such as CORD-03's "view", survive a rename and a terminal deletion.
func TestUpdateChannelPreservesUnknownFields(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()

	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{
		Name: "discussions",
		Extra: map[string]json.RawMessage{
			"view":  json.RawMessage(`"forum"`),
			"topic": json.RawMessage(`"Release notes"`),
		},
	}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := session.UpdateChannel(ctx, ch.ID, community.ChannelDefinition{Name: "renamed"}, 1_700_000_001_000); err != nil {
		t.Fatalf("update: %v", err)
	}
	active := session.ActiveChannels()
	if len(active) != 1 || active[0].Name != "renamed" {
		t.Fatalf("active channels = %#v", active)
	}
	if got := string(active[0].Extra["view"]); got != `"forum"` {
		t.Fatalf("view = %s, want preserved across rename", got)
	}
	if got := string(active[0].Extra["topic"]); got != `"Release notes"` {
		t.Fatalf("topic = %s, want preserved across rename", got)
	}

	// A deletion is an edition like any other and carries the definition
	// content verbatim, so a deleted forum stays recognisable in history.
	if err := session.DeleteChannel(ctx, ch.ID, 1_700_000_002_000); err != nil {
		t.Fatalf("delete: %v", err)
	}
	session.mu.Lock()
	deleted, known := session.state.Channel[ch.ID]
	session.mu.Unlock()
	if !known || !deleted.Deleted {
		t.Fatalf("deleted metadata = %#v, known = %v", deleted, known)
	}
	if got := string(deleted.Extra["view"]); got != `"forum"` {
		t.Fatalf("view = %s, want preserved on deletion", got)
	}
	if got := string(deleted.Extra["topic"]); got != `"Release notes"` {
		t.Fatalf("topic = %s, want preserved on deletion", got)
	}
}

func TestCreateRoleGrantAndBan(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()
	member := (nostr.SecretKey{8}).Public()

	role, err := session.CreateRole(ctx, community.Role{
		Name:        "moderator",
		Position:    5,
		Permissions: community.PermKick | community.PermBan,
		ScopeServer: true,
	}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create role: %v", err)
	}
	if role.RoleID == ([32]byte{}) {
		t.Fatalf("role id was not minted")
	}
	if err := session.Grant(ctx, member, [][32]byte{role.RoleID}, nil, 1_700_000_001_000); err != nil {
		t.Fatalf("grant: %v", err)
	}
	if err := session.SetBanlist(ctx, []nostr.PubKey{member}, 1_700_000_002_000); err != nil {
		t.Fatalf("set banlist: %v", err)
	}

	// The banned member joins, but the banlist subtracts them.
	wrap := guestbookWrap(t, session.Access(), guestbookRumor(t, nostr.SecretKey{8}, community.KindJoinLeave, "join", 1_700_000_003_000), nostr.SecretKey{8})
	if err := session.ApplyOpened(ctx, community.PlaneGuestbook, [32]byte{}, openGuestbook(t, session.Access(), wrap)); err != nil {
		t.Fatalf("apply join: %v", err)
	}
	for _, pk := range session.Members() {
		if pk == member {
			t.Fatalf("banned member appears in the memberlist")
		}
	}

	var roles, grants, bans int
	for _, e := range session.AuditLog() {
		switch e.VSK {
		case community.VSKRole:
			roles++
		case community.VSKGrant:
			grants++
		case community.VSKBanlist:
			bans++
		}
	}
	if roles != 1 || grants != 1 || bans != 1 {
		t.Fatalf("audit roles=%d grants=%d bans=%d, want 1 each", roles, grants, bans)
	}
}

// TestMemberRoles covers the GUI-22 accessor: a member's currently granted
// roles, and nothing for a member with no Grant.
func TestMemberRoles(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()
	member := (nostr.SecretKey{8}).Public()

	role, err := session.CreateRole(ctx, community.Role{
		Name:        "moderator",
		Position:    5,
		Permissions: community.PermKick,
		ScopeServer: true,
	}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create role: %v", err)
	}
	if err := session.Grant(ctx, member, [][32]byte{role.RoleID}, nil, 1_700_000_001_000); err != nil {
		t.Fatalf("grant: %v", err)
	}

	roles := session.MemberRoles(member)
	if len(roles) != 1 || roles[0].RoleID != role.RoleID || roles[0].Name != "moderator" {
		t.Fatalf("member roles = %#v", roles)
	}
	if got := session.MemberRoles((nostr.SecretKey{7}).Public()); len(got) != 0 {
		t.Fatalf("ungranted member roles = %#v, want none", got)
	}
}

func TestKickRemovesMember(t *testing.T) {
	c, session := newOwnerSession(t)
	ctx := context.Background()
	targetKey := nostr.SecretKey{9}
	target := targetKey.Public()

	wrap := guestbookWrap(t, session.Access(), guestbookRumor(t, targetKey, community.KindJoinLeave, "join", 1_700_000_000_000), targetKey)
	if err := session.ApplyOpened(ctx, community.PlaneGuestbook, [32]byte{}, openGuestbook(t, session.Access(), wrap)); err != nil {
		t.Fatalf("apply join: %v", err)
	}
	if st, _ := session.MemberState(target); !st.Present {
		t.Fatalf("target did not join")
	}

	sub := c.Subscribe()
	defer sub.Close()
	if err := session.Kick(ctx, target, 1_700_000_001_000); err != nil {
		t.Fatalf("kick: %v", err)
	}
	st, ok := session.MemberState(target)
	if !ok || st.Present || !st.Kicked {
		t.Fatalf("target state = %#v, %v; want kicked and absent", st, ok)
	}
	// The membership event must name the kicked member, not the kicker.
	ev, ok := receiveEvent(t, sub.Events()).(MembershipEvent)
	if !ok || ev.Member != target || ev.Present || !ev.Kicked {
		t.Fatalf("membership event = %#v, want kicked target %s", ev, target.Hex())
	}
}

func TestMemberCannotCreateRole(t *testing.T) {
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
	member, _ := c.AddAccount(nostr.SecretKey{4})
	memberSession, err := c.OpenSession(member, memberView(ownerSession.Access()))
	if err != nil {
		t.Fatalf("member session: %v", err)
	}
	if _, err := memberSession.CreateRole(context.Background(), community.Role{Name: "x", Position: 1, ScopeServer: true}, 1); err == nil {
		t.Fatalf("non-staff role creation should fail")
	}
}

func TestDissolveSealsSession(t *testing.T) {
	c, session := newOwnerSession(t)
	sub := c.Subscribe()
	defer sub.Close()

	if _, err := session.Dissolve(context.Background(), c.Now()); err != nil {
		t.Fatalf("dissolve: %v", err)
	}
	if !session.Dissolved() {
		t.Fatalf("session not sealed after dissolve")
	}
	ev := receiveDissolved(t, sub.Events())
	if ev.Community != session.CommunityID() || ev.Owner != session.Account() {
		t.Fatalf("dissolved event = %#v", ev)
	}

	member, _ := c.AddAccount(nostr.SecretKey{4})
	memberSession, err := c.OpenSession(member, memberView(session.Access()))
	if err != nil {
		t.Fatalf("member session: %v", err)
	}
	if _, err := memberSession.Dissolve(context.Background(), c.Now()); !errors.Is(err, ErrNotStaff) {
		t.Fatalf("non-owner dissolve = %v, want ErrNotStaff", err)
	}
}

func receiveDissolved(t *testing.T, events <-chan Event) DissolvedEvent {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev := <-events:
			if dissolved, ok := ev.(DissolvedEvent); ok {
				return dissolved
			}
		case <-deadline:
			t.Fatalf("timed out waiting for a dissolved event")
		}
	}
}

// --- helpers ------------------------------------------------------------

func newOwnerSession(t *testing.T) (*Client, *Session) {
	t.Helper()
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
	return c, session
}

func guestbookRumor(t *testing.T, actor nostr.SecretKey, kind nostr.Kind, content string, at wire.Millis) nostr.Event {
	t.Helper()
	r := nostr.Event{
		Kind:      kind,
		PubKey:    actor.Public(),
		CreatedAt: nostr.Timestamp(at / 1000),
		Content:   content,
		Tags:      nostr.Tags{wire.MS(at)},
	}
	r.ID = r.GetID()
	return r
}

func guestbookWrap(t *testing.T, access community.Access, rumor nostr.Event, actor nostr.SecretKey) nostr.Event {
	t.Helper()
	keys, err := community.GuestbookKeys(access)
	if err != nil {
		t.Fatalf("guestbook keys: %v", err)
	}
	set, err := keys.KeySet()
	if err != nil {
		t.Fatalf("key set: %v", err)
	}
	plane := community.NewPlaneStream(set, community.PlaneGuestbook, nil)
	sealKind, _ := community.PlaneGuestbook.SealKind()
	wrap, err := plane.Publish(sealKind, rumor, actor, nil)
	if err != nil {
		t.Fatalf("publish guestbook: %v", err)
	}
	return wrap
}

func openGuestbook(t *testing.T, access community.Access, wrap nostr.Event) stream.Opened {
	t.Helper()
	keys, err := community.GuestbookKeys(access)
	if err != nil {
		t.Fatalf("guestbook keys: %v", err)
	}
	opened, err := stream.OpenEvent(wrap, keys.ReadView())
	if err != nil {
		t.Fatalf("open guestbook: %v", err)
	}
	return opened
}
