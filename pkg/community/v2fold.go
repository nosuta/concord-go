package community

import (
	"bytes"
	"sort"

	"github.com/nosuta/nostr"
)

// rolesV2 holds the derivation of a Community that has switched to Roles v2
// (CORD-04 §2). It is fed every Control edition the Fold accepts, and becomes
// ACTIVE when @everyone stands in a fold of vsk 13 — from then on Roles are
// read from vsk 13 alone and authority is judged by rank keys, downward
// support and sealed Tenures (§3, §9). Before activation the legacy
// position-based Roster remains the authority; a Community can move at any
// epoch with an owner-signed @everyone edition.
//
// Authority is checked against the Roster as it stands, so a just-demoted
// member's editions are dropped by every reader. The fold itself is
// arrival-order independent: forks are kept whole and their heads chosen by
// chain extension, then signer authority, then the lower rumor id (§1).
type rolesV2 struct {
	communityID [32]byte
	owner       nostr.PubKey

	active      bool
	everyone    Everyone
	legacy      map[[32]byte]bool // the @everyone legacy Channel list, lowercased ids
	legacyFixed bool              // the switching edition's list, never replaced later

	roles        map[[32]byte]RoleV2 // live vsk 13 Roles, keyed by role_id
	deletedRoles map[[32]byte]bool   // a Role deletion is terminal over the whole chain
	grants       map[[32]byte]Grant  // vsk 3, keyed by grant locator
	tenures      map[[32]byte]Tenure // vsk 16, keyed by tenure locator
	banned       map[nostr.PubKey]bool

	// editions keeps every edition per entity, including refused ones, so a
	// fork that was extended can be followed and a same-version tie can be
	// decided by authority. Heads are computed, not remembered by arrival.
	editions map[[32]byte][]foldEntry
	// sealed hashes kept by a Tenure, checked when a citation cannot resolve.
	sealed map[[32]byte]bool
}

func newRolesV2(communityID [32]byte, owner nostr.PubKey) *rolesV2 {
	return &rolesV2{
		communityID:  communityID,
		owner:        owner,
		legacy:       map[[32]byte]bool{},
		roles:        map[[32]byte]RoleV2{},
		deletedRoles: map[[32]byte]bool{},
		grants:       map[[32]byte]Grant{},
		tenures:      map[[32]byte]Tenure{},
		editions:     map[[32]byte][]foldEntry{},
		sealed:       map[[32]byte]bool{},
		banned:       map[nostr.PubKey]bool{},
	}
}

// SetBans feeds the folded Banlist to authority resolution. A ban drops the
// target's Control editions from head selection except the ones a Tenure
// seals (§4, §9) — their decisions outlive the member who made them.
func (v *rolesV2) SetBans(list Banlist) {
	v.banned = map[nostr.PubKey]bool{}
	for _, member := range list.Members {
		v.banned[member] = true
	}
}

// stands reports whether an edition can still be a head. A ban voids the
// member's editions, and a Role/Tenure edition loses its standing when the
// author no longer holds MANAGE_ROLES — unless a Tenure seals that exact
// hash (CORD-04 §4, §9). head() steps a void head down to the highest
// predecessor that still stands.
func (v *rolesV2) stands(entry *foldEntry) bool {
	if v.banned[entry.actor] && !v.sealed[entry.hash] {
		return false
	}
	if entry.actor == v.owner || v.sealed[entry.hash] {
		return true
	}
	switch entry.edition.VSK {
	case VSKRoleV2, VSKTenure:
		_, perms, _, present := v.rank(entry.actor)
		return present && perms&PermManageRoles != 0
	default:
		return true
	}
}

// Activate records the @everyone edition that moved the Community to Roles
// v2. Only an owner-signed @everyone switches; a vsk-1 Role confers no
// authority there (§2). Once settled, activation never reverses.
func (v *rolesV2) activate(e Edition) error {
	if e.VSK != VSKRoleV2 || e.EID != EveryoneLocator(v.communityID) || !e.Marked {
		return ErrV2Entity
	}
	every, err := DecodeEveryone(e.Content)
	if err != nil {
		return err
	}
	v.active = true
	v.everyone = every
	v.legacy = map[[32]byte]bool{}
	for _, id := range every.Legacy {
		v.legacy[id] = true
	}
	v.legacyFixed = true
	return nil
}

