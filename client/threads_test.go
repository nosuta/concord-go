package client

import (
	"context"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip19"
)

// threadTestSession opens a fresh owner session with one channel and returns
// the client, account, channel and session.
func threadTestSession(t *testing.T, seed byte, channelID [32]byte) (*Client, nostr.PubKey, *Session) {
	t.Helper()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, err := c.AddAccount(nostr.SecretKey{seed})
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	session, err := c.CreateCommunity(owner, CommunityOptions{Channels: []community.Channel{{ID: channelID}}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	return c, owner, session
}

// TestSendThreadReplyTags checks the NIP-22 tag shape of a direct reply to a
// kind-9 root against Armada's buildV2CommentTags (uppercase root, lowercase
// parent, rumor ids, empty relay hint).
func TestSendThreadReplyTags(t *testing.T) {
	ctx := context.Background()
	channelID := [32]byte{1}
	_, owner, session := threadTestSession(t, 61, channelID)

	_, root, err := session.SendMessageRumor(ctx, channelID, "root", wire.Millis(1_700_000_000_000))
	if err != nil {
		t.Fatalf("root: %v", err)
	}
	rootRef := ThreadRef{ID: root.ID, Author: owner, Kind: DefaultChatKind, Tags: root.Tags}
	_, reply, err := session.SendThreadReply(ctx, channelID, rootRef, rootRef, "hi", wire.Millis(1_700_000_001_000))
	if err != nil {
		t.Fatalf("reply: %v", err)
	}
	if reply.Kind != DefaultThreadKind {
		t.Fatalf("kind = %d, want %d", reply.Kind, DefaultThreadKind)
	}
	want := map[string]string{
		"K": "9",
		"E": root.ID.Hex(),
		"P": owner.Hex(),
		"k": "9",
		"e": root.ID.Hex(),
		"p": owner.Hex(),
	}
	for name, value := range want {
		tag := reply.Tags.Find(name)
		if tag == nil || tag[1] != value {
			t.Fatalf("tag %s = %v, want %q", name, tag, value)
		}
	}
	if tag := reply.Tags.Find("E"); tag == nil || len(tag) < 4 || tag[3] != owner.Hex() {
		t.Fatalf("E tag missing author: %v", tag)
	}
	// The binding tags must still be present (CORD-03 §3).
	if reply.Tags.Find("channel") == nil || reply.Tags.Find("epoch") == nil || reply.Tags.Find("ms") == nil {
		t.Fatalf("binding tags missing: %v", reply.Tags)
	}
}

// TestSendThreadReplyWithMedia checks a threaded reply carries the same NIP-92
// `imeta` attachment a chat message does, and that the local view parses it.
func TestSendThreadReplyWithMedia(t *testing.T) {
	ctx := context.Background()
	channelID := [32]byte{6}
	_, owner, session := threadTestSession(t, 66, channelID)

	_, root, err := session.SendMessageRumor(ctx, channelID, "root", wire.Millis(1_700_000_000_000))
	if err != nil {
		t.Fatalf("root: %v", err)
	}
	rootRef := ThreadRef{ID: root.ID, Author: owner, Kind: DefaultChatKind, Tags: root.Tags}
	media := []MediaAttachment{{
		URL:  "https://blossom.example/a.png",
		Mime: "image/png",
		Name: "a.png",
		Size: 12,
	}}
	_, reply, err := session.SendThreadReplyWithOptions(ctx, channelID, rootRef, rootRef, "", wire.Millis(1_700_000_001_000), ThreadReplyOptions{Media: media})
	if err != nil {
		t.Fatalf("reply: %v", err)
	}
	tag := reply.Tags.Find("imeta")
	if tag == nil {
		t.Fatalf("imeta tag missing: %v", reply.Tags)
	}
	view := session.ThreadReplyFromRumor(channelID, reply)
	if len(view.Media) != 1 || view.Media[0].URL != media[0].URL || view.Media[0].Mime != "image/png" {
		t.Fatalf("parsed media = %+v, want %+v", view.Media, media)
	}
}

// TestThreadReplyInheritsRoot covers a reply to a reply: the uppercase root
// pointer is inherited verbatim from the parent comment while the lowercase
// parent pointer names the immediate reply.
func TestThreadReplyInheritsRoot(t *testing.T) {
	ctx := context.Background()
	channelID := [32]byte{2}
	_, owner, session := threadTestSession(t, 62, channelID)

	_, root, err := session.SendMessageRumor(ctx, channelID, "root", wire.Millis(1_700_000_000_000))
	if err != nil {
		t.Fatalf("root: %v", err)
	}
	rootRef := ThreadRef{ID: root.ID, Author: owner, Kind: DefaultChatKind, Tags: root.Tags}
	_, first, err := session.SendThreadReply(ctx, channelID, rootRef, rootRef, "first", wire.Millis(1_700_000_001_000))
	if err != nil {
		t.Fatalf("first reply: %v", err)
	}
	firstRef := ThreadRef{ID: first.ID, Author: owner, Kind: DefaultThreadKind, Tags: first.Tags}
	_, nested, err := session.SendThreadReply(ctx, channelID, rootRef, firstRef, "nested", wire.Millis(1_700_000_002_000))
	if err != nil {
		t.Fatalf("nested reply: %v", err)
	}
	if got := nested.Tags.Find("E"); got == nil || got[1] != root.ID.Hex() {
		t.Fatalf("nested root E = %v, want %s", got, root.ID.Hex())
	}
	if got := nested.Tags.Find("e"); got == nil || got[1] != first.ID.Hex() {
		t.Fatalf("nested parent e = %v, want %s", got, first.ID.Hex())
	}
	if got := nested.Tags.Find("k"); got == nil || got[1] != "1111" {
		t.Fatalf("nested parent kind k = %v, want 1111", got)
	}
}

// TestThreadRepliesRoundTrip sends a root and several replies and reads them
// back, checking order, root filtering, and reply fields.
func TestThreadRepliesRoundTrip(t *testing.T) {
	ctx := context.Background()
	channelID := [32]byte{3}
	_, owner, session := threadTestSession(t, 63, channelID)

	_, root, err := session.SendMessageRumor(ctx, channelID, "root", wire.Millis(1_700_000_000_000))
	if err != nil {
		t.Fatalf("root: %v", err)
	}
	rootRef := ThreadRef{ID: root.ID, Author: owner, Kind: DefaultChatKind, Tags: root.Tags}
	// Another root and its reply must not leak into this thread.
	_, otherRoot, _ := session.SendMessageRumor(ctx, channelID, "other", wire.Millis(1_700_000_000_500))
	otherRef := ThreadRef{ID: otherRoot.ID, Author: owner, Kind: DefaultChatKind, Tags: otherRoot.Tags}
	if _, _, err := session.SendThreadReply(ctx, channelID, otherRef, otherRef, "other reply", wire.Millis(1_700_000_000_900)); err != nil {
		t.Fatalf("other reply: %v", err)
	}

	for i, text := range []string{"one", "two", "three"} {
		at := wire.Millis(1_700_000_001_000 + int64(i))
		if _, _, err := session.SendThreadReply(ctx, channelID, rootRef, rootRef, text, at); err != nil {
			t.Fatalf("reply %q: %v", text, err)
		}
	}

	replies, more, err := session.ThreadReplies(ctx, channelID, root.ID, 0)
	if err != nil {
		t.Fatalf("ThreadReplies: %v", err)
	}
	if more || len(replies) != 3 {
		t.Fatalf("replies = %d (more %v), want 3", len(replies), more)
	}
	for i, want := range []string{"one", "two", "three"} {
		if replies[i].Content != want {
			t.Fatalf("reply %d = %q, want %q", i, replies[i].Content, want)
		}
		if replies[i].Root != root.ID || replies[i].Author != owner {
			t.Fatalf("reply %d wrong root/author: %#v", i, replies[i])
		}
	}

	// limit trims to the newest page and reports more.
	page, more, err := session.ThreadReplies(ctx, channelID, root.ID, 2)
	if err != nil {
		t.Fatalf("limited: %v", err)
	}
	if !more || len(page) != 2 || page[0].Content != "two" || page[1].Content != "three" {
		t.Fatalf("page = %+v (more %v), want two/three", page, more)
	}

	// Summaries count replies per root.
	summaries, err := session.ThreadSummaries(ctx, channelID, []nostr.ID{root.ID})
	if err != nil {
		t.Fatalf("ThreadSummaries: %v", err)
	}
	summary, ok := summaries[root.ID]
	if !ok || summary.Count != 3 || summary.LastAuthor != owner {
		t.Fatalf("summary = %+v (ok %v), want count 3", summary, ok)
	}
	if summary.LastAt != wire.Millis(1_700_000_001_002) {
		t.Fatalf("summary lastAt = %d", summary.LastAt)
	}
	if _, ok := (mustSummaries(t, session, channelID, nil))[otherRoot.ID]; !ok {
		t.Fatalf("all-roots summary missing other root")
	}
}

func mustSummaries(t *testing.T, session *Session, channelID [32]byte, roots []nostr.ID) map[nostr.ID]ThreadSummary {
	t.Helper()
	out, err := session.ThreadSummaries(context.Background(), channelID, roots)
	if err != nil {
		t.Fatalf("ThreadSummaries: %v", err)
	}
	return out
}

// TestThreadReplyEventNotMessage checks the bus split: a threaded reply emits
// ThreadReplyEvent and no MessageEvent.
func TestThreadReplyEventNotMessage(t *testing.T) {
	ctx := context.Background()
	channelID := [32]byte{4}
	c, owner, session := threadTestSession(t, 64, channelID)

	sub := c.Subscribe()
	defer sub.Close()

	now := c.Now()
	_, root, _ := session.SendMessageRumor(ctx, channelID, "root", now)
	rootRef := ThreadRef{ID: root.ID, Author: owner, Kind: DefaultChatKind, Tags: root.Tags}
	if _, _, err := session.SendThreadReply(ctx, channelID, rootRef, rootRef, "hi", now+1000); err != nil {
		t.Fatalf("reply: %v", err)
	}

	deadline := time.After(3 * time.Second)
	sawReply := false
	for {
		select {
		case ev := <-sub.Events():
			switch e := ev.(type) {
			case ThreadReplyEvent:
				if e.Reply.Content == "hi" && e.Reply.Root == root.ID {
					sawReply = true
				}
			case MessageEvent:
				if e.Content == "hi" {
					t.Fatalf("thread reply emitted a MessageEvent")
				}
			}
		case <-deadline:
			if !sawReply {
				t.Fatalf("no ThreadReplyEvent received")
			}
			return
		}
	}
}

// TestThreadReplyCountsAsUnread checks that a reply advances the channel's
// LatestMessageAt and that the aggregate feeds ThreadSummaries.
func TestThreadReplyCountsAsUnread(t *testing.T) {
	ctx := context.Background()
	channelID := [32]byte{5}
	_, owner, session := threadTestSession(t, 65, channelID)

	_, root, _ := session.SendMessageRumor(ctx, channelID, "root", wire.Millis(1_700_000_000_000))
	base, found, err := session.LatestMessageAt(ctx, channelID)
	if err != nil || !found || base != wire.Millis(1_700_000_000_000) {
		t.Fatalf("base latest = %d (found %v, err %v)", base, found, err)
	}

	rootRef := ThreadRef{ID: root.ID, Author: owner, Kind: DefaultChatKind, Tags: root.Tags}
	if _, _, err := session.SendThreadReply(ctx, channelID, rootRef, rootRef, "reply", wire.Millis(1_700_000_003_000)); err != nil {
		t.Fatalf("reply: %v", err)
	}
	// Drop the warm cache so the next call takes the store-scan path, which
	// must count the reply kind.
	session.mu.Lock()
	delete(session.latest, channelID)
	session.mu.Unlock()
	latest, found, err := session.LatestMessageAt(ctx, channelID)
	if err != nil || !found || latest != wire.Millis(1_700_000_003_000) {
		t.Fatalf("latest after reply = %d (found %v, err %v), want 1700000003000", latest, found, err)
	}
}

// TestMentionsIncludeThreadReply checks that a mention inside a threaded reply
// reaches Mentions.
func TestMentionsIncludeThreadReply(t *testing.T) {
	ctx := context.Background()
	channelID := [32]byte{6}
	c, owner, session := threadTestSession(t, 66, channelID)

	memberKey := nostr.SecretKey{67}
	member, err := c.AddAccount(memberKey)
	if err != nil {
		t.Fatalf("add member: %v", err)
	}
	memberSession, err := c.OpenSession(member, memberView(session.Access()))
	if err != nil {
		t.Fatalf("member session: %v", err)
	}
	if err := memberSession.AddChannel(session.Channels()[0]); err != nil {
		t.Fatalf("add channel: %v", err)
	}

	_, root, _ := session.SendMessageRumor(ctx, channelID, "root", wire.Millis(1_700_000_000_000))
	rootRef := ThreadRef{ID: root.ID, Author: owner, Kind: DefaultChatKind, Tags: root.Tags}
	npub := nip19.EncodeNpub(owner)
	wrap, reply, err := memberSession.SendThreadReply(ctx, channelID, rootRef, rootRef, "hey nostr:"+npub, wire.Millis(1_700_000_002_000))
	if err != nil {
		t.Fatalf("member reply: %v", err)
	}
	_ = reply

	// The owner ingests the member's reply like a relay would.
	ch := session.Channels()[0]
	keys, err := community.ChatKeys(session.Access(), ch)
	if err != nil {
		t.Fatalf("chat keys: %v", err)
	}
	opened, err := stream.OpenEvent(wrap, keys.ReadView())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := session.ApplyOpened(ctx, community.PlaneChat, channelID, opened); err != nil {
		t.Fatalf("apply: %v", err)
	}

	mentions, err := c.Mentions(ctx, owner, 0)
	if err != nil {
		t.Fatalf("Mentions: %v", err)
	}
	if len(mentions) != 1 || mentions[0].Author != member {
		t.Fatalf("mentions = %+v, want one from member", mentions)
	}
}
