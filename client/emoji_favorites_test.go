package client

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip19"
	"github.com/nosuta/nostr/nip44"
)

// emojiListEvent builds and signs a NIP-51 event with the given kind and tags.
func emojiListEvent(t *testing.T, sk nostr.SecretKey, kind nostr.Kind, tags nostr.Tags, content string, createdAt nostr.Timestamp) nostr.Event {
	t.Helper()
	ev := nostr.Event{Kind: kind, CreatedAt: createdAt, Tags: tags, Content: content}
	if err := ev.Sign(sk); err != nil {
		t.Fatalf("sign emoji list: %v", err)
	}
	return ev
}

// TestEmojiFavoritesResolvesListAndSets checks that kind-10030 list-level
// definitions and the kind-30030 sets its `a` tags reference are flattened in
// list order, deduplicated by shortcode, and carry each set's title.
func TestEmojiFavoritesResolvesListAndSets(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	c, err := New(Config{Pool: pool, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	accountKey := nostr.SecretKey{71}
	account, err := c.AddAccount(accountKey)
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	packAuthor := nostr.SecretKey{72}

	coordinate := "30030:" + packAuthor.Public().Hex() + ":cats"
	pool.store(
		emojiListEvent(t, accountKey, KindEmojiList, nostr.Tags{
			{"emoji", "listonly", "https://example.com/list.png"},
			{"a", coordinate, "wss://pack.example"},
			{"a", coordinate},
			{"a", "not-an-address"},
			{"a", "30030:not-a-key:cats"},
		}, "", 100),
		emojiListEvent(t, packAuthor, KindEmojiSet, nostr.Tags{
			{"d", "cats"},
			{"title", "Old cats"},
			{"emoji", "old", "https://example.com/old.png"},
		}, "", 50),
		emojiListEvent(t, packAuthor, KindEmojiSet, nostr.Tags{
			{"d", "cats"},
			{"title", "Cats"},
			{"emoji", "cat", "https://example.com/cat.png"},
			{"emoji", "listonly", "https://example.com/ignored.png"},
		}, "", 100),
	)

	favorites, err := c.EmojiFavorites(ctx, account)
	if err != nil {
		t.Fatalf("emoji favorites: %v", err)
	}
	if len(favorites.Sets) != 1 {
		t.Fatalf("sets = %#v, want one", favorites.Sets)
	}
	set := favorites.Sets[0]
	if set.Title != "Cats" || set.Identifier != "cats" || set.Author != packAuthor.Public() {
		t.Fatalf("set = %#v", set)
	}
	if len(set.Emojis) != 2 {
		t.Fatalf("set emojis = %#v", set.Emojis)
	}
	want := []CustomEmoji{
		{Shortcode: "listonly", URL: "https://example.com/list.png"},
		{Shortcode: "cat", URL: "https://example.com/cat.png"},
	}
	if len(favorites.Emojis) != len(want) {
		t.Fatalf("favorites = %#v, want %#v", favorites.Emojis, want)
	}
	for i := range want {
		if favorites.Emojis[i] != want[i] {
			t.Fatalf("favorites[%d] = %#v, want %#v", i, favorites.Emojis[i], want[i])
		}
	}
}

// TestEmojiFavoritesDecryptsPrivateList checks the NIP-51 private item form: a
// list whose content is a NIP-44-self-encrypted tag array.
func TestEmojiFavoritesDecryptsPrivateList(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	c, err := New(Config{Pool: pool, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	sk := nostr.SecretKey{73}
	account, err := c.AddAccount(sk)
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	private, err := json.Marshal(nostr.Tags{
		{"emoji", "secret", "https://example.com/secret.png"},
	})
	if err != nil {
		t.Fatalf("marshal private tags: %v", err)
	}
	conv, err := nip44.GenerateConversationKey(account, sk)
	if err != nil {
		t.Fatalf("conversation key: %v", err)
	}
	content, err := nip44.Encrypt(string(private), conv)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	pool.store(emojiListEvent(t, sk, KindEmojiList, nil, content, 100))

	favorites, err := c.EmojiFavorites(ctx, account)
	if err != nil {
		t.Fatalf("emoji favorites: %v", err)
	}
	if len(favorites.Emojis) != 1 || favorites.Emojis[0].Shortcode != "secret" {
		t.Fatalf("favorites = %#v", favorites.Emojis)
	}
}

// TestSendMessageCarriesEmojiTags checks that only definitions whose
// `:shortcode:` appears in the content are attached, once each.
func TestSendMessageCarriesEmojiTags(t *testing.T) {
	ctx := context.Background()
	channelID := [32]byte{31}
	_, _, session := threadTestSession(t, 74, channelID)

	_, rumor, err := session.SendMessageWithOptions(ctx, channelID, "hi :party: :missing:", 1_700_000_000_000, SendMessageOptions{
		Emojis: []CustomEmoji{
			{Shortcode: "party", URL: "https://example.com/party.png"},
			{Shortcode: "party", URL: "https://example.com/duplicate.png"},
			{Shortcode: "unused", URL: "https://example.com/unused.png"},
			{Shortcode: "bad url", URL: "https://example.com/bad.png"},
			{Shortcode: "ftp", URL: "ftp://example.com/ftp.png"},
		},
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	tags := rumor.Tags.FindAll("emoji")
	var got []nostr.Tag
	for tag := range tags {
		got = append(got, tag)
	}
	if len(got) != 1 {
		t.Fatalf("emoji tags = %#v, want one", got)
	}
	if got[0][1] != "party" || got[0][2] != "https://example.com/party.png" {
		t.Fatalf("emoji tag = %#v", got[0])
	}
}

// TestSendThreadReplyCarriesEmojiTags checks the same outbound tagging on a
// kind-1111 reply.
func TestSendThreadReplyCarriesEmojiTags(t *testing.T) {
	ctx := context.Background()
	channelID := [32]byte{32}
	_, owner, session := threadTestSession(t, 75, channelID)

	_, root, err := session.SendMessageRumor(ctx, channelID, "root", 1_700_000_000_000)
	if err != nil {
		t.Fatalf("root: %v", err)
	}
	ref := ThreadRef{ID: root.ID, Author: owner, Kind: DefaultChatKind, Tags: root.Tags}
	_, reply, err := session.SendThreadReplyWithOptions(ctx, channelID, ref, ref, "yes :cat:", 1_700_000_001_000, ThreadReplyOptions{
		Emojis: []CustomEmoji{{Shortcode: "cat", URL: "https://example.com/cat.png"}},
	})
	if err != nil {
		t.Fatalf("reply: %v", err)
	}
	tag := reply.Tags.Find("emoji")
	if tag == nil || tag[1] != "cat" || tag[2] != "https://example.com/cat.png" {
		t.Fatalf("emoji tag = %#v", tag)
	}
}

// newestEmojiList returns the newest kind-10030 event the fake pool holds.
func newestEmojiList(t *testing.T, pool *fakePool) nostr.Event {
	t.Helper()
	pool.mu.Lock()
	defer pool.mu.Unlock()
	var newest nostr.Event
	for _, ev := range pool.stored {
		if ev.Kind != KindEmojiList {
			continue
		}
		if newest.ID == (nostr.ID{}) || ev.CreatedAt >= newest.CreatedAt {
			newest = ev
		}
	}
	if newest.ID == (nostr.ID{}) {
		t.Fatalf("no kind-10030 event stored")
	}
	return newest
}

// emojiPackAddress is the canonical coordinate a test pack uses.
func emojiPackAddress(pk nostr.PubKey) string {
	return emojiSetAddress(pk, "cats")
}

// TestSetEmojiPackFavoriteTogglesList checks that a star write creates and then
// removes the pack's `a` pointer in kind 10030, keeping the relay hint.
func TestSetEmojiPackFavoriteTogglesList(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	c, err := New(Config{Pool: pool, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	account, err := c.AddAccount(nostr.SecretKey{76})
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	pack := nostr.SecretKey{77}
	packPK := pack.Public()
	address := emojiPackAddress(packPK)
	naddr := nip19.EncodeNaddr(packPK, KindEmojiSet, "cats", []string{"wss://pack.example"})

	if err := c.SetEmojiPackFavorite(ctx, account, naddr, true, 1_700_000_000_000); err != nil {
		t.Fatalf("favorite: %v", err)
	}
	list := newestEmojiList(t, pool)
	tag := list.Tags.Find("a")
	if tag == nil || tag[1] != address {
		t.Fatalf("a tag = %#v, want %s", tag, address)
	}
	if len(tag) < 3 || tag[2] != "wss://pack.example" {
		t.Fatalf("relay hint = %#v", tag)
	}
	favorites, err := c.EmojiFavorites(ctx, account)
	if err != nil {
		t.Fatalf("favorites: %v", err)
	}
	if len(favorites.Addresses) != 1 || favorites.Addresses[0] != address {
		t.Fatalf("addresses = %#v, want %s", favorites.Addresses, address)
	}

	if err := c.SetEmojiPackFavorite(ctx, account, naddr, false, 1_700_000_001_000); err != nil {
		t.Fatalf("unfavorite: %v", err)
	}
	list = newestEmojiList(t, pool)
	for _, candidate := range list.Tags {
		if len(candidate) >= 2 && candidate[0] == "a" && candidate[1] == address {
			t.Fatalf("a tag survived unfavorite: %#v", candidate)
		}
	}
	favorites, err = c.EmojiFavorites(ctx, account)
	if err != nil {
		t.Fatalf("favorites after remove: %v", err)
	}
	if len(favorites.Addresses) != 0 {
		t.Fatalf("addresses after remove = %#v", favorites.Addresses)
	}
}

// TestSetEmojiPackFavoritePreservesPrivateItems checks that a toggle edits the
// NIP-51 private tag array without dropping its unrelated entries.
func TestSetEmojiPackFavoritePreservesPrivateItems(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	c, err := New(Config{Pool: pool, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	sk := nostr.SecretKey{78}
	account, err := c.AddAccount(sk)
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	conv, err := nip44.GenerateConversationKey(account, sk)
	if err != nil {
		t.Fatalf("conversation key: %v", err)
	}
	private, err := json.Marshal(nostr.Tags{
		{"emoji", "secret", "https://example.com/secret.png"},
	})
	if err != nil {
		t.Fatalf("marshal private: %v", err)
	}
	content, err := nip44.Encrypt(string(private), conv)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	pool.store(emojiListEvent(t, sk, KindEmojiList, nostr.Tags{
		{"emoji", "public", "https://example.com/public.png"},
	}, content, 100))

	pack := nostr.SecretKey{79}
	packPK := pack.Public()
	naddr := nip19.EncodeNaddr(packPK, KindEmojiSet, "cats", []string{"wss://pack.example"})
	if err := c.SetEmojiPackFavorite(ctx, account, naddr, true, 1_700_000_000_000); err != nil {
		t.Fatalf("favorite: %v", err)
	}
	list := newestEmojiList(t, pool)
	if list.Tags.FindWithValue("emoji", "public") == nil {
		t.Fatalf("public emoji tag dropped: %#v", list.Tags)
	}
	plain, err := nip44.Decrypt(list.Content, conv)
	if err != nil {
		t.Fatalf("decrypt private: %v", err)
	}
	var tags nostr.Tags
	if err := json.Unmarshal([]byte(plain), &tags); err != nil {
		t.Fatalf("unmarshal private: %v", err)
	}
	if got := emojiTagsOf(tags); len(got) != 1 || got[0].Shortcode != "secret" {
		t.Fatalf("private emojis = %#v", got)
	}
}

// TestSetEmojiPackFavoriteRemovesPrivatePointer checks that unfavoriting a pack
// stored in the private tag array removes just that pointer and re-encrypts the
// remaining private items.
func TestSetEmojiPackFavoriteRemovesPrivatePointer(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	c, err := New(Config{Pool: pool, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	sk := nostr.SecretKey{80}
	account, err := c.AddAccount(sk)
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	conv, err := nip44.GenerateConversationKey(account, sk)
	if err != nil {
		t.Fatalf("conversation key: %v", err)
	}
	pack := nostr.SecretKey{81}
	packPK := pack.Public()
	address := emojiPackAddress(packPK)
	naddr := nip19.EncodeNaddr(packPK, KindEmojiSet, "cats", []string{"wss://pack.example"})
	private, err := json.Marshal(nostr.Tags{
		{"a", address},
		{"emoji", "secret", "https://example.com/secret.png"},
	})
	if err != nil {
		t.Fatalf("marshal private: %v", err)
	}
	content, err := nip44.Encrypt(string(private), conv)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	pool.store(emojiListEvent(t, sk, KindEmojiList, nil, content, 100))

	if err := c.SetEmojiPackFavorite(ctx, account, naddr, false, 1_700_000_000_000); err != nil {
		t.Fatalf("unfavorite: %v", err)
	}
	list := newestEmojiList(t, pool)
	plain, err := nip44.Decrypt(list.Content, conv)
	if err != nil {
		t.Fatalf("decrypt private: %v", err)
	}
	var tags nostr.Tags
	if err := json.Unmarshal([]byte(plain), &tags); err != nil {
		t.Fatalf("unmarshal private: %v", err)
	}
	if containsEmojiSetAddress(tags, address) {
		t.Fatalf("private a pointer survived: %#v", tags)
	}
	if got := emojiTagsOf(tags); len(got) != 1 || got[0].Shortcode != "secret" {
		t.Fatalf("private emojis = %#v", got)
	}
}

// TestEmojiSetFromEvent checks the preview parser used by the reference card.
func TestEmojiSetFromEvent(t *testing.T) {
	pack := nostr.SecretKey{82}
	ev := emojiListEvent(t, pack, KindEmojiSet, nostr.Tags{
		{"d", "cats"},
		{"title", "Cats"},
		{"emoji", "cat", "https://example.com/cat.png"},
	}, "", 100)
	set, ok := EmojiSetFromEvent(ev)
	if !ok {
		t.Fatalf("EmojiSetFromEvent = false")
	}
	if set.Title != "Cats" || set.Identifier != "cats" || set.Author != pack.Public() {
		t.Fatalf("set = %#v", set)
	}
	if set.Address != emojiPackAddress(pack.Public()) {
		t.Fatalf("address = %q", set.Address)
	}
	if len(set.Emojis) != 1 || set.Emojis[0].Shortcode != "cat" {
		t.Fatalf("emojis = %#v", set.Emojis)
	}
}
