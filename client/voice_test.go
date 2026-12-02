package client

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/voice"
	"github.com/nosuta/nostr"
)

// voiceFixture opens one session in a shared fake relay set. When access is
// non-nil the session joins that community as a member; otherwise a fresh
// community is created. channelID is registered for the session.
func voiceFixture(t *testing.T, pool *fakePool, mem store.Store, seed byte, access *community.Access, channelID [32]byte) (*Client, *Session) {
	t.Helper()
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	pk, err := c.AddAccount(nostr.SecretKey{seed})
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	var session *Session
	if access == nil {
		session, err = c.CreateCommunity(pk, CommunityOptions{Channels: []community.Channel{{ID: channelID}}})
	} else {
		session, err = c.OpenSession(pk, *access)
		if err == nil {
			err = session.AddChannel(community.Channel{ID: channelID})
		}
	}
	if err != nil {
		t.Fatalf("open session: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, session
}

func TestVoiceKeysAndSenderKey(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	channelID := [32]byte{0x55}
	_, session := voiceFixture(t, pool, mem, 3, nil, channelID)

	keys, err := session.VoiceKeys(channelID)
	if err != nil {
		t.Fatal(err)
	}
	want, err := voice.KeysFor(session.Access(), community.Channel{ID: channelID})
	if err != nil {
		t.Fatal(err)
	}
	if keys.Signer.PublicKey != want.Signer.PublicKey || keys.MediaKey != want.MediaKey {
		t.Fatal("session voice keys differ from direct derivation")
	}

	room, err := session.VoiceRoom(channelID)
	if err != nil {
		t.Fatal(err)
	}
	if room != keys.Signer.PublicKey.Hex() || len(room) != 64 {
		t.Fatalf("room = %q", room)
	}

	sender, err := session.SenderKey(channelID, "identity-1")
	if err != nil {
		t.Fatal(err)
	}
	direct, err := voice.SenderKey(keys.MediaKey, "identity-1")
	if err != nil {
		t.Fatal(err)
	}
	if sender != direct {
		t.Fatal("session sender key differs from direct derivation")
	}
	if _, err := session.VoiceKeys([32]byte{0xff}); err != ErrUnknownChannel {
		t.Fatalf("unknown channel err = %v", err)
	}
}

func TestPresenceRoundTripThroughRelays(t *testing.T) {
	pool := newFakePool()
	channelID := [32]byte{0x66}
	_, owner := voiceFixture(t, pool, store.NewMemStore(), 3, nil, channelID)
	access := owner.Access()
	_, member := voiceFixture(t, pool, store.NewMemStore(), 4, &access, channelID)

	ownerCtx, ownerCancel := context.WithCancel(context.Background())
	defer ownerCancel()
	memberCtx, memberCancel := context.WithCancel(context.Background())
	defer memberCancel()
	go func() { _ = owner.Run(ownerCtx) }()
	go func() { _ = member.Run(memberCtx) }()
	pool.waitForSubscribers(t, 2)

	sub := owner.client.Subscribe()
	defer sub.Close()

	at := owner.client.Now()
	if _, err := member.SendPresence(memberCtx, channelID, voice.VerbJoined, "ident-member", "https://Broker.Example/", at); err != nil {
		t.Fatalf("send presence: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	var got PresenceEvent
	found := false
	for !found && time.Now().Before(deadline) {
		select {
		case ev := <-sub.Events():
			if p, ok := ev.(PresenceEvent); ok && p.Author == member.Account() {
				got, found = p, true
			}
		case <-time.After(50 * time.Millisecond):
		}
	}
	if !found {
		t.Fatal("owner did not receive the member's presence")
	}
	if !got.Joined || got.Identity != "ident-member" || got.Broker != "https://broker.example" || !got.Verified {
		t.Fatalf("presence event = %+v", got)
	}

	parts := owner.CallParticipants(channelID, owner.client.Now())
	if len(parts) != 1 || parts[0].Author != member.Account() || !parts[0].Verified {
		t.Fatalf("participants = %+v", parts)
	}

	// A left announcement clears the participant.
	if _, err := member.SendPresence(memberCtx, channelID, voice.VerbLeft, "", "", at+1); err != nil {
		t.Fatalf("send left: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for len(owner.CallParticipants(channelID, owner.client.Now())) != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if parts := owner.CallParticipants(channelID, owner.client.Now()); len(parts) != 0 {
		t.Fatalf("participants after left = %+v", parts)
	}
}

func TestPresenceIdentityConflict(t *testing.T) {
	pool := newFakePool()
	channelID := [32]byte{0x77}
	_, a := voiceFixture(t, pool, store.NewMemStore(), 3, nil, channelID)
	access := a.Access()
	_, b := voiceFixture(t, pool, store.NewMemStore(), 4, &access, channelID)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = a.Run(ctx) }()
	go func() { _ = b.Run(ctx) }()
	pool.waitForSubscribers(t, 2)

	at := a.client.Now()
	if _, err := a.SendPresence(ctx, channelID, voice.VerbJoined, "shared", "https://a.example", at); err != nil {
		t.Fatal(err)
	}
	if _, err := b.SendPresence(ctx, channelID, voice.VerbJoined, "shared", "https://a.example", at+1); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		parts := a.CallParticipants(channelID, a.client.Now())
		if len(parts) == 2 {
			for _, p := range parts {
				if p.Verified {
					t.Fatalf("contested identity must be unverified: %+v", p)
				}
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("did not observe both claimants")
}

func TestStartCallHeartbeatAndLeave(t *testing.T) {
	pool := newFakePool()
	channelID := [32]byte{0x88}
	_, session := voiceFixture(t, pool, store.NewMemStore(), 3, nil, channelID)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	err := session.StartCall(ctx, CallOptions{Channel: channelID, Broker: "https://a.example", Identity: "id"})
	if err == nil {
		t.Fatal("StartCall should return the cancellation error")
	}
	if parts := session.CallParticipants(channelID, session.client.Now()); len(parts) != 0 {
		t.Fatalf("participants after StartCall returns = %+v", parts)
	}
	if pool.publishedCount() < 2 {
		t.Fatalf("published %d wraps, want joined and left", pool.publishedCount())
	}
}

func TestFrameSealAcrossSessions(t *testing.T) {
	pool := newFakePool()
	channelID := [32]byte{0x99}
	_, a := voiceFixture(t, pool, store.NewMemStore(), 3, nil, channelID)
	access := a.Access()
	_, b := voiceFixture(t, pool, store.NewMemStore(), 4, &access, channelID)

	sealer, err := a.FrameSealer(channelID, "identity-x")
	if err != nil {
		t.Fatal(err)
	}
	frame, err := sealer.Seal([]byte("media payload"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := b.OpenFrame(channelID, "identity-x", frame)
	if err != nil {
		t.Fatalf("cross-session open: %v", err)
	}
	if string(got) != "media payload" {
		t.Fatalf("decoded = %q", got)
	}
	// A different identity is a different key domain.
	if _, err := b.OpenFrame(channelID, "identity-y", frame); err == nil {
		t.Fatal("frame opened under the wrong identity")
	}
}

func TestCallRendezvousConverges(t *testing.T) {
	pool := newFakePool()
	channelID := [32]byte{0x9a}
	_, a := voiceFixture(t, pool, store.NewMemStore(), 3, nil, channelID)
	access := a.Access()
	_, b := voiceFixture(t, pool, store.NewMemStore(), 4, &access, channelID)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = a.Run(ctx) }()
	go func() { _ = b.Run(ctx) }()
	pool.waitForSubscribers(t, 2)

	at := a.client.Now()
	if _, err := a.SendPresence(ctx, channelID, voice.VerbJoined, "id-a", "https://a.example", at); err != nil {
		t.Fatal(err)
	}
	if _, err := b.SendPresence(ctx, channelID, voice.VerbJoined, "id-b", "https://b.example", at+1); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		pa := a.CallParticipants(channelID, a.client.Now())
		pb := b.CallParticipants(channelID, b.client.Now())
		if len(pa) == 2 && len(pb) == 2 {
			ca, err := a.CallRendezvous(channelID, "https://a.example", a.client.Now())
			if err != nil {
				t.Fatal(err)
			}
			cb, err := b.CallRendezvous(channelID, "https://b.example", b.client.Now())
			if err != nil {
				t.Fatal(err)
			}
			if ca.Target != cb.Target {
				t.Fatalf("rendezvous split: a=%s b=%s", ca.Target, cb.Target)
			}
			if ca.Target != "https://a.example" && ca.Target != "https://b.example" {
				t.Fatalf("target %s is not one of the offered brokers", ca.Target)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("participants did not converge in time")
}

func TestPresenceClearsOnEpochRotation(t *testing.T) {
	pool := newFakePool()
	channelID := [32]byte{0xab}
	key := [32]byte{0x01}
	c, err := New(Config{Pool: pool, Store: store.NewMemStore()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	pk, err := c.AddAccount(nostr.SecretKey{3})
	if err != nil {
		t.Fatal(err)
	}
	session, err := c.CreateCommunity(pk, CommunityOptions{
		Channels: []community.Channel{{ID: channelID, Private: true, Key: &key, Epoch: 0}},
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := session.SendPresence(context.Background(), channelID, voice.VerbJoined, "id", "https://a.example", c.Now()); err != nil {
		t.Fatal(err)
	}
	if parts := session.CallParticipants(channelID, c.Now()); len(parts) != 1 {
		t.Fatalf("participants before rotation = %+v", parts)
	}

	// A rotation bumps the channel epoch and mints a new key.
	rotated := [32]byte{0x02}
	if err := session.AddChannel(community.Channel{ID: channelID, Private: true, Key: &rotated, Epoch: 1}); err != nil {
		t.Fatal(err)
	}
	if parts := session.CallParticipants(channelID, c.Now()); len(parts) != 0 {
		t.Fatalf("participants after rotation = %+v, want none", parts)
	}

	// A stale announcement for the old epoch is rejected outright.
	stale, err := voice.PresenceRumor(session.Account(), channelID, 0, voice.VerbJoined, "id", "https://a.example", c.Now())
	if err != nil {
		t.Fatal(err)
	}
	session.mu.Lock()
	session.applyChatLocked(channelID, stale)
	session.mu.Unlock()
	if parts := session.CallParticipants(channelID, c.Now()); len(parts) != 0 {
		t.Fatalf("stale-epoch presence folded = %+v", parts)
	}
}

// TestStartCallPresenceErrorsAreNonFatal pins the best-effort contract: a
// transient ephemeral publish failure must not tear down the heartbeat, or a
// call stays invisible until the frontend rejoins (CORD-07 §4).
func TestStartCallPresenceErrorsAreNonFatal(t *testing.T) {
	pool := newFakePool()
	channelID := [32]byte{0xAB}
	_, session := voiceFixture(t, pool, store.NewMemStore(), 3, nil, channelID)
	pool.failPublishes(errors.New("mute: no one was listening for this"))

	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	err := session.StartCall(ctx, CallOptions{Channel: channelID, Broker: "https://a.example", Identity: "id"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("StartCall err = %v, want the deadline, not the publish error", err)
	}
	if pool.publishedCount() == 0 {
		t.Fatal("StartCall should have attempted to announce presence")
	}
}

// TestRunResubscribesOnChannelAdded pins that a Channel learned after Run
// started still gets its Chat Plane subscribed: a public channel is only
// discovered by folding the Control Plane, so without a resubscribe its
// CORD-07 presence would never arrive.
func TestRunResubscribesOnChannelAdded(t *testing.T) {
	pool := newFakePool()
	c, err := New(Config{Pool: pool, Store: store.NewMemStore()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	pk, err := c.AddAccount(nostr.SecretKey{7})
	if err != nil {
		t.Fatal(err)
	}
	session, err := c.CreateCommunity(pk, CommunityOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = session.Run(ctx) }()
	pool.waitForSubscribers(t, 1)
	before := pool.subscriberCount()

	if err := session.AddChannel(community.Channel{ID: [32]byte{0x42}}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if pool.subscriberCount() > before {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("subscribers = %d after AddChannel, want more than %d", pool.subscriberCount(), before)
}
