package client

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// TestDeleteMessage checks that an author can delete their own message with a
// NIP-09 kind-5 delete on the Chat Plane, that history and point lookups stop
// returning it, and that a live MessageRetractedEvent names the target.
func TestDeleteMessage(t *testing.T) {
	ctx := context.Background()
	channelID := [32]byte{27}
	c, owner, session := threadTestSession(t, 87, channelID)
	sub := c.Subscribe()
	defer sub.Close()

	_, target, err := session.SendMessageRumor(ctx, channelID, "delete me", wire.Millis(1_700_000_000_000))
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	wrap, err := session.DeleteMessage(ctx, channelID, target.ID)
	if err != nil {
		t.Fatalf("DeleteMessage: %v", err)
	}

	ch := session.Channels()[0]
	keys, err := community.ChatKeys(session.Access(), ch)
	if err != nil {
		t.Fatalf("chat keys: %v", err)
	}
	opened, err := stream.OpenEvent(wrap, keys.ReadView())
	if err != nil {
		t.Fatalf("open delete wrap: %v", err)
	}
	rumor := opened.Rumor
	if rumor.Kind != DefaultDeleteKind {
		t.Fatalf("kind = %d, want %d", rumor.Kind, DefaultDeleteKind)
	}
	if rumor.PubKey != owner {
		t.Fatalf("delete author = %s, want %s", rumor.PubKey.Hex(), owner.Hex())
	}
	if tag := rumor.Tags.Find("e"); tag == nil || len(tag) < 2 || tag[1] != target.ID.Hex() {
		t.Fatalf("e tag = %v, want %s", tag, target.ID.Hex())
	}
	if tag := rumor.Tags.Find("k"); tag == nil || len(tag) < 2 || tag[1] != "9" {
		t.Fatalf("k tag = %v, want 9", tag)
	}

	messages, err := session.History(ctx, channelID, 0)
	if err != nil {
		t.Fatalf("History: %v", err)
	}
	if len(messages) != 0 {
		t.Fatalf("History after delete = %#v, want empty", messages)
	}
	page, _, err := session.HistoryBefore(ctx, channelID, HistoryCursor{}, 10)
	if err != nil {
		t.Fatalf("HistoryBefore: %v", err)
	}
	if len(page) != 0 {
		t.Fatalf("HistoryBefore after delete = %#v, want empty", page)
	}
	if _, found, err := session.MessageByID(ctx, channelID, target.ID); err != nil || found {
		t.Fatalf("MessageByID after delete: found=%v err=%v", found, err)
	}
	recent, err := session.RecentMessages(ctx, 10)
	if err != nil {
		t.Fatalf("RecentMessages: %v", err)
	}
	for _, message := range recent {
		if message.ID == target.ID {
			t.Fatalf("RecentMessages still returned deleted message %s", target.ID.Hex())
		}
	}

	removed := false
	for ev := range sub.Events() {
		retracted, ok := ev.(MessageRetractedEvent)
		if !ok || retracted.Channel != channelID {
			continue
		}
		if retracted.ID == target.ID && retracted.Author == owner {
			removed = true
		}
		break
	}
	if !removed {
		t.Fatalf("no MessageRetractedEvent for %s", target.ID.Hex())
	}

	// A fresh session would not have the in-memory delete set (foldStored skips
	// old chat wraps); history and lookups must still hide the target from the
	// stored kind-5 delete.
	session.mu.Lock()
	session.deletedMessages = map[deleteRef]struct{}{}
	session.mu.Unlock()
	messages, err = session.History(ctx, channelID, 0)
	if err != nil {
		t.Fatalf("History after cold delete filter: %v", err)
	}
	if len(messages) != 0 {
		t.Fatalf("History after cold delete filter = %#v, want empty", messages)
	}
	if _, found, err := session.MessageByID(ctx, channelID, target.ID); err != nil || found {
		t.Fatalf("MessageByID after cold delete filter: found=%v err=%v", found, err)
	}

	if _, err := session.DeleteMessage(ctx, channelID, nostr.ID{}); !errors.Is(err, ErrMessageTarget) {
		t.Fatalf("DeleteMessage zero id = %v, want ErrMessageTarget", err)
	}
}

