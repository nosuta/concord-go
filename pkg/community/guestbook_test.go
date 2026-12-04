package community

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/ckdf"
	"github.com/nosuta/concord-go/pkg/giftwrap"
	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// gbRumor builds a signed-id rumor with an ms tag for guestbook folding.
func gbRumor(t *testing.T, sk nostr.SecretKey, kind nostr.Kind, content string, sec int64, ms int, tags ...nostr.Tag) nostr.Event {
	t.Helper()
	tags = append(tags, wire.MS(wire.Millis(sec*1000+int64(ms))))
	e := nostr.Event{
		Kind:      kind,
		PubKey:    sk.Public(),
		CreatedAt: nostr.Timestamp(sec),
		Content:   content,
		Tags:      tags,
	}
	e.ID = e.GetID()
	if !e.CheckID() {
		t.Fatal("test rumor id mismatch")
	}
	return e
}

func TestGuestbookCoalesce(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	roster := NewRoster(access.Identity.ID, owner.Public())
	now := wire.Millis(time.Now().UnixMilli())
	g := NewGuestbookFold(now, roster, owner.Public())

	alice := nostr.SecretKey{3}
	bob := nostr.SecretKey{4}

	// Alice joins then leaves; Bob leaves (never joined).
	a1 := gbRumor(t, alice, KindJoinLeave, "join", 100, 0)
	a2 := gbRumor(t, alice, KindJoinLeave, "leave", 200, 0)
	b1 := gbRumor(t, bob, KindJoinLeave, "leave", 150, 0)
	for _, e := range []nostr.Event{a1, a2, b1} {
		if err := g.Apply(e); err != nil {
			t.Fatal(err)
		}
	}
	st, ok := g.State(alice.Public())
	if !ok || st.Present {
		t.Fatal("alice's newest leave must win")
	}
	if st, _ := g.State(bob.Public()); st.Present {
		t.Fatal("leave with no join is still not present")
	}

	// Out-of-order delivery: an older join arriving late must not win.
	if err := g.Apply(gbRumor(t, alice, KindJoinLeave, "join", 100, 500)); err != nil {
		t.Fatal(err)
	}
	if st, _ := g.State(alice.Public()); st.Present {
		t.Fatal("stale join must not resurrect a newer leave")
	}

	// Observation counts forward only: activity after the leave re-adds.
	g.Observe(alice.Public(), wire.Millis(300*1000))
	if st, _ := g.State(alice.Public()); !st.Present {
		t.Fatal("post-leave activity must re-add alice")
	}
	// Old observation cannot resurrect a departed member.
	carol := nostr.SecretKey{5}
	g.Apply(gbRumor(t, carol, KindJoinLeave, "join", 100, 0))
	g.Apply(gbRumor(t, carol, KindJoinLeave, "leave", 400, 0))
	g.Observe(carol.Public(), wire.Millis(200*1000))
	if st, _ := g.State(carol.Public()); st.Present {
		t.Fatal("pre-leave observation must not resurrect carol")
	}

	_ = bob
}

func TestGuestbookInviteAttribution(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	roster := NewRoster(access.Identity.ID, owner.Public())
	now := wire.Millis(time.Now().UnixMilli())
	g := NewGuestbookFold(now, roster, owner.Public())

	creator := nostr.SecretKey{7}.Public()
	alice := nostr.SecretKey{3}
	bob := nostr.SecretKey{4}
	carol := nostr.SecretKey{5}
	inviteTag := nostr.Tag{"invite", creator.Hex(), "lobby"}

	// Alice joins through the lobby link, Bob joins untagged, Carol is banned.
	for _, e := range []nostr.Event{
		gbRumor(t, alice, KindJoinLeave, "join", 100, 0, inviteTag),
		gbRumor(t, bob, KindJoinLeave, "join", 100, 0),
		gbRumor(t, carol, KindJoinLeave, "join", 100, 0, inviteTag),
	} {
		if err := g.Apply(e); err != nil {
			t.Fatal(err)
		}
	}
	g.SetBans(Banlist{Members: []nostr.PubKey{carol.Public()}})

	got := g.InviteAttributions()
	if len(got) != 1 {
		t.Fatalf("attributions = %#v, want only Alice", got)
	}
	if attribution, ok := got[alice.Public()]; !ok || attribution.Creator != creator ||
		attribution.Label != "lobby" {
		t.Fatalf("alice attribution = %#v (ok=%v)", attribution, ok)
	}

	// A newer untagged join replaces the attribution, and a leave clears it.
	if err := g.Apply(gbRumor(t, alice, KindJoinLeave, "leave", 200, 0)); err != nil {
		t.Fatal(err)
	}
	if got := g.InviteAttributions(); len(got) != 0 {
		t.Fatalf("attribution survived a leave: %#v", got)
	}
	if err := g.Apply(gbRumor(t, alice, KindJoinLeave, "join", 300, 0)); err != nil {
		t.Fatal(err)
	}
	if got := g.InviteAttributions(); len(got) != 0 {
		t.Fatalf("untagged rejoin kept a stale attribution: %#v", got)
	}
}

