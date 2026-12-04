package community

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// stateSnapshotVersion is the on-disk format revision. Bump it on any change
// so a caller can fall back to a full re-fold; adding a field changes what a
// stale snapshot would silently drop on the next edit.
const stateSnapshotVersion = 3

var (
	// ErrSnapshotFormat reports a snapshot that cannot be decoded.
	ErrSnapshotFormat = errors.New("community: malformed state snapshot")
	// ErrSnapshotVersion reports a snapshot written by another format
	// revision, which the caller must discard and re-fold.
	ErrSnapshotVersion = errors.New("community: unsupported state snapshot version")
)

// Snapshot returns a serializable form of the folded state (including the
// internal fold inputs needed to apply later editions incrementally).
//
// It is the warm-start counterpart to folding the stored editions again: the
// encoded value captures every field Accept/accept and the guestbook's merge
// rules read, so a restored State behaves identically to the one that was
// folded. The output is deterministic (encoding/json sorts map keys).
func (s *State) Snapshot() ([]byte, error) {
	if s == nil || s.Roster == nil || s.Fold == nil || s.Guest == nil {
		return nil, fmt.Errorf("%w: nil state, roster, fold, or guestbook", ErrSnapshotFormat)
	}
	snap := stateSnapshot{
		Version: stateSnapshotVersion,
		Access: accessSnapshot{
			Owner:         hex32(s.Access.Identity.Owner),
			OwnerSalt:     hex32(s.Access.Identity.OwnerSalt),
			CommunityRoot: hex32(s.Access.CommunityRoot),
			RootEpoch:     s.Access.RootEpoch,
			ControlPK:     hex32(s.Access.ControlPK),
			Legacy:        s.Access.Legacy,
		},
		Meta:  s.Meta,
		Bans:  banlistSnapshot{},
		Fold:  &foldSnapshot{Entities: make(map[string][]foldEntrySnapshot, len(s.Fold.entities))},
		Guest: &guestbookSnapshot{},
	}
	if s.Access.ControlRoot != nil {
		root := hex32(*s.Access.ControlRoot)
		snap.Access.ControlRoot = &root
	}

	// Roster: owner/communityID are re-derived from Access on restore, so
	// only the folded maps need to round-trip.
	rs := &rosterSnapshot{
		Roles:  make(map[string]roleSnapshot, len(s.Roster.roles)),
		Grants: make(map[string]grantSnapshot, len(s.Roster.grants)),
	}
	for id, role := range s.Roster.roles {
		rs.Roles[hex32(id)] = roleSnapshot{
			Name:        role.Name,
			Position:    role.Position,
			Permissions: role.Permissions,
			ScopeServer: role.ScopeServer,
			ScopeChan:   hex32(role.ScopeChan),
			Color:       role.Color,
		}
	}
	for eid, grant := range s.Roster.grants {
		gs := grantSnapshot{Member: hex32(grant.Member), ControlWrap: grant.ControlWrap}
		if len(grant.RoleIDs) > 0 {
			gs.RoleIDs = make([]string, 0, len(grant.RoleIDs))
			for _, id := range grant.RoleIDs {
				gs.RoleIDs = append(gs.RoleIDs, hex32(id))
			}
		}
		rs.Grants[hex32(eid)] = gs
	}
	snap.Roster = rs

	// Fold: every accepted chain entry, with the exact hash and actor the
	// fold uses to resolve authority citations and extend the chain.
	for eid, chain := range s.Fold.entities {
		entries := make([]foldEntrySnapshot, 0, len(chain))
		for _, c := range chain {
			entries = append(entries, foldEntrySnapshot{
				Edition: encodeEdition(c.edition),
				Hash:    hex32(c.hash),
				Actor:   hex32(c.actor),
			})
		}
		snap.Fold.Entities[hex32(eid)] = entries
	}

	// Guestbook: the coalesced per-member states, the mirrored Grant chains
	// kick citations resolve against, and the ban set.
	snap.Guest.Now = s.Guest.now
	snap.Guest.SnapshotAuthority = hex32(s.Guest.snapshotAuthority)
	snap.Guest.GrantChains = make(map[string][]grantChainSnapshot, len(s.Guest.grantChains))
	for eid, chain := range s.Guest.grantChains {
		entries := make([]grantChainSnapshot, 0, len(chain))
		for _, c := range chain {
			entries = append(entries, grantChainSnapshot{
				Edition: encodeEdition(c.edition),
				Hash:    hex32(c.hash),
			})
		}
		snap.Guest.GrantChains[hex32(eid)] = entries
	}
	snap.Guest.States = make(map[string]memberEntrySnapshot, len(s.Guest.states))
	for pk, entry := range s.Guest.states {
		inviteCreator := ""
		if entry.state.inviteCreator != (nostr.PubKey{}) {
			inviteCreator = hex32(entry.state.inviteCreator)
		}
		snap.Guest.States[hex32(pk)] = memberEntrySnapshot{
			Present:       entry.state.present,
			Time:          entry.state.time,
			Kicked:        entry.state.kicked,
			Snapshot:      entry.state.snapshot,
			SnapshotBy:    hex32(entry.state.snapshotBy),
			RumorID:       entry.rumorID.Hex(),
			InviteCreator: inviteCreator,
			InviteLabel:   entry.state.inviteLabel,
		}
	}
	snap.Guest.Timeouts = make(map[string]moderationSnap, len(s.Guest.timeouts))
	for pk, e := range s.Guest.timeouts {
		snap.Guest.Timeouts[hex32(pk)] = moderationSnap{
			Until: e.until, Time: e.time, ID: hex32(e.id), Author: hex32(e.author),
		}
	}
	snap.Guest.Nicknames = make(map[string]moderationSnap, len(s.Guest.nicknames))
	for pk, e := range s.Guest.nicknames {
		snap.Guest.Nicknames[hex32(pk)] = moderationSnap{
			Name: e.name, Time: e.time, ID: hex32(e.id), Author: hex32(e.author),
		}
	}
	if len(s.Guest.banned) > 0 {
		snap.Guest.Banned = make([]string, 0, len(s.Guest.banned))
		for pk := range s.Guest.banned {
			snap.Guest.Banned = append(snap.Guest.Banned, hex32(pk))
		}
		sort.Strings(snap.Guest.Banned)
	}

	// Derived projections.
	if len(s.Bans.Members) > 0 {
		snap.Bans.Members = make([]string, 0, len(s.Bans.Members))
		for _, m := range s.Bans.Members {
			snap.Bans.Members = append(snap.Bans.Members, hex32(m))
		}
	}
	snap.Channel = make(map[string]channelSnapshot, len(s.Channel))
	for id, ch := range s.Channel {
		row := channelSnapshot{
			Name:        ch.Name,
			Private:     ch.Private,
			Deleted:     ch.Deleted,
			Custom:      ch.Custom,
			Extra:       ch.Extra,
			Sealed:      ch.Sealed,
			SealedEpoch: ch.SealedEpoch,
			PublicUntil: ch.PublicUntil,
		}
		if ch.SealedPrev != nil {
			row.SealedPrev = hex32(*ch.SealedPrev)
		}
		if ch.Creator != nil {
			row.Creator = hex32(*ch.Creator)
		}
		snap.Channel[hex32(id)] = row
	}
	snap.Writers = make(map[string]json.RawMessage, len(s.Writers))
	for id := range s.Writers {
		// The original content is kept so decode/coordinate validation
		// runs again on restore, exactly as on the live fold.
		if entry, ok := s.Fold.entities[WritersLocator(s.Access.Identity.ID, id)]; ok && len(entry) > 0 {
			row := entry[len(entry)-1].edition.Content
			snap.Writers[hex32(id)] = json.RawMessage(row)
		}
	}
	if len(s.PrivateEpoch) > 0 {
		snap.PrivateEpoch = make(map[string]uint64, len(s.PrivateEpoch))
		for id, epoch := range s.PrivateEpoch {
			snap.PrivateEpoch[hex32(id)] = epoch
		}
	}
	snap.ACLs = make(map[string]aclSnapshot, len(s.ACLs))
	for eid, acl := range s.ACLs {
		snap.ACLs[hex32(eid)] = aclSnapshot{
			Scope: hex32(acl.Scope), TargetKind: string(acl.Kind),
			TargetID: hex32(acl.TargetID), Allow: acl.Allow, Deny: acl.Deny,
		}
	}
	snap.Categories = make(map[string]categorySnapshot, len(s.Categories))
	for id, cat := range s.Categories {
		snap.Categories[hex32(id)] = categorySnapshot{
			Name: cat.Name, Position: cat.Position, Deleted: cat.Deleted,
		}
	}
	snap.Syncs = make(map[string]syncSnapshot, len(s.Syncs))
	for chID, sync := range s.Syncs {
		row := syncSnapshot{Channel: hex32(sync.Channel)}
		if sync.SyncTo != nil {
			row.SyncTo = hex32(*sync.SyncTo)
		}
		snap.Syncs[hex32(chID)] = row
	}
	snap.Registry = make(map[string][]string, len(s.Registry))
	for eid, reg := range s.Registry {
		links := make([]string, 0, len(reg.LinkSigners))
		for _, pk := range reg.LinkSigners {
			links = append(links, hex32(pk))
		}
		snap.Registry[hex32(eid)] = links
	}

	return json.Marshal(snap)
}

