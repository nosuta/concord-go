package client

import (
	"context"
	"encoding/hex"
	"fmt"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// TestMembersGroupedOrdersBySection covers the member panel's grouped view
// (GUI-64): the owner first, then server-scope roles by position then id, then
// roleless members, with each member's section id and per-section counts. It
// lets a client page role sections without loading the whole memberlist.
func TestMembersGroupedOrdersBySection(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()

	roleA, err := session.CreateRole(ctx, community.Role{
		Name: "senior", Position: 5, ScopeServer: true,
	}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create roleA: %v", err)
	}
	roleB, err := session.CreateRole(ctx, community.Role{
		Name: "junior", Position: 10, ScopeServer: true,
	}, 1_700_000_001_000)
	if err != nil {
		t.Fatalf("create roleB: %v", err)
	}

	owner := session.Account()
	m1 := (nostr.SecretKey{8}).Public()  // roleA
	m2 := (nostr.SecretKey{9}).Public()  // roleB
	m3 := (nostr.SecretKey{10}).Public() // roleA + roleB (senior = roleA)
	m4 := (nostr.SecretKey{11}).Public() // roleless

	join := func(sk nostr.SecretKey, at wire.Millis) {
		t.Helper()
		wrap := guestbookWrap(
			t,
			session.Access(),
			guestbookRumor(t, sk, community.KindJoinLeave, "join", at),
			sk,
		)
		if err := session.ApplyOpened(
			ctx, community.PlaneGuestbook, [32]byte{}, openGuestbook(t, session.Access(), wrap),
		); err != nil {
			t.Fatalf("join: %v", err)
		}
	}
	join(nostr.SecretKey{3}, 1_700_000_010_000) // owner
	join(nostr.SecretKey{8}, 1_700_000_011_000)
	join(nostr.SecretKey{9}, 1_700_000_012_000)
	join(nostr.SecretKey{10}, 1_700_000_013_000)
	join(nostr.SecretKey{11}, 1_700_000_014_000)

	if err := session.Grant(ctx, m1, [][32]byte{roleA.RoleID}, nil, 1_700_000_020_000); err != nil {
		t.Fatalf("grant m1: %v", err)
	}
	if err := session.Grant(ctx, m2, [][32]byte{roleB.RoleID}, nil, 1_700_000_021_000); err != nil {
		t.Fatalf("grant m2: %v", err)
	}
	if err := session.Grant(ctx, m3, [][32]byte{roleB.RoleID, roleA.RoleID}, nil, 1_700_000_022_000); err != nil {
		t.Fatalf("grant m3: %v", err)
	}

	members, groupOf, groups := session.MembersGrouped()
	roleAHex := hex.EncodeToString(roleA.RoleID[:])
	roleBHex := hex.EncodeToString(roleB.RoleID[:])

	// The distinct sections must appear in display order.
	var order []string
	for _, pk := range members {
		if n := len(order); n == 0 || order[n-1] != groupOf[pk] {
			order = append(order, groupOf[pk])
		}
	}
	wantOrder := []string{"owner", roleAHex, roleBHex, ""}
	if len(order) != len(wantOrder) {
		t.Fatalf("section order = %v, want %v", order, wantOrder)
	}
	for i := range wantOrder {
		if order[i] != wantOrder[i] {
			t.Fatalf("section order = %v, want %v", order, wantOrder)
		}
	}

	for pk, want := range map[nostr.PubKey]string{
		owner: "owner",
		m1:    roleAHex,
		m3:    roleAHex,
		m2:    roleBHex,
		m4:    "",
	} {
		if got := groupOf[pk]; got != want {
			t.Fatalf("group[%s] = %q, want %q", pk.Hex(), got, want)
		}
	}

	wantCounts := map[string]int{
		"owner":  1,
		roleAHex: 2,
		roleBHex: 1,
		"":       1,
	}
	if len(groups) != len(wantCounts) {
		t.Fatalf("groups = %#v, want %d sections", groups, len(wantCounts))
	}
	for _, g := range groups {
		if wantCounts[g.ID] != g.Count {
			t.Fatalf("group %q count = %d, want %d", g.ID, g.Count, wantCounts[g.ID])
		}
	}

	// A later grant changes the grouping: the cache must be rebuilt.
	if err := session.Grant(ctx, m4, [][32]byte{roleB.RoleID}, nil, 1_700_000_030_000); err != nil {
		t.Fatalf("grant m4: %v", err)
	}
	_, groupOf2, _ := session.MembersGrouped()
	if got := groupOf2[m4]; got != roleBHex {
		t.Fatalf("group[m4] after grant = %q, want roleB", got)
	}
}

// TestMembersGroupedIncludesGrantedAuthors covers the case where chat shows a
// role-coloured author that the member list does not: a Grant can be folded
// without a Guestbook entry (the Join never arrived). The grouped member list
// must include them in their role section so both views agree.
func TestMembersGroupedIncludesGrantedAuthors(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()

	role, err := session.CreateRole(ctx, community.Role{
		Name: "senior", Position: 5, ScopeServer: true,
	}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create role: %v", err)
	}
	member := (nostr.SecretKey{42}).Public()
	// No Join/observation for member: only the Grant exists.
	if err := session.Grant(ctx, member, [][32]byte{role.RoleID}, nil, 1_700_000_010_000); err != nil {
		t.Fatalf("grant: %v", err)
	}

	members, groupOf, groups := session.MembersGrouped()
	found := false
	for _, pk := range members {
		if pk == member {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("granted member %s missing from grouped members: %v", member.Hex(), members)
	}
	if got, want := groupOf[member], hex.EncodeToString(role.RoleID[:]); got != want {
		t.Fatalf("group[%s] = %q, want %q", member.Hex(), got, want)
	}
	roleHex := hex.EncodeToString(role.RoleID[:])
	foundGroup := false
	for _, g := range groups {
		if g.ID == roleHex && g.Count == 1 {
			foundGroup = true
		}
	}
	if !foundGroup {
		t.Fatalf("role section missing or wrong count: %#v", groups)
	}
}

// TestMembersGroupedInvalidatedByCompactedSeed covers GUI-69: a member list
// rendered before a Refounding's compacted Role/Grant heads have been seeded
// caches the roleless sections. The seed pass folds those heads through
// ApplyEditionCompacted directly (not applyEditionLocked), so it must invalidate
// the grouped cache or the rendered role sections never appear.
func TestMembersGroupedInvalidatedByCompactedSeed(t *testing.T) {
	ctx := context.Background()

	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ownerKey := nostr.SecretKey{9}
	c, err := New(Config{Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, _ := c.AddAccount(ownerKey)
	created, err := c.CreateCommunity(owner, CommunityOptions{})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	access := created.Access()

	// A fresh joiner over an empty store: the compacted Control Plane is all it
	// ever receives (CORD-06 §3).
	mem2 := store.NewMemStore()
	t.Cleanup(func() { _ = mem2.Close() })
	c2, err := New(Config{Store: mem2})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c2.AddAccount(ownerKey); err != nil {
		t.Fatalf("add account: %v", err)
	}
	session, err := c2.OpenSession(owner, access)
	if err != nil {
		t.Fatalf("open session: %v", err)
	}

	memberKey := nostr.SecretKey{8}
	member := memberKey.Public()
	joinWrap := guestbookWrap(
		t, access, guestbookRumor(t, memberKey, community.KindJoinLeave, "join", 1_700_000_000_000), memberKey,
	)
	if err := session.ApplyOpened(
		ctx, community.PlaneGuestbook, [32]byte{}, openGuestbook(t, access, joinWrap),
	); err != nil {
		t.Fatalf("join: %v", err)
	}

	hexOf := func(id [32]byte) string { return hex.EncodeToString(id[:]) }
	roleID := [32]byte{0x77}
	roleJSON := []byte(fmt.Sprintf(
		`{"role_id":%q,"name":"Admin","position":1,"permissions":"%d","scope":{"kind":"server"}}`,
		hexOf(roleID), community.PermManageRoles))
	grantEID := community.GrantLocator(access.Identity.ID, member)
	grantJSON := []byte(fmt.Sprintf(`{"member":%q,"role_ids":[%q]}`, member.Hex(), hexOf(roleID)))

	// The Role and Grant are compacted heads (version 3, no genesis): buffered
	// until a full fold seeds them.
	prev := [32]byte{0xAA}
	for _, e := range []struct {
		vsk     community.VSK
		eid     [32]byte
		content []byte
	}{
		{community.VSKRole, roleID, roleJSON},
		{community.VSKGrant, grantEID, grantJSON},
	} {
		wrap := controlVSKWrap(t, access, ownerKey, e.vsk, e.eid, 3, &prev, e.content, nil, 1_700_000_000)
		if err := session.ApplyOpened(ctx, community.PlaneControl, [32]byte{}, openControl(t, access, wrap)); err != nil {
			t.Fatalf("apply compacted: %v", err)
		}
	}

	// The member list renders before the seed: the member is roleless and the
	// grouping is cached.
	_, groupOf, _ := session.MembersGrouped()
	if got := groupOf[member]; got != "" {
		t.Fatalf("group[member] before seed = %q, want roleless", got)
	}

	// Load folds the store and seeds the buffered compacted heads.
	if err := session.Load(ctx); err != nil {
		t.Fatalf("load: %v", err)
	}

	_, groupOf2, groups := session.MembersGrouped()
	if got := groupOf2[member]; got != hexOf(roleID) {
		t.Fatalf("group[member] after seed = %q, want role %s", got, hexOf(roleID))
	}
	found := false
	for _, g := range groups {
		if g.ID == hexOf(roleID) && g.Count == 1 {
			found = true
		}
	}
	if !found {
		t.Fatalf("groups after seed = %#v, want the role section", groups)
	}
}

// TestMembersGroupedRolesV2 covers the member panel's role sections on a
// community that switched to Roles v2. A vsk 13 Role is community-wide, so its
// legacy projection must keep ScopeServer set: MembersGrouped skips non-server
// roles, and without it every v2 role collapses into the "Members" section.
func TestMembersGroupedRolesV2(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()
	if _, err := session.PublishGenesis(ctx, "Testville", 1_700_000_000_000); err != nil {
		t.Fatalf("genesis: %v", err)
	}
	if !session.state.Roster.RolesV2Active() {
		t.Fatal("genesis community did not activate Roles v2")
	}

	role, err := session.CreateRole(ctx, community.Role{
		Name: "Mods", Permissions: community.PermBan,
	}, 1_700_000_001_000)
	if err != nil {
		t.Fatalf("create v2 role: %v", err)
	}

	owner := session.Account()
	member := (nostr.SecretKey{12}).Public()
	join := func(sk nostr.SecretKey, at wire.Millis) {
		t.Helper()
		wrap := guestbookWrap(t, session.Access(), guestbookRumor(t, sk, community.KindJoinLeave, "join", at), sk)
		if err := session.ApplyOpened(ctx, community.PlaneGuestbook, [32]byte{}, openGuestbook(t, session.Access(), wrap)); err != nil {
			t.Fatalf("join: %v", err)
		}
	}
	join(nostr.SecretKey{3}, 1_700_000_010_000)  // owner
	join(nostr.SecretKey{12}, 1_700_000_011_000) // role holder

	if err := session.Grant(ctx, member, [][32]byte{role.RoleID}, nil, 1_700_000_020_000); err != nil {
		t.Fatalf("grant: %v", err)
	}

	_, groupOf, groups := session.MembersGrouped()
	roleHex := hex.EncodeToString(role.RoleID[:])
	if got := groupOf[member]; got != roleHex {
		t.Fatalf("group[member] = %q, want v2 role %s", got, roleHex)
	}
	if got := groupOf[owner]; got != "owner" {
		t.Fatalf("group[owner] = %q, want owner", got)
	}
	found := false
	for _, g := range groups {
		if g.ID == roleHex && g.Count == 1 {
			found = true
		}
	}
	if !found {
		t.Fatalf("groups = %#v, want the v2 role section", groups)
	}
}
