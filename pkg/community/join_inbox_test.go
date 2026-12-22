package community

import (
	"errors"
	"testing"

	"github.com/nosuta/concord-go/pkg/ckdf"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

func TestJoinInboxKeysDerivation(t *testing.T) {
	owner := nostr.SecretKey{5}.Public()
	access, err := NewAccess(owner)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := JoinInboxKeys(access)
	if err != nil {
		t.Fatalf("JoinInboxKeys: %v", err)
	}
	if keys.Address == nostr.ZeroPK || keys.WriteKey == nil {
		t.Fatalf("inbox keys = %+v", keys)
	}
	if keys.WriteKey.Public() != keys.Address {
		t.Fatal("inbox secret does not match advertised address")
	}
	// Cross-check the frozen group_key derivation directly.
	want, err := ckdf.NewGroupKey(LabelJoinInbox, access.ControlRoot[:], access.Identity.ID[:], &access.RootEpoch)
	if err != nil {
		t.Fatal(err)
	}
	if keys.Address != want.PublicKey || *keys.WriteKey != want.SecretKey || keys.ConvKey != want.ConvKey {
		t.Fatalf("join inbox keys differ from group_key derivation")
	}

	// The Inbox rotates with root_epoch.
	rolled, err := RollAccess(access)
	if err != nil {
		t.Fatal(err)
	}
	rolledKeys, err := JoinInboxKeys(rolled)
	if err != nil {
		t.Fatal(err)
	}
	if rolledKeys.Address == keys.Address {
		t.Fatal("refounding must rotate the join inbox")
	}

	// Members without control_root and legacy communities cannot derive it.
	if _, err := JoinInboxKeys(access.MemberView()); !errors.Is(err, ErrNoControlRoot) {
		t.Fatalf("member view = %v, want ErrNoControlRoot", err)
	}
	legacy := access
	legacy.Legacy = true
	legacy.ControlRoot = nil
	legacy.ControlPK = nostr.PubKey{}
	if _, err := JoinInboxKeys(legacy); !errors.Is(err, ErrNoControlRoot) {
		t.Fatalf("legacy = %v, want ErrNoControlRoot", err)
	}
}

func TestCanReviewJoinRequests(t *testing.T) {
	owner := nostr.SecretKey{6}.Public()
	access, err := NewAccess(owner)
	if err != nil {
		t.Fatal(err)
	}
	state, err := NewState(access, wire.Millis(0))
	if err != nil {
		t.Fatal(err)
	}
	if !state.CanReviewJoinRequests(owner) {
		t.Fatal("owner must always be able to review")
	}
	member := nostr.SecretKey{7}.Public()
	if state.CanReviewJoinRequests(member) {
		t.Fatal("roleless member must not review")
	}
	roleID := [32]byte{1}
	state.Roster.roles[roleID] = Role{
		RoleID: roleID, Name: "inviter", Position: 5,
		Permissions: PermCreateInvite, ScopeServer: true,
	}
	state.Roster.grants[grantLocator(access.Identity.ID, member)] = Grant{
		Member: member, RoleIDs: [][32]byte{roleID},
	}
	if !state.CanReviewJoinRequests(member) {
		t.Fatal("CREATE_INVITE holder must be able to review")
	}
	// A ban removes review authority without grandfathering.
	state.Bans = Banlist{Members: []nostr.PubKey{member}}
	if state.CanReviewJoinRequests(member) {
		t.Fatal("banned member must not review")
	}
}
