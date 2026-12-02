package community

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/nosuta/nostr"
)

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

func base64StdDecode(s string) ([]byte, error) {
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.RawStdEncoding.DecodeString(s)
}

// Fold errors.
var (
	ErrUnverified   = errors.New("community: edition rumor signature or id invalid")
	ErrChainBroken  = errors.New("community: edition chain is broken")
	ErrUnauthorized = errors.New("community: edition actor is not authorized")
	ErrUnranked     = errors.New("community: actor rank unresolved")
)

// Roster resolves ranks and permissions over the folded Role/Grant state.
// Before a Community activates Roles v2 it uses the legacy vsk 1 position
// order; once @everyone stands in a vsk 13 fold, the v2 view (rank keys,
// downward support, Tenures) becomes the authority. Both views share the
// vsk 3 Grant storage.
type Roster struct {
	roles       map[[32]byte]Role
	grants      map[[32]byte]Grant // keyed by grant locator
	owner       nostr.PubKey
	communityID [32]byte
	v2          *rolesV2
}

// NewRoster builds an owner-rooted roster view. The community_id binds
// Grant coordinates (CORD-02 A.6).
func NewRoster(communityID [32]byte, owner nostr.PubKey) *Roster {
	return &Roster{
		roles:       map[[32]byte]Role{},
		grants:      map[[32]byte]Grant{},
		owner:       owner,
		communityID: communityID,
		v2:          newRolesV2(communityID, owner),
	}
}

// RolesV2Active reports whether an @everyone edition has switched this
// Community to rank-key authority (CORD-04 §2).
func (r *Roster) RolesV2Active() bool {
	return r.v2 != nil && r.v2.active
}

// V2Standing returns a member's rank key and Role bits before a reduction,
// for the Tenure the reduction must write (CORD-04 §9).
func (r *Roster) V2Standing(member nostr.PubKey) (string, uint64, bool) {
	if r.v2 == nil || !r.v2.active {
		return "", 0, false
	}
	return r.v2.Standing(member)
}

// V2SealedHeads returns the Control heads a reduction must seal (CORD-04 §9).
func (r *Roster) V2SealedHeads(member nostr.PubKey) [][32]byte {
	if r.v2 == nil || !r.v2.active {
		return nil
	}
	return r.v2.SealedHeads(member)
}

// Apply folds one verified edition (Role or Grant) into the roster.
func (r *Roster) Apply(e Edition) error {
	switch e.VSK {
	case VSKRole:
		return r.applyRole(e)
	case VSKGrant:
		return r.applyGrant(e)
	case VSKRoleV2, VSKTenure:
		// The v2 projection (including @everyone activation) is fed by Fold,
		// which knows the edition hash Tenures cite.
		return nil
	default:
		return errors.New("community: roster folds only Role and Grant editions")
	}
}

func (r *Roster) applyRole(e Edition) error {
	role, err := decodeRole(e.Content)
	if err != nil {
		return err
	}
	if role.RoleID != e.EID {
		return errors.New("community: role_id does not match edition eid")
	}
	// No role may claim position 0: the owner alone is position 0.
	if role.Position == 0 {
		return errors.New("community: role claims owner position 0")
	}
	// A Community carries at most 100 Roles: every client folds the 100
	// lowest role_ids and ignores the rest, deterministically (CORD-04 §2).
	if _, exists := r.roles[e.EID]; !exists && len(r.roles) >= MaxRoles {
		var maxID [32]byte
		for id := range r.roles {
			if idLess(maxID, id) {
				maxID = id
			}
		}
		if !idLess(e.EID, maxID) {
			return nil // outside the 100 lowest: ignored
		}
		delete(r.roles, maxID)
	}
	r.roles[e.EID] = role
	return nil
}

func (r *Roster) applyGrant(e Edition) error {
	grant, err := decodeGrant(e.Content)
	if err != nil {
		return err
	}
	if grantLocator(r.communityID, grant.Member) != e.EID {
		return errors.New("community: grant eid does not match its member")
	}
	r.grants[e.EID] = grant
	return nil
}