func TestGuestbookKickAndBanAndFuture(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	roster := NewRoster(access.Identity.ID, owner.Public())
	now := wire.Millis(1000 * 1000)
	g := NewGuestbookFold(now, roster, owner.Public())

	modRole := [32]byte{0xa1}
	mod := nostr.SecretKey{6}
	e1, _ := editionBuilder{actor: owner, vsk: VSKRole, eid: modRole, version: 1,
		content: json.RawMessage(roleJSON(modRole, 5, PermKick))}.build(t)
	if err := roster.Apply(e1); err != nil {
		t.Fatal(err)
	}
	e2, _ := editionBuilder{actor: owner, vsk: VSKGrant, eid: grantLocator(access.Identity.ID, mod.Public()),
		version: 1, content: json.RawMessage(grantJSON(mod.Public(), modRole))}.build(t)
	if err := roster.Apply(e2); err != nil {
		t.Fatal(err)
	}

	target := nostr.SecretKey{7}
	g.Apply(gbRumor(t, target, KindJoinLeave, "join", 100, 0))

	// An unauthorized kick (mod outranks nobody yet) is dropped.
	kick := gbRumor(t, mod, KindKick, "", 200, 0,
		nostr.Tag{"p", hex32(target.Public())},
		nostr.Tag{"vac", hex32(grantLocator(access.Identity.ID, mod.Public())), "1", hex32([32]byte{})})
	if err := g.Apply(kick); err == nil {
		t.Fatal("kick without synced citation must be refused")
	}

	// The owner kicks: authorized, target departs.
	ownerKick := gbRumor(t, owner, KindKick, "", 300, 0,
		nostr.Tag{"p", hex32(target.Public())},
		nostr.Tag{"vac", hex32(grantLocator(access.Identity.ID, mod.Public())), "1", hex32([32]byte{})})
	if err := g.Apply(ownerKick); err != nil {
		t.Fatal("owner kick must be honored:", err)
	}
	if st, _ := g.State(target.Public()); st.Present || !st.Kicked {
		t.Fatal("authorized kick must remove the target and mark kicked")
	}

	// A future-dated entry beyond one hour is dropped outright.
	g.Apply(gbRumor(t, target, KindJoinLeave, "join", int64(now/1000)+7200, 0))
	if st, _ := g.State(target.Public()); st.Present {
		t.Fatal("far-future entry must be dropped")
	}
	// A future-dated entry within the skew window is honored.
	g.Apply(gbRumor(t, target, KindJoinLeave, "join", int64(now/1000)+1800, 0))
	if st, _ := g.State(target.Public()); !st.Present {
		t.Fatal("within-skew future entry must be honored")
	}

	// Banlist subtracts from the complete memberlist.
	banned := (nostr.SecretKey{8}).Public()
	g.Apply(gbRumor(t, nostr.SecretKey{8}, KindJoinLeave, "join", 100, 0))
	g.SetBans(Banlist{Members: []nostr.PubKey{banned}})
	ml := g.Memberlist()
	for _, pk := range ml {
		if pk == banned {
			t.Fatal("banned member must be subtracted")
		}
	}
	if len(ml) == 0 {
		t.Fatal("memberlist must retain the unbanned")
	}
}