// admitsUnmarkedChannel enforces CORD-04 §2: after the switch an unmarked
// Channel edition counts only for a Channel the switching @everyone listed
// (a Community switched without a list reads unmarked editions as before).
func (v *rolesV2) admitsUnmarkedChannel(channel [32]byte) bool {
	if !v.active || !v.legacyFixed || len(v.legacy) == 0 {
		return true
	}
	return v.legacy[channel]
}

// apply records an edition in the fork-aware store, then projects only the
// edition that won its entity's head (CORD-04 §1). A same-version rival that
// loses the authority tiebreak still links and can be cited, but must not
// overwrite the derived Roster — otherwise arrival order would decide the
// fold. Editions that fail their entity's parse rules are kept too (they
// link and can be cited, but apply nothing).
func (v *rolesV2) apply(e Edition, hash [32]byte) error {
	v.editions[e.EID] = append(v.editions[e.EID], foldEntry{edition: e, hash: hash, actor: e.Rumor.PubKey})
	if head, ok := v.head(e.EID); ok && head.hash != hash {
		return nil
	}
	return v.project(e)
}

// project applies a winning edition to the derived v2 views.
func (v *rolesV2) project(e Edition) error {
	switch {
	case e.VSK == VSKRoleV2 && e.EID == EveryoneLocator(v.communityID):
		// The first admitted @everyone switches the Community to Roles v2;
		// later editions change the bits, but the legacy Channel list stays
		// the one the switching edition carried (§2).
		v.active = true
		every, err := DecodeEveryone(e.Content)
		if err != nil {
			return err
		}
		v.everyone = every
		// Only the switching edition's list is authoritative; a later
		// edition that drops or changes it changes nothing (§2).
		if !v.legacyFixed {
			v.legacy = map[[32]byte]bool{}
			for _, id := range every.Legacy {
				v.legacy[id] = true
			}
			v.legacyFixed = true
		}
	case e.VSK == VSKRoleV2:
		role, err := DecodeRoleV2(e.Content)
		if err != nil {
			return err
		}
		if role.RoleID != e.EID {
			return ErrV2Entity
		}
		if role.Deleted {
			v.deletedRoles[e.EID] = true
			delete(v.roles, e.EID)
			return nil
		}
		// A deletion is terminal: judged over the whole authorized chain,
		// not the head, so no later edition revives the id (§2).
		if v.deletedRoles[e.EID] {
			return nil
		}
		// At most 100 live Roles: keep the lowest role_ids (§2).
		if _, exists := v.roles[e.EID]; !exists && len(v.roles) >= MaxRoles {
			ids := make([][32]byte, 0, len(v.roles))
			for id := range v.roles {
				ids = append(ids, id)
			}
			sort.Slice(ids, func(i, j int) bool { return bytes.Compare(ids[i][:], ids[j][:]) < 0 })
			max := ids[len(ids)-1]
			if bytes.Compare(e.EID[:], max[:]) >= 0 {
				return nil
			}
			delete(v.roles, max)
		}
		v.roles[e.EID] = role
	case e.VSK == VSKGrant:
		grant, err := decodeGrant(e.Content)
		if err != nil {
			return err
		}
		if grantLocator(v.communityID, grant.Member) != e.EID {
			return ErrV2Entity
		}
		// The @everyone coordinate in role_ids names nothing (§2).
		everyoneLoc := EveryoneLocator(v.communityID)
		out := grant.RoleIDs[:0]
		for _, id := range grant.RoleIDs {
			if id == everyoneLoc {
				continue
			}
			out = append(out, id)
			if len(out) == 64 {
				break
			}
		}
		grant.RoleIDs = out
		v.grants[e.EID] = grant
	case e.VSK == VSKTenure:
		tenure, err := DecodeTenure(e.Content)
		if err != nil {
			return err
		}
		if TenureLocator(v.communityID, nostr.PubKey(tenure.Member), e.Rumor.PubKey) != e.EID {
			return ErrV2Entity
		}
		v.tenures[e.EID] = tenure
		for _, s := range tenure.Sealed {
			for _, h := range s.Heads {
				v.sealed[h] = true
			}
		}
	case e.VSK == VSKBanlist:
		list, err := DecodeBanlist(e.Content)
		if err != nil {
			return err
		}
		v.SetBans(list)
	}
	return nil
}

