package client

import (
	"context"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/dm"
	"github.com/nosuta/concord-go/pkg/join"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

func newJoinTestClient(t *testing.T) (*Client, *fakePool, wire.Millis) {
	t.Helper()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	now := wire.Millis(1_700_000_000_000)
	c, err := New(Config{
		Pool:     pool,
		Store:    mem,
		Relays:   []string{"wss://relay.example"},
		DmRelays: []string{"wss://recipient-dm.example"},
		Now:      func() time.Time { return time.UnixMilli(int64(now)) },
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	return c, pool, now
}

func storeDMRelayList(t *testing.T, pool *fakePool, applicantSk nostr.SecretKey, relay string) {
	t.Helper()
	ev := nostr.Event{
		Kind:      dm.KindDMRelayList,
		PubKey:    applicantSk.Public(),
		CreatedAt: nostr.Timestamp(1000),
		Tags:      nostr.Tags{{"relay", relay}},
	}
	if err := ev.Sign(applicantSk); err != nil {
		t.Fatal(err)
	}
	pool.store(ev)
}

func TestListPublicCardsReturnsNewestPerCoordinate(t *testing.T) {
	ctx := context.Background()
	c, pool, now := newJoinTestClient(t)
	ownerSk := nostr.Generate()
	owner, err := c.AddAccount(ownerSk)
	if err != nil {
		t.Fatal(err)
	}
	session, err := c.CreateCommunity(owner, CommunityOptions{Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := session.PublishPublicCard(ctx, PublicCardOptions{RequestJoin: true, Name: "old"}, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := session.PublishPublicCard(ctx, PublicCardOptions{RequestJoin: true, Name: "new"}, now+1000); err != nil {
		t.Fatal(err)
	}
	_ = pool
	listings, err := c.ListPublicCards(ctx, PublicCardListOptions{})
	if err != nil {
		t.Fatalf("ListPublicCards: %v", err)
	}
	if len(listings) != 1 {
		t.Fatalf("listings = %d, want 1", len(listings))
	}
	if listings[0].Card.Name != "new" || listings[0].Card.CommunityID != session.CommunityID() {
		t.Fatalf("listing = %+v", listings[0].Card)
	}
}

func TestJoinRequestApproveDeliversDirectInvite(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, pool, now := newJoinTestClient(t)
	ownerSk := nostr.Generate()
	applicantSk := nostr.Generate()
	owner, err := c.AddAccount(ownerSk)
	if err != nil {
		t.Fatal(err)
	}
	applicant, err := c.AddAccount(applicantSk)
	if err != nil {
		t.Fatal(err)
	}
	session, err := c.CreateCommunity(owner, CommunityOptions{Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatal(err)
	}

	card, cardEv, err := session.PublishPublicCard(ctx, PublicCardOptions{RequestJoin: true}, now)
	if err != nil {
		t.Fatalf("PublishPublicCard: %v", err)
	}
	if cardEv.Kind != join.KindPublicCard || card.Join == nil || card.Join.Inbox == nostr.ZeroPK {
		t.Fatalf("published card = %+v", card)
	}
	keys, err := community.JoinInboxKeys(session.Access())
	if err != nil {
		t.Fatal(err)
	}
	if card.Join.Inbox != keys.Address {
		t.Fatal("card inbox is not the current-epoch derivation")
	}
	if err := session.VerifyPublicCard(card); err != nil {
		t.Fatalf("VerifyPublicCard: %v", err)
	}

	// Fetch the card from relays by community_id and verify owner proof.
	fetched, _, err := c.FetchPublicCard(ctx, session.CommunityID(), nil, nostr.SubscriptionOptions{})
	if err != nil {
		t.Fatalf("FetchPublicCard: %v", err)
	}
	if fetched.CommunityID != session.CommunityID() || fetched.Owner != owner || fetched.Join.Inbox != keys.Address {
		t.Fatalf("fetched card = %+v", fetched)
	}

	// The applicant sends a request to the advertised inbox.
	req, _, err := c.SendJoinRequest(ctx, applicant, fetched, JoinRequestOptions{
		Note:       "please let me in",
		RelayHints: []string{"wss://hint.example"},
	}, now)
	if err != nil {
		t.Fatalf("SendJoinRequest: %v", err)
	}
	if req.RequestID == ([32]byte{}) || req.ExpiresAt != now+join.RecommendedRequestLifetime {
		t.Fatalf("request defaults = %+v", req)
	}

	// Staff fetch and review the Inbox.
	inbox, err := session.JoinInbox(ctx, JoinInboxOptions{Card: fetched})
	if err != nil {
		t.Fatalf("JoinInbox: %v", err)
	}
	if len(inbox.View.Requests) != 1 || inbox.View.Requests[0].Outcome != join.OutcomePending {
		t.Fatalf("inbox view = %+v", inbox.View)
	}
	stored := inbox.View.Requests[0].Request
	if stored.Note != "please let me in" || stored.RequestID != req.RequestID || stored.Applicant != applicant {
		t.Fatalf("stored request = %+v", stored)
	}

	// Prepare recipient DM relay discovery and a live DM listener so the
	// Direct Invite delivered after approval is observed.
	storeDMRelayList(t, pool, applicantSk, "wss://recipient-dm.example")
	runErr := make(chan error, 1)
	go func() { runErr <- c.RunDm(ctx, applicant) }()
	pool.waitForSubscribers(t, 1)

	dec, _, err := session.ApproveJoinRequest(ctx, fetched, stored, JoinDecisionOptions{
		Reason: "Welcome!",
		Invite: InviteOptions{Label: "approved"},
	}, now)
	if err != nil {
		t.Fatalf("ApproveJoinRequest: %v", err)
	}
	if dec.Decision != join.DecisionApproved || dec.Actor != owner || dec.RequestExpiresAt != stored.ExpiresAt {
		t.Fatalf("decision = %+v", dec)
	}
	if !pool.publishedTo("wss://recipient-dm.example") {
		t.Fatal("approved decision did not deliver the Direct Invite to the recipient's DM relay")
	}

	var got ReceivedInvite
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		list, err := c.ReceivedInvites(ctx, applicant)
		if err != nil {
			t.Fatalf("ReceivedInvites: %v", err)
		}
		if len(list) == 1 {
			got = list[0]
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got.Kind != InviteKindDirect || got.From != owner || got.Label != "approved" || got.Direct == nil {
		t.Fatalf("received invite = %+v", got)
	}
	communityID := session.CommunityID()
	if got.ID != hex.EncodeToString(communityID[:]) {
		t.Fatalf("invite id = %s", got.ID)
	}

	// The Decision is folded back from the Inbox with approval winning.
	inbox, err = session.JoinInbox(ctx, JoinInboxOptions{Card: fetched})
	if err != nil {
		t.Fatal(err)
	}
	if len(inbox.View.Requests) != 1 || inbox.View.Requests[0].Outcome != join.OutcomeApproved {
		t.Fatalf("approved inbox view = %+v", inbox.View)
	}
	if len(inbox.View.Requests[0].Decisions) != 1 || inbox.View.Requests[0].Decisions[0].Reason != "Welcome!" {
		t.Fatalf("decisions = %+v", inbox.View.Requests[0].Decisions)
	}

	cancel()
	<-runErr
}

func TestJoinRequestBannedAndWithdrawnRefused(t *testing.T) {
	ctx := context.Background()
	c, pool, now := newJoinTestClient(t)
	ownerSk := nostr.Generate()
	applicantSk := nostr.Generate()
	owner, _ := c.AddAccount(ownerSk)
	applicant, _ := c.AddAccount(applicantSk)
	session, err := c.CreateCommunity(owner, CommunityOptions{Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatal(err)
	}
	card, _, err := session.PublishPublicCard(ctx, PublicCardOptions{RequestJoin: true}, now)
	if err != nil {
		t.Fatal(err)
	}

	// Withdrawn request: approval is refused.
	req, _, err := c.SendJoinRequest(ctx, applicant, card, JoinRequestOptions{Note: "withdraw me"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.WithdrawJoinRequest(ctx, applicant, card, req.RequestID, 0, now+1000); err != nil {
		t.Fatalf("WithdrawJoinRequest: %v", err)
	}
	inbox, err := session.JoinInbox(ctx, JoinInboxOptions{Card: card})
	if err != nil {
		t.Fatal(err)
	}
	if len(inbox.View.Requests) != 1 || inbox.View.Requests[0].Outcome != join.OutcomeWithdrawn {
		t.Fatalf("withdrawn view = %+v", inbox.View)
	}
	if _, _, err := session.ApproveJoinRequest(ctx, card, inbox.View.Requests[0].Request, JoinDecisionOptions{}, now+2000); !errors.Is(err, ErrJoinRequestClosed) {
		t.Fatalf("approve withdrawn = %v, want ErrJoinRequestClosed", err)
	}

	// Banned applicant: request is excluded from pending and approval is
	// refused before publishing a Decision or Direct Invite.
	req2, _, err := c.SendJoinRequest(ctx, applicant, card, JoinRequestOptions{Note: "ban me"}, now+3000)
	if err != nil {
		t.Fatal(err)
	}
	if err := session.SetBanlist(ctx, []nostr.PubKey{applicant}, now+4000); err != nil {
		t.Fatalf("SetBanlist: %v", err)
	}
	inbox, err = session.JoinInbox(ctx, JoinInboxOptions{Card: card})
	if err != nil {
		t.Fatal(err)
	}
	var bannedReq join.Request
	for _, rv := range inbox.View.Requests {
		if rv.Request.RequestID == req2.RequestID {
			if rv.Outcome != join.OutcomeBanned {
				t.Fatalf("banned request outcome = %q", rv.Outcome)
			}
			bannedReq = rv.Request
		}
	}
	if bannedReq.RequestID != req2.RequestID {
		t.Fatal("banned request missing from view")
	}
	before := len(publishedKinds(pool))
	if _, _, err := session.ApproveJoinRequest(ctx, card, bannedReq, JoinDecisionOptions{}, now+5000); !errors.Is(err, ErrJoinRequestBanned) {
		t.Fatalf("approve banned = %v, want ErrJoinRequestBanned", err)
	}
	if got := publishedKinds(pool); len(got) != before {
		t.Fatalf("banned approval published %v", got[before:])
	}
	if err := session.SendDirectInvite(ctx, applicant, InviteOptions{}, now+5000); !errors.Is(err, ErrJoinRequestBanned) {
		t.Fatalf("SendDirectInvite to banned applicant = %v, want ErrJoinRequestBanned", err)
	}
}

func TestRunJoinInboxPublishesLiveUpdates(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, pool, now := newJoinTestClient(t)
	ownerSk := nostr.Generate()
	applicantSk := nostr.Generate()
	owner, _ := c.AddAccount(ownerSk)
	applicant, _ := c.AddAccount(applicantSk)
	session, err := c.CreateCommunity(owner, CommunityOptions{Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatal(err)
	}
	card, _, err := session.PublishPublicCard(ctx, PublicCardOptions{RequestJoin: true}, now)
	if err != nil {
		t.Fatal(err)
	}
	sub := c.Subscribe()
	defer sub.Close()
	runErr := make(chan error, 1)
	go func() { runErr <- session.RunJoinInbox(ctx, JoinInboxOptions{Card: card}) }()
	pool.waitForSubscribers(t, 1)

	req, _, err := c.SendJoinRequest(ctx, applicant, card, JoinRequestOptions{Note: "live request"}, now)
	if err != nil {
		t.Fatalf("SendJoinRequest: %v", err)
	}
	found := false
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !found {
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				t.Fatal("subscription closed")
			}
			je, ok := ev.(JoinInboxEvent)
			if !ok {
				continue
			}
			if je.Account != owner || je.Community != session.CommunityID() || je.Inbox != card.Join.Inbox {
				t.Fatalf("join inbox event identity = %+v", je)
			}
			for _, rv := range je.View.Requests {
				if rv.Request.RequestID == req.RequestID && rv.Outcome == join.OutcomePending {
					found = true
				}
			}
		case <-time.After(50 * time.Millisecond):
		}
	}
	if !found {
		t.Fatal("RunJoinInbox did not publish the live pending request")
	}
	cancel()
	<-runErr
}

// TestJoinRequestStaleCardAfterRefound covers CORD-09 §7: a Refounding rotates
// the join_inbox; the old owner card must be rejected by staff clients until
// the owner republishes it.
func TestJoinRequestStaleCardAfterRefound(t *testing.T) {
	ctx := context.Background()
	c, _, now := newJoinTestClient(t)
	ownerSk := nostr.Generate()
	owner, _ := c.AddAccount(ownerSk)
	session, err := c.CreateCommunity(owner, CommunityOptions{Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.PublishGenesis(ctx, "Refoundville", now); err != nil {
		t.Fatalf("genesis: %v", err)
	}
	card, _, err := session.PublishPublicCard(ctx, PublicCardOptions{RequestJoin: true}, now+1000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Refound(ctx, RefoundOptions{At: now + 2000}); err != nil {
		t.Fatalf("Refound: %v", err)
	}
	if err := session.VerifyPublicCard(card); !errors.Is(err, join.ErrStaleInbox) {
		t.Fatalf("VerifyPublicCard after refound = %v, want ErrStaleInbox", err)
	}
	if _, err := session.JoinInbox(ctx, JoinInboxOptions{Card: card}); !errors.Is(err, join.ErrStaleInbox) {
		t.Fatalf("JoinInbox with stale card = %v, want ErrStaleInbox", err)
	}
}

func TestJoinInboxRequiresReviewAuthority(t *testing.T) {
	ctx := context.Background()
	c, _, now := newJoinTestClient(t)
	ownerSk := nostr.Generate()
	memberSk := nostr.Generate()
	owner, _ := c.AddAccount(ownerSk)
	member, _ := c.AddAccount(memberSk)
	ownerSession, err := c.CreateCommunity(owner, CommunityOptions{Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatal(err)
	}
	card, _, err := ownerSession.PublishPublicCard(ctx, PublicCardOptions{RequestJoin: true}, now)
	if err != nil {
		t.Fatal(err)
	}
	memberSession, err := c.OpenSession(member, ownerSession.Access().MemberView())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := memberSession.JoinInbox(ctx, JoinInboxOptions{Card: card}); !errors.Is(err, ErrNotStaff) {
		t.Fatalf("ordinary member JoinInbox = %v, want ErrNotStaff", err)
	}
	if _, _, err := memberSession.PublishPublicCard(ctx, PublicCardOptions{RequestJoin: true}, now); !errors.Is(err, ErrNotStaff) {
		t.Fatalf("non-owner PublishPublicCard = %v, want ErrNotStaff", err)
	}
}

func publishedKinds(pool *fakePool) []nostr.Kind {
	pool.mu.Lock()
	defer pool.mu.Unlock()
	out := make([]nostr.Kind, 0, len(pool.published))
	for _, ev := range pool.published {
		out = append(out, ev.Kind)
	}
	return out
}
