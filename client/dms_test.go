package client

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/dm"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// TestDmSendReceive exercises the full engine path: seal on send, gift wrap on
// the fake pool, unwrap in RunDm, persistence, unread, and the read marker.
func TestDmSendReceive(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	relays := []string{"wss://relay.example"}

	senderSk := nostr.Generate()
	recvSk := nostr.Generate()
	sender := senderSk.Public()
	recv := recvSk.Public()

	// The recipient advertises a DM relay list; strict NIP-17 needs it.
	recvList := nostr.Event{
		Kind:      dm.KindDMRelayList,
		PubKey:    recv,
		CreatedAt: 1_000,
		Tags:      nostr.Tags{{"relay", "wss://recv-dm.example"}},
	}
	if err := recvList.Sign(recvSk); err != nil {
		t.Fatalf("sign recipient relay list: %v", err)
	}
	pool.store(recvList)

	sendClient, err := New(Config{Pool: pool, Store: mem, Relays: relays, DmRelays: []string{"wss://send-dm.example"}})
	if err != nil {
		t.Fatalf("new sender client: %v", err)
	}
	if _, err := sendClient.AddAccount(senderSk); err != nil {
		t.Fatalf("add sender: %v", err)
	}
	recvClient, err := New(Config{Pool: pool, Store: mem, Relays: relays, DmRelays: []string{"wss://recv-dm.example"}})
	if err != nil {
		t.Fatalf("new recipient client: %v", err)
	}
	if _, err := recvClient.AddAccount(recvSk); err != nil {
		t.Fatalf("add recipient: %v", err)
	}

	sub := recvClient.Subscribe()
	defer sub.Close()
	runErr := make(chan error, 1)
	go func() { runErr <- recvClient.RunDm(ctx, recv) }()
	pool.waitForSubscribers(t, 1)

	at := wire.Millis(1_700_000_000_123)
	if _, err := sendClient.SendDm(ctx, sender, recv, "hello dm", at); err != nil {
		t.Fatalf("SendDm: %v", err)
	}

	ev := receiveEvent(t, sub.Events())
	dme, ok := ev.(DmEvent)
	if !ok {
		t.Fatalf("event = %T, want DmEvent", ev)
	}
	if dme.Account != recv || dme.Peer != sender {
		t.Fatalf("DmEvent parties = %s/%s", dme.Account, dme.Peer)
	}
	if dme.Message.Content != "hello dm" || dme.Message.At != at || dme.Message.Outgoing {
		t.Fatalf("DmEvent message = %+v", dme.Message)
	}

	threads, err := recvClient.DmConversations(ctx, recv)
	if err != nil {
		t.Fatalf("DmConversations: %v", err)
	}
	if len(threads) != 1 || threads[0].Peer != sender || !threads[0].Unread {
		t.Fatalf("threads = %+v", threads)
	}
	if threads[0].LastText != "hello dm" || threads[0].LastAt != at {
		t.Fatalf("thread summary = %+v", threads[0])
	}

	msgs, hasMore, err := recvClient.DmMessages(ctx, recv, sender, 0, 0)
	if err != nil {
		t.Fatalf("DmMessages: %v", err)
	}
	if hasMore || len(msgs) != 1 || msgs[0].Content != "hello dm" || msgs[0].Outgoing {
		t.Fatalf("messages = %+v hasMore=%v", msgs, hasMore)
	}

	if err := recvClient.MarkDmRead(ctx, recv, sender, at); err != nil {
		t.Fatalf("MarkDmRead: %v", err)
	}
	threads, err = recvClient.DmConversations(ctx, recv)
	if err != nil {
		t.Fatalf("DmConversations after read: %v", err)
	}
	if len(threads) != 1 || threads[0].Unread {
		t.Fatalf("thread still unread: %+v", threads)
	}

	cancel()
	<-runErr

	// The sender stored its own outgoing copy.
	sent, _, err := sendClient.DmMessages(context.Background(), sender, recv, 0, 0)
	if err != nil {
		t.Fatalf("sender DmMessages: %v", err)
	}
	if len(sent) != 1 || !sent[0].Outgoing || sent[0].Content != "hello dm" {
		t.Fatalf("sender messages = %+v", sent)
	}
}

