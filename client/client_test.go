package client

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/ephemeral"
	"github.com/nosuta/concord-go/pkg/giftwrap"
	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// TestBusCloseEndsSubscriptions covers the engine-rebuild path: a frontend
// stream attached to a retired engine must end, so it can re-subscribe to the
// replacement and receive the ReadyEvents of memberships adopted there.
func TestBusCloseEndsSubscriptions(t *testing.T) {
	bus := NewBus()
	sub := bus.Subscribe(4)
	bus.Close()

	select {
	case _, ok := <-sub.Events():
		if ok {
			t.Fatal("subscription delivered an event after bus close")
		}
	case <-time.After(time.Second):
		t.Fatal("subscription did not end after bus close")
	}

	bus.Publish(MessageEvent{Content: "ignored"})
	late := bus.Subscribe(4)
	select {
	case _, ok := <-late.Events():
		if ok {
			t.Fatal("late subscription delivered an event on a closed bus")
		}
	case <-time.After(time.Second):
		t.Fatal("late subscription did not end on a closed bus")
	}
}

func TestBusFanoutAndDrop(t *testing.T) {
	bus := NewBus()
	a := bus.Subscribe(1)
	b := bus.Subscribe(1)
	bus.Publish(MessageEvent{Content: "one"})

	for _, sub := range []*Subscription{a, b} {
		ev := receiveEvent(t, sub.Events())
		msg, ok := ev.(MessageEvent)
		if !ok || msg.Content != "one" {
			t.Fatalf("got %#v, want MessageEvent{one}", ev)
		}
	}

	a.Close()
	a.Close()
	b.Close()
	for range a.Events() { // drains any buffered event, then the close
	}
	for range b.Events() {
	}

	// A full buffer drops rather than blocking the publisher.
	base := bus.Dropped()
	c := bus.Subscribe(1)
	bus.Publish(MessageEvent{Content: "two"})   // buffered
	bus.Publish(MessageEvent{Content: "three"}) // dropped
	if got := bus.Dropped(); got != base+1 {
		t.Fatalf("dropped = %d, want %d", got, base+1)
	}
	// A recovery clears the count so a warning badge can disappear.
	bus.ResetDropped()
	if got := bus.Dropped(); got != 0 {
		t.Fatalf("dropped after reset = %d, want 0", got)
	}
	c.Close()
	for range c.Events() {
	}
}

func TestCreateCommunityPersistRestore(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })

	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	ownerKey := nostr.SecretKey{3}
	owner, err := c.AddAccount(ownerKey)
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	channelID := [32]byte{7}
	session, err := c.CreateCommunity(owner, CommunityOptions{
		Channels: []community.Channel{{ID: channelID}},
	})
	if err != nil {
		t.Fatalf("create community: %v", err)
	}
	if session.CommunityID() != session.Access().Identity.ID {
		t.Fatalf("session community id does not match access")
	}
	if got := session.Channels(); len(got) != 1 || got[0].ID != channelID {
		t.Fatalf("channels = %#v", got)
	}

	// A fresh client over the same store recovers the session.
	c2, err := New(Config{Pool: newFakePool(), Store: mem})
	if err != nil {
		t.Fatalf("new client 2: %v", err)
	}
	if _, err := c2.AddAccount(ownerKey); err != nil {
		t.Fatalf("add account 2: %v", err)
	}
	restored, err := c2.Restore(context.Background())
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if len(restored) != 1 || restored[0].CommunityID() != session.CommunityID() {
		t.Fatalf("restored %d sessions, want 1 matching", len(restored))
	}
	if channels := restored[0].Channels(); len(channels) != 1 || channels[0].ID != channelID {
		t.Fatalf("restored channels = %#v", channels)
	}
}

