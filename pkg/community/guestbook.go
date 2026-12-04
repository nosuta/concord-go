package community

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// Guestbook rumor kinds (CORD-02 §5).
const (
	KindJoinLeave         nostr.Kind = 3306
	KindKick              nostr.Kind = 3309
	KindGuestbookSnapshot nostr.Kind = 3312
	// 3314 is also Armada's Discover announcement kind (pkg/discover), but
	// on a different, public plane — the Guestbook fold sees only the
	// Timeout form (CORD-02 Appendix B).
	KindTimeout  nostr.Kind = 3314
	KindNickname nostr.Kind = 3315
)

const MaxSnapshotMembers = 400

var ErrGuestbookSnapshot = errors.New("community: invalid guestbook snapshot input")

type GuestbookSnapshot struct {
	From      Access
	To        Access
	Refounder nostr.Keyer
	ID        [32]byte
}

func (s GuestbookSnapshot) Build(ctx context.Context, g *GuestbookFold, removed []nostr.PubKey, at wire.Millis) ([]nostr.Event, error) {
	if g == nil || at < 0 || s.ID == ([32]byte{}) {
		return nil, ErrGuestbookSnapshot
	}
	if s.Refounder == nil {
		return nil, ErrGuestbookSnapshot
	}
	refounder, err := s.Refounder.GetPublicKey(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: refounder: %w", ErrGuestbookSnapshot, err)
	}
	if err := s.From.Validate(); err != nil {
		return nil, fmt.Errorf("%w: source access: %w", ErrGuestbookSnapshot, err)
	}
	if err := s.To.Validate(); err != nil {
		return nil, fmt.Errorf("%w: target access: %w", ErrGuestbookSnapshot, err)
	}
	if s.From.Identity != s.To.Identity || s.To.Legacy || s.To.RootEpoch == 0 ||
		s.From.RootEpoch != s.To.RootEpoch-1 || s.From.CommunityRoot == s.To.CommunityRoot {
		return nil, ErrGuestbookSnapshot
	}
	excluded := make(map[nostr.PubKey]struct{}, len(removed))
	for _, pk := range removed {
		if _, err := nostr.PubKeyFromHex(pk.Hex()); err != nil {
			return nil, fmt.Errorf("%w: removed member: %w", ErrGuestbookSnapshot, err)
		}
		excluded[pk] = struct{}{}
	}
	members := make([]string, 0)
	for _, pk := range g.Memberlist() {
		if _, err := nostr.PubKeyFromHex(pk.Hex()); err != nil {
			return nil, fmt.Errorf("%w: member: %w", ErrGuestbookSnapshot, err)
		}
		if _, skip := excluded[pk]; !skip {
			members = append(members, pk.Hex())
		}
	}
	if len(members) == 0 {
		return nil, nil
	}
	keys, err := GuestbookKeys(s.To)
	if err != nil {
		return nil, err
	}
	set, err := keys.KeySet()
	if err != nil {
		return nil, err
	}
	plane := NewPlaneStream(set, PlaneGuestbook, nil)
	sealKind, err := PlaneGuestbook.SealKind()
	if err != nil {
		return nil, err
	}
	n := (len(members)-1)/MaxSnapshotMembers + 1
	wraps := make([]nostr.Event, 0, n)
	for i := 0; i < n; i++ {
		start := i * MaxSnapshotMembers
		end := min(start+MaxSnapshotMembers, len(members))
		content, err := json.Marshal(members[start:end])
		if err != nil {
			return nil, err
		}
		rumor := nostr.Event{
			Kind:      KindGuestbookSnapshot,
			PubKey:    refounder,
			CreatedAt: nostr.Timestamp(at / 1000),
			Content:   string(content),
			Tags: nostr.Tags{
				{"snap", hex32(s.ID), wire.TagNumber(uint64(i)), wire.TagNumber(uint64(n))},
				wire.MS(at),
			},
		}
		wrap, err := plane.PublishSigner(ctx, sealKind, rumor, s.Refounder, nil)
		if err != nil {
			return nil, err
		}
		wraps = append(wraps, wrap)
	}
	return wraps, nil
}

// MemberState is one npub's coalesced Guestbook state.
type MemberState struct {
	Present bool
	// Time is the millisecond basis of the winning entry.
	Time wire.Millis
	// Kicked marks an authorized Kick (departure the target was asked to honor).
	Kicked bool
	// Snapshot marks secondhand seeding (never outranks a self-signed entry).
	Snapshot   bool
	SnapshotBy nostr.PubKey // honored only from the refounder of that epoch
}

