package client

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// TestActivateRolesV2 exercises the owner's migration path: legacy vsk 1
// Roles are carried into vsk 13 with rank keys and @everyone is published
// last, after which the client writes new Roles in the v2 wire form.
func TestActivateRolesV2(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()

	// Publish the legacy genesis by hand: PublishGenesis now activates
	// Roles v2 immediately (CORD-02 §1), so a migration fixture must stop
	// one step earlier.
	if err := session.setMetadata(ctx, community.Metadata{Name: "Test", Relays: session.relays}, 1_700_000_000_000, true); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	if _, err := session.createChannel(ctx, community.ChannelDefinition{Name: DefaultGenesisChannel}, 1_700_000_000_000, true); err != nil {
		t.Fatalf("channel: %v", err)
	}
	mod, err := session.CreateRole(ctx, community.Role{
		Name: "Mods", Permissions: community.PermManageRoles, Position: 1, ScopeServer: true,
	}, 1_700_000_001_000)
	if err != nil {
		t.Fatalf("create legacy role: %v", err)
	}
	admin, err := session.CreateRole(ctx, community.Role{
		Name: "Admins", Permissions: community.PermBan, Position: 2, ScopeServer: true,
	}, 1_700_000_002_000)
	if err != nil {
		t.Fatalf("create legacy role: %v", err)
	}
	if session.state.Roster.RolesV2Active() {
		t.Fatal("community activated before the switch")
	}

	if err := session.ActivateRolesV2(ctx, 1_700_000_003_000); err != nil {
		t.Fatalf("activate: %v", err)
	}
	if !session.state.Roster.RolesV2Active() {
		t.Fatal("community did not activate Roles v2")
	}
	roles := session.Roles()
	if len(roles) != 2 {
		t.Fatalf("roles after migration = %+v, want 2", roles)
	}
	byID := map[[32]byte]community.Role{}
	for _, r := range roles {
		byID[r.RoleID] = r
	}
	if byID[mod.RoleID].RankKey != "V" || byID[admin.RoleID].RankKey != "W" {
		t.Errorf("rank keys = %q, %q; want V, W", byID[mod.RoleID].RankKey, byID[admin.RoleID].RankKey)
	}

	// A new Role created after the switch is a marked vsk 13 edition with
	// a rank key below every existing one.
	helper, err := session.CreateRole(ctx, community.Role{Name: "Helpers", Permissions: community.PermManageMessages}, 1_700_000_004_000)
	if err != nil {
		t.Fatalf("create v2 role: %v", err)
	}
	if !community.ValidRankKey(helper.RankKey) || helper.RankKey >= "V" {
		t.Errorf("new role rank key = %q, want a valid key below V", helper.RankKey)
	}
	head, _, ok := session.state.Fold.Head(helper.RoleID)
	if !ok || head.VSK != community.VSKRoleV2 || !head.Marked {
		t.Errorf("new role head = %+v (ok=%v), want a marked vsk 13 edition", head, ok)
	}
}

func TestBetweenRank(t *testing.T) {
	cases := []struct{ a, b string }{
		{"", ""}, {"", "V"}, {"V", ""}, {"V", "W"}, {"M", "N"}, {"M", "M1"}, {"a", "b"},
	}
	for _, tc := range cases {
		got, err := community.BetweenRank(tc.a, tc.b)
		if err != nil {
			t.Errorf("BetweenRank(%q,%q): %v", tc.a, tc.b, err)
			continue
		}
		if !community.ValidRankKey(got) {
			t.Errorf("BetweenRank(%q,%q) = %q, invalid rank key", tc.a, tc.b, got)
		}
		if tc.a != "" && got <= tc.a {
			t.Errorf("BetweenRank(%q,%q) = %q, not after a", tc.a, tc.b, got)
		}
		if tc.b != "" && got >= tc.b {
			t.Errorf("BetweenRank(%q,%q) = %q, not before b", tc.a, tc.b, got)
		}
	}
}

func TestSetTimeoutAndNickname(t *testing.T) {
	c, session := newOwnerSession(t)
	ctx := context.Background()
	target := (nostr.SecretKey{7}).Public()
	now := c.Now()
	at := now
	until := uint64(now/1000) + 3600

	if err := session.SetTimeout(ctx, target, until, at); err != nil {
		t.Fatalf("set timeout: %v", err)
	}
	if got, active := session.state.Guest.TimeoutOf(target); !active || got != until {
		t.Errorf("timeout = %d/%v, want %d/true", got, active, until)
	}
	if err := session.SetNickname(ctx, target, "Nick", at+10_000); err != nil {
		t.Fatalf("set nickname: %v", err)
	}
	if got := session.state.Guest.Nickname(target); got != "Nick" {
		t.Errorf("nickname = %q, want Nick", got)
	}
}