// rank is the effective standing of a member: the owner outranks everything,
// a roleless member is last, everyone else has the lowest rank key among the
// Roles their Grant names. Permissions are @everyone's bits unioned with
// every held Role's bits (§3). The bits a Role lends to an edition are judged
// separately, by downward support.
func (v *rolesV2) rank(member nostr.PubKey) (rankKey string, permissions uint64, isOwner, present bool) {
	if member == v.owner {
		return "", ^uint64(0), true, true
	}
	perms := v.everyone.Permissions
	g, ok := v.grants[grantLocator(v.communityID, member)]
	if !ok {
		return maxRankKey, perms, false, false
	}
	best := ""
	for _, id := range g.RoleIDs {
		role, ok := v.roles[id]
		if !ok || role.Deleted {
			continue
		}
		perms |= role.Permissions
		if best == "" || role.Rank < best {
			best = role.Rank
		}
	}
	if best == "" {
		return maxRankKey, perms, false, true
	}
	return best, perms, false, true
}

// Standing is the member's authority just before a reduction: the rank key
// of their highest Role and the union of their Roles' bits, with @everyone
// excluded (CORD-04 §9). A member with no standing Role needs no Tenure.
func (v *rolesV2) Standing(member nostr.PubKey) (rank string, roleBits uint64, present bool) {
	g, ok := v.grants[grantLocator(v.communityID, member)]
	if !ok {
		return "", 0, false
	}
	for _, id := range g.RoleIDs {
		role, ok := v.roles[id]
		if !ok || role.Deleted {
			continue
		}
		present = true
		roleBits |= role.Permissions
		if rank == "" || role.Rank < rank {
			rank = role.Rank
		}
	}
	return rank, roleBits, present
}

// SealedHeads is the list of Control heads the member authored that a
// reduction must seal (CORD-04 §9): Roster and Banlist heads first, then the
// rest, at most 512. Only heads the fold actually decided are listed.
func (v *rolesV2) SealedHeads(member nostr.PubKey) [][32]byte {
	type ranked struct {
		hash [32]byte
		kind int
	}
	var all []ranked
	for eid := range v.editions {
		head, ok := v.head(eid)
		if !ok || head.actor != member {
			continue
		}
		priority := 1
		switch head.edition.VSK {
		case VSKGrant, VSKRole, VSKRoleV2, VSKBanlist:
			priority = 0
		}
		all = append(all, ranked{hash: head.hash, kind: priority})
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].kind != all[j].kind {
			return all[i].kind < all[j].kind
		}
		return bytes.Compare(all[i].hash[:], all[j].hash[:]) < 0
	})
	out := make([][32]byte, 0, len(all))
	for _, h := range all {
		out = append(out, h.hash)
		if len(out) == 512 {
			break
		}
	}
	return out
}

// maxRankKey sorts after every valid rank key: a roleless member is
// effectively last (§3).
const maxRankKey = "~~~~"

// position maps a rank key to an ordinal among the current Roles, for the
// legacy `(position, permissions)` API the client and GUI already use. The
// owner is 0, a roleless member last; comparison is all callers need.
func (v *rolesV2) position(rankKey string) uint32 {
	if rankKey == maxRankKey {
		return ^uint32(0)
	}
	keys := make([]string, 0, len(v.roles))
	for _, role := range v.roles {
		keys = append(keys, role.Rank)
	}
	sort.Strings(keys)
	for i, key := range keys {
		if key == rankKey {
			return uint32(i + 1)
		}
	}
	return ^uint32(0)
}

// outranks implements the spec's strict hierarchy: equal cannot act on
// equal, the owner outranks every Role, and a roleless member outranks nobody.
func (v *rolesV2) outranks(actor, target nostr.PubKey) bool {
	aRank, _, aOwner, _ := v.rank(actor)
	bRank, _, bOwner, _ := v.rank(target)
	if aOwner {
		return !bOwner
	}
	if bOwner {
		return false
	}
	return aRank < bRank
}

// support is downward support (CORD-04 §3): only the bits the signer holds
// through Roles ranked STRICTLY above `rank` count, and the actor must be
// strictly above it too. @everyone's bits never lend support, and the owner
// is exempt from both rules.
func (v *rolesV2) support(actor nostr.PubKey, rank string, required uint64) bool {
	if actor == v.owner {
		return true
	}
	aRank, _, _, present := v.rank(actor)
	if !present || aRank >= rank {
		return false
	}
	bits := uint64(0)
	g, ok := v.grants[grantLocator(v.communityID, actor)]
	if !ok {
		return false
	}
	for _, id := range g.RoleIDs {
		role, ok := v.roles[id]
		if ok && !role.Deleted && (rank == "" || role.Rank < rank) {
			// rank "" is @everyone: beneath every Role, so any held
			// Role's bits lend support there (CORD-04 §8).
			bits |= role.Permissions
		}
	}
	return bits&required == required
}

