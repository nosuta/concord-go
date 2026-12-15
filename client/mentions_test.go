package client

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip19"
)

func TestMentionsAccount(t *testing.T) {
	account := nostr.SecretKey{40}.Public()
	npub := nip19.EncodeNpub(account)
	nprofile := nip19.EncodeNprofile(account, []string{"wss://relay.example"})
	other := nip19.EncodeNpub(nostr.SecretKey{41}.Public())

	if !mentionsAccount("hi nostr:"+npub+" there", account) {
		t.Fatal("nostr:npub mention not detected")
	}
	if !mentionsAccount("hi "+npub, account) {
		t.Fatal("bare npub mention not detected")
	}
	// NIP-27 also allows an nprofile NIP-21 code.
	if !mentionsAccount("hi nostr:"+nprofile+" there", account) {
		t.Fatal("nostr:nprofile mention not detected")
	}
	if !mentionsAccount("hi "+nprofile, account) {
		t.Fatal("bare nprofile mention not detected")
	}
	if mentionsAccount("no mention here", account) {
		t.Fatal("false positive")
	}
	if mentionsAccount("hi nostr:"+other, account) {
		t.Fatal("mention of another account matched")
	}
}

func TestTaggedMention(t *testing.T) {
	account := nostr.SecretKey{43}.Public()
	if !taggedMention(nostr.Tags{{"p", account.Hex()}}, account) {
		t.Fatal("p tag mention not detected")
	}
	if taggedMention(nostr.Tags{{"p", nostr.SecretKey{44}.Public().Hex()}}, account) {
		t.Fatal("p tag for another account matched")
	}
	if taggedMention(nostr.Tags{{"e", account.Hex()}}, account) {
		t.Fatal("non-p tag matched")
	}
}