func TestMessageRoleMentions(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "general"}, 1_700_000_000_000)
	if err != nil {
		t.Fatal(err)
	}
	role, err := session.CreateRole(ctx, community.Role{Name: "Mods", Position: 1, ScopeServer: true}, 1_700_000_001_000)
	if err != nil {
		t.Fatal(err)
	}
	_, rumor, err := session.SendMessageWithOptions(ctx, ch.ID, "ping @Mods", 1_700_000_002_000,
		SendMessageOptions{RoleMentions: [][32]byte{role.RoleID}})
	if err != nil {
		t.Fatal(err)
	}
	tags := 0
	for _, tag := range rumor.Tags {
		if len(tag) == 2 && tag[0] == "role" {
			tags++
		}
	}
	if tags != 1 {
		t.Errorf("role tags = %d, want 1", tags)
	}
	// The owner is the reader and the author: owner outranks all Roles and
	// holds MENTION_EVERYONE, so the bound ping resolves.
	mentions := session.RoleMentions(rumor, session.Access().Identity.Owner)
	if len(mentions) != 1 || mentions[0].RoleID != role.RoleID {
		t.Errorf("mentions = %+v, want Mods", mentions)
	}
}

func TestFutureMessageHold(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "general"}, 1_700_000_000_000)
	if err != nil {
		t.Fatal(err)
	}
	now := session.client.Now()

	_, err = session.SendMessage(ctx, ch.ID, "from the future", now+10_000)
	if err != nil {
		t.Fatal(err)
	}
	if len(session.heldMessages) != 1 {
		t.Fatalf("held messages = %d, want 1", len(session.heldMessages))
	}

	_, err = session.SendMessage(ctx, ch.ID, "too far ahead", now+2*60*60_000)
	if err != nil {
		t.Fatal(err)
	}
	if len(session.heldMessages) != 1 {
		t.Fatalf("a message beyond the horizon was held: %d", len(session.heldMessages))
	}

	// Make the hold due and drain: the message lands as if it arrived then.
	session.mu.Lock()
	for id, held := range session.heldMessages {
		// Simulate the clock reaching the message's time by rewriting its
		// timestamp to now; a real client gets there by wall-clock advance.
		r := held.rumor
		r.CreatedAt = nostr.Timestamp(now / 1000)
		for i, tag := range r.Tags {
			if len(tag) > 0 && tag[0] == "ms" {
				r.Tags[i] = nostr.Tag{"ms", "0"}
			}
		}
		r.ID = r.GetID()
		held.rumor, held.due = r, now
		session.heldMessages[id] = held
	}
	session.mu.Unlock()
	session.drainHeldMessages()
	if len(session.heldMessages) != 0 {
		t.Errorf("due message still held: %d", len(session.heldMessages))
	}
}

func TestSetChannelOverwrite(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "general"}, 1_700_000_000_000)
	if err != nil {
		t.Fatal(err)
	}
	role, err := session.CreateRole(ctx, community.Role{Name: "Chatters", Position: 1, Permissions: community.PermSendMessages | community.PermViewChannel, ScopeServer: true}, 1_700_000_001_000)
	if err != nil {
		t.Fatal(err)
	}
	member := (nostr.SecretKey{7}).Public()
	if err := session.Grant(ctx, member, [][32]byte{role.RoleID}, nil, 1_700_000_002_000); err != nil {
		t.Fatal(err)
	}
	if !session.CanInChannel(member, ch.ID, community.PermSendMessages) {
		t.Fatal("member could not send before the overwrite")
	}
	if err := session.SetChannelOverwrite(ctx, ch.ID, community.ACLEveryone, [32]byte{}, 0, community.PermSendMessages, 1_700_000_003_000); err != nil {
		t.Fatal(err)
	}
	if session.CanInChannel(member, ch.ID, community.PermSendMessages) {
		t.Error("@everyone deny did not reach ChannelPermissions")
	}
}