// RestoreState decodes a Snapshot into a State bound to the same access
// material. It re-binds the internal cross-pointers the fold relies on
// (Fold.guestbook -> State.Guest, GuestbookFold.roster -> State.Roster) and
// the roster's owner/communityID, so the restored State can apply later
// editions exactly like the State it was serialized from.
func RestoreState(data []byte) (*State, error) {
	var snap stateSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSnapshotFormat, err)
	}
	if snap.Version != stateSnapshotVersion {
		return nil, fmt.Errorf("%w: got %d want %d", ErrSnapshotVersion, snap.Version, stateSnapshotVersion)
	}

	access, err := decodeAccess(snap.Access)
	if err != nil {
		return nil, err
	}
	if snap.Roster == nil || snap.Fold == nil || snap.Guest == nil {
		return nil, fmt.Errorf("%w: missing roster, fold, or guestbook", ErrSnapshotFormat)
	}
	roster, err := decodeRoster(*snap.Roster, access)
	if err != nil {
		return nil, err
	}
	fold, err := decodeFold(*snap.Fold)
	if err != nil {
		return nil, err
	}
	guest, err := decodeGuestbook(*snap.Guest, roster)
	if err != nil {
		return nil, err
	}
	// Cross-bind the pointers the fold and guestbook share, exactly as
	// NewState/BindGuestbook establish them. The v2 view is derived from the
	// folded editions rather than serialized: re-verifying their Rumors
	// recovers the Marked/Eb tags and the hashes Tenures seal (CORD-04 §1/§9).
	fold.BindGuestbook(guest)
	fold.rebuildRolesV2(roster.v2)
	fold.BindRolesV2(roster.v2)

	bans, err := decodeBanlist(snap.Bans)
	if err != nil {
		return nil, err
	}
	channels, err := decodeChannels(snap.Channel)
	if err != nil {
		return nil, err
	}
	registry, err := decodeRegistry(snap.Registry)
	if err != nil {
		return nil, err
	}
	acls, err := decodeACLs(snap.ACLs)
	if err != nil {
		return nil, err
	}
	categories, err := decodeCategories(snap.Categories)
	if err != nil {
		return nil, err
	}
	syncs, err := decodeSyncs(snap.Syncs)
	if err != nil {
		return nil, err
	}
	writers, err := decodeWriters(access.Identity.ID, snap.Writers)
	if err != nil {
		return nil, err
	}
	privateEpochs, err := decodePrivateEpochs(snap.PrivateEpoch)
	if err != nil {
		return nil, err
	}

	return &State{
		Access:       access,
		Roster:       roster,
		Fold:         fold,
		Guest:        guest,
		Bans:         bans,
		Meta:         snap.Meta,
		Channel:      channels,
		Registry:     registry,
		ACLs:         acls,
		Categories:   categories,
		Syncs:        syncs,
		Writers:      writers,
		PrivateEpoch: privateEpochs,
	}, nil
}