func TestOwnerKickOmitsCitation(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	roster := NewRoster(access.Identity.ID, owner.Public())
	g := NewGuestbookFold(wire.Millis(1_000_000), roster, owner.Public())

	target := nostr.SecretKey{7}
	g.Apply(gbRumor(t, target, KindJoinLeave, "join", 100, 0))

	// The owner is supreme and omits the authority citation (CORD-04 §5).
	ownerKick := gbRumor(t, owner, KindKick, "", 200, 0, nostr.Tag{"p", hex32(target.Public())})
	if err := g.Apply(ownerKick); err != nil {
		t.Fatalf("owner kick without vac: %v", err)
	}
	if st, _ := g.State(target.Public()); st.Present || !st.Kicked {
		t.Fatal("owner kick must remove the target")
	}

	// A non-owner acting without a citation is refused.
	other := nostr.SecretKey{6}
	g.Apply(gbRumor(t, target, KindJoinLeave, "join", 300, 0))
	uncited := gbRumor(t, other, KindKick, "", 400, 0, nostr.Tag{"p", hex32(target.Public())})
	if err := g.Apply(uncited); err == nil {
		t.Fatal("non-owner kick without a citation must be refused")
	}
}

func TestGuestbookSnapshotSeeding(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	roster := NewRoster(access.Identity.ID, owner.Public())
	now := wire.Millis(1000 * 1000)
	refounder := nostr.SecretKey{2}
	// Snapshots are honored only from the epoch's refounder.
	g := NewGuestbookFold(now, roster, refounder.Public())

	seeded := nostr.SecretKey{9}
	snap := gbRumor(t, refounder, KindGuestbookSnapshot,
		`["`+hex32(seeded.Public())+`"]`, 500, 0,
		nostr.Tag{"snap", hex32([32]byte{1}), "1", "1"})
	if err := g.Apply(snap); err != nil {
		t.Fatal(err)
	}
	if st, _ := g.State(seeded.Public()); !st.Present || !st.Snapshot {
		t.Fatal("snapshot must seed presence")
	}
	// A snapshot from a non-refounder is ignored.
	other := nostr.SecretKey{8}
	imposter := gbRumor(t, other, KindGuestbookSnapshot,
		`["`+hex32(other.Public())+`"]`, 500, 0)
	if err := g.Apply(imposter); err != nil {
		t.Fatal(err)
	}
	if st, _ := g.State(other.Public()); st.Present {
		t.Fatal("non-refounder snapshot must be ignored")
	}
	// A self-signed entry newer than the seed supersedes it.
	g.Apply(gbRumor(t, seeded, KindJoinLeave, "leave", 600, 0))
	if st, _ := g.State(seeded.Public()); st.Present {
		t.Fatal("newer self-signed leave supersedes the seed")
	}
}

func TestBanlistRoundTrip(t *testing.T) {
	a := nostr.SecretKey{1}.Public()
	b := nostr.SecretKey{2}.Public()
	enc, err := Banlist{Members: []nostr.PubKey{a, b, a}}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	list, err := DecodeBanlist(enc)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Members) != 2 {
		t.Fatalf("duplicates must dedup, got %d", len(list.Members))
	}
	if !list.Banned(a) || list.Banned(nostr.SecretKey{3}.Public()) {
		t.Fatal("ban lookup incorrect")
	}
	if _, err := DecodeBanlist([]byte(`["zz"]`)); err == nil {
		t.Fatal("non-hex entry must fail")
	}
}

