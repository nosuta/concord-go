package community

import (
	"errors"
	"reflect"
	"testing"

	"github.com/nosuta/nostr"
)

func TestRoleRumorRoundTrip(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	st, err := NewState(access, 0)
	if err != nil {
		t.Fatal(err)
	}
	roleID, err := NewRoleID()
	if err != nil {
		t.Fatal(err)
	}
	role := Role{
		RoleID:      roleID,
		Name:        "mods",
		Position:    5,
		Permissions: PermManageRoles | PermKick,
		ScopeServer: true,
		Color:       3,
	}
	rumor, err := RoleRumor(owner.Public(), role, 1, nil, nil, nostr.Timestamp(1))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(rumor); err != nil {
		t.Fatal(err)
	}
	folded := st.Roster.Roles()
	if len(folded) != 1 || !reflect.DeepEqual(folded[0], role) {
		t.Fatalf("folded role = %+v want %+v", folded, role)
	}

	// A channel-scoped role keeps its channel binding.
	channelID := [32]byte{0xab}
	scoped, err := RoleRumor(owner.Public(), Role{
		RoleID:    [32]byte{0x99},
		Name:      "channel-mod",
		Position:  6,
		ScopeChan: channelID,
	}, 1, nil, nil, nostr.Timestamp(2))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(scoped); err != nil {
		t.Fatal(err)
	}
	got := st.Roster.Roles()
	var found bool
	for _, r := range got {
		if r.RoleID == ([32]byte{0x99}) {
			found = r.ScopeChan == channelID && !r.ScopeServer
		}
	}
	if !found {
		t.Fatal("channel-scoped role binding lost")
	}
}

func TestGrantRumorRoundTrip(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	st, err := NewState(access, 0)
	if err != nil {
		t.Fatal(err)
	}
	member := nostr.SecretKey{2}
	roleID := [32]byte{0xb1}
	role, err := RoleRumor(owner.Public(), Role{RoleID: roleID, Name: "mods", Position: 5, Permissions: PermBan}, 1, nil, nil, nostr.Timestamp(1))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(role); err != nil {
		t.Fatal(err)
	}

	grant := Grant{Member: member.Public(), RoleIDs: [][32]byte{roleID}, ControlWrap: []byte{1, 2, 3}}
	rumor, err := GrantRumor(owner.Public(), access.Identity.ID, grant, 1, nil, nil, nostr.Timestamp(2))
	if err != nil {
		t.Fatal(err)
	}
	if rumor.Tags[1][1] != hex32(grantLocator(access.Identity.ID, member.Public())) {
		t.Fatal("grant eid must be the member's derived coordinate")
	}
	if err := st.ApplyEdition(rumor); err != nil {
		t.Fatal(err)
	}
	pos, perms := st.Roster.Rank(member.Public())
	if pos != 5 || perms&PermBan == 0 {
		t.Fatalf("rank = %d, perms = %d", pos, perms)
	}

	// An empty role_ids is a revoke: the member drops back to last.
	revoke := Grant{Member: member.Public()}
	_, grantHash, _ := st.Fold.Head(grantLocator(access.Identity.ID, member.Public()))
	revokeRumor, err := GrantRumor(owner.Public(), access.Identity.ID, revoke, 2, &grantHash, nil, nostr.Timestamp(3))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(revokeRumor); err != nil {
		t.Fatal(err)
	}
	if pos, perms := st.Roster.Rank(member.Public()); pos != ^uint32(0) || perms != 0 {
		t.Fatalf("revoked member rank = %d, perms = %d", pos, perms)
	}
}

func TestRoleAndGrantValidate(t *testing.T) {
	if _, err := (Role{Name: ""}).Encode(); !errors.Is(err, ErrRoleDefinition) {
		t.Fatal("empty role name must be refused")
	}
	if _, err := (Role{Name: "x", Position: 0}).Encode(); !errors.Is(err, ErrRoleDefinition) {
		t.Fatal("a role may not claim position 0")
	}
	if _, err := (Role{Name: "x", Position: 1}).Encode(); err != nil {
		t.Fatal(err)
	}
	wide := make([][32]byte, MaxRolesPerGrant+1)
	if _, err := (Grant{RoleIDs: wide}).Encode(); !errors.Is(err, ErrGrantDefinition) {
		t.Fatal("role ceiling must be enforced")
	}
	if _, err := (Grant{}).Encode(); err != nil {
		t.Fatal("an empty grant (revoke) must encode")
	}
}

