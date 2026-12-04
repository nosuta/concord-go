package client

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/pkg/discover"
	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

// discoverFixture creates a client with a community and a live invite, and
// returns the client, the owner secret, the session, the minted invite (with
// its link-signer secret) and the shareable link.
func discoverFixture(t *testing.T) (*fakePool, *Client, nostr.SecretKey, *Session, *Invite, string) {
	t.Helper()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	sk := nostr.SecretKey{3}
	relays := []string{"wss://relay.example"}
	c, err := New(Config{Pool: pool, Store: mem, Relays: relays})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, _ := c.AddAccount(sk)
	session, err := c.CreateCommunity(owner, CommunityOptions{Relays: relays})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	inv, err := session.CreateInvite(context.Background(), InviteOptions{}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	link := invite.Link("https://app.example", inv.LinkSigner.Public(), inv.Bundle.Relays, inv.Fragment)
	return pool, c, sk, session, inv, link
}

// publishAnnouncement signs and publishes a kind-3314 listing carrying link.
func publishAnnouncement(t *testing.T, c *Client, sk nostr.SecretKey, link string, at nostr.Timestamp) nostr.Event {
	t.Helper()
	ev := nostr.Event{
		Kind:      discover.KindCommunityAnnouncement,
		PubKey:    sk.Public(),
		CreatedAt: at,
		Content:   link,
		Tags:      nostr.Tags{},
	}
	if err := ev.Sign(sk); err != nil {
		t.Fatalf("sign announcement: %v", err)
	}
	if err := c.publishEvent(context.Background(), c.cfg.Relays, ev); err != nil {
		t.Fatalf("publish announcement: %v", err)
	}
	return ev
}

// TestRevokeInviteUnlistsDiscover checks that revoking a link removes the
// account's public Discover announcement for it: a directory entry that only
// resolves to a tombstone is stale.
func TestRevokeInviteUnlistsDiscover(t *testing.T) {
	ctx := context.Background()
	_, c, sk, session, inv, link := discoverFixture(t)
	publishAnnouncement(t, c, sk, link, 1_700_000_100)
	if got, err := c.DiscoverInvites(ctx, DiscoverOptions{}); err != nil || len(got) != 1 {
		t.Fatalf("pre-revoke discover = %+v, %v", got, err)
	}

	result, err := session.RevokeInvite(ctx, inv.LinkSigner, RevokeOptions{}, 1_700_000_200_000)
	if err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if result.DiscoverUnlisted != 1 {
		t.Fatalf("discover unlisted = %d, want 1", result.DiscoverUnlisted)
	}
	if got, err := c.DiscoverInvites(ctx, DiscoverOptions{}); err != nil || len(got) != 0 {
		t.Fatalf("post-revoke discover = %+v, %v", got, err)
	}
}

func TestDiscoverInvitesResolvesBundle(t *testing.T) {
	ctx := context.Background()
	_, c, sk, session, _, link := discoverFixture(t)
	publishAnnouncement(t, c, sk, link, 1_700_000_100)

	got, err := c.DiscoverInvites(ctx, DiscoverOptions{Resolve: true})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d invites, want 1", len(got))
	}
	gotInv := got[0]
	if gotInv.Bundle == nil {
		t.Fatalf("bundle not resolved: %+v (err %v)", gotInv, gotInv.ResolveErr)
	}
	if gotInv.Bundle.CommunityID != session.CommunityID() {
		t.Fatalf("community id = %x, want %x", gotInv.Bundle.CommunityID, session.CommunityID())
	}
	if gotInv.Bundle.Owner != sk.Public() {
		t.Fatalf("owner = %v, want %v", gotInv.Bundle.Owner, sk.Public())
	}
}

func TestDiscoverInvitesWithoutResolve(t *testing.T) {
	ctx := context.Background()
	_, c, sk, _, _, link := discoverFixture(t)
	publishAnnouncement(t, c, sk, link, 1_700_000_100)

	got, err := c.DiscoverInvites(ctx, DiscoverOptions{})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if len(got) != 1 || got[0].Bundle != nil {
		t.Fatalf("unresolved read = %+v, want one link-only invite", got)
	}
}

