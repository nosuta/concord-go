package community

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// TestStateSnapshotRoundTrip folds a genesis Control Plane (metadata, an
// invite registry, a channel, a role, a grant, a banlist) plus a Guestbook
// join, snapshots it, restores it, and asserts every derived view and the
// internal cross-pointers survive the round trip.
func TestStateSnapshotRoundTrip(t *testing.T) {
	owner := nostr.SecretKey{1}
	member := nostr.SecretKey{2}
	joiner := nostr.SecretKey{3}
	rogue := nostr.SecretKey{4}
	link := nostr.SecretKey{5}

	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	now := wire.Millis(1_000_000)
	st, err := NewState(access, now)
	if err != nil {
		t.Fatal(err)
	}

	mustApply := func(rumor nostr.Event) {
		t.Helper()
		if err := st.ApplyEdition(rumor); err != nil {
			t.Fatal(err)
		}
	}

	// Genesis metadata (vsk 0) then an edit that cites the head, so the
	// serialized Prev pointer and hash chain are exercised.
	metaContent, err := Metadata{Name: "Vector", Relays: []string{"wss://r.example"}, MessageExpiration: 3600}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	meta1, hMeta1 := editionBuilder{actor: owner, vsk: VSKMetadata, eid: access.Identity.ID, version: 1,
		content: json.RawMessage(metaContent)}.build(t)
	mustApply(meta1.Rumor)
	meta2, _ := editionBuilder{actor: owner, vsk: VSKMetadata, eid: access.Identity.ID, version: 2,
		prev: &hMeta1, content: json.RawMessage(metaContent)}.build(t)
	mustApply(meta2.Rumor)

	// A public channel (vsk 2).
	chID := [32]byte{0x5c}
	ch, _ := editionBuilder{actor: owner, vsk: VSKChannel, eid: chID, version: 1,
		content: json.RawMessage(`{"name":"general","private":false}`)}.build(t)
	mustApply(ch.Rumor)

	// A mod role (vsk 1) and the member's grant (vsk 3).
	modRole := [32]byte{0xa1}
	role, _ := editionBuilder{actor: owner, vsk: VSKRole, eid: modRole, version: 1,
		content: json.RawMessage(roleJSON(modRole, 5, PermManageRoles|PermKick|PermBan))}.build(t)
	mustApply(role.Rumor)
	grantEID := grantLocator(access.Identity.ID, member.Public())
	grant, _ := editionBuilder{actor: owner, vsk: VSKGrant, eid: grantEID, version: 1,
		content: json.RawMessage(grantJSON(member.Public(), modRole))}.build(t)
	mustApply(grant.Rumor)

	// An owner-published invite-link registry (vsk 8) makes the community
	// public.
	reg, err := RegistryRumor(access.Identity.ID, owner.Public(), 1, nil,
		[]nostr.PubKey{link.Public()}, nil, nostr.Timestamp(60))
	if err != nil {
		t.Fatal(err)
	}
	mustApply(reg)

	// A banlist (vsk 4) naming the rogue.
	banned, err := json.Marshal([]string{hex32(rogue.Public())})
	if err != nil {
		t.Fatal(err)
	}
	ban, _ := editionBuilder{actor: owner, vsk: VSKBanlist, eid: banlistLocator(access.Identity.ID), version: 1,
		content: json.RawMessage(banned)}.build(t)
	mustApply(ban.Rumor)

	// Guestbook: the joiner and the rogue both join; the ban subtracts one
	// from the Complete Memberlist but not from the coalesced state. The
	// joiner carries an invite attribution the snapshot must preserve.
	inviteCreator := nostr.SecretKey{6}
	attribution := nostr.Tag{"invite", inviteCreator.Public().Hex(), "lobby"}
	if err := st.Guest.Apply(gbRumor(t, joiner, KindJoinLeave, "join", 100, 0, attribution)); err != nil {
		t.Fatal(err)
	}
	if err := st.Guest.Apply(gbRumor(t, rogue, KindJoinLeave, "join", 100, 42)); err != nil {
		t.Fatal(err)
	}

	// Snapshot twice: the encoding must be deterministic.
	first, err := st.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	second, err := st.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Fatal("Snapshot must be deterministic")
	}

	got, err := RestoreState(first)
	if err != nil {
		t.Fatal(err)
	}

	// Access and cross-pointers.
	if !reflect.DeepEqual(st.Access, got.Access) {
		t.Fatalf("access mismatch:\n got %+v\nwant %+v", got.Access, st.Access)
	}
	if got.Fold.guestbook != got.Guest {
		t.Fatal("Fold.guestbook must be re-bound to State.Guest")
	}
	if got.Guest.roster != got.Roster {
		t.Fatal("GuestbookFold.roster must be re-bound to State.Roster")
	}
	if got.Roster.owner != got.Access.Identity.Owner {
		t.Fatal("roster owner must be re-bound to the access owner")
	}
	if got.Roster.communityID != got.Access.Identity.ID {
		t.Fatal("roster communityID must be re-bound to the access community id")
	}

	// Derived projections.
	if !reflect.DeepEqual(st.ActiveChannels(), got.ActiveChannels()) {
		t.Fatalf("channels mismatch:\n got %+v\nwant %+v", got.ActiveChannels(), st.ActiveChannels())
	}
	if !reflect.DeepEqual(st.AuditLog(), got.AuditLog()) {
		t.Fatalf("audit log mismatch:\n got %+v\nwant %+v", got.AuditLog(), st.AuditLog())
	}
	if !reflect.DeepEqual(st.Roster.Roles(), got.Roster.Roles()) {
		t.Fatalf("roles mismatch:\n got %+v\nwant %+v", got.Roster.Roles(), st.Roster.Roles())
	}
	if !reflect.DeepEqual(st.Roster.MemberRoles(member.Public()), got.Roster.MemberRoles(member.Public())) {
		t.Fatal("member roles mismatch")
	}
	posA, permA := st.Roster.Rank(member.Public())
	posB, permB := got.Roster.Rank(member.Public())
	if posA != posB || permA != permB {
		t.Fatalf("rank mismatch: got %d/%d want %d/%d", posB, permB, posA, permA)
	}
	if !reflect.DeepEqual(st.Bans, got.Bans) {
		t.Fatal("banlist mismatch")
	}
	if !reflect.DeepEqual(st.Meta, got.Meta) {
		t.Fatal("metadata mismatch")
	}
	if !reflect.DeepEqual(st.Channel, got.Channel) {
		t.Fatal("channel map mismatch")
	}
	if !reflect.DeepEqual(st.Registry, got.Registry) {
		t.Fatal("registry mismatch")
	}
	if st.IsPublic() != got.IsPublic() || !got.IsPublic() {
		t.Fatal("public flag mismatch")
	}
	if !reflect.DeepEqual(st.ActiveInviteLinks(), got.ActiveInviteLinks()) {
		t.Fatal("active invite links mismatch")
	}

	// Guestbook member state, including the coalesced states and the mirror
	// of the Grant chain kick citations resolve against.
	if !reflect.DeepEqual(st.Guest.Memberlist(), got.Guest.Memberlist()) {
		t.Fatalf("memberlist mismatch:\n got %+v\nwant %+v", got.Guest.Memberlist(), st.Guest.Memberlist())
	}
	for _, pk := range []nostr.PubKey{joiner.Public(), rogue.Public(), member.Public(), owner.Public()} {
		want, wantOK := st.Guest.State(pk)
		have, haveOK := got.Guest.State(pk)
		if wantOK != haveOK || !reflect.DeepEqual(want, have) {
			t.Fatalf("guestbook state(%s) mismatch: got %+v/%v want %+v/%v", pk.Hex(), have, haveOK, want, wantOK)
		}
	}
	if !reflect.DeepEqual(st.Guest.InviteAttributionsEver(), got.Guest.InviteAttributionsEver()) {
		t.Fatalf("invite attributions mismatch:\n got %+v\nwant %+v",
			got.Guest.InviteAttributionsEver(), st.Guest.InviteAttributionsEver())
	}
	if got.Guest.InviteAttributionsEver()[joiner.Public()].Creator != inviteCreator.Public() {
		t.Fatal("joiner invite attribution did not survive the snapshot")
	}
	if len(got.Guest.grantChains[grantEID]) != 1 {
		t.Fatal("restored guestbook must carry the mirrored Grant chain")
	}
	if _, _, ok := got.Fold.Head(grantEID); !ok {
		t.Fatal("restored fold must carry the grant head")
	}
}

