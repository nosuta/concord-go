package client

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

// TestPinListRoundTrip exercises CORD-04 §7: pinning a stored message publishes
// a Pin List whose entries a keyless reader can verify, and unpinning removes
// it. It uses the in-memory fake pool, so no network is involved.
func TestPinListRoundTrip(t *testing.T) {
	ctx := context.Background()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: newFakePool(), Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	ownerKey := nostr.SecretKey{5}
	owner, _ := c.AddAccount(ownerKey)
	channelID := [32]byte{0x11}
	session, err := c.CreateCommunity(owner, CommunityOptions{
		Channels: []community.Channel{{ID: channelID}},
	})
	if err != nil {
		t.Fatalf("create community: %v", err)
	}

	_, rumor, err := session.SendMessageRumor(ctx, channelID, "hello pin", 1_700_000_001_000)
	if err != nil {
		t.Fatalf("send message: %v", err)
	}

	// Nothing pinned yet.
	if pinned, err := session.Pins(ctx, channelID); err != nil || len(pinned) != 0 {
		t.Fatalf("initial pins = %v, %v; want empty", pinned, err)
	}

	if err := session.PinMessage(ctx, channelID, rumor.ID); err != nil {
		t.Fatalf("pin: %v", err)
	}
	// Pinning again is idempotent.
	if err := session.PinMessage(ctx, channelID, rumor.ID); err != nil {
		t.Fatalf("re-pin: %v", err)
	}

	pinned, err := session.Pins(ctx, channelID)
	if err != nil {
		t.Fatalf("pins: %v", err)
	}
	if len(pinned) != 1 {
		t.Fatalf("pins = %d entries, want 1", len(pinned))
	}
	got := pinned[0]
	if got.ID != rumor.ID || got.Content != "hello pin" || got.Author != owner ||
		got.Channel != channelID || got.At != 1_700_000_001_000 || got.Edited {
		t.Fatalf("pinned message = %+v", got)
	}

	if err := session.UnpinMessage(ctx, channelID, rumor.ID); err != nil {
		t.Fatalf("unpin: %v", err)
	}
	// Unpinning again is idempotent.
	if err := session.UnpinMessage(ctx, channelID, rumor.ID); err != nil {
		t.Fatalf("re-unpin: %v", err)
	}
	if pinned, err := session.Pins(ctx, channelID); err != nil || len(pinned) != 0 {
		t.Fatalf("pins after unpin = %v, %v; want empty", pinned, err)
	}

	// Pinning a message that is not in the local store fails clearly.
	if err := session.PinMessage(ctx, channelID, nostr.ID{0xAB}); err != ErrMessageNotFound {
		t.Fatalf("pin missing message err = %v, want ErrMessageNotFound", err)
	}
}

// TestPinListPrivateChannel seals a private channel's Pin List under its group
// key, so it round-trips like the public form.
func TestPinListPrivateChannel(t *testing.T) {
	ctx := context.Background()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: newFakePool(), Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	ownerKey := nostr.SecretKey{6}
	owner, _ := c.AddAccount(ownerKey)
	session, err := c.CreateCommunity(owner, CommunityOptions{})
	if err != nil {
		t.Fatalf("create community: %v", err)
	}
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "secret", Private: true}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create private channel: %v", err)
	}
	if ch.ID == ([32]byte{}) {
		t.Fatal("private channel has no id")
	}
	_, rumor, err := session.SendMessageRumor(ctx, ch.ID, "secret pin", 1_700_000_002_000)
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if err := session.PinMessage(ctx, ch.ID, rumor.ID); err != nil {
		t.Fatalf("pin: %v", err)
	}
	pinned, err := session.Pins(ctx, ch.ID)
	if err != nil {
		t.Fatalf("pins: %v", err)
	}
	if len(pinned) != 1 || pinned[0].Content != "secret pin" {
		t.Fatalf("private pins = %+v", pinned)
	}
}
