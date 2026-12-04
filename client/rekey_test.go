package client

import (
	"context"
	"errors"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

// TestRotateChannelKeyFollowsViewPermission covers the standalone rotation
// (CORD-03 §2): a leaked key or a lost VIEW_CHANNEL can be revoked for one
// private channel without a whole-community Refounding, and the next key goes
// only to viewers.
func TestRotateChannelKeyFollowsViewPermission(t *testing.T) {
	ctx := context.Background()
	c, session := newOwnerSession(t)
	if _, err := session.PublishGenesis(ctx, "Testville", 1_700_000_000_000); err != nil {
		t.Fatalf("genesis: %v", err)
	}
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{
		Name:    "secret",
		Private: true,
	}, 1_700_000_001_000)
	if err != nil {
		t.Fatalf("create private channel: %v", err)
	}
	public, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "general"}, 1_700_000_001_500)
	if err != nil {
		t.Fatalf("create public channel: %v", err)
	}

	viewerKey := nostr.SecretKey{4}
	viewer := viewerKey.Public()
	outsiderKey := nostr.SecretKey{5}
	for _, sk := range []nostr.SecretKey{viewerKey, outsiderKey} {
		if _, err := c.AddAccount(sk); err != nil {
			t.Fatalf("add account: %v", err)
		}
		wrap := guestbookWrap(t, session.Access(),
			guestbookRumor(t, sk, community.KindJoinLeave, "join", 1_700_000_002_000), sk)
		if err := session.ApplyOpened(ctx, community.PlaneGuestbook, [32]byte{},
			openGuestbook(t, session.Access(), wrap)); err != nil {
			t.Fatalf("apply join: %v", err)
		}
	}
	if err := session.SetChannelOverwrite(ctx, ch.ID, community.ACLMember,
		[32]byte(viewer), community.PermViewChannel, 0, 1_700_000_003_000); err != nil {
		t.Fatalf("grant view: %v", err)
	}
	prior := session.Access()
	oldKey := *ch.Key

	epoch, err := session.RotateChannelKey(ctx, ch.ID, 1_700_000_004_000)
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}
	if epoch != ch.Epoch+1 {
		t.Fatalf("epoch = %d, want %d", epoch, ch.Epoch+1)
	}
	rotated, ok := session.ChannelMetadata(ch.ID)
	if !ok || rotated.Name != "secret" {
		t.Fatalf("metadata after rotation = %+v (ok=%v)", rotated, ok)
	}
	if rotated.SealedEpoch != epoch {
		t.Fatalf("sealed epoch = %d, want %d", rotated.SealedEpoch, epoch)
	}
	held := session.Channels()
	var heldKey *[32]byte
	for _, candidate := range held {
		if candidate.ID == ch.ID {
			heldKey = candidate.Key
		}
	}
	if heldKey == nil || *heldKey == oldKey {
		t.Fatal("owner key did not rotate")
	}

	adopt := func(sk nostr.SecretKey) (*Session, int, uint64) {
		t.Helper()
		memberSession, err := c.OpenSession(sk.Public(), memberView(prior))
		if err != nil {
			t.Fatalf("member session: %v", err)
		}
		if err := memberSession.Load(ctx); err != nil {
			t.Fatalf("member load: %v", err)
		}
		if err := memberSession.AddChannel(community.Channel{
			ID: ch.ID, Private: true, Key: &oldKey, Epoch: ch.Epoch,
		}); err != nil {
			t.Fatalf("member channel: %v", err)
		}
		advanced, err := memberSession.AdoptChannelRekeys(ctx)
		if err != nil {
			t.Fatalf("adopt: %v", err)
		}
		ep := uint64(0)
		for _, candidate := range memberSession.Channels() {
			if candidate.ID == ch.ID {
				ep = candidate.Epoch
			}
		}
		return memberSession, advanced, ep
	}
	viewerSession, advanced, got := adopt(viewerKey)
	if advanced != 1 || got != epoch {
		t.Fatalf("viewer adoption = %d, epoch %d; want 1, %d", advanced, got, epoch)
	}
	outsiderSession, advanced, got := adopt(outsiderKey)
	if advanced != 0 || got != ch.Epoch {
		t.Fatalf("outsider adoption = %d, epoch %d; want 0, %d", advanced, got, ch.Epoch)
	}
	_ = viewerSession.Close()

	// A public channel has no key to rotate, and a non-staff account may not
	// rotate one.
	if _, err := session.RotateChannelKey(ctx, public.ID, 1_700_000_005_000); !errors.Is(err, ErrChannelNotPrivate) {
		t.Fatalf("rotate public = %v, want ErrChannelNotPrivate", err)
	}
	if _, err := outsiderSession.RotateChannelKey(ctx, ch.ID, 1_700_000_006_000); !errors.Is(err, ErrNotStaff) {
		t.Fatalf("non-staff rotate = %v, want ErrNotStaff", err)
	}
	_ = outsiderSession.Close()
}

