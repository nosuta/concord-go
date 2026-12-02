package rpc

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nosuta/concord-go/client"
	"github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/voice"
	"github.com/nosuta/concord-go/pkg/wire"
	godashpb "github.com/nosuta/godash/v2/pb"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip19"
)

// resetState installs a fresh in-memory app state for a test. It performs no
// network I/O: the engine it builds carries no relay traffic unless a test
// drives it.
func resetState(t *testing.T) *store.MemStore {
	t.Helper()
	key, err := deriveKey("test-app-encryption-key")
	if err != nil {
		t.Fatalf("deriveKey: %v", err)
	}
	st := store.NewMemStore()
	state = app{
		ready:     true,
		store:     st,
		aek:       key,
		secrets:   map[nostr.PubKey]nostr.SecretKey{},
		externals: map[nostr.PubKey]struct{}{},
	}
	t.Cleanup(func() {
		Close()
		state = app{}
	})
	return st
}

func TestImportSecretPersistsAndLists(t *testing.T) {
	st := resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()

	resp, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()})
	if err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	if got, want := resp.Pubkey, sk.Public().Hex(); got != want {
		t.Fatalf("pubkey = %q, want %q", got, want)
	}

	list, err := (&AccountServer{}).ListAccounts(ctx, &pb.ListAccountsRequest{})
	if err != nil {
		t.Fatalf("ListAccounts: %v", err)
	}
	if len(list.Accounts) != 1 || list.Accounts[0] != sk.Public().Hex() {
		t.Fatalf("accounts = %v", list.Accounts)
	}
	if list.ActiveAccount != sk.Public().Hex() {
		t.Fatalf("active = %q, want %q", list.ActiveAccount, sk.Public().Hex())
	}

	secrets, ordered, err := loadAccounts(ctx, st, state.aek)
	if err != nil {
		t.Fatalf("loadAccounts: %v", err)
	}
	if len(secrets) != 1 || len(ordered) != 1 {
		t.Fatalf("reloaded %d secrets, %d ordered", len(secrets), len(ordered))
	}
	if _, ok := secrets[sk.Public()]; !ok {
		t.Fatalf("secret not persisted for %s", sk.Public().Hex())
	}
}

// TestImportSecretSwitchesActive verifies that adding a second account makes it
// the active one, so "Add another account" switches to the newly added key.
func TestImportSecretSwitchesActive(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	first := nostr.Generate()
	second := nostr.Generate()

	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: first.Hex()}); err != nil {
		t.Fatalf("ImportSecret(first): %v", err)
	}
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: second.Hex()}); err != nil {
		t.Fatalf("ImportSecret(second): %v", err)
	}

	list, err := (&AccountServer{}).ListAccounts(ctx, &pb.ListAccountsRequest{})
	if err != nil {
		t.Fatalf("ListAccounts: %v", err)
	}
	if list.ActiveAccount != second.Public().Hex() {
		t.Fatalf("active = %q, want the newly added %q", list.ActiveAccount, second.Public().Hex())
	}
}

// TestGenerateIdentitySwitchesActive verifies that generating an identity while
// another account exists makes the generated key active.
func TestGenerateIdentitySwitchesActive(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	first := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: first.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}

	resp, err := (&AccountServer{}).GenerateIdentity(ctx, &pb.GenerateIdentityRequest{})
	if err != nil {
		t.Fatalf("GenerateIdentity: %v", err)
	}

	list, err := (&AccountServer{}).ListAccounts(ctx, &pb.ListAccountsRequest{})
	if err != nil {
		t.Fatalf("ListAccounts: %v", err)
	}
	if list.ActiveAccount != resp.Pubkey {
		t.Fatalf("active = %q, want generated %q", list.ActiveAccount, resp.Pubkey)
	}
}

func TestImportSecretAcceptsNsec(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()

	resp, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{
		Secret: nip19.EncodeNsec(sk),
	})
	if err != nil {
		t.Fatalf("ImportSecret(nsec): %v", err)
	}
	if got, want := resp.Pubkey, sk.Public().Hex(); got != want {
		t.Fatalf("pubkey = %q, want %q", got, want)
	}
}

// TestImportSecretRejectsShortHex guards against accepting a short, hex-like
// string: nostr.SecretKeyFromHex zero-pads anything shorter than 64 chars, so
// "cafe" previously produced a valid (but useless) key and logged the user in.
func TestImportSecretRejectsShortHex(t *testing.T) {
	resetState(t)
	ctx := context.Background()

	for _, secret := range []string{"cafe", "0x12ab", "deadbeef"} {
		if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: secret}); err == nil {
			t.Fatalf("ImportSecret(%q) succeeded, want rejection", secret)
		}
	}

	list, err := (&AccountServer{}).ListAccounts(ctx, &pb.ListAccountsRequest{})
	if err != nil {
		t.Fatalf("ListAccounts: %v", err)
	}
	if len(list.Accounts) != 0 {
		t.Fatalf("accounts = %v, want none", list.Accounts)
	}
}

func TestSelectAccountRejectsUnknown(t *testing.T) {
	resetState(t)
	_, err := (&AccountServer{}).SelectAccount(context.Background(), &pb.SelectAccountRequest{
		Pubkey: nostr.Generate().Public().Hex(),
	})
	if !errors.Is(err, client.ErrNoAccount) {
		t.Fatalf("err = %v, want ErrNoAccount", err)
	}
}

func TestExportSecretRoundTrips(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}

	resp, err := (&AccountServer{}).ExportSecret(ctx, &pb.ExportSecretRequest{Pubkey: sk.Public().Hex()})
	if err != nil {
		t.Fatalf("ExportSecret: %v", err)
	}
	if !strings.HasPrefix(resp.Nsec, "nsec1") {
		t.Fatalf("nsec = %q, want an nsec bech32 string", resp.Nsec)
	}
	_, value, err := nip19.Decode(resp.Nsec)
	if err != nil {
		t.Fatalf("decode nsec: %v", err)
	}
	got, ok := value.(nostr.SecretKey)
	if !ok || got != sk {
		t.Fatalf("decoded secret does not match the imported key")
	}

	// Unknown accounts have no secret to export.
	if _, err := (&AccountServer{}).ExportSecret(ctx, &pb.ExportSecretRequest{
		Pubkey: nostr.Generate().Public().Hex(),
	}); !errors.Is(err, client.ErrNoAccount) {
		t.Fatalf("err = %v, want ErrNoAccount", err)
	}
}

func TestExportSecretRejectsExternalAccount(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	if _, err := (&AppServer{}).Initialize(ctx, &pb.InitializeRequest{}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	pk := nostr.Generate().Public()
	if _, err := (&AccountServer{}).LoginNip07(ctx, &pb.LoginNip07Request{Pubkey: pk.Hex()}); err != nil {
		t.Fatalf("LoginNip07: %v", err)
	}
	if _, err := (&AccountServer{}).ExportSecret(ctx, &pb.ExportSecretRequest{Pubkey: pk.Hex()}); !errors.Is(err, client.ErrExternalSigner) {
		t.Fatalf("err = %v, want ErrExternalSigner", err)
	}
}

func TestEncodeNpubRendersShareString(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}

	resp, err := (&AccountServer{}).EncodeNpub(ctx, &pb.EncodeNpubRequest{Pubkey: sk.Public().Hex()})
	if err != nil {
		t.Fatalf("EncodeNpub: %v", err)
	}
	if !strings.HasPrefix(resp.Npub, "npub1") {
		t.Fatalf("npub = %q, want an npub bech32 string", resp.Npub)
	}
	_, value, err := nip19.Decode(resp.Npub)
	if err != nil {
		t.Fatalf("decode npub: %v", err)
	}
	got, ok := value.(nostr.PubKey)
	if !ok || got != sk.Public() {
		t.Fatalf("decoded npub does not match the account key")
	}

	// An external (NIP-07) account has no local secret, but its public key
	// still encodes: sharing a profile never touches a secret.
	if _, err := (&AppServer{}).Initialize(ctx, &pb.InitializeRequest{}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	external := nostr.Generate().Public()
	if _, err := (&AccountServer{}).LoginNip07(ctx, &pb.LoginNip07Request{Pubkey: external.Hex()}); err != nil {
		t.Fatalf("LoginNip07: %v", err)
	}
	externalResp, err := (&AccountServer{}).EncodeNpub(ctx, &pb.EncodeNpubRequest{Pubkey: external.Hex()})
	if err != nil {
		t.Fatalf("EncodeNpub(external): %v", err)
	}
	if externalResp.Npub == "" {
		t.Fatalf("external npub is empty")
	}

	// A malformed key is rejected.
	if _, err := (&AccountServer{}).EncodeNpub(ctx, &pb.EncodeNpubRequest{Pubkey: "not-hex"}); err == nil {
		t.Fatalf("EncodeNpub(invalid) = nil error, want failure")
	}
}

func TestDeleteAccountRemovesKey(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	// Give the account a community so deletion exercises session teardown.
	if _, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"}); err != nil {
		t.Fatalf("Create community: %v", err)
	}

	resp, err := (&AccountServer{}).DeleteAccount(ctx, &pb.DeleteAccountRequest{Pubkey: sk.Public().Hex()})
	if err != nil {
		t.Fatalf("DeleteAccount: %v", err)
	}
	if len(resp.Accounts) != 0 || resp.ActiveAccount != "" {
		t.Fatalf("accounts = %#v active = %q, want none", resp.Accounts, resp.ActiveAccount)
	}
	if _, err := (&AccountServer{}).ExportSecret(ctx, &pb.ExportSecretRequest{Pubkey: sk.Public().Hex()}); !errors.Is(err, client.ErrNoAccount) {
		t.Fatalf("export after delete = %v, want ErrNoAccount", err)
	}
	// Deleting again reports the account is gone.
	if _, err := (&AccountServer{}).DeleteAccount(ctx, &pb.DeleteAccountRequest{Pubkey: sk.Public().Hex()}); !errors.Is(err, client.ErrNoAccount) {
		t.Fatalf("second delete = %v, want ErrNoAccount", err)
	}
}

// TestLogoutAccountKeepsCommunity proves logout is non-destructive: it drops the
// credential but leaves the community data in the store, so importing the same
// key again restores the membership. Delete, by contrast, forgets it.
func TestLogoutAccountKeepsCommunity(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}

	resp, err := (&AccountServer{}).LogoutAccount(ctx, &pb.LogoutAccountRequest{Pubkey: sk.Public().Hex()})
	if err != nil {
		t.Fatalf("LogoutAccount: %v", err)
	}
	if len(resp.Accounts) != 0 || resp.ActiveAccount != "" {
		t.Fatalf("accounts = %#v active = %q, want none", resp.Accounts, resp.ActiveAccount)
	}
	// The credential is gone, so a restart would not re-register the account...
	if _, err := (&AccountServer{}).ExportSecret(ctx, &pb.ExportSecretRequest{Pubkey: sk.Public().Hex()}); !errors.Is(err, client.ErrNoAccount) {
		t.Fatalf("export after logout = %v, want ErrNoAccount", err)
	}
	// ...but the community data was kept, so logging back in restores it.
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("re-import: %v", err)
	}
	list, err := (&CommunityServer{}).List(ctx, &pb.ListCommunitiesRequest{})
	if err != nil {
		t.Fatalf("List after re-login: %v", err)
	}
	if len(list.Communities) != 1 || list.Communities[0].Id != created.Community.Id {
		t.Fatalf("communities after re-login = %#v, want the kept one", list.Communities)
	}
}