// TestStateSnapshotResumeApply proves the restored state is not merely equal
// but still live: a new edition built on top of the folded head must apply to
// the original and the restored State identically, including authority
// citations that resolve through the restored Grant chain.
func TestStateSnapshotResumeApply(t *testing.T) {
	owner := nostr.SecretKey{1}
	member := nostr.SecretKey{2}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	st, err := NewState(access, wire.Millis(1_000_000))
	if err != nil {
		t.Fatal(err)
	}
	mustApply := func(rumor nostr.Event) {
		t.Helper()
		if err := st.ApplyEdition(rumor); err != nil {
			t.Fatal(err)
		}
	}

	// The owner mints a MANAGE_ROLES role and grants it to the member.
	modRole := [32]byte{0xa1}
	role, _ := editionBuilder{actor: owner, vsk: VSKRole, eid: modRole, version: 1,
		content: json.RawMessage(roleJSON(modRole, 5, PermManageRoles|PermKick))}.build(t)
	mustApply(role.Rumor)
	grantEID := grantLocator(access.Identity.ID, member.Public())
	grant, grantHash := editionBuilder{actor: owner, vsk: VSKGrant, eid: grantEID, version: 1,
		content: json.RawMessage(grantJSON(member.Public(), modRole))}.build(t)
	mustApply(grant.Rumor)

	// A channel and a guestbook join so the snapshot covers more than the
	// roster.
	chID := [32]byte{0x5c}
	ch, chHash := editionBuilder{actor: owner, vsk: VSKChannel, eid: chID, version: 1,
		content: json.RawMessage(`{"name":"general","private":false}`)}.build(t)
	mustApply(ch.Rumor)
	if err := st.Guest.Apply(gbRumor(t, member, KindJoinLeave, "join", 100, 0)); err != nil {
		t.Fatal(err)
	}

	data, err := st.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	resumed, err := RestoreState(data)
	if err != nil {
		t.Fatal(err)
	}

	// The member cites the folded Grant to create a strictly lower role.
	vac := &Vac{GrantEID: grantEID, Version: 1, Hash: grantHash}
	lowerRole := [32]byte{0xb2}
	newRole, _ := editionBuilder{actor: member, vsk: VSKRole, eid: lowerRole, version: 1,
		vac: vac, content: json.RawMessage(roleJSON(lowerRole, 8, PermKick))}.build(t)
	if err := st.ApplyEdition(newRole.Rumor); err != nil {
		t.Fatalf("original must accept the new edition: %v", err)
	}
	if err := resumed.ApplyEdition(newRole.Rumor); err != nil {
		t.Fatalf("restored state must accept the new edition: %v", err)
	}

	// The owner extends the channel chain (exercises the restored Prev/hash).
	ch2, _ := editionBuilder{actor: owner, vsk: VSKChannel, eid: chID, version: 2,
		prev: &chHash, content: json.RawMessage(`{"name":"general-2","private":false}`)}.build(t)
	if err := st.ApplyEdition(ch2.Rumor); err != nil {
		t.Fatal(err)
	}
	if err := resumed.ApplyEdition(ch2.Rumor); err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(st.AuditLog(), resumed.AuditLog()) {
		t.Fatalf("audit logs diverged:\n got %+v\nwant %+v", resumed.AuditLog(), st.AuditLog())
	}
	if !reflect.DeepEqual(st.Roster.Roles(), resumed.Roster.Roles()) {
		t.Fatalf("roles diverged:\n got %+v\nwant %+v", resumed.Roster.Roles(), st.Roster.Roles())
	}
	if !reflect.DeepEqual(st.Roster.MemberRoles(member.Public()), resumed.Roster.MemberRoles(member.Public())) {
		t.Fatal("member roles diverged")
	}
	if !reflect.DeepEqual(st.ActiveChannels(), resumed.ActiveChannels()) {
		t.Fatalf("channels diverged:\n got %+v\nwant %+v", resumed.ActiveChannels(), st.ActiveChannels())
	}
	if !reflect.DeepEqual(st.Guest.Memberlist(), resumed.Guest.Memberlist()) {
		t.Fatal("memberlist diverged")
	}
}