// TestRefoundPrivateChannelKeysFollowViewPermission covers CORD-03 §2 with
// CORD-06 §3: a channel key is the read capability, so a refounding must hand
// the next key only to survivors who may view the channel, not to every
// survivor.
func TestRefoundPrivateChannelKeysFollowViewPermission(t *testing.T) {
	for _, granted := range []bool{false, true} {
		name := "denied"
		if granted {
			name = "granted"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			c, session := newOwnerSession(t)
			if _, err := session.PublishGenesis(ctx, "Testville", 1_700_000_000_000); err != nil {
				t.Fatalf("genesis: %v", err)
			}
			ch, err := session.CreateChannel(ctx, community.ChannelDefinition{
				Name:    "secret",
				Private: true,
			}, 1_700_000_001_000)
			if err != nil {
				t.Fatalf("create private channel: %v", err)
			}
			if !ch.Private || ch.Key == nil {
				t.Fatalf("channel = %+v", ch)
			}

			memberKey := nostr.SecretKey{4}
			member := memberKey.Public()
			if _, err := c.AddAccount(memberKey); err != nil {
				t.Fatalf("add member: %v", err)
			}
			// The member is a survivor, so the refounding must consider them.
			wrap := guestbookWrap(t, session.Access(),
				guestbookRumor(t, memberKey, community.KindJoinLeave, "join", 1_700_000_002_000), memberKey)
			if err := session.ApplyOpened(ctx, community.PlaneGuestbook, [32]byte{},
				openGuestbook(t, session.Access(), wrap)); err != nil {
				t.Fatalf("apply join: %v", err)
			}
			if granted {
				if err := session.SetChannelOverwrite(ctx, ch.ID, community.ACLMember,
					[32]byte(member), community.PermViewChannel, 0, 1_700_000_003_000); err != nil {
					t.Fatalf("grant view: %v", err)
				}
			}

			prior := session.Access()
			oldKey := *ch.Key
			if _, err := session.Refound(ctx, RefoundOptions{At: 1_700_000_004_000}); err != nil {
				t.Fatalf("refound: %v", err)
			}

			memberSession, err := c.OpenSession(member, memberView(prior))
			if err != nil {
				t.Fatalf("member session: %v", err)
			}
			if err := memberSession.AddChannel(community.Channel{
				ID: ch.ID, Private: true, Key: &oldKey, Epoch: ch.Epoch,
			}); err != nil {
				t.Fatalf("member channel: %v", err)
			}
			if adopted, err := memberSession.AdoptBaseRekey(ctx); err != nil || !adopted {
				t.Fatalf("base adopt = %v, %v", adopted, err)
			}
			advanced, err := memberSession.AdoptChannelRekeys(ctx)
			if err != nil {
				t.Fatalf("channel rekeys: %v", err)
			}
			got := memberSession.Channels()[0]
			if granted {
				if advanced != 1 || got.Epoch != ch.Epoch+1 || *got.Key == oldKey {
					t.Fatalf("entitled member did not rotate: advanced=%d channel=%+v", advanced, got)
				}
				return
			}
			if advanced != 0 || got.Epoch != ch.Epoch {
				t.Fatalf("non-viewer received the next key: advanced=%d channel=%+v", advanced, got)
			}
		})
	}
}