func TestRestrictChannelMintsWriterEpoch(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "general"}, 1_700_000_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if err := session.RestrictChannel(ctx, ch.ID, 1_700_000_001_000); err != nil {
		t.Fatalf("restrict channel: %v", err)
	}
	session.mu.Lock()
	ledger, ok := session.state.Writers[ch.ID]
	secret, hasSecret := session.writerSecrets[ch.ID][1]
	cert, hasCert := session.writerCerts[ch.ID][1]
	session.mu.Unlock()
	if !ok || len(ledger.Ledger) != 1 || ledger.Ledger[0].Epoch != 1 {
		t.Fatalf("ledger = %+v/%v", ledger, ok)
	}
	if !hasSecret || !hasCert || len(cert) != 64 {
		t.Fatalf("writer secret/cert = %v/%v (%d bytes)", hasSecret, hasCert, len(cert))
	}
	if secret == ([32]byte{}) {
		t.Error("minted writer secret is zero")
	}
	// A post in the restricted Channel is signed at the writer address and
	// carries wepoch + wcert, while encryption stays under the read key.
	wrap, rumor, err := session.SendMessageRumor(ctx, ch.ID, "posting as a writer", 1_700_000_002_000)
	if err != nil {
		t.Fatal(err)
	}
	writerKeys, err := community.ChannelWriterKeys(secret, community.Channel{ID: ch.ID}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if wrap.PubKey != writerKeys.Address {
		t.Errorf("wrap author = %x, want writer address %x", wrap.PubKey, writerKeys.Address)
	}
	foundEpoch, foundCert := false, false
	for _, tag := range rumor.Tags {
		if len(tag) == 2 && tag[0] == "wepoch" && tag[1] == "1" {
			foundEpoch = true
		}
		if len(tag) == 2 && tag[0] == "wcert" && len(tag[1]) == 128 {
			foundCert = true
		}
	}
	if !foundEpoch || !foundCert {
		t.Errorf("missing wepoch/wcert tags: %v", rumor.Tags)
	}
}

func TestHeldPostStaysOutOfHistoryInWriterWindow(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "general"}, 1_700_000_000_000)
	if err != nil {
		t.Fatal(err)
	}
	now := session.client.Now()
	if err := session.RestrictChannel(ctx, ch.ID, now); err != nil {
		t.Fatal(err)
	}
	session.mu.Lock()
	keys, err := community.ChatKeys(session.access, ch)
	session.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	msg := nostr.Event{Kind: 9, PubKey: (nostr.SecretKey{7}).Public(),
		Content: "at the read address", CreatedAt: nostr.Timestamp(now / 1000),
		Tags: nostr.Tags{{"channel", hex.EncodeToString(ch.ID[:])}, {"epoch", "0"}, wire.MS(now)}}
	msg.ID = msg.GetID()
	session.mu.Lock()
	session.applyChatFromWrapLocked(ch.ID, msg, keys.Address)
	held := len(session.heldPosts)
	session.mu.Unlock()
	if held != 1 {
		t.Fatalf("held posts = %d, want 1", held)
	}
	// An `open` dated after the post does not retroactively validate it:
	// the post's own time still falls inside the writer window, so it stays
	// held. (A held post only lands when a later fold makes it stand at its
	// own timestamp.)
	session.mu.Lock()
	ledger := session.state.Writers[ch.ID]
	cid := session.communityID
	_, prev, ok := session.state.Fold.Head(community.WritersLocator(cid, ch.ID))
	eb := community.EditionBinding(cid)
	session.mu.Unlock()
	if !ok {
		t.Fatal("no writers head")
	}
	ledger.Ledger = append(ledger.Ledger, community.LedgerEntry{Kind: "open", At: int64(now) + 1000})
	content, err := community.EncodeWritersLedger(ledger)
	if err != nil {
		t.Fatal(err)
	}
	rumor, err := community.EditionRumorMarked(session.Access().Identity.Owner, community.VSKWriters,
		community.WritersLocator(cid, ch.ID), 2, &prev, content, nil, eb, nostr.Timestamp(now/1000)+1)
	if err != nil {
		t.Fatal(err)
	}
	session.mu.Lock()
	if err := session.applyEditionLocked(ctx, rumor, true); err != nil {
		session.mu.Unlock()
		t.Fatal(err)
	}
	remaining := len(session.heldPosts)
	session.mu.Unlock()
	if remaining != 1 {
		t.Errorf("held posts after open = %d, want 1", remaining)
	}
	if posts := session.HeldPosts(ch.ID); len(posts) != 1 || posts[0].ID != msg.ID {
		t.Errorf("HeldPosts = %+v", posts)
	}
}