// stateSnapshot is the top-level DTO. Unexported types cannot be encoded by
// encoding/json directly, so every field of the engine types is mirrored here
// with hex/btye-safe forms.
type stateSnapshot struct {
	Version      int                         `json:"version"`
	Access       accessSnapshot              `json:"access"`
	Roster       *rosterSnapshot             `json:"roster"`
	Fold         *foldSnapshot               `json:"fold"`
	Guest        *guestbookSnapshot          `json:"guest"`
	Bans         banlistSnapshot             `json:"bans"`
	Meta         *Metadata                   `json:"meta,omitempty"`
	Channel      map[string]channelSnapshot  `json:"channel"`
	Registry     map[string][]string         `json:"registry"`
	ACLs         map[string]aclSnapshot      `json:"acls,omitempty"`
	Categories   map[string]categorySnapshot `json:"categories,omitempty"`
	Syncs        map[string]syncSnapshot     `json:"syncs,omitempty"`
	Writers      map[string]json.RawMessage  `json:"writers,omitempty"`
	PrivateEpoch map[string]uint64           `json:"private_epoch,omitempty"`
}

type aclSnapshot struct {
	Scope      string `json:"scope"`
	TargetKind string `json:"target_kind"`
	TargetID   string `json:"target_id"`
	Allow      uint64 `json:"allow"`
	Deny       uint64 `json:"deny"`
}