// TestRefoundDerivedMembersKeepsJoiners covers a live failure: the refounder
// must derive its recipient set from the folded Guestbook (joiners learned
// from the Control/Guestbook planes), not from an empty local state, or it
// rolls the community without the very members it means to keep.
func TestRefoundDerivedMembersKeepsJoiners(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })

	ownerKey := nostr.SecretKey{3}
	memberKey := nostr.SecretKey{4}
	member := memberKey.Public()

	first, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("first client: %v", err)
	}
	owner, _ := first.AddAccount(ownerKey)
	session, err := first.CreateCommunity(owner, CommunityOptions{})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := session.SetMetadata(ctx, community.Metadata{Name: "Refound"}, first.Now()); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	prior := session.Access()

	// The joiner reaches the owner through the Guestbook plane.
	wrap := guestbookWrap(t, session.Access(), guestbookRumor(t, memberKey, community.KindJoinLeave, "join", 1_700_000_000_000), memberKey)
	if err := session.ApplyOpened(ctx, community.PlaneGuestbook, [32]byte{}, openGuestbook(t, session.Access(), wrap)); err != nil {
		t.Fatalf("apply join: %v", err)
	}

	// A fresh process on the same store must recover the joiner from disk.
	second, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("second client: %v", err)
	}
	if _, err := second.AddAccount(ownerKey); err != nil {
		t.Fatalf("account: %v", err)
	}
	restored, err := second.Restore(ctx)
	if err != nil || len(restored) != 1 {
		t.Fatalf("restore: %v, %d sessions", err, len(restored))
	}
	rs := restored[0]
	if err := rs.Load(ctx); err != nil {
		t.Fatalf("load: %v", err)
	}
	if !containsPubKey(rs.Members(), member) {
		t.Fatalf("joiner missing from folded memberlist: %v", rs.Members())
	}

	// Refound with a derived recipient set, cutting off a non-member.
	removedKey := nostr.SecretKey{5}
	removed := removedKey.Public()
	if _, err := rs.Refound(ctx, RefoundOptions{Removed: []nostr.PubKey{removed}, At: second.Now()}); err != nil {
		t.Fatalf("refound: %v", err)
	}

	if _, err := second.AddAccount(memberKey); err != nil {
		t.Fatalf("member account: %v", err)
	}
	memberSession, err := second.OpenSession(member, memberView(prior))
	if err != nil {
		t.Fatalf("member session: %v", err)
	}
	adopted, err := memberSession.AdoptBaseRekey(ctx)
	if err != nil || !adopted {
		t.Fatalf("joiner did not adopt the rotation: %v, %v", adopted, err)
	}
}

