package client

import (
	"context"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/typing"
	"github.com/nosuta/nostr"
)

func TestTypingRoundTripThroughRelays(t *testing.T) {
	pool := newFakePool()
	channelID := [32]byte{0x88}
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

	if _, err := member.SendTyping(memberCtx, channelID, member.client.Now()); err != nil {
		t.Fatalf("send typing: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	var got TypingEvent
	found := false
	for !found && time.Now().Before(deadline) {
		select {
		case ev := <-sub.Events():
			if typing, ok := ev.(TypingEvent); ok && typing.Author == member.Account() {
				got, found = typing, true
			}
		case <-time.After(50 * time.Millisecond):
		}
	}
	if !found {
		t.Fatal("owner did not receive the member's typing indicator")
	}
	if got.Channel != channelID {
		t.Fatalf("typing channel = %x, want %x", got.Channel, channelID)
	}
	if int64(got.Until) <= owner.client.cfg.Now().UnixMilli() {
		t.Fatalf("typing until %d is not in the future", got.Until)
	}
}

// TestUnknownChatRumorNotRendered guards against an unknown ephemeral signal
// (for example a foreign typing event) falling through as an empty
// MessageEvent: only the session's chat kind renders as a message.
func TestUnknownChatRumorNotRendered(t *testing.T) {
	pool := newFakePool()
	channelID := [32]byte{0x99}
	_, session := voiceFixture(t, pool, store.NewMemStore(), 3, nil, channelID)

	sub := session.client.Subscribe()
	defer sub.Close()

	foreign := nostr.Event{
		Kind:      typing.KindTyping,
		PubKey:    nostr.PubKey{0x0a},
		CreatedAt: nostr.Timestamp(session.client.cfg.Now().Unix()),
		Content:   "",
	}
	foreign.ID = foreign.GetID()
	session.mu.Lock()
	session.applyChatLocked(channelID, foreign)
	session.mu.Unlock()

	select {
	case ev := <-sub.Events():
		if msg, ok := ev.(MessageEvent); ok {
			t.Fatalf("foreign rumor rendered as a message: %+v", msg)
		}
	case <-time.After(100 * time.Millisecond):
	}
}