type categorySnapshot struct {
	Name     string `json:"name"`
	Position string `json:"position"`
	Deleted  bool   `json:"deleted,omitempty"`
}

type syncSnapshot struct {
	Channel string `json:"channel"`
	SyncTo  string `json:"sync_to,omitempty"`
}

type accessSnapshot struct {
	Owner         string  `json:"owner"`
	OwnerSalt     string  `json:"owner_salt"`
	CommunityRoot string  `json:"community_root"`
	RootEpoch     uint64  `json:"root_epoch"`
	ControlPK     string  `json:"control_pk"`
	ControlRoot   *string `json:"control_root,omitempty"`
	Legacy        bool    `json:"legacy,omitempty"`
}

type rosterSnapshot struct {
	Roles  map[string]roleSnapshot  `json:"roles"`
	Grants map[string]grantSnapshot `json:"grants"`
}

type roleSnapshot struct {
	Name        string `json:"name"`
	Position    uint32 `json:"position"`
	Permissions uint64 `json:"permissions"`
	ScopeServer bool   `json:"scope_server"`
	ScopeChan   string `json:"scope_chan"`
	Color       uint32 `json:"color"`
}

type grantSnapshot struct {
	Member      string   `json:"member"`
	RoleIDs     []string `json:"role_ids"`
	ControlWrap []byte   `json:"control_wrap,omitempty"`
}

type foldSnapshot struct {
	Entities map[string][]foldEntrySnapshot `json:"entities"`
}

type foldEntrySnapshot struct {
	Edition editionSnapshot `json:"edition"`
	Hash    string          `json:"hash"`
	Actor   string          `json:"actor"`
}

type editionSnapshot struct {
	Rumor   nostr.Event  `json:"rumor"`
	VSK     int          `json:"vsk"`
	EID     string       `json:"eid"`
	Version uint64       `json:"version"`
	Prev    *string      `json:"prev,omitempty"`
	Content []byte       `json:"content"`
	Vac     *vacSnapshot `json:"vac,omitempty"`
}

type vacSnapshot struct {
	GrantEID string `json:"grant_eid"`
	Version  uint64 `json:"version"`
	Hash     string `json:"hash"`
}

type guestbookSnapshot struct {
	Now               wire.Millis                     `json:"now"`
	SnapshotAuthority string                          `json:"snapshot_authority"`
	GrantChains       map[string][]grantChainSnapshot `json:"grant_chains"`
	States            map[string]memberEntrySnapshot  `json:"states"`
	Timeouts          map[string]moderationSnap       `json:"timeouts,omitempty"`
	Nicknames         map[string]moderationSnap       `json:"nicknames,omitempty"`
	Banned            []string                        `json:"banned"`
}

type moderationSnap struct {
	Until  uint64      `json:"until,omitempty"`
	Name   string      `json:"name,omitempty"`
	Time   wire.Millis `json:"time"`
	ID     string      `json:"id"`
	Author string      `json:"author"`
}

type grantChainSnapshot struct {
	Edition editionSnapshot `json:"edition"`
	Hash    string          `json:"hash"`
}

type memberEntrySnapshot struct {
	Present    bool        `json:"present"`
	Time       wire.Millis `json:"time"`
	Kicked     bool        `json:"kicked,omitempty"`
	Snapshot   bool        `json:"snapshot,omitempty"`
	SnapshotBy string      `json:"snapshot_by,omitempty"`
	RumorID    string      `json:"rumor_id"`
	// InviteCreator/InviteLabel keep the last Join's per-link attribution so
	// cumulative counts survive a warm restore. Optional: older snapshots and
	// snapshot-seeded members carry none.
	InviteCreator string `json:"invite_creator,omitempty"`
	InviteLabel   string `json:"invite_label,omitempty"`
}

type banlistSnapshot struct {
	Members []string `json:"members"`
}

