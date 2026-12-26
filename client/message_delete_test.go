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
	session.deletedMessages = messageDeletes{}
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

// moderatorDeleteSessions opens a plain author member session and a
// moderator member session (holding MANAGE_MESSAGES by a Position-5 role
// the owner granted before the moderator session opened, so it folds the
// grant) alongside the owner session from threadTestSession.
func moderatorDeleteSessions(t *testing.T, seed byte, channelID [32]byte) (c *Client, owner *Session, author *Session, moderator *Session, moderatorKey nostr.PubKey) {
	t.Helper()
	ctx := context.Background()
	c, _, owner = threadTestSession(t, seed, channelID)

	// The grant is published before either member session opens, so both
	// fold it (and the role) on Load: the moderator needs it to publish the
	// delete and the author needs it to honor the moderator's delete.
	role, err := owner.CreateRole(ctx, community.Role{
		Name:        "Mods",
		Position:    5,
		Permissions: community.PermManageMessages,
		ScopeServer: true,
	}, 1_700_000_001_000)
	if err != nil {
		t.Fatalf("create moderator role: %v", err)
	}
	moderatorKey = (nostr.SecretKey{seed + 2}).Public()
	if err := owner.Grant(ctx, moderatorKey, [][32]byte{role.RoleID}, nil, 1_700_000_002_000); err != nil {
		t.Fatalf("grant moderator role: %v", err)
	}

	authorKey := nostr.SecretKey{seed + 1}
	authorPub, err := c.AddAccount(authorKey)
	if err != nil {
		t.Fatalf("add author: %v", err)
	}
	author, err = c.OpenSession(authorPub, memberView(owner.Access()))
	if err != nil {
		t.Fatalf("open author session: %v", err)
	}
	if err := author.Load(ctx); err != nil {
		t.Fatalf("load author session: %v", err)
	}
	if err := author.AddChannel(owner.Channels()[0]); err != nil {
		t.Fatalf("author add channel: %v", err)
	}
	if _, err := c.AddAccount(nostr.SecretKey{seed + 2}); err != nil {
		t.Fatalf("add moderator: %v", err)
	}
	moderator, err = c.OpenSession(moderatorKey, memberView(owner.Access()))
	if err != nil {
		t.Fatalf("open moderator session: %v", err)
	}
	if err := moderator.Load(ctx); err != nil {
		t.Fatalf("load moderator session: %v", err)
	}
	if err := moderator.AddChannel(owner.Channels()[0]); err != nil {
		t.Fatalf("moderator add channel: %v", err)
	}
	return c, owner, author, moderator, moderatorKey
}

// TestModeratorDeleteMessage checks that a MANAGE_MESSAGES holder who
// outranks the author can delete another member's message: the writer
// publishes the delete, history and point lookups stop returning it on
// every session, and the live retraction is a moderation take-back (zero
// Author).
func TestModeratorDeleteMessage(t *testing.T) {
	ctx := context.Background()
	channelID := [32]byte{31}
	_, owner, author, moderator, _ := moderatorDeleteSessions(t, 97, channelID)

	moderator.mu.Lock()
	folded := moderator.canModerateDeleteLocked(channelID, moderator.account, author.account)
	moderator.mu.Unlock()
	if !folded {
		t.Fatal("moderator session did not fold the MANAGE_MESSAGES grant")
	}
	_, target, err := author.SendMessageRumor(ctx, channelID, "spam", wire.Millis(1_700_000_000_000))
	if err != nil {
		t.Fatalf("author send: %v", err)
	}

	sub := owner.client.Subscribe()
	defer sub.Close()
	if _, err := moderator.DeleteMessage(ctx, channelID, target.ID); err != nil {
		t.Fatalf("moderator DeleteMessage: %v", err)
	}

	for name, s := range map[string]*Session{"owner": owner, "author": author, "moderator": moderator} {
		messages, err := s.History(ctx, channelID, 0)
		if err != nil {
			t.Fatalf("%s History: %v", name, err)
		}
		if len(messages) != 0 {
			t.Fatalf("%s History after moderator delete = %#v, want empty", name, messages)
		}
		if _, found, err := s.MessageByID(ctx, channelID, target.ID); err != nil || found {
			t.Fatalf("%s MessageByID after moderator delete: found=%v err=%v", name, found, err)
		}
	}

	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev := <-sub.Events():
			retracted, ok := ev.(MessageRetractedEvent)
			if !ok || retracted.Channel != channelID || retracted.ID != target.ID {
				continue
			}
			if retracted.Author != (nostr.PubKey{}) {
				t.Fatalf("moderator retraction Author = %s, want zero (moderation take-back)", retracted.Author.Hex())
			}
			goto retracted
		case <-deadline:
			t.Fatalf("no MessageRetractedEvent for %s", target.ID.Hex())
		}
	}
retracted:
}

// TestModeratorDeleteRejectsOutrankedAuthor checks that a moderator cannot
// delete a higher-ranked member's (here the owner's) post: the writer
// refuses, and a hand-crafted moderator delete is ignored by receivers.
func TestModeratorDeleteRejectsOutrankedAuthor(t *testing.T) {
	ctx := context.Background()
	channelID := [32]byte{32}
	_, owner, _, moderator, moderatorPub := moderatorDeleteSessions(t, 101, channelID)

	_, target, err := owner.SendMessageRumor(ctx, channelID, "owner post", wire.Millis(1_700_000_000_000))
	if err != nil {
		t.Fatalf("owner send: %v", err)
	}
	if _, err := moderator.DeleteMessage(ctx, channelID, target.ID); !errors.Is(err, ErrMessageAuthor) {
		t.Fatalf("moderator DeleteMessage on owner post = %v, want ErrMessageAuthor", err)
	}

	foreign := nostr.Event{
		Kind:      DefaultDeleteKind,
		PubKey:    moderatorPub,
		CreatedAt: nostr.Timestamp(time.Now().Unix()),
		Content:   "",
		Tags: nostr.Tags{
			{"e", target.ID.Hex()},
			{"k", "9"},
		},
	}
	foreign.ID = foreign.GetID()
	owner.mu.Lock()
	owner.applyChatLocked(channelID, foreign)
	owner.mu.Unlock()

	messages, err := owner.History(ctx, channelID, 0)
	if err != nil {
		t.Fatalf("History: %v", err)
	}
	if len(messages) != 1 || messages[0].ID != target.ID {
		t.Fatalf("History after outranked moderator delete = %#v, want original message", messages)
	}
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