func TestCreateThenListCommunity(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}

	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if len(created.Community.Id) != 64 {
		t.Fatalf("community id = %q", created.Community.Id)
	}
	if created.Community.Account != sk.Public().Hex() {
		t.Fatalf("account = %q", created.Community.Account)
	}

	list, err := (&CommunityServer{}).List(ctx, &pb.ListCommunitiesRequest{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list.Communities) != 1 {
		t.Fatalf("communities = %d, want 1", len(list.Communities))
	}
	if list.Communities[0].Id != created.Community.Id {
		t.Fatalf("listed id = %q, want %q", list.Communities[0].Id, created.Community.Id)
	}
}

// TestListServesPersistedRailSnapshot covers the fast-paint path: List persists
// a rail snapshot that the next launch serves without folding, and a mutation
// (create) invalidates it so the following List is exact.
func TestListServesPersistedRailSnapshot(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	if _, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "A"}); err != nil {
		t.Fatalf("Create A: %v", err)
	}
	first, err := (&CommunityServer{}).List(ctx, &pb.ListCommunitiesRequest{})
	if err != nil || len(first.Communities) != 1 {
		t.Fatalf("first List = %d (err %v), want 1", len(first.Communities), err)
	}
	if cached, ok := loadRailSnapshot(ctx, sk.Public()); !ok || len(cached) != 1 {
		t.Fatalf("snapshot = %v (ok %v), want 1", cached, ok)
	}

	// A second community invalidates the snapshot, so the next List recomputes.
	if _, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "B"}); err != nil {
		t.Fatalf("Create B: %v", err)
	}
	second, err := (&CommunityServer{}).List(ctx, &pb.ListCommunitiesRequest{})
	if err != nil || len(second.Communities) != 2 {
		t.Fatalf("second List = %d (err %v), want 2", len(second.Communities), err)
	}
	// The recomputed rail is now served from the snapshot.
	if cached, ok := loadRailSnapshot(ctx, sk.Public()); !ok || len(cached) != 2 {
		t.Fatalf("snapshot = %v (ok %v), want 2", cached, ok)
	}
}

// TestMergeRailSnapshotKeepsPersistedFields guards the cheap rail reconcile:
// buildRail(fold=false) reads only seeded/persisted metadata, so a community
// whose icon was folded in an earlier run must keep it from the previous
// snapshot instead of blanking until the metadata sync folds it again.
func TestMergeRailSnapshotKeepsPersistedFields(t *testing.T) {
	prev := []*pb.CommunityInfo{{
		Id:                "c1",
		Name:              "Soapbox",
		Description:       "desc",
		Relays:            []string{"wss://r"},
		MessageExpiration: 60,
		Icon:              &pb.MediaPointer{Url: "icon"},
		Banner:            &pb.MediaPointer{Url: "banner"},
	}}
	// A fold-less reconcile only has the seeded name.
	cur := []*pb.CommunityInfo{{Id: "c1", Name: "Soapbox"}}
	out := mergeRailSnapshot(prev, cur)
	if out[0].Icon == nil || out[0].Icon.Url != "icon" {
		t.Fatalf("icon not carried over: %+v", out[0].Icon)
	}
	if out[0].Banner == nil || out[0].Description != "desc" ||
		out[0].MessageExpiration != 60 || len(out[0].Relays) != 1 {
		t.Fatalf("fields not carried over: %+v", out[0])
	}

	// A freshly folded entry must win over the previous values.
	fresh := []*pb.CommunityInfo{{Id: "c1", Name: "Fresh", Icon: &pb.MediaPointer{Url: "new"}}}
	out = mergeRailSnapshot(prev, fresh)
	if out[0].Name != "Fresh" || out[0].Icon.Url != "new" {
		t.Fatalf("fresh values overwritten: %+v", out[0])
	}
}

// TestMediaCacheEvictsOldest covers the persisted media cache bound: it keeps
// only the newest entries within the byte cap so chat attachments cannot grow
// the store without limit.
func TestMediaCacheEvictsOldest(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	bytesCap, entriesCap := mediaCacheMaxBytes, mediaCacheMaxEntries
	mediaCacheMaxBytes = 10
	mediaCacheMaxEntries = 2
	defer func() { mediaCacheMaxBytes, mediaCacheMaxEntries = bytesCap, entriesCap }()

	storeCachedMedia(ctx, "concord/media/a", []byte("1234"))
	storeCachedMedia(ctx, "concord/media/b", []byte("5678"))
	storeCachedMedia(ctx, "concord/media/c", []byte("90ab"))

	if _, ok, _ := state.store.Blob(ctx, "concord/media/a"); ok {
		t.Fatalf("oldest media blob should have been evicted")
	}
	for _, key := range []string{"concord/media/b", "concord/media/c"} {
		if _, ok, _ := state.store.Blob(ctx, key); !ok {
			t.Fatalf("%s should be present after eviction", key)
		}
	}
}

// TestListServesPersistedChannelSnapshot covers the channel-list fast-paint
// path: List persists a snapshot the next launch serves without folding, and a
// mutation (create channel) invalidates it so the following List is exact.
func TestListServesPersistedChannelSnapshot(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	community := created.Community.Id
	cid, err := parseHex32(community)
	if err != nil {
		t.Fatalf("parseHex32: %v", err)
	}
	if _, err := (&ChannelServer{}).Create(ctx, &pb.CreateChannelRequest{Community: community, Name: "general"}); err != nil {
		t.Fatalf("Create channel: %v", err)
	}
	first, err := (&ChannelServer{}).List(ctx, &pb.ListChannelsRequest{Community: community})
	if err != nil || len(first.Channels) != 1 {
		t.Fatalf("first List = %d (err %v), want 1", len(first.Channels), err)
	}
	if cached, _, ok := loadChannelSnapshot(ctx, sk.Public(), cid); !ok || len(cached) != 1 {
		t.Fatalf("snapshot = %v (ok %v), want 1", cached, ok)
	}

	// A second channel invalidates the snapshot, so the next List recomputes.
	if _, err := (&ChannelServer{}).Create(ctx, &pb.CreateChannelRequest{Community: community, Name: "random"}); err != nil {
		t.Fatalf("Create second channel: %v", err)
	}
	second, err := (&ChannelServer{}).List(ctx, &pb.ListChannelsRequest{Community: community})
	if err != nil || len(second.Channels) != 2 {
		t.Fatalf("second List = %d (err %v), want 2", len(second.Channels), err)
	}
	if cached, _, ok := loadChannelSnapshot(ctx, sk.Public(), cid); !ok || len(cached) != 2 {
		t.Fatalf("snapshot = %v (ok %v), want 2", cached, ok)
	}
}

