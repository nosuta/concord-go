package community

import (
	"encoding/json"
	"testing"

	"github.com/nosuta/nostr"
)

// applyV2Edition folds an owner-signed marked edition of any vsk for the
// permission-resolution tests. Each entity starts at version 1.
func applyV2Edition(t *testing.T, st *State, owner nostr.SecretKey, vsk VSK, eid [32]byte, content []byte) {
	t.Helper()
	rumor, err := EditionRumorMarked(owner.Public(), vsk, eid, 1, nil, content, nil,
		EditionBinding(st.Access.Identity.ID), 1700000000)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(rumor); err != nil {
		t.Fatalf("vsk %d: %v", vsk, err)
	}
}

func TestChannelPermissionsResolution(t *testing.T) {
	st, a, owner := v2TestState(t) // legacy roster, v2 not activated
	cid := a.Identity.ID
	member := nostr.SecretKey{7}.Public()
	roleID := [32]byte{0xa1}
	ed, _ := editionBuilder{actor: owner, vsk: VSKRole, eid: roleID, version: 1,
		content: json.RawMessage(roleJSON(roleID, 5, PermSendMessages|PermViewChannel|PermManageRoles))}.build(t)
	if err := st.ApplyEdition(ed.Rumor); err != nil {
		t.Fatal(err)
	}
	ed, _ = editionBuilder{actor: owner, vsk: VSKGrant, eid: grantLocator(cid, member),
		version: 1, content: json.RawMessage(grantJSON([32]byte(member), roleID))}.build(t)
	if err := st.ApplyEdition(ed.Rumor); err != nil {
		t.Fatal(err)
	}
	ch := [32]byte{0x5c}
	if !st.CanInChannel(member, ch, PermSendMessages|PermViewChannel) {
		t.Fatal("role bits did not reach the channel")
	}

	// @everyone deny SEND_MESSAGES, then a Role allow: the Role wins.
	everyone := EveryoneLocator(cid)
	denyContent, _ := EncodeACL(ACL{Scope: ch, Kind: ACLEveryone, Deny: PermSendMessages})
	applyV2Edition(t, st, owner, VSKACL, ACLLocator(cid, ch, ACLEveryone, everyone), denyContent)
	if st.CanInChannel(member, ch, PermSendMessages) {
		t.Error("@everyone deny did not remove SEND_MESSAGES")
	}
	allowContent, _ := EncodeACL(ACL{Scope: ch, Kind: ACLRole, TargetID: roleID, Allow: PermSendMessages})
	applyV2Edition(t, st, owner, VSKACL, ACLLocator(cid, ch, ACLRole, roleID), allowContent)
	if !st.CanInChannel(member, ch, PermSendMessages) {
		t.Error("Role allow did not beat @everyone deny")
	}

	// The member's own overwrite has the last word.
	memberDeny, _ := EncodeACL(ACL{Scope: ch, Kind: ACLMember, TargetID: [32]byte(member), Deny: PermSendMessages})
	applyV2Edition(t, st, owner, VSKACL, ACLLocator(cid, ch, ACLMember, [32]byte(member)), memberDeny)
	if st.CanInChannel(member, ch, PermSendMessages) {
		t.Error("member deny did not override Role allow")
	}

	// A member overwrite naming someone else is ignored.
	otherDeny, _ := EncodeACL(ACL{Scope: ch, Kind: ACLMember, TargetID: [32]byte{0x99}, Deny: PermViewChannel})
	applyV2Edition(t, st, owner, VSKACL, ACLLocator(cid, ch, ACLMember, [32]byte{0x99}), otherDeny)
	if !st.CanInChannel(member, ch, PermViewChannel) {
		t.Error("overwrite for a different member applied")
	}

	// Losing VIEW_CHANNEL clears only channel-decided bits; server bits
	// (MANAGE_ROLES from the Role) survive.
	p := st.ChannelPermissions(member, ch)
	if p&PermManageRoles == 0 {
		t.Error("P = 0 removed a server-wide bit")
	}

	// A banned member has no permissions; the owner holds everything.
	banned, _ := (Banlist{Members: []nostr.PubKey{member}}).Encode()
	applyV2Edition(t, st, owner, VSKBanlist, BanlistLocator(cid), banned)
	if got := st.ChannelPermissions(member, ch); got != 0 {
		t.Errorf("banned member permissions = %b, want 0", got)
	}
	if got := st.ChannelPermissions(owner.Public(), ch); got != ^uint64(0) {
		t.Errorf("owner permissions = %b", got)
	}
}