// decodeRole parses the vsk 1 content JSON.
func decodeRole(content []byte) (Role, error) {
	var raw struct {
		RoleID      string `json:"role_id"`
		Name        string `json:"name"`
		Position    any    `json:"position"`
		Permissions any    `json:"permissions"`
		Scope       *struct {
			Kind      string `json:"kind"`
			ChannelID string `json:"channel_id"`
		} `json:"scope"`
		Color *uint32 `json:"color"`
	}
	if err := jsonUnmarshal(content, &raw); err != nil {
		return Role{}, err
	}
	role := Role{Name: raw.Name, Color: 0}
	if raw.Color != nil {
		role.Color = *raw.Color
	}
	id, err := parseHex32(raw.RoleID)
	if err != nil {
		return Role{}, err
	}
	role.RoleID = id
	if len(raw.Name) > 64 {
		return Role{}, errors.New("community: role name exceeds 64 bytes")
	}
	switch n := raw.Position.(type) {
	case float64:
		if n < 0 || n != float64(uint32(n)) {
			return Role{}, errors.New("community: invalid position")
		}
		role.Position = uint32(n)
	default:
		return Role{}, errors.New("community: invalid position")
	}
	perms, err := ParsePermissions(raw.Permissions)
	if err != nil {
		return Role{}, err
	}
	role.Permissions = perms
	if raw.Scope == nil {
		return Role{}, errors.New("community: role scope missing")
	}
	switch raw.Scope.Kind {
	case "server":
		role.ScopeServer = true
	case "channel":
		cid, err := parseHex32(raw.Scope.ChannelID)
		if err != nil {
			return Role{}, err
		}
		role.ScopeChan = cid
	default:
		return Role{}, errors.New("community: unknown role scope kind")
	}
	return role, nil
}

// decodeGrant parses the vsk 3 content.
func decodeGrant(content []byte) (Grant, error) {
	var raw struct {
		Member      string   `json:"member"`
		RoleIDs     []string `json:"role_ids"`
		ControlWrap *string  `json:"control_wrap"`
	}
	if err := jsonUnmarshal(content, &raw); err != nil {
		return Grant{}, err
	}
	member, err := parseHex32(raw.Member)
	if err != nil {
		return Grant{}, err
	}
	g := Grant{Member: member}
	if len(raw.RoleIDs) > 64 {
		return Grant{}, errors.New("community: grant carries more than 64 roles")
	}
	for _, s := range raw.RoleIDs {
		id, err := parseHex32(s)
		if err != nil {
			return Grant{}, err
		}
		g.RoleIDs = append(g.RoleIDs, id)
	}
	if raw.ControlWrap != nil {
		w, err := base64StdDecode(*raw.ControlWrap)
		if err != nil {
			return Grant{}, errors.New("community: control_wrap is not base64")
		}
		g.ControlWrap = w
	}
	return g, nil
}

// Rank returns the member's position (lower is higher) and effective
// permission union. On Roles v2 the rank key is mapped to an ordinal among
// the current Roles so callers can keep comparing positions; the owner is
// 0, a roleless member last but still holding @everyone's bits.
func (r *Roster) Rank(member nostr.PubKey) (position uint32, permissions uint64) {
	if r.v2 != nil && r.v2.active {
		rankKey, perms, isOwner, _ := r.v2.rank(member)
		if isOwner {
			return 0, ^uint64(0)
		}
		return r.v2.position(rankKey), perms
	}
	if member == r.owner {
		return 0, ^uint64(0)
	}
	position = ^uint32(0)
	g, ok := r.grants[grantLocator(r.communityID, member)]
	if !ok {
		return position, 0
	}
	for _, id := range g.RoleIDs {
		role, ok := r.roles[id]
		if !ok {
			continue
		}
		permissions |= role.Permissions
		if role.Position < position {
			position = role.Position
		}
	}
	if len(g.RoleIDs) == 0 {
		return ^uint32(0), 0
	}
	return position, permissions
}

// CanAct reports whether actor holds the required bit and strictly
// outranks target (equal cannot act on equal; CORD-04 §3).
func (r *Roster) CanAct(actor, target nostr.PubKey, required uint64) bool {
	if r.v2 != nil && r.v2.active {
		if actor == r.owner {
			return true
		}
		_, perms, _, present := r.v2.rank(actor)
		return present && perms&required == required && r.v2.outranks(actor, target)
	}
	actorPos, actorPerms := r.Rank(actor)
	if actorPos == ^uint32(0) {
		return false
	}
	if actorPerms&required != required {
		return false
	}
	targetPos, _ := r.Rank(target)
	return actorPos < targetPos
}

// foldEntry is one accepted edition with its computed hash.
type foldEntry struct {
	edition Edition
	hash    [32]byte
	actor   nostr.PubKey
}