// requiredV2Bit maps a vsk to the minimum permission its edition takes
// (CORD-02 Appendix B's "Its bit" column). Unknown vsk numbers are refused.
func requiredV2Bit(vsk VSK) (uint64, bool) {
	switch vsk {
	case VSKMetadata:
		return PermManageMetadata, true
	case VSKRoleV2:
		return PermManageRoles, true
	case VSKChannel, VSKCategory:
		return PermManageChannels, true
	case VSKGrant, VSKACL, VSKSync, VSKTenure:
		return PermManageRoles, true
	case VSKBanlist:
		return PermBan, true
	case VSKInviteRegistry:
		return PermCreateInvite, true
	case VSKPinList:
		return PermPinMessages, true
	case VSKWriters:
		return PermManageChannels, true
	default:
		return 0, false
	}
}

// authorizeV2 judges one edition against the folded Roster, the Tenures and
// the cited Grant. It is used by the Fold only after activation. The owner
// never cites. A non-owner needs a citation (or a sealed standing covering
// this exact edition hash), a current rank, the required bit and a strict
// outrank of every target the entity touches.
func (v *rolesV2) authorize(e Edition, hash [32]byte) error {
	if e.Rumor.PubKey == v.owner {
		return nil
	}
	required, ok := requiredV2Bit(e.VSK)
	if !ok {
		return ErrUnauthorized
	}
	// A sealed Tenure lists exact edition hashes, so its author's decision
	// stands even when the cited Grant has since been stripped (§9).
	_, _, _, present := v.rank(e.Rumor.PubKey)
	sealedRank, sealedPerms, sealed := v.sealedFor(e.Rumor.PubKey, hash)
	if !sealed && !present {
		return ErrUnranked
	}
	// CORD-04 §5: Community metadata, Channel, Category, Pin List, Writers
	// ledger and Banlist editions MUST cite, as does a Grant that hands out
	// no standing Role (a strip). Other Role, @everyone, Grant and Tenure
	// editions MAY omit vac and are judged on rank alone.
	needCitation := !sealed && requiresCitation(e)
	if needCitation {
		if e.Vac == nil {
			return ErrUnauthorized
		}
		if err := v.checkCitation(e.Vac, e.Rumor.PubKey, hash); err != nil {
			return err
		}
	}
	// Downward support: the actor must hold the required bit through Roles
	// above everything the edition touches. The touched rank is the rank the
	// entity deals with — a Role's claimed and replaced ranks, a Grant's
	// handed-out Roles and member, or the target of an ACL/Tenure.
	touched, err := v.touchedRank(e)
	if err != nil {
		return err
	}
	rank, perms, _, _ := v.rank(e.Rumor.PubKey)
	if sealed {
		if sealedRank < rank {
			rank = sealedRank
		}
		perms |= sealedPerms
	}
	if rank == maxRankKey || perms&required != required {
		return ErrUnauthorized
	}
	if sealed {
		return nil
	}
	// CORD-04 §3: metadata, Channels, Categories, Pin Lists and Writers
	// ledgers are judged on the bit alone (with @everyone's bits counting),
	// not by downward support. Roles, Grants, ACLs and Tenures use support
	// and a strict outrank of everything they touch.
	if bitAlone(e.VSK) {
		return nil
	}
	if e.VSK == VSKBanlist {
		list, err := DecodeBanlist(e.Content)
		if err != nil {
			return err
		}
		for _, member := range list.Members {
			if !v.outranks(e.Rumor.PubKey, member) {
				return ErrUnauthorized
			}
		}
		return nil
	}
	if !v.support(e.Rumor.PubKey, touched, required) {
		return ErrUnauthorized
	}
	if err := v.outrankedBy(e, rank); err != nil {
		return err
	}
	return nil
}

// bitAlone lists the Control entities gated by a permission bit alone, with
// no rank to support or outrank (CORD-04 §3). A Banlist is not one: its
// signer must strictly outrank every member they add (§4).
func bitAlone(vsk VSK) bool {
	switch vsk {
	case VSKMetadata, VSKChannel, VSKCategory, VSKPinList, VSKWriters, VSKInviteRegistry:
		return true
	default:
		return false
	}
}