func TestDiscoverInvitesHonorsUnlist(t *testing.T) {
	ctx := context.Background()
	_, c, sk, _, _, link := discoverFixture(t)
	ann := publishAnnouncement(t, c, sk, link, 1_700_000_100)

	del := nostr.Event{
		Kind:      nostr.KindDeletion,
		PubKey:    sk.Public(),
		CreatedAt: 1_700_000_200,
		Tags:      nostr.Tags{{"e", ann.ID.Hex()}, {"k", "3314"}},
	}
	if err := del.Sign(sk); err != nil {
		t.Fatalf("sign deletion: %v", err)
	}
	if err := c.publishEvent(ctx, c.cfg.Relays, del); err != nil {
		t.Fatalf("publish deletion: %v", err)
	}

	got, err := c.DiscoverInvites(ctx, DiscoverOptions{Resolve: true})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("un-listed invite still present: %+v", got)
	}
}

func TestDiscoverInvitesDropsRevoked(t *testing.T) {
	ctx := context.Background()
	_, c, sk, session, minted, link := discoverFixture(t)
	publishAnnouncement(t, c, sk, link, 1_700_000_100)

	// Revoke the link: the bundle becomes a tombstone, so the listing can no
	// longer be joined and Discover must drop it.
	listed, err := c.DiscoverInvites(ctx, DiscoverOptions{})
	if err != nil || len(listed) != 1 {
		t.Fatalf("pre-revoke discover = %+v, %v", listed, err)
	}
	if _, err := session.RevokeInvite(ctx, minted.LinkSigner, RevokeOptions{}, 1_700_000_300_000); err != nil {
		t.Fatalf("revoke: %v", err)
	}

	got, err := c.DiscoverInvites(ctx, DiscoverOptions{Resolve: true})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("revoked invite still present: %+v", got)
	}
}

// TestDiscoverPagePagesByKeyset proves the cursor walks older pages newest-first
// and terminates, and that the union of pages covers every listing.
func TestDiscoverPagePagesByKeyset(t *testing.T) {
	ctx := context.Background()
	pool, c, sk, session, _, link1 := discoverFixture(t)
	pool.honorLimit = true

	inv2, err := session.CreateInvite(ctx, InviteOptions{}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create invite 2: %v", err)
	}
	link2 := invite.Link("https://app.example", inv2.LinkSigner.Public(), inv2.Bundle.Relays, inv2.Fragment)
	inv3, err := session.CreateInvite(ctx, InviteOptions{}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create invite 3: %v", err)
	}
	link3 := invite.Link("https://app.example", inv3.LinkSigner.Public(), inv3.Bundle.Relays, inv3.Fragment)

	publishAnnouncement(t, c, sk, link1, 1_700_000_300)
	publishAnnouncement(t, c, sk, link2, 1_700_000_200)
	publishAnnouncement(t, c, sk, link3, 1_700_000_100)

	seen := map[nostr.PubKey]bool{}
	var cursor int64
	pages := 0
	for {
		page, err := c.DiscoverPage(ctx, DiscoverOptions{Limit: 2, Until: cursor})
		if err != nil {
			t.Fatalf("page %d: %v", pages, err)
		}
		if pages == 0 {
			if len(page.Invites) != 2 {
				t.Fatalf("page 1 has %d invites, want 2", len(page.Invites))
			}
			if page.Invites[0].Announcement.CreatedAt != 1_700_000_300 {
				t.Fatalf("page 1 is not newest first: %+v", page.Invites)
			}
			if page.NextCursor != 1_700_000_200 {
				t.Fatalf("page 1 cursor = %d, want 1700000200", page.NextCursor)
			}
		}
		for _, inv := range page.Invites {
			seen[inv.LinkSigner] = true
		}
		pages++
		if page.NextCursor == 0 {
			break
		}
		if pages > 5 {
			t.Fatalf("paging did not terminate (cursor %d)", page.NextCursor)
		}
		cursor = page.NextCursor
	}
	if len(seen) != 3 {
		t.Fatalf("union covers %d link signers, want 3", len(seen))
	}
}