func TestRoleAndGrantOutrank(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	st, err := NewState(access, 0)
	if err != nil {
		t.Fatal(err)
	}
	communityID := access.Identity.ID

	modRole := [32]byte{0xd1}
	ownerRole, err := RoleRumor(owner.Public(), Role{RoleID: modRole, Name: "mods", Position: 5, Permissions: PermManageRoles, ScopeServer: true}, 1, nil, nil, nostr.Timestamp(1))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(ownerRole); err != nil {
		t.Fatal(err)
	}
	member := nostr.SecretKey{2}
	grantEID := grantLocator(communityID, member.Public())
	ownerGrant, err := GrantRumor(owner.Public(), communityID, Grant{Member: member.Public(), RoleIDs: [][32]byte{modRole}}, 1, nil, nil, nostr.Timestamp(2))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(ownerGrant); err != nil {
		t.Fatal(err)
	}
	_, grantHash, _ := st.Fold.Head(grantEID)
	vac := &Vac{GrantEID: grantEID, Version: 1, Hash: grantHash}

	// A peer-or-above role claim is refused; a strictly lower one is allowed.
	for _, position := range []uint32{4, 5} {
		edition, err := RoleRumor(member.Public(), Role{RoleID: [32]byte{byte(position)}, Name: "peer", Position: position, Permissions: PermKick, ScopeServer: true}, 1, nil, vac, nostr.Timestamp(3))
		if err != nil {
			t.Fatal(err)
		}
		if err := st.ApplyEdition(edition); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("role position %d must be refused, got %v", position, err)
		}
	}
	lower := [32]byte{0xd2}
	lowerEdition, err := RoleRumor(member.Public(), Role{RoleID: lower, Name: "lower", Position: 6, Permissions: PermKick, ScopeServer: true}, 1, nil, vac, nostr.Timestamp(4))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(lowerEdition); err != nil {
		t.Fatalf("a strictly lower role must be creatable: %v", err)
	}

	// Granting a role at the actor's own position is refused.
	peer := nostr.SecretKey{3}
	badGrant, err := GrantRumor(member.Public(), communityID, Grant{Member: peer.Public(), RoleIDs: [][32]byte{modRole}}, 1, nil, vac, nostr.Timestamp(5))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(badGrant); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("granting a peer role must be refused, got %v", err)
	}

	// Granting a strictly lower role is allowed.
	okGrant, err := GrantRumor(member.Public(), communityID, Grant{Member: peer.Public(), RoleIDs: [][32]byte{lower}}, 1, nil, vac, nostr.Timestamp(6))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(okGrant); err != nil {
		t.Fatalf("a lower grant must be allowed: %v", err)
	}

	// A peer cannot revoke a peer: owner grants peer the mod role, then the
	// member tries to strip it.
	peerGrantID := grantLocator(communityID, peer.Public())
	_, lowerGrantHash, _ := st.Fold.Head(peerGrantID)
	peerModGrant, err := GrantRumor(owner.Public(), communityID, Grant{Member: peer.Public(), RoleIDs: [][32]byte{modRole}}, 2, &lowerGrantHash, nil, nostr.Timestamp(7))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(peerModGrant); err != nil {
		t.Fatal(err)
	}
	_, peerHash, _ := st.Fold.Head(peerGrantID)
	revoke, err := GrantRumor(member.Public(), communityID, Grant{Member: peer.Public()}, 3, &peerHash, vac, nostr.Timestamp(8))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(revoke); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("a peer must not strip a peer, got %v", err)
	}
}

func TestAuditLog(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	st, err := NewState(access, 0)
	if err != nil {
		t.Fatal(err)
	}
	roleID := [32]byte{0xc1}
	role, err := RoleRumor(owner.Public(), Role{RoleID: roleID, Name: "mods", Position: 5, Permissions: PermManageRoles}, 1, nil, nil, nostr.Timestamp(10))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(role); err != nil {
		t.Fatal(err)
	}
	_, roleHash, _ := st.Fold.Head(roleID)
	rename, err := RoleRumor(owner.Public(), Role{RoleID: roleID, Name: "moderators", Position: 5, Permissions: PermManageRoles}, 2, &roleHash, nil, nostr.Timestamp(20))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(rename); err != nil {
		t.Fatal(err)
	}
	chID := [32]byte{0x5c}
	channel, err := ChannelRumor(owner.Public(), chID, 1, nil, ChannelDefinition{Name: "general"}, nil, nostr.Timestamp(30))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(channel); err != nil {
		t.Fatal(err)
	}

	history := st.Fold.History(roleID)
	if len(history) != 2 || history[0].Version != 1 || history[1].Version != 2 {
		t.Fatalf("role history = %+v", history)
	}
	log := st.AuditLog()
	if len(log) != 3 {
		t.Fatalf("audit log length = %d", len(log))
	}
	if log[0].CreatedAt != 10 || log[1].CreatedAt != 20 || log[2].CreatedAt != 30 {
		t.Fatalf("audit log must be time-ordered: %+v", log)
	}
	if log[2].VSK != VSKChannel || log[0].VSK != VSKRole {
		t.Fatal("audit log must record entity types")
	}
	if log[0].Actor != owner.Public() {
		t.Fatal("audit log must name the actor")
	}
}

func TestRosterRoleCap(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	st, err := NewState(access, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= MaxRoles+1; i++ {
		var id [32]byte
		id[31] = byte(i)
		rumor, err := RoleRumor(owner.Public(), Role{
			RoleID: id, Name: "r", Position: uint32(i), Permissions: PermKick, ScopeServer: true,
		}, 1, nil, nil, nostr.Timestamp(i))
		if err != nil {
			t.Fatal(err)
		}
		if err := st.ApplyEdition(rumor); err != nil {
			t.Fatal(err)
		}
	}
	roles := st.Roster.Roles()
	if len(roles) != MaxRoles {
		t.Fatalf("roster must cap at %d roles, got %d", MaxRoles, len(roles))
	}
	var highest [32]byte
	highest[31] = byte(MaxRoles + 1)
	for _, r := range roles {
		if r.RoleID == highest {
			t.Fatal("a role outside the 100 lowest must be ignored")
		}
	}
}