// requiresCitation reports the entity kinds whose editions must name the
// Grant they act under (CORD-04 §5). A Grant that names no standing Role is
// a strip and must cite too.
func requiresCitation(e Edition) bool {
	switch e.VSK {
	case VSKMetadata, VSKChannel, VSKCategory, VSKPinList, VSKWriters, VSKBanlist:
		return true
	case VSKGrant:
		grant, err := decodeGrant(e.Content)
		if err != nil || len(grant.RoleIDs) == 0 {
			return true
		}
		return false
	default:
		return false
	}
}

func (v *rolesV2) sealedFor(member nostr.PubKey, hash [32]byte) (string, uint64, bool) {
	rank, perms, found := maxRankKey, uint64(0), false
	for _, t := range v.tenures {
		if t.Member != [32]byte(member) {
			continue
		}
		for _, s := range t.Sealed {
			for _, h := range s.Heads {
				if h != hash {
					continue
				}
				found = true
				if s.Rank < rank {
					rank, perms = s.Rank, s.Permissions
				} else if s.Rank == rank {
					perms |= s.Permissions
				}
			}
		}
	}
	return rank, perms, found
}

// checkCitation enforces CORD-04 §5: the citation names the actor's own
// Grant, the cited version must be synced, and a held exact version's hash
// must match. A hash mismatch parks like an unsynced citation.
func (v *rolesV2) checkCitation(vac *Vac, actor nostr.PubKey, _ [32]byte) error {
	if vac == nil || vac.GrantEID != grantLocator(v.communityID, actor) {
		return ErrUnauthorized
	}
	chain := v.editions[vac.GrantEID]
	found := false
	for _, entry := range chain {
		if entry.edition.Version != vac.Version {
			continue
		}
		found = true
		if entry.hash != vac.Hash {
			return ErrUnranked
		}
		break
	}
	if !found {
		return ErrUnranked
	}
	g, ok := v.grants[vac.GrantEID]
	if !ok || g.Member != actor {
		return ErrUnauthorized
	}
	return nil
}

// touchedRank returns the rank an edition acts on: the strictest rank it
// claims or replaces (Role), hands out (Grant), or aims at (ACL/Tenure).
// @everyone sits beneath every Role, so touching it is touching rank "".
func (v *rolesV2) touchedRank(e Edition) (string, error) {
	switch e.VSK {
	case VSKRoleV2:
		if e.EID == EveryoneLocator(v.communityID) {
			return "", nil
		}
		role, err := DecodeRoleV2(e.Content)
		if err != nil {
			return maxRankKey, err
		}
		if role.Rank == "" {
			return maxRankKey, ErrV2Entity
		}
		// Both the rank it claims and the rank it replaces (§3).
		if prior, ok := v.roles[e.EID]; ok && prior.Rank > role.Rank {
			return prior.Rank, nil
		}
		return role.Rank, nil
	case VSKGrant:
		grant, err := decodeGrant(e.Content)
		if err != nil {
			return maxRankKey, err
		}
		worst := ""
		for _, id := range grant.RoleIDs {
			if role, ok := v.roles[id]; ok && role.Rank > worst {
				worst = role.Rank
			}
		}
		// The member as the previous Grant left them.
		memberRank, _, _, _ := v.rank(grant.Member)
		if memberRank > worst {
			worst = memberRank
		}
		return worst, nil
	case VSKACL:
		acl, err := DecodeACL(e.Content)
		if err != nil {
			return maxRankKey, err
		}
		switch acl.Kind {
		case ACLRole:
			if role, ok := v.roles[acl.TargetID]; ok {
				return role.Rank, nil
			}
		case ACLMember:
			rank, _, _, _ := v.rank(nostr.PubKey(acl.TargetID))
			return rank, nil
		}
		return "", nil // @everyone is beneath every Role
	default:
		return "", nil
	}
}

// outrankedBy applies §3's strict outrank rule to the entities that name a
// target: a Grant must outrank every Role it hands out and its member, an
// ACL its target, and a Role the rank it claims/replaces.
func (v *rolesV2) outrankedBy(e Edition, actorRank string) error {
	touched, err := v.touchedRank(e)
	if err != nil {
		return err
	}
	if touched == "" {
		return nil // @everyone sits beneath every Role
	}
	if actorRank >= touched {
		return ErrUnauthorized
	}
	return nil
}