// GuestbookFold coalesces Guestbook history flat: one final state per npub
// where the newest Join, Leave, Kick, or snapshot wins (CORD-02 §5).
type GuestbookFold struct {
	now wire.Millis // receiver clock, for the future-date drop
	// snapshotAuthority is the npub whose Refounding minted the epoch being
	// folded; only its snapshots are honored.
	snapshotAuthority nostr.PubKey
	// grantChains holds the synced Grant edition chains referenced by kick
	// citations (fed from the Control Plane fold).
	grantChains map[[32]byte][]struct {
		edition Edition
		hash    [32]byte
	}
	states    map[nostr.PubKey]*memberEntry
	timeouts  map[nostr.PubKey]timeoutEntry
	nicknames map[nostr.PubKey]nicknameEntry
	roster    *Roster
	banned    map[nostr.PubKey]struct{}
}

type memberEntry struct {
	state memberState
	// tiebreak: lower rumor id wins on equal time.
	rumorID nostr.ID
}

type memberState struct {
	present bool
	time    wire.Millis
	// kicked marks an authorized Kick (departure the target was asked to honor).
	kicked bool
	// snapshot marks secondhand seeding (never outranks a self-signed entry).
	snapshot   bool
	snapshotBy nostr.PubKey // honored only from the refounder of that epoch
	// inviteCreator and inviteLabel echo the ["invite", creator, label] tag on
	// a self-signed Join (CORD-05 §1). A zero creator means the Join carried no
	// attribution. A Leave or Kick keeps the last attribution so cumulative
	// per-link counts survive departure; a rejoin replaces it.
	inviteCreator nostr.PubKey
	inviteLabel   string
}

// Clock skew allowance: entries dated more than one hour ahead are dropped.
const MaxFutureSkew = 60 * 60 * 1000

var (
	ErrGuestbookRumor = errors.New("community: malformed guestbook rumor")
)

// NewGuestbookFold starts a coalesce at the receiver's current time.
func NewGuestbookFold(now wire.Millis, roster *Roster, snapshotAuthority nostr.PubKey) *GuestbookFold {
	return &GuestbookFold{
		now:               now,
		snapshotAuthority: snapshotAuthority,
		grantChains: map[[32]byte][]struct {
			edition Edition
			hash    [32]byte
		}{},
		states:    map[nostr.PubKey]*memberEntry{},
		timeouts:  map[nostr.PubKey]timeoutEntry{},
		nicknames: map[nostr.PubKey]nicknameEntry{},
		roster:    roster,
		banned:    map[nostr.PubKey]struct{}{},
	}
}

// SyncGrant feeds a synced Grant chain (head entry) so kick citations can
// resolve (block-until-synced, CORD-04 §5).
func (g *GuestbookFold) SyncGrantChain(grantEID [32]byte, entries []struct {
	edition Edition
	hash    [32]byte
}) {
	g.grantChains[grantEID] = entries
}

// SetBans seeds the Control Plane banlist; banned members are subtracted
// from the Complete Memberlist.
func (g *GuestbookFold) SetBans(list Banlist) {
	for _, m := range list.Members {
		g.banned[m] = struct{}{}
	}
}

// Apply coalesces one verified Guestbook rumor (already opened from its
// wrap/seal; signature checked by the envelope layer).
func (g *GuestbookFold) Apply(rumor nostr.Event) error {
	t, err := wire.ParseMS(rumor)
	if err != nil {
		// malformed ms tag: the entry is dropped, not interpreted
		return nil
	}
	// An entry dated more than one hour ahead is dropped outright.
	if t > g.now+MaxFutureSkew {
		return nil
	}
	if !rumor.CheckID() {
		return ErrGuestbookRumor
	}
	switch rumor.Kind {
	case KindJoinLeave:
		return g.applyJoinLeave(rumor, t)
	case KindKick:
		return g.applyKick(rumor, t)
	case KindGuestbookSnapshot:
		return g.applySnapshot(rumor, t)
	case KindTimeout:
		return g.applyTimeout(rumor, t)
	case KindNickname:
		return g.applyNickname(rumor, t)
	default:
		return fmt.Errorf("community: kind %d is not a guestbook rumor", rumor.Kind)
	}
}

// better orders entries: newer time wins; ties break by the lower rumor id
// (the inner event's, CORD-02 §5).
func better(timeA wire.Millis, idA [32]byte, timeB wire.Millis, idB [32]byte) bool {
	if timeA != timeB {
		return timeA > timeB
	}
	return idLess(idA, idB)
}

func idLess(a, b [32]byte) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

