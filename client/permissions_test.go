package client

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/nostr"
)

// TestChannelPermissionsLegacyUnrestricted pins the pre-Roles-v2 contract: a
// legacy Community has no @everyone standing, so an ordinary member's channel
// bitmap is zero even though the engine lets them read and post. Frontends gate
// channel visibility and composer actions on this mask, so the accessor must
// report the unrestricted legacy behaviour instead of hiding everything.
func TestChannelPermissionsLegacyUnrestricted(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()
	if session.state.Roster.RolesV2Active() {
		t.Fatalf("fresh community unexpectedly uses Roles v2")
	}
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "general"}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create channel: %v", err)
	}

	memberKey := nostr.SecretKey{8}
	member := memberKey.Public()
	wrap := guestbookWrap(t, session.Access(),
		guestbookRumor(t, memberKey, community.KindJoinLeave, "join", 1_700_000_001_000), memberKey)
	if err := session.ApplyOpened(ctx, community.PlaneGuestbook, [32]byte{},
		openGuestbook(t, session.Access(), wrap)); err != nil {
		t.Fatalf("apply join: %v", err)
	}
	if st, ok := session.MemberState(member); !ok || !st.Present {
		t.Fatalf("member state = %#v, %v; want present", st, ok)
	}

	if got := session.ChannelPermissions(member, ch.ID); got != ^uint64(0) {
		t.Fatalf("legacy member channel permissions = %#x, want unrestricted", got)
	}
}