// TestDmRelayRouting proves the P1 read/write split: DM reads and the sender
// copy use the DM relay set, while the recipient copy goes to the peer's
// advertised kind-10050 relays.
func TestDmRelayRouting(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })

	const (
		dmRelay   = "wss://dm.example"
		peerRelay = "wss://peer-dm.example"
		inbox     = "wss://inbox.example"
		outbox    = "wss://outbox.example"
	)
	senderSk := nostr.Generate()
	peerSk := nostr.Generate()
	peer := peerSk.Public()

	c, err := New(Config{
		Pool:       pool,
		Store:      mem,
		Relays:     []string{outbox},
		ReadRelays: []string{inbox},
		DmRelays:   []string{dmRelay},
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddAccount(senderSk); err != nil {
		t.Fatalf("add account: %v", err)
	}

	// The peer publishes a kind-10050 list pointing at its own DM relay.
	list := nostr.Event{
		Kind:      dm.KindDMRelayList,
		PubKey:    peer,
		CreatedAt: 1_000,
		Tags:      nostr.Tags{{"relay", peerRelay}},
	}
	if err := list.Sign(peerSk); err != nil {
		t.Fatalf("sign relay list: %v", err)
	}
	pool.store(list)

	if _, err := c.SendDm(ctx, senderSk.Public(), peer, "routed", 1_700_000_000_000); err != nil {
		t.Fatalf("SendDm: %v", err)
	}
	if !pool.publishedTo(dmRelay) {
		t.Fatal("self copy was not published to the DM relay set")
	}
	if !pool.publishedTo(peerRelay) {
		t.Fatal("recipient copy was not published to the peer's DM relay")
	}
	if pool.publishedTo(inbox) {
		t.Fatal("DM publish leaked to the Inbox relay set")
	}
}

// TestSendDmRequiresOwnDmRelays asserts that an account with no DM relay set
// (neither configured nor advertised) cannot send, per NIP-17.
func TestSendDmRequiresOwnDmRelays(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })

	senderSk := nostr.Generate()
	peerSk := nostr.Generate()
	peer := peerSk.Public()

	c, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://outbox.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddAccount(senderSk); err != nil {
		t.Fatalf("add account: %v", err)
	}
	// The peer is ready to receive; only the sender lacks DM relays.
	list := nostr.Event{
		Kind:      dm.KindDMRelayList,
		PubKey:    peer,
		CreatedAt: 1_000,
		Tags:      nostr.Tags{{"relay", "wss://peer-dm.example"}},
	}
	if err := list.Sign(peerSk); err != nil {
		t.Fatalf("sign peer relay list: %v", err)
	}
	pool.store(list)

	if _, err := c.SendDm(ctx, senderSk.Public(), peer, "hi", 1); !errors.Is(err, ErrNoDmRelays) {
		t.Fatalf("SendDm without own DM relays = %v, want ErrNoDmRelays", err)
	}
	if pool.publishedCount() != 0 {
		t.Fatal("SendDm published despite having no DM relays")
	}
}

