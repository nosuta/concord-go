package community

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/nosuta/nostr"
)

func TestInviteRegistryLocatorAndCodec(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	creator := nostr.SecretKey{2}.Public()
	other := nostr.SecretKey{3}.Public()
	if InviteRegistryLocator(access.Identity.ID, creator) == InviteRegistryLocator(access.Identity.ID, other) {
		t.Fatal("locator must bind the creator")
	}
	links := []nostr.PubKey{nostr.SecretKey{4}.Public(), nostr.SecretKey{5}.Public()}
	// Reversed + duplicated input canonicalizes to a sorted dedup.
	content, err := EncodeInviteRegistry([]nostr.PubKey{links[1], links[0], links[1]})
	if err != nil {
		t.Fatal(err)
	}
	reg, err := DecodeInviteRegistry(content)
	if err != nil {
		t.Fatal(err)
	}
	if len(reg.LinkSigners) != 2 || reg.LinkSigners[0].Hex() > reg.LinkSigners[1].Hex() {
		t.Fatalf("registry must dedup and sort: %v", reg.LinkSigners)
	}
	if _, err := DecodeInviteRegistry([]byte(`["zz"]`)); !errors.Is(err, ErrRegistry) {
		t.Fatal("non-hex link must be refused")
	}
	wide := make([]nostr.PubKey, MaxRegistryLinks+1)
	if _, err := EncodeInviteRegistry(wide); !errors.Is(err, ErrRegistry) {
		t.Fatal("link cap must be enforced")
	}
}

func TestRegistryRumorFoldAndAggregate(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	roster := NewRoster(access.Identity.ID, owner.Public())
	fold := NewFold()

	links := []nostr.PubKey{nostr.SecretKey{4}.Public(), nostr.SecretKey{5}.Public()}
	rumor, err := RegistryRumor(access.Identity.ID, owner.Public(), 1, nil, links, nil, nostr.Timestamp(100))
	if err != nil {
		t.Fatal(err)
	}
	e, hash, err := VerifyEdition(rumor)
	if err != nil {
		t.Fatal(err)
	}
	if e.VSK != VSKInviteRegistry {
		t.Fatalf("vsk = %d", e.VSK)
	}
	if e.EID != InviteRegistryLocator(access.Identity.ID, owner.Public()) {
		t.Fatal("registry eid must be the author's coordinate")
	}
	if err := fold.Accept(e, hash, roster); err != nil {
		t.Fatal(err)
	}
	active := fold.ActiveInviteLinks(roster)
	if !reflect.DeepEqual(active, links) || !fold.IsPublic(roster) {
		t.Fatalf("active set = %v, public = %v", active, fold.IsPublic(roster))
	}

	// A second version extends the chain and replaces the live set.
	rumor2, err := RegistryRumor(access.Identity.ID, owner.Public(), 2, &hash, links[:1], nil, nostr.Timestamp(200))
	if err != nil {
		t.Fatal(err)
	}
	e2, hash2, err := VerifyEdition(rumor2)
	if err != nil {
		t.Fatal(err)
	}
	if err := fold.Accept(e2, hash2, roster); err != nil {
		t.Fatal(err)
	}
	active = fold.ActiveInviteLinks(roster)
	if len(active) != 1 || active[0] != links[0] {
		t.Fatalf("registry edit must replace the live set: %v", active)
	}
}

func TestRegistryCoordinateBinding(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	roster := NewRoster(access.Identity.ID, owner.Public())
	fold := NewFold()

	member := nostr.SecretKey{2}.Public()
	links := []nostr.PubKey{nostr.SecretKey{7}.Public()}
	// The owner signs an edition whose eid belongs to another creator.
	rumor, err := RegistryRumor(access.Identity.ID, member, 1, nil, links, nil, nostr.Timestamp(100))
	if err != nil {
		t.Fatal(err)
	}
	rumor.PubKey = owner.Public()
	rumor.ID = rumor.GetID()
	e, hash, err := VerifyEdition(rumor)
	if err != nil {
		t.Fatal(err)
	}
	if err := fold.Accept(e, hash, roster); !errors.Is(err, ErrRegistry) {
		t.Fatalf("a registry must only publish at its own coordinate, got %v", err)
	}
}