// Fold holds per-entity accepted editions and resolves heads.
type Fold struct {
	entities map[[32]byte][]foldEntry // eid -> accepted chain (sorted by version)
	// guestbook, when bound, receives every accepted Grant chain so kick
	// citations resolve from the same state every member folds.
	guestbook *GuestbookFold
	// v2 is the shared Roles v2 view; it sees the real edition hash, which
	// the Tenure sealed standings and vac hash pins name.
	v2 *rolesV2
}

// NewFold creates an empty fold state.
func NewFold() *Fold {
	return &Fold{entities: map[[32]byte][]foldEntry{}}
}

// BindRolesV2 shares a v2 view with the Fold; NewState wires the same
// instance into both the Roster and the Fold.
func (f *Fold) BindRolesV2(v *rolesV2) { f.v2 = v }

// BindGuestbook connects the Control Plane fold to a GuestbookFold: every
// accepted Grant edition is mirrored there for kick citation resolution
// (block-until-synced, CORD-04 §5).
func (f *Fold) BindGuestbook(g *GuestbookFold) {
	f.guestbook = g
}

// VerifyEdition checks a rumor into an Edition: kind, tags, and id
// integrity. The signature lives on the plaintext seal, not the rumor, so
// only the id is checked here (CORD-04 §1). A marked edition's identity is
// the marked hash, which covers its signer; an unmarked one's is plain.
func VerifyEdition(rumor nostr.Event) (Edition, [32]byte, error) {
	if !rumor.CheckID() {
		return Edition{}, [32]byte{}, ErrUnverified
	}
	e, err := parseEdition(rumor)
	if err != nil {
		return Edition{}, [32]byte{}, err
	}
	if e.Marked {
		return e, MarkedEditionHash(e.EID, e.Version, e.Prev, e.Content, e.Rumor.PubKey), nil
	}
	return e, EditionHash(e.EID, e.Version, e.Prev, e.Content), nil
}

// Accept folds one candidate edition into an entity's chain. The rumor must
// already be verified (VerifyEdition). Rules (CORD-04 §1):
//   - version must climb; a lower or equal version is refused (no downgrade)
//   - first edition has no prev; later editions must cite the current head
//   - authority: actor's rank must permit the action (vac-aware)
func (f *Fold) Accept(e Edition, hash [32]byte, roster *Roster) error {
	return f.accept(e, hash, roster, false)
}

// AcceptCompacted folds a compacted Control head (CORD-06 §3). A Refounding
// trims an entity's history to its latest edition, so the head's vac citation
// names a grant version the compaction removed and cannot be hash-pinned.
// Authority is checked against the actor's current roster rank instead; the
// signature and the required permission bit are still enforced.
func (f *Fold) AcceptCompacted(e Edition, hash [32]byte, roster *Roster) error {
	return f.accept(e, hash, roster, true)
}

