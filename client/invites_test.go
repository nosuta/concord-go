package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/wire"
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

	if _, err := session.RevokeInvite(context.Background(), inv.LinkSigner, RevokeOptions{}, 1_700_000_001_000); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if session.IsPublic() {
		t.Fatalf("community should read as private after revoking the only link")
	}
}

// TestPruneExpiredInvitesRetiresOnlyExpiredLinks covers the manual cleanup:
// an expired link leaves the Invite List and the Registry, while a live
// sibling keeps the community Public.
func TestPruneExpiredInvitesRetiresOnlyExpiredLinks(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	relays := []string{"wss://relay.example"}
	c, err := New(Config{Pool: pool, Store: mem, Relays: relays})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, _ := c.AddAccount(nostr.SecretKey{4})
	session, err := c.CreateCommunity(owner, CommunityOptions{Relays: relays})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	expired, err := session.CreateInvite(ctx, InviteOptions{
		Label:     "old",
		ExpiresAt: 1_700_000_000_500,
	}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create expired invite: %v", err)
	}
	live, err := session.CreateInvite(ctx, InviteOptions{
		Label:     "new",
		ExpiresAt: 1_800_000_000_000,
	}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create live invite: %v", err)
	}

	result, err := session.PruneExpiredInvites(ctx, 1_700_000_001_000)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if len(result.Pruned) != 1 || result.Pruned[0] != expired.LinkSigner.Public() {
		t.Fatalf("pruned = %v, want the expired signer", result.Pruned)
	}
	if len(result.RegistryFailed) != 0 {
		t.Fatalf("registry failures = %v", result.RegistryFailed)
	}
	if !session.IsPublic() {
		t.Fatal("the live sibling must keep the community Public")
	}
	list, err := c.LoadInviteList(ctx, owner)
	if err != nil {
		t.Fatalf("load list: %v", err)
	}
	if len(list.Entries) != 1 || list.Entries[0].Token != live.Token {
		t.Fatalf("entries after prune = %+v, want only the live link", list.Entries)
	}
	if len(list.Tombstones) != 1 || list.Tombstones[0].Token != expired.Token {
		t.Fatalf("tombstones after prune = %+v", list.Tombstones)
	}
	for _, link := range session.InviteLinksByCreator() {
		if link.Signer == expired.LinkSigner.Public() {
			t.Fatal("an expired signer is still in the Registry")
		}
	}

	// A second pass has nothing left to retire.
	again, err := session.PruneExpiredInvites(ctx, 1_700_000_002_000)
	if err != nil {
		t.Fatalf("second prune: %v", err)
	}
	if len(again.Pruned) != 0 {
		t.Fatalf("second prune retired %v", again.Pruned)
	}
}

// TestPruneExpiredInvitesClearsPublicState covers the only-link case: expiry
// alone never changes the Registry, so pruning is what stops a dead link from
// keeping the community Public.
func TestPruneExpiredInvitesClearsPublicState(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	relays := []string{"wss://relay.example"}
	c, err := New(Config{Pool: pool, Store: mem, Relays: relays})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, _ := c.AddAccount(nostr.SecretKey{5})
	session, err := c.CreateCommunity(owner, CommunityOptions{Relays: relays})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := session.CreateInvite(ctx, InviteOptions{
		Label:     "old",
		ExpiresAt: 1_700_000_000_500,
	}, 1_700_000_000_000); err != nil {
		t.Fatalf("create expired invite: %v", err)
	}
	if !session.IsPublic() {
		t.Fatal("the expired link should still read as Public before pruning")
	}
	if _, err := session.PruneExpiredInvites(ctx, 1_700_000_001_000); err != nil {
		t.Fatalf("prune: %v", err)
	}
	if session.IsPublic() {
		t.Fatal("pruning the only expired link must clear Public")
	}
}