// TestActiveInviteLinksByCreator keeps the creator mapping the flat aggregate
// drops, for the admin's "who minted this link" display (CORD-05 §5).
func TestActiveInviteLinksByCreator(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	roster := NewRoster(access.Identity.ID, owner.Public())
	fold := NewFold()
	member := nostr.SecretKey{2}

	ownerLink := nostr.SecretKey{4}.Public()
	ownerRumor, err := RegistryRumor(access.Identity.ID, owner.Public(), 1, nil,
		[]nostr.PubKey{ownerLink}, nil, nostr.Timestamp(100))
	if err != nil {
		t.Fatal(err)
	}
	ownerEdition, ownerHash, err := VerifyEdition(ownerRumor)
	if err != nil {
		t.Fatal(err)
	}
	if err := fold.Accept(ownerEdition, ownerHash, roster); err != nil {
		t.Fatal(err)
	}

	// Grant the member CREATE_INVITE so its registry counts.
	role := [32]byte{0xa1}
	roleEdition, roleHash := editionBuilder{actor: owner, vsk: VSKRole, eid: role, version: 1,
		content: json.RawMessage(roleJSON(role, 5, PermCreateInvite))}.build(t)
	if err := fold.Accept(roleEdition, roleHash, roster); err != nil {
		t.Fatal(err)
	}
	if err := roster.Apply(roleEdition); err != nil {
		t.Fatal(err)
	}
	grantEID := grantLocator(access.Identity.ID, member.Public())
	grantEdition, grantHash := editionBuilder{actor: owner, vsk: VSKGrant, eid: grantEID, version: 1,
		content: json.RawMessage(grantJSON(member.Public(), role))}.build(t)
	if err := fold.Accept(grantEdition, grantHash, roster); err != nil {
		t.Fatal(err)
	}
	if err := roster.Apply(grantEdition); err != nil {
		t.Fatal(err)
	}

	memberLink := nostr.SecretKey{5}.Public()
	memberRumor, err := RegistryRumor(access.Identity.ID, member.Public(), 1, nil,
		[]nostr.PubKey{memberLink}, &Vac{GrantEID: grantEID, Version: 1, Hash: grantHash}, nostr.Timestamp(200))
	if err != nil {
		t.Fatal(err)
	}
	memberEdition, memberHash, err := VerifyEdition(memberRumor)
	if err != nil {
		t.Fatal(err)
	}
	if err := fold.Accept(memberEdition, memberHash, roster); err != nil {
		t.Fatalf("CREATE_INVITE holder must publish: %v", err)
	}

	got := fold.ActiveInviteLinksByCreator(roster)
	want := []ActiveInviteLink{
		{Creator: owner.Public(), Signer: ownerLink},
		{Creator: member.Public(), Signer: memberLink},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("links by creator = %#v, want %#v", got, want)
	}
	// The flat aggregate is unchanged apart from ordering.
	if flat := fold.ActiveInviteLinks(roster); len(flat) != 2 {
		t.Fatalf("flat active set = %v", flat)
	}
}

func TestRegistryRequiresCreateInvite(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	roster := NewRoster(access.Identity.ID, owner.Public())
	fold := NewFold()
	member := nostr.SecretKey{2}

	// A role with MANAGE_ROLES but not CREATE_INVITE.
	role := [32]byte{0xa1}
	roleEdition, roleHash := editionBuilder{actor: owner, vsk: VSKRole, eid: role, version: 1,
		content: json.RawMessage(roleJSON(role, 5, PermManageRoles))}.build(t)
	if err := fold.Accept(roleEdition, roleHash, roster); err != nil {
		t.Fatal(err)
	}
	if err := roster.Apply(roleEdition); err != nil {
		t.Fatal(err)
	}
	grantEID := grantLocator(access.Identity.ID, member.Public())
	grantEdition, grantHash := editionBuilder{actor: owner, vsk: VSKGrant, eid: grantEID, version: 1,
		content: json.RawMessage(grantJSON(member.Public(), role))}.build(t)
	if err := fold.Accept(grantEdition, grantHash, roster); err != nil {
		t.Fatal(err)
	}
	if err := roster.Apply(grantEdition); err != nil {
		t.Fatal(err)
	}

	links := []nostr.PubKey{nostr.SecretKey{7}.Public()}
	vac := &Vac{GrantEID: grantEID, Version: 1, Hash: grantHash}
	rumor, err := RegistryRumor(access.Identity.ID, member.Public(), 1, nil, links, vac, nostr.Timestamp(100))
	if err != nil {
		t.Fatal(err)
	}
	e, hash, err := VerifyEdition(rumor)
	if err != nil {
		t.Fatal(err)
	}
	if err := fold.Accept(e, hash, roster); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("CREATE_INVITE must gate a registry, got %v", err)
	}

	// Adding the bit to the role lets the member publish, and a demotion
	// empties the aggregate active set.
	roleEdit, roleEditHash := editionBuilder{actor: owner, vsk: VSKRole, eid: role, version: 2,
		prev: &roleHash, content: json.RawMessage(roleJSON(role, 5, PermManageRoles|PermCreateInvite))}.build(t)
	if err := fold.Accept(roleEdit, roleEditHash, roster); err != nil {
		t.Fatal(err)
	}
	if err := roster.Apply(roleEdit); err != nil {
		t.Fatal(err)
	}
	if err := fold.Accept(e, hash, roster); err != nil {
		t.Fatalf("CREATE_INVITE holder must publish, got %v", err)
	}
	if len(fold.ActiveInviteLinks(roster)) != 1 {
		t.Fatal("active set must carry the member's link")
	}
	demote, demoteHash := editionBuilder{actor: owner, vsk: VSKRole, eid: role, version: 3,
		prev: &roleEditHash, content: json.RawMessage(roleJSON(role, 5, PermManageRoles))}.build(t)
	if err := fold.Accept(demote, demoteHash, roster); err != nil {
		t.Fatal(err)
	}
	if err := roster.Apply(demote); err != nil {
		t.Fatal(err)
	}
	if len(fold.ActiveInviteLinks(roster)) != 0 || fold.IsPublic(roster) {
		t.Fatal("a demotion must empty the aggregate active set")
	}
}

func TestStateRegistryProjection(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	state, err := NewState(access, 0)
	if err != nil {
		t.Fatal(err)
	}
	links := []nostr.PubKey{nostr.SecretKey{8}.Public()}
	rumor, err := RegistryRumor(access.Identity.ID, owner.Public(), 1, nil, links, nil, nostr.Timestamp(100))
	if err != nil {
		t.Fatal(err)
	}
	if err := state.ApplyEdition(rumor); err != nil {
		t.Fatal(err)
	}
	if len(state.Registry) != 1 {
		t.Fatalf("state must project the registry, got %d", len(state.Registry))
	}
	if !reflect.DeepEqual(state.ActiveInviteLinks(), links) || !state.IsPublic() {
		t.Fatal("state must expose the aggregate active set")
	}
}
