package client

import (
	"context"
	"reflect"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

func TestCreateInviteIsPublicAndRevocable(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, _ := c.AddAccount(nostr.SecretKey{3})
	session, err := c.CreateCommunity(owner, CommunityOptions{Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if session.IsPublic() {
		t.Fatalf("a fresh community has no live links")
	}

	inv, err := session.CreateInvite(context.Background(), InviteOptions{Label: "lobby", ExpiresAt: 1_900_000_000_000}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	token, relays, err := invite.DecodeFragment(inv.Fragment)
	if err != nil || token != inv.Token {
		t.Fatalf("fragment decode = %x, %v, %v", token, relays, err)
	}
	if inv.Event.Kind != invite.KindInviteBundle || !inv.Event.CheckID() || !inv.Event.VerifySignature() {
		t.Fatalf("bundle event invalid: %#v", inv.Event)
	}
	if inv.Bundle.CommunityID != session.CommunityID() || inv.Bundle.Label != "lobby" {
		t.Fatalf("bundle = %#v", inv.Bundle)
	}
	if !session.IsPublic() {
		t.Fatalf("community should read as public after creating a link")
	}

	if err := session.RevokeInvite(context.Background(), inv.LinkSigner, 1_700_000_001_000); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if session.IsPublic() {
		t.Fatalf("community should read as private after revoking the only link")
	}
}

// TestCreateInvitePersistsLinkEntry is the restart contract: the link signer
// secret must survive the process, because a lost secret can never refresh or
// revoke the link (CORD-05 §4).
func TestCreateInvitePersistsLinkEntry(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	first, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, _ := first.AddAccount(nostr.SecretKey{3})
	session, err := first.CreateCommunity(owner, CommunityOptions{Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	inv, err := session.CreateInvite(ctx, InviteOptions{Label: "lobby", ExpiresAt: 1_900_000_000_000}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}

	list, err := first.LoadInviteList(ctx, owner)
	if err != nil {
		t.Fatalf("load list: %v", err)
	}
	if len(list.Entries) != 1 {
		t.Fatalf("persisted %d entries, want 1", len(list.Entries))
	}
	entry := list.Entries[0]
	if entry.Token != inv.Token || entry.SignerSK != inv.LinkSigner {
		t.Fatalf("entry secret = %x/%x, want %x/%x", entry.Token, entry.SignerSK, inv.Token, inv.LinkSigner)
	}
	if entry.CommunityID != session.CommunityID() || entry.URL != inv.URL() {
		t.Fatalf("entry binding = %x %q, want %x %q", entry.CommunityID, entry.URL, session.CommunityID(), inv.URL())
	}
	if entry.Label != "lobby" || entry.ExpiresAt != 1_900_000_000_000 || entry.CreatedAt != 1_700_000_000_000 {
		t.Fatalf("entry metadata = %#v", entry)
	}
	if entry.Epoch != inv.Bundle.RootEpoch {
		t.Fatalf("entry epoch = %d, want %d", entry.Epoch, inv.Bundle.RootEpoch)
	}

	// A second client over the same store models the next launch: the creator
	// must still be able to read the secret to revoke the link.
	second, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("second client: %v", err)
	}
	if _, err := second.AddAccount(nostr.SecretKey{3}); err != nil {
		t.Fatalf("second account: %v", err)
	}
	reloaded, err := second.LoadInviteList(ctx, owner)
	if err != nil {
		t.Fatalf("reload list: %v", err)
	}
	if len(reloaded.Entries) != 1 || reloaded.Entries[0].SignerSK != inv.LinkSigner {
		t.Fatalf("reloaded list = %#v", reloaded)
	}
}

// TestRevokeInviteRetiresLinkEntry checks that a revoke leaves a terminal
// tombstone and no live entry, so the list cannot resurrect the link.
func TestRevokeInviteRetiresLinkEntry(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, _ := c.AddAccount(nostr.SecretKey{3})
	session, err := c.CreateCommunity(owner, CommunityOptions{Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	inv, err := session.CreateInvite(ctx, InviteOptions{Label: "lobby"}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	if err := session.RevokeInvite(ctx, inv.LinkSigner, 1_700_000_001_000); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	list, err := c.LoadInviteList(ctx, owner)
	if err != nil {
		t.Fatalf("load list: %v", err)
	}
	if len(list.Entries) != 0 {
		t.Fatalf("revoked link left %d entries", len(list.Entries))
	}
	if len(list.Tombstones) != 1 || list.Tombstones[0].Token != inv.Token ||
		list.Tombstones[0].CommunityID != session.CommunityID() {
		t.Fatalf("tombstones = %#v", list.Tombstones)
	}
	if _, ok := list.Find(inv.Token); ok {
		t.Fatalf("revoked token still reads as live")
	}
}

func TestCreateInviteCapsBootstrapRelays(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, _ := c.AddAccount(nostr.SecretKey{3})
	relays := []string{
		"wss://one.example", "wss://two.example", "wss://three.example",
		"wss://four.example", "wss://five.example",
	}
	session, err := c.CreateCommunity(owner, CommunityOptions{Relays: relays})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	inv, err := session.CreateInvite(context.Background(), InviteOptions{}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	if !reflect.DeepEqual(inv.Bundle.Relays, relays) {
		t.Fatalf("bundle relays = %v, want the full set %v", inv.Bundle.Relays, relays)
	}
	_, boot, err := invite.DecodeFragment(inv.Fragment)
	if err != nil {
		t.Fatalf("decode fragment: %v", err)
	}
	if want := relays[:invite.MaxBootstrapRelays]; !reflect.DeepEqual(boot, want) {
		t.Fatalf("bootstrap relays = %v, want %v", boot, want)
	}
}

func TestResolveLinkJoins(t *testing.T) {
	pool := newFakePool()
	ownerMem := store.NewMemStore()
	t.Cleanup(func() { _ = ownerMem.Close() })
	ownerClient, err := New(Config{Pool: pool, Store: ownerMem})
	if err != nil {
		t.Fatalf("owner client: %v", err)
	}
	owner, _ := ownerClient.AddAccount(nostr.SecretKey{3})
	ownerSession, err := ownerClient.CreateCommunity(owner, CommunityOptions{Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := ownerSession.PublishGenesis(context.Background(), "Testville", 1_700_000_000_000); err != nil {
		t.Fatalf("publish genesis: %v", err)
	}
	inv, err := ownerSession.CreateInvite(context.Background(), InviteOptions{}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	link := invite.Link("https://app.example", inv.LinkSigner.Public(), inv.Bundle.Relays, inv.Fragment)

	joinerMem := store.NewMemStore()
	t.Cleanup(func() { _ = joinerMem.Close() })
	joinerClient, err := New(Config{Pool: pool, Store: joinerMem})
	if err != nil {
		t.Fatalf("joiner client: %v", err)
	}
	joiner, _ := joinerClient.AddAccount(nostr.SecretKey{4})
	bundle, err := joinerClient.ResolveLink(context.Background(), link, nostr.SubscriptionOptions{})
	if err != nil {
		t.Fatalf("resolve link: %v", err)
	}
	if bundle.CommunityID != ownerSession.CommunityID() {
		t.Fatalf("resolved wrong community")
	}
	joinerSession, err := joinerClient.Join(context.Background(), joiner, bundle, 1_700_000_002_000)
	if err != nil {
		t.Fatalf("join: %v", err)
	}
	if joinerSession.CommunityID() != ownerSession.CommunityID() {
		t.Fatalf("joined wrong community")
	}
}

func TestResolvedLinkRejectedAfterRevoke(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	owner, _ := c.AddAccount(nostr.SecretKey{3})
	session, err := c.CreateCommunity(owner, CommunityOptions{Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	inv, err := session.CreateInvite(context.Background(), InviteOptions{}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	if err := session.RevokeInvite(context.Background(), inv.LinkSigner, 1_700_000_001_000); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	link := invite.Link("https://app.example", inv.LinkSigner.Public(), inv.Bundle.Relays, inv.Fragment)
	if _, err := c.ResolveLink(context.Background(), link, nostr.SubscriptionOptions{}); err != invite.ErrRevoked {
		t.Fatalf("resolve after revoke = %v, want ErrRevoked", err)
	}
}

// TestRestoredSessionFoldsMetadataForInviteName reproduces the live interop
// failure where a freshly restored session (a new CLI process) had no folded
// metadata, so the invite bundle omitted the community name and Armada's
// preview crashed reading it.
func TestRestoredSessionFoldsMetadataForInviteName(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ownerKey := nostr.SecretKey{3}

	first, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("first client: %v", err)
	}
	owner, _ := first.AddAccount(ownerKey)
	session, err := first.CreateCommunity(owner, CommunityOptions{Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := session.PublishGenesis(ctx, "Vector Community", 1_700_000_000_000); err != nil {
		t.Fatalf("genesis: %v", err)
	}

	// A second client on the same store models the next CLI invocation.
	second, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("second client: %v", err)
	}
	if _, err := second.AddAccount(ownerKey); err != nil {
		t.Fatalf("account: %v", err)
	}
	restored, err := second.Restore(ctx)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if len(restored) != 1 {
		t.Fatalf("restored %d sessions, want 1", len(restored))
	}
	if _, ok := restored[0].Metadata(); ok {
		t.Fatal("metadata should be absent before Load")
	}
	if err := restored[0].Load(ctx); err != nil {
		t.Fatalf("load: %v", err)
	}
	meta, ok := restored[0].Metadata()
	if !ok || meta.Name != "Vector Community" {
		t.Fatalf("metadata after Load = %#v, ok=%v", meta, ok)
	}
	inv, err := restored[0].CreateInvite(ctx, InviteOptions{}, 1_700_000_001_000)
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	if inv.Bundle.Name != "Vector Community" {
		t.Fatalf("bundle name = %q, want %q", inv.Bundle.Name, "Vector Community")
	}
}

func TestCreatedInviteJoins(t *testing.T) {
	pool := newFakePool()
	ownerMem := store.NewMemStore()
	t.Cleanup(func() { _ = ownerMem.Close() })
	ownerClient, err := New(Config{Pool: pool, Store: ownerMem})
	if err != nil {
		t.Fatalf("owner client: %v", err)
	}
	owner, _ := ownerClient.AddAccount(nostr.SecretKey{3})
	channelKey := [32]byte{0x42}
	channelID := [32]byte{7}
	ownerSession, err := ownerClient.CreateCommunity(owner, CommunityOptions{
		Relays:   []string{"wss://relay.example"},
		Channels: []community.Channel{{ID: channelID, Private: true, Key: &channelKey, Epoch: 3}},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := ownerSession.PublishGenesis(context.Background(), "Testville", 1_700_000_000_000); err != nil {
		t.Fatalf("publish genesis: %v", err)
	}
	inv, err := ownerSession.CreateInvite(context.Background(), InviteOptions{}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	if len(inv.Bundle.Channels) != 1 || inv.Bundle.Channels[0].ID != channelID || inv.Bundle.Channels[0].Epoch != 3 {
		t.Fatalf("bundle channels = %#v", inv.Bundle.Channels)
	}

	joinerMem := store.NewMemStore()
	t.Cleanup(func() { _ = joinerMem.Close() })
	joinerClient, err := New(Config{Pool: pool, Store: joinerMem})
	if err != nil {
		t.Fatalf("joiner client: %v", err)
	}
	joiner, _ := joinerClient.AddAccount(nostr.SecretKey{4})
	joinerSession, err := joinerClient.Join(context.Background(), joiner, inv.Bundle, 1_700_000_002_000)
	if err != nil {
		t.Fatalf("join: %v", err)
	}
	if joinerSession.CommunityID() != ownerSession.CommunityID() {
		t.Fatalf("joined wrong community")
	}
	channels := joinerSession.Channels()
	if len(channels) != 1 || !channels[0].Private || channels[0].Key == nil || channels[0].Epoch != 3 {
		t.Fatalf("joiner channels = %#v", channels)
	}
}