// TestInviteListRecoversFromPublishedCopy covers a fresh device whose local
// blob is missing: the NIP-44-to-self kind-13303 copy on the relays rebuilds
// the link token and signer secret.
func TestInviteListRecoversFromPublishedCopy(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem1 := store.NewMemStore()
	t.Cleanup(func() { _ = mem1.Close() })
	relays := []string{"wss://relay.example"}
	c1, err := New(Config{Pool: pool, Store: mem1, Relays: relays})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, _ := c1.AddAccount(nostr.SecretKey{3})
	session, err := c1.CreateCommunity(owner, CommunityOptions{Relays: relays})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	inv, err := session.CreateInvite(ctx, InviteOptions{Label: "lobby"}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}

	// The list is published sealed: the raw token must not appear on the wire.
	pool.mu.Lock()
	published := 0
	for _, ev := range pool.stored {
		if ev.Kind != invite.KindInviteList {
			continue
		}
		published++
		if bytes.Contains([]byte(ev.Content), inv.Token[:]) {
			pool.mu.Unlock()
			t.Fatal("published invite list leaks the token")
		}
	}
	pool.mu.Unlock()
	if published == 0 {
		t.Fatal("SaveInviteList did not publish a kind-13303 copy")
	}

	// A new install with an empty store recovers the entry from the relays.
	mem2 := store.NewMemStore()
	t.Cleanup(func() { _ = mem2.Close() })
	c2, err := New(Config{Pool: pool, Store: mem2, Relays: relays})
	if err != nil {
		t.Fatalf("new second client: %v", err)
	}
	if _, err := c2.AddAccount(nostr.SecretKey{3}); err != nil {
		t.Fatalf("add account: %v", err)
	}
	recovered, err := c2.LoadInviteList(ctx, owner)
	if err != nil {
		t.Fatalf("recover list: %v", err)
	}
	if len(recovered.Entries) != 1 {
		t.Fatalf("recovered entries = %d, want 1", len(recovered.Entries))
	}
	entry := recovered.Entries[0]
	if entry.Token != inv.Token || entry.SignerSK != inv.LinkSigner || entry.Label != "lobby" {
		t.Fatalf("recovered entry = %+v", entry)
	}
}

// TestForgetInviteLinkClearsPublicState covers a lost local list: the Registry
// still names the signer, so the only cleanup available is removing it from the
// Registry. The local entry (when present) is untouched.
func TestForgetInviteLinkClearsPublicState(t *testing.T) {
	ctx := context.Background()
	_, c, _, session, inv, _ := discoverFixture(t)
	if !session.IsPublic() {
		t.Fatal("a freshly minted link should read as Public")
	}
	if err := session.ForgetInviteLink(ctx, inv.LinkSigner.Public(), 1_700_000_001_000); err != nil {
		t.Fatalf("forget: %v", err)
	}
	if session.IsPublic() {
		t.Fatal("forgetting the only Registry signer must clear Public")
	}
	for _, link := range session.InviteLinksByCreator() {
		if link.Signer == inv.LinkSigner.Public() {
			t.Fatal("forgotten signer is still in the Registry")
		}
	}
	list, err := c.LoadInviteList(ctx, session.Account())
	if err != nil {
		t.Fatalf("load list: %v", err)
	}
	if len(list.Entries) != 1 || list.Entries[0].Token != inv.Token {
		t.Fatalf("forget must not drop the local entry: %+v", list.Entries)
	}
}