func TestOpenChannelDoesNotRetainShownPosts(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "general"}, 1_700_000_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := session.SendMessageRumor(ctx, ch.ID, "open post", session.client.Now()); err != nil {
		t.Fatal(err)
	}
	session.mu.Lock()
	shown := len(session.shownPosts)
	session.mu.Unlock()
	// An open Channel cannot take a post back, so retaining its live traffic
	// would only grow the Web session's heap.
	if shown != 0 {
		t.Fatalf("open channel retained %d shown posts, want 0", shown)
	}
}

func TestStopWriterTakesBackPost(t *testing.T) {
	c, session := newOwnerSession(t)
	ctx := context.Background()
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "general"}, 1_700_000_000_000)
	if err != nil {
		t.Fatal(err)
	}
	now := session.client.Now()
	if err := session.RestrictChannel(ctx, ch.ID, now); err != nil {
		t.Fatal(err)
	}
	sub := c.Subscribe()
	defer sub.Close()
	if _, _, err := session.SendMessageRumor(ctx, ch.ID, "writer post", now+100); err != nil {
		t.Fatal(err)
	}
	session.mu.Lock()
	shown := len(session.shownPosts)
	var recorded shownPost
	for _, post := range session.shownPosts {
		recorded = post
	}
	session.mu.Unlock()
	if shown != 1 {
		t.Fatalf("shown posts = %d, want 1", shown)
	}
	// The shown set keeps only what a take-back judgment reads, not the body
	// or the unrelated tags of every live message.
	if recorded.rumor.Content != "" {
		t.Errorf("shown post retained body %q", recorded.rumor.Content)
	}
	for _, tag := range recorded.rumor.Tags {
		if len(tag) > 0 && tag[0] != "wepoch" && tag[0] != "wcert" {
			t.Errorf("shown post retained unrelated tag %q", tag[0])
		}
	}
	if err := session.StopWriter(ctx, ch.ID, session.account, now+50, now+300); err != nil {
		t.Fatalf("stop writer: %v", err)
	}
	session.mu.Lock()
	ledger := session.state.Writers[ch.ID]
	remaining := len(session.shownPosts)
	session.mu.Unlock()
	if len(ledger.Ledger) != 2 || ledger.Ledger[1].Kind != "stop" {
		t.Fatalf("ledger after stop = %+v", ledger)
	}
	if remaining != 0 {
		t.Errorf("shown posts after stop = %d, want 0 (take-back)", remaining)
	}
	found := false
	for i := 0; i < 8 && !found; i++ {
		select {
		case ev := <-sub.Events():
			if _, ok := ev.(MessageRetractedEvent); ok {
				found = true
			}
		default:
		}
	}
	if !found {
		t.Error("no MessageRetractedEvent emitted")
	}
}

func TestOpenChannelWritersEdition(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "general"}, 1_700_000_000_000)
	if err != nil {
		t.Fatal(err)
	}
	now := session.client.Now()
	if err := session.RestrictChannel(ctx, ch.ID, now); err != nil {
		t.Fatal(err)
	}
	if err := session.OpenChannelWriters(ctx, ch.ID, now+1000); err != nil {
		t.Fatal(err)
	}
	session.mu.Lock()
	ledger := session.state.Writers[ch.ID]
	session.mu.Unlock()
	if len(ledger.Ledger) != 2 || ledger.Ledger[1].Kind != "open" {
		t.Fatalf("ledger after open = %+v", ledger)
	}
}

// newGenesisSession returns an owner session on a Roles v2 Roster, the shape a
// community created today has (PublishGenesis activates the revision).
func newGenesisSession(t *testing.T) *Session {
	t.Helper()
	_, session := newOwnerSession(t)
	if _, err := session.PublishGenesis(context.Background(), "Testville", 1_700_000_000_000); err != nil {
		t.Fatalf("genesis: %v", err)
	}
	if !session.state.Roster.RolesV2Active() {
		t.Fatal("genesis did not activate Roles v2")
	}
	return session
}