func TestStateSnapshotRejectsVersion(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	st, err := NewState(access, 0)
	if err != nil {
		t.Fatal(err)
	}
	data, err := st.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	raw["version"] = float64(stateSnapshotVersion + 1)
	stale, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RestoreState(stale); err == nil {
		t.Fatal("a foreign snapshot version must be rejected")
	}
}

// TestSnapshotRoundTripsUnknownChannelFields guards the warm-open path: a
// restored fold must keep the top-level channel fields this revision does not
// interpret, or the next rename would strip them (CORD-02 §6).
func TestSnapshotRoundTripsUnknownChannelFields(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	st, err := NewState(access, 0)
	if err != nil {
		t.Fatal(err)
	}
	chID := [32]byte{0x11}
	rumor, err := ChannelRumor(owner.Public(), chID, 1, nil, ChannelDefinition{
		Name: "discussions",
		Extra: map[string]json.RawMessage{
			"view":  json.RawMessage(`"forum"`),
			"topic": json.RawMessage(`"Release notes"`),
		},
	}, nil, nostr.Timestamp(1))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(rumor); err != nil {
		t.Fatal(err)
	}
	data, err := st.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	got, err := RestoreState(data)
	if err != nil {
		t.Fatal(err)
	}
	ch, ok := got.Channel[chID]
	if !ok {
		t.Fatal("channel missing after restore")
	}
	if string(ch.Extra["view"]) != `"forum"` {
		t.Fatalf("view = %s, want preserved across snapshot", ch.Extra["view"])
	}
	if string(ch.Extra["topic"]) != `"Release notes"` {
		t.Fatalf("topic = %s, want preserved across snapshot", ch.Extra["topic"])
	}
}