// TestMentionsAcrossSessions covers the cross-community search: a member's
// message mentioning the account is found, the account's own message is not,
// and the read marker round-trips.
func TestMentionsAcrossSessions(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, err := c.AddAccount(nostr.SecretKey{41})
	if err != nil {
		t.Fatalf("add owner: %v", err)
	}
	channelID := [32]byte{9}
	ownerSession, err := c.CreateCommunity(owner, CommunityOptions{Channels: []community.Channel{{ID: channelID}}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	memberKey := nostr.SecretKey{42}
	member, err := c.AddAccount(memberKey)
	if err != nil {
		t.Fatalf("add member: %v", err)
	}
	memberSession, err := c.OpenSession(member, memberView(ownerSession.Access()))
	if err != nil {
		t.Fatalf("member session: %v", err)
	}
	if err := memberSession.AddChannel(ownerSession.Channels()[0]); err != nil {
		t.Fatalf("add channel: %v", err)
	}

	npub := nip19.EncodeNpub(owner)
	wrap, err := memberSession.SendMessage(ctx, channelID, "hey nostr:"+npub, c.Now())
	if err != nil {
		t.Fatalf("member send: %v", err)
	}
	// The owner ingests the member's message into its own history.
	ch := ownerSession.Channels()[0]
	keys, err := community.ChatKeys(ownerSession.Access(), ch)
	if err != nil {
		t.Fatalf("chat keys: %v", err)
	}
	opened, err := stream.OpenEvent(wrap, keys.ReadView())
	if err != nil {
		t.Fatalf("open wrap: %v", err)
	}
	if err := ownerSession.ApplyOpened(ctx, community.PlaneChat, channelID, opened); err != nil {
		t.Fatalf("apply: %v", err)
	}

	mentions, err := c.Mentions(ctx, owner, 0)
	if err != nil {
		t.Fatalf("Mentions: %v", err)
	}
	if len(mentions) != 1 || mentions[0].Author != member || mentions[0].Channel != channelID {
		t.Fatalf("mentions = %+v", mentions)
	}

	// The account's own message, even mentioning itself, is not a mention.
	if _, err := ownerSession.SendMessage(ctx, channelID, "self "+npub, c.Now()); err != nil {
		t.Fatalf("owner send: %v", err)
	}
	mentions, _ = c.Mentions(ctx, owner, 0)
	if len(mentions) != 1 {
		t.Fatalf("own message counted as a mention: %+v", mentions)
	}

	if err := c.MarkMentionsRead(ctx, owner, mentions[0].At); err != nil {
		t.Fatalf("MarkMentionsRead: %v", err)
	}
	at, err := c.MentionsReadAt(ctx, owner)
	if err != nil || at != wire.Millis(mentions[0].At) {
		t.Fatalf("MentionsReadAt = %v (err %v), want %d", at, err, mentions[0].At)
	}
	// The marker only moves forward.
	if err := c.MarkMentionsRead(ctx, owner, mentions[0].At-1); err != nil {
		t.Fatalf("MarkMentionsRead backward: %v", err)
	}
	at, _ = c.MentionsReadAt(ctx, owner)
	if at != wire.Millis(mentions[0].At) {
		t.Fatalf("marker moved backward: %d", at)
	}
}

// TestMentionsEveryoneAcrossSessions covers @everyone in the Inbox mentions
// scan: the owner's post notifies a member, while a plain member's post does
// not notify anyone. Both top-level messages and threaded replies count.
func TestMentionsEveryoneAcrossSessions(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, err := c.AddAccount(nostr.SecretKey{51})
	if err != nil {
		t.Fatalf("add owner: %v", err)
	}
	channelID := [32]byte{9}
	ownerSession, err := c.CreateCommunity(owner, CommunityOptions{Channels: []community.Channel{{ID: channelID}}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	member, err := c.AddAccount(nostr.SecretKey{52})
	if err != nil {
		t.Fatalf("add member: %v", err)
	}
	memberSession, err := c.OpenSession(member, memberView(ownerSession.Access()))
	if err != nil {
		t.Fatalf("member session: %v", err)
	}
	if err := memberSession.AddChannel(ownerSession.Channels()[0]); err != nil {
		t.Fatalf("add channel: %v", err)
	}
	ingest := func(session *Session, wrap nostr.Event) {
		t.Helper()
		ch := session.Channels()[0]
		keys, err := community.ChatKeys(session.Access(), ch)
		if err != nil {
			t.Fatalf("chat keys: %v", err)
		}
		opened, err := stream.OpenEvent(wrap, keys.ReadView())
		if err != nil {
			t.Fatalf("open wrap: %v", err)
		}
		if err := session.ApplyOpened(ctx, community.PlaneChat, channelID, opened); err != nil {
			t.Fatalf("apply: %v", err)
		}
	}

	// The owner holds MENTION_EVERYONE, so their @everyone post reaches the
	// member's Inbox.
	wrap, err := ownerSession.SendMessage(ctx, channelID, "hi @everyone", c.Now())
	if err != nil {
		t.Fatalf("owner send: %v", err)
	}
	ingest(memberSession, wrap)
	mentions, err := c.Mentions(ctx, member, 0)
	if err != nil {
		t.Fatalf("Mentions: %v", err)
	}
	if len(mentions) != 1 || mentions[0].Author != owner {
		t.Fatalf("member mentions = %+v, want owner's @everyone", mentions)
	}

	// A plain member has no MENTION_EVERYONE bit, so their @everyone post is
	// not a mention.
	wrap, err = memberSession.SendMessage(ctx, channelID, "member @everyone", c.Now())
	if err != nil {
		t.Fatalf("member send: %v", err)
	}
	ingest(ownerSession, wrap)
	mentions, err = c.Mentions(ctx, owner, 0)
	if err != nil {
		t.Fatalf("owner Mentions: %v", err)
	}
	if len(mentions) != 0 {
		t.Fatalf("unauthorized @everyone counted: %+v", mentions)
	}

	// A threaded reply from the owner reaches the member's Inbox too.
	_, rootRumor, err := ownerSession.SendMessageRumor(ctx, channelID, "thread root", c.Now())
	if err != nil {
		t.Fatalf("root send: %v", err)
	}
	rootRef := ThreadRef{ID: rootRumor.ID, Author: owner, Kind: ownerSession.ChatKind()}
	replyWrap, _, err := ownerSession.SendThreadReply(ctx, channelID, rootRef, rootRef, "reply @everyone", c.Now())
	if err != nil {
		t.Fatalf("owner reply: %v", err)
	}
	ingest(memberSession, replyWrap)
	mentions, err = c.Mentions(ctx, member, 0)
	if err != nil {
		t.Fatalf("member Mentions after reply: %v", err)
	}
	if len(mentions) != 2 {
		t.Fatalf("member mentions = %+v, want top-level and reply", mentions)
	}
}