func (f *Fold) accept(e Edition, hash [32]byte, roster *Roster, compacted bool) error {
	chain := f.entities[e.EID]
	if e.Version == 0 {
		return ErrVersion
	}
	forkAware := f.v2 != nil && f.v2.active
	if len(chain) == 0 {
		// A genesis edition (version 1) carries no predecessor. A first-seen
		// version above 1 with no prior chain is a compacted head: a Refounding
		// trims the Control Plane's prior history into the latest state, so a
		// fresh joiner never receives versions 1..N-1 (CORD-06 §3). Seed the
		// fold from that head; the signature and actor authority are still
		// checked below, so an unauthorized or forged head is still refused.
		if e.Version == 1 && e.Prev != nil {
			return ErrChainBroken
		}
	} else if forkAware {
		// On Roles v2 the chain is a DAG: same-version rivals are kept and
		// settled by authority + rumor id (§1), and an edition extending one
		// branch only needs to cite a hash we hold for this entity. The
		// derived views follow whichever branch the head algorithm picks.
		maxVersion, held := uint64(0), map[[32]byte]bool{}
		for _, entry := range chain {
			if entry.edition.Version > maxVersion {
				maxVersion = entry.edition.Version
			}
			held[entry.hash] = true
		}
		if e.Version < maxVersion {
			return ErrChainBroken
		}
		if e.Version > maxVersion && e.Prev != nil && !held[*e.Prev] && !compacted {
			return ErrChainBroken
		}
		if e.Version == maxVersion && e.Prev != nil && !held[*e.Prev] {
			return ErrChainBroken // a rival must branch off a held parent
		}
	} else {
		head := chain[len(chain)-1]
		if e.Version <= head.edition.Version {
			return ErrChainBroken
		}
		if e.Prev == nil || *e.Prev != head.hash {
			return ErrChainBroken
		}
	}
	// vsk 13..18 are marked in every Community, Roles v2 or not (CORD-04
	// §1); a marked edition bound to another Community is refused, and an
	// unmarked edition of a newer kind is never a valid head.
	if vsk13plus(e.VSK) {
		if !e.Marked || e.Eb == nil {
			return ErrEditionTag
		}
		binding := EditionBinding(roster.communityID)
		if *e.Eb != binding {
			return ErrEditionTag
		}
	}
	if f.v2 != nil && f.v2.active {
		// CORD-04 §2: the @everyone legacy list is what keeps a replayed
		// unmarked Channel edition from another Community out.
		if e.VSK == VSKChannel && !e.Marked && !f.v2.admitsUnmarkedChannel(e.EID) {
			return ErrChannelDefinition
		}
		if err := f.v2.authorize(e, hash); err != nil {
			return err
		}
	} else if err := f.authorize(e, roster, compacted); err != nil {
		return err
	}
	if e.VSK == VSKInviteRegistry && InviteRegistryLocator(roster.communityID, e.Rumor.PubKey) != e.EID {
		return fmt.Errorf("%w: registry eid is not the author's coordinate", ErrRegistry)
	}
	if e.VSK == VSKChannel {
		if err := checkChannelTransition(chain, e); err != nil {
			return err
		}
	}
	if e.VSK == VSKCategory {
		if err := checkCategoryTransition(chain, e); err != nil {
			return err
		}
	}
	f.entities[e.EID] = append(chain, foldEntry{edition: e, hash: hash, actor: e.Rumor.PubKey})
	if f.v2 != nil {
		if err := f.v2.apply(e, hash); err != nil {
			return err
		}
	}
	if e.VSK == VSKGrant && f.guestbook != nil {
		f.syncGrantChain(e.EID)
	}
	return nil
}

// vsk13plus reports the kinds the November 2026 revision marks in every
// Community, Roles v2 or not (CORD-04 §1).
func vsk13plus(vsk VSK) bool {
	return vsk >= VSKRoleV2 && vsk <= VSKWriters
}

// checkChannelTransition enforces CORD-03 §2's terminal deletion: a deleted
// channel's id is never reused, so no later edition may revive or edit it,
// and a genesis edition may not arrive already deleted.
func checkChannelTransition(chain []foldEntry, e Edition) error {
	deleted := func(content []byte) (bool, error) {
		if sealed, ok := ParseSealedChannel(content); ok {
			return sealed.Deleted, nil
		}
		def, err := DecodeChannelMetadata(content)
		return def.Deleted, err
	}
	if len(chain) == 0 {
		wasDeleted, err := deleted(e.Content)
		if err != nil {
			return err
		}
		if wasDeleted {
			return fmt.Errorf("%w: a channel cannot be created deleted", ErrChannelDefinition)
		}
		return nil
	}
	wasDeleted, err := deleted(chain[len(chain)-1].edition.Content)
	if err != nil {
		return err
	}
	if wasDeleted {
		return ErrChannelDeleted
	}
	return nil
}

// checkCategoryTransition enforces CORD-03 §4's terminal deletion for
// Categories: a tombstoned id is never reused by a later edition or created
// already deleted. The ACLs scoped to a deleted Category intentionally
// survive; only the entity chain is terminal.
func checkCategoryTransition(chain []foldEntry, e Edition) error {
	deleted := func(content []byte) (bool, error) {
		cat, err := DecodeCategory(content)
		return cat.Deleted, err
	}
	if len(chain) == 0 {
		wasDeleted, err := deleted(e.Content)
		if err != nil {
			return err
		}
		if wasDeleted {
			return fmt.Errorf("%w: a category cannot be created deleted", ErrCategoryDefinition)
		}
		return nil
	}
	wasDeleted, err := deleted(chain[len(chain)-1].edition.Content)
	if err != nil {
		return err
	}
	if wasDeleted {
		return ErrCategoryDeleted
	}
	return nil
}

