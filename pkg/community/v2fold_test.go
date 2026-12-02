package community

import (
	"bytes"
	"testing"

	"github.com/nosuta/nostr"
)

// v2TestEdition builds a rumor the way a Roles v2 client does: vsk 13..18
// editions are marked (bound to this Community), older kinds are not.
func v2TestEdition(t *testing.T, a Access, actor nostr.SecretKey, vsk VSK, eid [32]byte, version uint64, prev *[32]byte, content []byte, vac *Vac) (nostr.Event, [32]byte) {
	t.Helper()
	created := nostr.Timestamp(1700000000 + int64(version))
	if vsk13plus(vsk) {
		rumor, err := EditionRumorMarked(actor.Public(), vsk, eid, version, prev, content, vac, EditionBinding(a.Identity.ID), created)
		if err != nil {
			t.Fatal(err)
		}
		return rumor, MarkedEditionHash(eid, version, prev, content, actor.Public())
	}
	rumor, err := EditionRumor(actor.Public(), vsk, eid, version, prev, content, vac, created)
	if err != nil {
		t.Fatal(err)
	}
	return rumor, EditionHash(eid, version, prev, content)
}

func v2TestState(t *testing.T) (*State, Access, nostr.SecretKey) {
	t.Helper()
	a := testAccess(t)
	st, err := NewState(a, 0)
	if err != nil {
		t.Fatal(err)
	}
	return st, a, nostr.SecretKey{1} // testAccess's owner
}

