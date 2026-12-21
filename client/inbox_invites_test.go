package client

import (
	"context"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/dm"
	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

func TestInviteLinksExtraction(t *testing.T) {
	signer := nostr.Generate().Public()
	link := invite.Link("https://app.example", signer, []string{"wss://relay.example"}, "ABCDEF")
	got := InviteLinks("hey, join us at " + link + " please!")
	if len(got) != 1 || got[0] != link {
		t.Fatalf("InviteLinks = %v, want [%s]", got, link)
	}
	// Japanese prose can sit directly against the URL with no space. The
	// fragment alphabet ends the token, so both the prefix and suffix are cut.
	if got := InviteLinks("参加はこちら" + link + "です"); len(got) != 1 || got[0] != link {
		t.Fatalf("InviteLinks with Japanese suffix = %v, want [%s]", got, link)
	}
	if got := InviteLinks("「" + link + "」。"); len(got) != 1 || got[0] != link {
		t.Fatalf("InviteLinks in Japanese quotes = %v, want [%s]", got, link)
	}
	// A legacy malformed base (`/?#/invite/...`) still extracts: the last '#'
	// delimits the token and ParseLink repairs the route behind the first one.
	broken := "http://localhost:9999/?#/invite/" + strings.TrimPrefix(link, "https://app.example/invite/")
	if got := InviteLinks(broken); len(got) != 1 || got[0] != broken {
		t.Fatalf("InviteLinks with malformed base = %v, want [%s]", got, broken)
	}
	if len(InviteLinks("see https://example.com/foo#bar and "+signer.Hex())) != 0 {
		t.Fatal("InviteLinks matched a non-invite token")
	}
}

// TestReceivedInvitesAggregate covers recording a link from an incoming message,
// deduping it, and the handled marker.
func TestReceivedInvitesAggregate(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })

	sk := nostr.Generate()
	account := sk.Public()
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddAccount(sk); err != nil {
		t.Fatalf("add account: %v", err)
	}

	signer := nostr.Generate().Public()
	from := nostr.Generate().Public()
	link := invite.Link("https://app.example", signer, []string{"wss://relay.example"}, "ABCDEF")

	// An incoming DM carrying the link is aggregated by recordDm.
	incoming := dm.Message{
		ID:        nostr.Event{Content: link}.GetID(),
		Author:    from,
		Recipient: account,
		Content:   "join: " + link,
		At:        wire.Millis(1_000),
	}
	if _, fresh, err := c.recordDm(ctx, account, incoming); err != nil || !fresh {
		t.Fatalf("recordDm = fresh %v, err %v", fresh, err)
	}
	list, err := c.ReceivedInvites(ctx, account)
	if err != nil {
		t.Fatalf("ReceivedInvites: %v", err)
	}
	if len(list) != 1 || list[0].Link != link || list[0].From != from || list[0].At != 1_000 {
		t.Fatalf("invites = %+v", list)
	}
	if list[0].Signer != signer || list[0].Handled {
		t.Fatalf("invite fields = %+v", list[0])
	}

	// A second sighting of the same link does not duplicate it and keeps the
	// newest time.
	if err := c.recordReceivedInvite(ctx, account, from, 2_000, link); err != nil {
		t.Fatalf("recordReceivedInvite: %v", err)
	}
	list, _ = c.ReceivedInvites(ctx, account)
	if len(list) != 1 || list[0].At != 2_000 {
		t.Fatalf("dedupe failed: %+v", list)
	}

	if err := c.MarkInviteHandled(ctx, account, link, true); err != nil {
		t.Fatalf("MarkInviteHandled: %v", err)
	}
	list, _ = c.ReceivedInvites(ctx, account)
	if !list[0].Handled {
		t.Fatal("handled flag did not persist")
	}

	if err := c.ForgetReceivedInvite(ctx, account, link); err != nil {
		t.Fatalf("ForgetReceivedInvite: %v", err)
	}
	list, _ = c.ReceivedInvites(ctx, account)
	if len(list) != 0 {
		t.Fatalf("invite not forgotten: %+v", list)
	}
}