// TestCreatePrivateChannelSealsMetadata covers born-private Channels on Roles
// v2: the key is minted at epoch 1 and the genesis edition is sealed, so the
// name, forum view, place and custom fields never ride the Control Plane in
// the clear (CORD-03 §2).
func TestCreatePrivateChannelSealsMetadata(t *testing.T) {
	session := newGenesisSession(t)
	ctx := context.Background()
	category := [32]byte{0x42}
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{
		Name:    "secret forum",
		Private: true,
		Custom:  map[string]json.RawMessage{"armada.git": json.RawMessage(`{"repositories":[]}`)},
		Extra: map[string]json.RawMessage{
			"view":     json.RawMessage(`"forum"`),
			"topic":    json.RawMessage(`"Release notes"`),
			"position": json.RawMessage(`"M"`),
			"category": json.RawMessage(`"` + hex.EncodeToString(category[:]) + `"`),
		},
	}, 1_700_000_001_000)
	if err != nil {
		t.Fatalf("create private channel: %v", err)
	}
	if !ch.Private || ch.Key == nil || ch.Epoch != 1 {
		t.Fatalf("born-private channel = %+v, want epoch 1 with a key", ch)
	}
	meta, ok := session.ChannelMetadata(ch.ID)
	if !ok || meta.Sealed == "" || meta.SealedEpoch != 1 {
		t.Fatalf("sealed metadata = %+v, ok = %v", meta, ok)
	}
	if meta.Creator == nil || *meta.Creator != [32]byte(session.account) {
		t.Errorf("creator = %v, want the creator", meta.Creator)
	}
	if meta.Name != "secret forum" || meta.View() != "forum" ||
		meta.Topic() != "Release notes" || meta.Position() != "M" {
		t.Errorf("opened metadata = %+v", meta)
	}
	if got := meta.CategoryID(); got != category {
		t.Errorf("category = %x, want %x", got, category)
	}
	if got := string(meta.Custom["armada.git"]); got != `{"repositories":[]}` {
		t.Errorf("custom = %s, want preserved", got)
	}
}

// TestUpdatePrivateChannelKeepsSeal covers edits after the conversion: a
// rename and a view change are sealed under the held key, and the conversion
// markers stay with the Channel.
func TestUpdatePrivateChannelKeepsSeal(t *testing.T) {
	session := newGenesisSession(t)
	ctx := context.Background()
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{
		Name:    "secret forum",
		Private: true,
		Extra:   map[string]json.RawMessage{"view": json.RawMessage(`"forum"`), "topic": json.RawMessage(`"Notes"`)},
	}, 1_700_000_001_000)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := session.UpdateChannel(ctx, ch.ID, community.ChannelDefinition{
		Name:    "renamed",
		Private: true,
		Extra:   map[string]json.RawMessage{"view": json.RawMessage(`"chat"`)},
	}, 1_700_000_002_000)
	if err != nil {
		t.Fatalf("update private channel: %v", err)
	}
	if !updated.Private || updated.Key == nil || updated.Epoch != 1 {
		t.Fatalf("updated channel = %+v", updated)
	}
	meta, _ := session.ChannelMetadata(ch.ID)
	if meta.Sealed == "" {
		t.Fatal("private edit republished plain metadata")
	}
	if meta.Name != "renamed" || meta.View() != "chat" {
		t.Errorf("metadata = %+v, want the sealed edit", meta)
	}
	if meta.Topic() != "Notes" {
		t.Errorf("topic = %q, want preserved", meta.Topic())
	}
	if meta.Creator == nil || *meta.Creator != [32]byte(session.account) {
		t.Errorf("creator = %v, want kept across the edit", meta.Creator)
	}
}

// TestUpdateChannelToPrivateSeals covers the edit-dialog path: flipping a
// public forum to private must rotate the key and seal the merged definition
// in one edition, not publish a plain visibility flip.
func TestUpdateChannelToPrivateSeals(t *testing.T) {
	session := newGenesisSession(t)
	ctx := context.Background()
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{
		Name: "discussions",
		Extra: map[string]json.RawMessage{
			"view":  json.RawMessage(`"forum"`),
			"topic": json.RawMessage(`"Release notes"`),
		},
	}, 1_700_000_001_000)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := session.UpdateChannel(ctx, ch.ID, community.ChannelDefinition{
		Name:    "staff forum",
		Private: true,
	}, 1_700_000_002_000)
	if err != nil {
		t.Fatalf("make private: %v", err)
	}
	if !updated.Private || updated.Key == nil || updated.Epoch != 1 {
		t.Fatalf("converted channel = %+v", updated)
	}
	meta, _ := session.ChannelMetadata(ch.ID)
	if meta.Sealed == "" {
		t.Fatal("conversion published plain metadata")
	}
	if meta.Name != "staff forum" || meta.View() != "forum" || meta.Topic() != "Release notes" {
		t.Errorf("sealed definition = %+v", meta)
	}
	if meta.Creator == nil || *meta.Creator != [32]byte(session.account) {
		t.Errorf("creator = %v, want the converter", meta.Creator)
	}
	if meta.PublicUntil == 0 {
		t.Error("conversion did not record public_until")
	}
}