// TestAdoptAccessDemotesStalePublicChannel covers the Announcements failure:
// a Community List snapshot can describe a now-public Channel as private with
// an obsolete key. The new epoch's Control Plane may not be folded yet when the
// rotation lands, so the already-folded public definition must survive the
// state reset or the Channel keeps deriving its Chat Plane from the stale key
// and none of its post-rotation messages are readable.
func TestAdoptAccessDemotesStalePublicChannel(t *testing.T) {
	ctx := context.Background()
	c, err := New(Config{Pool: newFakePool(), Store: store.NewMemStore()})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	t.Cleanup(func() { _ = c.cfg.Store.Close() })
	owner, _ := c.AddAccount(nostr.SecretKey{3})
	session, err := c.CreateCommunity(owner, CommunityOptions{})
	if err != nil {
		t.Fatalf("create community: %v", err)
	}
	if err := session.SetMetadata(ctx, community.Metadata{Name: "With announcements"}, c.Now()); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "announcements"}, c.Now())
	if err != nil {
		t.Fatalf("create channel: %v", err)
	}
	meta, ok := session.state.Channel[ch.ID]
	if !ok || meta.Private {
		t.Fatalf("owner's folded channel = %+v, want public", meta)
	}
	prior := session.Access()

	member, _ := c.AddAccount(nostr.SecretKey{4})
	memberSession, err := c.OpenSession(member, memberView(prior))
	if err != nil {
		t.Fatalf("member session: %v", err)
	}
	stale := [32]byte{0x11}
	if err := memberSession.AddChannel(community.Channel{ID: ch.ID, Private: true, Key: &stale}); err != nil {
		t.Fatalf("stale channel: %v", err)
	}
	// The member has already folded the Control Plane in the outgoing epoch,
	// but has not yet received the new epoch's compacted editions.
	memberSession.state.Channel[ch.ID] = meta

	to, err := community.RollAccess(prior)
	if err != nil {
		t.Fatalf("roll access: %v", err)
	}
	if err := memberSession.adoptAccess(to, nil); err != nil {
		t.Fatalf("adopt access: %v", err)
	}
	got := memberSession.Channels()
	if len(got) != 1 || got[0].Private || got[0].Key != nil {
		t.Fatalf("channel after rotation = %+v, want public with no key", got)
	}
	// The public Chat Plane now follows the new community_root.
	sc, ok := memberSession.chatScopeFor(ch.ID)
	if !ok {
		t.Fatal("no chat scope after rotation")
	}
	want, err := community.ChatKeys(to, community.Channel{ID: ch.ID})
	if err != nil {
		t.Fatalf("want chat keys: %v", err)
	}
	if sc.address != want.Address {
		t.Fatalf("chat scope = %s, want %s", sc.address, want.Address)
	}
}

// TestChannelRekeyAfterBaseAdoption covers a live rotation whose base wrap
// arrives before the per-channel wraps (the publication order is base first).
// A channel rekey is sealed under the prior root, so the member must retain it
// to adopt the channel key even after the base rotation advanced the root.
func TestChannelRekeyAfterBaseAdoption(t *testing.T) {
	ctx := context.Background()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, _ := c.AddAccount(nostr.SecretKey{3})
	channelID := [32]byte{7}
	channelKey := [32]byte{0x42}
	session, err := c.CreateCommunity(owner, CommunityOptions{
		Channels: []community.Channel{{ID: channelID, Private: true, Key: &channelKey}},
	})
	if err != nil {
		t.Fatalf("create community: %v", err)
	}
	if err := session.SetMetadata(ctx, community.Metadata{Name: "Refound"}, c.Now()); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	prior := session.Access()

	member, _ := c.AddAccount(nostr.SecretKey{4})
	removed, _ := c.AddAccount(nostr.SecretKey{5})
	if _, err := session.Refound(ctx, RefoundOptions{
		Removed: []nostr.PubKey{removed},
		Members: []nostr.PubKey{owner, member, removed},
		Staff:   []nostr.PubKey{owner},
		At:      c.Now(),
	}); err != nil {
		t.Fatalf("refound: %v", err)
	}

	memberSession, err := c.OpenSession(member, memberView(prior))
	if err != nil {
		t.Fatalf("member session: %v", err)
	}
	if err := memberSession.AddChannel(community.Channel{ID: channelID, Private: true, Key: &channelKey}); err != nil {
		t.Fatalf("member channel: %v", err)
	}
	// The wrong (but common live) order: base first, channel afterwards.
	adopted, err := memberSession.AdoptBaseRekey(ctx)
	if err != nil || !adopted {
		t.Fatalf("base adopt = %v, %v", adopted, err)
	}
	if got := memberSession.channelRekeyRoot(); got != prior.CommunityRoot {
		t.Fatalf("rekey root = %x, want prior root %x", got, prior.CommunityRoot)
	}

	// A restart between the base wrap and the channel wraps must not lose the
	// root the channel rekey was sealed under.
	restarted, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("restart client: %v", err)
	}
	restarted.AddAccount(nostr.SecretKey{4})
	restored, err := restarted.Restore(ctx)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	memberSession = nil
	for _, s := range restored {
		if s.Account() == member && s.CommunityID() == session.CommunityID() {
			memberSession = s
			break
		}
	}
	if memberSession == nil {
		t.Fatalf("member session missing after restore (%d sessions)", len(restored))
	}
	if got := memberSession.channelRekeyRoot(); got != prior.CommunityRoot {
		t.Fatalf("restored rekey root = %x, want prior root %x", got, prior.CommunityRoot)
	}
	if n, err := memberSession.AdoptChannelRekeys(ctx); err != nil || n != 1 {
		t.Fatalf("late channel rekey = %d, %v", n, err)
	}
	mc := memberSession.Channels()[0]
	if mc.Epoch != 1 || *mc.Key == channelKey {
		t.Fatalf("member channel not rotated after base adoption: %+v", mc)
	}
}