// TestSendDmRequiresPeerDmRelays asserts strict NIP-17: a recipient with no
// kind-10050 list is treated as incompatible, so nothing is sent or stored.
func TestSendDmRequiresPeerDmRelays(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })

	senderSk := nostr.Generate()
	peerSk := nostr.Generate()
	peer := peerSk.Public()

	c, err := New(Config{
		Pool:     pool,
		Store:    mem,
		Relays:   []string{"wss://outbox.example"},
		DmRelays: []string{"wss://send-dm.example"},
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddAccount(senderSk); err != nil {
		t.Fatalf("add account: %v", err)
	}
	// The peer advertises only NIP-65 relays, not a kind-10050 list.
	list := nostr.Event{
		Kind:      nostr.KindRelayListMetadata,
		PubKey:    peer,
		CreatedAt: 1_000,
		Tags:      nostr.Tags{{"r", "wss://peer-read.example", "read"}},
	}
	if err := list.Sign(peerSk); err != nil {
		t.Fatalf("sign peer relay list: %v", err)
	}
	pool.store(list)

	if _, err := c.SendDm(ctx, senderSk.Public(), peer, "hi", 1); !errors.Is(err, ErrPeerNoDmRelays) {
		t.Fatalf("SendDm to peer without kind 10050 = %v, want ErrPeerNoDmRelays", err)
	}
	if pool.publishedCount() != 0 {
		t.Fatal("SendDm published to a peer that is not ready to receive")
	}
	threads, err := c.DmConversations(ctx, senderSk.Public())
	if err != nil {
		t.Fatalf("DmConversations: %v", err)
	}
	if len(threads) != 0 {
		t.Fatalf("failed SendDm stored a thread: %+v", threads)
	}
}

// TestRunDmUsesDmRelays asserts the DM subscription targets the DM relay set
// and not the Inbox/Outbox sets.
func TestRunDmUsesDmRelays(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })

	sk := nostr.Generate()
	pub := sk.Public()
	c, err := New(Config{
		Pool:       pool,
		Store:      mem,
		Relays:     []string{"wss://outbox.example"},
		ReadRelays: []string{"wss://inbox.example"},
		DmRelays:   []string{"wss://dm.example"},
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddAccount(sk); err != nil {
		t.Fatalf("add account: %v", err)
	}
	go func() { _ = c.RunDm(ctx, pub) }()
	pool.waitForSubscribers(t, 1)
	if !pool.subscribedTo("wss://dm.example") {
		t.Fatal("DM subscription did not target the DM relay set")
	}
	if pool.subscribedTo("wss://inbox.example") || pool.subscribedTo("wss://outbox.example") {
		t.Fatal("DM subscription leaked to the Inbox/Outbox relay sets")
	}
}

// TestRunDmSubscribesCommunityRelays covers the receive-side companion to the
// Direct Invite community-relay fallback: an account with no DM relay of its
// own still receives a direct invite on the relays of a joined community.
func TestRunDmSubscribesCommunityRelays(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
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
	recipientSk := nostr.Generate()
	recipient, err := c.AddAccount(recipientSk)
	if err != nil {
		t.Fatalf("add recipient: %v", err)
	}
	if _, err := c.CreateCommunity(recipient, CommunityOptions{Relays: []string{"wss://community.example"}}); err != nil {
		t.Fatalf("create recipient community: %v", err)
	}
	senderSk := nostr.Generate()
	sender, err := c.AddAccount(senderSk)
	if err != nil {
		t.Fatalf("add sender: %v", err)
	}
	senderSession, err := c.CreateCommunity(sender, CommunityOptions{Relays: []string{"wss://community.example"}})
	if err != nil {
		t.Fatalf("create sender community: %v", err)
	}

	runErr := make(chan error, 1)
	go func() { runErr <- c.RunDm(ctx, recipient) }()
	pool.waitForSubscribers(t, 1)
	if !pool.subscribedTo("wss://community.example") {
		t.Fatal("DM subscription did not target the joined community relay")
	}
	if pool.subscribedTo("wss://config.example") {
		t.Fatal("DM subscription used the configured relay instead of a joined community relay")
	}

	if err := senderSession.SendDirectInvite(ctx, recipient, InviteOptions{}, c.Now()); err != nil {
		t.Fatalf("SendDirectInvite: %v", err)
	}
	if !pool.publishedTo("wss://community.example") {
		t.Fatal("direct invite was not published to the shared community relay")
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		invites, err := c.ReceivedInvites(ctx, recipient)
		if err != nil {
			t.Fatalf("ReceivedInvites: %v", err)
		}
		if len(invites) == 1 {
			if invites[0].Kind != InviteKindDirect || invites[0].From != sender {
				t.Fatalf("received invite = %+v", invites[0])
			}
			cancel()
			<-runErr
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("direct invite delivered to the community relay was not received")
}

// TestDmRequestMuteBlock covers the P3 conversation flags: an incoming-only
// thread is a request until the account replies, mute is recorded, and a
// blocked peer cannot be messaged.
func TestDmRequestMuteBlock(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })

	accountSk := nostr.Generate()
	account := accountSk.Public()
	peerSk := nostr.Generate()
	peer := peerSk.Public()

	list := nostr.Event{
		Kind:      dm.KindDMRelayList,
		PubKey:    peer,
		CreatedAt: 1_000,
		Tags:      nostr.Tags{{"relay", "wss://peer-dm.example"}},
	}
	if err := list.Sign(peerSk); err != nil {
		t.Fatalf("sign peer list: %v", err)
	}
	pool.store(list)

	c, err := New(Config{
		Pool:     pool,
		Store:    mem,
		Relays:   []string{"wss://outbox.example"},
		DmRelays: []string{"wss://dm.example"},
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddAccount(accountSk); err != nil {
		t.Fatalf("add account: %v", err)
	}

	// An incoming-only conversation is a request.
	incoming := dm.Message{
		ID:        nostr.Event{Content: "hi"}.GetID(),
		Author:    peer,
		Recipient: account,
		Content:   "hi",
		At:        wire.Millis(1_000),
	}
	if _, fresh, err := c.recordDm(ctx, account, incoming); err != nil || !fresh {
		t.Fatalf("recordDm = fresh %v, err %v", fresh, err)
	}
	threads, err := c.DmConversations(ctx, account)
	if err != nil {
		t.Fatalf("DmConversations: %v", err)
	}
	if len(threads) != 1 || !threads[0].Request || threads[0].Blocked {
		t.Fatalf("thread flags = %+v, want request", threads)
	}

	// Replying retires the request state.
	if _, err := c.SendDm(ctx, account, peer, "hello back", 2_000); err != nil {
		t.Fatalf("SendDm: %v", err)
	}
	threads, _ = c.DmConversations(ctx, account)
	if threads[0].Request {
		t.Fatal("reply did not retire the request state")
	}

	// Mute is recorded and round-trips.
	if err := c.SetDmMuted(ctx, account, peer, true); err != nil {
		t.Fatalf("SetDmMuted: %v", err)
	}
	threads, _ = c.DmConversations(ctx, account)
	if !threads[0].Muted {
		t.Fatal("mute did not persist")
	}

	// Blocking refuses further sends and marks the thread.
	if err := c.BlockDm(ctx, account, peer, true); err != nil {
		t.Fatalf("BlockDm: %v", err)
	}
	if _, err := c.SendDm(ctx, account, peer, "again", 3_000); !errors.Is(err, ErrDmBlocked) {
		t.Fatalf("SendDm to blocked peer = %v, want ErrDmBlocked", err)
	}
	threads, _ = c.DmConversations(ctx, account)
	if !threads[0].Blocked {
		t.Fatal("block did not persist")
	}
	if err := c.BlockDm(ctx, account, peer, false); err != nil {
		t.Fatalf("unblock: %v", err)
	}
}

// TestDmRejectsSelfAndNoAccount covers the argument guards.
func TestDmRejectsSelfAndNoAccount(t *testing.T) {
	ctx := context.Background()
	c, err := New(Config{Pool: newFakePool(), Store: store.NewMemStore()})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	sk := nostr.Generate()
	pub := sk.Public()
	if _, err := c.AddAccount(sk); err != nil {
		t.Fatalf("add account: %v", err)
	}
	if _, err := c.SendDm(ctx, pub, pub, "self", 1); !errors.Is(err, dm.ErrNoRecipient) {
		t.Fatalf("SendDm to self = %v, want ErrNoRecipient", err)
	}
	other := nostr.Generate().Public()
	if _, err := c.SendDm(ctx, other, pub, "hi", 1); !errors.Is(err, ErrNoAccount) {
		t.Fatalf("SendDm from unknown account = %v, want ErrNoAccount", err)
	}
}
