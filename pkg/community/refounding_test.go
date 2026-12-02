package community

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nosuta/concord-go/pkg/ckdf"
	"github.com/nosuta/concord-go/pkg/giftwrap"
	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// refoundingPair rolls from into a split next epoch with a fresh control
// root and a recomputed control_pk.
func refoundingPair(t *testing.T, from Access) Access {
	t.Helper()
	to := from
	to.RootEpoch = from.RootEpoch + 1
	var root, control [32]byte
	root[0] = 0x11
	control[0] = 0x22
	copy(root[8:], from.CommunityRoot[8:])
	to.CommunityRoot = root
	to.ControlRoot = &control
	key, err := ckdf.NewGroupKey(LabelControlSigner, control[:], to.Identity.ID[:], &to.RootEpoch)
	if err != nil {
		t.Fatal(err)
	}
	to.ControlPK = key.PublicKey
	if err := to.Validate(); err != nil {
		t.Fatal(err)
	}
	return to
}

// controlHead publishes one metadata edition at the from epoch and opens it
// as a compaction head would arrive.
func controlHead(t *testing.T, from Access, owner nostr.SecretKey) stream.Opened {
	t.Helper()
	view, err := NewControlPlaneView(from, from.RootEpoch)
	if err != nil {
		t.Fatal(err)
	}
	set := stream.KeySet{PublicKey: view.Address, SecretKey: view.WriteKey, ConvKey: view.ConvKey}
	ed, _ := editionBuilder{actor: owner, vsk: VSKMetadata, eid: from.Identity.ID, version: 1,
		content: json.RawMessage(`{"name":"Vector"}`)}.build(t)
	wrap, err := NewPlaneStream(set, PlaneControl, nil).Publish(giftwrap.KindSealPlaintext, ed.Rumor, owner, nil)
	if err != nil {
		t.Fatal(err)
	}
	read := stream.KeySet{PublicKey: view.Address, ConvKey: view.ConvKey}
	opened, err := stream.OpenEvent(wrap, read)
	if err != nil {
		t.Fatal(err)
	}
	return opened
}

// applyRole folds one Role edition into a roster.
func applyRole(t *testing.T, roster *Roster, owner nostr.SecretKey, roleID [32]byte, position uint32, perms uint64) {
	t.Helper()
	e, _ := editionBuilder{actor: owner, vsk: VSKRole, eid: roleID, version: 1,
		content: json.RawMessage(roleJSON(roleID, position, perms))}.build(t)
	if err := roster.Apply(e); err != nil {
		t.Fatal(err)
	}
}

// applyGrant folds one Grant edition and returns the citation a holder of it
// would carry on an authority action.
func applyGrant(t *testing.T, roster *Roster, from Access, owner, member nostr.SecretKey, roleIDs ...[32]byte) *Vac {
	t.Helper()
	grantEID := grantLocator(from.Identity.ID, member.Public())
	e, hash := editionBuilder{actor: owner, vsk: VSKGrant, eid: grantEID, version: 1,
		content: json.RawMessage(grantJSON(member.Public(), roleIDs...))}.build(t)
	if err := roster.Apply(e); err != nil {
		t.Fatal(err)
	}
	return &Vac{GrantEID: grantEID, Version: e.Version, Hash: hash}
}

// banRoster roots a roster at owner and grants the refounder a BAN role.
func banRoster(t *testing.T, from Access, owner, refounder nostr.SecretKey) (*Roster, *Vac) {
	t.Helper()
	roster := NewRoster(from.Identity.ID, owner.Public())
	roleID := [32]byte{0xb1}
	applyRole(t, roster, owner, roleID, 1, PermBan)
	return roster, applyGrant(t, roster, from, owner, refounder, roleID)
}

func TestRefoundingAuthorizeStrictOutrank(t *testing.T) {
	owner := nostr.SecretKey{1}
	refounder := nostr.SecretKey{2}
	target := nostr.SecretKey{3}
	from, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	roster := NewRoster(from.Identity.ID, owner.Public())
	roleBan := [32]byte{0xb1}
	roleLow := [32]byte{0xb2}
	applyRole(t, roster, owner, roleBan, 5, PermBan)
	vac := applyGrant(t, roster, from, owner, refounder, roleBan)
	applyRole(t, roster, owner, roleLow, 2, 0)
	applyGrant(t, roster, from, owner, target, roleLow)

	r := Refounding{From: from, Refounder: keyOf(refounder), Roster: roster, Vac: vac, Removed: []nostr.PubKey{target.Public()}}
	if err := r.Authorize(context.Background(), roster); !errors.Is(err, ErrRefounding) {
		t.Fatalf("a refounder must strictly outrank every removed target: %v", err)
	}
	// The owner outranks everyone and needs no citation.
	ownerR := Refounding{From: from, Refounder: keyOf(owner), Roster: roster, Removed: []nostr.PubKey{target.Public()}}
	if err := ownerR.Authorize(context.Background(), roster); err != nil {
		t.Fatal(err)
	}
}