func TestRolesV2ActivationAndRank(t *testing.T) {
	st, a, owner := v2TestState(t)
	cid := a.Identity.ID
	mod := nostr.SecretKey{6}
	modRole := [32]byte{0xa1}
	otherRole := [32]byte{0xb2}

	roleContent, err := EncodeRoleV2(RoleV2{
		RoleID: modRole, Name: "Mods", Rank: "M",
		Permissions: PermManageRoles | PermBan, Display: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Before activation a marked vsk 13 Role by anyone is refused: the
	// legacy fold knows no bit that can authorize a vsk 13 edition.
	ed, _ := v2TestEdition(t, a, mod, VSKRoleV2, modRole, 1, nil, roleContent, nil)
	if err := st.ApplyEdition(ed); err == nil {
		t.Fatal("vsk 13 Role accepted before activation")
	}

	// The owner's @everyone activates Roles v2 and carries the standing
	// Channel list (CORD-04 §2).
	everyContent, err := EncodeEveryone(Everyone{Permissions: EveryoneDefaultPerms, Legacy: [][32]byte{{0x5c}}})
	if err != nil {
		t.Fatal(err)
	}
	ed, _ = v2TestEdition(t, a, owner, VSKRoleV2, EveryoneLocator(cid), 1, nil, everyContent, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	if !st.Roster.v2.active {
		t.Fatal("community did not activate Roles v2")
	}

	// Owner publishes the Role, then grants it to the mod (vsk 3 stays
	// unmarked and still carries the staff key in real clients).
	ed, _ = v2TestEdition(t, a, owner, VSKRoleV2, modRole, 1, nil, roleContent, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	grant, err := (Grant{Member: mod.Public(), RoleIDs: [][32]byte{modRole}}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	ed, _ = v2TestEdition(t, a, owner, VSKGrant, grantLocator(cid, mod.Public()), 1, nil, grant, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}

	pos, perms := st.Roster.Rank(mod.Public())
	if pos == 0 || pos == ^uint32(0) {
		t.Errorf("mod position = %d, want a real rank", pos)
	}
	if perms&PermManageRoles == 0 || perms&EveryoneDefaultPerms != EveryoneDefaultPerms {
		t.Errorf("mod permissions = %b (missing staff or @everyone bits)", perms)
	}
	roles := st.Roster.MemberRoles(mod.Public())
	if len(roles) != 1 || roles[0].RankKey != "M" {
		t.Errorf("member roles = %+v, want one role at rank M", roles)
	} else if !roles[0].ScopeServer {
		// vsk 13 Roles are community-wide; a false scope makes the legacy
		// member-panel grouping drop the role and bury the member in "Members".
		t.Error("v2 role projected without server scope")
	}
	if !st.Roster.CanAct(mod.Public(), nostr.SecretKey{7}.Public(), PermBan) {
		t.Error("mod with BAN via role bits should outrank a roleless member")
	}
	if st.Roster.CanAct(mod.Public(), owner.Public(), PermBan) {
		t.Error("mod must not outrank the owner")
	}

	// Downward support: the mod may create a Role BELOW rank M, but not
	// one at or above their own rank (§3).
	content, err := EncodeRoleV2(RoleV2{RoleID: otherRole, Name: "Helpers", Rank: "N", Permissions: PermManageMessages})
	if err != nil {
		t.Fatal(err)
	}
	ed, _ = v2TestEdition(t, a, mod, VSKRoleV2, otherRole, 1, nil, content, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Errorf("role below the signer should stand: %v", err)
	}
	aboveContent, err := EncodeRoleV2(RoleV2{RoleID: [32]byte{0xc3}, Name: "Admins", Rank: "L", Permissions: PermManageRoles})
	if err != nil {
		t.Fatal(err)
	}
	ed, _ = v2TestEdition(t, a, mod, VSKRoleV2, [32]byte{0xc3}, 1, nil, aboveContent, nil)
	if err := st.ApplyEdition(ed); err == nil {
		t.Error("role above the signer must be refused (downward support)")
	}
}

func TestRolesV2MarkedEnforcement(t *testing.T) {
	st, a, owner := v2TestState(t)
	cid := a.Identity.ID
	roleID := [32]byte{0xa1}
	content, err := EncodeRoleV2(RoleV2{RoleID: roleID, Name: "Mods", Rank: "M", Permissions: PermManageRoles})
	if err != nil {
		t.Fatal(err)
	}

	// An unmarked vsk 13 edition is never valid (CORD-04 §1).
	unmarked, err := EditionRumor(owner.Public(), VSKRoleV2, roleID, 1, nil, content, nil, 1700000000)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(unmarked); err == nil {
		t.Error("unmarked vsk 13 edition accepted")
	}

	// A marked edition bound to another Community is refused, even by the
	// owner — the eb tag is what stops an edition being lifted between them.
	foreign := EditionBinding(cid)
	foreign[0] ^= 0xff
	rumor, err := EditionRumorMarked(owner.Public(), VSKRoleV2, roleID, 1, nil, content, nil, foreign, 1700000000)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(rumor); err == nil {
		t.Error("edition bound to another community accepted")
	}
}

func TestRolesV2ForkTiebreakAndExtendedBranch(t *testing.T) {
	a := testAccess(t)
	v := newRolesV2(a.Identity.ID, a.Identity.Owner)
	roleID := [32]byte{0xa1}
	mod, admin := nostr.SecretKey{6}, nostr.SecretKey{7}
	content, err := EncodeRoleV2(RoleV2{RoleID: roleID, Name: "Mods", Rank: "M", Permissions: PermManageRoles})
	if err != nil {
		t.Fatal(err)
	}
	// Two rival vsk 13 editions at version 1, from signers of different
	// rank. The higher authority wins whichever order the relay serves.
	edA, hashA := v2TestEdition(t, a, mod, VSKRoleV2, roleID, 1, nil, content, nil)
	roleB := content
	edB, hashB := v2TestEdition(t, a, admin, VSKRoleV2, roleID, 1, nil, roleB, nil)
	if edA.ID == edB.ID {
		t.Fatal("rivals must have different rumor ids")
	}
	// Seed ranks for both signers via a grant at rank M (admin rank "K").
	for _, sk := range []nostr.SecretKey{mod, admin} {
		g, _ := (Grant{Member: sk.Public(), RoleIDs: [][32]byte{roleID}}).Encode()
		ge, _ := v2TestEdition(t, a, nostr.SecretKey{1}, VSKGrant, grantLocator(a.Identity.ID, sk.Public()), 1, nil, g, nil)
		if err := v.apply(parseV2Edition(t, ge), EditionHash(grantLocator(a.Identity.ID, sk.Public()), 1, nil, g)); err != nil {
			t.Fatal(err)
		}
	}
	if err := v.apply(parseV2Edition(t, edA), hashA); err != nil {
		t.Fatal(err)
	}
	if err := v.apply(parseV2Edition(t, edB), hashB); err != nil {
		t.Fatal(err)
	}
	head, ok := v.head(roleID)
	if !ok {
		t.Fatal("no head")
	}
	// Both signers tie on rank (they share the same Role), so the lower
	// rumor id must decide.
	want := edA.ID
	if bytes.Compare(edB.ID[:], edA.ID[:]) < 0 {
		want = edB.ID
	}
	if head.edition.Rumor.ID != want {
		t.Errorf("head id = %x, want %x", head.edition.Rumor.ID, want)
	}

	// A child that extends one branch settles the fork: even an owner's
	// rival at v1 does not strand the branch the chain actually continued.
	rival, rivalHash := v2TestEdition(t, a, nostr.SecretKey{1}, VSKRoleV2, roleID, 1, nil, content, nil)
	if err := v.apply(parseV2Edition(t, rival), rivalHash); err != nil {
		t.Fatal(err)
	}
	extension, extHash := v2TestEdition(t, a, mod, VSKRoleV2, roleID, 2, &hashA, content, nil)
	if err := v.apply(parseV2Edition(t, extension), extHash); err != nil {
		t.Fatal(err)
	}
	head, _ = v.head(roleID)
	if head.edition.Version != 2 || head.hash != extHash {
		t.Errorf("extended fork not followed: head version %d hash %x, want v2 %x", head.edition.Version, head.hash, extHash)
	}
}

// TestRolesV2ForkArrivalOrder verifies the headline property of CORD-04 §1:
// two relays serving the same-version rivals in opposite orders converge on
// the same head. Through State, not just the v2.head() utility.
func TestRolesV2ForkArrivalOrder(t *testing.T) {
	build := func(order []int) (*State, [32]byte) {
		st, a, owner := v2TestState(t)
		cid := a.Identity.ID
		every, err := EncodeEveryone(Everyone{Permissions: EveryoneDefaultPerms, Legacy: [][32]byte{{0x5c}}})
		if err != nil {
			t.Fatal(err)
		}
		ed, _ := v2TestEdition(t, a, owner, VSKRoleV2, EveryoneLocator(cid), 1, nil, every, nil)
		if err := st.ApplyEdition(ed); err != nil {
			t.Fatal(err)
		}
		roleID := [32]byte{0xa1}
		mod := nostr.SecretKey{6}
		modRole, err := EncodeRoleV2(RoleV2{RoleID: roleID, Name: "Mods", Rank: "M", Permissions: PermManageRoles})
		if err != nil {
			t.Fatal(err)
		}
		ed, _ = v2TestEdition(t, a, owner, VSKRoleV2, roleID, 1, nil, modRole, nil)
		if err := st.ApplyEdition(ed); err != nil {
			t.Fatal(err)
		}
		grant, _ := (Grant{Member: mod.Public(), RoleIDs: [][32]byte{roleID}}).Encode()
		ed, _ = v2TestEdition(t, a, owner, VSKGrant, grantLocator(cid, mod.Public()), 1, nil, grant, nil)
		if err := st.ApplyEdition(ed); err != nil {
			t.Fatal(err)
		}
		// Rivals at version 1: owner's wins by authority, the mod's is a
		// lower-authority same-version branch.
		rivalID := [32]byte{0xb2}
		ownerContent, _ := EncodeRoleV2(RoleV2{RoleID: rivalID, Name: "Owner", Rank: "N", Permissions: PermBan})
		modContent, _ := EncodeRoleV2(RoleV2{RoleID: rivalID, Name: "Mod", Rank: "N", Permissions: PermBan})
		ownerEd, ownerHash := v2TestEdition(t, a, owner, VSKRoleV2, rivalID, 1, nil, ownerContent, nil)
		modEd, _ := v2TestEdition(t, a, mod, VSKRoleV2, rivalID, 1, nil, modContent, nil)
		rumors := []nostr.Event{ownerEd, modEd}
		for _, i := range order {
			if err := st.ApplyEdition(rumors[i]); err != nil {
				t.Fatalf("rival apply: %v", err)
			}
		}
		return st, ownerHash
	}

	for _, order := range [][]int{{0, 1}, {1, 0}} {
		st, wantHash := build(order)
		head, hash, ok := st.Fold.Head([32]byte{0xb2})
		if !ok {
			t.Fatalf("order %v: no head", order)
		}
		if hash != wantHash || head.Marked == false {
			t.Errorf("order %v: head hash %x, want owner's %x", order, hash, wantHash)
		}
		roles := st.Roster.Roles()
		found := false
		for _, r := range roles {
			if r.RoleID == [32]byte{0xb2} {
				found = true
				if r.Name != "Owner" {
					t.Errorf("order %v: projected role name = %q, want Owner", order, r.Name)
				}
			}
		}
		if !found {
			t.Errorf("order %v: rival role missing from Roster", order)
		}
	}
}

// TestRolesV2BanVoidsEditionsExceptTenure checks CORD-04 §4/§9: banning a
// member removes their Control editions from the fold, but a Tenure that
// seals an exact edition hash keeps that decision standing.
func TestRolesV2BanVoidsEditionsExceptTenure(t *testing.T) {
	st, a, owner := v2TestState(t)
	cid := a.Identity.ID
	every, _ := EncodeEveryone(Everyone{Permissions: EveryoneDefaultPerms, Legacy: [][32]byte{{0x5c}}})
	ed, _ := v2TestEdition(t, a, owner, VSKRoleV2, EveryoneLocator(cid), 1, nil, every, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	mod, modRoleID, target := nostr.SecretKey{6}, [32]byte{0xa1}, [32]byte{0xb2}
	// The mod's own Role at rank M carries MANAGE_ROLES; the Role they edit
	// sits at rank N, strictly below them (§3: equal cannot act on equal).
	modRole, _ := EncodeRoleV2(RoleV2{RoleID: modRoleID, Name: "Mods", Rank: "M", Permissions: PermManageRoles})
	ed, _ = v2TestEdition(t, a, owner, VSKRoleV2, modRoleID, 1, nil, modRole, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	grant, _ := (Grant{Member: mod.Public(), RoleIDs: [][32]byte{modRoleID}}).Encode()
	ed, _ = v2TestEdition(t, a, owner, VSKGrant, grantLocator(cid, mod.Public()), 1, nil, grant, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	role, _ := EncodeRoleV2(RoleV2{RoleID: target, Name: "Helpers", Rank: "N", Permissions: PermManageMessages})
	ed, baseHash := v2TestEdition(t, a, owner, VSKRoleV2, target, 1, nil, role, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	change, _ := EncodeRoleV2(RoleV2{RoleID: target, Name: "Renamed by mod", Rank: "N", Permissions: PermManageMessages})
	ed, modHash := v2TestEdition(t, a, mod, VSKRoleV2, target, 2, &baseHash, change, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	if _, hash, _ := st.Fold.Head(target); hash != modHash {
		t.Fatal("mod's edition did not become the head before the ban")
	}
	ban, _ := encodeBanlistForTest(Banlist{Members: []nostr.PubKey{mod.Public()}})
	ed, _ = v2TestEdition(t, a, owner, VSKBanlist, BanlistLocator(cid), 1, nil, ban, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatalf("banlist: %v", err)
	}
	if _, hash, _ := st.Fold.Head(target); hash != baseHash {
		t.Errorf("banned member's edition still head: %x, want %x", hash, baseHash)
	}
	// A Tenure sealed by the owner names that hash; the decision stands
	// again even though the author stays banned.
	tenure, _ := EncodeTenure(Tenure{Member: mod.Public(), Sealed: []SealedStanding{{
		Rank: "M", Permissions: PermManageRoles, Heads: [][32]byte{modHash},
	}}})
	ed, _ = v2TestEdition(t, a, owner, VSKTenure, TenureLocator(cid, mod.Public(), owner.Public()), 1, nil, tenure, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatalf("tenure: %v", err)
	}
	if _, hash, _ := st.Fold.Head(target); hash != modHash {
		t.Errorf("sealed edition did not stand again: %x, want %x", hash, modHash)
	}
}

// TestRolesV2StepDownAfterStrip checks §1's refuse-downgrade: once the
// signer loses the rank that admitted their edition, the head steps back to
// the predecessor, and an exact Tenure seal brings the decision back.
func TestRolesV2StepDownAfterStrip(t *testing.T) {
	st, a, owner := v2TestState(t)
	cid := a.Identity.ID
	every, _ := EncodeEveryone(Everyone{Permissions: EveryoneDefaultPerms, Legacy: [][32]byte{{0x5c}}})
	ed, _ := v2TestEdition(t, a, owner, VSKRoleV2, EveryoneLocator(cid), 1, nil, every, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	mod, modRole, target := nostr.SecretKey{6}, [32]byte{0xa1}, [32]byte{0xb2}
	role, _ := EncodeRoleV2(RoleV2{RoleID: modRole, Name: "Mods", Rank: "M", Permissions: PermManageRoles})
	ed, _ = v2TestEdition(t, a, owner, VSKRoleV2, modRole, 1, nil, role, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	grant, _ := (Grant{Member: mod.Public(), RoleIDs: [][32]byte{modRole}}).Encode()
	ed, _ = v2TestEdition(t, a, owner, VSKGrant, grantLocator(cid, mod.Public()), 1, nil, grant, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	base, _ := EncodeRoleV2(RoleV2{RoleID: target, Name: "Helpers", Rank: "N", Permissions: PermManageMessages})
	ed, baseHash := v2TestEdition(t, a, owner, VSKRoleV2, target, 1, nil, base, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	change, _ := EncodeRoleV2(RoleV2{RoleID: target, Name: "Changed by mod", Rank: "N", Permissions: PermManageMessages})
	ed, modHash := v2TestEdition(t, a, mod, VSKRoleV2, target, 2, &baseHash, change, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	if _, hash, _ := st.Fold.Head(target); hash != modHash {
		t.Fatal("mod's edition did not stand before the strip")
	}
	// The owner strips the mod's only Role: the mod's edition is now
	// unauthorized (and unsealed), so the head steps down to v1.
	strip, _ := (Grant{Member: mod.Public(), RoleIDs: nil}).Encode()
	ed, _ = v2TestEdition(t, a, owner, VSKGrant, grantLocator(cid, mod.Public()), 2, func() *[32]byte {
		_, h, _ := st.Fold.Head(grantLocator(cid, mod.Public()))
		return &h
	}(), strip, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatalf("strip: %v", err)
	}
	if _, hash, ok := st.Fold.Head(target); !ok || hash != baseHash {
		t.Errorf("head did not step down: %x (ok=%v), want %x", hash, ok, baseHash)
	}
	// A Tenure from the owner seals the exact hash; the decision stands.
	tenure, _ := EncodeTenure(Tenure{Member: mod.Public(), Sealed: []SealedStanding{{
		Rank: "M", Permissions: PermManageRoles, Heads: [][32]byte{modHash},
	}}})
	ed, _ = v2TestEdition(t, a, owner, VSKTenure, TenureLocator(cid, mod.Public(), owner.Public()), 1, nil, tenure, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatalf("tenure: %v", err)
	}
	if _, hash, _ := st.Fold.Head(target); hash != modHash {
		t.Errorf("sealed edition did not stand again: %x, want %x", hash, modHash)
	}
}

func TestRolesV2RoleDeletionIsTerminal(t *testing.T) {
	st, a, owner := v2TestState(t)
	cid := a.Identity.ID
	every, _ := EncodeEveryone(Everyone{Permissions: EveryoneDefaultPerms, Legacy: [][32]byte{{0x5c}}})
	ed, _ := v2TestEdition(t, a, owner, VSKRoleV2, EveryoneLocator(cid), 1, nil, every, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	roleID := [32]byte{0xa1}
	live, _ := EncodeRoleV2(RoleV2{RoleID: roleID, Name: "Mods", Rank: "M", Permissions: PermManageRoles})
	ed, hash := v2TestEdition(t, a, owner, VSKRoleV2, roleID, 1, nil, live, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	deleted, _ := EncodeRoleV2(RoleV2{RoleID: roleID, Deleted: true})
	ed, delHash := v2TestEdition(t, a, owner, VSKRoleV2, roleID, 2, &hash, deleted, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	if _, current, _ := st.Fold.Head(roleID); current != delHash {
		t.Fatalf("deletion is not the head: %x", current)
	}
	// An authorized later edition cannot revive the id (§2).
	revive, _ := EncodeRoleV2(RoleV2{RoleID: roleID, Name: "Mods again", Rank: "M", Permissions: PermManageRoles})
	ed, _ = v2TestEdition(t, a, owner, VSKRoleV2, roleID, 3, &delHash, revive, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	for _, role := range st.Roster.Roles() {
		if role.RoleID == roleID {
			t.Fatal("a deleted Role was revived by a later edition")
		}
	}
}

// TestRolesV2LegacyChannelFilter pins CORD-04 §2's replay guard: after the
// switch, an unmarked Channel edition counts only for a Channel the owner's
// switching @everyone listed.
func TestRolesV2LegacyChannelFilter(t *testing.T) {
	st, a, owner := v2TestState(t)
	cid := a.Identity.ID
	listed, foreign := [32]byte{0x5c}, [32]byte{0x99}
	every, _ := EncodeEveryone(Everyone{Permissions: EveryoneDefaultPerms, Legacy: [][32]byte{listed}})
	ed, _ := v2TestEdition(t, a, owner, VSKRoleV2, EveryoneLocator(cid), 1, nil, every, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	content := []byte(`{"name":"channel","private":false}`)

	// An unmarked edition for an unlisted Channel is refused even when the
	// owner signs it — it could be a Channel replayed from elsewhere.
	unmarked, err := EditionRumor(owner.Public(), VSKChannel, foreign, 1, nil, content, nil, 1700000000)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(unmarked); err == nil {
		t.Error("unlisted unmarked Channel edition accepted")
	}
	// The listed Channel still reads as before.
	listedEd, err := EditionRumor(owner.Public(), VSKChannel, listed, 1, nil, content, nil, 1700000000)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(listedEd); err != nil {
		t.Errorf("listed Channel edition refused: %v", err)
	}
	// A properly marked Channel edition needs no legacy listing.
	marked, err := EditionRumorMarked(owner.Public(), VSKChannel, foreign, 1, nil, content, nil, EditionBinding(cid), 1700000000)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(marked); err != nil {
		t.Errorf("marked Channel edition refused: %v", err)
	}
}

// TestRolesV2SealedStandingData feeds the Tenure writer (CORD-04 §9): the
// rank/role bits of a member about to be stripped and the Control heads they
// authored, which the reduction must seal before it lands.
func TestRolesV2SealedStandingData(t *testing.T) {
	st, a, owner := v2TestState(t)
	cid := a.Identity.ID
	every, _ := EncodeEveryone(Everyone{Permissions: EveryoneDefaultPerms, Legacy: [][32]byte{{0x5c}}})
	ed, _ := v2TestEdition(t, a, owner, VSKRoleV2, EveryoneLocator(cid), 1, nil, every, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	target := nostr.SecretKey{8}
	targetRole := [32]byte{0xb2}
	role, _ := EncodeRoleV2(RoleV2{RoleID: targetRole, Name: "Staff", Rank: "N", Permissions: PermManageChannels})
	ed, _ = v2TestEdition(t, a, owner, VSKRoleV2, targetRole, 1, nil, role, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	grant, _ := (Grant{Member: target.Public(), RoleIDs: [][32]byte{targetRole}}).Encode()
	ed, _ = v2TestEdition(t, a, owner, VSKGrant, grantLocator(cid, target.Public()), 1, nil, grant, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	// The target authors a Channel edition under their own authority.
	vac := &Vac{GrantEID: grantLocator(cid, target.Public()), Version: 1, Hash: func() [32]byte {
		_, h, _ := st.Fold.Head(grantLocator(cid, target.Public()))
		return h
	}()}
	chID := [32]byte{0x77}
	channel, _ := ChannelRumorMarked(target.Public(), chID, 1, nil, ChannelDefinition{Name: "from target"}, vac, EditionBinding(cid), 1700000000)
	if err := st.ApplyEdition(channel); err != nil {
		t.Fatalf("target channel edition: %v", err)
	}
	_, chHash, ok := st.Fold.Head(chID)
	if !ok {
		t.Fatal("target's channel head missing")
	}
	rank, bits, present := st.Roster.V2Standing(target.Public())
	if !present || rank != "N" || bits&PermManageChannels == 0 {
		t.Errorf("standing = %q/%b/%v, want N with MANAGE_CHANNELS", rank, bits, present)
	}
	heads := st.Roster.V2SealedHeads(target.Public())
	found := false
	for _, h := range heads {
		if h == chHash {
			found = true
		}
	}
	if !found {
		t.Errorf("sealed heads %x do not include the target's channel head %x", heads, chHash)
	}
}

func TestRolesV2SnapshotRestore(t *testing.T) {
	st, a, owner := v2TestState(t)
	cid := a.Identity.ID
	every, err := EncodeEveryone(Everyone{Permissions: EveryoneDefaultPerms, Legacy: [][32]byte{{0x5c}}})
	if err != nil {
		t.Fatal(err)
	}
	ed, _ := v2TestEdition(t, a, owner, VSKRoleV2, EveryoneLocator(cid), 1, nil, every, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	roleID := [32]byte{0xa1}
	role, err := EncodeRoleV2(RoleV2{RoleID: roleID, Name: "Mods", Rank: "M", Permissions: PermManageRoles})
	if err != nil {
		t.Fatal(err)
	}
	ed, _ = v2TestEdition(t, a, owner, VSKRoleV2, roleID, 1, nil, role, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	data, err := st.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	resumed, err := RestoreState(data)
	if err != nil {
		t.Fatal(err)
	}
	if !resumed.Roster.v2.active {
		t.Fatal("v2 activation lost on restore")
	}
	if roles := resumed.Roster.Roles(); len(roles) != 1 || roles[0].RankKey != "M" {
		t.Errorf("roles after restore = %+v, want one at rank M", roles)
	}
	if resumed.Fold.v2 != resumed.Roster.v2 {
		t.Error("Fold and Roster do not share the restored v2 view")
	}
}

func parseV2Edition(t *testing.T, rumor nostr.Event) Edition {
	t.Helper()
	e, _, err := VerifyEdition(rumor)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func encodeBanlistForTest(list Banlist) ([]byte, error) { return list.Encode() }