// syncGrantChain mirrors an entity's accepted chain into the bound
// guestbook when it is a Grant chain.
func (f *Fold) syncGrantChain(grantEID [32]byte) {
	chain := f.entities[grantEID]
	entries := make([]struct {
		edition Edition
		hash    [32]byte
	}, len(chain))
	for i, c := range chain {
		entries[i] = struct {
			edition Edition
			hash    [32]byte
		}{c.edition, c.hash}
	}
	f.guestbook.SyncGrantChain(grantEID, entries)
}

// authorize checks the edition actor against the roster. Owners need no
// vac; everyone else must cite a synced Grant and hold the required bit.
func (f *Fold) authorize(e Edition, roster *Roster, compacted bool) error {
	if e.Rumor.PubKey == roster.owner {
		return nil
	}
	if compacted {
		// A compacted head's citation names a grant version the Refounding
		// trimmed away, so it cannot be hash-pinned. Trust the current roster:
		// the actor must hold the required bit right now (the signature and the
		// roster are still enforced, just not the removed citation).
		pos, perms := roster.Rank(e.Rumor.PubKey)
		if pos == ^uint32(0) || perms == 0 || !f.requiredBitCovered(e, perms) {
			return ErrUnauthorized
		}
		return nil
	}
	if e.Vac == nil {
		return ErrUnauthorized
	}
	grantEID := e.Vac.GrantEID
	chain, ok := f.entities[grantEID]
	if !ok {
		return ErrUnranked
	}
	// block-until-synced: the cited grant version must be present.
	var cited *foldEntry
	for i := range chain {
		if chain[i].edition.Version == e.Vac.Version {
			cited = &chain[i]
			break
		}
	}
	if cited == nil {
		return ErrUnranked
	}
	// hash pin: a citation that doesn't match the held edition never resolves.
	if cited.hash != e.Vac.Hash {
		return ErrUnranked
	}
	grant := cited.edition
	// The citation must name the actor's own grant and the actor must
	// currently hold the roles it cites (resolve against current roster).
	g, ok := roster.grants[grant.EID]
	if !ok || g.Member != e.Rumor.PubKey {
		return ErrUnauthorized
	}
	pos, perms := roster.Rank(e.Rumor.PubKey)
	if pos == ^uint32(0) || perms == 0 {
		return ErrUnauthorized
	}
	if !f.requiredBitCovered(e, perms) {
		return ErrUnauthorized
	}
	if err := outranked(e, roster, pos); err != nil {
		return err
	}
	return nil
}

// outranked enforces CORD-04 §3's hierarchy on Roster-mutating editions: no
// edition may claim a position at or above its signer, and a Grant must
// outrank every Role it hands out and its target.
func outranked(e Edition, roster *Roster, actorPos uint32) error {
	switch e.VSK {
	case VSKRole:
		role, err := decodeRole(e.Content)
		if err != nil {
			return err
		}
		if actorPos >= role.Position {
			return ErrUnauthorized
		}
	case VSKGrant:
		grant, err := decodeGrant(e.Content)
		if err != nil {
			return err
		}
		for _, id := range grant.RoleIDs {
			role, ok := roster.roles[id]
			if !ok {
				return ErrUnranked
			}
			if actorPos >= role.Position {
				return ErrUnauthorized
			}
		}
		if targetPos, _ := roster.Rank(grant.Member); actorPos >= targetPos {
			return ErrUnauthorized
		}
	}
	return nil
}

// requiredBitCovered maps each entity type to the permission gating its
// edition (CORD-04 §3 staff bits and action bits).
func (f *Fold) requiredBitCovered(e Edition, perms uint64) bool {
	var required uint64
	switch e.VSK {
	case VSKRole, VSKGrant:
		required = PermManageRoles
	case VSKChannel:
		required = PermManageChannels
	case VSKMetadata:
		required = PermManageMetadata
	case VSKBanlist:
		required = PermBan
	case VSKInviteRegistry:
		required = PermCreateInvite
	case VSKPinList:
		required = PermPinMessages
	default:
		return false
	}
	return perms&required == required
}

// Head returns the standing head of an entity. On Roles v2 the chain is a
// DAG: the head is the branch settled by authority and rumor id (CORD-04
// §1), not simply the last edition a relay served. Legacy communities keep
// the linear-chain head.
func (f *Fold) Head(eid [32]byte) (Edition, [32]byte, bool) {
	if f.v2 != nil && f.v2.active {
		if entry, ok := f.v2.head(eid); ok {
			return entry.edition, entry.hash, true
		}
		// Settled absent (§1): do not fall back to a linear chain whose
		// last entry may be exactly the now-void edition.
		return Edition{}, [32]byte{}, false
	}
	chain := f.entities[eid]
	if len(chain) == 0 {
		return Edition{}, [32]byte{}, false
	}
	last := chain[len(chain)-1]
	return last.edition, last.hash, true
}