func TestSelectBaseRotationRaceConvergence(t *testing.T) {
	low := BaseRotation{PrevEpoch: 2, PrevCommit: [32]byte{0xaa}, NewEpoch: 3, NewRoot: [32]byte{0x01}}
	high := BaseRotation{PrevEpoch: 2, PrevCommit: [32]byte{0xaa}, NewEpoch: 3, NewRoot: [32]byte{0x02}}
	winner, err := SelectBaseRotation([]BaseRotation{high, low})
	if err != nil {
		t.Fatal(err)
	}
	if winner.NewRoot != low.NewRoot {
		t.Fatal("the lexicographically lowest new base key must win")
	}
	if _, err := SelectBaseRotation(nil); err == nil {
		t.Fatal("no candidates must be refused")
	}
	// A candidate at a different continuity point is not comparable.
	other := BaseRotation{PrevEpoch: 2, PrevCommit: [32]byte{0xbb}, NewEpoch: 3, NewRoot: [32]byte{0x00}}
	if _, err := SelectBaseRotation([]BaseRotation{low, other}); err == nil {
		t.Fatal("candidates at different continuity points must be refused")
	}
	// A candidate targeting a different epoch is not comparable.
	next := BaseRotation{PrevEpoch: 2, PrevCommit: [32]byte{0xaa}, NewEpoch: 4, NewRoot: [32]byte{0x00}}
	if _, err := SelectBaseRotation([]BaseRotation{low, next}); err == nil {
		t.Fatal("candidates at different epochs must be refused")
	}
}

func TestShouldAdoptBaseRotationDownOnly(t *testing.T) {
	held := [32]byte{0x02}
	if !ShouldAdoptBaseRotation(3, held, BaseRotation{NewEpoch: 4, NewRoot: [32]byte{0xff}}) {
		t.Fatal("a higher epoch must always advance")
	}
	if !ShouldAdoptBaseRotation(3, held, BaseRotation{NewEpoch: 3, NewRoot: [32]byte{0x01}}) {
		t.Fatal("a strictly lower same-epoch sibling must heal")
	}
	if ShouldAdoptBaseRotation(3, held, BaseRotation{NewEpoch: 3, NewRoot: [32]byte{0x02}}) {
		t.Fatal("an equal same-epoch sibling must not re-fork")
	}
	if ShouldAdoptBaseRotation(3, held, BaseRotation{NewEpoch: 3, NewRoot: [32]byte{0x03}}) {
		t.Fatal("a higher same-epoch sibling must not re-fork")
	}
	if ShouldAdoptBaseRotation(3, held, BaseRotation{NewEpoch: 2, NewRoot: [32]byte{0x00}}) {
		t.Fatal("a lower epoch must never override")
	}
}

func TestBuildBaseBlobsFormsAndDedup(t *testing.T) {
	owner := nostr.SecretKey{1}
	refounder := nostr.SecretKey{2}
	member := nostr.SecretKey{3}
	staff := nostr.SecretKey{4}
	from, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	to := refoundingPair(t, from)
	blobs, err := BuildBaseBlobs(context.Background(), keyOf(refounder), to,
		[]nostr.PubKey{member.Public(), staff.Public(), member.Public()},
		[]nostr.PubKey{staff.Public(), staff.Public()})
	if err != nil {
		t.Fatal(err)
	}
	if len(blobs) != 2 {
		t.Fatalf("member dedup + staff precedence must yield 2 blobs, got %d", len(blobs))
	}
	rumor := nostr.Event{Kind: 3303, PubKey: refounder.Public(), Content: mustJSON(t, blobs)}
	rumor.ID = rumor.GetID()
	gotMember, err := OpenBlob(context.Background(), rumor, keyOf(member), refounder.Public(), BaseScopeID, to.RootEpoch, from.Identity.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotMember) != BlobBaseMemberSize {
		t.Fatalf("member blob width = %d", len(gotMember))
	}
	if !bytes.Equal(gotMember[40:72], to.CommunityRoot[:]) || !bytes.Equal(gotMember[72:104], to.ControlPK[:]) {
		t.Fatal("member blob must carry the new root and control_pk")
	}
	gotStaff, err := OpenBlob(context.Background(), rumor, keyOf(staff), refounder.Public(), BaseScopeID, to.RootEpoch, from.Identity.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotStaff) != BlobBaseStaffSize {
		t.Fatalf("staff blob width = %d", len(gotStaff))
	}
	if !bytes.Equal(gotStaff[104:136], to.ControlRoot[:]) {
		t.Fatal("staff blob must carry the new control_root")
	}
	// No recipients is refused.
	if _, err := BuildBaseBlobs(context.Background(), keyOf(refounder), to, nil, nil); err == nil {
		t.Fatal("a base rotation without recipients must be refused")
	}
}