// TestSendDirectInviteRoundTrip covers the sender side: Session.SendDirectInvite
// delivers to the recipient's DM relay, where RunDm records it as a direct
// invite.
func TestSendDirectInviteRoundTrip(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{
		Pool:     pool,
		Store:    mem,
		Relays:   []string{"wss://relay.example"},
		DmRelays: []string{"wss://dm.example"},
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	ownerSk := nostr.Generate()
	owner, err := c.AddAccount(ownerSk)
	if err != nil {
		t.Fatalf("add owner: %v", err)
	}
	recipientSk := nostr.Generate()
	recipient, err := c.AddAccount(recipientSk)
	if err != nil {
		t.Fatalf("add recipient: %v", err)
	}
	// The recipient advertises a DM relay so delivery resolves.
	list := nostr.Event{
		Kind:      dm.KindDMRelayList,
		PubKey:    recipient,
		CreatedAt: 1_000,
		Tags:      nostr.Tags{{"relay", "wss://recipient-dm.example"}},
	}
	if err := list.Sign(recipientSk); err != nil {
		t.Fatalf("sign relay list: %v", err)
	}
	pool.store(list)

	session, err := c.CreateCommunity(owner, CommunityOptions{Channels: []community.Channel{{ID: [32]byte{4}}}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	runErr := make(chan error, 1)
	go func() { runErr <- c.RunDm(ctx, recipient) }()
	pool.waitForSubscribers(t, 1)

	if err := session.SendDirectInvite(ctx, recipient, InviteOptions{
		RelayHints: []string{"wss://hint.example"},
	}, c.Now()); err != nil {
		t.Fatalf("SendDirectInvite: %v", err)
	}
	if !pool.publishedTo("wss://recipient-dm.example") {
		t.Fatal("direct invite not delivered to the advertised DM relay")
	}
	if pool.publishedTo("wss://hint.example") {
		t.Fatal("advertised DM relay should win over the nprofile relay hint")
	}
	if pool.publishedTo("wss://relay.example") {
		t.Fatal("community fallback was used when the advertised DM relay accepted")
	}
	sent, err := c.SentDirectInvites(ctx, owner)
	if err != nil {
		t.Fatalf("SentDirectInvites: %v", err)
	}
	if len(sent) != 1 || sent[0].Recipient != recipient || sent[0].Community != session.CommunityID() {
		t.Fatalf("sent direct invites = %#v", sent)
	}
	// A re-send refreshes the row (new label) instead of duplicating it.
	if err := session.SendDirectInvite(ctx, recipient, InviteOptions{Label: "again"}, c.Now()); err != nil {
		t.Fatalf("re-send: %v", err)
	}
	if sent, err = c.SentDirectInvites(ctx, owner); err != nil {
		t.Fatalf("SentDirectInvites after re-send: %v", err)
	}
	if len(sent) != 1 || sent[0].Label != "again" {
		t.Fatalf("sent direct invites after re-send = %#v", sent)
	}
	var got ReceivedInvite
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		list, err := c.ReceivedInvites(ctx, recipient)
		if err != nil {
			t.Fatalf("ReceivedInvites: %v", err)
		}
		if len(list) == 1 {
			got = list[0]
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got.Kind != InviteKindDirect || got.From != owner || got.Direct == nil {
		t.Fatalf("received direct invite = %+v", got)
	}
	communityID := session.CommunityID()
	if got.ID != hex.EncodeToString(communityID[:]) {
		t.Fatalf("direct invite id = %s", got.ID)
	}
	cancel()
	<-runErr
}

// TestSendDirectInviteUsesHintsForDiscovery covers a brand-new recipient:
// nprofile relay hints widen the query set for the recipient's advertised
// kind-10050/NIP-65 lists, but are never used as delivery targets. With no
// advertised list and no joined community relay the send still fails closed
// instead of publishing the giftwrap to an Outbox hint.
func TestSendDirectInviteUsesHintsForDiscovery(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	ownerSk := nostr.Generate()
	owner, err := c.AddAccount(ownerSk)
	if err != nil {
		t.Fatalf("add owner: %v", err)
	}
	recipientSk := nostr.Generate()
	recipient, err := c.AddAccount(recipientSk)
	if err != nil {
		t.Fatalf("add recipient: %v", err)
	}
	session, err := c.CreateCommunity(owner, CommunityOptions{})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	hints := InviteOptions{
		RelayHints: []string{"not a relay", " wss://recipient-outbox.example ", "wss://recipient-outbox.example"},
	}

	if err := session.SendDirectInvite(ctx, recipient, InviteOptions{}, c.Now()); !errors.Is(err, ErrPeerNoDmRelays) {
		t.Fatalf("SendDirectInvite without relay lists = %v, want ErrPeerNoDmRelays", err)
	}
	if err := session.SendDirectInvite(ctx, recipient, hints, c.Now()); !errors.Is(err, ErrPeerNoDmRelays) {
		t.Fatalf("SendDirectInvite with hints but no advertised list = %v, want ErrPeerNoDmRelays", err)
	}
	if pool.publishedTo("wss://recipient-outbox.example") || pool.publishedTo("not a relay") {
		t.Fatal("direct invite was published to a relay hint instead of a resolved DM relay")
	}

	// Once the recipient advertises kind-10050, the sender discovers it via
	// the Outbox hint and delivers only to the DM relay.
	list := nostr.Event{
		Kind:      dm.KindDMRelayList,
		PubKey:    recipient,
		CreatedAt: 1_000,
		Tags:      nostr.Tags{{"relay", "wss://recipient-dm.example"}},
	}
	if err := list.Sign(recipientSk); err != nil {
		t.Fatalf("sign relay list: %v", err)
	}
	pool.store(list)
	if err := session.SendDirectInvite(ctx, recipient, hints, c.Now()); err != nil {
		t.Fatalf("SendDirectInvite with discovery hints: %v", err)
	}
	if !pool.fetchedFrom("wss://recipient-outbox.example") {
		t.Fatal("nprofile relay hint was not used to query the recipient's relay lists")
	}
	if !pool.publishedTo("wss://recipient-dm.example") {
		t.Fatal("direct invite not delivered to the resolved DM relay")
	}
	if pool.publishedTo("wss://recipient-outbox.example") || pool.publishedTo("not a relay") {
		t.Fatal("direct invite was published to a relay hint instead of the DM relay")
	}
}

// TestSendDirectInviteFallsBackToJoinedCommunityRelays covers a recipient with
// no advertised kind-10050 or NIP-65 list: the invite goes to the relays of
// the sender's joined communities instead of failing closed. Relays of another
// account's communities must not be used.
func TestSendDirectInviteFallsBackToJoinedCommunityRelays(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{
		Pool:   pool,
		Store:  mem,
		Relays: []string{"wss://config.example"},
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	ownerSk := nostr.Generate()
	owner, err := c.AddAccount(ownerSk)
	if err != nil {
		t.Fatalf("add owner: %v", err)
	}
	otherSk := nostr.Generate()
	other, err := c.AddAccount(otherSk)
	if err != nil {
		t.Fatalf("add other: %v", err)
	}
	if _, err := c.CreateCommunity(other, CommunityOptions{Relays: []string{"wss://other-account.example"}}); err != nil {
		t.Fatalf("create other community: %v", err)
	}
	first, err := c.CreateCommunity(owner, CommunityOptions{Relays: []string{"wss://community-a.example"}})
	if err != nil {
		t.Fatalf("create first community: %v", err)
	}
	if _, err := c.CreateCommunity(owner, CommunityOptions{Relays: []string{"wss://community-b.example"}}); err != nil {
		t.Fatalf("create second community: %v", err)
	}
	recipient := nostr.Generate().Public()

	if err := first.SendDirectInvite(ctx, recipient, InviteOptions{}, c.Now()); err != nil {
		t.Fatalf("SendDirectInvite: %v", err)
	}
	for _, relay := range []string{"wss://community-a.example", "wss://community-b.example"} {
		if !pool.publishedTo(relay) {
			t.Fatalf("direct invite was not published to joined community relay %s", relay)
		}
		if !pool.fetchedFrom(relay) {
			t.Fatalf("recipient relay lists were not queried via joined community relay %s", relay)
		}
	}
	if pool.publishedTo("wss://other-account.example") {
		t.Fatal("direct invite used another account's community relay")
	}
	if pool.publishedTo("wss://config.example") {
		t.Fatal("direct invite used the configured relay instead of a joined community relay")
	}
	sent, err := c.SentDirectInvites(ctx, owner)
	if err != nil {
		t.Fatalf("SentDirectInvites: %v", err)
	}
	if len(sent) != 1 || sent[0].Recipient != recipient {
		t.Fatalf("sent direct invites = %+v", sent)
	}
}

// TestSendDirectInviteRetriesJoinedCommunityRelays covers a recipient whose
// stale kind-10050 list points at a dead relay: delivery fails there and is
// retried once against the relays of the sender's joined communities.
func TestSendDirectInviteRetriesJoinedCommunityRelays(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	ownerSk := nostr.Generate()
	owner, err := c.AddAccount(ownerSk)
	if err != nil {
		t.Fatalf("add owner: %v", err)
	}
	recipientSk := nostr.Generate()
	recipient, err := c.AddAccount(recipientSk)
	if err != nil {
		t.Fatalf("add recipient: %v", err)
	}
	list := nostr.Event{
		Kind:      dm.KindDMRelayList,
		PubKey:    recipient,
		CreatedAt: 1_000,
		Tags:      nostr.Tags{{"relay", "wss://dead-dm.example"}},
	}
	if err := list.Sign(recipientSk); err != nil {
		t.Fatalf("sign relay list: %v", err)
	}
	pool.store(list)
	session, err := c.CreateCommunity(owner, CommunityOptions{Relays: []string{"wss://community.example"}})
	if err != nil {
		t.Fatalf("create community: %v", err)
	}
	pool.failPublishesTo("wss://dead-dm.example", errors.New("relay closed"))

	if err := session.SendDirectInvite(ctx, recipient, InviteOptions{}, c.Now()); err != nil {
		t.Fatalf("SendDirectInvite: %v", err)
	}
	if got := pool.publishedCallCountTo("wss://dead-dm.example"); got != 1 {
		t.Fatalf("dead DM relay publish calls = %d, want 1", got)
	}
	if got := pool.publishedCallCountTo("wss://community.example"); got != 1 {
		t.Fatalf("community fallback publish calls = %d, want 1", got)
	}
	sent, err := c.SentDirectInvites(ctx, owner)
	if err != nil {
		t.Fatalf("SentDirectInvites: %v", err)
	}
	if len(sent) != 1 || sent[0].Recipient != recipient {
		t.Fatalf("sent direct invites = %+v", sent)
	}
}

// TestDirectInviteReceivedAndJoined covers CORD-05 §6: a Direct Invite
// giftwrapped to the account is opened by RunDm, recorded as a direct invite,
// and joined locally.
func TestDirectInviteReceivedAndJoined(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{
		Pool:     pool,
		Store:    mem,
		Relays:   []string{"wss://relay.example"},
		DmRelays: []string{"wss://dm.example"},
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	ownerSk := nostr.Generate()
	owner, err := c.AddAccount(ownerSk)
	if err != nil {
		t.Fatalf("add owner: %v", err)
	}
	recipientSk := nostr.Generate()
	recipient, err := c.AddAccount(recipientSk)
	if err != nil {
		t.Fatalf("add recipient: %v", err)
	}

	// The owner mints an invite bundle (via a real link invite) and giftwraps
	// it straight to the recipient as a Direct Invite.
	ownerSession, err := c.CreateCommunity(owner, CommunityOptions{
		Relays:   []string{"wss://relay.example"},
		Channels: []community.Channel{{ID: [32]byte{3}}},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := ownerSession.PublishGenesis(ctx, "Testville", 1_700_000_000_000); err != nil {
		t.Fatalf("publish genesis: %v", err)
	}
	link, err := ownerSession.CreateInvite(ctx, InviteOptions{}, c.Now())
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	communityID := link.Bundle.CommunityID
	wrap, err := invite.DirectInvite(link.Bundle, ownerSk, recipient)
	if err != nil {
		t.Fatalf("direct invite: %v", err)
	}

	runErr := make(chan error, 1)
	go func() { runErr <- c.RunDm(ctx, recipient) }()
	pool.waitForSubscribers(t, 1)
	pool.emit(wrap)

	// The invite is recorded (poll: RunDm handles it asynchronously).
	var got ReceivedInvite
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		list, err := c.ReceivedInvites(ctx, recipient)
		if err != nil {
			t.Fatalf("ReceivedInvites: %v", err)
		}
		if len(list) == 1 {
			got = list[0]
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got.Kind != InviteKindDirect || got.From != owner || got.Direct == nil {
		t.Fatalf("direct invite = %+v", got)
	}
	if got.ID != hex.EncodeToString(communityID[:]) {
		t.Fatalf("direct invite id = %s", got.ID)
	}
	// The Inbox renders the community name and icon from the locally held
	// bundle, without a network round-trip.
	if got.Name != "Testville" {
		t.Fatalf("direct invite preview name = %q, want Testville", got.Name)
	}

	if _, err := c.JoinReceivedInvite(ctx, recipient, got.ID, c.Now()); err != nil {
		t.Fatalf("JoinReceivedInvite: %v", err)
	}
	if _, ok := c.SessionFor(recipient, communityID); !ok {
		t.Fatal("recipient session not opened after join")
	}
	cancel()
	<-runErr
}