// TestUpdateChannelToPublicKeepsView covers the reverse flip: the plain edition
// keeps the metadata a sealed edition carried and drops the key.
func TestUpdateChannelToPublicKeepsView(t *testing.T) {
	session := newGenesisSession(t)
	ctx := context.Background()
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{
		Name:    "secret",
		Private: true,
		Extra:   map[string]json.RawMessage{"view": json.RawMessage(`"forum"`)},
	}, 1_700_000_001_000)
	if err != nil {
		t.Fatal(err)
	}
	public, err := session.UpdateChannel(ctx, ch.ID, community.ChannelDefinition{
		Name:    "secret",
		Private: false,
	}, 1_700_000_002_000)
	if err != nil {
		t.Fatalf("make public: %v", err)
	}
	if public.Private || public.Key != nil {
		t.Fatalf("public channel = %+v", public)
	}
	meta, _ := session.ChannelMetadata(ch.ID)
	if meta.Sealed != "" {
		t.Error("public channel kept a seal")
	}
	if meta.View() != "forum" {
		t.Errorf("view = %q, want forum preserved", meta.View())
	}
}

func TestMakeChannelPrivate(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()
	category := [32]byte{0x42}
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{
		Name:   "discussions",
		Custom: map[string]json.RawMessage{"armada.git": json.RawMessage(`{"repositories":[]}`)},
		Extra: map[string]json.RawMessage{
			"view":     json.RawMessage(`"forum"`),
			"topic":    json.RawMessage(`"Release notes"`),
			"position": json.RawMessage(`"M"`),
			"category": json.RawMessage(`"` + hex.EncodeToString(category[:]) + `"`),
		},
	}, 1_700_000_000_000)
	if err != nil {
		t.Fatal(err)
	}
	at := session.client.Now()
	if err := session.MakeChannelPrivate(ctx, ch.ID, at); err != nil {
		t.Fatalf("make private: %v", err)
	}
	session.mu.Lock()
	current := session.channels[ch.ID]
	meta := session.state.Channel[ch.ID]
	session.mu.Unlock()
	if !current.Private || current.Key == nil || current.Epoch != 1 {
		t.Fatalf("channel after conversion = %+v", current)
	}
	// A legacy Roster keeps private metadata in the plain form (CORD-03 §2).
	if meta.Sealed != "" {
		t.Fatalf("legacy conversion sealed metadata: %+v", meta)
	}
	if meta.Name != "discussions" {
		t.Errorf("name after conversion = %q", meta.Name)
	}
	// The conversion carries every plain-form field (CORD-03 §2).
	if got := meta.View(); got != "forum" {
		t.Errorf("view after conversion = %q, want forum", got)
	}
	if got := meta.Topic(); got != "Release notes" {
		t.Errorf("topic after conversion = %q", got)
	}
	if got := meta.Position(); got != "M" {
		t.Errorf("position after conversion = %q", got)
	}
	if got := meta.CategoryID(); got != category {
		t.Errorf("category after conversion = %x, want %x", got, category)
	}
	if got := string(meta.Custom["armada.git"]); got != `{"repositories":[]}` {
		t.Errorf("custom after conversion = %s, want preserved", got)
	}
}

func TestAccessPlaneScopesRegistered(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "general"}, 1_700_000_000_000)
	if err != nil {
		t.Fatal(err)
	}
	scopes, err := session.scopes()
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, sc := range scopes {
		if sc.access && sc.channel == ch.ID && sc.address != nostr.ZeroPK {
			found++
		}
	}
	if found != 1 {
		t.Errorf("access scopes for channel = %d, want 1", found)
	}
}