// AuditEntry is one accepted edition as recorded in the audit log: the
// Control Plane chain itself, where every action names its real-signature
// actor (CORD-04 §1).
type AuditEntry struct {
	Entity    [32]byte
	VSK       VSK
	Version   uint64
	Actor     nostr.PubKey
	Hash      [32]byte
	CreatedAt nostr.Timestamp
}

// History returns one entity's accepted chain in version order.
func (f *Fold) History(eid [32]byte) []AuditEntry {
	chain := f.entities[eid]
	out := make([]AuditEntry, 0, len(chain))
	for _, c := range chain {
		out = append(out, AuditEntry{
			Entity:    eid,
			VSK:       c.edition.VSK,
			Version:   c.edition.Version,
			Actor:     c.edition.Rumor.PubKey,
			Hash:      c.hash,
			CreatedAt: c.edition.Rumor.CreatedAt,
		})
	}
	return out
}

// AuditLog returns every accepted edition across entities, ordered by
// creation time then hash for determinism: the whole action history a member
// can display or export.
func (f *Fold) AuditLog() []AuditEntry {
	var out []AuditEntry
	for eid := range f.entities {
		out = append(out, f.History(eid)...)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt < out[j].CreatedAt
		}
		return idLess(out[i].Hash, out[j].Hash)
	})
	return out
}

// Roles returns folded roles ordered by position then role_id (display
// order; CORD-04 §3).
func (r *Roster) Roles() []Role {
	if r.v2 != nil && r.v2.active {
		return r.v2.rolesView(nil)
	}
	out := make([]Role, 0, len(r.roles))
	for _, role := range r.roles {
		out = append(out, role)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Position != out[j].Position {
			return out[i].Position < out[j].Position
		}
		return bytes.Compare(out[i].RoleID[:], out[j].RoleID[:]) < 0
	})
	return out
}

// GrantedMembers lists the pubkeys that currently hold at least one live Role
// in the folded roster. A member can hold a Grant without ever appearing in the
// Guestbook (their Join never reached us, or an observation was too old to
// resurrect them); chat still resolves their roles by pubkey, so the member
// panel must include them too or it shows fewer members than the chat does.
func (r *Roster) GrantedMembers() []nostr.PubKey {
	seat := make(map[nostr.PubKey]bool)
	add := func(g Grant, deleted func([32]byte) bool) {
		if g.Member == (nostr.PubKey{}) {
			return
		}
		for _, id := range g.RoleIDs {
			if !deleted(id) {
				seat[g.Member] = true
				break
			}
		}
	}
	addAll := func(grants map[[32]byte]Grant, deleted func([32]byte) bool) {
		for _, g := range grants {
			add(g, deleted)
		}
	}
	addAll(r.grants, func(id [32]byte) bool {
		role, ok := r.roles[id]
		return !ok || role.Deleted
	})
	if r.v2 != nil {
		addAll(r.v2.grants, func(id [32]byte) bool {
			_, live := r.v2.roles[id]
			return !live || r.v2.deletedRoles[id]
		})
	}
	out := make([]nostr.PubKey, 0, len(seat))
	for pk := range seat {
		out = append(out, pk)
	}
	sort.Slice(out, func(i, j int) bool {
		return bytes.Compare(out[i][:], out[j][:]) < 0
	})
	return out
}

// MemberRoles returns the roles a member currently holds, ordered by position
// then role_id. A member with no Grant (or the owner, who holds every role by
// definition) yields nothing: the owner is identified separately.
func (r *Roster) MemberRoles(member nostr.PubKey) []Role {
	if r.v2 != nil && r.v2.active {
		return r.v2.rolesView(&member)
	}
	g, ok := r.grants[grantLocator(r.communityID, member)]
	if !ok {
		return nil
	}
	out := make([]Role, 0, len(g.RoleIDs))
	for _, id := range g.RoleIDs {
		if role, ok := r.roles[id]; ok {
			out = append(out, role)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Position != out[j].Position {
			return out[i].Position < out[j].Position
		}
		return bytes.Compare(out[i].RoleID[:], out[j].RoleID[:]) < 0
	})
	return out
}
