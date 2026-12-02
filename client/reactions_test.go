package client

import (
	"context"
	"strings"
	"testing"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// TestSendReactionTally sends a NIP-25 like and reads it back from the
// per-target tallies, checking the tag shape (e/p, channel binding) and that the
// like normalizes to 👍 and is attributed to the sender.
func TestSendReactionTally(t *testing.T) {
	ctx := context.Background()
	channelID := [32]byte{21}
	_, owner, session := threadTestSession(t, 81, channelID)

	_, target, err := session.SendMessageRumor(ctx, channelID, "hi", 1_700_000_000_000)
	if err != nil {
		t.Fatalf("message: %v", err)
	}
	_, reaction, err := session.SendReaction(ctx, channelID, target.ID, owner, "+", "")
	if err != nil {
		t.Fatalf("reaction: %v", err)
	}
	if reaction.Kind != DefaultReactionKind {
		t.Fatalf("kind = %d, want %d", reaction.Kind, DefaultReactionKind)
	}
	if tag := reaction.Tags.Find("e"); tag == nil || tag[1] != target.ID.Hex() {
		t.Fatalf("e tag = %v, want target %s", tag, target.ID.Hex())
	}
	if tag := reaction.Tags.Find("p"); tag == nil || tag[1] != owner.Hex() {
		t.Fatalf("p tag = %v, want author %s", tag, owner.Hex())
	}
	if reaction.Tags.Find("channel") == nil || reaction.Tags.Find("epoch") == nil || reaction.Tags.Find("ms") == nil {
		t.Fatalf("binding tags missing: %v", reaction.Tags)
	}

	results, err := session.Reactions(ctx, channelID, []nostr.ID{target.ID})
	if err != nil {
		t.Fatalf("reactions: %v", err)
	}
	list := results[target.ID]
	if len(list) != 1 {
		t.Fatalf("reactions = %#v, want one", list)
	}
	if list[0].Key != "👍" || list[0].Count != 1 || !list[0].Mine {
		t.Fatalf("reaction tally = %#v", list[0])
	}
	if list[0].MineID != reaction.ID {
		t.Fatalf("MineID = %s, want %s", list[0].MineID.Hex(), reaction.ID.Hex())
	}
}

// TestRetractReaction checks that a kind-5 delete removes the account's reaction
// and emits a removal event.
func TestRetractReaction(t *testing.T) {
	ctx := context.Background()
	channelID := [32]byte{22}
	_, owner, session := threadTestSession(t, 82, channelID)

	sub := session.client.Subscribe()
	defer sub.Close()

	_, target, err := session.SendMessageRumor(ctx, channelID, "hi", 1_700_000_000_000)
	if err != nil {
		t.Fatalf("message: %v", err)
	}
	_, reaction, err := session.SendReaction(ctx, channelID, target.ID, owner, "🎉", "")
	if err != nil {
		t.Fatalf("reaction: %v", err)
	}
	if _, err := session.RetractReaction(ctx, channelID, reaction.ID); err != nil {
		t.Fatalf("retract: %v", err)
	}
	results, err := session.Reactions(ctx, channelID, []nostr.ID{target.ID})
	if err != nil {
		t.Fatalf("reactions: %v", err)
	}
	if list := results[target.ID]; len(list) != 0 {
		t.Fatalf("reactions = %#v, want none", list)
	}

	// The retraction emits a live removal event for the reaction.
	removed := false
	for ev := range sub.Events() {
		reactionEvent, ok := ev.(ReactionEvent)
		if !ok || !reactionEvent.Removed {
			continue
		}
		if reactionEvent.Target == target.ID && reactionEvent.Key == "🎉" && reactionEvent.ID == reaction.ID {
			removed = true
		}
		break
	}
	if !removed {
		t.Fatalf("no live ReactionEvent{Removed} for %s", reaction.ID.Hex())
	}
}

// TestReactionsForThreadReply checks that a NIP-25 reaction to a kind-1111
// thread reply is folded under the reply's rumor id and returned by Reactions,
// matching Armada (which tallies reactions per target regardless of target kind).
func TestReactionsForThreadReply(t *testing.T) {
	ctx := context.Background()
	channelID := [32]byte{25}
	_, owner, session := threadTestSession(t, 85, channelID)

	_, root, err := session.SendMessageRumor(ctx, channelID, "root", wire.Millis(1_700_000_000_000))
	if err != nil {
		t.Fatalf("root: %v", err)
	}
	rootRef := ThreadRef{ID: root.ID, Author: owner, Kind: DefaultChatKind, Tags: root.Tags}
	_, reply, err := session.SendThreadReply(ctx, channelID, rootRef, rootRef, "comment", wire.Millis(1_700_000_001_000))
	if err != nil {
		t.Fatalf("reply: %v", err)
	}
	if _, _, err := session.SendReaction(ctx, channelID, reply.ID, owner, "+", ""); err != nil {
		t.Fatalf("reaction: %v", err)
	}

	results, err := session.Reactions(ctx, channelID, []nostr.ID{reply.ID})
	if err != nil {
		t.Fatalf("reactions: %v", err)
	}
	list := results[reply.ID]
	if len(list) != 1 || list[0].Key != "👍" || list[0].Count != 1 {
		t.Fatalf("reply reactions = %#v, want one 👍", list)
	}
}

// TestSyncChannelInvalidatesReactionIndex checks that a channel catch-up that
// stores new wraps drops the cached reaction-index marker so the next Reactions
// rescans the store. A differential sync stores chat wraps that foldStored
// intentionally skips (older than the live-backfill window), so a marker set
// before the pass would otherwise freeze the tallies.
func TestSyncChannelInvalidatesReactionIndex(t *testing.T) {
	ctx := context.Background()
	channelID := [32]byte{26}
	c, _, session := threadTestSession(t, 86, channelID)

	// Inject one valid chat wrap so the catch-up stores something (Stored > 0).
	ch := session.Channels()[0]
	pool, ok := c.cfg.Pool.(*fakePool)
	if !ok {
		t.Fatalf("pool is %T, want *fakePool", c.cfg.Pool)
	}
	pool.store(chatWrap(t, session.Access(), ch, nostr.SecretKey{9}, "hi", 1_700_000_000_000))

	session.mu.Lock()
	session.reactionBuilt[channelID] = true
	session.threadBuilt[channelID] = true
	session.mu.Unlock()

	if _, err := session.SyncChannel(ctx, channelID); err != nil {
		t.Fatalf("SyncChannel: %v", err)
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.reactionBuilt[channelID] {
		t.Fatalf("reaction index marker not invalidated after SyncChannel")
	}
	if session.threadBuilt[channelID] {
		t.Fatalf("thread index marker not invalidated after SyncChannel")
	}
}

// TestRawEventJSON checks the debug copy action returns the decrypted rumor's
// JSON for a stored message and reports a miss for an unknown id.
func TestRawEventJSON(t *testing.T) {
	ctx := context.Background()
	channelID := [32]byte{24}
	_, _, session := threadTestSession(t, 84, channelID)

	_, target, err := session.SendMessageRumor(ctx, channelID, "hello raw", 1_700_000_000_000)
	if err != nil {
		t.Fatalf("message: %v", err)
	}
	raw, found, err := session.RawEvent(ctx, channelID, target.ID)
	if err != nil || !found {
		t.Fatalf("RawEvent: found=%v err=%v", found, err)
	}
	if !strings.Contains(raw, `"hello raw"`) || !strings.Contains(raw, `"kind":9`) {
		t.Fatalf("raw = %s", raw)
	}
	if _, found, err := session.RawEvent(ctx, channelID, nostr.ID{99}); err != nil || found {
		t.Fatalf("unknown id: found=%v err=%v", found, err)
	}
}

// TestCustomEmojiReaction checks a NIP-30 `:shortcode:` reaction carries its emoji
// tag and that the tally exposes the image URL.
func TestCustomEmojiReaction(t *testing.T) {
	ctx := context.Background()
	channelID := [32]byte{23}
	_, owner, session := threadTestSession(t, 83, channelID)

	_, target, err := session.SendMessageRumor(ctx, channelID, "hi", 1_700_000_000_000)
	if err != nil {
		t.Fatalf("message: %v", err)
	}
	_, reaction, err := session.SendReaction(ctx, channelID, target.ID, owner, ":party:", "https://example.com/party.png")
	if err != nil {
		t.Fatalf("reaction: %v", err)
	}
	tag := reaction.Tags.Find("emoji")
	if tag == nil || len(tag) < 3 || tag[1] != "party" || tag[2] != "https://example.com/party.png" {
		t.Fatalf("emoji tag = %v", tag)
	}
	results, err := session.Reactions(ctx, channelID, []nostr.ID{target.ID})
	if err != nil {
		t.Fatalf("reactions: %v", err)
	}
	list := results[target.ID]
	if len(list) != 1 || list[0].Key != ":party:" || list[0].URL != "https://example.com/party.png" {
		t.Fatalf("reactions = %#v", list)
	}
}