type channelSnapshot struct {
	Name    string                     `json:"name"`
	Private bool                       `json:"private,omitempty"`
	Deleted bool                       `json:"deleted,omitempty"`
	Custom  map[string]json.RawMessage `json:"custom,omitempty"`
	// Extra preserves top-level channel fields this revision does not
	// interpret, so a warm restore keeps them for the next edit (CORD-02 §6).
	Extra map[string]json.RawMessage `json:"extra,omitempty"`
	// Sealed private-channel metadata (CORD-03 §2).
	Sealed      string `json:"sealed,omitempty"`
	SealedEpoch uint64 `json:"sealed_epoch,omitempty"`
	SealedPrev  string `json:"sealed_prev,omitempty"`
	Creator     string `json:"creator,omitempty"`
	PublicUntil int64  `json:"public_until,omitempty"`
}

// encodeEdition mirrors an Edition into its serializable form.
func encodeEdition(e Edition) editionSnapshot {
	es := editionSnapshot{
		Rumor:   e.Rumor,
		VSK:     int(e.VSK),
		EID:     hex32(e.EID),
		Version: e.Version,
		Content: e.Content,
	}
	if e.Prev != nil {
		prev := hex32(*e.Prev)
		es.Prev = &prev
	}
	if e.Vac != nil {
		es.Vac = &vacSnapshot{
			GrantEID: hex32(e.Vac.GrantEID),
			Version:  e.Vac.Version,
			Hash:     hex32(e.Vac.Hash),
		}
	}
	return es
}

func decodeEdition(es editionSnapshot) (Edition, error) {
	eid, err := parseHex32(es.EID)
	if err != nil {
		return Edition{}, fmt.Errorf("%w: edition eid: %v", ErrSnapshotFormat, err)
	}
	e := Edition{
		Rumor:   es.Rumor,
		VSK:     VSK(es.VSK),
		EID:     eid,
		Version: es.Version,
		Content: es.Content,
	}
	if es.Prev != nil {
		prev, err := parseHex32(*es.Prev)
		if err != nil {
			return Edition{}, fmt.Errorf("%w: edition prev: %v", ErrSnapshotFormat, err)
		}
		e.Prev = &prev
	}
	if es.Vac != nil {
		grantEID, err := parseHex32(es.Vac.GrantEID)
		if err != nil {
			return Edition{}, fmt.Errorf("%w: vac grant eid: %v", ErrSnapshotFormat, err)
		}
		hash, err := parseHex32(es.Vac.Hash)
		if err != nil {
			return Edition{}, fmt.Errorf("%w: vac hash: %v", ErrSnapshotFormat, err)
		}
		e.Vac = &Vac{GrantEID: grantEID, Version: es.Vac.Version, Hash: hash}
	}
	return e, nil
}

func decodeAccess(a accessSnapshot) (Access, error) {
	ownerID, err := parseHex32(a.Owner)
	if err != nil {
		return Access{}, fmt.Errorf("%w: access owner: %v", ErrSnapshotFormat, err)
	}
	salt, err := parseHex32(a.OwnerSalt)
	if err != nil {
		return Access{}, fmt.Errorf("%w: access owner salt: %v", ErrSnapshotFormat, err)
	}
	root, err := parseHex32(a.CommunityRoot)
	if err != nil {
		return Access{}, fmt.Errorf("%w: access community root: %v", ErrSnapshotFormat, err)
	}
	controlPK, err := parseHex32(a.ControlPK)
	if err != nil {
		return Access{}, fmt.Errorf("%w: access control pk: %v", ErrSnapshotFormat, err)
	}
	owner := nostr.PubKey(ownerID)
	access := Access{
		Identity:      Identity{ID: CommunityID(owner, salt), Owner: owner, OwnerSalt: salt},
		CommunityRoot: root,
		RootEpoch:     a.RootEpoch,
		ControlPK:     nostr.PubKey(controlPK),
		Legacy:        a.Legacy,
	}
	if a.ControlRoot != nil {
		cr, err := parseHex32(*a.ControlRoot)
		if err != nil {
			return Access{}, fmt.Errorf("%w: access control root: %v", ErrSnapshotFormat, err)
		}
		access.ControlRoot = &cr
	}
	if err := access.Validate(); err != nil {
		return Access{}, fmt.Errorf("%w: access: %v", ErrSnapshotFormat, err)
	}
	return access, nil
}