func (g *GuestbookFold) applyJoinLeave(rumor nostr.Event, t wire.Millis) error {
	content := rumor.Content
	if content != "join" && content != "leave" {
		// 3306's content is the verb; anything else is malformed.
		return nil
	}
	st := memberState{present: content == "join", time: t}
	if st.present {
		st.inviteCreator, st.inviteLabel = joinAttribution(rumor.Tags)
	} else if cur, ok := g.states[rumor.PubKey]; ok {
		// A Leave says nothing about how the member got in; keep the last
		// attribution so the cumulative count is not erased by departure.
		st.inviteCreator, st.inviteLabel = cur.state.inviteCreator, cur.state.inviteLabel
	}
	g.merge(rumor.PubKey, st, t, rumor.ID)
	return nil
}

// joinAttribution reads the optional Guestbook Join tag that echoes the invite
// which let the member in: ["invite", creator npub hex, label] (CORD-05 §1).
// A malformed tag is ignored rather than failing the join.
func joinAttribution(tags nostr.Tags) (nostr.PubKey, string) {
	for _, tag := range tags {
		if len(tag) < 2 || tag[0] != "invite" {
			continue
		}
		creator, err := nostr.PubKeyFromHex(tag[1])
		if err != nil {
			continue
		}
		label := ""
		if len(tag) > 2 {
			label = tag[2]
		}
		return creator, label
	}
	return nostr.PubKey{}, ""
}

func (g *GuestbookFold) applyKick(rumor nostr.Event, t wire.Millis) error {
	// A Kick names its target and cites the Grant it acts under.
	target, vac, err := parseKickTags(rumor)
	if err != nil {
		return err
	}
	// A Kick names its target and (unless the owner acts) cites the Grant
	// it acts under; the owner is supreme and needs no citation (CORD-04 §5).
	if target == (nostr.PubKey{}) {
		return ErrGuestbookRumor
	}
	if vac == nil && rumor.PubKey != g.roster.owner {
		return ErrGuestbookRumor
	}
	// The citation must resolve against a synced Grant chain (the owner
	// acts without one), then rank decides (CORD-04 §5, §6).
	if !g.kickCitationValid(rumor, vac) {
		return ErrUnranked
	}
	// The kick must currently be authorized: signer holds KICK and
	// strictly outranks the target (CORD-04 §6).
	if !g.roster.CanAct(rumor.PubKey, target, PermKick) {
		return ErrUnauthorized
	}
	st := memberState{present: false, time: t, kicked: true}
	if cur, ok := g.states[target]; ok {
		st.inviteCreator, st.inviteLabel = cur.state.inviteCreator, cur.state.inviteLabel
	}
	g.merge(target, st, t, rumor.ID)
	return nil
}

// kickCited verifies a kick's authority citation against a synced grant
// chain (block-until-synced + hash pin, CORD-04 §5). The owner needs no
// citation; everyone else does.
func (g *GuestbookFold) kickCitationValid(rumor nostr.Event, vac *Vac) bool {
	if rumor.PubKey == g.roster.owner {
		return true
	}
	chain, ok := g.grantChains[vac.GrantEID]
	if !ok {
		return false
	}
	for _, entry := range chain {
		if entry.edition.Version == vac.Version && entry.hash == vac.Hash {
			return true
		}
	}
	return false
}

// merge applies the newer-wins / lower-id-tiebreak rule for one npub.
func (g *GuestbookFold) merge(pk nostr.PubKey, st memberState, t wire.Millis, id nostr.ID) {
	if cur, ok := g.states[pk]; ok && !better(t, id, cur.state.time, cur.rumorID) {
		return
	}
	g.states[pk] = &memberEntry{state: st, rumorID: id}
}

// applySnapshot seeds absent states only: a snapshot is secondhand and any
// self-signed entry (or authorized Kick) newer than it supersedes it
// (CORD-02 §5). It is honored only from the refounder whose Refounding
// minted the epoch; the caller supplies that npub via SnapshotAuthority.
func (g *GuestbookFold) applySnapshot(rumor nostr.Event, t wire.Millis) error {
	if rumor.PubKey != g.snapshotAuthority {
		return nil
	}
	var members []string
	if err := json.Unmarshal([]byte(rumor.Content), &members); err != nil {
		return nil // malformed chunk: independently useful chunks still apply
	}
	// One id + one timestamp across all chunks; dedup is by member.
	for _, s := range members {
		id, err := parseHex32(s)
		if err != nil {
			continue
		}
		// Presence-only: absence means "no seed", never a negative state.
		if cur, ok := g.states[id]; ok && cur.state.present && !cur.state.snapshot {
			continue // a live self-signed state outranks any seed
		}
		g.merge(id, memberState{present: true, time: t, snapshot: true, snapshotBy: rumor.PubKey}, t, rumor.ID)
	}
	return nil
}