// TestForeignMessageDeleteIgnored checks that a kind-5 delete naming someone
// else's message does not hide that message.
func TestForeignMessageDeleteIgnored(t *testing.T) {
	ctx := context.Background()
	channelID := [32]byte{28}
	_, _, session := threadTestSession(t, 88, channelID)

	_, target, err := session.SendMessageRumor(ctx, channelID, "keep me", wire.Millis(1_700_000_000_000))
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	foreign := nostr.Event{
		Kind:      DefaultDeleteKind,
		PubKey:    nostr.PubKey{0x77},
		CreatedAt: nostr.Timestamp(time.Now().Unix()),
		Content:   "",
		Tags: nostr.Tags{
			{"e", target.ID.Hex()},
			{"k", "9"},
		},
	}
	foreign.ID = foreign.GetID()
	session.mu.Lock()
	session.applyChatLocked(channelID, foreign)
	session.mu.Unlock()

	messages, err := session.History(ctx, channelID, 0)
	if err != nil {
		t.Fatalf("History: %v", err)
	}
	if len(messages) != 1 || messages[0].ID != target.ID {
		t.Fatalf("History after foreign delete = %#v, want original message", messages)
	}
	if _, found, err := session.MessageByID(ctx, channelID, target.ID); err != nil || !found {
		t.Fatalf("MessageByID after foreign delete: found=%v err=%v", found, err)
	}
}

// TestDeleteMessageRejectsOtherAuthor checks the client refuses to publish a
// delete for a message that belongs to another account.
func TestDeleteMessageRejectsOtherAuthor(t *testing.T) {
	ctx := context.Background()
	channelID := [32]byte{29}
	c, owner, session := threadTestSession(t, 89, channelID)

	_, target, err := session.SendMessageRumor(ctx, channelID, "mine", wire.Millis(1_700_000_000_000))
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	otherKey := nostr.SecretKey{90}
	other, err := c.AddAccount(otherKey)
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	otherSession, err := c.OpenSession(other, memberView(session.Access()))
	if err != nil {
		t.Fatalf("other session: %v", err)
	}
	if err := otherSession.AddChannel(session.Channels()[0]); err != nil {
		t.Fatalf("add channel: %v", err)
	}
	if _, err := otherSession.DeleteMessage(ctx, channelID, target.ID); !errors.Is(err, ErrMessageAuthor) {
		t.Fatalf("foreign DeleteMessage = %v, want ErrMessageAuthor", err)
	}
	if _, found, err := session.MessageByID(ctx, channelID, target.ID); err != nil || !found {
		t.Fatalf("MessageByID after rejected delete: found=%v err=%v", found, err)
	}
	_ = owner
}

// TestDeleteThreadReply checks that the same NIP-09 delete works for a
// kind-1111 threaded reply and updates both the reply list and thread counts.
func TestDeleteThreadReply(t *testing.T) {
	ctx := context.Background()
	channelID := [32]byte{30}
	_, owner, session := threadTestSession(t, 91, channelID)

	_, root, err := session.SendMessageRumor(ctx, channelID, "root", wire.Millis(1_700_000_000_000))
	if err != nil {
		t.Fatalf("root: %v", err)
	}
	rootRef := ThreadRef{ID: root.ID, Author: owner, Kind: DefaultChatKind, Tags: root.Tags}
	_, reply, err := session.SendThreadReply(ctx, channelID, rootRef, rootRef, "reply", wire.Millis(1_700_000_001_000))
	if err != nil {
		t.Fatalf("reply: %v", err)
	}
	if _, err := session.DeleteMessage(ctx, channelID, reply.ID); err != nil {
		t.Fatalf("DeleteMessage reply: %v", err)
	}
	replies, _, err := session.ThreadReplies(ctx, channelID, root.ID, 10)
	if err != nil {
		t.Fatalf("ThreadReplies: %v", err)
	}
	if len(replies) != 0 {
		t.Fatalf("replies after delete = %#v, want empty", replies)
	}
	summaries, err := session.ThreadSummaries(ctx, channelID, []nostr.ID{root.ID})
	if err != nil {
		t.Fatalf("ThreadSummaries: %v", err)
	}
	if summary, ok := summaries[root.ID]; ok && summary.Count != 0 {
		t.Fatalf("thread summary after delete = %+v, want zero", summary)
	}
}