func TestKickCitationViaBoundFold(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	roster := NewRoster(access.Identity.ID, owner.Public())
	now := wire.Millis(1000 * 1000)
	g := NewGuestbookFold(now, roster, owner.Public())
	fold := NewFold()
	fold.BindGuestbook(g)

	// Owner mints a mod role with KICK and grants it to a mod.
	modRole := [32]byte{0xa1}
	mod := nostr.SecretKey{6}
	e1, h1 := editionBuilder{actor: owner, vsk: VSKRole, eid: modRole, version: 1,
		content: json.RawMessage(roleJSON(modRole, 5, PermKick))}.build(t)
	if err := roster.Apply(e1); err != nil {
		t.Fatal(err)
	}
	if err := fold.Accept(e1, h1, roster); err != nil {
		t.Fatal(err)
	}
	grantEID := grantLocator(access.Identity.ID, mod.Public())
	e2, h2 := editionBuilder{actor: owner, vsk: VSKGrant, eid: grantEID, version: 1,
		content: json.RawMessage(grantJSON(mod.Public(), modRole))}.build(t)
	if err := fold.Accept(e2, h2, roster); err != nil {
		t.Fatal(err)
	}
	if err := roster.Apply(e2); err != nil {
		t.Fatal(err)
	}

	target := nostr.SecretKey{7}
	g.Apply(gbRumor(t, target, KindJoinLeave, "join", 100, 0))

	// The mod's kick cites the synced grant chain (bound automatically).
	kick := gbRumor(t, mod, KindKick, "", 300, 0,
		nostr.Tag{"p", hex32(target.Public())},
		nostr.Tag{"vac", hex32(grantEID), "1", hex32(h2)})
	if err := g.Apply(kick); err != nil {
		t.Fatal("kick citing the folded grant must resolve:", err)
	}
	if st, _ := g.State(target.Public()); st.Present || !st.Kicked {
		t.Fatal("cited kick must remove the target")
	}

	// After the grant is stripped (empty role_ids), the same citation no
	// longer authorizes: resolve against the CURRENT roster.
	e3, h3 := editionBuilder{actor: owner, vsk: VSKGrant, eid: grantEID, version: 2,
		prev: &h2, content: json.RawMessage(grantJSON(mod.Public()))}.build(t)
	if err := roster.Apply(e3); err != nil {
		t.Fatal(err)
	}
	if err := fold.Accept(e3, h3, roster); err != nil {
		t.Fatal(err)
	}
	g.Apply(gbRumor(t, target, KindJoinLeave, "join", 400, 0))
	kick2 := gbRumor(t, mod, KindKick, "", 500, 0,
		nostr.Tag{"p", hex32(target.Public())},
		nostr.Tag{"vac", hex32(grantEID), "1", hex32(h2)})
	if err := g.Apply(kick2); err == nil {
		t.Fatal("kick after demotion must be dropped (never grandfathered)")
	}
}

func snapshotAccessPair(t *testing.T, owner nostr.SecretKey) (Access, Access) {
	t.Helper()
	from, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	to := from
	to.RootEpoch = from.RootEpoch + 1
	var root [32]byte
	binary.BigEndian.PutUint64(root[:8], uint64(from.RootEpoch))
	copy(root[8:], from.CommunityRoot[8:])
	to.CommunityRoot = root
	key, err := ckdf.NewGroupKey(LabelControlSigner, to.ControlRoot[:], to.Identity.ID[:], &to.RootEpoch)
	if err != nil {
		t.Fatal(err)
	}
	to.ControlPK = key.PublicKey
	if err := to.Validate(); err != nil {
		t.Fatal(err)
	}
	return from, to
}

