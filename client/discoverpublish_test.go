package client

import (
	"context"
	"errors"
	"testing"

	"github.com/nosuta/concord-go/pkg/discover"
	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

// discoverLink builds a parseable shareable link without minting a bundle: the
// directory only reads the link, and a resolve would need a published bundle.
func discoverLink(t *testing.T) (string, nostr.PubKey) {
	t.Helper()
	relays := []string{"wss://relay.example"}
	token, err := invite.MintToken()
	if err != nil {
		t.Fatalf("mint token: %v", err)
	}
	fragment, err := invite.EncodeFragment(token, relays)
	if err != nil {
		t.Fatalf("encode fragment: %v", err)
	}
	signer := nostr.Generate().Public()
	return invite.Locator(signer, relays) + "#" + fragment, signer
}

func TestPublishDiscoverListing(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	account, _ := c.AddAccount(nostr.SecretKey{3})

	link, linkSigner := discoverLink(t)
	ev, err := c.PublishDiscoverListing(ctx, account, link, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	if ev.Kind != discover.KindCommunityAnnouncement || ev.Content != link ||
		ev.PubKey != account || !ev.CheckID() || !ev.VerifySignature() {
		t.Fatalf("announcement = %#v", ev)
	}

	invites, err := c.DiscoverInvites(ctx, DiscoverOptions{})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if len(invites) != 1 || invites[0].LinkSigner != linkSigner || invites[0].Link != link {
		t.Fatalf("discover = %#v", invites)
	}
}

func TestRemoveDiscoverListing(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	account, _ := c.AddAccount(nostr.SecretKey{3})

	link, _ := discoverLink(t)
	announcement, err := c.PublishDiscoverListing(ctx, account, link, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	deletion, err := c.RemoveDiscoverListing(ctx, account, announcement.ID, 1_700_000_001_000)
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if deletion.Kind != nostr.KindDeletion || !deletion.VerifySignature() {
		t.Fatalf("deletion = %#v", deletion)
	}
	tags := map[string]string{}
	for _, tag := range deletion.Tags {
		if len(tag) >= 2 {
			tags[tag[0]] = tag[1]
		}
	}
	if tags["e"] != announcement.ID.Hex() || tags["k"] != "3314" {
		t.Fatalf("deletion tags = %#v", deletion.Tags)
	}

	invites, err := c.DiscoverInvites(ctx, DiscoverOptions{})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if len(invites) != 0 {
		t.Fatalf("listing survived its deletion: %#v", invites)
	}
}

func TestDiscoverListingRejectsBadInput(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	c, err := New(Config{Pool: pool, Store: store.NewMemStore(), Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	t.Cleanup(func() { _ = c.cfg.Store.Close() })
	account, _ := c.AddAccount(nostr.SecretKey{3})

	if _, err := c.PublishDiscoverListing(ctx, account, "not a link", 1); !errors.Is(err, ErrDiscoverListing) {
		t.Fatalf("publish invalid link = %v, want ErrDiscoverListing", err)
	}
	if _, err := c.RemoveDiscoverListing(ctx, account, nostr.ID{}, 1); !errors.Is(err, ErrDiscoverListing) {
		t.Fatalf("remove without id = %v, want ErrDiscoverListing", err)
	}
	if _, err := c.PublishDiscoverListing(ctx, nostr.SecretKey{9}.Public(), mustLink(t), 1); !errors.Is(err, ErrNoAccount) {
		t.Fatalf("publish for unknown account = %v, want ErrNoAccount", err)
	}
}

func mustLink(t *testing.T) string {
	t.Helper()
	link, _ := discoverLink(t)
	return link
}