// TestRestoreSessionOnlyOne checks the lazy counterpart of Restore: it opens
// exactly the requested persisted session, leaves the others closed, and is
// a no-op for an already-open or unknown community.
func TestRestoreSessionOnlyOne(t *testing.T) {
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })

	c, err := New(Config{Pool: newFakePool(), Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	ownerKey := nostr.SecretKey{3}
	owner, err := c.AddAccount(ownerKey)
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	first, err := c.CreateCommunity(owner, CommunityOptions{
		Channels: []community.Channel{{ID: [32]byte{7}}},
	})
	if err != nil {
		t.Fatalf("create first: %v", err)
	}
	second, err := c.CreateCommunity(owner, CommunityOptions{
		Channels: []community.Channel{{ID: [32]byte{8}}},
	})
	if err != nil {
		t.Fatalf("create second: %v", err)
	}

	c2, err := New(Config{Pool: newFakePool(), Store: mem})
	if err != nil {
		t.Fatalf("new client 2: %v", err)
	}
	if _, err := c2.AddAccount(ownerKey); err != nil {
		t.Fatalf("add account 2: %v", err)
	}

	opened, err := c2.RestoreSession(context.Background(), owner, second.CommunityID())
	if err != nil {
		t.Fatalf("restore session: %v", err)
	}
	if opened == nil || opened.CommunityID() != second.CommunityID() {
		t.Fatalf("restored session = %v, want the second community", opened)
	}
	if got := len(c2.Sessions()); got != 1 {
		t.Fatalf("open sessions after lazy restore = %d, want 1", got)
	}
	// Already open: the same session comes back without reopening.
	again, err := c2.RestoreSession(context.Background(), owner, second.CommunityID())
	if err != nil || again != opened {
		t.Fatalf("second restore = %v, %v; want the same session", again, err)
	}
	// Unknown community: a miss, not an error.
	missing, err := c2.RestoreSession(context.Background(), owner, [32]byte{99})
	if err != nil || missing != nil {
		t.Fatalf("unknown restore = %v, %v; want nil, nil", missing, err)
	}
	// The full Restore afterwards opens only the remaining session.
	rest, err := c2.Restore(context.Background())
	if err != nil {
		t.Fatalf("full restore: %v", err)
	}
	if len(rest) != 1 || rest[0].CommunityID() != first.CommunityID() {
		t.Fatalf("full restore opened %d sessions, want only the first community", len(rest))
	}
}

func TestPrivateChannelKeyPersists(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	ownerKey := nostr.SecretKey{3}
	owner, _ := c.AddAccount(ownerKey)
	session, err := c.CreateCommunity(owner, CommunityOptions{})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	ch, err := session.CreateChannel(context.Background(), community.ChannelDefinition{Name: "secret", Private: true}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create channel: %v", err)
	}

	c2, err := New(Config{Pool: newFakePool(), Store: mem})
	if err != nil {
		t.Fatalf("new client 2: %v", err)
	}
	if _, err := c2.AddAccount(ownerKey); err != nil {
		t.Fatalf("add account 2: %v", err)
	}
	restored, err := c2.Restore(context.Background())
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if len(restored) != 1 {
		t.Fatalf("restored %d sessions", len(restored))
	}
	channels := restored[0].Channels()
	if len(channels) != 1 || channels[0].ID != ch.ID || !channels[0].Private || channels[0].Key == nil {
		t.Fatalf("restored channels = %#v, want the private key", channels)
	}
	if *channels[0].Key != *ch.Key {
		t.Fatalf("private key did not round-trip")
	}
}

func TestOpenSessionRequiresAccount(t *testing.T) {
	c, err := New(Config{Store: store.NewMemStore()})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	access, err := community.NewAccess(nostr.SecretKey{3}.Public())
	if err != nil {
		t.Fatalf("access: %v", err)
	}
	if _, err := c.OpenSession(nostr.SecretKey{9}.Public(), access); !errors.Is(err, ErrNoAccount) {
		t.Fatalf("open without account = %v, want ErrNoAccount", err)
	}
}

func TestSendMessageThenMemberReceives(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	ownerKey := nostr.SecretKey{3}
	owner, _ := c.AddAccount(ownerKey)
	channelID := [32]byte{7}
	ownerSession, err := c.CreateCommunity(owner, CommunityOptions{Channels: []community.Channel{{ID: channelID}}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	memberKey := nostr.SecretKey{4}
	member, _ := c.AddAccount(memberKey)
	memberSession, err := c.OpenSession(member, memberView(ownerSession.Access()))
	if err != nil {
		t.Fatalf("member session: %v", err)
	}
	// A public channel is derivable from the community root; register it.
	if err := memberSession.AddChannel(ownerSession.Channels()[0]); err != nil {
		t.Fatalf("add channel: %v", err)
	}

	wrap, err := ownerSession.SendMessage(context.Background(), channelID, "hello", c.Now())
	if err != nil {
		t.Fatalf("send message: %v", err)
	}
	if pool.publishedCount() == 0 {
		t.Fatalf("message was not published")
	}

	sub := c.Subscribe()
	defer sub.Close()
	ch := memberSession.Channels()[0]
	keys, err := community.ChatKeys(memberSession.Access(), ch)
	if err != nil {
		t.Fatalf("chat keys: %v", err)
	}
	opened, err := stream.OpenEvent(wrap, keys.ReadView())
	if err != nil {
		t.Fatalf("open wrap: %v", err)
	}
	if err := memberSession.ApplyOpened(context.Background(), community.PlaneChat, channelID, opened); err != nil {
		t.Fatalf("apply: %v", err)
	}
	msg := receiveMessage(t, sub.Events())
	if msg.Content != "hello" || msg.Author != owner || msg.Channel != channelID {
		t.Fatalf("message = %#v", msg)
	}
}

func TestEditionOrderingConverges(t *testing.T) {
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	ownerKey := nostr.SecretKey{3}
	owner, _ := c.AddAccount(ownerKey)
	session, err := c.CreateCommunity(owner, CommunityOptions{})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	eid := [32]byte{0xAB}
	content1 := []byte(`{"name":"first"}`)
	content2 := []byte(`{"name":"second"}`)
	prev := community.EditionHash(eid, 1, nil, content1)

	wrap1 := controlEditionWrap(t, session.Access(), ownerKey, eid, 1, nil, content1, 1000)
	wrap2 := controlEditionWrap(t, session.Access(), ownerKey, eid, 2, &prev, content2, 1001)
	opened1 := openControl(t, session.Access(), wrap1)
	opened2 := openControl(t, session.Access(), wrap2)

	// Deliver newest-first: the facade must buffer and apply in order.
	if err := session.ApplyOpened(context.Background(), community.PlaneControl, [32]byte{}, opened2); err != nil {
		t.Fatalf("apply v2: %v", err)
	}
	if err := session.ApplyOpened(context.Background(), community.PlaneControl, [32]byte{}, opened1); err != nil {
		t.Fatalf("apply v1: %v", err)
	}

	meta, ok := session.Metadata()
	if !ok || meta.Name != "second" {
		t.Fatalf("metadata = %#v, %v; want name second", meta, ok)
	}
	if log := session.AuditLog(); len(log) != 2 {
		t.Fatalf("audit log has %d entries, want 2", len(log))
	}
}

// TestCompactedControlHeadSeedsOnLoad covers CORD-06 §3: a Refounding compacts
// the Control Plane into its latest state, so a fresh joiner may only ever see
// a head with version > 1. The incremental drain buffers it (waiting for
// version 1); a full store fold must instead seed from that head, or metadata
// and the media pointer it carries never fold.
func TestCompactedControlHeadSeedsOnLoad(t *testing.T) {
	ctx := context.Background()

	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	ownerKey := nostr.SecretKey{9}
	owner, _ := c.AddAccount(ownerKey)
	created, err := c.CreateCommunity(owner, CommunityOptions{})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	access := created.Access()

	// A fresh client over an empty store: as if joined after a Refounding.
	mem2 := store.NewMemStore()
	t.Cleanup(func() { _ = mem2.Close() })
	c2, err := New(Config{Store: mem2})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c2.AddAccount(ownerKey); err != nil {
		t.Fatalf("add account: %v", err)
	}
	session, err := c2.OpenSession(owner, access)
	if err != nil {
		t.Fatalf("open session: %v", err)
	}

	prev := [32]byte{0xAA}
	content := []byte(`{"name":"Compacted","icon":{"url":"https://blob.example/i","key":"aa","nonce":"bb","hash":"cc"}}`)
	wrap := controlEditionWrap(t, access, ownerKey, access.Identity.ID, 3, &prev, content, 1700000000)
	if err := session.ApplyOpened(ctx, community.PlaneControl, [32]byte{}, openControl(t, access, wrap)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if meta, ok := session.Metadata(); ok && meta.Icon != nil {
		t.Fatal("the compacted head must stay buffered before a full fold")
	}

	// Load folds the (empty) store, then seeds the buffered compacted head.
	if err := session.Load(ctx); err != nil {
		t.Fatalf("load: %v", err)
	}
	meta, ok := session.Metadata()
	if !ok || meta.Name != "Compacted" || meta.Icon == nil {
		t.Fatalf("metadata after load = %+v ok=%v; want the compacted head", meta, ok)
	}
}

// TestOutOfOrderGrantIsNotDiscarded covers GUI-28: a non-owner edition whose
// cited Grant has not arrived yet must be retained, not dropped. The
// incremental drain used to delete it on the first failure, so a Grant that
// arrived before the Grant authorizing it (or a Channel citing that Grant) was
// lost forever even though both eventually showed up.
func TestOutOfOrderGrantIsNotDiscarded(t *testing.T) {
	ctx := context.Background()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	ownerKey := nostr.SecretKey{9}
	owner, _ := c.AddAccount(ownerKey)
	session, err := c.CreateCommunity(owner, CommunityOptions{})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	access := session.Access()

	adminKey := nostr.SecretKey{0x21}
	memberKey := nostr.SecretKey{0x22}
	admin := adminKey.Public()
	member := memberKey.Public()

	adminRole := [32]byte{0x01}
	modRole := [32]byte{0x02}
	adminGrantEID := community.GrantLocator(access.Identity.ID, admin)
	memberGrantEID := community.GrantLocator(access.Identity.ID, member)
	channelID := [32]byte{0x03}

	hexOf := func(id [32]byte) string { return hex.EncodeToString(id[:]) }
	adminRoleJSON := []byte(fmt.Sprintf(
		`{"role_id":%q,"name":"admin","position":1,"permissions":"%d","scope":{"kind":"server"}}`,
		hexOf(adminRole), community.PermManageRoles|community.PermManageChannels))
	modRoleJSON := []byte(fmt.Sprintf(
		`{"role_id":%q,"name":"mod","position":5,"permissions":"%d","scope":{"kind":"server"}}`,
		hexOf(modRole), community.PermManageChannels))
	adminGrantJSON := []byte(fmt.Sprintf(`{"member":%q,"role_ids":[%q]}`, hexOf(admin), hexOf(adminRole)))
	memberGrantJSON := []byte(fmt.Sprintf(`{"member":%q,"role_ids":[%q]}`, hexOf(member), hexOf(modRole)))
	channelJSON := []byte(`{"name":"general","private":false}`)

	adminGrantHash := community.EditionHash(adminGrantEID, 1, nil, adminGrantJSON)
	adminVac := &community.Vac{GrantEID: adminGrantEID, Version: 1, Hash: adminGrantHash}
	memberGrantHash := community.EditionHash(memberGrantEID, 1, nil, memberGrantJSON)
	memberVac := &community.Vac{GrantEID: memberGrantEID, Version: 1, Hash: memberGrantHash}

	apply := func(vsk community.VSK, eid [32]byte, content []byte, authorKey nostr.SecretKey, vac *community.Vac) {
		t.Helper()
		wrap := controlVSKWrap(t, access, authorKey, vsk, eid, 1, nil, content, vac, nostr.Timestamp(1000))
		if err := session.ApplyOpened(ctx, community.PlaneControl, [32]byte{}, openControl(t, access, wrap)); err != nil {
			t.Fatalf("apply: %v", err)
		}
	}

	// The member's Grant cites the admin's Grant, but arrives first: the admin
	// Grant and the roles it needs are still missing.
	apply(community.VSKGrant, memberGrantEID, memberGrantJSON, adminKey, adminVac)
	// The roles and the admin's Grant now seed.
	apply(community.VSKRole, adminRole, adminRoleJSON, ownerKey, nil)
	apply(community.VSKRole, modRole, modRoleJSON, ownerKey, nil)
	apply(community.VSKGrant, adminGrantEID, adminGrantJSON, ownerKey, nil)
	// The channel is authored by the member and needs the member's Grant.
	apply(community.VSKChannel, channelID, channelJSON, memberKey, memberVac)

	// Load runs the seed pass that retries the retained editions.
	if err := session.Load(ctx); err != nil {
		t.Fatalf("load: %v", err)
	}
	found := false
	for _, ch := range session.ActiveChannels() {
		if ch.ChannelID == channelID {
			found = true
		}
	}
	if !found {
		t.Fatalf("channel authored by the member was lost: %v", session.ActiveChannels())
	}
}

// TestCompactedGenesisWithTrimmedVacSeeds covers the refounded variant of
// GUI-28: after a Refounding (RootEpoch > 0) a genesis edition can cite a
// grant version the compaction trimmed. The seed pass must fall back to the
// current roster for it, while a fresh community still rejects the same
// citation strictly.
func TestCompactedGenesisWithTrimmedVacSeeds(t *testing.T) {
	ctx := context.Background()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	ownerKey := nostr.SecretKey{9}
	owner, _ := c.AddAccount(ownerKey)
	base, err := community.NewAccess(owner)
	if err != nil {
		t.Fatalf("new access: %v", err)
	}
	access, err := community.RollAccess(base)
	if err != nil {
		t.Fatalf("roll access: %v", err)
	}
	if access.RootEpoch == 0 {
		t.Fatal("rolled access must be a later epoch")
	}
	session, err := c.OpenSession(owner, access)
	if err != nil {
		t.Fatalf("open session: %v", err)
	}

	memberKey := nostr.SecretKey{0x22}
	member := memberKey.Public()
	modRole := [32]byte{0x02}
	grantEID := community.GrantLocator(access.Identity.ID, member)
	channelID := [32]byte{0x03}

	hexOf := func(id [32]byte) string { return hex.EncodeToString(id[:]) }
	modRoleJSON := []byte(fmt.Sprintf(
		`{"role_id":%q,"name":"mod","position":5,"permissions":"%d","scope":{"kind":"server"}}`,
		hexOf(modRole), community.PermManageChannels))
	grantJSON := []byte(fmt.Sprintf(`{"member":%q,"role_ids":[%q]}`, hexOf(member), hexOf(modRole)))
	channelJSON := []byte(`{"name":"general","private":false}`)
	// The channel cites grant version 1, which the compaction trimmed: only the
	// compacted head (version 3) survived.
	staleVac := &community.Vac{GrantEID: grantEID, Version: 1, Hash: [32]byte{0xAA}}

	apply := func(vsk community.VSK, eid [32]byte, version uint64, content []byte, authorKey nostr.SecretKey, vac *community.Vac) {
		t.Helper()
		wrap := controlVSKWrap(t, access, authorKey, vsk, eid, version, nil, content, vac, nostr.Timestamp(1000+version))
		if err := session.ApplyOpened(ctx, community.PlaneControl, [32]byte{}, openControl(t, access, wrap)); err != nil {
			t.Fatalf("apply: %v", err)
		}
	}

	apply(community.VSKRole, modRole, 1, modRoleJSON, ownerKey, nil)
	// The member's Grant is a compacted head (version 3, no genesis).
	apply(community.VSKGrant, grantEID, 3, grantJSON, ownerKey, nil)
	// The channel's trimmed citation cannot resolve strictly.
	apply(community.VSKChannel, channelID, 1, channelJSON, memberKey, staleVac)

	if err := session.Load(ctx); err != nil {
		t.Fatalf("load: %v", err)
	}
	found := false
	for _, ch := range session.ActiveChannels() {
		if ch.ChannelID == channelID {
			found = true
		}
	}
	if !found {
		t.Fatalf("channel with a trimmed citation did not seed: %v", session.ActiveChannels())
	}
}

func TestSendJoinAddsMember(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	ownerKey := nostr.SecretKey{3}
	owner, _ := c.AddAccount(ownerKey)
	session, err := c.CreateCommunity(owner, CommunityOptions{})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := session.SendJoin(context.Background(), nil, 1_700_000_000_000); err != nil {
		t.Fatalf("send join: %v", err)
	}
	members := session.Members()
	if len(members) != 1 || members[0] != owner {
		t.Fatalf("members = %v, want [owner]", members)
	}
}

func TestJoinFromBundle(t *testing.T) {
	pool := newFakePool()
	ownerClient, err := New(Config{Pool: pool, Store: store.NewMemStore()})
	if err != nil {
		t.Fatalf("new owner client: %v", err)
	}
	owner, _ := ownerClient.AddAccount(nostr.SecretKey{3})
	channelID := [32]byte{7}
	ownerSession, err := ownerClient.CreateCommunity(owner, CommunityOptions{
		Relays:   []string{"wss://relay.example"},
		Channels: []community.Channel{{ID: channelID}},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// A join authenticates the delivered root against the owner's genesis
	// (CORD-05 §1), so the fixture publishes it like a real create flow.
	if _, err := ownerSession.PublishGenesis(context.Background(), "Testville", 1_700_000_000_000); err != nil {
		t.Fatalf("publish genesis: %v", err)
	}
	access := ownerSession.Access()
	controlPK := access.ControlPK
	bundle := invite.Bundle{
		CommunityID:   access.Identity.ID,
		Owner:         access.Identity.Owner,
		OwnerSalt:     access.Identity.OwnerSalt,
		CommunityRoot: access.CommunityRoot,
		RootEpoch:     access.RootEpoch,
		ControlPK:     &controlPK,
		Channels:      []invite.Channel{{ID: channelID, Epoch: 0}},
		Relays:        []string{"wss://relay.example"},
	}

	joinerClient, err := New(Config{Pool: pool, Store: store.NewMemStore()})
	if err != nil {
		t.Fatalf("new joiner client: %v", err)
	}
	joiner, _ := joinerClient.AddAccount(nostr.SecretKey{4})
	session, err := joinerClient.Join(context.Background(), joiner, bundle, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("join: %v", err)
	}
	if session.CommunityID() != access.Identity.ID {
		t.Fatalf("joined wrong community")
	}
	if session.Relays()[0] != "wss://relay.example" {
		t.Fatalf("relays = %v", session.Relays())
	}
	if members := session.Members(); len(members) != 1 || members[0] != joiner {
		t.Fatalf("members = %v, want [joiner]", members)
	}
}

func TestRunReceivesChat(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	ownerKey := nostr.SecretKey{3}
	owner, _ := c.AddAccount(ownerKey)
	channelID := [32]byte{7}
	session, err := c.CreateCommunity(owner, CommunityOptions{Channels: []community.Channel{{ID: channelID}}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	sub := c.Subscribe()
	defer sub.Close()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- session.Run(ctx) }()
	pool.waitForSubscribers(t, 2) // state group + chat group

	wrap := chatWrap(t, session.Access(), session.Channels()[0], nostr.SecretKey{8}, "hi there", c.Now())
	pool.emit(wrap)

	msg := receiveMessage(t, sub.Events())
	if msg.Content != "hi there" || msg.Author != (nostr.SecretKey{8}).Public() {
		t.Fatalf("message = %#v", msg)
	}

	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("run returned %v, want context.Canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("Run did not stop on cancel")
	}
}

func TestSendMessageUnknownChannel(t *testing.T) {
	c, err := New(Config{Pool: newFakePool(), Store: store.NewMemStore()})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, _ := c.AddAccount(nostr.SecretKey{3})
	session, err := c.CreateCommunity(owner, CommunityOptions{})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := session.SendMessage(context.Background(), [32]byte{9}, "x", 1); !errors.Is(err, ErrUnknownChannel) {
		t.Fatalf("send to unknown channel = %v, want ErrUnknownChannel", err)
	}
}

func TestDisappearingMessagesTimer(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	ownerKey := nostr.SecretKey{3}
	owner, _ := c.AddAccount(ownerKey)
	channelID := [32]byte{7}
	ownerSession, err := c.CreateCommunity(owner, CommunityOptions{Channels: []community.Channel{{ID: channelID}}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	const timer = uint64(3600)

	sub := c.Subscribe()
	defer sub.Close()
	if err := ownerSession.SetMetadata(context.Background(), community.Metadata{
		Name:              "Timer Test",
		MessageExpiration: timer,
	}, c.Now()); err != nil {
		t.Fatalf("set metadata: %v", err)
	}
	if got := ownerSession.MessageExpiration(); got != timer {
		t.Fatalf("timer = %d, want %d", got, timer)
	}
	if ev := receiveTimer(t, sub.Events()); ev.TimerSeconds != timer || ev.Channel != channelID {
		t.Fatalf("timer event = %#v", ev)
	}

	ch := ownerSession.Channels()[0]
	keys, err := community.ChatKeys(ownerSession.Access(), ch)
	if err != nil {
		t.Fatalf("chat keys: %v", err)
	}
	at := c.Now()
	wrap, err := ownerSession.SendMessage(context.Background(), channelID, "hello", at)
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if wrap.Kind != giftwrap.KindStreamWrap {
		t.Fatalf("durable message wrap kind = %d, want 1059", wrap.Kind)
	}
	opened, err := stream.OpenEvent(wrap, keys.ReadView())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	wantExpiry := int64(at/1000) + int64(timer)
	if exp, ok, _ := ephemeral.Expiration(opened.Rumor); !ok || int64(exp) != wantExpiry {
		t.Fatalf("rumor expiration = %d (%v), want %d", exp, ok, wantExpiry)
	}
	if exp, ok, _ := ephemeral.Expiration(wrap); !ok || int64(exp) != wantExpiry {
		t.Fatalf("wrap expiration = %d (%v), want %d", exp, ok, wantExpiry)
	}

	// The unexpired durable wraps (timer notice + message) are stored; an
	// already-expired one is refused at ingest (CORD-08 §3).
	scope := store.Scope{Community: ownerSession.CommunityID(), Address: keys.Address}
	if stored, _ := mem.Query(context.Background(), scope, store.Query{}); len(stored) != 2 {
		t.Fatalf("stored %d wraps, want 2", len(stored))
	}
	expired := durableChatWrap(t, ownerSession, channelID, "stale", at, int64(at/1000)-10)
	openedExpired, err := stream.OpenEvent(expired, keys.ReadView())
	if err != nil {
		t.Fatalf("open expired: %v", err)
	}
	if err := ownerSession.ApplyOpened(context.Background(), community.PlaneChat, channelID, openedExpired); err != nil {
		t.Fatalf("apply expired: %v", err)
	}
	if stored, _ := mem.Query(context.Background(), scope, store.Query{}); len(stored) != 2 {
		t.Fatalf("expired rumor was stored (%d wraps)", len(stored))
	}

	// A direct store insert of an expired wrap is purged.
	if err := mem.Put(context.Background(), store.Event{Scope: scope, Event: expired}); err != nil {
		t.Fatalf("put expired: %v", err)
	}
	removed, err := ownerSession.PurgeExpired(context.Background())
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	if removed != 1 {
		t.Fatalf("purged %d, want 1", removed)
	}
}

// durableChatWrap builds a durable chat wrap carrying a NIP-40 expiration on
// both the rumor and the outer wrap.
func durableChatWrap(t *testing.T, session *Session, channelID [32]byte, content string, at wire.Millis, expiresAt int64) nostr.Event {
	t.Helper()
	set, rumor, err := session.buildChat(channelID, content, at, nostr.Timestamp(expiresAt))
	if err != nil {
		t.Fatalf("build chat: %v", err)
	}
	author, err := session.authorLocalKey()
	if err != nil {
		t.Fatalf("author key: %v", err)
	}
	sealKind, _ := community.PlaneChat.SealKind()
	seal, err := giftwrap.BuildSeal(sealKind, rumor, author, set.ConvKey)
	if err != nil {
		t.Fatalf("build seal: %v", err)
	}
	group := giftwrap.GroupAdapter(set.PublicKey, set.SecretKey, set.ConvKey)
	wrap, err := giftwrap.WrapSeal(seal, group, nostr.Tags{ephemeral.Tag(nostr.Timestamp(expiresAt))})
	if err != nil {
		t.Fatalf("wrap: %v", err)
	}
	return wrap
}

func receiveTimer(t *testing.T, events <-chan Event) TimerEvent {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev := <-events:
			if timer, ok := ev.(TimerEvent); ok {
				return timer
			}
		case <-deadline:
			t.Fatalf("timed out waiting for a timer event")
		}
	}
}

// --- helpers ------------------------------------------------------------

func memberView(a community.Access) community.Access {
	a.ControlRoot = nil
	return a
}

func receiveMessage(t *testing.T, events <-chan Event) MessageEvent {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev := <-events:
			if msg, ok := ev.(MessageEvent); ok {
				return msg
			}
		case <-deadline:
			t.Fatalf("timed out waiting for a message event")
		}
	}
}

func controlEditionWrap(t *testing.T, access community.Access, authorKey nostr.SecretKey, eid [32]byte, version uint64, prev *[32]byte, content []byte, createdAt nostr.Timestamp) nostr.Event {
	t.Helper()
	rumor, err := community.EditionRumor(authorKey.Public(), community.VSKMetadata, eid, version, prev, content, nil, createdAt)
	if err != nil {
		t.Fatalf("edition rumor: %v", err)
	}
	keys, err := community.ControlKeys(access)
	if err != nil {
		t.Fatalf("control keys: %v", err)
	}
	set, err := keys.KeySet()
	if err != nil {
		t.Fatalf("key set: %v", err)
	}
	plane := community.NewPlaneStream(set, community.PlaneControl, nil)
	sealKind, _ := community.PlaneControl.SealKind()
	wrap, err := plane.Publish(sealKind, rumor, authorKey, nil)
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	return wrap
}

// controlVSKWrap builds and seals a Control Plane edition of any vsk, mirroring
// how a client publishes Role, Grant, and Channel editions.
func controlVSKWrap(t *testing.T, access community.Access, authorKey nostr.SecretKey, vsk community.VSK, eid [32]byte, version uint64, prev *[32]byte, content []byte, vac *community.Vac, createdAt nostr.Timestamp) nostr.Event {
	t.Helper()
	rumor, err := community.EditionRumor(authorKey.Public(), vsk, eid, version, prev, content, vac, createdAt)
	if err != nil {
		t.Fatalf("edition rumor: %v", err)
	}
	keys, err := community.ControlKeys(access)
	if err != nil {
		t.Fatalf("control keys: %v", err)
	}
	set, err := keys.KeySet()
	if err != nil {
		t.Fatalf("key set: %v", err)
	}
	plane := community.NewPlaneStream(set, community.PlaneControl, nil)
	sealKind, _ := community.PlaneControl.SealKind()
	wrap, err := plane.Publish(sealKind, rumor, authorKey, nil)
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	return wrap
}

func openControl(t *testing.T, access community.Access, wrap nostr.Event) stream.Opened {
	t.Helper()
	keys, err := community.ControlKeys(access)
	if err != nil {
		t.Fatalf("control keys: %v", err)
	}
	opened, err := stream.OpenEvent(wrap, keys.ReadView())
	if err != nil {
		t.Fatalf("open control: %v", err)
	}
	return opened
}

func chatWrap(t *testing.T, access community.Access, ch community.Channel, authorKey nostr.SecretKey, content string, at wire.Millis) nostr.Event {
	t.Helper()
	keys, err := community.ChatKeys(access, ch)
	if err != nil {
		t.Fatalf("chat keys: %v", err)
	}
	set, err := keys.KeySet()
	if err != nil {
		t.Fatalf("key set: %v", err)
	}
	epoch := ch.Epoch
	if !ch.Private {
		epoch = access.RootEpoch
	}
	rumor := nostr.Event{
		Kind:      nostr.KindSimpleGroupChatMessage,
		PubKey:    authorKey.Public(),
		CreatedAt: nostr.Timestamp(at / 1000),
		Content:   content,
		Tags: nostr.Tags{
			{"channel", hex.EncodeToString(ch.ID[:])},
			{"epoch", wire.TagNumber(epoch)},
			wire.MS(at),
		},
	}
	rumor.ID = rumor.GetID()
	plane := community.NewPlaneStream(set, community.PlaneChat, nil)
	sealKind, _ := community.PlaneChat.SealKind()
	wrap, err := plane.Publish(sealKind, rumor, authorKey, nil)
	if err != nil {
		t.Fatalf("publish chat: %v", err)
	}
	return wrap
}

// blockingPublishPool holds every publish result until the test releases it, so
// a caller that returns on the first acceptance is visible immediately.
type blockingPublishPool struct {
	*fakePool
	started chan string
	release chan struct{}
}

func (p *blockingPublishPool) PublishMany(ctx context.Context, urls []string, _ nostr.Event) chan nostr.PublishResult {
	out := make(chan nostr.PublishResult, len(urls))
	for _, url := range urls {
		p.started <- url
	}
	go func() {
		defer close(out)
		select {
		case <-p.release:
		case <-ctx.Done():
			return
		}
		for _, url := range urls {
			out <- nostr.PublishResult{RelayURL: url}
		}
	}()
	return out
}

// TestPublishEventToAllWaitsForEveryRelay covers the profile/relay-list publish
// path: accepting on one relay must not cancel the others, because a community
// relay in the set is often slower than the account's outbox.
func TestPublishEventToAllWaitsForEveryRelay(t *testing.T) {
	pool := &blockingPublishPool{
		fakePool: newFakePool(),
		started:  make(chan string, 4),
		release:  make(chan struct{}),
	}
	c, err := New(Config{Pool: pool})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })

	done := make(chan error, 1)
	go func() {
		done <- c.publishEventToAll(context.Background(), []string{"wss://a.example", "wss://b.example"}, nostr.Event{})
	}()

	for range 2 {
		select {
		case <-pool.started:
		case <-time.After(time.Second):
			t.Fatal("publish did not reach every relay")
		}
	}
	select {
	case err := <-done:
		t.Fatalf("publish returned before the relays answered: %v", err)
	case <-time.After(20 * time.Millisecond):
	}

	close(pool.release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("publish to all: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("publish did not return after the relays answered")
	}
}