func decodeRoster(rs rosterSnapshot, access Access) (*Roster, error) {
	roster := &Roster{
		roles:       make(map[[32]byte]Role, len(rs.Roles)),
		grants:      make(map[[32]byte]Grant, len(rs.Grants)),
		owner:       access.Identity.Owner,
		communityID: access.Identity.ID,
		v2:          newRolesV2(access.Identity.ID, access.Identity.Owner),
	}
	for key, rv := range rs.Roles {
		id, err := parseHex32(key)
		if err != nil {
			return nil, fmt.Errorf("%w: role key: %v", ErrSnapshotFormat, err)
		}
		role := Role{
			RoleID:      id,
			Name:        rv.Name,
			Position:    rv.Position,
			Permissions: rv.Permissions,
			ScopeServer: rv.ScopeServer,
			Color:       rv.Color,
		}
		if rv.ScopeChan != "" {
			scope, err := parseHex32(rv.ScopeChan)
			if err != nil {
				return nil, fmt.Errorf("%w: role scope chan: %v", ErrSnapshotFormat, err)
			}
			role.ScopeChan = scope
		}
		roster.roles[id] = role
	}
	for key, gv := range rs.Grants {
		eid, err := parseHex32(key)
		if err != nil {
			return nil, fmt.Errorf("%w: grant key: %v", ErrSnapshotFormat, err)
		}
		member, err := parseHex32(gv.Member)
		if err != nil {
			return nil, fmt.Errorf("%w: grant member: %v", ErrSnapshotFormat, err)
		}
		grant := Grant{Member: nostr.PubKey(member), ControlWrap: gv.ControlWrap}
		if len(gv.RoleIDs) > 0 {
			grant.RoleIDs = make([][32]byte, 0, len(gv.RoleIDs))
			for _, s := range gv.RoleIDs {
				id, err := parseHex32(s)
				if err != nil {
					return nil, fmt.Errorf("%w: grant role id: %v", ErrSnapshotFormat, err)
				}
				grant.RoleIDs = append(grant.RoleIDs, id)
			}
		}
		roster.grants[eid] = grant
	}
	return roster, nil
}

func decodeFold(fs foldSnapshot) (*Fold, error) {
	fold := NewFold()
	for key, entries := range fs.Entities {
		eid, err := parseHex32(key)
		if err != nil {
			return nil, fmt.Errorf("%w: fold entity key: %v", ErrSnapshotFormat, err)
		}
		chain := make([]foldEntry, 0, len(entries))
		for _, es := range entries {
			edition, err := decodeEdition(es.Edition)
			if err != nil {
				return nil, err
			}
			hash, err := parseHex32(es.Hash)
			if err != nil {
				return nil, fmt.Errorf("%w: fold entry hash: %v", ErrSnapshotFormat, err)
			}
			actor, err := parseHex32(es.Actor)
			if err != nil {
				return nil, fmt.Errorf("%w: fold entry actor: %v", ErrSnapshotFormat, err)
			}
			chain = append(chain, foldEntry{edition: edition, hash: hash, actor: nostr.PubKey(actor)})
		}
		fold.entities[eid] = chain
	}
	return fold, nil
}