func TestCreateCommunityUsesRequestRelays(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}

	// A caller-provided relay set is stored on the new community, so the
	// genesis metadata (and the session) advertise it.
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{
		Name:   "Relayed",
		Relays: []string{"wss://community.example"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if len(created.Community.Relays) != 1 || created.Community.Relays[0] != "wss://community.example" {
		t.Fatalf("community relays = %v", created.Community.Relays)
	}
}

func TestLeaveCommunityRemovesSession(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := (&CommunityServer{}).Leave(ctx, &pb.LeaveCommunityRequest{
		Community: created.Community.Id,
	}); err != nil {
		t.Fatalf("Leave: %v", err)
	}
	list, err := (&CommunityServer{}).List(ctx, &pb.ListCommunitiesRequest{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list.Communities) != 0 {
		t.Fatalf("communities = %d, want 0 after leave", len(list.Communities))
	}
}

// TestListHidesLeftCommunityFromStaleSnapshot covers the reappearance race: a
// rail snapshot written around the leave (an in-flight reconcile) must not
// resurrect a community this device left. The engine refuses to reopen it, so
// List hides it too.
func TestListHidesLeftCommunityFromStaleSnapshot(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	account := sk.Public()

	if _, err := (&CommunityServer{}).Leave(ctx, &pb.LeaveCommunityRequest{
		Community: created.Community.Id,
	}); err != nil {
		t.Fatalf("Leave: %v", err)
	}

	// Simulate a snapshot written around the leave (the invalidate raced an
	// in-flight reconcile): it still lists the left community.
	persistRailSnapshot(ctx, account, []*pb.CommunityInfo{{
		Id:      created.Community.Id,
		Account: account.Hex(),
	}})

	list, err := (&CommunityServer{}).List(ctx, &pb.ListCommunitiesRequest{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list.Communities) != 0 {
		t.Fatalf("communities = %d, want 0 (left community hidden)", len(list.Communities))
	}
}

func TestChannelAndMessageFlow(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	community := created.Community.Id

	channel, err := (&ChannelServer{}).Create(ctx, &pb.CreateChannelRequest{
		Community: community,
		Name:      "general",
	})
	if err != nil {
		t.Fatalf("Create channel: %v", err)
	}

	list, err := (&ChannelServer{}).List(ctx, &pb.ListChannelsRequest{Community: community})
	if err != nil {
		t.Fatalf("List channels: %v", err)
	}
	if len(list.Channels) != 1 || list.Channels[0].Id != channel.Channel.Id {
		t.Fatalf("channels = %#v, want the created one", list.Channels)
	}

	sent, err := (&MessageServer{}).Send(ctx, &pb.SendMessageRequest{
		Community: community,
		Channel:   channel.Channel.Id,
		Text:      "hello",
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	// The send result must carry the rumor id so the frontend can dedupe it
	// against the same message arriving on the event stream.
	if len(sent.Message.Id) != 64 {
		t.Fatalf("send result id = %q, want a 32-byte hex rumor id", sent.Message.Id)
	}

	history, err := (&MessageServer{}).History(ctx, &pb.HistoryRequest{
		Community: community,
		Channel:   channel.Channel.Id,
	})
	if err != nil {
		t.Fatalf("History: %v", err)
	}
	if len(history.Messages) != 1 || history.Messages[0].Content != "hello" {
		t.Fatalf("history = %#v", history.Messages)
	}

	// The list carries the newest stored message time so the UI can badge the
	// channel unread without backfilled MessageEvents (GUI-26). It must match
	// the newest History timestamp, which is what the UI stores as the read
	// marker when the user opens the channel.
	list, err = (&ChannelServer{}).List(ctx, &pb.ListChannelsRequest{Community: community})
	if err != nil {
		t.Fatalf("List after send: %v", err)
	}
	if list.Channels[0].LastMessageAt == 0 {
		t.Fatalf("LastMessageAt = 0, want the sent message's time")
	}
	if newest := history.Messages[len(history.Messages)-1].At; list.Channels[0].LastMessageAt != newest {
		t.Fatalf("LastMessageAt = %d, History newest = %d", list.Channels[0].LastMessageAt, newest)
	}
}

// TestListCommunityUnread covers the rail's store-derived unread snapshot
// (GUI-54): a community is unread while its newest chat message is newer than
// the persisted read marker, and clears once the marker catches up.
func TestListCommunityUnread(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	communityID := created.Community.Id

	// A community never opened on this client is unread even before any message
	// is stored locally: a fresh install (empty store) or a Community List
	// restore must flag every community on the rail.
	list, err := (&CommunityServer{}).List(ctx, &pb.ListCommunitiesRequest{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list.Communities) != 1 || !list.Communities[0].Unread {
		t.Fatalf("fresh Unread = %#v, want true before the community is opened", list.Communities)
	}

	channel, err := (&ChannelServer{}).Create(ctx, &pb.CreateChannelRequest{
		Community: communityID,
		Name:      "general",
	})
	if err != nil {
		t.Fatalf("Create channel: %v", err)
	}

	// Opening the community marks it read, so with no messages it is no longer
	// unread even though no channel marker exists.
	if _, err := (&ChannelServer{}).List(ctx, &pb.ListChannelsRequest{Community: communityID}); err != nil {
		t.Fatalf("List channels (open): %v", err)
	}
	list, err = (&CommunityServer{}).List(ctx, &pb.ListCommunitiesRequest{})
	if err != nil {
		t.Fatalf("List after open: %v", err)
	}
	if list.Communities[0].Unread {
		t.Fatalf("Unread = true, want false after the community is opened with no messages")
	}

	sent, err := (&MessageServer{}).Send(ctx, &pb.SendMessageRequest{
		Community: communityID,
		Channel:   channel.Channel.Id,
		Text:      "hello",
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}

	list, err = (&CommunityServer{}).List(ctx, &pb.ListCommunitiesRequest{})
	if err != nil {
		t.Fatalf("List after send: %v", err)
	}
	if !list.Communities[0].Unread {
		t.Fatalf("Unread = false, want true after a new message")
	}

	// Marking the channel read up to the newest message clears the flag.
	if _, err := (&AppServer{}).SetReadMarker(ctx, &pb.SetReadMarkerRequest{
		Community: communityID,
		Channel:   channel.Channel.Id,
		At:        uint64(sent.Message.At),
	}); err != nil {
		t.Fatalf("SetReadMarker: %v", err)
	}
	list, err = (&CommunityServer{}).List(ctx, &pb.ListCommunitiesRequest{})
	if err != nil {
		t.Fatalf("List after read: %v", err)
	}
	if list.Communities[0].Unread {
		t.Fatalf("Unread = true, want false after the read marker covers the message")
	}
}

// TestThreadSubscriptionHandlers covers following/unfollowing a thread and its
// read marker, and that the followed set is persisted.
func TestThreadSubscriptionHandlers(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Follows"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	community := created.Community.Id
	channel, err := (&ChannelServer{}).Create(ctx, &pb.CreateChannelRequest{Community: community, Name: "general"})
	if err != nil {
		t.Fatalf("Create channel: %v", err)
	}
	channelID := channel.Channel.Id
	root := strings.Repeat("a", 64)

	if _, err := (&AppServer{}).SubscribeThread(ctx, &pb.SubscribeThreadRequest{
		Subscription: &pb.ThreadSubscription{
			Community:  community,
			Channel:    channelID,
			Root:       root,
			RootAuthor: sk.Public().Hex(),
			Title:      "hello thread",
			RootAt:     1000,
		},
	}); err != nil {
		t.Fatalf("SubscribeThread: %v", err)
	}
	key := threadSubKey(community, channelID, root)
	got, ok := state.threadSubsSnapshot()[key]
	if !ok || got.Title != "hello thread" || got.ReadAt != 0 {
		t.Fatalf("subs = %#v", state.threadSubsSnapshot())
	}

	if _, err := (&AppServer{}).SetThreadReadMarker(ctx, &pb.SetThreadReadMarkerRequest{
		Community: community,
		Channel:   channelID,
		Root:      root,
		At:        2000,
	}); err != nil {
		t.Fatalf("SetThreadReadMarker: %v", err)
	}
	if got := state.threadSubsSnapshot()[key].ReadAt; got != 2000 {
		t.Fatalf("read marker = %d, want 2000", got)
	}
	// A backward marker is ignored.
	if _, err := (&AppServer{}).SetThreadReadMarker(ctx, &pb.SetThreadReadMarkerRequest{
		Community: community,
		Channel:   channelID,
		Root:      root,
		At:        1000,
	}); err != nil {
		t.Fatalf("SetThreadReadMarker (older): %v", err)
	}
	if got := state.threadSubsSnapshot()[key].ReadAt; got != 2000 {
		t.Fatalf("read marker moved back to %d", got)
	}

	if _, err := (&AppServer{}).UnsubscribeThread(ctx, &pb.UnsubscribeThreadRequest{
		Community: community,
		Channel:   channelID,
		Root:      root,
	}); err != nil {
		t.Fatalf("UnsubscribeThread: %v", err)
	}
	if _, ok := state.threadSubsSnapshot()[key]; ok {
		t.Fatalf("thread still followed after unsubscribe")
	}
}

// TestAllHistoryMergesChannels covers the merged "All messages" feed (GUI-20):
// AllHistory returns the newest messages across every channel, each tagged
// with its channel.
func TestAllHistoryMergesChannels(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	community := created.Community.Id
	first, err := (&ChannelServer{}).Create(ctx, &pb.CreateChannelRequest{Community: community, Name: "general"})
	if err != nil {
		t.Fatalf("Create first channel: %v", err)
	}
	second, err := (&ChannelServer{}).Create(ctx, &pb.CreateChannelRequest{Community: community, Name: "random"})
	if err != nil {
		t.Fatalf("Create second channel: %v", err)
	}
	for _, message := range []struct{ channel, text string }{
		{first.Channel.Id, "one"},
		{second.Channel.Id, "two"},
	} {
		if _, err := (&MessageServer{}).Send(ctx, &pb.SendMessageRequest{
			Community: community,
			Channel:   message.channel,
			Text:      message.text,
		}); err != nil {
			t.Fatalf("Send %q: %v", message.text, err)
		}
	}
	all, err := (&MessageServer{}).AllHistory(ctx, &pb.AllHistoryRequest{Community: community, Limit: 10})
	if err != nil {
		t.Fatalf("AllHistory: %v", err)
	}
	if len(all.Messages) != 2 {
		t.Fatalf("AllHistory = %d messages, want 2", len(all.Messages))
	}
	seen := map[string]string{}
	for _, message := range all.Messages {
		seen[message.Content] = message.Channel
	}
	if seen["one"] != first.Channel.Id || seen["two"] != second.Channel.Id {
		t.Fatalf("AllHistory channel tags wrong: %#v", seen)
	}
}

// TestPinsRoundTrip pins a sent message, lists it, and unpins it through the
// PinsService handlers (CORD-04 §7).
func TestPinsRoundTrip(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Pins"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	community := created.Community.Id
	channel, err := (&ChannelServer{}).Create(ctx, &pb.CreateChannelRequest{
		Community: community,
		Name:      "general",
	})
	if err != nil {
		t.Fatalf("Create channel: %v", err)
	}
	sent, err := (&MessageServer{}).Send(ctx, &pb.SendMessageRequest{
		Community: community,
		Channel:   channel.Channel.Id,
		Text:      "pin me",
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}

	server := &PinsServer{}
	list, err := server.List(ctx, &pb.ListPinsRequest{Community: community, Channel: channel.Channel.Id})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list.Messages) != 0 {
		t.Fatalf("pins = %#v, want empty", list.Messages)
	}

	if _, err := server.Pin(ctx, &pb.PinMessageRequest{
		Community: community,
		Channel:   channel.Channel.Id,
		Message:   sent.Message.Id,
	}); err != nil {
		t.Fatalf("Pin: %v", err)
	}
	list, err = server.List(ctx, &pb.ListPinsRequest{Community: community, Channel: channel.Channel.Id})
	if err != nil {
		t.Fatalf("List after pin: %v", err)
	}
	if len(list.Messages) != 1 || list.Messages[0].Content != "pin me" || list.Messages[0].Id != sent.Message.Id {
		t.Fatalf("pins = %#v", list.Messages)
	}

	if _, err := server.Unpin(ctx, &pb.UnpinMessageRequest{
		Community: community,
		Channel:   channel.Channel.Id,
		Message:   sent.Message.Id,
	}); err != nil {
		t.Fatalf("Unpin: %v", err)
	}
	list, err = server.List(ctx, &pb.ListPinsRequest{Community: community, Channel: channel.Channel.Id})
	if err != nil {
		t.Fatalf("List after unpin: %v", err)
	}
	if len(list.Messages) != 0 {
		t.Fatalf("pins after unpin = %#v, want empty", list.Messages)
	}
}

func TestEmptyChannelListDoesNotRestartAutoSync(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Empty"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	community := created.Community.Id
	id, err := parseHex32(community)
	if err != nil {
		t.Fatalf("parseHex32: %v", err)
	}

	// The first empty List starts the recovery sync and records when.
	if _, err := (&ChannelServer{}).List(ctx, &pb.ListChannelsRequest{Community: community}); err != nil {
		t.Fatalf("List: %v", err)
	}
	waitAutoSyncIdle(t, id)
	state.mu.Lock()
	first := state.sessionAutoSyncedAt[id]
	state.mu.Unlock()
	if first.IsZero() {
		t.Fatal("empty List did not start the recovery sync")
	}

	// A second empty List inside the cooldown must not start another sync: the
	// resulting Sync event would reload the UI, which calls List again, and the
	// loop saturates the RPC channel on Web (GUI-27).
	if _, err := (&ChannelServer{}).List(ctx, &pb.ListChannelsRequest{Community: community}); err != nil {
		t.Fatalf("List: %v", err)
	}
	waitAutoSyncIdle(t, id)
	state.mu.Lock()
	second := state.sessionAutoSyncedAt[id]
	state.mu.Unlock()
	if !second.Equal(first) {
		t.Fatal("second empty List restarted the auto-sync within the cooldown")
	}

	// Recovery still works once the cooldown has elapsed.
	state.mu.Lock()
	state.sessionAutoSyncedAt[id] = time.Now().Add(-2 * sessionAutoSyncInterval)
	state.mu.Unlock()
	if _, err := (&ChannelServer{}).List(ctx, &pb.ListChannelsRequest{Community: community}); err != nil {
		t.Fatalf("List: %v", err)
	}
	waitAutoSyncIdle(t, id)
	state.mu.Lock()
	third := state.sessionAutoSyncedAt[id]
	state.mu.Unlock()
	if !third.After(second) {
		t.Fatal("List after the cooldown did not restart the recovery sync")
	}
}

// waitAutoSyncIdle blocks until the background recovery sync for a community
// has finished, so the cooldown assertions are not racing its goroutine.
func waitAutoSyncIdle(t *testing.T, id [32]byte) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		state.mu.Lock()
		busy := state.syncingSessions[id]
		state.mu.Unlock()
		if !busy {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("background recovery sync did not finish")
}

func TestCommunityInfoIncludesMediaPointers(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	communityID := created.Community.Id

	_, session, err := state.session(ctx, communityID)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	icon := &community.MediaPointer{URL: "https://blob.example/i", Key: "aa", Nonce: "bb", Hash: "cc"}
	banner := &community.MediaPointer{URL: "https://blob.example/b", Key: "dd", Nonce: "ee", Hash: "ff"}
	if err := session.SetMetadata(ctx, community.Metadata{
		Name:   "Test",
		Icon:   icon,
		Banner: banner,
	}, state.engine.Now()); err != nil {
		t.Fatalf("SetMetadata: %v", err)
	}

	list, err := (&CommunityServer{}).List(ctx, &pb.ListCommunitiesRequest{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	var got *pb.CommunityInfo
	for _, info := range list.Communities {
		if info.Id == communityID {
			got = info
		}
	}
	if got == nil {
		t.Fatalf("community %s not in list", communityID)
	}
	if got.Icon == nil || got.Icon.Url != "https://blob.example/i" || got.Icon.Key != "aa" {
		t.Fatalf("icon = %+v", got.Icon)
	}
	if got.Banner == nil || got.Banner.Url != "https://blob.example/b" || got.Banner.Hash != "ff" {
		t.Fatalf("banner = %+v", got.Banner)
	}
}

func TestListQueuesMetadataSyncForUnfoldedCommunities(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	id, err := parseHex32(created.Community.Id)
	if err != nil {
		t.Fatalf("parseHex32: %v", err)
	}

	// The rail List must notice the missing metadata and queue a background
	// state sync, so the community icon can appear without opening it (GUI-47).
	if _, err := (&CommunityServer{}).List(ctx, &pb.ListCommunitiesRequest{}); err != nil {
		t.Fatalf("List: %v", err)
	}
	waitMetadataSyncIdle(t)
	state.mu.Lock()
	first := state.metadataSyncedAt[id]
	state.mu.Unlock()
	if first.IsZero() {
		t.Fatal("List did not start a metadata sync for a community without an icon")
	}

	// A second List inside the cooldown must not restart it: the Ready event a
	// finished sync emits reloads the rail, which calls List again (GUI-47).
	if _, err := (&CommunityServer{}).List(ctx, &pb.ListCommunitiesRequest{}); err != nil {
		t.Fatalf("List: %v", err)
	}
	waitMetadataSyncIdle(t)
	state.mu.Lock()
	second := state.metadataSyncedAt[id]
	state.mu.Unlock()
	if !second.Equal(first) {
		t.Fatal("second List restarted the metadata sync within the cooldown")
	}
}

func TestListSkipsMetadataSyncOnceIconFolded(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	communityID := created.Community.Id
	id, err := parseHex32(communityID)
	if err != nil {
		t.Fatalf("parseHex32: %v", err)
	}
	_, session, err := state.session(ctx, communityID)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	if err := session.SetMetadata(ctx, community.Metadata{
		Name: "Test",
		Icon: &community.MediaPointer{URL: "https://blob.example/i", Key: "aa", Nonce: "bb", Hash: "cc"},
	}, state.engine.Now()); err != nil {
		t.Fatalf("SetMetadata: %v", err)
	}

	if _, err := (&CommunityServer{}).List(ctx, &pb.ListCommunitiesRequest{}); err != nil {
		t.Fatalf("List: %v", err)
	}
	state.mu.Lock()
	_, queued := state.metadataSyncedAt[id]
	state.mu.Unlock()
	if queued {
		t.Fatal("List started a metadata sync even though the icon was already folded")
	}
}

// waitMetadataSyncIdle blocks until the metadata sync worker has drained, so
// the cooldown assertions are not racing its goroutine.
func waitMetadataSyncIdle(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		state.mu.Lock()
		busy := state.metadataSyncing
		state.mu.Unlock()
		if !busy {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("metadata sync did not finish")
}

func TestHistoryPaginationAndReadMarker(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	community := created.Community.Id
	channel, err := (&ChannelServer{}).Create(ctx, &pb.CreateChannelRequest{
		Community: community,
		Name:      "general",
	})
	if err != nil {
		t.Fatalf("Create channel: %v", err)
	}
	server := &MessageServer{}
	for _, text := range []string{"one", "two", "three"} {
		if _, err := server.Send(ctx, &pb.SendMessageRequest{
			Community: community,
			Channel:   channel.Channel.Id,
			Text:      text,
		}); err != nil {
			t.Fatalf("Send %q: %v", text, err)
		}
	}

	first, err := server.History(ctx, &pb.HistoryRequest{
		Community: community,
		Channel:   channel.Channel.Id,
		Limit:     2,
	})
	if err != nil {
		t.Fatalf("History page 1: %v", err)
	}
	if len(first.Messages) != 2 || !first.More {
		t.Fatalf("first page = %d messages, more=%v; want 2, true", len(first.Messages), first.More)
	}
	oldest := first.Messages[0]
	older, err := server.History(ctx, &pb.HistoryRequest{
		Community: community,
		Channel:   channel.Channel.Id,
		BeforeAt:  oldest.At,
		BeforeId:  oldest.Id,
	})
	if err != nil {
		t.Fatalf("History page 2: %v", err)
	}
	if len(older.Messages) != 1 || older.More {
		t.Fatalf("older page = %d messages, more=%v; want 1, false", len(older.Messages), older.More)
	}

	// Read markers advance monotonically and surface through Initialize.
	at := first.Messages[len(first.Messages)-1].At
	if _, err := (&AppServer{}).SetReadMarker(ctx, &pb.SetReadMarkerRequest{
		Community: community,
		Channel:   channel.Channel.Id,
		At:        at,
	}); err != nil {
		t.Fatalf("SetReadMarker: %v", err)
	}
	if _, err := (&AppServer{}).SetReadMarker(ctx, &pb.SetReadMarkerRequest{
		Community: community,
		Channel:   channel.Channel.Id,
		At:        at - 1,
	}); err != nil {
		t.Fatalf("SetReadMarker (older): %v", err)
	}
	resp, err := (&AppServer{}).Initialize(ctx, &pb.InitializeRequest{})
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	found := false
	for _, marker := range resp.ReadMarkers {
		if marker.Community == community && marker.Channel == channel.Channel.Id {
			found = true
			if marker.At != at {
				t.Fatalf("read marker = %d, want %d (must not move backward)", marker.At, at)
			}
		}
	}
	if !found {
		t.Fatalf("read markers = %#v, want %s/%s", resp.ReadMarkers, community, channel.Channel.Id)
	}
}

func TestEventToProtoMessage(t *testing.T) {
	author := nostr.Generate().Public()
	community := [32]byte{1}
	event := client.MessageEvent{
		Community: community,
		Channel:   [32]byte{2},
		Author:    author,
		Content:   "hi",
		At:        1234,
	}
	if got, scoped := eventCommunity(event); !scoped || got != community {
		t.Fatalf("eventCommunity = %v, %v; want %v, true", got, scoped, community)
	}
	message := eventToProto(event).GetMessage()
	if message == nil || message.Content != "hi" || message.Author != author.Hex() {
		t.Fatalf("message = %#v", message)
	}
}

// TestEventToProtoProfiles maps the global profile-refresh event and confirms
// it is not community-scoped, so a community-filtered subscriber still gets it.
func TestEventToProtoProfiles(t *testing.T) {
	author := nostr.Generate().Public()
	event := client.ProfilesEvent{PubKeys: []nostr.PubKey{author}}
	if got, scoped := eventCommunity(event); scoped {
		t.Fatalf("eventCommunity scoped = true, want false (global), community = %v", got)
	}
	profiles := eventToProto(event).GetProfiles()
	if profiles == nil || len(profiles.Pubkeys) != 1 || profiles.Pubkeys[0] != author.Hex() {
		t.Fatalf("profiles proto = %#v", profiles)
	}
}

func TestChannelUpdateAndDelete(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	community := created.Community.Id

	channel, err := (&ChannelServer{}).Create(ctx, &pb.CreateChannelRequest{
		Community: community,
		Name:      "general",
	})
	if err != nil {
		t.Fatalf("Create channel: %v", err)
	}
	updated, err := (&ChannelServer{}).Update(ctx, &pb.UpdateChannelRequest{
		Community: community,
		Channel:   channel.Channel.Id,
		Name:      "renamed",
	})
	if err != nil {
		t.Fatalf("Update channel: %v", err)
	}
	if updated.Channel.Name != "renamed" {
		t.Fatalf("updated name = %q", updated.Channel.Name)
	}
	if _, err := (&ChannelServer{}).Delete(ctx, &pb.DeleteChannelRequest{
		Community: community,
		Channel:   channel.Channel.Id,
	}); err != nil {
		t.Fatalf("Delete channel: %v", err)
	}
}

func TestSettingsPersistAndRelayRebuild(t *testing.T) {
	st := resetState(t)
	ctx := context.Background()

	if _, err := (&AppServer{}).Initialize(ctx, &pb.InitializeRequest{
		Relays: []string{"wss://a.example"},
	}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if got := state.getSettings(); len(got.Relays) != 1 || got.Relays[0] != "wss://a.example" {
		t.Fatalf("settings after initialize = %#v", got)
	}
	if persisted, err := loadSettings(ctx, st); err != nil || len(persisted.Relays) != 1 {
		t.Fatalf("persisted settings = %#v (err %v)", persisted, err)
	}

	// The engine must exist before a relay change can rebuild it.
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	if _, err := (&AppServer{}).SetSettings(ctx, &pb.SetSettingsRequest{
		Settings: &pb.Settings{
			Relays:      []string{"wss://b.example"},
			InboxRelays: []string{"wss://in.example"},
			DmRelays:    []string{"wss://dm.example"},
			Theme:       "dark",
			Locale:      "ja",
			Broker:      "  https://broker.example  ",
		},
	}); err != nil {
		t.Fatalf("SetSettings: %v", err)
	}
	got := state.getSettings()
	if got.Theme != "dark" || got.Locale != "ja" ||
		len(got.Relays) != 1 || got.Relays[0] != "wss://b.example" ||
		len(got.InboxRelays) != 1 || got.InboxRelays[0] != "wss://in.example" ||
		len(got.DmRelays) != 1 || got.DmRelays[0] != "wss://dm.example" ||
		got.Broker != "https://broker.example" {
		t.Fatalf("settings after update = %#v", got)
	}
	persisted, err := loadSettings(ctx, st)
	if err != nil || persisted.Theme != "dark" || persisted.Locale != "ja" ||
		len(persisted.Relays) != 1 || persisted.Relays[0] != "wss://b.example" ||
		len(persisted.InboxRelays) != 1 || persisted.InboxRelays[0] != "wss://in.example" ||
		len(persisted.DmRelays) != 1 || persisted.DmRelays[0] != "wss://dm.example" ||
		persisted.Broker != "https://broker.example" {
		t.Fatalf("persisted after update = %#v (err %v)", persisted, err)
	}

	// An unknown locale must be coerced to "system" so the frontend never
	// receives a value it cannot map.
	if _, err := (&AppServer{}).SetSettings(ctx, &pb.SetSettingsRequest{
		Settings: &pb.Settings{Relays: []string{"wss://b.example"}, Theme: "dark", Locale: "fr"},
	}); err != nil {
		t.Fatalf("SetSettings (bad locale): %v", err)
	}
	if got := state.getSettings(); got.Locale != "system" {
		t.Fatalf("unknown locale = %q, want system", got.Locale)
	}
}

// TestDmRelaysStayOutOfCommunityRelaySet covers the DM-relay contamination
// regression: the engine's community relay set must not include the DM relays,
// or a dead DM relay stalls every community fetch and subscription.
func TestDmRelaysStayOutOfCommunityRelaySet(t *testing.T) {
	resetState(t)
	ctx := context.Background()

	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	if _, err := (&AppServer{}).SetSettings(ctx, &pb.SetSettingsRequest{
		Settings: &pb.Settings{
			Relays:      []string{"wss://outbox.example"},
			InboxRelays: []string{"wss://inbox.example"},
			DmRelays:    []string{"wss://dm.example"},
		},
	}); err != nil {
		t.Fatalf("SetSettings: %v", err)
	}
	state.mu.Lock()
	engine := state.engine
	state.mu.Unlock()
	if engine == nil {
		t.Fatal("engine missing")
	}
	cfg := engine.Config()
	if slices.Contains(cfg.Relays, "wss://dm.example") {
		t.Fatalf("community relays include the DM relay: %v", cfg.Relays)
	}
	if !slices.Contains(cfg.Relays, "wss://outbox.example") || !slices.Contains(cfg.Relays, "wss://inbox.example") {
		t.Fatalf("community relays = %v, want outbox+inbox", cfg.Relays)
	}
	if !slices.Contains(cfg.DmRelays, "wss://dm.example") {
		t.Fatalf("DM relays = %v, want the DM relay", cfg.DmRelays)
	}
}

func TestLastViewPersists(t *testing.T) {
	st := resetState(t)
	ctx := context.Background()

	resp, err := (&AppServer{}).Initialize(ctx, &pb.InitializeRequest{
		Relays: []string{"wss://a.example"},
	})
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if resp.LastView.GetCommunity() != "" || resp.LastView.GetChannel() != "" {
		t.Fatalf("fresh last view = %#v, want empty", resp.LastView)
	}

	if _, err := (&AppServer{}).SetLastView(ctx, &pb.SetLastViewRequest{
		LastView: &pb.LastView{Community: "com", Channel: "chan"},
	}); err != nil {
		t.Fatalf("SetLastView: %v", err)
	}
	got, err := (&AppServer{}).GetLastView(ctx, &pb.GetLastViewRequest{})
	if err != nil {
		t.Fatalf("GetLastView: %v", err)
	}
	if got.LastView.GetCommunity() != "com" || got.LastView.GetChannel() != "chan" {
		t.Fatalf("last view = %#v", got.LastView)
	}
	persisted, err := loadLastView(ctx, st)
	if err != nil || persisted.Community != "com" || persisted.Channel != "chan" {
		t.Fatalf("persisted last view = %#v (err %v)", persisted, err)
	}
}

func TestLoginNip07RegistersExternalAccount(t *testing.T) {
	st := resetState(t)
	ctx := context.Background()
	if _, err := (&AppServer{}).Initialize(ctx, &pb.InitializeRequest{
		Relays: []string{"wss://a.example"},
	}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	external := nostr.Generate().Public()
	resp, err := (&AccountServer{}).LoginNip07(ctx, &pb.LoginNip07Request{Pubkey: external.Hex()})
	if err != nil {
		t.Fatalf("LoginNip07: %v", err)
	}
	if resp.Pubkey != external.Hex() {
		t.Fatalf("pubkey = %q, want %q", resp.Pubkey, external.Hex())
	}

	accounts, active := state.listAccounts()
	if active != external.Hex() {
		t.Fatalf("active = %q, want %q", active, external.Hex())
	}
	if len(accounts) != 1 || accounts[0] != external.Hex() {
		t.Fatalf("accounts = %#v, want [%s]", accounts, external.Hex())
	}

	persisted, err := loadExternals(ctx, st)
	if err != nil {
		t.Fatalf("loadExternals: %v", err)
	}
	if _, ok := persisted[external]; !ok || len(persisted) != 1 {
		t.Fatalf("persisted externals = %#v", persisted)
	}

	if _, err := (&AccountServer{}).SelectAccount(ctx, &pb.SelectAccountRequest{Pubkey: external.Hex()}); err != nil {
		t.Fatalf("SelectAccount: %v", err)
	}
}

func TestLoginBunkerRejectsInvalidURI(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	for _, uri := range []string{"", "nsec1abc", "bunker://nothex?relay=wss://r", "bunker://" + nostr.Generate().Public().Hex()} {
		if _, err := (&AccountServer{}).LoginBunker(ctx, &pb.LoginBunkerRequest{Uri: uri}); err == nil {
			t.Fatalf("LoginBunker(%q) = nil error, want failure", uri)
		}
	}
}

func TestBunkerAccountPersistsSealedDeviceKey(t *testing.T) {
	st := resetState(t)
	ctx := context.Background()

	deviceKey := nostr.Generate()
	signer := nostr.Generate().Public()
	account := nostr.Generate().Public()
	state.bunkers = map[nostr.PubKey]bunkerAccount{
		account: {
			URI:       "bunker://" + signer.Hex() + "?relay=wss://relay.example",
			Target:    signer,
			Relays:    []string{"wss://relay.example"},
			Secret:    "connect-secret",
			ClientKey: deviceKey,
		},
	}
	if err := state.persistBunkersLocked(ctx); err != nil {
		t.Fatalf("persistBunkersLocked: %v", err)
	}

	reloaded, err := loadBunkers(ctx, st, state.aek)
	if err != nil {
		t.Fatalf("loadBunkers: %v", err)
	}
	got, ok := reloaded[account]
	if !ok {
		t.Fatalf("bunker account not reloaded: %#v", reloaded)
	}
	if got.Target != signer || got.ClientKey != deviceKey || got.Secret != "connect-secret" || got.URI == "" {
		t.Fatalf("reloaded bunker = %#v", got)
	}

	// The device key and connect secret are sealed at rest, never stored in
	// the clear.
	raw, ok, err := st.Blob(ctx, bunkerAccountsKey)
	if err != nil || !ok {
		t.Fatalf("blob: %v ok=%v", err, ok)
	}
	if strings.Contains(string(raw), deviceKey.Hex()) {
		t.Fatalf("device key leaked into the stored blob")
	}
	if strings.Contains(string(raw), "connect-secret") {
		t.Fatalf("connect secret leaked into the stored blob")
	}

	// The account lists and cannot export a secret.
	accounts, _ := state.listAccounts()
	if len(accounts) != 1 || accounts[0] != account.Hex() {
		t.Fatalf("accounts = %#v", accounts)
	}
	if _, err := (&AccountServer{}).ExportSecret(ctx, &pb.ExportSecretRequest{Pubkey: account.Hex()}); !errors.Is(err, client.ErrExternalSigner) {
		t.Fatalf("ExportSecret err = %v, want ErrExternalSigner", err)
	}

	// Deleting it forgets the account and its stored record.
	if _, _, err := state.deleteAccount(ctx, account.Hex()); err != nil {
		t.Fatalf("deleteAccount: %v", err)
	}
	reloaded, err = loadBunkers(ctx, st, state.aek)
	if err != nil {
		t.Fatalf("loadBunkers: %v", err)
	}
	if len(reloaded) != 0 {
		t.Fatalf("bunker records survived deletion: %#v", reloaded)
	}
}

// TestExternalLoginScopesCommunitiesToActiveAccount covers the NIP-07 switch
// bug: the long-lived engine keeps the previous account's sessions when an
// external account is added and made active, so List must return only the active
// account's communities; otherwise the rail still shows the old account's rail.
func TestExternalLoginScopesCommunitiesToActiveAccount(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	if _, err := (&AppServer{}).Initialize(ctx, &pb.InitializeRequest{}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	local := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: local.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{
		Name:           "existing",
		PublishGenesis: false,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// LoginNip07 makes the external account active; it owns no communities, so
	// the local account's community must not appear on its rail.
	external := nostr.Generate().Public()
	if _, err := (&AccountServer{}).LoginNip07(ctx, &pb.LoginNip07Request{Pubkey: external.Hex()}); err != nil {
		t.Fatalf("LoginNip07: %v", err)
	}
	list, err := (&CommunityServer{}).List(ctx, &pb.ListCommunitiesRequest{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list.Communities) != 0 {
		t.Fatalf("external account communities = %#v, want none", list.Communities)
	}

	// Switching back to the local account restores its community.
	if err := state.selectAccount(ctx, local.Public().Hex()); err != nil {
		t.Fatalf("selectAccount: %v", err)
	}
	list, err = (&CommunityServer{}).List(ctx, &pb.ListCommunitiesRequest{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list.Communities) != 1 || list.Communities[0].Id != created.Community.Id {
		t.Fatalf("communities = %#v, want the pre-existing %s", list.Communities, created.Community.Id)
	}
}

func TestAdminRoleUpsertAndList(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	community := created.Community.Id

	// The GUI's Create RPC only publishes genesis when a relay pool is
	// configured; this test uses no pool, so activate Roles v2 explicitly to
	// exercise the vsk 13 role attributes.
	_, session, err := state.session(ctx, community)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	if err := session.ActivateRolesV2(ctx, 1_700_000_000_000); err != nil {
		t.Fatalf("ActivateRolesV2: %v", err)
	}

	const permKick = 1 << 3
	upserted, err := (&AdminServer{}).UpsertRole(ctx, &pb.UpsertRoleRequest{
		Community:   community,
		Name:        "moderator",
		Permissions: permKick,
		Position:    1,
		Rank:        "V",
		Display:     true,
		Mentionable: true,
	})
	if err != nil {
		t.Fatalf("UpsertRole: %v", err)
	}
	if upserted.Role == nil || upserted.Role.Name != "moderator" || upserted.Role.Permissions != permKick {
		t.Fatalf("upserted role = %#v", upserted.Role)
	}
	if upserted.Role.Rank != "V" || !upserted.Role.Display || !upserted.Role.Mentionable {
		t.Fatalf("Roles v2 attributes not preserved on upsert: %#v", upserted.Role)
	}

	roles, err := (&AdminServer{}).Roles(ctx, &pb.RolesRequest{Community: community})
	if err != nil {
		t.Fatalf("Roles: %v", err)
	}
	if len(roles.Roles) != 1 || roles.Roles[0].Id != upserted.Role.Id {
		t.Fatalf("roles = %#v", roles.Roles)
	}
	if roles.Roles[0].Rank != "V" || !roles.Roles[0].Display || !roles.Roles[0].Mentionable {
		t.Fatalf("Roles v2 attributes lost in Roles list: %#v", roles.Roles[0])
	}
}

func TestAdminPermissions(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}

	// The community creator is its owner, so every permission bit is held.
	perms, err := (&AdminServer{}).Permissions(ctx, &pb.PermissionsRequest{
		Community: created.Community.Id,
	})
	if err != nil {
		t.Fatalf("Permissions: %v", err)
	}
	if !perms.Owner || perms.Permissions != ^uint64(0) {
		t.Fatalf("owner permissions = %+v", perms)
	}

	// The owner is exempt from the strict-outrank rule, and CanAct returns only
	// the requested candidate bits.
	const bits = uint64(1<<3 | 1<<4)
	target := nostr.Generate().Public()
	canAct, err := (&AdminServer{}).CanAct(ctx, &pb.CanActRequest{
		Community: created.Community.Id,
		Target:    target.Hex(),
		Bits:      bits,
	})
	if err != nil {
		t.Fatalf("CanAct: %v", err)
	}
	if canAct.Allowed != bits {
		t.Fatalf("owner CanAct = %b, want %b", canAct.Allowed, bits)
	}
}

func TestAdminChannelOverwrite(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	community := created.Community.Id
	channel, err := (&ChannelServer{}).Create(ctx, &pb.CreateChannelRequest{
		Community: community,
		Name:      "general",
	})
	if err != nil {
		t.Fatalf("Create channel: %v", err)
	}
	role, err := (&AdminServer{}).UpsertRole(ctx, &pb.UpsertRoleRequest{
		Community: community,
		Name:      "readers",
		Position:  1,
		Rank:      "V",
	})
	if err != nil {
		t.Fatalf("UpsertRole: %v", err)
	}

	const allow = 1 << 13 // VIEW_CHANNEL
	if _, err := (&AdminServer{}).SetChannelOverwrite(ctx, &pb.SetChannelOverwriteRequest{
		Community: community,
		Channel:   channel.Channel.Id,
		Kind:      "role",
		Target:    role.Role.Id,
		Allow:     allow,
	}); err != nil {
		t.Fatalf("SetChannelOverwrite: %v", err)
	}
	list, err := (&AdminServer{}).ChannelOverwrites(ctx, &pb.ChannelOverwritesRequest{
		Community: community,
		Channel:   channel.Channel.Id,
	})
	if err != nil {
		t.Fatalf("ChannelOverwrites: %v", err)
	}
	if len(list.Overwrites) != 1 || list.Overwrites[0].Kind != "role" ||
		list.Overwrites[0].Target != role.Role.Id || list.Overwrites[0].Allow != allow {
		t.Fatalf("overwrites = %#v", list.Overwrites)
	}

	// Zero/zero is how a cleared override reads.
	if _, err := (&AdminServer{}).SetChannelOverwrite(ctx, &pb.SetChannelOverwriteRequest{
		Community: community,
		Channel:   channel.Channel.Id,
		Kind:      "role",
		Target:    role.Role.Id,
	}); err != nil {
		t.Fatalf("clear overwrite: %v", err)
	}
	list, err = (&AdminServer{}).ChannelOverwrites(ctx, &pb.ChannelOverwritesRequest{
		Community: community,
		Channel:   channel.Channel.Id,
	})
	if err != nil {
		t.Fatalf("ChannelOverwrites after clear: %v", err)
	}
	if len(list.Overwrites) != 0 {
		t.Fatalf("cleared overwrite still listed: %#v", list.Overwrites)
	}

	// A category overwrite applies to a channel that syncs to it (vsk 17).
	category, err := (&ChannelServer{}).UpsertCategory(ctx, &pb.UpsertCategoryRequest{
		Community: community,
		Name:      "Text",
	})
	if err != nil {
		t.Fatalf("UpsertCategory: %v", err)
	}
	// Warm the persisted channel snapshot: SetChannelSync changes the
	// ChannelInfo.sync_category it caches, so it must invalidate the snapshot.
	if _, err := (&ChannelServer{}).List(ctx, &pb.ListChannelsRequest{Community: community}); err != nil {
		t.Fatalf("List (warm snapshot): %v", err)
	}
	// The owner holds every bit, and List carries the live effective bits so
	// the UI can hide per-channel actions.
	listed, err := (&ChannelServer{}).List(ctx, &pb.ListChannelsRequest{Community: community})
	if err != nil {
		t.Fatalf("List (permissions): %v", err)
	}
	if len(listed.Channels) != 1 || listed.Channels[0].Permissions != ^uint64(0) {
		t.Fatalf("channel permissions = %#v", listed.Channels)
	}
	if _, err := (&AdminServer{}).SetChannelOverwrite(ctx, &pb.SetChannelOverwriteRequest{
		Community: community,
		Scope:     category.Category.Id,
		Kind:      "role",
		Target:    role.Role.Id,
		Allow:     allow,
	}); err != nil {
		t.Fatalf("SetChannelOverwrite (category): %v", err)
	}
	if _, err := (&AdminServer{}).SetChannelSync(ctx, &pb.SetChannelSyncRequest{
		Community: community,
		Channel:   channel.Channel.Id,
		Category:  category.Category.Id,
	}); err != nil {
		t.Fatalf("SetChannelSync: %v", err)
	}
	listed, err = (&ChannelServer{}).List(ctx, &pb.ListChannelsRequest{Community: community})
	if err != nil {
		t.Fatalf("List (after sync): %v", err)
	}
	var synced string
	for _, entry := range listed.Channels {
		if entry.Id == channel.Channel.Id {
			synced = entry.SyncCategory
		}
	}
	if synced != category.Category.Id {
		t.Fatalf("channel sync_category = %q, want %q", synced, category.Category.Id)
	}
	// A second List serves the snapshot persisted by the first one; the sync
	// link must survive that round-trip or reopening the editor shows it off.
	listed, err = (&ChannelServer{}).List(ctx, &pb.ListChannelsRequest{Community: community})
	if err != nil {
		t.Fatalf("List (cached snapshot): %v", err)
	}
	synced = ""
	for _, entry := range listed.Channels {
		if entry.Id == channel.Channel.Id {
			synced = entry.SyncCategory
		}
	}
	if synced != category.Category.Id {
		t.Fatalf("cached channel sync_category = %q, want %q", synced, category.Category.Id)
	}
	scoped, err := (&AdminServer{}).ChannelOverwrites(ctx, &pb.ChannelOverwritesRequest{
		Community: community,
		Channel:   channel.Channel.Id,
	})
	if err != nil {
		t.Fatalf("ChannelOverwrites (synced): %v", err)
	}
	if scoped.Scope != category.Category.Id || len(scoped.Overwrites) != 1 {
		t.Fatalf("synced overwrites = %#v", scoped)
	}
	all, err := (&AdminServer{}).AllOverwrites(ctx, &pb.AllOverwritesRequest{Community: community})
	if err != nil {
		t.Fatalf("AllOverwrites: %v", err)
	}
	if len(all.Scopes) != 1 || all.Scopes[0].Scope != category.Category.Id ||
		len(all.Scopes[0].Overwrites) != 1 {
		t.Fatalf("all overwrites = %#v", all.Scopes)
	}
}

func TestAdminTimeoutAndNickname(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	community := created.Community.Id
	engine, session, err := state.session(ctx, community)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	target := nostr.Generate().Public()
	until := uint64(engine.Now()/1000) + 3600

	if _, err := (&AdminServer{}).SetTimeout(ctx, &pb.SetTimeoutRequest{
		Community: community,
		Member:    target.Hex(),
		Until:     until,
	}); err != nil {
		t.Fatalf("SetTimeout: %v", err)
	}
	if got, active := session.TimeoutOf(target); !active || got != until {
		t.Fatalf("TimeoutOf = (%d, %v), want (%d, true)", got, active, until)
	}
	if _, err := (&AdminServer{}).SetNickname(ctx, &pb.SetNicknameRequest{
		Community: community,
		Member:    target.Hex(),
		Name:      "Nick",
	}); err != nil {
		t.Fatalf("SetNickname: %v", err)
	}
	if got := session.Nickname(target); got != "Nick" {
		t.Fatalf("Nickname = %q, want Nick", got)
	}

	// Lifting a Timeout and clearing a Nickname use the same RPCs.
	if _, err := (&AdminServer{}).SetTimeout(ctx, &pb.SetTimeoutRequest{
		Community: community, Member: target.Hex(), Until: 0,
	}); err != nil {
		t.Fatalf("lift timeout: %v", err)
	}
	if _, active := session.TimeoutOf(target); active {
		t.Fatal("timeout still active after lift")
	}
	if _, err := (&AdminServer{}).SetNickname(ctx, &pb.SetNicknameRequest{
		Community: community, Member: target.Hex(), Name: "",
	}); err != nil {
		t.Fatalf("clear nickname: %v", err)
	}
	if got := session.Nickname(target); got != "" {
		t.Fatalf("Nickname = %q after clear", got)
	}
}

func TestAdminSetBanlist(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	banned := nostr.Generate().Public().Hex()
	if _, err := (&AdminServer{}).SetBanlist(ctx, &pb.SetBanlistRequest{
		Community: created.Community.Id,
		Members:   []string{banned},
	}); err != nil {
		t.Fatalf("SetBanlist: %v", err)
	}
}

func TestDiscoverEmptyWithoutRelays(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	// No relays configured: only the page-end cursor is emitted (no listings),
	// so the screen can render its empty state.
	ch := make(chan *godashpb.Response, 4)
	if err := (&DiscoverServer{}).StreamCommunities(ctx, &pb.StreamDiscoverCommunitiesRequest{}, ch); err != nil {
		t.Fatalf("StreamCommunities: %v", err)
	}
	if len(ch) != 1 {
		t.Fatalf("streamed %d items, want only the page-end cursor", len(ch))
	}
}

func TestInviteCreateThenRevoke(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	community := created.Community.Id

	invite, err := (&InviteServer{}).Create(ctx, &pb.CreateInviteRequest{Community: community})
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	if invite.Link == "" || len(invite.Signer) != 64 {
		t.Fatalf("invite = %#v", invite)
	}
	if _, err := (&InviteServer{}).Revoke(ctx, &pb.RevokeInviteRequest{
		Community: community,
		Signer:    invite.Signer,
	}); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if _, err := (&InviteServer{}).Revoke(ctx, &pb.RevokeInviteRequest{
		Community: community,
		Signer:    invite.Signer,
	}); err == nil {
		t.Fatal("second Revoke should fail for an unknown signer")
	}
}

func TestSubscribeStreamsBusEvents(t *testing.T) {
	resetState(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	state.mu.Lock()
	engine := state.engine
	state.mu.Unlock()
	if engine == nil {
		t.Fatal("engine was not built")
	}

	out := make(chan *godashpb.Response, 4)
	go func() {
		_ = (&EventServer{}).Subscribe(ctx, &pb.SubscribeRequest{}, out)
	}()

	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("timed out waiting for a streamed event")
		case <-ticker.C:
			engine.Bus().Publish(client.MessageEvent{
				Community: [32]byte{1},
				Channel:   [32]byte{2},
				Author:    sk.Public(),
				Content:   "hi",
				At:        1,
			})
		case response := <-out:
			var batch pb.EventBatch
			if err := batch.UnmarshalVT(response.GetRpcResponse().GetPayload()); err != nil {
				t.Fatalf("unmarshal batch: %v", err)
			}
			for _, event := range batch.Events {
				if event.GetMessage().GetContent() == "hi" {
					return
				}
			}
		}
	}
}

// TestSubscribeBatchesBurst covers RPC_TODO R4: a burst queued on the engine bus
// is drained into fewer frames than events, and every event is delivered once,
// in order.
func TestSubscribeBatchesBurst(t *testing.T) {
	resetState(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	state.mu.Lock()
	engine := state.engine
	state.mu.Unlock()
	if engine == nil {
		t.Fatal("engine was not built")
	}

	out := make(chan *godashpb.Response, 16)
	go func() {
		_ = (&EventServer{}).Subscribe(ctx, &pb.SubscribeRequest{}, out)
	}()
	// Let the subscriber block on the bus before the burst.
	time.Sleep(20 * time.Millisecond)

	const burst = 5
	for i := 0; i < burst; i++ {
		engine.Bus().Publish(client.MessageEvent{
			Community: [32]byte{1},
			Channel:   [32]byte{2},
			Author:    sk.Public(),
			Content:   "m" + strconv.Itoa(i),
			At:        wire.Millis(i),
		})
	}

	var (
		got    []string
		frames int
	)
	deadline := time.After(3 * time.Second)
	for len(got) < burst {
		select {
		case <-deadline:
			t.Fatalf("timed out: got %v in %d frame(s)", got, frames)
		case response := <-out:
			frames++
			var batch pb.EventBatch
			if err := batch.UnmarshalVT(response.GetRpcResponse().GetPayload()); err != nil {
				t.Fatalf("unmarshal batch: %v", err)
			}
			for _, event := range batch.Events {
				got = append(got, event.GetMessage().GetContent())
			}
		}
	}
	for i, want := range []string{"m0", "m1", "m2", "m3", "m4"} {
		if got[i] != want {
			t.Fatalf("events out of order: got %v", got)
		}
	}
	if frames >= burst {
		t.Fatalf("burst of %d arrived in %d frames; batching did not coalesce", burst, frames)
	}
}

func TestSyncServiceStatusRunStop(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	state.relays = []string{"wss://a.example"}
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	community := created.Community.Id

	// Status lists the community and reports no drops at rest.
	status, err := (&SyncServer{}).Status(ctx, &pb.StatusRequest{})
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.DroppedEvents != 0 {
		t.Fatalf("dropped = %d, want 0", status.DroppedEvents)
	}
	listed := false
	for _, c := range status.Communities {
		if c.Community == community {
			listed = true
		}
	}
	if !listed {
		t.Fatalf("community %s missing from status: %#v", community, status.Communities)
	}
	// The configured relay is reported; with no network it is not connected.
	if len(status.Relays) != 1 || status.Relays[0].Url != "wss://a.example" {
		t.Fatalf("relays = %#v, want [wss://a.example]", status.Relays)
	}
	if status.Relays[0].Connected {
		t.Fatalf("relay %s reported connected without a live pool", status.Relays[0].Url)
	}
	// A persisted connect-failure cooldown is reported so the offline banner can
	// count the wait down instead of looking hung.
	cooldowns := relayCooldowns{store: state.store}
	cooldowns.SaveCooldowns(map[string]int64{"wss://a.example": 1700000000})
	t.Cleanup(func() { cooldowns.SaveCooldowns(nil) })
	status, err = (&SyncServer{}).Status(ctx, &pb.StatusRequest{})
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if got := status.Relays[0].CooldownUntil; got != 1700000000 {
		t.Fatalf("cooldown = %d, want 1700000000", got)
	}

	// Run is idempotent and reports running.
	run, err := (&SyncServer{}).Run(ctx, &pb.RunRequest{Community: community})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !run.Running {
		t.Fatal("Run did not report running")
	}

	// With no relays a sync pass stores nothing but must not error. The default
	// pass is state-only; the explicit full pass must also succeed.
	synced, err := (&SyncServer{}).Sync(ctx, &pb.SyncRequest{Community: community})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if synced.Stored != 0 {
		t.Fatalf("stored = %d, want 0", synced.Stored)
	}
	full, err := (&SyncServer{}).Sync(ctx, &pb.SyncRequest{Community: community, Full: true})
	if err != nil {
		t.Fatalf("Sync(full): %v", err)
	}
	if full.Stored != 0 {
		t.Fatalf("full stored = %d, want 0", full.Stored)
	}

	// Stop on a community with no run is a no-op.
	stop, err := (&SyncServer{}).Stop(ctx, &pb.StopRequest{Community: strings.Repeat("00", 32)})
	if err != nil {
		t.Fatalf("Stop(unknown): %v", err)
	}
	if stop.Stopped {
		t.Fatal("Stop(unknown) reported stopped")
	}

	// A malformed community id is rejected.
	if _, err := (&SyncServer{}).Stop(ctx, &pb.StopRequest{Community: "xyz"}); err == nil {
		t.Fatal("Stop(malformed) should fail")
	}
}

func TestRoleMentionsMappedToProto(t *testing.T) {
	mentions := []community.RoleMention{{
		RoleID: [32]byte{1, 2, 3},
		Name:   "Moderators",
		Color:  0x00FF00,
	}}
	live := eventToProto(client.MessageEvent{RoleMentions: mentions}).GetMessage()
	if len(live.RoleMentions) != 1 || live.RoleMentions[0].Name != "Moderators" ||
		live.RoleMentions[0].Color != 0x00FF00 {
		t.Fatalf("live role mentions = %+v", live.RoleMentions)
	}
	stored := chatMessageToProto(client.HistoryMessage{RoleMentions: mentions})
	if len(stored.RoleMentions) != 1 || stored.RoleMentions[0].RoleId != "0102030000000000000000000000000000000000000000000000000000000000" {
		t.Fatalf("stored role mentions = %+v", stored.RoleMentions)
	}
}

func TestVoiceRoomSenderKeyAndPresence(t *testing.T) {
	resetState(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	community := created.Community.Id
	channel, err := (&ChannelServer{}).Create(ctx, &pb.CreateChannelRequest{
		Community: community,
		Name:      "voice",
	})
	if err != nil {
		t.Fatalf("Create channel: %v", err)
	}
	channelID := channel.Channel.Id
	channelBytes, err := parseHex32(channelID)
	if err != nil {
		t.Fatalf("parse channel: %v", err)
	}

	room, err := (&VoiceServer{}).RoomName(ctx, &pb.RoomNameRequest{
		Community: community,
		Channel:   channelID,
	})
	if err != nil {
		t.Fatalf("RoomName: %v", err)
	}
	if len(room.Room) != 64 {
		t.Fatalf("room = %q, want 32-byte hex", room.Room)
	}

	key, err := (&VoiceServer{}).SenderKey(ctx, &pb.SenderKeyRequest{
		Community: community,
		Channel:   channelID,
		Identity:  "sfu-identity",
	})
	if err != nil {
		t.Fatalf("SenderKey: %v", err)
	}
	if len(key.Key) != 32 {
		t.Fatalf("sender key length = %d, want 32", len(key.Key))
	}

	// Presence filters the shared bus to one channel.
	state.mu.Lock()
	engine := state.engine
	state.mu.Unlock()
	if engine == nil {
		t.Fatal("engine was not built")
	}
	communityBytes, err := parseHex32(community)
	if err != nil {
		t.Fatalf("parse community: %v", err)
	}

	out := make(chan *godashpb.Response, 4)
	go func() {
		_ = (&VoiceServer{}).Presence(ctx, &pb.PresenceRequest{
			Community: community,
			Channel:   channelID,
		}, out)
	}()

	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("timed out waiting for a presence event")
		case <-ticker.C:
			engine.Bus().Publish(client.PresenceEvent{
				Community: communityBytes,
				Channel:   channelBytes,
				Author:    sk.Public(),
				Joined:    true,
				Identity:  "sfu-identity",
				At:        1,
			})
		case response := <-out:
			var event pb.Event
			if err := event.UnmarshalVT(response.GetRpcResponse().GetPayload()); err != nil {
				t.Fatalf("unmarshal event: %v", err)
			}
			if event.GetPresence().GetIdentity() == "sfu-identity" {
				return
			}
		}
	}
}

func TestChannelSecurityRPCs(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	community := created.Community.Id
	channel, err := (&ChannelServer{}).Create(ctx, &pb.CreateChannelRequest{
		Community: community,
		Name:      "secure",
	})
	if err != nil {
		t.Fatalf("Create channel: %v", err)
	}
	channelID := channel.Channel.Id

	writers, err := (&ChannelServer{}).Writers(ctx, &pb.WritersRequest{
		Community: community, Channel: channelID,
	})
	if err != nil || len(writers.Writers) != 0 {
		t.Fatalf("Writers = %+v, err %v", writers, err)
	}
	held, err := (&ChannelServer{}).HeldPosts(ctx, &pb.HeldPostsRequest{
		Community: community, Channel: channelID,
	})
	if err != nil || len(held.Posts) != 0 {
		t.Fatalf("HeldPosts = %+v, err %v", held, err)
	}

	if _, err := (&ChannelServer{}).RestrictWriters(ctx, &pb.ChannelSecurityRequest{
		Community: community, Channel: channelID,
	}); err != nil {
		t.Fatalf("RestrictWriters: %v", err)
	}
	if _, err := (&ChannelServer{}).OpenWriters(ctx, &pb.ChannelSecurityRequest{
		Community: community, Channel: channelID,
	}); err != nil {
		t.Fatalf("OpenWriters: %v", err)
	}
	if _, err := (&ChannelServer{}).BackfillAccess(ctx, &pb.ChannelSecurityRequest{
		Community: community, Channel: channelID,
	}); err != nil {
		t.Fatalf("BackfillAccess: %v", err)
	}
	if _, err := (&ChannelServer{}).StopWriter(ctx, &pb.StopWriterRequest{
		Community: community,
		Channel:   channelID,
		Member:    nostr.Generate().Public().Hex(),
		From:      1_700_000_000_000,
	}); err != nil {
		t.Fatalf("StopWriter: %v", err)
	}
	if _, err := (&ChannelServer{}).MakePrivate(ctx, &pb.ChannelSecurityRequest{
		Community: community, Channel: channelID,
	}); err != nil {
		t.Fatalf("MakePrivate: %v", err)
	}
}

func TestPresenceEventCarriesOtherTransportFields(t *testing.T) {
	resetState(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	community := created.Community.Id
	channel, err := (&ChannelServer{}).Create(ctx, &pb.CreateChannelRequest{
		Community: community,
		Name:      "voice",
	})
	if err != nil {
		t.Fatalf("Create channel: %v", err)
	}
	channelBytes, err := parseHex32(channel.Channel.Id)
	if err != nil {
		t.Fatalf("parse channel: %v", err)
	}
	communityBytes, err := parseHex32(community)
	if err != nil {
		t.Fatalf("parse community: %v", err)
	}

	state.mu.Lock()
	engine := state.engine
	state.mu.Unlock()
	if engine == nil {
		t.Fatal("engine was not built")
	}

	out := make(chan *godashpb.Response, 4)
	go func() {
		_ = (&VoiceServer{}).Presence(ctx, &pb.PresenceRequest{
			Community: community,
			Channel:   channel.Channel.Id,
		}, out)
	}()

	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("timed out waiting for a presence event")
		case <-ticker.C:
			engine.Bus().Publish(client.PresenceEvent{
				Community:      communityBytes,
				Channel:        channelBytes,
				Author:         sk.Public(),
				Joined:         true,
				Transport:      "iroh",
				Endpoint:       strings.Repeat("a", 64),
				Relay:          "https://relay.example",
				OtherTransport: true,
				At:             1,
			})
		case response := <-out:
			var event pb.Event
			if err := event.UnmarshalVT(response.GetRpcResponse().GetPayload()); err != nil {
				t.Fatalf("unmarshal event: %v", err)
			}
			p := event.GetPresence()
			if p == nil || !p.GetOtherTransport() {
				continue
			}
			if p.GetTransport() != "iroh" || p.GetEndpoint() != strings.Repeat("a", 64) ||
				p.GetRelay() != "https://relay.example" {
				t.Fatalf("other-transport presence not propagated: %+v", p)
			}
			return
		}
	}
}

func TestVoiceDirectiveAndState(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	community := created.Community.Id
	channel, err := (&ChannelServer{}).Create(ctx, &pb.CreateChannelRequest{
		Community: community,
		Name:      "voice",
	})
	if err != nil {
		t.Fatalf("Create channel: %v", err)
	}
	channelID := channel.Channel.Id
	target := nostr.Generate().Public()

	// The owner may moderate anyone and the engine accepts the directive.
	allowed, err := (&VoiceServer{}).CanModerate(ctx, &pb.CanModerateRequest{
		Community: community, Target: target.Hex(), Bit: 1 << 23,
	})
	if err != nil || !allowed.Allowed {
		t.Fatalf("CanModerate = %+v, err %v", allowed, err)
	}
	if _, err := (&VoiceServer{}).Directive(ctx, &pb.DirectiveRequest{
		Community: community,
		Channel:   channelID,
		Target:    target.Hex(),
		Verb:      "mute",
	}); err != nil {
		t.Fatalf("Directive: %v", err)
	}
	state, err := (&VoiceServer{}).DirectiveState(ctx, &pb.DirectiveStateRequest{
		Community: community, Channel: channelID, Target: target.Hex(),
	})
	if err != nil {
		t.Fatalf("DirectiveState: %v", err)
	}
	// DirectiveState has no standing order until the target's presence stay is
	// tracked, but the RPC must still resolve cleanly.
	if state == nil {
		t.Fatal("DirectiveState returned nil")
	}

	// The directive also reaches the event bus with its target intact.
	channelBytes, err := parseHex32(channelID)
	if err != nil {
		t.Fatalf("parse channel: %v", err)
	}
	event := eventToProto(client.DirectiveEvent{
		Community: [32]byte{1},
		Channel:   channelBytes,
		Target:    target,
		Verb:      "mute",
	}).GetDirective()
	if event == nil || event.Target != target.Hex() || event.Verb != "mute" {
		t.Fatalf("directive event = %+v", event)
	}
}

func TestVoiceRendezvousGrantAndCallLifecycle(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	community := created.Community.Id
	channel, err := (&ChannelServer{}).Create(ctx, &pb.CreateChannelRequest{
		Community: community,
		Name:      "voice",
	})
	if err != nil {
		t.Fatalf("Create channel: %v", err)
	}
	channelID := channel.Channel.Id

	// With no live presence, rendezvous keeps the caller's own origin.
	conv, err := (&VoiceServer{}).Rendezvous(ctx, &pb.RendezvousRequest{
		Community: community,
		Channel:   channelID,
		Origin:    "https://broker.example/",
	})
	if err != nil {
		t.Fatalf("Rendezvous: %v", err)
	}
	if conv.Target != "https://broker.example" || conv.Migrate {
		t.Fatalf("rendezvous = %#v", conv)
	}

	// The signed grant must verify against the room and URL.
	grant, err := (&VoiceServer{}).BrokerGrant(ctx, &pb.BrokerGrantRequest{
		Community: community,
		Channel:   channelID,
		Broker:    "https://broker.example",
	})
	if err != nil {
		t.Fatalf("BrokerGrant: %v", err)
	}
	wantURL := "https://broker.example/.well-known/concord/av/" + grant.Room
	if grant.Url != wantURL || len(grant.Room) != 64 {
		t.Fatalf("grant = %#v, want url %q", grant, wantURL)
	}
	ev, err := voice.ParseAuthHeader(grant.Authorization)
	if err != nil {
		t.Fatalf("ParseAuthHeader: %v", err)
	}
	if err := voice.VerifyGrant(ev, grant.Room, grant.Url, http.MethodGet, nostr.Timestamp(time.Now().Unix())); err != nil {
		t.Fatalf("VerifyGrant: %v", err)
	}

	// Participants starts empty for a fresh channel.
	participants, err := (&VoiceServer{}).Participants(ctx, &pb.ParticipantsRequest{
		Community: community,
		Channel:   channelID,
	})
	if err != nil {
		t.Fatalf("Participants: %v", err)
	}
	if len(participants.Participants) != 0 {
		t.Fatalf("participants = %#v, want none", participants.Participants)
	}

	// Join and leave must not error even without relays in the pool.
	if _, err := (&VoiceServer{}).JoinCall(ctx, &pb.JoinCallRequest{
		Community: community,
		Channel:   channelID,
		Broker:    "https://broker.example",
		Identity:  "sfu-identity",
	}); err != nil {
		t.Fatalf("JoinCall: %v", err)
	}
	if _, err := (&VoiceServer{}).LeaveCall(ctx, &pb.LeaveCallRequest{
		Community: community,
		Channel:   channelID,
	}); err != nil {
		t.Fatalf("LeaveCall: %v", err)
	}

	// JoinCall requires an identity.
	if _, err := (&VoiceServer{}).JoinCall(ctx, &pb.JoinCallRequest{
		Community: community,
		Channel:   channelID,
		Broker:    "https://broker.example",
	}); !errors.Is(err, voice.ErrIdentity) {
		t.Fatalf("JoinCall without identity err = %v, want ErrIdentity", err)
	}
}

func TestJoinLinkWithoutPool(t *testing.T) {
	st := resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()

	engine, err := client.New(client.Config{Store: st})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	if _, err := engine.AddAccount(sk); err != nil {
		t.Fatalf("AddAccount: %v", err)
	}
	state.secrets[sk.Public()] = sk
	state.engine = engine

	_, err = (&CommunityServer{}).JoinLink(ctx, &pb.JoinLinkRequest{
		Account: sk.Public().Hex(),
		Link:    "naddr1bad",
	})
	if !errors.Is(err, client.ErrNoPool) {
		t.Fatalf("err = %v, want ErrNoPool", err)
	}
}

func TestGetProfilesWithoutRelays(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}

	// With no relays configured the lookup is a best-effort no-op, not an
	// error; malformed pubkeys are skipped rather than rejected.
	resp, err := (&ProfileServer{}).GetProfiles(ctx, &pb.GetProfilesRequest{
		Pubkeys: []string{sk.Public().Hex(), "not-a-pubkey"},
	})
	if err != nil {
		t.Fatalf("GetProfiles: %v", err)
	}
	if len(resp.Profiles) != 0 {
		t.Fatalf("profiles = %#v, want none", resp.Profiles)
	}

	if _, err := (&ProfileServer{}).GetProfiles(ctx, &pb.GetProfilesRequest{}); err != nil {
		t.Fatalf("GetProfiles empty: %v", err)
	}
}

func TestPublishProfileWithoutRelays(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}

	// The edit reaches the engine, which refuses to publish to an empty relay
	// set instead of reporting a phantom success.
	if _, err := (&ProfileServer{}).PublishProfile(ctx, &pb.PublishProfileRequest{
		Name:        "alice",
		DisplayName: "Alice",
	}); err == nil {
		t.Fatal("PublishProfile with no relays succeeded")
	}
}

func TestPublishProfileRequiresAccount(t *testing.T) {
	resetState(t)

	// With no account at all the request is rejected before any publish.
	if _, err := (&ProfileServer{}).PublishProfile(context.Background(), &pb.PublishProfileRequest{Name: "alice"}); err == nil {
		t.Fatal("PublishProfile without an account succeeded")
	}
}

func TestResolveReferenceReturnsEmptyCardWithoutHints(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}

	// A bare naddr without relay hints must not fan out to the configured
	// relays: the server reports "nothing to show" (GUI-58).
	ref := nip19.EncodeNaddr(sk.Public(), nostr.KindTextNote, "", nil)
	card, err := (&ReferenceServer{}).Resolve(ctx, &pb.ResolveReferenceRequest{Reference: ref})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if card.Kind != pb.ReferenceCard_UNKNOWN || card.Title != "" {
		t.Fatalf("card = %#v, want an empty card", card)
	}

	// Garbage and an empty request are the same best-effort empty card.
	if card, err := (&ReferenceServer{}).Resolve(ctx, &pb.ResolveReferenceRequest{Reference: "naddr1bad"}); err != nil || card.Kind != pb.ReferenceCard_UNKNOWN {
		t.Fatalf("garbage reference = %#v, %v", card, err)
	}
	if card, err := (&ReferenceServer{}).Resolve(ctx, &pb.ResolveReferenceRequest{}); err != nil || card.Kind != pb.ReferenceCard_UNKNOWN {
		t.Fatalf("empty reference = %#v, %v", card, err)
	}
}

// TestSyncServiceReconnectClearsCooldowns covers the manual reconnect: the
// offline banner's button must make the pool forget its connect-failure
// cooldowns and dial the relays again, not just re-subscribe.
func TestSyncServiceReconnectClearsCooldowns(t *testing.T) {
	st := resetState(t)
	ctx := context.Background()
	state.relays = []string{"wss://a.example"}
	// Persist the cooldown before the engine (and its pool) is built, the way a
	// previous run leaves it: the pool loads it into memory at construction.
	cooldowns := relayCooldowns{store: st}
	cooldowns.SaveCooldowns(map[string]int64{"wss://a.example": 4102444800})
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}

	resp, err := (&SyncServer{}).Reconnect(ctx, &pb.ReconnectRequest{})
	if err != nil {
		t.Fatalf("Reconnect: %v", err)
	}
	if resp.Relays == 0 {
		t.Fatalf("Reconnect warmed no relays")
	}
	if got := cooldowns.LoadCooldowns(); len(got) != 0 {
		t.Fatalf("cooldowns after Reconnect = %v, want empty", got)
	}
}

// TestInitializeClearsRelayCooldowns covers the restart path: a relay cooldown
// persisted by an earlier run must not keep the client offline after the user
// restarts it to recover.
func TestInitializeClearsRelayCooldowns(t *testing.T) {
	st := resetState(t)
	cooldowns := relayCooldowns{store: st}
	cooldowns.SaveCooldowns(map[string]int64{"wss://a.example": 4102444800})
	state.settings.Relays = nil
	state.relays = nil

	if _, _, _, err := state.initialize(context.Background(), nil); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	if got := cooldowns.LoadCooldowns(); len(got) != 0 {
		t.Fatalf("cooldowns after initialize = %v, want empty", got)
	}
}