func TestGuestbookSnapshotBuildRoundTrip(t *testing.T) {
	owner := nostr.SecretKey{1}
	refounder := nostr.SecretKey{2}
	from, to := snapshotAccessPair(t, owner)
	roster := NewRoster(from.Identity.ID, owner.Public())
	at := wire.Millis(1000 * 1000)
	g := NewGuestbookFold(at, roster, refounder.Public())
	keep1 := nostr.SecretKey{3}
	keep2 := nostr.SecretKey{4}
	gone := nostr.SecretKey{5}
	g.Apply(gbRumor(t, keep1, KindJoinLeave, "join", 100, 0))
	g.Apply(gbRumor(t, keep2, KindJoinLeave, "join", 100, 100))
	g.Apply(gbRumor(t, gone, KindJoinLeave, "join", 100, 200))
	g.SetBans(Banlist{Members: []nostr.PubKey{gone.Public()}})
	if st, _ := g.State(gone.Public()); !st.Present {
		t.Fatal("test setup: join must be present before subtraction")
	}
	if ml := g.Memberlist(); len(ml) != 2 {
		t.Fatalf("test setup: banlist must subtract the removed, got %d", len(ml))
	}
	snap := GuestbookSnapshot{From: from, To: to, Refounder: keyOf(refounder), ID: [32]byte{7}}
	wraps, err := snap.Build(context.Background(), g, nil, at)
	if err != nil {
		t.Fatal(err)
	}
	if len(wraps) != 1 {
		t.Fatalf("one chunk expected, got %d", len(wraps))
	}
	readSet, err := GuestbookKeys(to)
	if err != nil {
		t.Fatal(err)
	}
	set, err := readSet.KeySet()
	if err != nil {
		t.Fatal(err)
	}
	if wraps[0].PubKey != set.PublicKey {
		t.Fatal("snapshot must publish at the new epoch's guestbook address")
	}
	opened, err := stream.OpenEvent(wraps[0], set)
	if err != nil {
		t.Fatal(err)
	}
	if opened.Rumor.Kind != KindGuestbookSnapshot || opened.Rumor.PubKey != refounder.Public() {
		t.Fatal("snapshot rumor author must be the refounder")
	}
	ms, err := wire.ParseMS(opened.Rumor)
	if err != nil || ms != at {
		t.Fatal("all chunks share the snapshot timestamp")
	}
	var members []string
	if err := json.Unmarshal([]byte(opened.Rumor.Content), &members); err != nil {
		t.Fatal(err)
	}
	if len(members) != 2 {
		t.Fatalf("removed member must be excluded, got %d", len(members))
	}

	next := NewGuestbookFold(at, roster, refounder.Public())
	for _, w := range wraps {
		opened, err := stream.OpenEvent(w, set)
		if err != nil {
			t.Fatal(err)
		}
		if err := next.Apply(opened.Rumor); err != nil {
			t.Fatal(err)
		}
	}
	for _, pk := range []nostr.PubKey{keep1.Public(), keep2.Public()} {
		st, ok := next.State(pk)
		if !ok || !st.Present || !st.Snapshot || st.SnapshotBy != refounder.Public() {
			t.Fatal("survivor must be seeded by the snapshot")
		}
	}
	if _, ok := next.State(gone.Public()); ok {
		t.Fatal("removed member must not be seeded")
	}
}

