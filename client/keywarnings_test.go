package client

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/nostr"
)

// setupPrivateChannelMember creates a community with one private Channel and
// one joined member who starts without the channel key's view grant.
func setupPrivateChannelMember(t *testing.T) (*Session, community.Channel, nostr.PubKey) {
	t.Helper()
	ctx := context.Background()
	c, session := newOwnerSession(t)
	if _, err := session.PublishGenesis(ctx, "Testville", 1_700_000_000_000); err != nil {
		t.Fatalf("genesis: %v", err)
	}
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{
		Name:    "secret",
		Private: true,
	}, 1_700_000_001_000)
	if err != nil {
		t.Fatalf("create private channel: %v", err)
	}
	memberKey := nostr.SecretKey{4}
	member := memberKey.Public()
	if _, err := c.AddAccount(memberKey); err != nil {
		t.Fatalf("add account: %v", err)
	}
	wrap := guestbookWrap(t, session.Access(),
		guestbookRumor(t, memberKey, community.KindJoinLeave, "join", 1_700_000_002_000), memberKey)
	if err := session.ApplyOpened(ctx, community.PlaneGuestbook, [32]byte{},
		openGuestbook(t, session.Access(), wrap)); err != nil {
		t.Fatalf("apply join: %v", err)
	}
	return session, ch, member
}

// TestChannelOverwriteLossSuggestsRotation covers the ACL path: clearing a
// member's VIEW_CHANNEL allow cannot take the key back, so the session warns
// and the warning clears once the key rotates.
func TestChannelOverwriteLossSuggestsRotation(t *testing.T) {
	ctx := context.Background()
	session, ch, member := setupPrivateChannelMember(t)
	if err := session.SetChannelOverwrite(ctx, ch.ID, community.ACLMember,
		[32]byte(member), community.PermViewChannel, 0, 1_700_000_003_000); err != nil {
		t.Fatalf("grant view: %v", err)
	}
	if err := session.SetChannelOverwrite(ctx, ch.ID, community.ACLMember,
		[32]byte(member), 0, 0, 1_700_000_004_000); err != nil {
		t.Fatalf("clear view: %v", err)
	}
	suggestions := session.KeyRotationSuggestions()
	if len(suggestions) != 1 {
		t.Fatalf("suggestions = %+v, want one", suggestions)
	}
	if suggestions[0].Channel != ch.ID || suggestions[0].Epoch != ch.Epoch ||
		!containsPubKey(suggestions[0].Members, member) {
		t.Fatalf("suggestion = %+v", suggestions[0])
	}

	if _, err := session.RotateChannelKey(ctx, ch.ID, 1_700_000_005_000); err != nil {
		t.Fatalf("rotate: %v", err)
	}
	if got := session.KeyRotationSuggestions(); len(got) != 0 {
		t.Fatalf("suggestions after rotation = %+v", got)
	}
}

// TestKickSuggestsRotation covers the Guestbook path: a removed member may
// still hold the channel key.
func TestKickSuggestsRotation(t *testing.T) {
	ctx := context.Background()
	session, ch, member := setupPrivateChannelMember(t)
	if err := session.SetChannelOverwrite(ctx, ch.ID, community.ACLMember,
		[32]byte(member), community.PermViewChannel, 0, 1_700_000_003_000); err != nil {
		t.Fatalf("grant view: %v", err)
	}
	if err := session.Kick(ctx, member, 1_700_000_004_000); err != nil {
		t.Fatalf("kick: %v", err)
	}
	suggestions := session.KeyRotationSuggestions()
	if len(suggestions) != 1 || suggestions[0].Channel != ch.ID ||
		!containsPubKey(suggestions[0].Members, member) {
		t.Fatalf("suggestions after kick = %+v", suggestions)
	}
}

// TestGrantLossSuggestsRotation covers the role path: dropping the role that
// carried a channel allow warns, and granting it back retracts the warning
// without a rotation.
func TestGrantLossSuggestsRotation(t *testing.T) {
	ctx := context.Background()
	session, ch, member := setupPrivateChannelMember(t)
	role, err := session.CreateRole(ctx, community.Role{
		Name:        "viewers",
		Permissions: community.PermViewChannel,
	}, 1_700_000_003_000)
	if err != nil {
		t.Fatalf("create role: %v", err)
	}
	if err := session.SetChannelOverwrite(ctx, ch.ID, community.ACLRole,
		[32]byte(role.RoleID), community.PermViewChannel, 0, 1_700_000_003_500); err != nil {
		t.Fatalf("grant role view: %v", err)
	}
	if err := session.Grant(ctx, member, [][32]byte{role.RoleID}, nil, 1_700_000_004_000); err != nil {
		t.Fatalf("grant role: %v", err)
	}
	if got := session.KeyRotationSuggestions(); len(got) != 0 {
		t.Fatalf("suggestions after gaining view = %+v", got)
	}
	if err := session.Grant(ctx, member, nil, nil, 1_700_000_005_000); err != nil {
		t.Fatalf("revoke role: %v", err)
	}
	suggestions := session.KeyRotationSuggestions()
	if len(suggestions) != 1 || !containsPubKey(suggestions[0].Members, member) {
		t.Fatalf("suggestions after losing view = %+v", suggestions)
	}

	// Regaining the permission resolves the warning; no rotation is needed.
	if err := session.Grant(ctx, member, [][32]byte{role.RoleID}, nil, 1_700_000_006_000); err != nil {
		t.Fatalf("re-grant role: %v", err)
	}
	if got := session.KeyRotationSuggestions(); len(got) != 0 {
		t.Fatalf("suggestions after regaining view = %+v", got)
	}
}