func decodeGuestbook(gs guestbookSnapshot, roster *Roster) (*GuestbookFold, error) {
	authority, err := parseHex32(gs.SnapshotAuthority)
	if err != nil {
		return nil, fmt.Errorf("%w: guestbook snapshot authority: %v", ErrSnapshotFormat, err)
	}
	guest := &GuestbookFold{
		now:               gs.Now,
		snapshotAuthority: nostr.PubKey(authority),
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
	for key, entries := range gs.GrantChains {
		eid, err := parseHex32(key)
		if err != nil {
			return nil, fmt.Errorf("%w: guestbook grant chain key: %v", ErrSnapshotFormat, err)
		}
		chain := make([]struct {
			edition Edition
			hash    [32]byte
		}, 0, len(entries))
		for _, ges := range entries {
			edition, err := decodeEdition(ges.Edition)
			if err != nil {
				return nil, err
			}
			hash, err := parseHex32(ges.Hash)
			if err != nil {
				return nil, fmt.Errorf("%w: guestbook grant chain hash: %v", ErrSnapshotFormat, err)
			}
			chain = append(chain, struct {
				edition Edition
				hash    [32]byte
			}{edition, hash})
		}
		guest.grantChains[eid] = chain
	}
	for key, ms := range gs.States {
		pk, err := parseHex32(key)
		if err != nil {
			return nil, fmt.Errorf("%w: guestbook member key: %v", ErrSnapshotFormat, err)
		}
		var snapshotBy nostr.PubKey
		if ms.SnapshotBy != "" {
			sb, err := parseHex32(ms.SnapshotBy)
			if err != nil {
				return nil, fmt.Errorf("%w: guestbook snapshot_by: %v", ErrSnapshotFormat, err)
			}
			snapshotBy = nostr.PubKey(sb)
		}
		rumorID, err := parseHex32(ms.RumorID)
		if err != nil {
			return nil, fmt.Errorf("%w: guestbook rumor id: %v", ErrSnapshotFormat, err)
		}
		var inviteCreator nostr.PubKey
		if ms.InviteCreator != "" {
			creator, err := parseHex32(ms.InviteCreator)
			if err != nil {
				return nil, fmt.Errorf("%w: guestbook invite creator: %v", ErrSnapshotFormat, err)
			}
			inviteCreator = nostr.PubKey(creator)
		}
		guest.states[nostr.PubKey(pk)] = &memberEntry{
			state: memberState{
				present:       ms.Present,
				time:          ms.Time,
				kicked:        ms.Kicked,
				snapshot:      ms.Snapshot,
				snapshotBy:    snapshotBy,
				inviteCreator: inviteCreator,
				inviteLabel:   ms.InviteLabel,
			},
			rumorID: nostr.ID(rumorID),
		}
	}
	for _, b := range gs.Banned {
		pk, err := parseHex32(b)
		if err != nil {
			return nil, fmt.Errorf("%w: guestbook banned: %v", ErrSnapshotFormat, err)
		}
		guest.banned[nostr.PubKey(pk)] = struct{}{}
	}
	for key, e := range gs.Timeouts {
		pk, err := parseHex32(key)
		if err != nil {
			return nil, fmt.Errorf("%w: guestbook timeout key: %v", ErrSnapshotFormat, err)
		}
		id, err := parseHex32(e.ID)
		if err != nil {
			return nil, err
		}
		author, err := parseHex32(e.Author)
		if err != nil {
			return nil, err
		}
		guest.timeouts[nostr.PubKey(pk)] = timeoutEntry{
			until: e.Until, time: e.Time, id: id, author: nostr.PubKey(author),
		}
	}
	for key, e := range gs.Nicknames {
		pk, err := parseHex32(key)
		if err != nil {
			return nil, fmt.Errorf("%w: guestbook nickname key: %v", ErrSnapshotFormat, err)
		}
		id, err := parseHex32(e.ID)
		if err != nil {
			return nil, err
		}
		author, err := parseHex32(e.Author)
		if err != nil {
			return nil, err
		}
		guest.nicknames[nostr.PubKey(pk)] = nicknameEntry{
			name: e.Name, time: e.Time, id: id, author: nostr.PubKey(author),
		}
	}
	return guest, nil
}

func decodeBanlist(bs banlistSnapshot) (Banlist, error) {
	list := Banlist{}
	if len(bs.Members) > 0 {
		list.Members = make([]nostr.PubKey, 0, len(bs.Members))
		for _, s := range bs.Members {
			pk, err := parseHex32(s)
			if err != nil {
				return Banlist{}, fmt.Errorf("%w: banlist member: %v", ErrSnapshotFormat, err)
			}
			list.Members = append(list.Members, nostr.PubKey(pk))
		}
	}
	return list, nil
}

func decodeChannels(cs map[string]channelSnapshot) (map[[32]byte]ChannelMetadata, error) {
	out := make(map[[32]byte]ChannelMetadata, len(cs))
	for key, cv := range cs {
		id, err := parseHex32(key)
		if err != nil {
			return nil, fmt.Errorf("%w: channel key: %v", ErrSnapshotFormat, err)
		}
		ch := ChannelMetadata{
			ChannelID: id, Name: cv.Name, Private: cv.Private, Deleted: cv.Deleted,
			Custom: cv.Custom, Extra: cv.Extra,
			Sealed: cv.Sealed, SealedEpoch: cv.SealedEpoch, PublicUntil: cv.PublicUntil,
		}
		if cv.SealedPrev != "" {
			prev, err := parseHex32(cv.SealedPrev)
			if err != nil {
				return nil, fmt.Errorf("%w: sealed prev: %v", ErrSnapshotFormat, err)
			}
			ch.SealedPrev = &prev
		}
		if cv.Creator != "" {
			creator, err := parseHex32(cv.Creator)
			if err != nil {
				return nil, fmt.Errorf("%w: channel creator: %v", ErrSnapshotFormat, err)
			}
			ch.Creator = &creator
		}
		out[id] = ch
	}
	return out, nil
}

func decodeRegistry(rs map[string][]string) (map[[32]byte]InviteRegistry, error) {
	out := make(map[[32]byte]InviteRegistry, len(rs))
	for key, links := range rs {
		eid, err := parseHex32(key)
		if err != nil {
			return nil, fmt.Errorf("%w: registry key: %v", ErrSnapshotFormat, err)
		}
		reg := InviteRegistry{}
		if len(links) > 0 {
			reg.LinkSigners = make([]nostr.PubKey, 0, len(links))
			for _, s := range links {
				pk, err := parseHex32(s)
				if err != nil {
					return nil, fmt.Errorf("%w: registry link signer: %v", ErrSnapshotFormat, err)
				}
				reg.LinkSigners = append(reg.LinkSigners, nostr.PubKey(pk))
			}
		}
		out[eid] = reg
	}
	return out, nil
}

func decodeACLs(rows map[string]aclSnapshot) (map[[32]byte]ACL, error) {
	out := map[[32]byte]ACL{}
	for key, row := range rows {
		eid, err := parseHex32(key)
		if err != nil {
			return nil, fmt.Errorf("%w: acl key: %v", ErrSnapshotFormat, err)
		}
		scope, err := parseHex32(row.Scope)
		if err != nil {
			return nil, fmt.Errorf("%w: acl scope: %v", ErrSnapshotFormat, err)
		}
		target, err := parseHex32(row.TargetID)
		if err != nil {
			return nil, fmt.Errorf("%w: acl target: %v", ErrSnapshotFormat, err)
		}
		out[eid] = ACL{Scope: scope, Kind: ACLTargetKind(row.TargetKind), TargetID: target, Allow: row.Allow, Deny: row.Deny}
	}
	return out, nil
}

func decodeCategories(rows map[string]categorySnapshot) (map[[32]byte]Category, error) {
	out := map[[32]byte]Category{}
	for key, row := range rows {
		id, err := parseHex32(key)
		if err != nil {
			return nil, fmt.Errorf("%w: category key: %v", ErrSnapshotFormat, err)
		}
		out[id] = Category{CategoryID: id, Name: row.Name, Position: row.Position, Deleted: row.Deleted}
	}
	return out, nil
}

func decodeSyncs(rows map[string]syncSnapshot) (map[[32]byte]Sync, error) {
	out := map[[32]byte]Sync{}
	for key, row := range rows {
		chID, err := parseHex32(key)
		if err != nil {
			return nil, fmt.Errorf("%w: sync key: %v", ErrSnapshotFormat, err)
		}
		channel, err := parseHex32(row.Channel)
		if err != nil {
			return nil, fmt.Errorf("%w: sync channel: %v", ErrSnapshotFormat, err)
		}
		s := Sync{Channel: channel}
		if row.SyncTo != "" {
			to, err := parseHex32(row.SyncTo)
			if err != nil {
				return nil, fmt.Errorf("%w: sync category: %v", ErrSnapshotFormat, err)
			}
			s.SyncTo = &to
		}
		out[chID] = s
	}
	return out, nil
}

func decodeWriters(_ [32]byte, rows map[string]json.RawMessage) (map[[32]byte]WritersLedger, error) {
	out := map[[32]byte]WritersLedger{}
	for key, raw := range rows {
		id, err := parseHex32(key)
		if err != nil {
			return nil, fmt.Errorf("%w: writers key: %v", ErrSnapshotFormat, err)
		}
		ledger, err := DecodeWritersLedger(raw, id)
		if err != nil {
			return nil, fmt.Errorf("%w: writers ledger: %v", ErrSnapshotFormat, err)
		}
		out[id] = ledger
	}
	return out, nil
}

func decodePrivateEpochs(rows map[string]uint64) (map[[32]byte]uint64, error) {
	out := map[[32]byte]uint64{}
	for key, epoch := range rows {
		id, err := parseHex32(key)
		if err != nil {
			return nil, fmt.Errorf("%w: private epoch key: %v", ErrSnapshotFormat, err)
		}
		out[id] = epoch
	}
	return out, nil
}