// KickTarget returns the member a Kick (kind 3309) names via its `p` tag.
// Unlike a Join or Leave, a Kick's author is the actor, not the subject, so
// callers that report a membership change must key it on the target.
func KickTarget(rumor nostr.Event) (nostr.PubKey, bool) {
	target, _, err := parseKickTags(rumor)
	if err != nil || target == (nostr.PubKey{}) {
		return nostr.PubKey{}, false
	}
	return target, true
}

func parseKickTags(rumor nostr.Event) (nostr.PubKey, *Vac, error) {
	var target nostr.PubKey
	var vac *Vac
	for _, tag := range rumor.Tags {
		if len(tag) < 2 {
			continue
		}
		switch tag[0] {
		case "p":
			id, err := parseHex32(tag[1])
			if err != nil {
				return nostr.PubKey{}, nil, ErrGuestbookRumor
			}
			target = id
		case "vac":
			// A malformed citation reads as absent (CORD-04 §1), so the
			// kick is judged like an uncited one rather than dropped as a
			// malformed rumor.
			if v, ok := parseVacLenient(tag); ok {
				vac = &v
			}
		}
	}
	return target, vac, nil
}

// Observation merges an author seen publishing (CORD-02 §5): an author
// seen publishing is observably present. Observation only counts forward:
// an author re-enters the list on activity newer than their latest Leave,
// Kick, or Ban.
func (g *GuestbookFold) Observe(pk nostr.PubKey, t wire.Millis) {
	if cur, ok := g.states[pk]; ok && (!cur.state.present || cur.state.kicked) && t <= cur.state.time {
		return // observation older than their departure cannot resurrect
	}
	if cur, ok := g.states[pk]; ok && cur.state.present {
		return
	}
	g.states[pk] = &memberEntry{state: memberState{present: true, time: t}}
}

// InviteAttribution is the invite a member's current Join echoed: the link's
// creator and label (CORD-05 §1). The token is never part of the tag, so two
// links of one creator that share a label are indistinguishable here.
type InviteAttribution struct {
	Creator nostr.PubKey
	Label   string
}

// InviteAttributions returns the invite attribution of every currently present
// member whose Join carried one, keyed by member. Observed authors and members
// seeded from a Refounding snapshot have none.
func (g *GuestbookFold) InviteAttributions() map[nostr.PubKey]InviteAttribution {
	out := make(map[nostr.PubKey]InviteAttribution, len(g.states))
	for pk, entry := range g.states {
		if !entry.state.present || entry.state.inviteCreator == (nostr.PubKey{}) {
			continue
		}
		if _, banned := g.banned[pk]; banned {
			continue
		}
		out[pk] = InviteAttribution{
			Creator: entry.state.inviteCreator,
			Label:   entry.state.inviteLabel,
		}
	}
	return out
}

// InviteAttributionsEver returns the invite attribution of every member whose
// latest self-signed Join carried one, including members who have since left
// or been kicked. A rejoin replaces the attribution, so this counts members,
// not join events, and is advisory only: the tag is self-reported.
func (g *GuestbookFold) InviteAttributionsEver() map[nostr.PubKey]InviteAttribution {
	out := make(map[nostr.PubKey]InviteAttribution)
	for pk, entry := range g.states {
		if entry.state.inviteCreator == (nostr.PubKey{}) {
			continue
		}
		out[pk] = InviteAttribution{
			Creator: entry.state.inviteCreator,
			Label:   entry.state.inviteLabel,
		}
	}
	return out
}

// Memberlist returns the Complete Memberlist: the coalesced Guestbook,
// merged with observed authors, minus the Banlist (CORD-02 §5). Order is
// by npub hex for determinism.
func (g *GuestbookFold) Memberlist() []nostr.PubKey {
	out := make([]nostr.PubKey, 0, len(g.states))
	for pk, entry := range g.states {
		if !entry.state.present {
			continue
		}
		if _, ban := g.banned[pk]; ban {
			continue
		}
		out = append(out, pk)
	}
	sort.Slice(out, func(i, j int) bool { return idLess(out[i], out[j]) })
	return out
}

// State returns one npub's coalesced state.
func (g *GuestbookFold) State(pk nostr.PubKey) (MemberState, bool) {
	entry, ok := g.states[pk]
	if !ok {
		return MemberState{}, false
	}
	return MemberState{
		Present:    entry.state.present,
		Time:       entry.state.time,
		Kicked:     entry.state.kicked,
		Snapshot:   entry.state.snapshot,
		SnapshotBy: entry.state.snapshotBy,
	}, true
}
