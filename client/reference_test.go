package client

import (
	"context"
	"errors"
	"testing"

	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip19"
)

// referenceClient builds a client backed by the shared fake pool.
func referenceClient(t *testing.T, pool *fakePool) *Client {
	t.Helper()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	return c
}

func TestPreviewInviteFetchesFromLinkHints(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	ownerClient := referenceClient(t, pool)
	owner, _ := ownerClient.AddAccount(nostr.SecretKey{3})
	session, err := ownerClient.CreateCommunity(owner, CommunityOptions{Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := session.PublishGenesis(ctx, "Vector", 1_700_000_000_000); err != nil {
		t.Fatalf("genesis: %v", err)
	}
	inv, err := session.CreateInvite(ctx, InviteOptions{}, 1_700_000_001_000)
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	link := invite.Link("https://app.example", inv.LinkSigner.Public(), session.Relays(), inv.Fragment)

	joiner := referenceClient(t, pool)
	bundle, err := joiner.PreviewInvite(ctx, link, nostr.SubscriptionOptions{})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if bundle.CommunityID != session.CommunityID() {
		t.Fatalf("previewed wrong community")
	}
	if !pool.fetchedFrom("wss://relay.example") {
		t.Fatalf("preview did not use the link's relay hints")
	}
	if len(bundle.Hints) == 0 || bundle.Hints[0] != "wss://relay.example" {
		t.Fatalf("preview lost the link hints: %v", bundle.Hints)
	}
}

func TestPreviewInviteRefusesLinkWithoutRelayHints(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	ownerClient := referenceClient(t, pool)
	owner, _ := ownerClient.AddAccount(nostr.SecretKey{3})
	session, err := ownerClient.CreateCommunity(owner, CommunityOptions{})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	inv, err := session.CreateInvite(ctx, InviteOptions{}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	link := invite.Link("https://app.example", inv.LinkSigner.Public(), session.Relays(), inv.Fragment)
	if _, err := referenceClient(t, pool).PreviewInvite(ctx, link, nostr.SubscriptionOptions{}); !errors.Is(err, ErrNoRelayHints) {
		t.Fatalf("preview without hint = %v, want ErrNoRelayHints", err)
	}
}

func TestFetchNaddrUsesHintsAndRefusesWithout(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	c := referenceClient(t, pool)
	author, _ := c.AddAccount(nostr.SecretKey{5})

	note := nostr.Event{Kind: nostr.KindTextNote, PubKey: author, CreatedAt: 1_700_000_000}
	if err := note.Sign(nostr.SecretKey{5}); err != nil {
		t.Fatalf("sign: %v", err)
	}
	pool.store(note)

	naddr := nip19.EncodeNaddr(author, nostr.KindTextNote, "", []string{"wss://relay.example"})
	got, err := c.FetchNaddr(ctx, naddr, nostr.SubscriptionOptions{})
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if got.ID != note.ID {
		t.Fatalf("fetched wrong event")
	}
	if !pool.fetchedFrom("wss://relay.example") {
		t.Fatalf("fetch did not use the naddr's relay hints")
	}

	noHints := nip19.EncodeNaddr(author, nostr.KindTextNote, "", nil)
	if _, err := c.FetchNaddr(ctx, noHints, nostr.SubscriptionOptions{}); !errors.Is(err, ErrNoRelayHints) {
		t.Fatalf("naddr without hints = %v, want ErrNoRelayHints", err)
	}
}

func TestFetchNeventUsesHintsAndRefusesWithout(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{
		Pool:   pool,
		Store:  mem,
		Relays: []string{"wss://configured.example"},
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	author, _ := c.AddAccount(nostr.SecretKey{9})

	note := nostr.Event{
		Kind:      nostr.KindTextNote,
		PubKey:    author,
		CreatedAt: 1_700_000_000,
		Content:   "hello **world**",
	}
	if err := note.Sign(nostr.SecretKey{9}); err != nil {
		t.Fatalf("sign: %v", err)
	}
	pool.store(note)

	nevent := nip19.EncodeNevent(note.ID, []string{"wss://relay.example"}, author)
	got, err := c.FetchNevent(ctx, nevent, nostr.SubscriptionOptions{})
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if got.ID != note.ID || got.Content != note.Content {
		t.Fatalf("fetched wrong event: %+v", got)
	}
	if !pool.fetchedFrom("wss://relay.example") {
		t.Fatalf("fetch did not use the nevent's relay hints")
	}
	if pool.fetchedFrom("wss://configured.example") {
		t.Fatalf("hint fetch leaked into the configured relays: %v", pool.fetchURLs)
	}

	noHints := nip19.EncodeNevent(note.ID, nil, author)
	if _, err := c.FetchNevent(ctx, noHints, nostr.SubscriptionOptions{}); !errors.Is(err, ErrNoRelayHints) {
		t.Fatalf("nevent without hints = %v, want ErrNoRelayHints", err)
	}

	missing := nip19.EncodeNevent(nostr.ID{42}, []string{"wss://relay.example"}, author)
	if _, err := c.FetchNevent(ctx, missing, nostr.SubscriptionOptions{}); !errors.Is(err, ErrReferenceNotFound) {
		t.Fatalf("unknown nevent = %v, want ErrReferenceNotFound", err)
	}
}

func TestFetchNeventWithRelaysUsesContextWhenHintsAreStale(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	c := referenceClient(t, pool)
	author, _ := c.AddAccount(nostr.SecretKey{11})

	note := nostr.Event{
		Kind:      nostr.KindTextNote,
		PubKey:    author,
		CreatedAt: 1_700_000_100,
		Content:   "context copy",
	}
	if err := note.Sign(nostr.SecretKey{11}); err != nil {
		t.Fatalf("sign: %v", err)
	}
	pool.store(note)

	nevent := nip19.EncodeNevent(note.ID, []string{"wss://stale.example"}, author)
	got, err := c.FetchNeventWithRelays(ctx, nevent, []string{"wss://context.example"}, nostr.SubscriptionOptions{})
	if err != nil {
		t.Fatalf("fetch with context relays: %v", err)
	}
	if got.ID != note.ID {
		t.Fatalf("fetched wrong event")
	}
	if !pool.fetchedFrom("wss://stale.example") || !pool.fetchedFrom("wss://context.example") {
		t.Fatalf("fetch did not query both the nevent hint and the context relay")
	}

	// Context can also resolve a hintless nevent, while the hints-only API
	// still refuses it.
	noHints := nip19.EncodeNevent(note.ID, nil, author)
	if _, err := c.FetchNevent(ctx, noHints, nostr.SubscriptionOptions{}); !errors.Is(err, ErrNoRelayHints) {
		t.Fatalf("hints-only fetch without hints = %v, want ErrNoRelayHints", err)
	}
	if _, err := c.FetchNeventWithRelays(ctx, noHints, []string{"wss://context.example"}, nostr.SubscriptionOptions{}); err != nil {
		t.Fatalf("context fetch without nevent hints: %v", err)
	}
	if _, err := c.FetchNeventWithRelays(ctx, noHints, nil, nostr.SubscriptionOptions{}); !errors.Is(err, ErrNoRelayHints) {
		t.Fatalf("fetch with neither hints nor context = %v, want ErrNoRelayHints", err)
	}
}

func TestFetchNaddrWithRelaysUsesCommunityContext(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{
		Pool:   pool,
		Store:  mem,
		Relays: []string{"wss://configured.example"},
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	author, _ := c.AddAccount(nostr.SecretKey{7})

	pack := nostr.Event{
		Kind:      KindEmojiSet,
		PubKey:    author,
		CreatedAt: 1_700_000_000,
		Tags: nostr.Tags{
			{"d", "cats"},
			{"emoji", "cat", "https://example.com/cat.png"},
		},
	}
	if err := pack.Sign(nostr.SecretKey{7}); err != nil {
		t.Fatalf("sign: %v", err)
	}
	pool.store(pack)

	naddr := nip19.EncodeNaddr(author, KindEmojiSet, "cats", []string{"wss://stale.example"})
	got, err := c.FetchNaddrWithRelays(ctx, naddr, []string{"wss://community.example"}, nostr.SubscriptionOptions{})
	if err != nil {
		t.Fatalf("fetch with community relays: %v", err)
	}
	if got.ID != pack.ID {
		t.Fatalf("fetched wrong event")
	}
	if !pool.fetchedFrom("wss://stale.example") || !pool.fetchedFrom("wss://community.example") {
		t.Fatalf("fetch did not query both the naddr hint and the community relay")
	}
	if pool.fetchedFrom("wss://configured.example") {
		t.Fatalf("context fetch leaked into the configured relays")
	}

	// Community context can also resolve a hintless coordinate, while the
	// hints-only API still refuses it.
	noHints := nip19.EncodeNaddr(author, KindEmojiSet, "cats", nil)
	if _, err := c.FetchNaddr(ctx, noHints, nostr.SubscriptionOptions{}); !errors.Is(err, ErrNoRelayHints) {
		t.Fatalf("hints-only fetch = %v, want ErrNoRelayHints", err)
	}
	if _, err := c.FetchNaddrWithRelays(ctx, noHints, []string{"wss://community.example"}, nostr.SubscriptionOptions{}); err != nil {
		t.Fatalf("context fetch without naddr hints: %v", err)
	}
}

func TestFetchNaddrMatchesAddressableDTag(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	c := referenceClient(t, pool)
	author, _ := c.AddAccount(nostr.SecretKey{6})

	article := nostr.Event{
		Kind:      nostr.Kind(30023),
		PubKey:    author,
		CreatedAt: 1_700_000_000,
		Tags:      nostr.Tags{{"d", "hello"}},
	}
	if err := article.Sign(nostr.SecretKey{6}); err != nil {
		t.Fatalf("sign: %v", err)
	}
	other := nostr.Event{
		Kind:      nostr.Kind(30023),
		PubKey:    author,
		CreatedAt: 1_700_000_100,
		Tags:      nostr.Tags{{"d", "other"}},
	}
	if err := other.Sign(nostr.SecretKey{6}); err != nil {
		t.Fatalf("sign: %v", err)
	}
	pool.store(article, other)

	naddr := nip19.EncodeNaddr(author, nostr.Kind(30023), "hello", []string{"wss://relay.example"})
	got, err := c.FetchNaddr(ctx, naddr, nostr.SubscriptionOptions{})
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if got.ID != article.ID {
		t.Fatalf("fetched the wrong d-tag event")
	}
}
