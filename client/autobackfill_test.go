package client

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/nostr"
)

// TestGrantAutoBackfillsAccess covers the permission-gain path: the session
// that grants VIEW_CHANNEL immediately delivers the key, so a later manual
// backstop finds nothing missing (CORD-03 §5).
func TestGrantAutoBackfillsAccess(t *testing.T) {
	ctx := context.Background()
	session, ch, member := setupPrivateChannelMember(t)
	if err := session.SetChannelOverwrite(ctx, ch.ID, community.ACLMember,
		[32]byte(member), community.PermViewChannel, 0, 1_700_000_003_000); err != nil {
		t.Fatalf("grant view: %v", err)
	}
	delivered, err := session.BackfillChannelAccess(ctx, ch.ID, session.client.Now())
	if err != nil {
		t.Fatalf("backfill after grant: %v", err)
	}
	if delivered != 0 {
		t.Fatalf("auto-backfill left %d missing deliveries", delivered)
	}
}

// TestJoinAutoBackfillsAccess covers the join path: the owner's session sends
// the current key of every private channel the new member may view, so a
// public-only invite does not leave an entitled member without it.
func TestJoinAutoBackfillsAccess(t *testing.T) {
	ctx := context.Background()
	c, session := newOwnerSession(t)
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{
		Name:    "secret",
		Private: true,
	}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create private channel: %v", err)
	}
	// @everyone may view once private, so the joiner is entitled without a
	// link that carries the key.
	if err := session.SetChannelOverwrite(ctx, ch.ID, community.ACLEveryone,
		[32]byte{}, community.PermViewChannel, 0, 1_700_000_001_000); err != nil {
		t.Fatalf("grant everyone view: %v", err)
	}
	memberKey := nostr.SecretKey{4}
	if _, err := c.AddAccount(memberKey); err != nil {
		t.Fatalf("add account: %v", err)
	}
	wrap := guestbookWrap(t, session.Access(),
		guestbookRumor(t, memberKey, community.KindJoinLeave, "join", session.client.Now()), memberKey)
	if err := session.ApplyOpened(ctx, community.PlaneGuestbook, [32]byte{},
		openGuestbook(t, session.Access(), wrap)); err != nil {
		t.Fatalf("apply join: %v", err)
	}
	delivered, err := session.BackfillChannelAccess(ctx, ch.ID, session.client.Now())
	if err != nil {
		t.Fatalf("backfill after join: %v", err)
	}
	if delivered != 0 {
		t.Fatalf("join auto-backfill left %d missing deliveries", delivered)
	}
}