func TestRefoundingBuildAndPublish(t *testing.T) {
	owner := nostr.SecretKey{1}
	refounder := nostr.SecretKey{2}
	member := nostr.SecretKey{3}
	staff := nostr.SecretKey{4}
	removed := nostr.SecretKey{5}

	from, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	to := refoundingPair(t, from)
	at := wire.Millis(1_000_000)
	roster, vac := banRoster(t, from, owner, refounder)
	g := NewGuestbookFold(at, roster, refounder.Public())
	g.Apply(gbRumor(t, member, KindJoinLeave, "join", 100, 0))
	g.Apply(gbRumor(t, staff, KindJoinLeave, "join", 100, 1))
	g.Apply(gbRumor(t, removed, KindJoinLeave, "join", 100, 2))

	ch := ChannelRekey{
		ID: [32]byte{0xc1}, Epoch: 0,
		PrevKey: [32]byte{0x01}, NewKey: [32]byte{0x02},
		Members: []nostr.PubKey{member.Public(), staff.Public()},
	}
	head := controlHead(t, from, owner)
	r := Refounding{
		From: from, To: to, Refounder: keyOf(refounder), Roster: roster, Vac: vac,
		Members:   []nostr.PubKey{member.Public(), staff.Public()},
		Staff:     []nostr.PubKey{staff.Public()},
		Channels:  []ChannelRekey{ch},
		Heads:     []stream.Opened{head},
		Guestbook: g, Removed: []nostr.PubKey{removed.Public()},
		SnapshotID: [32]byte{0x77},
		At:         at,
	}
	pub, err := r.Build(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	// Base: the rotated root/control pair reaches each recipient's blob.
	baseKeys, err := baseRekeyKeys(from.CommunityRoot, from.Identity.ID, to.RootEpoch)
	if err != nil {
		t.Fatal(err)
	}
	baseOpen, err := stream.OpenEvent(pub.batches[0][0], baseKeys)
	if err != nil {
		t.Fatal(err)
	}
	if baseOpen.Rumor.Kind != 3303 {
		t.Fatalf("base rotation rumor kind = %d", baseOpen.Rumor.Kind)
	}
	if baseOpen.Rumor.Tags[0][1] != hex32(BaseScopeID) {
		t.Fatal("base rotation must carry the all-zero scope")
	}
	gotMember, err := OpenBlob(context.Background(), baseOpen.Rumor, keyOf(member), refounder.Public(), BaseScopeID, to.RootEpoch, from.Identity.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotMember[40:72], to.CommunityRoot[:]) {
		t.Fatal("base blob must deliver the rolled root")
	}

	// Compaction: the new epoch opens the carried edition byte-intact.
	toView, err := NewControlPlaneView(to, to.RootEpoch)
	if err != nil {
		t.Fatal(err)
	}
	toRead := stream.KeySet{PublicKey: toView.Address, ConvKey: toView.ConvKey}
	compacted, err := stream.OpenEvent(pub.batches[1][0], toRead)
	if err != nil {
		t.Fatal(err)
	}
	if compacted.Rumor.ID != head.Rumor.ID || compacted.Rumor.Content != head.Rumor.Content {
		t.Fatal("compaction must preserve the head edition byte-intact")
	}

	// Channels: the new key arrives sealed under the PRIOR community_root.
	chKeys, err := channelRekeyKeys(from.CommunityRoot, ch.ID, ch.Epoch+1)
	if err != nil {
		t.Fatal(err)
	}
	chOpen, err := stream.OpenEvent(pub.batches[2][0], chKeys)
	if err != nil {
		t.Fatal(err)
	}
	if chOpen.Rumor.Tags[0][1] != hex32(ch.ID) {
		t.Fatal("channel rotation must carry the channel scope")
	}
	gotChannel, err := OpenBlob(context.Background(), chOpen.Rumor, keyOf(member), refounder.Public(), ch.ID, ch.Epoch+1, from.Identity.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotChannel[40:72], ch.NewKey[:]) {
		t.Fatal("channel blob must deliver the fresh channel key")
	}
	if binary.BigEndian.Uint64(gotChannel[32:40]) != ch.Epoch+1 {
		t.Fatal("channel blob must name the new epoch")
	}

	// Snapshot: the survivors are seeded at the new epoch, the removed is not.
	gbKeys, err := GuestbookKeys(to)
	if err != nil {
		t.Fatal(err)
	}
	gbSet, err := gbKeys.KeySet()
	if err != nil {
		t.Fatal(err)
	}
	next := NewGuestbookFold(at, roster, refounder.Public())
	for _, w := range pub.batches[3] {
		opened, err := stream.OpenEvent(w, gbSet)
		if err != nil {
			t.Fatal(err)
		}
		if err := next.Apply(opened.Rumor); err != nil {
			t.Fatal(err)
		}
	}
	for _, pk := range []nostr.PubKey{member.Public(), staff.Public()} {
		if st, ok := next.State(pk); !ok || !st.Present || !st.Snapshot {
			t.Fatal("survivor must be seeded by the snapshot")
		}
	}
	if _, ok := next.State(removed.Public()); ok {
		t.Fatal("removed member must not be seeded")
	}

	// Publication sequences the four stages without gaps.
	stage := make(map[nostr.ID]int)
	for s, batch := range pub.batches {
		for _, ev := range batch {
			stage[ev.ID] = s
		}
	}
	var order []int
	result, err := pub.Publish(context.Background(), func(_ context.Context, ev nostr.Event) error {
		order = append(order, stage[ev.ID])
		return nil
	})
	if err != nil || !result.Complete {
		t.Fatalf("publish: %+v, %v", result, err)
	}
	if len(order) != len(stage) {
		t.Fatalf("published %d events, want %d", len(order), len(stage))
	}
	for i := 1; i < len(order); i++ {
		if order[i] < order[i-1] {
			t.Fatalf("stages published out of order: %v", order)
		}
	}
}

func TestRefoundingBuildInvalidInputs(t *testing.T) {
	owner := nostr.SecretKey{1}
	refounder := nostr.SecretKey{2}
	member := nostr.SecretKey{3}
	from, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	to := refoundingPair(t, from)
	head := controlHead(t, from, owner)
	roster, vac := banRoster(t, from, owner, refounder)
	valid := Refounding{
		From: from, To: to, Refounder: keyOf(refounder), Roster: roster, Vac: vac,
		Members: []nostr.PubKey{member.Public()},
		Heads:   []stream.Opened{head},
		At:      1_000_000,
	}
	if _, err := valid.Build(context.Background()); err != nil {
		t.Fatalf("valid refounding refused: %v", err)
	}
	mutate := func(f func(*Refounding)) Refounding {
		x := valid
		f(&x)
		return x
	}
	cases := map[string]Refounding{
		"no heads":        mutate(func(x *Refounding) { x.Heads = nil }),
		"no recipients":   mutate(func(x *Refounding) { x.Members = nil }),
		"same root":       mutate(func(x *Refounding) { x.To.CommunityRoot = from.CommunityRoot }),
		"skipped epoch":   mutate(func(x *Refounding) { x.To.RootEpoch = from.RootEpoch + 2 }),
		"legacy target":   mutate(func(x *Refounding) { x.To.Legacy = true; x.To.ControlRoot = nil; x.To.ControlPK = nostr.PubKey{} }),
		"readonly source": mutate(func(x *Refounding) { x.From = from.MemberView() }),
		"zero rotator":    mutate(func(x *Refounding) { x.Refounder = nil }),
		"negative clock":  mutate(func(x *Refounding) { x.At = -1 }),
		"snapshot no id": mutate(func(x *Refounding) {
			x.Guestbook = NewGuestbookFold(0, roster, refounder.Public())
		}),
		"no roster":                  mutate(func(x *Refounding) { x.Roster = nil }),
		"foreign roster":             mutate(func(x *Refounding) { x.Roster = NewRoster([32]byte{0x99}, owner.Public()) }),
		"non-owner without citation": mutate(func(x *Refounding) { x.Vac = nil }),
		"wrong citation": mutate(func(x *Refounding) {
			x.Vac = &Vac{GrantEID: [32]byte{0x01}, Version: 1, Hash: [32]byte{0x02}}
		}),
		"self target": mutate(func(x *Refounding) { x.Removed = []nostr.PubKey{refounder.Public()} }),
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := in.Build(context.Background()); err == nil {
				t.Fatal("invalid refounding accepted")
			}
		})
	}
}
