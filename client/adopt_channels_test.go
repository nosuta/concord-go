package client

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
)

// TestAdoptPublicChannelsDemotesStalePrivateEntry covers the Pixel Art case: a
// Community List snapshot may carry a private key for a channel the Control
// Plane defines as public. The session must follow the Control Plane, or it
// derives the Chat Plane from the stale key and address and never sees the
// channel's messages after a CORD-06 rotation.
func TestAdoptPublicChannelsDemotesStalePrivateEntry(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "general"}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create channel: %v", err)
	}
	// Simulate the stale list entry: same id, but private with a key.
	key := [32]byte{0x11}
	session.mu.Lock()
	session.channels[ch.ID] = community.Channel{ID: ch.ID, Private: true, Key: &key, Epoch: 0}
	session.mu.Unlock()

	if err := session.adoptPublicChannels(); err != nil {
		t.Fatalf("adoptPublicChannels: %v", err)
	}
	session.mu.Lock()
	got := session.channels[ch.ID]
	session.mu.Unlock()
	if got.Private || got.Key != nil {
		t.Fatalf("channel after adopt = %+v, want public with no key", got)
	}
}