// head picks the standing head of an entity among all editions held for it.
// Higher version wins; forks at the top version are settled by whether a
// branch was extended, then by signer authority (owner, lowest Role rank,
// roleless), then by the lower rumor id (CORD-04 §1). The result is
// independent of arrival order.
func (v *rolesV2) head(eid [32]byte) (*foldEntry, bool) {
	chain := v.editions[eid]
	if len(chain) == 0 {
		return nil, false
	}
	max := uint64(0)
	for _, entry := range chain {
		if v.stands(&entry) && entry.edition.Version > max {
			max = entry.edition.Version
		}
	}
	if max == 0 {
		return nil, false // every edition is void: settled absent (§4)
	}
	var top []*foldEntry
	for i := range chain {
		if chain[i].edition.Version == max && v.stands(&chain[i]) {
			top = append(top, &chain[i])
		}
	}
	if len(top) == 1 {
		return top[0], true
	}
	// A fork somebody extended is settled by its chain, not stranded behind
	// a sibling that won a tiebreak and went nowhere.
	for _, entry := range top {
		for _, other := range chain {
			if v.stands(&other) && other.edition.Prev != nil && *other.edition.Prev == entry.hash && other.edition.Version > max {
				return entry, true
			}
		}
	}
	best := top[0]
	for _, entry := range top[1:] {
		if authorityLess(entry, best, v) {
			best = entry
		}
	}
	return best, true
}

// rebuild replays every folded edition into the v2 view. It is used on
// snapshot restore, where the serialized State carries the editions (and
// their tags) but not the derived v2 indexes; re-verifying each Rumor
// recovers the Marked/Eb fields and the edition hash Tenures name.
func (f *Fold) rebuildRolesV2(v *rolesV2) {
	var all []foldEntry
	for _, chain := range f.entities {
		all = append(all, chain...)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].edition.Version != all[j].edition.Version {
			return all[i].edition.Version < all[j].edition.Version
		}
		return bytes.Compare(all[i].edition.Rumor.ID[:], all[j].edition.Rumor.ID[:]) < 0
	})
	for _, entry := range all {
		e, hash, err := VerifyEdition(entry.edition.Rumor)
		if err != nil {
			continue // an edition the live fold refused never entered it
		}
		_ = v.apply(e, hash)
	}
}

// rolesView projects the v2 Roles into the legacy Role view used by the
// client and GUI. A nil member lists every Role; otherwise only the ones
// their Grant names. Order is rank key, then role_id — display order on
// Roles v2 (CORD-04 §3).
func (v *rolesV2) rolesView(member *nostr.PubKey) []Role {
	ids := map[[32]byte]bool{}
	if member != nil {
		g, ok := v.grants[grantLocator(v.communityID, *member)]
		if !ok {
			return nil
		}
		for _, id := range g.RoleIDs {
			ids[id] = true
		}
	}
	out := make([]Role, 0, len(v.roles))
	for id, role := range v.roles {
		if member != nil && !ids[id] {
			continue
		}
		out = append(out, Role{
			RoleID: id, Name: role.Name, Permissions: role.Permissions,
			// A vsk 13 Role is community-wide by definition: CORD-04 §2 moved
			// per-channel scope to vsk 14 ACL overwrites. Legacy callers (the
			// member-panel grouping among them) skip !ScopeServer roles, so
			// leaving this false collapses every v2 role into "Members".
			ScopeServer: true,
			Color:       role.Color, RankKey: role.Rank, Display: role.Display,
			Mentionable: role.Mentionable, Deleted: role.Deleted,
			Position: v.position(role.Rank),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].RankKey != out[j].RankKey {
			return out[i].RankKey < out[j].RankKey
		}
		return bytes.Compare(out[i].RoleID[:], out[j].RoleID[:]) < 0
	})
	return out
}

// authorityLess orders two rival editions: owner first, then the signer's
// lowest Role rank (lower is higher), then the lower rumor id. It never
// uses the author-settable timestamp (CORD-04 §1).
func authorityLess(a, b *foldEntry, v *rolesV2) bool {
	aRank, _, aOwner, aPresent := v.rank(a.actor)
	bRank, _, bOwner, bPresent := v.rank(b.actor)
	switch {
	case aOwner != bOwner:
		return aOwner
	case aPresent != bPresent:
		return aPresent
	case aRank != bRank:
		return aRank < bRank
	}
	return bytes.Compare(a.edition.Rumor.ID[:], b.edition.Rumor.ID[:]) < 0
}
