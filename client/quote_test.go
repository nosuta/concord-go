package client

import (
	"context"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// TestSendMessageQuoteTag checks the NIP-C7 shape of an inline quote: an
// ordinary kind-9 message carrying ["q", <rumor id>, "", <author>] alongside
// the CORD-03 binding tags, and never a NIP-22 thread pointer.
func TestSendMessageQuoteTag(t *testing.T) {
	ctx := context.Background()
	channelID := [32]byte{7}
	_, owner, session := threadTestSession(t, 71, channelID)

	_, original, err := session.SendMessageRumor(ctx, channelID, "original", wire.Millis(1_700_000_000_000))
	if err != nil {
		t.Fatalf("original: %v", err)
	}
	_, quoted, err := session.SendMessageQuote(ctx, channelID, "quoting", wire.Millis(1_700_000_001_000), QuoteRef{ID: original.ID, Author: owner})
	if err != nil {
		t.Fatalf("quote: %v", err)
	}
	if quoted.Kind != DefaultChatKind {
		t.Fatalf("kind = %d, want %d", quoted.Kind, DefaultChatKind)
	}
	tag := quoted.Tags.Find("q")
	if tag == nil || len(tag) < 4 {
		t.Fatalf("q tag = %v", tag)
	}
	if tag[1] != original.ID.Hex() || tag[2] != "" || tag[3] != owner.Hex() {
		t.Fatalf("q tag = %v, want [q %s \"\" %s]", tag, original.ID.Hex(), owner.Hex())
	}
	// A quote is a top-level message: no NIP-22 root/parent pointer.
	if quoted.Tags.Find("E") != nil || quoted.Tags.Find("e") != nil {
		t.Fatalf("quote carries thread tags: %v", quoted.Tags)
	}
	// The binding tags must still be present (CORD-03 §3).
	if quoted.Tags.Find("channel") == nil || quoted.Tags.Find("epoch") == nil || quoted.Tags.Find("ms") == nil {
		t.Fatalf("binding tags missing: %v", quoted.Tags)
	}
}

// TestHistoryQuoteRoundTrip sends a quoted message and reads it back from
// history with the quote target resolved.
func TestHistoryQuoteRoundTrip(t *testing.T) {
	ctx := context.Background()
	channelID := [32]byte{8}
	_, owner, session := threadTestSession(t, 72, channelID)

	_, original, err := session.SendMessageRumor(ctx, channelID, "original", wire.Millis(1_700_000_000_000))
	if err != nil {
		t.Fatalf("original: %v", err)
	}
	_, quoted, err := session.SendMessageQuote(ctx, channelID, "quoting", wire.Millis(1_700_000_001_000), QuoteRef{ID: original.ID, Author: owner})
	if err != nil {
		t.Fatalf("quote: %v", err)
	}
	messages, err := session.History(ctx, channelID, 0)
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	var found *HistoryMessage
	for i := range messages {
		if messages[i].ID == quoted.ID {
			found = &messages[i]
		}
	}
	if found == nil {
		t.Fatalf("quoted message not in history: %#v", messages)
	}
	if found.QuoteID != original.ID {
		t.Fatalf("QuoteID = %s, want %s", found.QuoteID.Hex(), original.ID.Hex())
	}
	if found.QuoteAuthor != owner {
		t.Fatalf("QuoteAuthor = %s, want %s", found.QuoteAuthor.Hex(), owner.Hex())
	}
}

// TestMessageEventCarriesQuote checks the live event a quoted message emits on
// the bus, so a frontend can render the quote block without re-reading history.
func TestMessageEventCarriesQuote(t *testing.T) {
	ctx := context.Background()
	channelID := [32]byte{9}
	c, owner, session := threadTestSession(t, 73, channelID)
	sub := c.Subscribe()
	defer sub.Close()

	base := wire.Millis(time.Now().UnixMilli())
	_, original, err := session.SendMessageRumor(ctx, channelID, "original", base)
	if err != nil {
		t.Fatalf("original: %v", err)
	}
	if _, _, err := session.SendMessageQuote(ctx, channelID, "quoting", base+1000, QuoteRef{ID: original.ID, Author: owner}); err != nil {
		t.Fatalf("quote: %v", err)
	}
	// Drain the plain message first, then assert on the quoted one.
	_ = receiveMessage(t, sub.Events())
	event := receiveMessage(t, sub.Events())
	if event.QuoteID != original.ID {
		t.Fatalf("event.QuoteID = %s, want %s", event.QuoteID.Hex(), original.ID.Hex())
	}
	if event.QuoteAuthor != owner {
		t.Fatalf("event.QuoteAuthor = %s, want %s", event.QuoteAuthor.Hex(), owner.Hex())
	}
	if event.Content != "quoting" {
		t.Fatalf("event.Content = %q", event.Content)
	}
}

// TestMessageByID resolves a quote target by its rumor id and reports a miss
// for an unknown id.
func TestMessageByID(t *testing.T) {
	ctx := context.Background()
	channelID := [32]byte{10}
	_, _, session := threadTestSession(t, 74, channelID)

	_, original, err := session.SendMessageRumor(ctx, channelID, "original", wire.Millis(1_700_000_000_000))
	if err != nil {
		t.Fatalf("original: %v", err)
	}
	found, ok, err := session.MessageByID(ctx, channelID, original.ID)
	if err != nil {
		t.Fatalf("MessageByID: %v", err)
	}
	if !ok || found.Content != "original" {
		t.Fatalf("found = %#v, ok = %v", found, ok)
	}
	if _, ok, err := session.MessageByID(ctx, channelID, nostr.ID{0xaa}); err != nil || ok {
		t.Fatalf("unknown id: ok = %v, err = %v", ok, err)
	}
}

// TestThreadReplyCarriesQuote checks a kind-1111 reply's NIP-C7 q tag is
// surfaced on the local thread-reply view (thread replies can quote too).
func TestThreadReplyCarriesQuote(t *testing.T) {
	channelID := [32]byte{11}
	_, owner, session := threadTestSession(t, 75, channelID)
	quoted := nostr.ID{0x42}
	rumor := nostr.Event{
		ID:      nostr.ID{0x99},
		PubKey:  owner,
		Kind:    DefaultThreadKind,
		Content: "comment",
		Tags: nostr.Tags{
			{"E", "root", "", owner.Hex()},
			{"e", "parent", "", owner.Hex()},
			{"q", quoted.Hex(), "", owner.Hex()},
		},
	}
	reply := session.threadReplyFromRumor(channelID, rumor)
	if reply.QuoteID != quoted {
		t.Fatalf("QuoteID = %s, want %s", reply.QuoteID.Hex(), quoted.Hex())
	}
	if reply.QuoteAuthor != owner {
		t.Fatalf("QuoteAuthor = %s, want %s", reply.QuoteAuthor.Hex(), owner.Hex())
	}
}

// TestSendThreadReplyQuoteTag sends a quoted kind-1111 reply and checks it keeps
// the NIP-22 root/parent pointer while adding the NIP-C7 q tag, and that the
// returned reply view surfaces the quote target.
func TestSendThreadReplyQuoteTag(t *testing.T) {
	ctx := context.Background()
	channelID := [32]byte{12}
	_, owner, session := threadTestSession(t, 76, channelID)

	_, root, err := session.SendMessageRumor(ctx, channelID, "root", wire.Millis(1_700_000_000_000))
	if err != nil {
		t.Fatalf("root: %v", err)
	}
	_, sibling, err := session.SendMessageRumor(ctx, channelID, "sibling", wire.Millis(1_700_000_000_500))
	if err != nil {
		t.Fatalf("sibling: %v", err)
	}
	rootRef := ThreadRef{ID: root.ID, Author: owner, Kind: DefaultChatKind, Tags: root.Tags}
	_, reply, err := session.SendThreadReplyQuote(ctx, channelID, rootRef, rootRef, "quoting a sibling", wire.Millis(1_700_000_001_000), QuoteRef{ID: sibling.ID, Author: owner})
	if err != nil {
		t.Fatalf("reply: %v", err)
	}
	if reply.Kind != DefaultThreadKind {
		t.Fatalf("kind = %d, want %d", reply.Kind, DefaultThreadKind)
	}
	// The NIP-22 thread pointer is still present.
	if reply.Tags.Find("E") == nil || reply.Tags.Find("e") == nil {
		t.Fatalf("thread tags missing: %v", reply.Tags)
	}
	tag := reply.Tags.Find("q")
	if tag == nil || len(tag) < 4 {
		t.Fatalf("q tag = %v", tag)
	}
	if tag[1] != sibling.ID.Hex() || tag[2] != "" || tag[3] != owner.Hex() {
		t.Fatalf("q tag = %v, want [q %s \"\" %s]", tag, sibling.ID.Hex(), owner.Hex())
	}
	view := session.ThreadReplyFromRumor(channelID, reply)
	if view.QuoteID != sibling.ID || view.QuoteAuthor != owner {
		t.Fatalf("view quote = %s/%s", view.QuoteID.Hex(), view.QuoteAuthor.Hex())
	}
}