func TestChannelPermissionsPrivateAndSync(t *testing.T) {
	st, a, owner := v2TestState(t)
	cid := a.Identity.ID
	member := nostr.SecretKey{7}.Public()
	roleID := [32]byte{0xa1}
	role := json.RawMessage(roleJSON(roleID, 5, PermManageRoles))
	ed, _ := editionBuilder{actor: owner, vsk: VSKRole, eid: roleID, version: 1, content: role}.build(t)
	if err := st.ApplyEdition(ed.Rumor); err != nil {
		t.Fatal(err)
	}
	ed, _ = editionBuilder{actor: owner, vsk: VSKGrant, eid: grantLocator(cid, member),
		version: 1, content: json.RawMessage(grantJSON([32]byte(member), roleID))}.build(t)
	if err := st.ApplyEdition(ed.Rumor); err != nil {
		t.Fatal(err)
	}
	ch := [32]byte{0x5c}
	private, _ := ChannelRumor(owner.Public(), ch, 1, nil, ChannelDefinition{Name: "secret", Private: true}, nil, 1700000000)
	if err := st.ApplyEdition(private); err != nil {
		t.Fatal(err)
	}
	everyone := EveryoneLocator(cid)
	// @everyone cannot open a Private Channel.
	allow, _ := EncodeACL(ACL{Scope: ch, Kind: ACLEveryone, Allow: PermViewChannel})
	applyV2Edition(t, st, owner, VSKACL, ACLLocator(cid, ch, ACLEveryone, everyone), allow)
	if st.CanInChannel(member, ch, PermViewChannel) {
		t.Error("@everyone allowed VIEW_CHANNEL on a private channel")
	}
	// A Role can.
	roleAllow, _ := EncodeACL(ACL{Scope: ch, Kind: ACLRole, TargetID: roleID, Allow: PermViewChannel})
	applyV2Edition(t, st, owner, VSKACL, ACLLocator(cid, ch, ACLRole, roleID), roleAllow)
	if !st.CanInChannel(member, ch, PermViewChannel) {
		t.Error("Role allow did not open the private channel")
	}

	// A synced Category's overwrites replace the Channel's own.
	categoryID := [32]byte{0x77}
	cat, _ := EncodeCategory(Category{CategoryID: categoryID, Name: "Staff"})
	applyV2Edition(t, st, owner, VSKCategory, categoryID, cat)
	sync, _ := EncodeSync(Sync{Channel: ch, SyncTo: &categoryID})
	applyV2Edition(t, st, owner, VSKSync, SyncLocator(cid, ch), sync)
	catDeny, _ := EncodeACL(ACL{Scope: categoryID, Kind: ACLRole, TargetID: roleID, Deny: PermViewChannel})
	applyV2Edition(t, st, owner, VSKACL, ACLLocator(cid, categoryID, ACLRole, roleID), catDeny)
	if st.CanInChannel(member, ch, PermViewChannel) {
		t.Error("sync did not switch to the Category's overwrites")
	}
}

func TestChannelPermissionsSnapshot(t *testing.T) {
	st, a, owner := v2TestState(t)
	cid := a.Identity.ID
	ch := [32]byte{0x5c}
	categoryID := [32]byte{0x77}
	cat, _ := EncodeCategory(Category{CategoryID: categoryID, Name: "Staff"})
	applyV2Edition(t, st, owner, VSKCategory, categoryID, cat)
	sync, _ := EncodeSync(Sync{Channel: ch, SyncTo: &categoryID})
	applyV2Edition(t, st, owner, VSKSync, SyncLocator(cid, ch), sync)
	acl, _ := EncodeACL(ACL{Scope: categoryID, Kind: ACLEveryone, Deny: PermSendMessages})
	applyV2Edition(t, st, owner, VSKACL, ACLLocator(cid, categoryID, ACLEveryone, EveryoneLocator(cid)), acl)

	data, err := st.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	resumed, err := RestoreState(data)
	if err != nil {
		t.Fatal(err)
	}
	member := nostr.SecretKey{7}.Public()
	if before, after := st.ChannelPermissions(member, ch), resumed.ChannelPermissions(member, ch); before != after {
		t.Errorf("permissions changed across snapshot: %b → %b", before, after)
	}
	if _, ok := resumed.Syncs[ch]; !ok {
		t.Error("sync lost across snapshot")
	}
	if len(resumed.ACLs) != 1 || len(resumed.Categories) != 1 {
		t.Errorf("acl/category maps = %d/%d", len(resumed.ACLs), len(resumed.Categories))
	}
}