func TestGuestbookSnapshotExclusionAndChunking(t *testing.T) {
	owner := nostr.SecretKey{1}
	refounder := nostr.SecretKey{2}
	from, to := snapshotAccessPair(t, owner)
	roster := NewRoster(from.Identity.ID, owner.Public())
	at := wire.Millis(1000 * 1000)
	g := NewGuestbookFold(at, roster, refounder.Public())
	removed := nostr.SecretKey{3}
	total := 2*MaxSnapshotMembers + 1
	for i := 0; i < total; i++ {
		var sec [32]byte
		binary.BigEndian.PutUint64(sec[24:], uint64(i+1))
		sk := nostr.SecretKey(sec)
		g.Apply(gbRumor(t, sk, KindJoinLeave, "join", 100, i%1000))
	}
	if _, ok := g.State(removed.Public()); ok {
		t.Fatal("test setup: removed member must not join")
	}
	g.SetBans(Banlist{Members: []nostr.PubKey{removed.Public()}})
	if ml := g.Memberlist(); len(ml) != total {
		t.Fatalf("test setup: expected %d survivors, got %d", total, len(ml))
	}
	snap := GuestbookSnapshot{From: from, To: to, Refounder: keyOf(refounder), ID: [32]byte{7}}
	wraps, err := snap.Build(context.Background(), g, []nostr.PubKey{removed.Public()}, at)
	if err != nil {
		t.Fatal(err)
	}
	if len(wraps) != 3 {
		t.Fatalf("400-member chunks: got %d events", len(wraps))
	}
	readSet, err := GuestbookKeys(to)
	if err != nil {
		t.Fatal(err)
	}
	set, err := readSet.KeySet()
	if err != nil {
		t.Fatal(err)
	}
	counts := make([]int, 0, len(wraps))
	seen := map[nostr.PubKey]int{}
	next := NewGuestbookFold(at, roster, refounder.Public())
	for _, w := range wraps {
		if w.PubKey != set.PublicKey {
			t.Fatal("every chunk lives at the new epoch's guestbook address")
		}
		opened, err := stream.OpenEvent(w, set)
		if err != nil {
			t.Fatal(err)
		}
		var members []string
		if err := json.Unmarshal([]byte(opened.Rumor.Content), &members); err != nil {
			t.Fatal(err)
		}
		counts = append(counts, len(members))
		for _, m := range members {
			id, err := parseHex32(m)
			if err != nil {
				t.Fatal(err)
			}
			seen[id]++
		}
		if err := next.Apply(opened.Rumor); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(counts, []int{MaxSnapshotMembers, MaxSnapshotMembers, total - 2*MaxSnapshotMembers}) {
		t.Fatalf("chunk sizes: %v", counts)
	}
	for _, c := range seen {
		if c > 1 {
			t.Fatal("snap id dedup must prevent double seeding")
		}
	}
	if _, ok := next.State(removed.Public()); ok {
		t.Fatal("removed member must not be seeded")
	}
	var sec [32]byte
	binary.BigEndian.PutUint64(sec[24:], 1)
	if st, ok := next.State(nostr.SecretKey(sec).Public()); !ok || !st.Present || !st.Snapshot {
		t.Fatal("survivors must be seeded")
	}
	for _, w := range wraps {
		opened, err := stream.OpenEvent(w, set)
		if err != nil {
			t.Fatal(err)
		}
		ms, err := wire.ParseMS(opened.Rumor)
		if err != nil || ms != at {
			t.Fatal("chunks share one timestamp")
		}
	}
}

func TestGuestbookSnapshotInvalidInputs(t *testing.T) {
	owner := nostr.SecretKey{1}
	from, to := snapshotAccessPair(t, owner)
	roster := NewRoster(from.Identity.ID, owner.Public())
	at := wire.Millis(1000 * 1000)
	g := NewGuestbookFold(at, roster, from.Identity.Owner)
	member := nostr.SecretKey{6}
	g.Apply(gbRumor(t, member, KindJoinLeave, "join", 100, 0))

	base := GuestbookSnapshot{From: from, To: to, Refounder: keyOf(owner), ID: [32]byte{7}}
	if _, err := base.Build(context.Background(), nil, nil, at); err == nil {
		t.Fatal("nil fold must be refused")
	}
	if _, err := base.Build(context.Background(), g, nil, -1); err == nil {
		t.Fatal("negative snapshot time must be refused")
	}
	noID := base
	noID.ID = [32]byte{}
	if _, err := noID.Build(context.Background(), g, nil, at); err == nil {
		t.Fatal("zero snapshot id must be refused")
	}
	badKey := base
	badKey.Refounder = nil
	if _, err := badKey.Build(context.Background(), g, nil, at); err == nil {
		t.Fatal("zero refounder key must be refused")
	}
	mismatch := base
	mismatch.To.Identity.Owner = (nostr.SecretKey{9}).Public()
	if _, err := mismatch.Build(context.Background(), g, nil, at); err == nil {
		t.Fatal("identity mismatch across epochs must be refused")
	}
	noncontiguous := base
	noncontiguous.To.RootEpoch = from.RootEpoch + 2
	key, err := ckdf.NewGroupKey(LabelControlSigner, to.ControlRoot[:], to.Identity.ID[:], &noncontiguous.To.RootEpoch)
	if err != nil {
		t.Fatal(err)
	}
	noncontiguous.To.ControlPK = key.PublicKey
	if _, err := noncontiguous.Build(context.Background(), g, nil, at); err == nil {
		t.Fatal("non-contiguous epoch must be refused")
	}
	sameRoot := base
	sameRoot.To.CommunityRoot = from.CommunityRoot
	if _, err := sameRoot.Build(context.Background(), g, nil, at); err == nil {
		t.Fatal("unchanged community root must be refused")
	}
	if _, err := base.Build(context.Background(), g, []nostr.PubKey{{0xff}}, at); err == nil {
		t.Fatal("invalid removed member must be refused")
	}
	empty := NewGuestbookFold(at, roster, from.Identity.Owner)
	out, err := base.Build(context.Background(), empty, nil, at)
	if err != nil || out != nil {
		t.Fatal("empty memberlist must produce no events")
	}
}

func TestGuestbookSnapshotEnvelopeIntegrity(t *testing.T) {
	owner := nostr.SecretKey{1}
	refounder := nostr.SecretKey{2}
	from, to := snapshotAccessPair(t, owner)
	roster := NewRoster(from.Identity.ID, owner.Public())
	at := wire.Millis(1000 * 1000)
	g := NewGuestbookFold(at, roster, from.Identity.Owner)
	g.Apply(gbRumor(t, nostr.SecretKey{4}, KindJoinLeave, "join", 100, 0))
	snap := GuestbookSnapshot{From: from, To: to, Refounder: keyOf(refounder), ID: [32]byte{7}}
	wraps, err := snap.Build(context.Background(), g, nil, at)
	if err != nil || len(wraps) != 1 {
		t.Fatalf("one wrap expected: %v, %v", wraps, err)
	}
	wrap := wraps[0]
	if !wrap.CheckID() || !wrap.VerifySignature() {
		t.Fatal("outer wrap must be signed at the group address")
	}
	if wrap.Kind != nostr.KindGiftWrap {
		t.Fatal("snapshot rides a stream wrap")
	}
	oldKeys, err := GuestbookKeys(from)
	if err != nil {
		t.Fatal(err)
	}
	oldSet, err := oldKeys.KeySet()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.OpenEvent(wrap, oldSet); err == nil {
		t.Fatal("old epoch must not open the new epoch's snapshot")
	}
	sealKind, err := PlaneGuestbook.SealKind()
	if err != nil {
		t.Fatal(err)
	}
	newKeys, err := GuestbookKeys(to)
	if err != nil {
		t.Fatal(err)
	}
	newSet, err := newKeys.KeySet()
	if err != nil {
		t.Fatal(err)
	}
	opened, err := stream.OpenEvent(wrap, newSet)
	if err != nil {
		t.Fatal(err)
	}
	if opened.Seal.Kind != sealKind || opened.Seal.Kind != giftwrap.KindSealEncrypted {
		t.Fatal("guestbook seal must be encrypted (20013)")
	}
	if opened.Seal.PubKey != refounder.Public() || !opened.Rumor.CheckID() {
		t.Fatal("seal author must be the refounder and rumor id must verify")
	}
}

// TestGuestbookInviteAttributionSurvivesLeave covers cumulative per-link
// counts: a Leave must not erase the attribution its Join carried, and a
// current-member view still excludes the departed member.
func TestGuestbookInviteAttributionSurvivesLeave(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	g := NewGuestbookFold(wire.Millis(1_000_000), NewRoster(access.Identity.ID, owner.Public()), owner.Public())
	member := nostr.SecretKey{3}
	creator := nostr.SecretKey{4}
	attr := nostr.Tag{"invite", creator.Public().Hex(), "lobby"}
	if err := g.Apply(gbRumor(t, member, KindJoinLeave, "join", 100, 0, attr)); err != nil {
		t.Fatal(err)
	}
	if len(g.InviteAttributions()) != 1 {
		t.Fatal("the joining member should count as present")
	}
	if err := g.Apply(gbRumor(t, member, KindJoinLeave, "leave", 200, 0)); err != nil {
		t.Fatal(err)
	}
	if len(g.InviteAttributions()) != 0 {
		t.Fatal("a departed member must not count as current")
	}
	ever := g.InviteAttributionsEver()
	got, ok := ever[member.Public()]
	if !ok || got.Creator != creator.Public() || got.Label != "lobby" {
		t.Fatalf("cumulative attribution = %+v (ok=%v)", got, ok)
	}
}