func TestRefoundAndAdopt(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	ctx := context.Background()
	ownerKey := nostr.SecretKey{3}
	owner, _ := c.AddAccount(ownerKey)
	channelKey := [32]byte{0x42}
	channelID := [32]byte{7}
	session, err := c.CreateCommunity(owner, CommunityOptions{
		Channels: []community.Channel{{ID: channelID, Private: true, Key: &channelKey}},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// A genesis Control edition so the compaction has a head.
	if err := session.SetMetadata(ctx, community.Metadata{Name: "Refound"}, c.Now()); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	prior := session.Access()

	memberKey := nostr.SecretKey{4}
	member, _ := c.AddAccount(memberKey)
	removedKey := nostr.SecretKey{5}
	removed, _ := c.AddAccount(removedKey)

	newAccess, err := session.Refound(ctx, RefoundOptions{
		Removed: []nostr.PubKey{removed},
		Members: []nostr.PubKey{owner, member, removed},
		Staff:   []nostr.PubKey{owner},
		At:      c.Now(),
	})
	if err != nil {
		t.Fatalf("refound: %v", err)
	}
	if newAccess.RootEpoch != prior.RootEpoch+1 || newAccess.CommunityRoot == prior.CommunityRoot {
		t.Fatalf("rolled access = %#v", newAccess)
	}
	if session.Access().RootEpoch != newAccess.RootEpoch {
		t.Fatalf("owner did not adopt the new epoch")
	}
	ownerChannel := session.Channels()[0]
	if !ownerChannel.Private || ownerChannel.Epoch != 1 || *ownerChannel.Key == channelKey {
		t.Fatalf("owner channel not rotated: %#v", ownerChannel)
	}

	// A surviving member adopts the channel rekey, then the base rotation.
	memberAccess := memberView(prior)
	memberSession, err := c.OpenSession(member, memberAccess)
	if err != nil {
		t.Fatalf("member session: %v", err)
	}
	if err := memberSession.AddChannel(community.Channel{ID: channelID, Private: true, Key: &channelKey}); err != nil {
		t.Fatalf("member channel: %v", err)
	}
	if n, err := memberSession.AdoptChannelRekeys(ctx); err != nil || n != 1 {
		t.Fatalf("channel rekey = %d, %v", n, err)
	}
	if mc := memberSession.Channels()[0]; mc.Epoch != 1 || *mc.Key == channelKey {
		t.Fatalf("member channel not rotated: %#v", mc)
	}
	adopted, err := memberSession.AdoptBaseRekey(ctx)
	if err != nil || !adopted {
		t.Fatalf("base adopt = %v, %v", adopted, err)
	}
	if got := memberSession.Access(); got.RootEpoch != newAccess.RootEpoch || got.CommunityRoot != newAccess.CommunityRoot {
		t.Fatalf("member access = epoch %d, want %d", got.RootEpoch, newAccess.RootEpoch)
	}

	// A removed member has no blob in the complete rotation.
	removedSession, err := c.OpenSession(removed, memberView(prior))
	if err != nil {
		t.Fatalf("removed session: %v", err)
	}
	adoptedRemoved, err := removedSession.AdoptBaseRekey(ctx)
	if err != nil {
		t.Fatalf("removed adopt: %v", err)
	}
	if adoptedRemoved {
		t.Fatalf("removed member adopted a rotation")
	}
}