// TestInviteListEncryptedAtRest covers Config.BlobKey: the persisted Invite
// List holds link tokens and signer secrets, so it must not sit in the store in
// the clear, and a client without the key must fail closed.
func TestInviteListEncryptedAtRest(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	key := bytes.Repeat([]byte{7}, 32)
	c, err := New(Config{Pool: pool, Store: mem, BlobKey: key})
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

	raw, ok, err := mem.Blob(ctx, inviteListKey(owner))
	if err != nil || !ok {
		t.Fatalf("read blob: ok=%v err=%v", ok, err)
	}
	if bytes.Contains(raw, []byte("signer_sk")) || bytes.Contains(raw, inv.Token[:]) {
		t.Fatalf("invite list is in the clear: %q", raw)
	}
	var envelope inviteListEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Version != 1 || envelope.NIP44 == "" {
		t.Fatalf("blob envelope = %+v (err=%v)", envelope, err)
	}

	list, err := c.LoadInviteList(ctx, owner)
	if err != nil || len(list.Entries) != 1 || list.Entries[0].Token != inv.Token {
		t.Fatalf("load = %#v, %v", list, err)
	}

	// A client without the key must refuse to guess, and a wrong key must not
	// decrypt.
	locked, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("locked client: %v", err)
	}
	if _, err := locked.LoadInviteList(ctx, owner); !errors.Is(err, ErrInviteListLocked) {
		t.Fatalf("missing key = %v, want ErrInviteListLocked", err)
	}
	wrong, err := New(Config{Pool: pool, Store: mem, BlobKey: bytes.Repeat([]byte{8}, 32)})
	if err != nil {
		t.Fatalf("wrong-key client: %v", err)
	}
	if _, err := wrong.LoadInviteList(ctx, owner); err == nil {
		t.Fatal("a wrong blob key decrypted the list")
	}

	// A legacy plaintext list still reads so an upgrade does not lose links.
	if err := mem.PutBlob(ctx, inviteListKey(owner), []byte(`{"entries":[],"tombstones":[]}`)); err != nil {
		t.Fatalf("seed plaintext: %v", err)
	}
	if legacy, err := c.LoadInviteList(ctx, owner); err != nil || len(legacy.Entries) != 0 {
		t.Fatalf("legacy load = %#v, %v", legacy, err)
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
	if _, err := session.RevokeInvite(ctx, inv.LinkSigner, RevokeOptions{}, 1_700_000_001_000); err != nil {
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

// TestRevokeInviteRotatesVendedChannelKeys covers CORD-05 §4's follow-through:
// a tombstone stops new joins, but a bearer link already exposed its channel
// keys, so revoking it must also be able to rotate them.
func TestRevokeInviteRotatesVendedChannelKeys(t *testing.T) {
	ctx := context.Background()
	c, session := newOwnerSession(t)
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{
		Name:    "secret",
		Private: true,
	}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create private channel: %v", err)
	}
	mint := func(at wire.Millis) *Invite {
		t.Helper()
		inv, err := session.CreateInvite(ctx, InviteOptions{
			Label:    "staff",
			Channels: [][32]byte{ch.ID},
		}, at)
		if err != nil {
			t.Fatalf("create invite: %v", err)
		}
		return inv
	}
	key := func() [32]byte {
		t.Helper()
		for _, held := range session.Channels() {
			if held.ID == ch.ID && held.Key != nil {
				return *held.Key
			}
		}
		t.Fatal("channel key is not held")
		return [32]byte{}
	}

	first := mint(1_700_000_001_000)
	second := mint(1_700_000_001_500)
	oldKey := key()
	result, err := session.RevokeInvite(ctx, first.LinkSigner, RevokeOptions{
		RotateChannels: true,
	}, 1_700_000_002_000)
	if err != nil {
		t.Fatalf("revoke: %v", err)
	}
	want := ch.Epoch + 1
	if got := result.Rotated[ch.ID]; got != want {
		t.Fatalf("rotated epoch = %d, want %d", got, want)
	}
	if len(result.Skipped) != 0 {
		t.Fatalf("unexpected skipped channels: %v", result.Skipped)
	}
	if got := key(); got == oldKey {
		t.Fatal("vended channel key did not rotate on revoke")
	}

	// The other live link vends the same channel, so it must be re-sealed with
	// the new key instead of distributing the retired one.
	if len(result.Refreshed) != 1 || result.Refreshed[0] != second.LinkSigner.Public() {
		t.Fatalf("refreshed links = %v, want %s", result.Refreshed, second.LinkSigner.Public().Hex())
	}
	pool, ok := c.cfg.Pool.(*fakePool)
	if !ok {
		t.Fatalf("pool = %T, want *fakePool", c.cfg.Pool)
	}
	var latest nostr.Event
	pool.mu.Lock()
	for _, ev := range pool.stored {
		if ev.Kind == invite.KindInviteBundle &&
			ev.PubKey == second.LinkSigner.Public() &&
			ev.CreatedAt >= latest.CreatedAt {
			latest = ev
		}
	}
	pool.mu.Unlock()
	bundle, err := invite.OpenBundleEvent(latest, second.Token[:])
	if err != nil {
		t.Fatalf("open refreshed bundle: %v", err)
	}
	if len(bundle.Channels) != 1 || bundle.Channels[0].Key != key() {
		t.Fatalf("refreshed bundle keys = %+v, want the rotated key", bundle.Channels)
	}

	// A revocation that does not ask for rotation must leave the key alone.
	currentKey := key()
	result, err = session.RevokeInvite(ctx, second.LinkSigner, RevokeOptions{}, 1_700_000_004_000)
	if err != nil {
		t.Fatalf("revoke without rotation: %v", err)
	}
	if len(result.Rotated)+len(result.Skipped) != 0 {
		t.Fatalf("unexpected channel work: rotated=%v skipped=%v", result.Rotated, result.Skipped)
	}
	if got := key(); got != currentKey {
		t.Fatal("revoke without rotation changed the channel key")
	}
}

// TestRevokeInviteReportsUnrotatableChannels checks that a link is still
// revoked when a vended channel can no longer be rotated, and that the reason
// is reported instead of swallowed.
func TestRevokeInviteReportsUnrotatableChannels(t *testing.T) {
	ctx := context.Background()
	_, session := newOwnerSession(t)
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{
		Name:    "secret",
		Private: true,
	}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create private channel: %v", err)
	}
	inv, err := session.CreateInvite(ctx, InviteOptions{Channels: [][32]byte{ch.ID}}, 1_700_000_001_000)
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	if err := session.DeleteChannel(ctx, ch.ID, 1_700_000_002_000); err != nil {
		t.Fatalf("delete channel: %v", err)
	}
	result, err := session.RevokeInvite(ctx, inv.LinkSigner, RevokeOptions{
		RotateChannels: true,
	}, 1_700_000_003_000)
	if err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if len(result.Rotated) != 0 {
		t.Fatalf("deleted channel rotated: %v", result.Rotated)
	}
	if !errors.Is(result.Skipped[ch.ID], ErrUnknownChannel) {
		t.Fatalf("skip reason = %v, want ErrUnknownChannel", result.Skipped[ch.ID])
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

// TestRefreshInviteKeepsLinkAcrossEpoch proves a shared URL survives a
// CORD-06 rotation: the same token and signer are re-sealed with the new epoch
// instead of minting a new link.
func TestRefreshInviteKeepsLinkAcrossEpoch(t *testing.T) {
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
	if err := session.SetMetadata(ctx, community.Metadata{Name: "Refreshville"}, c.Now()); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	inv, err := session.CreateInvite(ctx, InviteOptions{Label: "lobby"}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	link := inv.URL()

	if _, err := session.Refound(ctx, RefoundOptions{At: c.Now()}); err != nil {
		t.Fatalf("refound: %v", err)
	}
	if session.Access().RootEpoch == 0 {
		t.Fatal("refound did not advance the epoch")
	}
	refreshed, err := session.RefreshInvite(ctx, inv.LinkSigner.Public(), 1_700_000_010_000)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if refreshed.Token != inv.Token || refreshed.LinkSigner != inv.LinkSigner {
		t.Fatal("refresh must keep the token and link signer")
	}
	if refreshed.URL() != link {
		t.Fatalf("refresh changed the link: %q != %q", refreshed.URL(), link)
	}
	if refreshed.Bundle.RootEpoch != session.Access().RootEpoch {
		t.Fatalf("bundle epoch = %d, want %d", refreshed.Bundle.RootEpoch, session.Access().RootEpoch)
	}

	bundle, err := c.ResolveLink(ctx, link, nostr.SubscriptionOptions{})
	if err != nil {
		t.Fatalf("resolve refreshed link: %v", err)
	}
	if bundle.RootEpoch != session.Access().RootEpoch || bundle.CommunityID != session.CommunityID() {
		t.Fatalf("resolved bundle = epoch %d community %x", bundle.RootEpoch, bundle.CommunityID)
	}
	if bundle.Label != "lobby" {
		t.Fatalf("refresh dropped the label: %q", bundle.Label)
	}
	list, err := c.LoadInviteList(ctx, owner)
	if err != nil {
		t.Fatalf("load list: %v", err)
	}
	if len(list.Entries) != 1 || list.Entries[0].Epoch != session.Access().RootEpoch {
		t.Fatalf("entry after refresh = %#v", list.Entries)
	}
}

// TestRefreshInviteUnknownSigner refuses a link the account does not own.
func TestRefreshInviteUnknownSigner(t *testing.T) {
	c, err := New(Config{Pool: newFakePool(), Store: store.NewMemStore()})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	t.Cleanup(func() { _ = c.cfg.Store.Close() })
	owner, _ := c.AddAccount(nostr.SecretKey{3})
	session, err := c.CreateCommunity(owner, CommunityOptions{})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	_, err = session.RefreshInvite(context.Background(), nostr.SecretKey{9}.Public(), 1_700_000_000_000)
	if !errors.Is(err, ErrInviteNotInList) {
		t.Fatalf("refresh unknown signer = %v, want ErrInviteNotInList", err)
	}
}

// foldedRegistry reads this account's folded Invite Registry for the session's
// community under the session lock.
func foldedRegistry(t *testing.T, s *Session) (community.InviteRegistry, bool) {
	t.Helper()
	eid := community.InviteRegistryLocator(s.CommunityID(), s.Account())
	s.mu.Lock()
	defer s.mu.Unlock()
	reg, ok := s.state.Registry[eid]
	return reg, ok
}

// TestSeveringRefoundRetiresCreatorLinks covers the refounder side of
// CORD-06 §3: a containment must tombstone its own pre-sever links, not just
// those of members adopting the rotation, and drop them from the Registry so
// the community stops reading as Public (CORD-05 §5).
func TestSeveringRefoundRetiresCreatorLinks(t *testing.T) {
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
	if err := session.SetMetadata(ctx, community.Metadata{Name: "Contained"}, c.Now()); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	inv, err := session.CreateInvite(ctx, InviteOptions{Label: "lobby"}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	link := inv.URL()
	if before, ok := foldedRegistry(t, session); !ok || len(before.LinkSigners) != 1 {
		t.Fatalf("registry before sever = %#v (ok=%v)", before, ok)
	}

	if _, err := session.Refound(ctx, RefoundOptions{Sever: true, At: c.Now()}); err != nil {
		t.Fatalf("severing refound: %v", err)
	}
	// The compaction carries the Registry head into the new epoch, so the
	// republished edition only folds once that head is available: a sync picks
	// it up (the fresh-edition buffer retries automatically).
	if _, err := session.SyncState(ctx); err != nil {
		t.Fatalf("sync after sever: %v", err)
	}
	if _, err := c.ResolveLink(ctx, link, nostr.SubscriptionOptions{}); !errors.Is(err, invite.ErrRevoked) {
		t.Fatalf("resolve after sever = %v, want ErrRevoked", err)
	}
	list, err := c.LoadInviteList(ctx, owner)
	if err != nil {
		t.Fatalf("load list: %v", err)
	}
	if len(list.Entries) != 0 || len(list.Tombstones) != 1 || list.Tombstones[0].Token != inv.Token {
		t.Fatalf("list after sever = %#v", list)
	}
	// The Registry must have been extended into the new epoch with the retired
	// signer dropped, or the community keeps reading as Public.
	after, ok := foldedRegistry(t, session)
	if !ok {
		t.Fatal("severing refound did not republish the registry")
	}
	if len(after.LinkSigners) != 0 {
		t.Fatalf("registry after sever = %#v, want no live links", after)
	}
	eid := community.InviteRegistryLocator(session.CommunityID(), session.Account())
	session.mu.Lock()
	head, _, ok := session.state.Fold.Head(eid)
	session.mu.Unlock()
	if !ok || head.Version != 2 {
		t.Fatalf("registry head after sever = %#v (ok=%v), want version 2", head, ok)
	}

	// A link minted at the new epoch stands and reappears in the Registry.
	fresh, err := session.CreateInvite(ctx, InviteOptions{}, 1_700_000_020_000)
	if err != nil {
		t.Fatalf("create link at the new epoch: %v", err)
	}
	if _, err := c.ResolveLink(ctx, fresh.URL(), nostr.SubscriptionOptions{}); err != nil {
		t.Fatalf("resolve fresh link: %v", err)
	}
	if reg, ok := foldedRegistry(t, session); !ok || len(reg.LinkSigners) != 1 ||
		reg.LinkSigners[0] != fresh.LinkSigner.Public() {
		t.Fatalf("registry after fresh link = %#v (ok=%v)", reg, ok)
	}
}

// TestCreateInviteChannelSelection covers the opt-in rule: a bundle carries no
// private channel keys unless the creator names them, and a Refresh re-seals
// the same selection.
func TestCreateInviteChannelSelection(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, _ := c.AddAccount(nostr.SecretKey{3})
	idA, idB := [32]byte{0x0a}, [32]byte{0x0b}
	keyA, keyB := [32]byte{0x42}, [32]byte{0x43}
	session, err := c.CreateCommunity(owner, CommunityOptions{
		Relays: []string{"wss://relay.example"},
		Channels: []community.Channel{
			{ID: idA, Private: true, Key: &keyA, Epoch: 2},
			{ID: idB, Private: true, Key: &keyB, Epoch: 4},
		},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	// Default: public channels only, no keys vended.
	plain, err := session.CreateInvite(ctx, InviteOptions{Label: "public"}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create default invite: %v", err)
	}
	if len(plain.Bundle.Channels) != 0 {
		t.Fatalf("default bundle vends private channels: %#v", plain.Bundle.Channels)
	}

	// Selecting one private channel vends only that key.
	picked, err := session.CreateInvite(ctx, InviteOptions{Channels: [][32]byte{idB}}, 1_700_000_001_000)
	if err != nil {
		t.Fatalf("create selected invite: %v", err)
	}
	if len(picked.Bundle.Channels) != 1 || picked.Bundle.Channels[0].ID != idB ||
		picked.Bundle.Channels[0].Epoch != 4 {
		t.Fatalf("selected bundle channels = %#v", picked.Bundle.Channels)
	}
	list, err := c.LoadInviteList(ctx, owner)
	if err != nil {
		t.Fatalf("load list: %v", err)
	}
	entry, ok := inviteEntryBySigner(list, picked.LinkSigner.Public())
	if !ok {
		t.Fatal("selected invite not persisted")
	}
	if channels := entry.Channels(); len(channels) != 1 || channels[0] != idB {
		t.Fatalf("entry channels = %v, want [%x]", channels, idB)
	}

	// Refresh keeps the selection instead of widening it.
	refreshed, err := session.RefreshInvite(ctx, picked.LinkSigner.Public(), 1_700_000_002_000)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if len(refreshed.Bundle.Channels) != 1 || refreshed.Bundle.Channels[0].ID != idB {
		t.Fatalf("refreshed bundle channels = %#v", refreshed.Bundle.Channels)
	}

	// A public channel (or an unknown id) cannot be selected: it has no key to
	// vend, and failing loudly beats minting a link with less access than asked.
	if _, err := session.CreateInvite(ctx, InviteOptions{Channels: [][32]byte{{0x0c}}}, 1_700_000_003_000); !errors.Is(err, ErrUnknownChannel) {
		t.Fatalf("unknown channel = %v, want ErrUnknownChannel", err)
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
	if _, err := session.RevokeInvite(context.Background(), inv.LinkSigner, RevokeOptions{}, 1_700_000_001_000); err != nil {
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
	inv, err := ownerSession.CreateInvite(context.Background(), InviteOptions{Channels: [][32]byte{channelID}}, 1_700_000_000_000)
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