func TestBackfillChannelAccess(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "secret", Private: true}, 1_700_000_000_000)
	if err != nil {
		t.Fatal(err)
	}
	role, err := session.CreateRole(ctx, community.Role{
		Name: "Readers", Position: 1, Permissions: community.PermViewChannel | community.PermSendMessages, ScopeServer: true,
	}, 1_700_000_001_000)
	if err != nil {
		t.Fatal(err)
	}
	member := (nostr.SecretKey{7}).Public()
	if err := session.Grant(ctx, member, [][32]byte{role.RoleID}, nil, 1_700_000_002_000); err != nil {
		t.Fatal(err)
	}
	now := session.client.Now()
	// VIEW_CHANNEL on a private Channel comes only from a role overwrite
	// (CORD-04 §8), not from the server-wide role bit.
	if err := session.SetChannelOverwrite(ctx, ch.ID, community.ACLRole, role.RoleID,
		community.PermViewChannel, 0, 1_700_000_003_000); err != nil {
		t.Fatal(err)
	}
	session.state.Guest.Observe(member, now)
	published, err := session.BackfillChannelAccess(ctx, ch.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if published < 1 {
		t.Errorf("backstop deliveries = %d, want at least 1", published)
	}
}

func TestRetireLinksOnSever(t *testing.T) {
	ctx := context.Background()
	cid := [32]byte{0x42}
	old := invite.InviteEntry{
		Token: [16]byte{1}, SignerSK: nostr.SecretKey{0x11},
		CommunityID: cid, URL: "https://example/invite/old", Epoch: 1,
	}
	fresh := invite.InviteEntry{
		Token: [16]byte{2}, SignerSK: nostr.SecretKey{0x12},
		CommunityID: cid, URL: "https://example/invite/fresh", Epoch: 2,
	}
	list := invite.InviteList{Entries: []invite.InviteEntry{old, fresh}}
	updated, events, err := RetireLinksOnSever(ctx, list, cid, 2, 1_700_000_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || len(updated.Entries) != 1 || updated.Entries[0].Token != fresh.Token {
		t.Fatalf("updated list = %+v, events = %d", updated, len(events))
	}
	if len(updated.Tombstones) != 1 || updated.Tombstones[0].Token != old.Token {
		t.Errorf("tombstones = %+v", updated.Tombstones)
	}
	found := false
	for _, tag := range events[0].Tags {
		if len(tag) == 2 && tag[0] == "vsk" && tag[1] == fmt.Sprint(invite.VSKInviteRevoked) {
			found = true
		}
	}
	if !found {
		t.Errorf("revocation event tags = %v", events[0].Tags)
	}
}

func TestPrivateEpochNeverReused(t *testing.T) {
	session := newGenesisSession(t)
	ctx := context.Background()
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "general"}, 1_700_000_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if err := session.MakeChannelPrivate(ctx, ch.ID, session.client.Now()); err != nil {
		t.Fatal(err)
	}
	if got := session.state.PrivateEpoch[ch.ID]; got != 1 {
		t.Errorf("private epoch = %d, want 1", got)
	}
	// Back to public, then private again: the epoch must advance to 2.
	if _, err := session.UpdateChannel(ctx, ch.ID, community.ChannelDefinition{Name: "general", Private: false}, session.client.Now()+1000); err != nil {
		t.Fatal(err)
	}
	if err := session.MakeChannelPrivate(ctx, ch.ID, session.client.Now()+2000); err != nil {
		t.Fatal(err)
	}
	session.mu.Lock()
	epoch := session.channels[ch.ID].Epoch
	session.mu.Unlock()
	if epoch != 2 {
		t.Errorf("second conversion epoch = %d, want 2", epoch)
	}
}

func TestInviteListPersistence(t *testing.T) {
	c, _ := newOwnerSession(t)
	ctx := context.Background()
	account := (nostr.SecretKey{3}).Public()
	list := invite.InviteList{Entries: []invite.InviteEntry{{
		Token: [16]byte{1}, SignerSK: nostr.SecretKey{0x11},
		CommunityID: [32]byte{0x42}, URL: "https://example/invite/x", Epoch: 2,
	}}}
	if err := c.SaveInviteList(ctx, account, list); err != nil {
		t.Fatal(err)
	}
	loaded, err := c.LoadInviteList(ctx, account)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Entries) != 1 || loaded.Entries[0].Epoch != 2 || loaded.Entries[0].Token != [16]byte{1} {
		t.Errorf("loaded list = %+v", loaded)
	}
}
