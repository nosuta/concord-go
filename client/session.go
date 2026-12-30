package client

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"sort"
	"sync"
	"time"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/ephemeral"
	"github.com/nosuta/concord-go/pkg/giftwrap"
	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/concord-go/pkg/typing"
	"github.com/nosuta/concord-go/pkg/voice"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// yieldEvery is how many events a fold/apply loop processes between yields to
// the runtime. On Web the worker is single-threaded, so a large relay backfill
// must hand control back periodically or queued RPCs time out (GUI-27).
const yieldEvery = 64

// Session is one (account, community) pair: the local account's folded view
// of a community plus the keys and streams needed to read and write its
// planes. A Session is safe for concurrent use; its folded state is only
// mutated through ApplyOpened and read through the accessor methods.
type Session struct {
	client  *Client
	account nostr.PubKey
	access  community.Access
	// priorAccess is the access material in force before the most recent base
	// rotation. Channel rekeys are sealed under the PRIOR community_root
	// (CORD-06 §3) and can land after the base wrap, so a member must keep the
	// old root to adopt them even once the base rotation has been accepted.
	priorAccess *community.Access
	communityID [32]byte
	relays      []string
	state       *community.State

	mu       sync.Mutex
	channels map[[32]byte]community.Channel
	names    map[[32]byte]string
	// keyWarnings records private Channels whose current key may still be held
	// by members who lost VIEW_CHANNEL, so the UI can suggest a rotation. It is
	// session-local: only the session that performed the change records one.
	keyWarnings map[[32]byte]*keyWarning
	// autoBackfill queues the members a local permission change newly
	// entitled, per Channel, so the publishing session can deliver their keys
	// once it holds no lock (CORD-03 §5's backstop).
	autoBackfill map[[32]byte]map[nostr.PubKey]bool
	// order is the community's fractional rail-order key from the account's
	// Community List (CORD-02 §8); empty when none is stored. orderAt is the
	// millisecond timestamp of that edit, for last-writer-wins across devices.
	order    string
	orderAt  int64
	editions map[[32]byte]map[uint64][]nostr.Event
	seen     map[nostr.ID]struct{}
	// heldMessages are messages dated a few seconds into the future (CORD-03
	// §3). They are neither stored nor shown until their time arrives, so a
	// wrong sender clock cannot pin a post at the bottom of a channel.
	heldMessages map[nostr.ID]heldMessage
	// writerSecrets/writerCerts hold adopted writer keys and this account's
	// certificate per (channel, epoch) for restricted channels (CORD-03 §1).
	writerSecrets map[[32]byte]map[uint64][32]byte
	writerCerts   map[[32]byte]map[uint64][]byte
	// writerCertifiers holds the epoch's certifier secret for members who
	// minted the epoch, so backstop deliveries can certify new writers.
	writerCertifiers map[[32]byte]map[uint64]nostr.SecretKey
	// heldPosts are wrapped Chat rumors whose author could not post there
	// under the folded Writers ledger (CORD-03 §1). They stay out of history
	// and the event bus until a later fold makes them stand.
	heldPosts map[nostr.ID]heldPost
	// shownPosts are messages already emitted to the frontend; a later fold
	// can take them back (CORD-03 §1).
	shownPosts map[nostr.ID]shownPost
	// quietHeld suppresses notification when a held post finally lands.
	quietHeld bool
	// heldWrapAuthor is the stream address of the wrap currently being
	// applied, used when a future-dated message is buffered for later
	// re-judgment (CORD-03 §1 writer address check).
	heldWrapAuthor nostr.PubKey
	// folded records the wrap ids already opened and folded into state, so
	// re-folding persisted history (Load, Sync) skips re-decrypting and
	// re-verifying every event on each call.
	folded map[nostr.ID]struct{}
	// loaded records that Load has folded the persisted control/guestbook state
	// once. The rail reloads often and calls Load per session, so without this
	// each pass re-queries every folded scope's whole store (perf). It is
	// cleared when the epoch changes (adoptAccess).
	loaded bool
	// loadMu serializes Load. RPCs dispatch concurrently and several paths
	// (rail refresh, channel ops) call Load at once; without it concurrent
	// Loads both pass the loaded check and fold the same scopes twice,
	// stacking their transient allocations on the single Web worker. The
	// second caller waits, then sees loaded and returns. Load never calls
	// back into itself (its callees do not Load), so a plain mutex is safe.
	loadMu sync.Mutex
	// foldSnapshotMu serializes persistFoldSnapshot's check-marshal-put so
	// concurrent syncs cannot both marshal the whole state at once. It is
	// only ever acquired alone or under loadMu (Load's persist), never the
	// other way round.
	foldSnapshotMu sync.Mutex
	// foldSnapshotSaved/foldDigest memoize the last persisted fold snapshot. A
	// sync pass that stored nothing would otherwise re-marshal the whole
	// community state (members, roles, editions) on every pass.
	foldSnapshotSaved  bool
	foldSnapshotDigest string
	// chatScopes caches each channel's derived Chat Plane scope. Key derivation
	// is an ECDH per channel, so recomputing it for every Load/Sync/Run is the
	// dominant cost of a channel list with many channels. Entries are dropped
	// when a channel is (re)registered.
	chatScopes map[[32]byte]planeScope
	// chatPast keeps each channel's superseded Chat Plane scopes (newest first)
	// so a CORD-06 rekey/refound that moved the channel to a new epoch or key
	// does not hide the history stored under the old address. The live plane
	// only ever uses the current scope; these are read-only history.
	chatPast map[[32]byte][]planeScope
	// presence folds CORD-07 voice presence per Channel; presenceEpoch records
	// the epoch each tracker was built at so a rotation (Refounding or a
	// visibility flip) drops the previous room's participants immediately.
	presence      map[[32]byte]*voice.Tracker
	presenceEpoch map[[32]byte]uint64
	running       bool
	closed        bool
	// dissolved is set once an owner-signed tombstone is seen (CORD-02 §9).
	dissolved bool
	// groupedMembers caches the memberlist in the member panel's section order
	// plus each member's section and the section counts. It is cleared whenever
	// the folded member/role state changes, so a paged member list sorts once
	// instead of on every page (perf at 100k members).
	groupedMembers []nostr.PubKey
	groupedGroup   map[nostr.PubKey]string
	groupedCounts  []MemberGroup
	// latest caches each channel's newest chat message (latestMessage) so unread
	// checks and channel lists do not re-query and re-decrypt the store on every
	// reload; the rail recomputes unread on many events (perf).
	latest map[[32]byte]latestMessage
	// latestPersist is the on-disk copy of latest (blob per account+community),
	// loaded at most once, so a warm session skips the store scan and decrypt
	// entirely when the channel's newest stored wrap has not changed.
	latestPersist       map[[32]byte]latestWatermark
	latestPersistLoaded bool
	// frontiers is the persisted proof that the relays hold chat wraps older
	// than a cursor (per channel), so a page the store can serve but whose end
	// is the store's trimmed tail answers "more" without a relay probe.
	frontiers       map[[32]byte]historyFrontier
	frontiersLoaded bool
	// threadIndex aggregates each thread root's replies (threadAggregate) so the
	// timeline's grouped rows are a map lookup; threadBuilt records which
	// channels have been primed from the store. Both are updated at ingest.
	threadIndex map[nostr.ID]threadAggregate
	threadBuilt map[[32]byte]bool
	// reactionIndex aggregates each target message's reaction tallies so a
	// timeline's reaction pills are a map lookup; reactionBuilt records which
	// channels have been primed from the store. reactionIDs maps a reaction
	// rumor id back to its target/key so a kind-5 delete can remove it, and
	// deletedReactions remembers retracted reaction ids so a store rebuild does
	// not resurrect one.
	reactionIndex    map[nostr.ID]map[string]*reactionTally
	reactionBuilt    map[[32]byte]bool
	reactionIDs      map[nostr.ID]reactionRef
	deletedReactions map[nostr.ID]struct{}
	// deletedMessages holds NIP-09 message deletes folded this session as
	// target rumor id -> delete authors, so only an author self-delete or an
	// authorized moderator delete can hide a message and a live rebuild
	// keeps the tombstone.
	deletedMessages messageDeletes
	cancel          context.CancelFunc
	// runWake nudges a running Run loop to recompute its plane subscriptions
	// after a Channel is adopted mid-flight (a public channel is learned from
	// the Control Plane only after Run has started, and its Chat Plane carries
	// CORD-07 presence).
	runWake chan struct{}
	// runPlaneEnd nudges Run when one plane's live subscriptions ended on their
	// own (every relay answered CLOSED). It is separate from runWake because the
	// rebuild has to back off: a relay that rejects the filter must not be
	// hammered, whereas a state change should resubscribe at once.
	runPlaneEnd chan struct{}
	// liveSince is the wall clock when the session was created. Chat rumors
	// older than it (minus a slack) are history: folding the store or a relay
	// backlog must not replay them onto the event bus. Read-only after
	// construction, so it needs no lock.
	liveSince wire.Millis
	// epochAt is the current epoch's rotation time (unix ms) when known: set
	// from a CORD-06 base rekey, a Guestbook snapshot, or a local Refound. A
	// timeline uses it to mark where the key rotated. Reset when the access
	// advances.
	epochAt wire.Millis
	// rekeyMu serializes the offline rotation catch-up (CORD-06 §2-3) and
	// guards rekeysCheckedAt. The catch-up costs relay round-trips, so a
	// channel open shortly after a pass skips it; rotations published while
	// the session runs arrive on the live Run subscription.
	rekeyMu         sync.Mutex
	rekeysCheckedAt wire.Millis
	// rekeysAdopted records that a catch-up advanced the epoch since the last
	// fold refill (see takeRekeyAdoption).
	rekeysAdopted bool
}

func newSession(c *Client, account nostr.PubKey, access community.Access, relays []string, channels []community.Channel, names map[[32]byte]string) (*Session, error) {
	state, err := community.NewState(access, c.Now())
	if err != nil {
		return nil, err
	}
	s := &Session{
		client:           c,
		account:          account,
		access:           access,
		communityID:      access.Identity.ID,
		relays:           append([]string(nil), relays...),
		state:            state,
		channels:         map[[32]byte]community.Channel{},
		names:            map[[32]byte]string{},
		keyWarnings:      map[[32]byte]*keyWarning{},
		autoBackfill:     map[[32]byte]map[nostr.PubKey]bool{},
		editions:         map[[32]byte]map[uint64][]nostr.Event{},
		seen:             map[nostr.ID]struct{}{},
		folded:           map[nostr.ID]struct{}{},
		chatScopes:       map[[32]byte]planeScope{},
		chatPast:         map[[32]byte][]planeScope{},
		presence:         map[[32]byte]*voice.Tracker{},
		presenceEpoch:    map[[32]byte]uint64{},
		latest:           map[[32]byte]latestMessage{},
		threadIndex:      map[nostr.ID]threadAggregate{},
		threadBuilt:      map[[32]byte]bool{},
		reactionIndex:    map[nostr.ID]map[string]*reactionTally{},
		reactionBuilt:    map[[32]byte]bool{},
		reactionIDs:      map[nostr.ID]reactionRef{},
		deletedMessages:  messageDeletes{},
		runWake:          make(chan struct{}, 1),
		runPlaneEnd:      make(chan struct{}, 1),
		liveSince:        c.Now(),
		heldMessages:     map[nostr.ID]heldMessage{},
		writerSecrets:    map[[32]byte]map[uint64][32]byte{},
		writerCerts:      map[[32]byte]map[uint64][]byte{},
		writerCertifiers: map[[32]byte]map[uint64]nostr.SecretKey{},
		heldPosts:        map[nostr.ID]heldPost{},
		shownPosts:       map[nostr.ID]shownPost{},
	}
	for id, name := range names {
		s.names[id] = name
	}
	for _, ch := range channels {
		s.channels[ch.ID] = ch
	}
	return s, nil
}

// CommunityID returns the community's id.
func (s *Session) CommunityID() [32]byte { return s.communityID }

// Account returns the local account whose key signs this session's writes.
func (s *Session) Account() nostr.PubKey { return s.account }

// Running reports whether the session's live Run loop is active. A frontend
// timer that probes unread tails can skip a running session: its subscriptions
// already fold new wraps as they arrive.
func (s *Session) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

// ChatKind returns the rumor kind this session's top-level chat messages use
// (Config.ChatKind, defaulting to kind 9). Threaded replies use
// DefaultThreadKind regardless.
func (s *Session) ChatKind() nostr.Kind { return s.client.chatKind() }

// Access returns the session's access material, including any held secrets.
func (s *Session) Access() community.Access { return s.access }

// Relays returns the community's relay set.
func (s *Session) Relays() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.relays...)
}

// Order returns the community's fractional rail-order key from the account's
// Community List (CORD-02 §8), or "" when none is stored.
func (s *Session) Order() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.order
}

// OrderAt returns the millisecond timestamp at which Order was chosen (0 when
// unknown), used to resolve competing edits across devices.
func (s *Session) OrderAt() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.orderAt
}

// setOrder stores the rail-order key and its edit time; callers persist it.
func (s *Session) setOrder(order string, at int64) {
	s.mu.Lock()
	s.order = order
	s.orderAt = at
	s.mu.Unlock()
}

// Members returns the Complete Memberlist, sorted by npub hex.
func (s *Session) Members() []nostr.PubKey {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Guest.Memberlist()
}

// MemberGroup is one section of the member list: its id ("owner", a role id in
// hex, or "" for roleless members) and the number of members it holds.
type MemberGroup struct {
	ID    string
	Count int
}

// MembersGrouped returns the Complete Memberlist in the member panel's section
// order, each member's section id, and the sections in display order with their
// counts. The order is the owner first, then server-scope roles from most to
// least senior (CORD-04 position, then role id), then members without a server
// role; ties break by pubkey. It lets a client page a large member list while
// keeping role sections contiguous, instead of loading the whole list to group
// it. The result is cached until the folded member/role state changes.
func (s *Session) MembersGrouped() ([]nostr.PubKey, map[nostr.PubKey]string, []MemberGroup) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.groupedMembers != nil {
		return s.groupedMembers, s.groupedGroup, s.groupedCounts
	}
	owner := s.access.Identity.Owner
	type entry struct {
		pk      nostr.PubKey
		pkHex   string
		group   string
		pos     uint32
		roleHex string
	}
	base := s.state.Guest.Memberlist()
	// A Grant can exist without a Guestbook entry (the Join never arrived, or
	// an old observation could not resurrect the author). Chat resolves those
	// roles by pubkey, so they belong in the member panel too — otherwise it
	// shows fewer members than the coloured chat timeline.
	seen := make(map[nostr.PubKey]bool, len(base))
	for _, pk := range base {
		seen[pk] = true
	}
	banned := make(map[nostr.PubKey]bool, len(s.state.Bans.Members))
	for _, pk := range s.state.Bans.Members {
		banned[pk] = true
	}
	for _, pk := range s.state.Roster.GrantedMembers() {
		if pk == owner || seen[pk] || banned[pk] {
			continue
		}
		base = append(base, pk)
		seen[pk] = true
	}
	entries := make([]entry, 0, len(base))
	for _, pk := range base {
		e := entry{pk: pk, pkHex: pk.Hex(), pos: ^uint32(0)}
		if pk == owner {
			e.group = "owner"
			e.pos = 0
		} else {
			// MemberRoles is ordered by position then role id, so the first
			// server-scope role is the member's most senior one.
			for _, role := range s.state.Roster.MemberRoles(pk) {
				if !role.ScopeServer {
					continue
				}
				e.group = hex.EncodeToString(role.RoleID[:])
				e.roleHex = e.group
				e.pos = role.Position
				break
			}
		}
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.pos != b.pos {
			return a.pos < b.pos
		}
		if a.roleHex != b.roleHex {
			return a.roleHex < b.roleHex
		}
		return a.pkHex < b.pkHex
	})
	members := make([]nostr.PubKey, 0, len(entries))
	groups := make(map[nostr.PubKey]string, len(entries))
	var counts []MemberGroup
	for _, e := range entries {
		members = append(members, e.pk)
		groups[e.pk] = e.group
		if n := len(counts); n > 0 && counts[n-1].ID == e.group {
			counts[n-1].Count++
		} else {
			counts = append(counts, MemberGroup{ID: e.group, Count: 1})
		}
	}
	s.groupedMembers = members
	s.groupedGroup = groups
	s.groupedCounts = counts
	return members, groups, counts
}

// MemberState returns one npub's coalesced Guestbook state (present, kicked,
// or unknown).
func (s *Session) MemberState(pk nostr.PubKey) (community.MemberState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Guest.State(pk)
}

// Metadata returns the folded community metadata, if any.
func (s *Session) Metadata() (community.Metadata, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Meta == nil {
		return community.Metadata{}, false
	}
	return *s.state.Meta, true
}

// SeedMetadata installs the community metadata hinted by a Community List
// entry (CORD-02 §8) when the Control Plane has not been folded yet, so a
// frontend can show the community's name and relays before the first sync. A
// folded metadata edition replaces it. It persists the name hint and adopts
// the hinted relays.
func (s *Session) SeedMetadata(ctx context.Context, name string, relays []string) {
	if name == "" && len(relays) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if name != "" && (s.state.Meta == nil || s.state.Meta.Name == "") {
		s.state.Meta = &community.Metadata{Name: name, Relays: metadataRelays(relays)}
		if err := s.client.persistCommunityName(ctx, s.communityID, s.account, name); err != nil {
			s.emitError("metadata", err)
		}
	}
	s.adoptRelaysLocked(ctx, relays)
}

// ActiveChannels returns the folded channel definitions, minus deleted ones.
func (s *Session) ActiveChannels() []community.ChannelMetadata {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.ActiveChannels()
}

// AuditLog returns the accepted Control Plane chain.
func (s *Session) AuditLog() []community.AuditEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.AuditLog()
}

// Roles returns the folded Role definitions (CORD-04 §2).
func (s *Session) Roles() []community.Role {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Roster.Roles()
}

// RolesV2Active reports whether the Community has switched to Roles v2
// (CORD-04 §2). The GUI uses it to prefer server roles plus per-channel
// overwrites over the legacy channel-scoped Role form.
func (s *Session) RolesV2Active() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Roster.RolesV2Active()
}

// ChannelOverwriteScope returns the scope a Channel's overwrites live at: the
// Channel itself, or the Category it syncs to (CORD-04 §8).
func (s *Session) ChannelOverwriteScope(channelID [32]byte) [32]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sync, ok := s.state.Syncs[channelID]; ok && sync.SyncTo != nil {
		return *sync.SyncTo
	}
	return channelID
}

// ChannelSync returns the Category a Channel inherits its overwrites from.
func (s *Session) ChannelSync(channelID [32]byte) ([32]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sync, ok := s.state.Syncs[channelID]
	if !ok || sync.SyncTo == nil {
		return [32]byte{}, false
	}
	return *sync.SyncTo, true
}

// AllOverwrites returns every active overwrite in the community, for the
// role-centric access editor. Zero/zero cleared entries are omitted.
func (s *Session) AllOverwrites() []community.ACL {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]community.ACL, 0, len(s.state.ACLs))
	for _, acl := range s.state.ACLs {
		if acl.Allow != 0 || acl.Deny != 0 {
			out = append(out, acl)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Scope != out[j].Scope {
			return string(out[i].Scope[:]) < string(out[j].Scope[:])
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return string(out[i].TargetID[:]) < string(out[j].TargetID[:])
	})
	return out
}

// ChannelOverwrites returns the folded overwrites for a scope (a Channel or
// Category id), ordered by kind then target. An empty slice means the scope
// has no explicit overwrites.
func (s *Session) ChannelOverwrites(scope [32]byte) []community.ACL {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]community.ACL, 0, len(s.state.ACLs))
	for _, acl := range s.state.ACLs {
		// Zero/zero is how a cleared overwrite reads; do not surface it as an
		// active override (CORD-04 §8).
		if acl.Scope == scope && (acl.Allow != 0 || acl.Deny != 0) {
			out = append(out, acl)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return string(out[i].TargetID[:]) < string(out[j].TargetID[:])
	})
	return out
}

// EpochStartedAt returns the current epoch's rotation time (unix milliseconds),
// or 0 when unknown (a community that was never refounded, or whose rotation
// this client did not observe). A timeline uses it to mark where a CORD-06 key
// rotation happened.
func (s *Session) EpochStartedAt() wire.Millis {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.epochAt
}

// MemberRoles returns the roles a member currently holds, ordered by position
// then role_id (CORD-04 §3/§4). The owner holds every role by definition and
// yields nothing here; callers identify the owner from the community.
func (s *Session) MemberRoles(pk nostr.PubKey) []community.Role {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Roster.MemberRoles(pk)
}

// Banlist returns the folded CORD-04 §4 Banlist.
func (s *Session) Banlist() []nostr.PubKey {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]nostr.PubKey(nil), s.state.Bans.Members...)
}

// IsPublic reports whether a live invite link exists.
func (s *Session) IsPublic() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.IsPublic()
}

// Channels returns the channel keys this session holds, ordered by id.
func (s *Session) Channels() []community.Channel {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.channelsLocked()
}

// ChannelName returns a channel's display name, preferring the folded
// definition and falling back to the locally remembered name.
func (s *Session) ChannelName(id [32]byte) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.channelNameLocked(id)
}

func (s *Session) channelNameLocked(id [32]byte) string {
	if meta, ok := s.state.Channel[id]; ok && meta.Name != "" {
		return meta.Name
	}
	return s.names[id]
}

func (s *Session) channelsLocked() []community.Channel {
	out := make([]community.Channel, 0, len(s.channels))
	for _, ch := range s.channels {
		out = append(out, ch)
	}
	sort.Slice(out, func(i, j int) bool {
		return hex.EncodeToString(out[i].ID[:]) < hex.EncodeToString(out[j].ID[:])
	})
	return out
}

// AddChannel registers or replaces a known channel and persists the key
// material. A private channel must carry its independent key.
func (s *Session) AddChannel(ch community.Channel) error {
	if ch.Private && ch.Key == nil {
		return errors.New("client: private channel requires its key")
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrClosed
	}
	// A channel re-registration can carry a new key/epoch (a CORD-06 channel
	// rekey). Keep the old Chat Plane scope so its history remains readable.
	if old, ok := s.channels[ch.ID]; ok && !sameChannel(old, ch) {
		if sc, ok := chatScopeForChannel(s.access, old); ok {
			s.rememberChatScopeLocked(ch.ID, sc)
		}
	}
	s.channels[ch.ID] = ch
	delete(s.chatScopes, ch.ID)
	// A (re)registered channel may carry a new epoch, so its cached watermark is
	// no longer trustworthy.
	delete(s.latest, ch.ID)
	if meta, ok := s.state.Channel[ch.ID]; ok && meta.Name != "" {
		s.names[ch.ID] = meta.Name
	}
	running := s.running
	s.mu.Unlock()
	if running {
		// Subscribe to the channel's planes even if it was learned after Run
		// started. Otherwise its Chat Plane (and CORD-07 presence) is missed.
		select {
		case s.runWake <- struct{}{}:
		default:
		}
	}
	return s.client.persistSession(context.Background(), s)
}

// adoptPublicChannels registers every folded public channel so its scope is
// subscribed and written without an explicit grant. A member learns public
// channel ids only from the Control Plane, so this runs after folding (the
// end of Sync, and the start of Run once a sync has populated the state).
//
// It also reconciles the public/private flag: the Control Plane owns a channel's
// definition (CORD-03 §2), while a Community List snapshot may carry a stale
// private key for a channel that is now public. Leaving such an entry private
// would derive the Chat Plane from the wrong key and address, so the channel's
// messages would never appear; the Control Plane's public flag wins and the key
// is dropped.
func (s *Session) adoptPublicChannels() error {
	s.mu.Lock()
	var updates []community.Channel
	for _, meta := range s.state.ActiveChannels() {
		if meta.Private {
			continue
		}
		if ch, ok := s.channels[meta.ChannelID]; !ok {
			updates = append(updates, community.Channel{ID: meta.ChannelID})
		} else if ch.Private {
			updates = append(updates, community.Channel{ID: meta.ChannelID})
		}
	}
	s.mu.Unlock()
	for _, ch := range updates {
		log.Printf("concord: public demote community=%x channel=%x (stale private key dropped)", s.communityID, ch.ID)
		if err := s.AddChannel(ch); err != nil {
			return err
		}
	}
	return nil
}

// Close detaches the session and cancels any Run loop.
func (s *Session) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.client.removeSession(sessionKey{account: s.account, community: s.communityID})
	return nil
}

func (c *Client) removeSession(key sessionKey) {
	c.mu.Lock()
	delete(c.sessions, key)
	c.mu.Unlock()
}

// --- scope/key derivation ----------------------------------------------

type planeScope struct {
	plane      community.Plane
	channel    [32]byte
	hasChannel bool
	// dissolved marks the CORD-02 §9 tombstone plane, which is not one of
	// the three community planes.
	dissolved bool
	// rekey marks the current base-rotation address (CORD-06 §2), which is
	// handled by adoption rather than folding.
	rekey bool
	// channelRekey marks a private Channel's rotation stream (CORD-06 §3).
	// Like a base rotation it is adopted, never folded or stored as history.
	channelRekey bool
	// access marks a Channel's key-delivery plane (CORD-03 §5): kinds 3303
	// deliveries are adopted as keys, never folded as messages.
	access  bool
	address nostr.PubKey
	keys    stream.KeySet
	// altKeys are additional conversation keys that may open wraps at the same
	// address (a restricted Channel's writer address across read epochs, or a
	// published history plane sharing an address). Open helpers try each.
	altKeys []stream.KeySet
}

func (sc planeScope) openStored(wrap nostr.Event) (stream.Opened, error) {
	opened, err := stream.OpenStoredEvent(wrap, sc.keys)
	if err == nil {
		return opened, nil
	}
	for _, keys := range sc.altKeys {
		if candidate, altErr := stream.OpenStoredEvent(wrap, keys); altErr == nil {
			return candidate, nil
		}
	}
	return opened, err
}

func (sc planeScope) open(wrap nostr.Event) (stream.Opened, error) {
	opened, err := stream.OpenEvent(wrap, sc.keys)
	if err == nil {
		return opened, nil
	}
	for _, keys := range sc.altKeys {
		if candidate, altErr := stream.OpenEvent(wrap, keys); altErr == nil {
			return candidate, nil
		}
	}
	return opened, err
}

func (s *Session) scope(address nostr.PubKey) store.Scope {
	return store.Scope{Community: s.communityID, Address: address}
}

// queryOpened reads one scope with its cached decrypted rumors and opens (and
// persists) any wrap that has none, so a later read of the same wrap skips the
// NIP-44 open and Schnorr verify (STORE_TODO S2). A wrap that fails to open is
// returned with HasRumor false, which the caller treats like any other
// unreadable wrap. Results keep the query's order.
func (s *Session) queryOpened(ctx context.Context, sc planeScope, q store.Query) ([]store.OpenedEvent, error) {
	results, err := s.queryOpenedScopes(ctx, []planeScope{sc}, []store.Query{q})
	if err != nil {
		return nil, err
	}
	if len(results) == 0 {
		return nil, nil
	}
	return results[0], nil
}

// queryOpenedScopes is the multi-scope form of queryOpened (STORE_TODO S4): one
// store pass for every scope, partitioned in the input order. scopes and
// queries are aligned.
func (s *Session) queryOpenedScopes(ctx context.Context, scopes []planeScope, queries []store.Query) ([][]store.OpenedEvent, error) {
	if s.client.cfg.Store == nil {
		return nil, ErrNoStore
	}
	if len(scopes) != len(queries) {
		return nil, errors.New("client: queryOpenedScopes scope/query length mismatch")
	}
	scopeQueries := make([]store.ScopeQuery, len(scopes))
	for i, sc := range scopes {
		scopeQueries[i] = store.ScopeQuery{Scope: s.scope(sc.address), Query: queries[i]}
	}
	results, err := s.client.cfg.Store.QueryScopes(ctx, scopeQueries)
	if err != nil {
		return nil, err
	}
	var fresh []store.Rumor
	for i, sc := range scopes {
		for j := range results[i] {
			if results[i][j].HasRumor {
				continue
			}
			opened, err := sc.openStored(results[i][j].Event)
			if err != nil {
				continue
			}
			results[i][j].Rumor = opened.Rumor
			results[i][j].HasRumor = true
			fresh = append(fresh, store.Rumor{
				Scope: s.scope(sc.address),
				ID:    results[i][j].Event.ID,
				Event: opened.Rumor,
			})
		}
	}
	if len(fresh) > 0 {
		if err := s.client.cfg.Store.PutRumors(ctx, fresh...); err != nil {
			s.emitError("store", err)
		}
	}
	return results, nil
}

// rumorFlushBatch is how many freshly opened rumors forEachOpened caches in
// one PutRumors call. Batching bounds the slice held between flushes instead
// of accumulating every fresh rumor of a whole-scope scan.
const rumorFlushBatch = 256

// forEachOpened streams one scope's opened events in query order: a wrap
// with a cached rumor is delivered as-is, any other is opened with the
// scope's keys and the fresh rumor is cached in batches of rumorFlushBatch
// (best-effort, like queryOpenedScopes). A wrap that fails to open is
// delivered with HasRumor false. The callback must not retain the event. It
// replaces the unbounded queryOpened callers, which materialized the whole
// scope (wraps and rumors) before processing a single row — on the Web
// worker that materialization is the high-water mark.
func (s *Session) forEachOpened(ctx context.Context, sc planeScope, q store.Query, fn func(store.OpenedEvent) error) error {
	if s.client.cfg.Store == nil {
		return ErrNoStore
	}
	var fresh []store.Rumor
	flush := func() {
		if len(fresh) == 0 {
			return
		}
		if err := s.client.cfg.Store.PutRumors(ctx, fresh...); err != nil {
			s.emitError("store", err)
		}
		fresh = fresh[:0]
	}
	deliver := func(ev store.OpenedEvent) error {
		if !ev.HasRumor {
			if opened, err := sc.openStored(ev.Event); err == nil {
				ev.Rumor = opened.Rumor
				ev.HasRumor = true
				fresh = append(fresh, store.Rumor{
					Scope: s.scope(sc.address),
					ID:    ev.Event.ID,
					Event: opened.Rumor,
				})
				if len(fresh) >= rumorFlushBatch {
					flush()
				}
			}
		}
		if err := fn(ev); err != nil {
			flush()
			return err
		}
		return nil
	}
	var err error
	if streamer, ok := store.Unwrap(s.client.cfg.Store).(store.OpenedStreamer); ok {
		err = streamer.QueryOpenedStream(ctx, s.scope(sc.address), q, deliver)
	} else {
		// A store without the streaming extension keeps the materializing
		// read; results are still processed (and rumors flushed) in batches.
		var results [][]store.OpenedEvent
		results, err = s.client.cfg.Store.QueryScopes(ctx, []store.ScopeQuery{{Scope: s.scope(sc.address), Query: q}})
		for _, row := range results0(results) {
			if err == nil {
				err = deliver(row)
			}
		}
	}
	flush()
	return err
}

func results0(results [][]store.OpenedEvent) []store.OpenedEvent {
	if len(results) == 0 {
		return nil
	}
	return results[0]
}

// streamStoredOpened streams one scope's stored events with their cached
// rumors, without opening anything itself. The fold uses it so it can skip
// already-folded and out-of-window wraps before paying to open them. The
// callback must not retain the event.
func (s *Session) streamStoredOpened(ctx context.Context, sc planeScope, q store.Query, fn func(store.OpenedEvent) error) error {
	if s.client.cfg.Store == nil {
		return ErrNoStore
	}
	if streamer, ok := store.Unwrap(s.client.cfg.Store).(store.OpenedStreamer); ok {
		return streamer.QueryOpenedStream(ctx, s.scope(sc.address), q, fn)
	}
	results, err := s.client.cfg.Store.QueryScopes(ctx, []store.ScopeQuery{{Scope: s.scope(sc.address), Query: q}})
	if err != nil {
		return err
	}
	for _, row := range results0(results) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := fn(row); err != nil {
			return err
		}
	}
	return nil
}

// controlKeys derives the control plane keys, honoring the legacy one-key
// scheme.
func controlKeys(a community.Access) (community.PlaneKeys, error) {
	if a.Legacy {
		return community.LegacyControlKeys(a)
	}
	return community.ControlKeys(a)
}

// diagKeyPrefix renders only the first four bytes of a channel key, enough to
// tell two rotations apart without logging secret material.
func diagKeyPrefix(key *[32]byte) string {
	if key == nil {
		return "nil"
	}
	return hex.EncodeToString(key[:4])
}

// channelRekeyRoot returns the community_root a private Channel's next
// rotation is sealed under. A base rotation advances the root before the
// channel rekeys are published, so after adoption the prior root is the one
// that can still open those wraps (CORD-06 §3). Callers take no lock.
func (s *Session) channelRekeyRoot() [32]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.priorAccess != nil && s.priorAccess.RootEpoch+1 == s.access.RootEpoch {
		return s.priorAccess.CommunityRoot
	}
	return s.access.CommunityRoot
}

func (s *Session) scopes() ([]planeScope, error) {
	var out []planeScope

	ctrl, err := controlKeys(s.access)
	if err != nil {
		return nil, err
	}
	if ctrl.Address != nostr.ZeroPK {
		out = append(out, planeScope{plane: community.PlaneControl, address: ctrl.Address, keys: ctrl.ReadView()})
	}

	guest, err := community.GuestbookKeys(s.access)
	if err != nil {
		return nil, err
	}
	out = append(out, planeScope{plane: community.PlaneGuestbook, address: guest.Address, keys: guest.ReadView()})

	s.mu.Lock()
	channels := s.channelsLocked()
	s.mu.Unlock()
	// Channel rekeys are sealed under the prior root once a base rotation has
	// landed, so derive their watch scopes from that root (CORD-06 §3).
	rekeyRoot := s.channelRekeyRoot()
	for _, ch := range channels {
		if sc, ok := s.chatScopeFor(ch.ID); ok {
			out = append(out, sc)
		}
		// Restricted channels wrap posts at the writer address. Include those
		// scopes so live posts are fetched, not just stored history.
		out = append(out, s.writerChatScopes(ch.ID)...)
		// Every member can derive a Channel's access plane from the root;
		// deliveries waiting there name their recipient by locator.
		if keys, err := community.ChannelAccessKeys(s.access, ch); err == nil {
			out = append(out, planeScope{
				access: true, channel: ch.ID,
				address: keys.Address, keys: keys.ReadView(),
			})
		}
		// Watch the Channel's next rotation. Without this a member only ever
		// adopts channel rekeys when explicitly told to, so a rotation that
		// arrives live after the base wrap leaves the Channel on its old key.
		if ch.Private && ch.Key != nil {
			if keys, err := community.ChannelRekeyReadView(rekeyRoot, ch.ID, ch.Epoch+1); err == nil {
				out = append(out, planeScope{
					channelRekey: true, channel: ch.ID,
					address: keys.PublicKey, keys: keys,
				})
			}
		}
	}

	// The dissolution plane derives from the community_id alone (CORD-02 §9).
	if dissolved, err := community.DissolvedKeys(s.communityID); err == nil {
		out = append(out, planeScope{dissolved: true, address: dissolved.PublicKey, keys: dissolved})
	}

	// The next epoch's base-rotation address (CORD-06 §2): a member watches
	// it for the refounding that advances the Community.
	if addr, err := community.BaseRekeyAddress(s.access.CommunityRoot, s.communityID, s.access.RootEpoch); err == nil {
		if keys, err := community.BaseRekeyReadView(s.access.CommunityRoot, s.communityID, s.access.RootEpoch+1); err == nil {
			out = append(out, planeScope{rekey: true, address: addr, keys: keys})
		}
	}
	return out, nil
}

// --- applying ----------------------------------------------------------

// ApplyOpened routes one opened stream event to its plane, folds it, and
// persists the wrap. Control editions are buffered and applied in version
// order so relays that deliver newest-first still converge.
func (s *Session) ApplyOpened(ctx context.Context, plane community.Plane, channelID [32]byte, opened stream.Opened) error {
	return s.applyOpened(ctx, plane, channelID, opened, true)
}

// applyOpened is ApplyOpened with a live flag. Folding stored history must not
// trigger key backfills: they answer changes that just happened, not every
// grant in the community's past. Loss warnings still come from both paths.
func (s *Session) applyOpened(ctx context.Context, plane community.Plane, channelID [32]byte, opened stream.Opened, live bool) error {
	s.mu.Lock()
	// Joining is the other moment a member may need keys nobody delivered yet.
	// Decide under the lock, deliver after releasing it: a delivery is a relay
	// round-trip and must not run under s.mu.
	var joinChannels [][32]byte
	controlChanged := false
	defer func() {
		s.mu.Unlock()
		if len(joinChannels) > 0 {
			s.backfillMemberChannels(ctx, joinChannels, opened.Rumor.PubKey, s.client.Now())
		}
		if live && controlChanged {
			s.drainAutoBackfill(ctx, s.client.Now())
		}
	}()
	if s.closed {
		return ErrClosed
	}
	// Skip wraps already opened and folded into state. Load and Sync re-query
	// persisted history, so without this they would re-decrypt every wrap and
	// re-verify every control signature on each call.
	if _, ok := s.folded[opened.Wrap.ID]; ok {
		return nil
	}
	// CORD-08 §3: refuse an already-expired rumor at ingest, before storing.
	if expired(opened.Rumor, s.client.cfg.Now()) {
		s.folded[opened.Wrap.ID] = struct{}{}
		return nil
	}
	// Ephemeral wraps (typing/voice) are never persisted.
	if !ephemeral.IsEphemeralWrap(opened.Wrap) && s.client.cfg.Store != nil {
		scope := s.scope(opened.Wrap.PubKey)
		if err := s.client.cfg.Store.Put(ctx, store.Event{Scope: scope, Event: opened.Wrap}); err != nil {
			s.emitError("store", err)
		}
		// Cache the decrypted chat rumor next to its wrap so a later read skips
		// the NIP-44 open and Schnorr verify (STORE_TODO S2). Control/Guestbook
		// rumors are cached in batch by foldStored instead (they arrive in
		// folds, not one by one), in the same store column.
		if plane == community.PlaneChat {
			if err := s.client.cfg.Store.PutRumors(ctx, store.Rumor{Scope: scope, ID: opened.Wrap.ID, Event: opened.Rumor}); err != nil {
				s.emitError("store", err)
			}
		}
	}
	switch plane {
	case community.PlaneControl:
		controlChanged = true
		if err := s.applyEditionLocked(ctx, opened.Rumor, live); err != nil {
			s.emitError("edition", err)
		}
	case community.PlaneGuestbook:
		s.applyGuestbookLocked(opened.Rumor)
		joinChannels = s.joinBackfillChannelsLocked(opened.Rumor)
	case community.PlaneChat:
		s.applyChatFromWrapLocked(channelID, opened.Rumor, opened.Wrap.PubKey)
	}
	s.folded[opened.Wrap.ID] = struct{}{}
	return nil
}

// expired reports whether a rumor carries a NIP-40 expiration at or before
// now. Control and Guestbook rumors never carry one.
func expired(rumor nostr.Event, now time.Time) bool {
	expiresAt, ok, err := ephemeral.Expiration(rumor)
	if err != nil || !ok {
		return false
	}
	return int64(expiresAt) <= now.Unix()
}

// applyEditionLocked buffers a control edition and drains whatever prefix is
// now contiguous, then emits an EditionEvent per accepted edition. It returns
// the first apply failure so a self-authored write can report it.
func (s *Session) applyEditionLocked(ctx context.Context, rumor nostr.Event, live bool) error {
	e, _, err := community.VerifyEdition(rumor)
	if err != nil {
		return err
	}
	// A control edition can change roles/grants: the grouped member order is
	// stale. Callers hold s.mu.
	s.groupedMembers = nil
	buf := s.editions[e.EID]
	if buf == nil {
		buf = map[uint64][]nostr.Event{}
		s.editions[e.EID] = buf
	}
	// Keep every rival at a version: on Roles v2 the head is settled by
	// authority and rumor id, not by whichever relay served it first (§1).
	buf[e.Version] = append(buf[e.Version], rumor)

	var firstErr error
	for {
		head, _, ok := s.state.Fold.Head(e.EID)
		next := uint64(1)
		if ok {
			next = head.Version + 1
		}
		pending, ok := buf[next]
		if !ok {
			break
		}
		var retained []nostr.Event
		for _, candidate := range pending {
			before := s.editionViewsLocked(candidate)
			if err := s.state.ApplyEdition(candidate); err != nil {
				// Retain the edition: its dependency (a Grant or Role that is
				// itself a compacted head, CORD-06 §3) may only seed later, and
				// seedPendingEditions retries the buffered chain once the store is
				// fully folded. Deleting it here lost out-of-order editions for
				// good, stranding every edition that cited them (GUI-28).
				if firstErr == nil {
					firstErr = err
				}
				retained = append(retained, candidate)
				break
			}
			s.noteLostViewsLocked(before)
			if live {
				s.noteGainedViewsLocked(before, candidate.PubKey)
			}
			// A v2 Private Channel carries sealed metadata (CORD-03 §2).
			// If this account holds that Channel's key, open the seal now;
			// a fresh joiner retries after the key delivery arrives.
			if ce, _, verr := community.VerifyEdition(candidate); verr == nil && ce.VSK == community.VSKChannel {
				if ch, held := s.channels[ce.EID]; held && ch.Key != nil {
					if err := s.state.OpenSealedChannel(ce.EID, *ch.Key); err != nil {
						s.emitError("channel-seal", err)
					}
				}
			}
		}
		if len(retained) > 0 {
			buf[next] = retained
			break
		}
		delete(buf, next)
		if e.VSK == community.VSKBanlist || e.VSK == community.VSKGrant ||
			e.VSK == community.VSKRole || e.VSK == community.VSKRoleV2 || e.VSK == community.VSKWriters {
			s.rejudgeHeldPostsLocked()
			s.rejudgeShownPostsLocked()
		}
		accepted, hash, ok := s.state.Fold.Head(e.EID)
		if ok {
			// CORD-02 §5: the accepted edition's actor is observably present.
			s.observeAuthorLocked(accepted.Rumor.PubKey, rumorMillis(accepted.Rumor), true)
			s.client.bus.Publish(EditionEvent{
				Community: s.communityID,
				Entry: community.AuditEntry{
					Entity:    accepted.EID,
					VSK:       accepted.VSK,
					Version:   accepted.Version,
					Actor:     accepted.Rumor.PubKey,
					Hash:      hash,
					CreatedAt: accepted.Rumor.CreatedAt,
				},
			})
		}
	}
	// A folded metadata edition may name the community's relays; adopt them so
	// the session reads and writes where the community actually lives
	// (GUI-11). No-op unless the set grows.
	if s.state.Meta != nil {
		s.adoptRelaysLocked(ctx, s.state.Meta.Relays)
	}
	return firstErr
}

// adoptRelaysLocked merges metadata-named relays into the session's relay set,
// persists the result, and wakes a running Run loop so it resubscribes on the
// new relays. It is a no-op unless the set grows. Callers must hold s.mu;
// persistRelays never re-enters Session state, so this cannot deadlock.
func (s *Session) adoptRelaysLocked(ctx context.Context, extra []string) {
	adopted := mergeRelays(s.relays, metadataRelays(extra))
	if len(adopted) == len(s.relays) {
		return
	}
	s.relays = adopted
	if err := s.client.persistRelays(ctx, s.communityID, s.account, s.relays); err != nil {
		s.emitError("relays", err)
	}
	if s.running {
		select {
		case s.runWake <- struct{}{}:
		default:
		}
	}
}

// rumorMillis returns a rumor's protocol time: its ms tag, falling back to
// created_at*1000 when the tag is absent or malformed.
func rumorMillis(rumor nostr.Event) wire.Millis {
	if at, err := wire.ParseMS(rumor); err == nil {
		return at
	}
	return wire.Millis(int64(rumor.CreatedAt) * 1000)
}

// observeAuthorLocked marks one author seen publishing a valid community event
// as observably present (CORD-02 §5): an author seen publishing is
// auto-included in the Complete Memberlist even if their Join never reached us,
// which is how a community's owner appears without a Guestbook entry.
// Observation only counts forward, so a stale event cannot resurrect a member
// who has since left, been kicked, or been banned. A newly present author emits
// a MembershipEvent when notify is set; folding reloaded history marks presence
// without flooding the event bus (GUI-26). Callers hold s.mu.
func (s *Session) observeAuthorLocked(pk nostr.PubKey, at wire.Millis, notify bool) {
	before, _ := s.state.Guest.State(pk)
	s.state.Guest.Observe(pk, at)
	after, ok := s.state.Guest.State(pk)
	if !ok || after.Present == before.Present {
		return
	}
	s.groupedMembers = nil
	if !notify {
		return
	}
	s.client.bus.Publish(MembershipEvent{
		Community: s.communityID,
		Member:    pk,
		Present:   after.Present,
		Kicked:    after.Kicked,
		At:        after.Time,
	})
}

func (s *Session) applyGuestbookLocked(rumor nostr.Event) {
	// A Kick or Leave removes a member who may still hold a private channel
	// key; snapshot before the membership changes so a rotation can be warned.
	before := s.guestbookViewsLocked(rumor)
	if err := s.state.Guest.Apply(rumor); err != nil {
		s.emitError("guestbook", err)
		return
	}
	s.noteLostViewsLocked(before)
	// A CORD-06 Guestbook snapshot is published at the new epoch's guestbook
	// address; its timestamp is the refounding time (what Armada labels
	// "KEY ROTATED"). Record it so a timeline can mark the rotation boundary.
	if rumor.Kind == community.KindGuestbookSnapshot {
		if at, err := wire.ParseMS(rumor); err == nil {
			s.epochAt = at
		}
	}
	// Membership changed: the grouped member order is stale. Callers hold s.mu.
	s.groupedMembers = nil
	// A Kick names its target in a `p` tag; every other Guestbook rumor's
	// subject is its author (CORD-04 §6).
	subject := rumor.PubKey
	if rumor.Kind == community.KindKick {
		if target, ok := community.KickTarget(rumor); ok {
			subject = target
		}
	}
	at, _ := wire.ParseMS(rumor)
	s.state.Guest.Observe(subject, at)
	state, ok := s.state.Guest.State(subject)
	if !ok || !s.markSeen(rumor.ID) {
		return
	}
	s.client.bus.Publish(MembershipEvent{
		Community: s.communityID,
		Member:    subject,
		Present:   state.Present,
		Kicked:    state.Kicked,
		At:        state.Time,
		Rumor:     rumor,
	})
}

// backfillSlack is how far before a session opened a chat message may be
// timestamped and still count as live. It absorbs sender clock skew while
// staying far below the age of real history, so reloading the store or
// subscribing to a relay's backlog does not replay it onto the event bus.
const backfillSlack = wire.Millis(10 * 60 * 1000)

const (
	// A message past this far ahead is held rather than shown early (§3's
	// "a few seconds"); the exact threshold is client-local, and 5s keeps
	// ordinary delivery jitter from withholding a message.
	futureHoldAfter = wire.Millis(5 * 1000)
	// Beyond the CORD-02 §5 one-hour horizon a future message is left on
	// the relays until its date nears, never held locally.
	maxFutureHold = wire.Millis(60 * 60 * 1000)
)

type heldMessage struct {
	channel    [32]byte
	rumor      nostr.Event
	wrapAuthor nostr.PubKey
	due        wire.Millis
}

// applyChatLocked folds one Chat Plane rumor and, unless the rumor predates the
// session, emits its MessageEvent. Reloading persisted history (Load, Sync) or
// a relay's stored backlog produces old rumors; a frontend reads that history
// through History, so emitting it here would flood the event bus on a large
// first sync. Presence and timer notices are always emitted (presence is never
// persisted, timers are rare and control-like).
func (s *Session) applyChatLocked(channelID [32]byte, rumor nostr.Event) {
	// CORD-03 §3: hold a future-dated message until its time and leave one
	// more than an hour ahead on the relay. Only top-level messages and
	// threaded replies are held; reactions/edits/presence are not.
	if rumor.Kind == s.client.chatKind() || rumor.Kind == DefaultThreadKind {
		at, now := rumorMillis(rumor), s.client.Now()
		if at > now+futureHoldAfter {
			if at > now+maxFutureHold {
				return
			}
			s.holdMessageLocked(channelID, rumor, s.heldWrapAuthor, at)
			return
		}
	}
	// Keep the latest-message cache in step with every folded chat message,
	// including backfill, so unread checks stay O(1) (perf).
	s.noteChatIngestLocked(channelID, rumor)
	at := rumorMillis(rumor)
	// CORD-02 §5: an author seen publishing is observably present, so a member
	// whose Join never arrived still appears in the Complete Memberlist. Reloaded
	// history marks presence silently; only live traffic notifies the bus.
	s.observeAuthorLocked(rumor.PubKey, at, at >= s.liveSince-backfillSlack)
	if !s.markSeen(rumor.ID) {
		return
	}
	// CORD-07 §4: presence rides the Chat Plane in an ephemeral wrap.
	if rumor.Kind == voice.KindPresence {
		s.applyPresenceLocked(channelID, rumor)
		return
	}
	// CORD-07 §7: a voice directive is realtime moderation on the same plane.
	if rumor.Kind == voice.KindDirective {
		s.applyDirectiveLocked(channelID, rumor)
		return
	}
	// A CORD-08 §4 timer notice is informational and believed only from a
	// MANAGE_METADATA holder (CORD-04 §3).
	if rumor.Kind == community.KindTimerNotice {
		if _, perms := s.state.Roster.Rank(rumor.PubKey); perms&community.PermManageMetadata != community.PermManageMetadata {
			return
		}
		timer, ok := community.TimerOf(rumor)
		if !ok {
			return
		}
		s.client.bus.Publish(TimerEvent{
			Community:    s.communityID,
			Channel:      channelID,
			Author:       rumor.PubKey,
			TimerSeconds: timer,
			At:           at,
		})
		return
	}
	// A NIP-25 reaction folds into its target's tally rather than rendering as a
	// message; a NIP-09 delete retracts one. Both fold even when old (a store
	// rebuild primes the tallies) but only emit when fresh.
	if rumor.Kind == DefaultReactionKind {
		target, key, url, ok := s.noteReactionLocked(channelID, rumor)
		if ok && at >= s.liveSince-backfillSlack {
			s.client.bus.Publish(ReactionEvent{
				Community: s.communityID,
				Channel:   channelID,
				Target:    target,
				Author:    rumor.PubKey,
				ID:        rumor.ID,
				Key:       key,
				URL:       url,
				At:        at,
			})
		}
		return
	}
	if rumor.Kind == DefaultDeleteKind {
		s.applyReactionDeleteLocked(channelID, rumor)
		s.applyMessageDeleteLocked(channelID, rumor)
		return
	}
	// A typing indicator rides the Chat Plane in an ephemeral wrap. It is not a
	// message: fold it into a TypingEvent so a frontend shows it at the bottom
	// of the timeline rather than as an (empty) post.
	if rumor.Kind == typing.KindTyping {
		s.applyTypingLocked(channelID, rumor)
		return
	}
	// The rumor's own expiration is the authority (CORD-08 §3).
	expiresAt, _, _ := ephemeral.Expiration(rumor)
	quote, _ := quoteRefOf(rumor)
	// Suppress backfill: messages already old when the session opened are
	// history, not live traffic.
	if at < s.liveSince-backfillSlack {
		return
	}
	// A threaded reply is live activity but not a top-level message: publish
	// ThreadReplyEvent (the timeline aggregates it under its root by reading
	// ThreadSummaries) instead of MessageEvent.
	if rumor.Kind == DefaultThreadKind {
		s.client.bus.Publish(ThreadReplyEvent{
			Community: s.communityID,
			Channel:   channelID,
			Reply:     s.threadReplyFromRumor(channelID, rumor),
		})
		return
	}
	// Only this session's chat kind is a top-level message. An unknown rumor
	// kind (a foreign ephemeral signal) must not fall through as an empty
	// MessageEvent.
	if rumor.Kind != s.client.chatKind() {
		return
	}
	if s.quietHeld {
		s.recordShownLocked(channelID, rumor)
	} else {
		s.client.bus.Publish(MessageEvent{
			Community:        s.communityID,
			Channel:          channelID,
			Author:           rumor.PubKey,
			Content:          rumor.Content,
			At:               at,
			ExpiresAt:        expiresAt,
			Rumor:            rumor,
			QuoteID:          quote.ID,
			QuoteAuthor:      quote.Author,
			Subject:          subjectOf(rumor),
			Emojis:           emojiTagsOf(rumor.Tags),
			Media:            mediaTagsOf(rumor.Tags),
			RoleMentions:     s.state.RoleMentions(rumor, s.account),
			MentionsEveryone: s.state.MentionsEveryone(rumor),
		})
		s.recordShownLocked(channelID, rumor)
	}
	// Aggregate invite links other members post (best-effort). Scanning runs
	// outside the lock-free store path and never fails the message.
	if rumor.PubKey != s.account {
		_ = s.client.recordReceivedInvite(context.Background(), s.account, rumor.PubKey, at, rumor.Content)
	}
}

// noteChatIngestLocked records a folded chat message in the latest-message
// cache and, for a threaded reply, in the per-root aggregate. It filters
// non-chat rumors (presence, timer notices) and expired CORD-08 messages so
// the cached value matches History. Threaded replies count as channel activity
// (they contribute to the unread badge). Callers hold s.mu.
func (s *Session) noteChatIngestLocked(channelID [32]byte, rumor nostr.Event) {
	if rumor.Kind == DefaultThreadKind {
		if !expired(rumor, s.client.cfg.Now()) {
			s.noteThreadReplyLocked(channelID, rumor)
		}
	} else if rumor.Kind != s.client.chatKind() || expired(rumor, s.client.cfg.Now()) {
		return
	}
	at := rumorMillis(rumor)
	expiresAt, _, _ := ephemeral.Expiration(rumor)
	s.noteLatestMessageLocked(channelID, at, expiresAt)
}

// noteLatestMessageLocked records a channel's newest chat message so unread and
// channel-list reads are an O(1) map lookup. Callers hold s.mu.
func (s *Session) noteLatestMessageLocked(channelID [32]byte, at wire.Millis, expiresAt nostr.Timestamp) {
	if s.latest == nil {
		s.latest = map[[32]byte]latestMessage{}
	}
	if cur, ok := s.latest[channelID]; ok && cur.cached && cur.found && at <= cur.at {
		return
	}
	s.latest[channelID] = latestMessage{
		at:        at,
		expiresAt: expiresAt,
		found:     true,
		cached:    true,
	}
}

// channelEpochLocked returns the epoch that addresses a known channel's
// planes: the channel's own epoch when private, the root epoch when public.
// Callers hold s.mu.
func (s *Session) channelEpochLocked(channelID [32]byte) (uint64, bool) {
	ch, ok := s.channels[channelID]
	if !ok {
		return 0, false
	}
	if ch.Private {
		return ch.Epoch, true
	}
	return s.access.RootEpoch, true
}

// presenceTrackerLocked returns the presence tracker for a channel, rebuilding
// it when the channel's epoch changed so participants from a rotated-out room
// vanish at once rather than lingering until they go stale. Callers hold s.mu.
func (s *Session) presenceTrackerLocked(channelID [32]byte) *voice.Tracker {
	epoch, ok := s.channelEpochLocked(channelID)
	if !ok {
		return nil
	}
	if tracker := s.presence[channelID]; tracker != nil && s.presenceEpoch[channelID] == epoch {
		return tracker
	}
	tracker := voice.NewTracker()
	s.presence[channelID] = tracker
	s.presenceEpoch[channelID] = epoch
	return tracker
}

// applyPresenceLocked parses and folds one CORD-07 presence announcement and
// emits a PresenceEvent. The channel/epoch tags MUST match the channel whose
// key opened the wrap (CORD-03 §3 binding). Callers hold s.mu.
func (s *Session) applyPresenceLocked(channelID [32]byte, rumor nostr.Event) {
	p, err := voice.ParsePresence(rumor)
	if err != nil {
		s.emitError("presence", err)
		return
	}
	epoch, ok := s.channelEpochLocked(channelID)
	if !ok || p.Channel != channelID || p.Epoch != epoch {
		s.emitError("presence", community.ErrChannelBinding)
		return
	}
	tracker := s.presenceTrackerLocked(channelID)
	if tracker == nil {
		s.emitError("presence", community.ErrChannelBinding)
		return
	}
	tracker.ObserveAt(p, s.client.Now())
	verified := false
	for _, part := range tracker.Participants(s.client.Now()) {
		if part.Author == p.Author {
			verified = part.Verified
			break
		}
	}
	s.client.bus.Publish(PresenceEvent{
		Community: s.communityID,
		Channel:   channelID,
		Author:    p.Author,
		Joined:    p.Joined(),
		Identity:  p.Identity,
		Broker:    p.Broker,
		At:        p.At,
		Verified:  verified,
		Transport: p.Transport, Endpoint: p.Endpoint, Relay: p.Relay,
		OtherTransport: p.OtherTransport(),
	})
}

// applyTypingLocked parses and folds one typing indicator and emits a
// TypingEvent. The channel/epoch tags MUST match the channel whose key opened
// the wrap (CORD-03 §3 binding). A malformed or out-of-window indicator is
// dropped silently: it is high-frequency, best-effort realtime traffic, not a
// durable message. Callers hold s.mu.
func (s *Session) applyTypingLocked(channelID [32]byte, rumor nostr.Event) {
	ind, err := typing.Parse(rumor, s.client.cfg.Now())
	if err != nil {
		return
	}
	epoch, ok := s.channelEpochLocked(channelID)
	if !ok || ind.Channel != channelID || ind.Epoch != epoch {
		return
	}
	s.client.bus.Publish(TypingEvent{
		Community: s.communityID,
		Channel:   channelID,
		Author:    ind.Author,
		Until:     ind.Until,
		At:        ind.At,
	})
}

// MessageExpiration returns the folded CORD-08 timer in seconds (0 = off).
func (s *Session) MessageExpiration() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Meta == nil {
		return 0
	}
	return s.state.Meta.MessageExpiration
}

// Dissolved reports whether an owner-signed dissolution tombstone has sealed
// the session read-only (CORD-02 §9).
func (s *Session) Dissolved() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dissolved
}

// applyDissolved verifies and records an owner-signed dissolution tombstone
// (CORD-02 §9), sealing the session read-only.
func (s *Session) applyDissolved(opened stream.Opened) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.dissolved {
		return
	}
	if err := community.VerifyDissolved(opened.Rumor, s.access.Identity.Owner, s.communityID); err != nil {
		s.emitError("dissolution", err)
		return
	}
	if s.client.cfg.Store != nil {
		if err := s.client.cfg.Store.Put(context.Background(), store.Event{Scope: s.scope(opened.Wrap.PubKey), Event: opened.Wrap}); err != nil {
			s.emitError("store", err)
		}
	}
	s.dissolved = true
	s.client.bus.Publish(DissolvedEvent{Community: s.communityID, Owner: s.access.Identity.Owner})
}

// seenCap bounds the emission-dedup set. It grows by one entry per emitted
// event for the session's whole life, which on a long-lived busy session is
// a slow leak of canonical 32-byte keys. Past the cap the set is dropped:
// the folded set (checked before every emission path that calls markSeen)
// remains the authoritative dedup, so forgetting old ids at worst re-emits
// an event the fold already accepted long ago.
const seenCap = 1 << 18

// markSeen records an emission so an event echoed back by a relay does not
// produce a duplicate. Callers hold s.mu.
func (s *Session) markSeen(id nostr.ID) bool {
	if _, ok := s.seen[id]; ok {
		return false
	}
	if len(s.seen) >= seenCap {
		clear(s.seen)
	}
	s.seen[id] = struct{}{}
	return true
}

func (s *Session) emitError(op string, err error) {
	if err == nil {
		return
	}
	s.client.bus.Publish(ErrorEvent{Community: s.communityID, Op: op, Err: err})
}

// --- sending -----------------------------------------------------------

func (s *Session) authorSigner() (nostr.Signer, error) {
	signer, ok := s.client.accountSigner(s.account)
	if !ok {
		return nil, ErrNoAccount
	}
	return signer, nil
}

// authorKeyer returns the session account's keyer, local or external. It is
// what the CORD-06 rekey/refound path uses for NIP-44 and signing, so a
// NIP-07 account with no raw secret can refound.
func (s *Session) authorKeyer() (nostr.Keyer, error) {
	keyer, ok := s.client.accountSigner(s.account)
	if !ok {
		return nil, ErrNoAccount
	}
	return keyer, nil
}

// authorLocalKey returns the raw secret for operations that need it directly
// (raw seal building in tests). External signers (NIP-07) hold no secret, so
// those operations fail with ErrExternalSigner; protocol paths should prefer
// authorSigner/authorKeyer.
func (s *Session) authorLocalKey() (nostr.SecretKey, error) {
	sk, ok := s.client.accountKey(s.account)
	if !ok {
		return nostr.SecretKey{}, ErrExternalSigner
	}
	return sk, nil
}

// SendMessage seals and publishes a durable chat message to a known channel.
// When the Community's CORD-08 timer is set, the rumor and its outer wrap
// both carry the computed NIP-40 expiration.
func (s *Session) SendMessage(ctx context.Context, channelID [32]byte, content string, at wire.Millis) (nostr.Event, error) {
	wrap, _, err := s.SendMessageRumor(ctx, channelID, content, at)
	return wrap, err
}

// SendMessageRumor is SendMessage plus the opened inner rumor, so a frontend
// can reference the sent message by its id (matching the MessageEvent it will
// also see on the bus).
func (s *Session) SendMessageRumor(ctx context.Context, channelID [32]byte, content string, at wire.Millis) (nostr.Event, nostr.Event, error) {
	return s.sendChatRumor(ctx, channelID, s.client.chatKind(), content, at, nil)
}

// SendMessageOptions selects the optional parts of one chat message.
type SendMessageOptions struct {
	// Quote inline-quotes another message (NIP-C7 q tag).
	Quote *QuoteRef
	// Media attaches NIP-92 `imeta` blobs.
	Media []MediaAttachment
	// Subject marks a CORD-03 §3 titled post: a kind-9 message carrying a
	// NIP-14 ["subject", ...] tag (≤ MaxSubjectBytes). Empty means untitled.
	Subject string
	// RoleMentions names the Roles a message pings (CORD-03 §3, CORD-04 §8).
	// At most 16 tags are sent; who actually gets notified is decided by the
	// reader from the Role's mentionable bit and the text beside the tag.
	RoleMentions [][32]byte
	// Emojis are the NIP-30 custom emoji definitions available to the sender
	// (for example the account's emoji favorites). Only definitions whose
	// `:shortcode:` appears in the content are tagged, as NIP-30 requires.
	Emojis []CustomEmoji
}

// SendMessageWithOptions is SendMessageRumor with the optional NIP-C7 quote,
// NIP-92 media and CORD-03 subject. The second return is the opened inner
// rumor, matching SendMessageRumor.
func (s *Session) SendMessageWithOptions(ctx context.Context, channelID [32]byte, content string, at wire.Millis, opts SendMessageOptions) (nostr.Event, nostr.Event, error) {
	tags := make(nostr.Tags, 0, 1+len(opts.Media))
	if opts.Quote != nil {
		tags = append(tags, quoteTag(*opts.Quote))
	}
	if len(opts.Media) > 0 {
		tags = append(tags, imetaTagsOf(opts.Media)...)
	}
	if len(opts.RoleMentions) > 0 {
		for i, id := range opts.RoleMentions {
			if i == community.MaxRoleMentions {
				break
			}
			tags = append(tags, nostr.Tag{"role", hex.EncodeToString(id[:])})
		}
	}
	if opts.Subject != "" {
		tag, err := subjectTag(opts.Subject)
		if err != nil {
			return nostr.Event{}, nostr.Event{}, err
		}
		tags = append(tags, tag)
	}
	tags = append(tags, emojiTagsForContent(content, opts.Emojis)...)
	return s.sendChatRumor(ctx, channelID, s.client.chatKind(), content, at, tags)
}

// SendMessageMedia is SendMessage with NIP-92 `imeta` attachments (Blossom
// blobs). The rumor carries the `imeta` tags; the caller supplies the pointers
// (for example from Client.UploadMedia).
func (s *Session) SendMessageMedia(ctx context.Context, channelID [32]byte, content string, at wire.Millis, media []MediaAttachment) (nostr.Event, error) {
	wrap, _, err := s.SendMessageMediaRumor(ctx, channelID, content, at, media)
	return wrap, err
}

// SendMessageMediaRumor is SendMessageMedia plus the opened inner rumor.
func (s *Session) SendMessageMediaRumor(ctx context.Context, channelID [32]byte, content string, at wire.Millis, media []MediaAttachment) (nostr.Event, nostr.Event, error) {
	return s.sendChatRumor(ctx, channelID, s.client.chatKind(), content, at, imetaTagsOf(media))
}

// sendChatRumor seals and publishes one Chat Plane message of the given kind
// with any caller-supplied rumor tags, applying the CORD-08 timer and folding
// the result into the session. SendMessageRumor (kind-9 messages) and
// SendMessageQuote (kind 9 plus a NIP-C7 q tag) share it.
func (s *Session) sendChatRumor(ctx context.Context, channelID [32]byte, kind nostr.Kind, content string, at wire.Millis, extraRumorTags nostr.Tags) (nostr.Event, nostr.Event, error) {
	timer := s.MessageExpiration()
	var expiresAt nostr.Timestamp
	var extraTags nostr.Tags
	if timer > 0 {
		computed, err := ephemeral.Expiry(nostr.Timestamp(at/1000), time.Duration(timer)*time.Second)
		if err != nil {
			return nostr.Event{}, nostr.Event{}, err
		}
		expiresAt = computed
		extraTags = nostr.Tags{ephemeral.Tag(expiresAt)}
	}
	set, rumor, err := s.buildChatRumor(channelID, kind, content, at, expiresAt, extraRumorTags)
	if err != nil {
		return nostr.Event{}, nostr.Event{}, err
	}
	wrap, err := s.publish(ctx, community.PlaneChat, set, rumor, extraTags)
	if err != nil {
		return nostr.Event{}, nostr.Event{}, err
	}
	s.mu.Lock()
	s.applyChatLocked(channelID, rumor)
	s.mu.Unlock()
	return wrap, rumor, nil
}

// buildChat assembles a chat rumor and resolves its channel key set. A
// non-zero expiresAt adds the CORD-08 NIP-40 tag to the signed rumor.
func (s *Session) buildChat(channelID [32]byte, content string, at wire.Millis, expiresAt nostr.Timestamp) (stream.KeySet, nostr.Event, error) {
	return s.buildChatRumor(channelID, s.client.chatKind(), content, at, expiresAt, nil)
}

// buildChatRumor assembles a Chat Plane rumor of the given kind with the
// channel/epoch/ms binding tags, an optional CORD-08 NIP-40 tag, and any
// caller-supplied rumor tags (for example a threaded reply's NIP-22 pointer
// set). The kind lets SendThreadReply share the channel-key and binding logic
// with SendMessage.
func (s *Session) buildChatRumor(channelID [32]byte, kind nostr.Kind, content string, at wire.Millis, expiresAt nostr.Timestamp, extraRumorTags nostr.Tags) (stream.KeySet, nostr.Event, error) {
	s.mu.Lock()
	ch, ok := s.channels[channelID]
	s.mu.Unlock()
	if !ok {
		return stream.KeySet{}, nostr.Event{}, ErrUnknownChannel
	}
	epoch := ch.Epoch
	if !ch.Private {
		epoch = s.access.RootEpoch
	}
	keys, err := community.ChatKeys(s.access, ch)
	if err != nil {
		return stream.KeySet{}, nostr.Event{}, err
	}
	set, err := keys.KeySet()
	if err != nil {
		return stream.KeySet{}, nostr.Event{}, err
	}
	tags := nostr.Tags{
		{"channel", hex.EncodeToString(channelID[:])},
		{"epoch", wire.TagNumber(epoch)},
		wire.MS(at),
	}
	// CORD-03 §1: in a restricted Channel posts go to the writer address,
	// signed with the writer secret but still encrypted under the Channel's
	// read key. The rumor carries its writer epoch and the certificate the
	// epoch's certifier issued for this account.
	s.mu.Lock()
	ledger, restricted := s.state.Writers[channelID]
	var writerSecret [32]byte
	var cert []byte
	var writerEpoch uint64
	hasWriter := false
	if restricted {
		if active := ledger.ActiveWriter(int64(at)); active != nil {
			writerEpoch = active.Epoch
			writerSecret, hasWriter = s.writerSecrets[channelID][writerEpoch]
			cert = s.writerCerts[channelID][writerEpoch]
		}
	}
	s.mu.Unlock()
	if hasWriter {
		writerKeys, err := community.ChannelWriterKeys(writerSecret, community.Channel{ID: channelID}, writerEpoch)
		if err != nil {
			return stream.KeySet{}, nostr.Event{}, err
		}
		set, err = writerKeys.KeySet()
		if err != nil {
			return stream.KeySet{}, nostr.Event{}, err
		}
		set.ConvKey = keys.ConvKey // reading stays on the Channel's key
		tags = append(tags,
			nostr.Tag{"wepoch", wire.TagNumber(writerEpoch)},
			nostr.Tag{"wcert", hex.EncodeToString(cert)},
		)
	}
	if expiresAt > 0 {
		tags = append(tags, ephemeral.Tag(expiresAt))
	}
	tags = append(tags, extraRumorTags...)
	rumor := nostr.Event{
		Kind:      kind,
		PubKey:    s.account,
		CreatedAt: nostr.Timestamp(at / 1000),
		Content:   content,
		Tags:      tags,
	}
	rumor.ID = rumor.GetID()
	return set, rumor, nil
}

// ChannelView reports the CORD-03 §2 presentation hint from the folded channel
// metadata: "chat" when absent or not a string, otherwise the stored value
// (for example "forum"). A frontend that does not implement a value renders
// chat, as the spec requires.
func (s *Session) ChannelView(id [32]byte) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Channel[id].View()
}

// ChannelMetadata returns the folded vsk 2 definition for a channel, including
// the unknown top-level fields carried in Extra (CORD-02 §6).
func (s *Session) ChannelMetadata(id [32]byte) (community.ChannelMetadata, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	meta, ok := s.state.Channel[id]
	return meta, ok
}

// --- calls (CORD-07) ---------------------------------------------------

// VoiceKeys derives a Channel's CORD-07 call keys (room keypair and media
// root).
func (s *Session) VoiceKeys(channelID [32]byte) (voice.Keys, error) {
	s.mu.Lock()
	ch, ok := s.channels[channelID]
	s.mu.Unlock()
	if !ok {
		return voice.Keys{}, ErrUnknownChannel
	}
	return voice.KeysFor(s.access, ch)
}

// VoiceRoom returns the SFU room name for a Channel: the x-only hex of
// voice_key.pk, rotated with the channel's epoch (CORD-07 §1).
func (s *Session) VoiceRoom(channelID [32]byte) (string, error) {
	keys, err := s.VoiceKeys(channelID)
	if err != nil {
		return "", err
	}
	return keys.Signer.PublicKey.Hex(), nil
}

// SenderKey derives a publisher's per-sender frame key for a Channel given
// the broker-assigned SFU identity (CORD-07 §3). The media root itself is
// never exported; callers receive only per-identity frame material.
func (s *Session) SenderKey(channelID [32]byte, identity string) ([32]byte, error) {
	keys, err := s.VoiceKeys(channelID)
	if err != nil {
		return [32]byte{}, err
	}
	return voice.SenderKey(keys.MediaKey, identity)
}

// FrameSealer returns a fresh per-sender frame sealer for a Channel and SFU
// identity. It is the bot-side media layer binding (CORD-07 §3); the GUI
// layers media in Dart instead.
func (s *Session) FrameSealer(channelID [32]byte, identity string) (*voice.FrameSealer, error) {
	key, err := s.SenderKey(channelID, identity)
	if err != nil {
		return nil, err
	}
	return voice.NewFrameSealer(voice.FrameKey(key))
}

// OpenFrame decrypts a frame published by identity on a Channel, deriving the
// sender key from the media root.
func (s *Session) OpenFrame(channelID [32]byte, identity string, frame []byte) ([]byte, error) {
	key, err := s.SenderKey(channelID, identity)
	if err != nil {
		return nil, err
	}
	return voice.OpenFrame(voice.FrameKey(key), frame)
}

// SendPresence publishes one CORD-07 presence announcement on a Channel's
// Chat Plane as an ephemeral wrap. verb is voice.VerbJoined or voice.VerbLeft;
// identity and broker are required for joined and must be empty for left.
func (s *Session) SendPresence(ctx context.Context, channelID [32]byte, verb, identity, broker string, at wire.Millis) (nostr.Event, error) {
	s.mu.Lock()
	ch, ok := s.channels[channelID]
	epoch := uint64(0)
	if ok {
		epoch = ch.Epoch
		if !ch.Private {
			epoch = s.access.RootEpoch
		}
	}
	s.mu.Unlock()
	if !ok {
		return nostr.Event{}, ErrUnknownChannel
	}
	keys, err := community.ChatKeys(s.access, ch)
	if err != nil {
		return nostr.Event{}, err
	}
	set, err := keys.KeySet()
	if err != nil {
		return nostr.Event{}, err
	}
	rumor, err := voice.PresenceRumor(s.account, channelID, epoch, verb, identity, broker, at)
	if err != nil {
		return nostr.Event{}, err
	}
	// Presence is realtime; let relays purge it one staleness window out.
	expiresAt := nostr.Timestamp(at/1000 + wire.Millis(voice.StaleAfter/time.Second))
	wrap, err := s.publishEphemeral(ctx, community.PlaneChat, set, rumor, expiresAt)
	if err != nil {
		return nostr.Event{}, err
	}
	s.mu.Lock()
	s.applyChatLocked(channelID, rumor)
	s.mu.Unlock()
	return wrap, nil
}

// SendTyping publishes a typing indicator on a Channel's Chat Plane as an
// ephemeral wrap (CORD-02 Appendix B). It is best-effort realtime traffic: a
// frontend calls it (throttled) while the composer has input, and the
// indicator ages out on its own within typing.Window. A send failure returns
// the error; callers typically ignore it.
func (s *Session) SendTyping(ctx context.Context, channelID [32]byte, at wire.Millis) (nostr.Event, error) {
	s.mu.Lock()
	ch, ok := s.channels[channelID]
	epoch := uint64(0)
	if ok {
		epoch = ch.Epoch
		if !ch.Private {
			epoch = s.access.RootEpoch
		}
	}
	s.mu.Unlock()
	if !ok {
		return nostr.Event{}, ErrUnknownChannel
	}
	keys, err := community.ChatKeys(s.access, ch)
	if err != nil {
		return nostr.Event{}, err
	}
	set, err := keys.KeySet()
	if err != nil {
		return nostr.Event{}, err
	}
	rumor, err := typing.Rumor(s.account, channelID, epoch, at)
	if err != nil {
		return nostr.Event{}, err
	}
	// The rumor carries no expiration; only the outer ephemeral wrap gets a
	// NIP-40 deadline, so a relay that ignores the 21059 no-store rule still
	// purges it.
	expiresAt, err := typing.ExpiryFor(at)
	if err != nil {
		return nostr.Event{}, err
	}
	wrap, err := s.publishEphemeral(ctx, community.PlaneChat, set, rumor, expiresAt)
	if err != nil {
		return nostr.Event{}, err
	}
	s.mu.Lock()
	s.applyChatLocked(channelID, rumor)
	s.mu.Unlock()
	return wrap, nil
}

// publishEphemeral seals a rumor and publishes it as a kind 21059 ephemeral
// wrap at the plane's address. Nothing is persisted.
func (s *Session) publishEphemeral(ctx context.Context, plane community.Plane, set stream.KeySet, rumor nostr.Event, expiresAt nostr.Timestamp) (nostr.Event, error) {
	if s.client.cfg.Pool == nil {
		return nostr.Event{}, ErrNoPool
	}
	signer, err := s.authorSigner()
	if err != nil {
		return nostr.Event{}, err
	}
	sealKind, err := plane.SealKind()
	if err != nil {
		return nostr.Event{}, err
	}
	seal, err := giftwrap.BuildSealSigner(ctx, sealKind, rumor, signer, set.ConvKey)
	if err != nil {
		return nostr.Event{}, err
	}
	group := giftwrap.GroupAdapter(set.PublicKey, set.SecretKey, set.ConvKey)
	wrap, err := giftwrap.WrapEphemeral(seal, group, expiresAt)
	if err != nil {
		return nostr.Event{}, err
	}
	planeStream := community.NewPlaneStreamWithPool(set, plane, s.relays, s.client.cfg.Pool)
	if err := planeStream.Send(ctx, wrap); err != nil {
		return nostr.Event{}, err
	}
	return wrap, nil
}

// CallOptions identifies the call coordinates a participant joins: the
// Channel, the broker origin it converged on, and the SFU identity the
// broker assigned (CORD-07 §2).
type CallOptions struct {
	Channel  [32]byte
	Broker   string
	Identity string
}

// StartCall announces a joined presence immediately and re-announces it every
// voice.Heartbeat until ctx is cancelled, then best-effort announces left
// (CORD-07 §4). The broker origin and SFU identity are obtained by the
// frontend from the broker before calling; StartCall only handles presence.
func (s *Session) StartCall(ctx context.Context, opts CallOptions) error {
	// Presence is best-effort (CORD-07 §4): a relay may drop an ephemeral
	// announcement transiently (no listener attached yet, rate limit), and
	// tearing the whole heartbeat down would leave the call invisible until
	// the frontend rejoins. Report the failure on the bus and keep going.
	if err := s.announce(ctx, opts, voice.VerbJoined); err != nil {
		s.emitError("call", err)
	}
	ticker := time.NewTicker(voice.Heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			leaveCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = s.announce(leaveCtx, opts, voice.VerbLeft)
			return ctx.Err()
		case <-ticker.C:
			if err := s.announce(ctx, opts, voice.VerbJoined); err != nil {
				s.emitError("call", err)
			}
		}
	}
}

// LeaveCall best-effort announces that the local account left a call.
func (s *Session) LeaveCall(ctx context.Context, channelID [32]byte) error {
	return s.announce(ctx, CallOptions{Channel: channelID}, voice.VerbLeft)
}

func (s *Session) announce(ctx context.Context, opts CallOptions, verb string) error {
	identity, broker := "", ""
	if verb == voice.VerbJoined {
		identity, broker = opts.Identity, opts.Broker
	}
	_, err := s.SendPresence(ctx, opts.Channel, verb, identity, broker, s.client.Now())
	return err
}

// CallParticipants returns the fresh, verified call participants for a
// Channel as of now. Identities claimed by more than one author render
// unverified (CORD-07 §4).
func (s *Session) CallParticipants(channelID [32]byte, now wire.Millis) []voice.Participant {
	s.mu.Lock()
	defer s.mu.Unlock()
	tracker := s.presenceTrackerLocked(channelID)
	if tracker == nil {
		return nil
	}
	return tracker.Participants(now)
}

// CallRendezvous resolves which broker this session should converge on for a
// Channel given its own preferred origin and the live presence hints
// (CORD-07 §5).
func (s *Session) CallRendezvous(channelID [32]byte, ownOrigin string, now wire.Millis) (voice.Convergence, error) {
	keys, err := s.VoiceKeys(channelID)
	if err != nil {
		return voice.Convergence{}, err
	}
	s.mu.Lock()
	tracker := s.presenceTrackerLocked(channelID)
	var brokers []string
	if tracker != nil {
		brokers = tracker.Brokers(now)
	}
	s.mu.Unlock()
	return voice.Decide(keys.Signer.PublicKey, ownOrigin, brokers)
}

// SendJoin publishes the local account's Guestbook Join. When bundle is
// non-nil its attribution tag is echoed so per-link counts are possible.
func (s *Session) SendJoin(ctx context.Context, bundle *invite.Bundle, at wire.Millis) error {
	return s.sendJoinLeave(ctx, "join", bundle, at)
}

// SendLeave publishes the local account's Guestbook Leave (CORD-05 §2): the
// account marks itself departed so a fold after post-leave activity does not
// resurrect it as present.
func (s *Session) SendLeave(ctx context.Context, at wire.Millis) error {
	return s.sendJoinLeave(ctx, "leave", nil, at)
}

// sendJoinLeave seals and publishes one Guestbook Join/Leave rumor.
func (s *Session) sendJoinLeave(ctx context.Context, content string, bundle *invite.Bundle, at wire.Millis) error {
	tags := nostr.Tags{wire.MS(at)}
	if bundle != nil {
		if attr := bundle.Attribution(); attr != nil {
			tags = append(tags, attr)
		}
	}
	rumor := nostr.Event{
		Kind:      community.KindJoinLeave,
		PubKey:    s.account,
		CreatedAt: nostr.Timestamp(at / 1000),
		Content:   content,
		Tags:      tags,
	}
	rumor.ID = rumor.GetID()
	keys, err := community.GuestbookKeys(s.access)
	if err != nil {
		return err
	}
	set, err := keys.KeySet()
	if err != nil {
		return err
	}
	if _, err := s.publishBestEffort(ctx, community.PlaneGuestbook, set, rumor, nil); err != nil {
		return err
	}
	s.mu.Lock()
	s.applyGuestbookLocked(rumor)
	s.mu.Unlock()
	return nil
}

// PublishControl seals and sends a caller-built Control Plane edition rumor.
// It fails with community.ErrReadOnly when the session holds no control root.
func (s *Session) PublishControl(ctx context.Context, rumor nostr.Event) (nostr.Event, error) {
	return s.publishControl(ctx, rumor, false)
}

// publishControl is PublishControl with a selectable publish mode: bestEffort
// succeeds as soon as one relay accepts the edition, which genesis uses so one
// unreachable or auth-demanding relay cannot stall or fail a fresh community
// (the edition still reaches every reachable relay).
func (s *Session) publishControl(ctx context.Context, rumor nostr.Event, bestEffort bool) (nostr.Event, error) {
	if rumor.PubKey != s.account {
		return nostr.Event{}, errors.New("client: control rumor author must be the session account")
	}
	keys, err := controlKeys(s.access)
	if err != nil {
		return nostr.Event{}, err
	}
	set, err := keys.KeySet()
	if err != nil {
		return nostr.Event{}, err
	}
	wrap, err := s.publishWith(ctx, community.PlaneControl, set, rumor, nil, bestEffort)
	if err != nil {
		return nostr.Event{}, err
	}
	s.mu.Lock()
	applyErr := s.applyEditionLocked(ctx, rumor, true)
	s.mu.Unlock()
	if applyErr != nil {
		return wrap, applyErr
	}
	// A local grant may have entitled members with no delivery yet; the author
	// is the one session that should send it (CORD-03 §5).
	s.drainAutoBackfill(ctx, s.client.Now())
	return wrap, nil
}

// publish seals a rumor at the plane, sends the wrap, and persists it.
func (s *Session) publish(ctx context.Context, plane community.Plane, set stream.KeySet, rumor nostr.Event, extraTags nostr.Tags) (nostr.Event, error) {
	return s.publishWith(ctx, plane, set, rumor, extraTags, false)
}

// publishBestEffort is publish but succeeds as soon as one relay accepts the
// wrap. Join/Leave are courtesy notices to the community; a single relay that
// rejects the wrap (e.g. one demanding a NIP-42 auth this account cannot
// satisfy) must not block the user from joining or leaving.
func (s *Session) publishBestEffort(ctx context.Context, plane community.Plane, set stream.KeySet, rumor nostr.Event, extraTags nostr.Tags) (nostr.Event, error) {
	return s.publishWith(ctx, plane, set, rumor, extraTags, true)
}

func (s *Session) publishWith(ctx context.Context, plane community.Plane, set stream.KeySet, rumor nostr.Event, extraTags nostr.Tags, bestEffort bool) (nostr.Event, error) {
	if s.client.cfg.Pool == nil {
		return nostr.Event{}, ErrNoPool
	}
	signer, err := s.authorSigner()
	if err != nil {
		return nostr.Event{}, err
	}
	planeStream := community.NewPlaneStreamWithPool(set, plane, s.relays, s.client.cfg.Pool)
	sealKind, err := plane.SealKind()
	if err != nil {
		return nostr.Event{}, err
	}
	wrap, err := planeStream.PublishSigner(ctx, sealKind, rumor, signer, extraTags)
	if err != nil {
		return nostr.Event{}, err
	}
	if bestEffort {
		err = planeStream.SendBestEffort(ctx, wrap)
	} else {
		err = planeStream.Send(ctx, wrap)
	}
	if err != nil {
		return nostr.Event{}, err
	}
	if s.client.cfg.Store != nil {
		if err := s.client.cfg.Store.Put(ctx, store.Event{Scope: s.scope(set.PublicKey), Event: wrap}); err != nil {
			s.emitError("store", err)
		}
	}
	return wrap, nil
}

// Dissolve publishes the owner-signed dissolution tombstone (CORD-02 §9) at
// the dissolved address and seals the session locally. Only the owner may.
func (s *Session) Dissolve(ctx context.Context, at wire.Millis) (nostr.Event, error) {
	ts, err := timestamp(at)
	if err != nil {
		return nostr.Event{}, err
	}
	if s.account != s.access.Identity.Owner {
		return nostr.Event{}, ErrNotStaff
	}
	signer, err := s.authorSigner()
	if err != nil {
		return nostr.Event{}, err
	}
	keys, err := community.DissolvedKeys(s.communityID)
	if err != nil {
		return nostr.Event{}, err
	}
	rumor := community.DissolvedRumor(s.account, s.communityID, ts)
	sealKind, err := community.PlaneControl.SealKind()
	if err != nil {
		return nostr.Event{}, err
	}
	seal, err := giftwrap.BuildSealSigner(ctx, sealKind, rumor, signer, keys.ConvKey)
	if err != nil {
		return nostr.Event{}, err
	}
	group := giftwrap.GroupAdapter(keys.PublicKey, keys.SecretKey, keys.ConvKey)
	wrap, err := giftwrap.WrapSeal(seal, group, nil)
	if err != nil {
		return nostr.Event{}, err
	}
	if err := s.client.publishEvent(ctx, s.relays, wrap); err != nil {
		return nostr.Event{}, err
	}
	s.applyDissolved(stream.Opened{Wrap: wrap, Seal: seal, Rumor: rumor})
	return wrap, nil
}

// --- sync & run --------------------------------------------------------

// SyncResult totals one differential sync pass across a session's planes.
type SyncResult struct {
	Stored int
	Cursor nostr.Timestamp
}

// Sync runs a differential sync for every plane (including the Chat planes),
// then folds the events it stored. It requires a store and a pool.
func (s *Session) Sync(ctx context.Context) (SyncResult, error) {
	return s.sync(ctx, true)
}

// SyncState syncs only the state planes (Control, Guestbook, dissolution, and
// the base-rotation watch), skipping every channel's Chat plane. A full Sync
// over many channels is what makes the single Web worker unresponsive; the
// background sync that runs on opening a community uses this, and Chat is
// fetched per channel on demand via SyncChannel (GUI-27).
func (s *Session) SyncState(ctx context.Context) (SyncResult, error) {
	return s.sync(ctx, false)
}

func (s *Session) sync(ctx context.Context, includeChat bool) (SyncResult, error) {
	if s.client.cfg.Store == nil {
		return SyncResult{}, ErrNoStore
	}
	if s.client.cfg.Pool == nil {
		return SyncResult{}, ErrNoPool
	}
	// A device that was closed across a CORD-06 refounding keeps the outgoing
	// root: live subscriptions only replay rotations newer than the session
	// start, and a sync pass skips the rotation watch scopes. Adopt whatever was
	// missed before deriving scopes, or this pass would refetch a frozen epoch
	// while every current edition and post sits under the new one.
	_, _ = s.catchUpRekeys(ctx)
	scopes, err := s.scopes()
	if err != nil {
		return SyncResult{}, err
	}
	syncer := store.Syncer{
		Store:    s.client.cfg.Store,
		Pool:     s.client.cfg.Pool,
		PageSize: 500,
		// The state planes are complete reads: a short page means the relay is
		// done, so a plane that fits in one page costs one request. Chat stays
		// on the conservative pager (history is cached and trimmed, and a full
		// chat sync is P2-B's concern).
		StopOnShortPage: !includeChat,
	}
	// One filter per plane the pass covers, so the pool can coalesce them into
	// a single request per relay (P1-A) instead of one request per scope.
	var planes []planeScope
	for _, sc := range scopes {
		if sc.rekey || sc.channelRekey {
			// Rotations are adopted, not folded or stored (CORD-06 §2-3).
			continue
		}
		if sc.plane == community.PlaneChat && !includeChat {
			continue
		}
		planes = append(planes, sc)
	}
	batch := make([]store.ScopeFilter, len(planes))
	for i, sc := range planes {
		batch[i] = store.ScopeFilter{Scope: s.scope(sc.address), Filter: filterFor(sc)}
	}

	var total SyncResult
	var runErr error
	results, err := syncer.SyncScopes(ctx, batch, s.relays, nostr.SubscriptionOptions{})
	for _, res := range results {
		total.Stored += res.Stored
		if res.Cursor > total.Cursor {
			total.Cursor = res.Cursor
		}
	}
	if err != nil {
		runErr = err
	}
	// Fold every plane the pass touched, even after a partial failure: the
	// wraps are already stored, and folding is idempotent. foldStored itself
	// returns early when the scope's stored wraps are all folded already.
	for _, sc := range planes {
		if err := s.foldStored(ctx, sc); err != nil {
			if runErr == nil {
				runErr = err
			}
			break
		}
	}
	if runErr == nil {
		// CORD-06 §3: a Refounded community's Control Plane is compacted to its
		// latest state, so seed any head whose genesis we never received.
		s.seedPendingEditions(ctx)
		// CORD-08 §3: purge expired chat ciphertext from the local store.
		if _, err := s.PurgeExpired(ctx); err != nil {
			runErr = err
		} else if _, err := s.TrimChannelHistory(ctx, DefaultChannelHistoryRetention); err != nil {
			// The store is a newest-N cache, not a full mirror (CACHE_TODO.md
			// Phase 2): drop the oldest chat wraps beyond the tail so disk stays
			// bounded. The tail is deep enough that a session's scroll-back is a
			// store read; older history stays reachable through
			// BackfillChannelBefore.
			runErr = err
		} else if err := s.adoptPublicChannels(); err != nil {
			runErr = err
		}
	}
	// A full sync stores chat wraps that foldStored intentionally skips (older
	// than the live-backfill window), so the derived latest-message watermarks,
	// thread counts and reaction tallies can under-report. Drop them all; the
	// next LatestMessageAt/ThreadSummaries/Reactions rescans.
	if includeChat {
		s.mu.Lock()
		s.latest = map[[32]byte]latestMessage{}
		s.reactionBuilt = map[[32]byte]bool{}
		s.threadBuilt = map[[32]byte]bool{}
		s.mu.Unlock()
	}
	// The pass folded every plane Load would fold (Control, Guestbook,
	// dissolution), so mark the session loaded: a later Load (ListMembers,
	// communityInfo, a channel open) then skips re-querying and JSON-decoding
	// the whole stored scope. Without this, every Load after a sync re-read the
	// store and only skipped the already-folded wraps, which on a large
	// community is the expensive part of a warm open.
	if runErr == nil {
		// Persist the fold so a later Load (or a restart) restores it instead
		// of re-folding.
		s.persistFoldSnapshot(ctx, foldStateScopes(scopes))
		s.mu.Lock()
		s.loaded = true
		s.mu.Unlock()
	}
	// Always announce what landed, even after a partial/timed-out pass: the
	// wraps are already stored, and History reads them straight from the store,
	// so the UI must reload. Returning before the event left the timeline stuck
	// on "No messages yet" after a Sync timeout (GUI-27).
	s.client.bus.Publish(SyncEvent{Community: s.communityID, Stored: total.Stored, Cursor: total.Cursor})
	return total, runErr
}

// SyncChannel runs one differential sync for a single channel's Chat plane and
// stores what it fetches, so opening a channel can load its messages even when
// a full-session Sync cannot finish in time (17 scopes on the single Web
// worker, GUI-27). History then reads the stored wraps. Bounded by ctx.
func (s *Session) SyncChannel(ctx context.Context, channelID [32]byte) (SyncResult, error) {
	if s.client.cfg.Store == nil {
		return SyncResult{}, ErrNoStore
	}
	if s.client.cfg.Pool == nil {
		return SyncResult{}, ErrNoPool
	}
	// Adopt rotations missed while the app was closed before deriving the
	// channel's scopes: otherwise this catch-up fetches the outgoing epoch,
	// stores nothing, and leaves the new posts under an address nobody reads
	// (the same failure that once left a channel looking empty).
	_, _ = s.catchUpRekeys(ctx)
	scopes := s.chatScopesFor(channelID)
	if len(scopes) == 0 {
		return SyncResult{}, ErrUnknownChannel
	}
	epoch, _ := s.channelEpochLocked(channelID)
	log.Printf("concord: channel sync start community=%x channel=%x epoch=%d scopes=%d",
		s.communityID, channelID, epoch, len(scopes))
	// The syncer stores wraps directly, and foldStored skips messages older than
	// the backfill window, so drop any cached watermark: the next
	// LatestMessageAt must rescan and see the newly stored history (perf/correctness).
	s.mu.Lock()
	delete(s.latest, channelID)
	s.mu.Unlock()
	// One bounded request (PageSize 0) for the newest page of every retained
	// Chat-Plane scope. After a CORD-06 rotation other members can still post
	// under the outgoing root; syncing only the current address left those wraps
	// on the relay and the channel looking empty (GUI-... Announcements).
	syncer := store.Syncer{Store: s.client.cfg.Store, Pool: s.client.cfg.Pool}
	var out SyncResult
	var foldErr error
	for i, sc := range scopes {
		filter := filterFor(sc)
		filter.Limit = 200
		res, err := syncer.Sync(ctx, s.scope(sc.address), s.relays, filter, nostr.SubscriptionOptions{})
		out.Stored += res.Stored
		if res.Cursor > out.Cursor {
			out.Cursor = res.Cursor
		}
		log.Printf("concord: channel sync scope community=%x channel=%x n=%d address=%s stored=%d cursor=%d err=%v",
			s.communityID, channelID, i, sc.address, res.Stored, res.Cursor, err)
		if err != nil {
			return out, err
		}
		if i == 0 {
			// Newly stored wraps may include replies/reactions older than the
			// live-backfill window that foldStored skips; drop the thread/reaction
			// index markers so the next ThreadSummaries/Reactions rescans.
			if res.Stored > 0 {
				s.mu.Lock()
				delete(s.reactionBuilt, channelID)
				delete(s.threadBuilt, channelID)
				s.mu.Unlock()
			}
			foldErr = s.foldStored(ctx, sc)
		}
	}
	log.Printf("concord: channel sync done community=%x channel=%x stored=%d cursor=%d fold_err=%v",
		s.communityID, channelID, out.Stored, out.Cursor, foldErr)
	return out, foldErr
}

// SyncChannelTimeout bounds an on-demand channel catch-up. It is long enough for
// a slow relay round-trip and short enough to stay under a frontend's read
// timeout.
const SyncChannelTimeout = 10 * time.Second

// SyncChannelAsync starts a one-channel catch-up on a background goroutine and
// returns immediately. It is the companion to a store-first History: the caller
// answers from the stored tail at once, and this pass fills the tail in behind
// it. When the pass finishes it always announces a Sync event — even when it
// stored nothing — so a frontend can clear its "loading" state for a channel
// whose first page was empty and tell it apart from a genuinely empty channel.
// Frontends reload only when Stored > 0, so a stored==0 completion cannot loop.
// The request context's cancellation is dropped (a returned RPC must not abort
// the catch-up) and the pass is bounded by timeout instead.
func (s *Session) SyncChannelAsync(ctx context.Context, channelID [32]byte, timeout time.Duration) {
	if timeout <= 0 {
		timeout = SyncChannelTimeout
	}
	go func() {
		syncCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		defer cancel()
		res, _ := s.SyncChannel(syncCtx, channelID)
		s.client.bus.Publish(SyncEvent{
			Community: s.communityID,
			Channel:   channelID,
			Stored:    res.Stored,
			Cursor:    res.Cursor,
		})
	}()
}

// Load folds the events already persisted for this session, without touching
// relays, so accessors such as Metadata, Members, and ActiveChannels reflect
// local history before a first Sync. It requires a store.
//
// Chat planes are skipped: they carry no state the administrative accessors
// need, and re-folding message history would be needlessly expensive. A
// frontend that wants message history folds it through Sync or Run.
func (s *Session) Load(ctx context.Context) error {
	if s.client.cfg.Store == nil {
		return ErrNoStore
	}
	s.loadMu.Lock()
	defer s.loadMu.Unlock()
	// Once folded, the control/guestbook state is kept current by the ingest
	// paths (ApplyOpened, Sync, and the publish helpers, which all apply
	// locally), so a repeat Load is a no-op. This keeps the frequent rail
	// reloads from re-querying every scope's store (perf).
	s.mu.Lock()
	if s.loaded {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()

	scopes, err := s.scopes()
	if err != nil {
		return err
	}
	stateScopes := foldStateScopes(scopes)
	// Warm path: when the persisted fold matches the stored wraps exactly,
	// restore it instead of re-folding. On the single Web worker the fold is
	// the slow part of an open; the digest is a store scan, not crypto.
	if restored, err := s.restoreFoldSnapshot(ctx, stateScopes); err == nil && restored {
		s.applyStoredAccessDeliveries(ctx, scopes)
		s.seedPendingEditions(ctx)
		if err := s.adoptPublicChannels(); err != nil {
			return err
		}
		s.mu.Lock()
		s.loaded = true
		s.mu.Unlock()
		return nil
	}
	for _, sc := range scopes {
		switch {
		case sc.rekey, sc.channelRekey, sc.access:
			// Rotations and access deliveries are adopted, not folded.
			continue
		case sc.dissolved, sc.plane == community.PlaneControl, sc.plane == community.PlaneGuestbook:
			if err := s.foldStored(ctx, sc); err != nil {
				return err
			}
		}
	}
	s.applyStoredAccessDeliveries(ctx, scopes)
	s.seedPendingEditions(ctx)
	if err := s.adoptPublicChannels(); err != nil {
		return err
	}
	s.persistFoldSnapshot(ctx, stateScopes)
	s.mu.Lock()
	s.loaded = true
	s.mu.Unlock()
	return nil
}

// PurgeExpired physically deletes stored Chat wraps whose NIP-40 expiration
// has passed (CORD-08 §3). It returns the number removed.
func (s *Session) PurgeExpired(ctx context.Context) (int, error) {
	if s.client.cfg.Store == nil {
		return 0, ErrNoStore
	}
	scopes, err := s.scopes()
	if err != nil {
		return 0, err
	}
	now := s.client.cfg.Now()
	pruner, _ := store.Unwrap(s.client.cfg.Store).(store.Pruner)
	removed := 0
	for _, sc := range scopes {
		if sc.plane != community.PlaneChat {
			continue
		}
		scope := s.scope(sc.address)
		// A SQL store deletes the expired rows without decoding them, which
		// keeps a chat scope's whole history out of the Web worker's heap.
		if pruner != nil {
			n, err := pruner.PurgeExpired(ctx, scope, now)
			if err != nil {
				return removed, err
			}
			removed += n
			continue
		}
		events, err := s.client.cfg.Store.Query(ctx, scope, store.Query{})
		if err != nil {
			return removed, err
		}
		for _, wrap := range events {
			if !ephemeral.Expired(wrap, now) {
				continue
			}
			if err := s.client.cfg.Store.Delete(ctx, scope, wrap.ID); err != nil {
				return removed, err
			}
			removed++
		}
	}
	return removed, nil
}

// TrimChannelHistory physically deletes the oldest stored Chat wraps of every
// channel so each scope keeps only its newest keep messages (CACHE_TODO.md
// Phase 2). The store is a newest-N cache rather than a full history mirror;
// older messages stay reachable through BackfillChannelBefore. A keep below 1
// uses DefaultChannelHistoryRetention. It returns the number removed.
func (s *Session) TrimChannelHistory(ctx context.Context, keep int) (int, error) {
	if s.client.cfg.Store == nil {
		return 0, ErrNoStore
	}
	if keep < 1 {
		keep = DefaultChannelHistoryRetention
	}
	scopes, err := s.scopes()
	if err != nil {
		return 0, err
	}
	removed := 0
	pruner, _ := store.Unwrap(s.client.cfg.Store).(store.Pruner)
	for _, sc := range scopes {
		if sc.plane != community.PlaneChat {
			continue
		}
		scope := s.scope(sc.address)
		if pruner != nil {
			n, err := pruner.TrimHistory(ctx, scope, keep)
			if err != nil {
				return removed, err
			}
			removed += n
			continue
		}
		events, err := s.client.cfg.Store.Query(ctx, scope, store.Query{Descending: true})
		if err != nil {
			return removed, err
		}
		if len(events) <= keep {
			continue
		}
		// Wrap created_at is only second-granular, so the store cannot order
		// messages within the same second. Preserve the whole boundary second
		// (keep events with created_at >= the oldest retained wrap's second) so
		// a trim never deletes a message that is newer in milliseconds than one
		// it kept.
		cutoff := events[keep-1].CreatedAt
		for _, wrap := range events {
			if wrap.CreatedAt >= cutoff {
				continue
			}
			if err := s.client.cfg.Store.Delete(ctx, scope, wrap.ID); err != nil {
				return removed, err
			}
			removed++
		}
	}
	return removed, nil
}

// seedPendingEditions folds buffered Control editions that the incremental
// drain in applyEditionLocked could not apply. A Refounding compacts the
// Control Plane into the latest state (CORD-06 §3), so a fresh joiner's
// earliest edition for an entity can be a head with version > 1 whose chain it
// never received, and a genesis (version 1) can cite a grant version the
// compaction trimmed. Both cases are only distinguishable from ordinary
// out-of-order delivery after a full store fold, which is where this runs.
//
// Compacted heads are mutually dependent: a Channel head is authorized by a
// Grant head, whose actor is authorized by a Role head, and so on. The passes
// therefore keep draining until no entity makes progress, retrying with
// compacted authorization when the strict citation cannot resolve. The pass
// bound is the buffered entity count, so a genuinely broken chain terminates.
func (s *Session) seedPendingEditions(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// A refounded community (RootEpoch > 0) may cite trimmed grant versions;
	// only then may a strict failure fall back to the current roster.
	refounded := s.access.RootEpoch > 0
	entities := len(s.editions)
	seeded := false
	for pass := 0; pass <= entities; pass++ {
		progress := false
		seen := 0
		for eid := range s.editions {
			seen++
			if seen%yieldEvery == 0 {
				yieldToRuntime()
			}
			if s.drainEntityLocked(eid, refounded, false) {
				progress = true
			}
		}
		if !progress {
			break
		}
		seeded = true
	}
	// A seeded Role or Grant changes the roster. The incremental path clears
	// the grouped member order in applyEditionLocked, but this pass folds
	// through ApplyEditionCompacted directly; without clearing here a member
	// list already rendered before the seed keeps its stale sections (GUI-69).
	if seeded {
		s.groupedMembers = nil
	}
}

// drainEntityLocked applies whatever contiguous prefix of one entity's
// buffered editions is now resolvable, seeding a first-seen version > 1 head
// directly as a compacted head. It reports whether it made progress. Callers
// hold s.mu.
func (s *Session) drainEntityLocked(eid [32]byte, refounded, live bool) bool {
	buf := s.editions[eid]
	if len(buf) == 0 {
		delete(s.editions, eid)
		return false
	}
	progress := false
	for {
		head, _, hasHead := s.state.Fold.Head(eid)
		next := uint64(1)
		if hasHead {
			next = head.Version + 1
		}
		if pending, ok := buf[next]; ok {
			var retained []nostr.Event
			for _, rumor := range pending {
				if err := s.applyPendingLocked(rumor, refounded, live); err != nil {
					// Keep it buffered: a Role/Grant dependency may seed on a
					// later pass. Stop draining this entity.
					retained = append(retained, rumor)
					break
				}
				// CORD-02 §5: the accepted edition's actor is observably present.
				s.observeAuthorLocked(rumor.PubKey, rumorMillis(rumor), true)
				progress = true
			}
			if len(retained) > 0 {
				buf[next] = retained
				break
			}
			delete(buf, next)
			continue
		}
		// No contiguous next edition. A first-seen head with version > 1 and
		// no genesis is a compacted Control head (CORD-06 §3); seed it.
		if !hasHead {
			if lowest, ok := lowestVersion(buf); ok && lowest > 1 {
				var retained []nostr.Event
				for _, rumor := range buf[lowest] {
					if err := s.state.ApplyEditionCompacted(rumor); err != nil {
						retained = append(retained, rumor)
						break
					}
					// CORD-02 §5: the accepted head's actor is observably present.
					s.observeAuthorLocked(rumor.PubKey, rumorMillis(rumor), true)
					progress = true
				}
				if len(retained) > 0 {
					buf[lowest] = retained
					break
				}
				delete(buf, lowest)
				continue
			}
		}
		break
	}
	if len(buf) == 0 {
		delete(s.editions, eid)
	}
	return progress
}

// applyPendingLocked folds one buffered edition, falling back to compacted
// authorization only for a refounded community whose citation the compaction
// trimmed. Callers hold s.mu.
func (s *Session) applyPendingLocked(rumor nostr.Event, refounded, live bool) error {
	// Snapshot the views this edition may change before it lands, then warn
	// for any member who lost VIEW_CHANNEL: a permission edit cannot take back
	// a key already delivered (CORD-03 §2).
	before := s.editionViewsLocked(rumor)
	err := s.state.ApplyEdition(rumor)
	if err == nil {
		s.noteLostViewsLocked(before)
		if live {
			s.noteGainedViewsLocked(before, rumor.PubKey)
		}
		return nil
	}
	if !refounded {
		return err
	}
	if cerr := s.state.ApplyEditionCompacted(rumor); cerr == nil {
		s.noteLostViewsLocked(before)
		if live {
			s.noteGainedViewsLocked(before, rumor.PubKey)
		}
		return nil
	}
	return err
}

// lowestVersion returns the smallest version buffered for an entity.
func lowestVersion(buf map[uint64][]nostr.Event) (uint64, bool) {
	var lowest uint64
	found := false
	for version := range buf {
		if !found || version < lowest {
			lowest = version
			found = true
		}
	}
	return lowest, found
}

// foldStored reopens and applies every stored wrap for one scope in
// ascending time order.
//
// Wraps whose decrypted rumor was already persisted by a previous session
// are folded straight from the store's rumor cache, skipping the NIP-44
// open that dominates a warm load (PERFORMANCE_TODO P0-B). The cache is a
// local optimization: it only ever holds rumors that were opened and
// verified once. Chat wraps are cached per event by applyOpened; this fold
// batch-caches the other planes' fresh rumors (every 256) as it opens
// them, so a warm fold after an upgrade migrates them into the store
// column once and never pays the open again. (An earlier per-scope blob
// cache held the same rumors in one decoded map; it materialized the
// whole scope's rumors on every fold, so it was retired in favor of the
// streamed store column.)
func (s *Session) foldStored(ctx context.Context, sc planeScope) error {
	// A sync pass folds every plane it covers, so this runs often. Reading the
	// scope's ids (one column, no decode) and comparing them with the folded set
	// is far cheaper than reading, decoding and opening every stored event; a
	// routine sync with nothing new used to pay the full read.
	ids, err := s.client.cfg.Store.IDs(ctx, s.scope(sc.address), store.Query{})
	if err != nil {
		return err
	}
	pending := false
	s.mu.Lock()
	for _, id := range ids {
		if _, ok := s.folded[id]; !ok {
			pending = true
			break
		}
	}
	s.mu.Unlock()
	if !pending {
		return nil
	}
	channel := [32]byte{}
	if sc.hasChannel {
		channel = sc.channel
	}
	// Drop the retired per-scope opened-rumor blob for state planes, if an
	// older build left one behind: its rumors re-open once here and land in
	// the store column via the batch below.
	if sc.plane == community.PlaneControl || sc.plane == community.PlaneGuestbook {
		_ = s.client.cfg.Store.DeleteBlob(ctx, "concord/opened/"+hex.EncodeToString(s.communityID[:])+"/"+sc.address.Hex())
	}
	// Stream the scope instead of reading every stored wrap into memory
	// first: the fold applies one wrap at a time anyway, and the
	// whole-scope slice was the Load/Sync peak on the Web worker.
	processed := 0
	var fresh []store.Rumor
	flush := func() {
		if len(fresh) == 0 {
			return
		}
		if err := s.client.cfg.Store.PutRumors(ctx, fresh...); err != nil {
			s.emitError("store", err)
		}
		fresh = fresh[:0]
	}
	err = s.streamStoredOpened(ctx, sc, store.Query{}, func(ev store.OpenedEvent) error {
		wrap := ev.Event
		// Skip wraps already folded into state, so a repeated Load/Sync does
		// not pay to decrypt and verify the whole persisted history again.
		if s.isFolded(wrap.ID) {
			return nil
		}
		// Old chat is history: it is read straight from the store by History
		// and never needs folding, so skip it before the (expensive) decrypt.
		// Control/Guestbook are always folded, since they carry state (GUI-27).
		if sc.plane == community.PlaneChat &&
			wire.Millis(int64(wrap.CreatedAt)*1000) < s.liveSince-backfillSlack {
			return nil
		}
		processed++
		if processed%yieldEvery == 0 {
			yieldToRuntime()
		}
		var opened stream.Opened
		if ev.HasRumor {
			opened = stream.Opened{Wrap: wrap, Rumor: ev.Rumor}
		}
		if opened.Rumor.ID == (nostr.ID{}) {
			var err error
			opened, err = sc.openStored(wrap)
			if err != nil {
				return nil
			}
			// Chat rumors are cached per event by applyOpened; batch the
			// other planes' here (one PutRumors per rumorFlushBatch).
			if sc.plane != community.PlaneChat {
				fresh = append(fresh, store.Rumor{
					Scope: s.scope(sc.address),
					ID:    wrap.ID,
					Event: opened.Rumor,
				})
				if len(fresh) >= rumorFlushBatch {
					flush()
				}
			}
		}
		if sc.dissolved {
			s.applyDissolved(opened)
			s.markFolded(wrap.ID)
			return nil
		}
		return s.applyOpened(ctx, sc.plane, channel, opened, false)
	})
	flush()
	if err != nil {
		return err
	}
	return nil
}

// isFolded reports whether a wrap id has already been folded into state.
func (s *Session) isFolded(id nostr.ID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.folded[id]
	return ok
}

// cachedChatScope returns a channel's previously derived Chat Plane scope.
func (s *Session) cachedChatScope(id [32]byte) (planeScope, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sc, ok := s.chatScopes[id]
	return sc, ok
}

// chatScopeFor returns a channel's Chat Plane scope, deriving and caching its
// key material on first use. Key derivation is an ECDH per channel, so callers
// that touch many channels (or the same one repeatedly) must go through this
// rather than rebuilding the scope each time.
func (s *Session) chatScopeFor(channelID [32]byte) (planeScope, bool) {
	if sc, ok := s.cachedChatScope(channelID); ok {
		return sc, true
	}
	s.mu.Lock()
	ch, ok := s.channels[channelID]
	s.mu.Unlock()
	if !ok {
		return planeScope{}, false
	}
	chat, err := community.ChatKeys(s.access, ch)
	if err != nil {
		return planeScope{}, false
	}
	sc := planeScope{plane: community.PlaneChat, channel: channelID, hasChannel: true, address: chat.Address, keys: chat.ReadView()}
	s.mu.Lock()
	if s.chatScopes == nil {
		s.chatScopes = map[[32]byte]planeScope{}
	}
	s.chatScopes[channelID] = sc
	s.mu.Unlock()
	return sc, true
}

// maxChatPastEpochs caps how many superseded Chat Plane scopes a channel keeps,
// bounding the history a rekeyed channel can read.
const maxChatPastEpochs = 16

// chatScopeForChannel derives a channel's Chat Plane scope for an explicit
// access/channel pair, used for epochs the session has already advanced past.
func chatScopeForChannel(access community.Access, ch community.Channel) (planeScope, bool) {
	chat, err := community.ChatKeys(access, ch)
	if err != nil {
		return planeScope{}, false
	}
	return planeScope{plane: community.PlaneChat, channel: ch.ID, hasChannel: true, address: chat.Address, keys: chat.ReadView()}, true
}

// rememberChatScopeLocked records a superseded Chat Plane scope so history
// under it stays reachable. Callers hold s.mu. Scopes are deduplicated by
// address and capped newest-first.
func (s *Session) rememberChatScopeLocked(id [32]byte, sc planeScope) {
	if sc.address == nostr.ZeroPK {
		return
	}
	if s.chatPast == nil {
		s.chatPast = map[[32]byte][]planeScope{}
	}
	past := s.chatPast[id]
	for _, existing := range past {
		if existing.address == sc.address {
			return
		}
	}
	past = append([]planeScope{sc}, past...)
	if len(past) > maxChatPastEpochs {
		past = past[:maxChatPastEpochs]
	}
	s.chatPast[id] = past
}

// writerAddresses returns every writer address named by a restricted
// Channel's Writers ledger, live or retired, deduplicated.
func (s *Session) writerAddresses(channelID [32]byte) []nostr.PubKey {
	s.mu.Lock()
	ledger, has := s.state.Writers[channelID]
	s.mu.Unlock()
	if !has {
		return nil
	}
	seen := map[nostr.PubKey]bool{}
	out := make([]nostr.PubKey, 0, len(ledger.Ledger)+len(ledger.Retired))
	add := func(addr [32]byte) {
		pk := nostr.PubKey(addr)
		if pk == (nostr.PubKey{}) || seen[pk] {
			return
		}
		seen[pk] = true
		out = append(out, pk)
	}
	for _, entry := range ledger.Ledger {
		if entry.Kind == "writer" {
			add(entry.Writer)
		}
	}
	for _, retired := range ledger.Retired {
		add(retired.Writer)
	}
	return out
}

// writerChatScopesFor returns one Chat Plane scope per writer address, with
// every read epoch's conversation key attached (CORD-03 §1: a writer epoch can
// outlive a rekey, and its wraps are encrypted to whichever read key was live).
func (s *Session) writerChatScopesFor(channelID [32]byte, reads []planeScope) []planeScope {
	if len(reads) == 0 {
		return nil
	}
	addresses := s.writerAddresses(channelID)
	if len(addresses) == 0 {
		return nil
	}
	out := make([]planeScope, 0, len(addresses))
	for _, addr := range addresses {
		primary := stream.KeySet{PublicKey: addr, ConvKey: reads[0].keys.ConvKey}
		var alts []stream.KeySet
		for _, read := range reads[1:] {
			alts = append(alts, stream.KeySet{PublicKey: addr, ConvKey: read.keys.ConvKey})
		}
		out = append(out, planeScope{
			plane: community.PlaneChat, channel: channelID, hasChannel: true,
			address: addr, keys: primary, altKeys: alts,
		})
	}
	return out
}

// writerChatScopes returns the Chat Plane scopes of a write-restricted
// channel's writer addresses using the current read key (the live path).
// CORD-03 §1 wraps posts at the writer address but encrypts them to the
// channel's read key, and giftwrap.OpenWrap checks the wrap author against the
// scope address — so a reader must open those wraps with a key set whose
// address is the writer address and whose conv key is the channel's read conv
// key. Without these scopes every restricted-channel post is stored under an
// address nobody reads.
func (s *Session) writerChatScopes(channelID [32]byte) []planeScope {
	read, ok := s.chatScopeFor(channelID)
	if !ok {
		return nil
	}
	return s.writerChatScopesFor(channelID, []planeScope{read})
}

// chatScopesFor returns a channel's Chat Plane scopes newest first: the live
// scope then every retained superseded scope, followed by the writer-address
// scopes of a restricted channel. History reads and backfill use it so a
// CORD-06 rekey/refound does not hide older messages.
func (s *Session) chatScopesFor(channelID [32]byte) []planeScope {
	// One scope per address; extra conversation keys for the same address ride
	// in altKeys so store queries do not duplicate the scope.
	byAddr := map[nostr.PubKey]int{}
	var reads []planeScope
	addRead := func(sc planeScope) {
		if sc.address == nostr.ZeroPK {
			return
		}
		if i, ok := byAddr[sc.address]; ok {
			if sc.keys.ConvKey != reads[i].keys.ConvKey && len(reads[i].altKeys) == 0 {
				reads[i].altKeys = append(reads[i].altKeys, stream.KeySet{PublicKey: sc.address, ConvKey: sc.keys.ConvKey})
			} else if sc.keys.ConvKey != reads[i].keys.ConvKey {
				dup := false
				for _, k := range reads[i].altKeys {
					if k.ConvKey == sc.keys.ConvKey {
						dup = true
						break
					}
				}
				if !dup {
					reads[i].altKeys = append(reads[i].altKeys, stream.KeySet{PublicKey: sc.address, ConvKey: sc.keys.ConvKey})
				}
			}
			return
		}
		byAddr[sc.address] = len(reads)
		reads = append(reads, sc)
	}
	if sc, ok := s.chatScopeFor(channelID); ok {
		addRead(sc)
	}
	s.mu.Lock()
	past := append([]planeScope(nil), s.chatPast[channelID]...)
	meta, hasMeta := s.state.Channel[channelID]
	s.mu.Unlock()
	for _, sc := range past {
		addRead(sc)
	}
	if hasMeta {
		for _, plane := range community.PublishedHistory(meta) {
			addRead(planeScope{
				plane: community.PlaneChat, channel: channelID, hasChannel: true,
				address: plane.Address,
				keys:    stream.KeySet{PublicKey: plane.Address, ConvKey: plane.ConvKey},
			})
		}
	}
	out := append([]planeScope(nil), reads...)
	// Writer addresses are read under every base read key; merge any address
	// that already appeared in reads.
	for _, sc := range s.writerChatScopesFor(channelID, reads) {
		if i, ok := byAddr[sc.address]; ok {
			out[i].altKeys = append(out[i].altKeys, sc.keys)
			if len(sc.altKeys) > 0 {
				out[i].altKeys = append(out[i].altKeys, sc.altKeys...)
			}
			continue
		}
		byAddr[sc.address] = len(out)
		out = append(out, sc)
	}
	return out
}

// sameChannel reports whether two channel entries describe the same key/epoch
// (so no Chat Plane scope changed).
func sameChannel(a, b community.Channel) bool {
	if a.Private != b.Private || a.Epoch != b.Epoch {
		return false
	}
	switch {
	case a.Key == nil && b.Key == nil:
		return true
	case a.Key == nil || b.Key == nil:
		return false
	default:
		return *a.Key == *b.Key
	}
}

// markFolded records a wrap id as folded. It is used by the dissolution plane,
// which applies outside ApplyOpened.
func (s *Session) markFolded(id nostr.ID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.folded[id] = struct{}{}
}

// Run subscribes to every plane and folds incoming events until ctx is
// cancelled or the session is closed. It may be started once per session.
//
// Relay subscriptions end on their own when every relay answers CLOSED (a rate
// limit, an expired subscription, or a relay that rejects the filter on
// restart). Run does not treat that as the end of live delivery: it rebuilds the
// subscription set, backing off while attempts keep ending early so a relay that
// CLOSEs every REQ is not hammered. Without the rebuild a long-lived frontend
// silently stopped receiving messages for a community (no new unread, no
// timeline updates) until the user reopened it.
func (s *Session) Run(ctx context.Context) error {
	if s.client.cfg.Pool == nil {
		return ErrNoPool
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrClosed
	}
	if s.running {
		s.mu.Unlock()
		return errors.New("client: session is already running")
	}
	s.running = true
	s.cancel = cancel
	s.mu.Unlock()

	// A held message becomes due without any new relay traffic; re-judge it
	// on a tick so it is shown as if it arrived at its own time (CORD-03 §3).
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.drainHeldMessages()
			}
		}
	}()

	// A refounding published while the app was closed is older than every live
	// Since, so the subscriptions below can never replay it. Adopt it (and any
	// channel rotations) once before subscribing, then refill the fold the
	// adoption reset: roles, metadata and channel definitions live in the new
	// epoch's Control Plane, which a live subscription will not re-read from the
	// past. This is the cold-start repair for a member who was offline across a
	// refounding; while online, the rekey scopes below adopt rotations live.
	if n, _ := s.catchUpRekeys(ctx); n > 0 || s.takeRekeyAdoption() {
		stateCtx, stateCancel := context.WithTimeout(ctx, runCatchUpSyncTimeout)
		_, syncErr := s.sync(stateCtx, false)
		timedOut := stateCtx.Err() != nil
		stateCancel()
		if syncErr != nil && !timedOut && ctx.Err() == nil {
			s.emitError("epoch-catchup-sync", syncErr)
		}
	}

	// retryDelay spaces out resubscribes. It starts at the floor and doubles
	// while attempts keep ending early, so a relay set that CLOSEs every
	// subscription costs at most one REQ set per ceiling instead of a hot loop.
	retryDelay := runResubscribeMinDelay
	for {
		s.mu.Lock()
		closed := s.closed
		s.mu.Unlock()
		if closed {
			s.finishRun()
			return ErrClosed
		}
		started := time.Now()
		// Adopt any channel folded since the last pass, then (re)subscribe to
		// the full scope set. Recomputing here lets a channel learned mid-run
		// get its Chat Plane subscription (CORD-07 presence lives there).
		if err := s.adoptPublicChannels(); err != nil {
			s.finishRun()
			return err
		}
		scopes, err := s.scopes()
		if err != nil {
			s.finishRun()
			return err
		}
		subCtx, cancel := context.WithCancel(ctx)
		groups := s.liveGroups(ctx, scopes)
		var wg sync.WaitGroup
		wg.Add(len(groups))
		for _, g := range groups {
			go func(g *liveGroup) {
				defer wg.Done()
				s.subscribeGroup(subCtx, g)
				// A subscription that ends while subCtx is still live ended on
				// its own: every relay answered CLOSED for the planes it
				// carried. Wake Run to rebuild the whole set; leaving it to end
				// silently would stop live updates for just those planes, which
				// the user experiences as a channel that never gains unread
				// again.
				if subCtx.Err() == nil {
					select {
					case s.runPlaneEnd <- struct{}{}:
					default:
					}
				}
			}(g)
		}
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()

		// A state-change wake (a channel or relay adopted) rebuilds at once; a
		// subscription set that ended on its own is spaced out by the backoff.
		throttle := false
		select {
		case <-ctx.Done():
			cancel()
			<-done
			s.finishRun()
			return ctx.Err()
		case <-s.runWake:
			cancel()
			<-done
		case <-s.runPlaneEnd:
			cancel()
			<-done
			throttle = true
		case <-done:
			cancel()
			throttle = true
		}
		// A settling goroutine may have queued a nudge as it ended; this pass
		// rebuilds the same scope set anyway, so drop it rather than loop twice.
		select {
		case <-s.runWake:
		default:
		}
		select {
		case <-s.runPlaneEnd:
		default:
		}
		lasted := time.Since(started)
		if throttle && lasted < runResubscribeHealthyAfter {
			if !waitRunRetry(ctx, retryDelay) {
				s.finishRun()
				return ctx.Err()
			}
		}
		retryDelay = nextRunResubscribeDelay(retryDelay, lasted)
	}
}

// Resubscribe pacing for Run. The floor keeps a state change (a newly adopted
// relay or channel) responsive, and the ceiling bounds the traffic a relay set
// that rejects every subscription causes.
const (
	runResubscribeMinDelay = time.Second
	runResubscribeMaxDelay = 30 * time.Second
	// runResubscribeHealthyAfter is how long a subscription set must have
	// survived to be considered healthy, resetting the backoff.
	runResubscribeHealthyAfter = 30 * time.Second
	// runCatchUpSyncTimeout bounds the state sync that refills the fold after
	// Run adopted a rotation missed while the app was closed.
	runCatchUpSyncTimeout = 20 * time.Second
)

// nextRunResubscribeDelay returns the wait before the next resubscribe: the
// floor after an attempt that stayed up long enough to be healthy, otherwise
// double the previous wait up to the ceiling.
func nextRunResubscribeDelay(delay, lasted time.Duration) time.Duration {
	if lasted >= runResubscribeHealthyAfter {
		return runResubscribeMinDelay
	}
	next := delay * 2
	if next > runResubscribeMaxDelay || next <= 0 {
		return runResubscribeMaxDelay
	}
	return next
}

// waitRunRetry sleeps for d, reporting false when ctx ended first.
func waitRunRetry(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// liveSinceForScope returns the `since` a live subscription should start from
// for one plane.
//
// Control, Guestbook, and Chat resume from the persisted differential-sync
// cursor instead of re-downloading and re-decrypting the whole plane on
// every open (perf): the cursor is the point the Syncer has completely
// synced past, so everything at or below it is already stored and needs no
// backfill. A zero cursor means no complete pass has run yet, so the
// subscription stays live-only (session-start floor) and the initial sync
// owns the full fetch rather than both transports downloading the plane.
func (s *Session) liveSinceForScope(ctx context.Context, sc planeScope) nostr.Timestamp {
	switch sc.plane {
	case community.PlaneControl, community.PlaneGuestbook:
		if since, ok := s.cursorSince(ctx, sc); ok {
			return since
		}
		return liveOnlySince(s.liveSince)
	case community.PlaneChat:
		// Chat resumes from the sync cursor too when one exists: a channel
		// sync stores the newest page and advances the cursor, so starting
		// the live subscription at the session-start floor instead made
		// every resubscribe (each state change wakes Run) replay the whole
		// session's chat traffic from the relays — parse churn on the Web
		// worker for wraps the folded check then drops. The overlap window
		// covers wraps published while the sync was in flight; anything
		// older is history the store already serves. Scopes never synced
		// keep the session-start floor.
		if since, ok := s.cursorSince(ctx, sc); ok {
			return since
		}
		return liveOnlySince(s.liveSince)
	default:
		return liveOnlySince(s.liveSince)
	}
}

// cursorSince returns the live-subscription start for a scope with a sync
// cursor: the cursor minus the sync overlap (full replay when the cursor is
// inside the overlap). ok is false when no usable cursor exists.
func (s *Session) cursorSince(ctx context.Context, sc planeScope) (nostr.Timestamp, bool) {
	if s.client.cfg.Store == nil {
		return 0, false
	}
	cursor, err := s.client.cfg.Store.Cursor(ctx, s.scope(sc.address))
	if err != nil || cursor == 0 {
		return 0, false
	}
	overlap := nostr.Timestamp(store.DefaultOverlap / time.Second)
	if cursor > overlap {
		return cursor - overlap, true
	}
	return 0, true
}

// liveOnlySince is the session-start floor for a live-only subscription: now
// minus the backfill slack, or 0 when the session just started.
func liveOnlySince(liveSince wire.Millis) nostr.Timestamp {
	if cutoff := int64(liveSince) - int64(backfillSlack); cutoff > 0 {
		return nostr.Timestamp(cutoff / 1000)
	}
	return 0
}

// liveGroup is a set of plane scopes served by one live subscription. The
// scopes in a group share a wrap-kind set, so a single REQ whose Authors is the
// union of their addresses covers them all; each wrap is demuxed back to the
// scope(s) belonging to the address it was wrapped at.
type liveGroup struct {
	kinds   []nostr.Kind
	since   nostr.Timestamp
	authors []nostr.PubKey
	scopes  map[nostr.PubKey][]planeScope
}

// liveGroups folds a session's scopes into as few live subscriptions as the
// wrap kinds allow. Every scope subscribes with {kinds:[1059], authors:<one
// address>}, so scopes that differ only by address merge into one REQ: a
// community with N channels costs two live subscriptions per relay (state
// planes and chat) instead of several per channel, and a restricted channel no
// longer adds one per writer.
//
// The merged Since is the earliest in the group, so merging cannot introduce a
// gap; the extra replay it can cause is dropped before decryption by the folded
// check in subscribeGroup.
func (s *Session) liveGroups(ctx context.Context, scopes []planeScope) []*liveGroup {
	// Keyed on whether the group carries ephemeral wraps; that is the only
	// filter difference between scopes today.
	byKinds := make(map[bool]*liveGroup, 2)
	groups := make([]*liveGroup, 0, 2)
	for _, sc := range scopes {
		chat := sc.plane == community.PlaneChat
		since := s.liveSinceForScope(ctx, sc)
		g := byKinds[chat]
		if g == nil {
			kinds := []nostr.Kind{nostr.KindGiftWrap}
			if chat {
				// Chat also carries ephemeral wraps (CORD-08).
				kinds = append(kinds, giftwrap.KindEphemeralWrap)
			}
			g = &liveGroup{
				kinds:  kinds,
				since:  since,
				scopes: make(map[nostr.PubKey][]planeScope),
			}
			byKinds[chat] = g
			groups = append(groups, g)
		} else if since == 0 || (g.since != 0 && since < g.since) {
			// Zero means "no lower bound", so it always wins; otherwise the
			// oldest bound keeps every scope in the group gap-free.
			g.since = since
		}
		if _, seen := g.scopes[sc.address]; !seen {
			g.authors = append(g.authors, sc.address)
		}
		g.scopes[sc.address] = append(g.scopes[sc.address], sc)
	}
	return groups
}

// subscribeGroup serves one live group: a single subscription over the group's
// addresses, with each wrap applied to the scope(s) it was wrapped for.
func (s *Session) subscribeGroup(ctx context.Context, g *liveGroup) {
	raw := make(chan nostr.Event)
	go func() {
		defer close(raw)
		_ = stream.SubscribeAddressesRawKinds(ctx, s.client.cfg.Pool, s.Relays(),
			g.kinds, g.authors, g.since, raw)
	}()
	// applied counts events handled on this subscription so a large relay
	// backfill periodically yields to the Web worker's event loop; otherwise
	// the decrypt/apply loop starves queued RPCs (GUI-27).
	applied := 0
	for wrap := range raw {
		applied++
		if applied%yieldEvery == 0 {
			yieldToRuntime()
		}
		// A relay may ignore the authors filter, and one subscription now
		// covers several scopes, so a wrap with no matching address is normal
		// and is dropped without attempting a decrypt.
		for _, sc := range g.scopes[wrap.PubKey] {
			// Drop wraps already folded into state before opening them: opening
			// is a NIP-44 decrypt plus a seal verify, which for an external
			// (NIP-07) signer is a round-trip to the browser extension. A relay
			// backfill redelivers wraps a previous session already folded, so
			// this is the difference between a warm open costing a handful of
			// decrypts and one per stored wrap (R1).
			if s.isFolded(wrap.ID) {
				continue
			}
			opened, err := sc.open(wrap)
			if err != nil {
				continue
			}
			channel := [32]byte{}
			if sc.hasChannel {
				channel = sc.channel
			}
			if s.applyOpenedLive(ctx, sc, channel, opened) {
				return
			}
		}
	}
}

// applyOpenedLive routes one opened stream event to its plane and reports
// whether the subscription should stop (the session closed).
func (s *Session) applyOpenedLive(ctx context.Context, sc planeScope, channel [32]byte, opened stream.Opened) (stop bool) {
	if sc.dissolved {
		s.applyDissolved(opened)
		return false
	}
	if sc.rekey {
		// A channel rekey is sealed under the prior root, so it becomes
		// unreadable the moment the base rotation is adopted. Adopt every
		// held channel's rotation first (CORD-06 §3).
		s.mu.Lock()
		nextBase := s.access.RootEpoch + 1
		s.mu.Unlock()
		header, _, parseErr := community.ParseRekeyRumor(opened.Rumor)
		if parseErr != nil {
			log.Printf("concord: live rekey parse failed community=%x: %v", s.communityID, parseErr)
		} else if header.ScopeID != community.BaseScopeID {
			log.Printf("concord: live rekey non-base scope community=%x scope=%x epoch=%d->%d",
				s.communityID, header.ScopeID, header.PrevEpoch, header.NewEpoch)
		} else {
			log.Printf("concord: live base rekey community=%x epoch=%d->%d next=%d",
				s.communityID, header.PrevEpoch, header.NewEpoch, nextBase)
			if header.NewEpoch == nextBase {
				n, err := s.AdoptChannelRekeys(ctx)
				log.Printf("concord: live pre-base channel rekeys community=%x advanced=%d err=%v", s.communityID, n, err)
				if err != nil {
					s.emitError("channel-rekey", err)
				}
			}
		}
		adopted, err := s.adoptBaseRekeyOpened(ctx, opened)
		log.Printf("concord: live base rekey adopt community=%x adopted=%t err=%v", s.communityID, adopted, err)
		if err != nil {
			s.emitError("rekey", err)
		}
		return false
	}
	if sc.channelRekey {
		s.mu.Lock()
		ch, held := s.channels[sc.channel]
		s.mu.Unlock()
		if held && ch.Private && ch.Key != nil {
			ok, err := s.adoptChannelRekey(ctx, ch, s.channelRekeyRoot())
			log.Printf("concord: live channel rekey community=%x channel=%x epoch=%d->%d adopted=%t err=%v",
				s.communityID, ch.ID, ch.Epoch, ch.Epoch+1, ok, err)
			if err != nil {
				s.emitError("channel-rekey", err)
			}
		} else {
			log.Printf("concord: live channel rekey dropped community=%x channel=%x held=%t",
				s.communityID, sc.channel, held)
		}
		return false
	}
	if sc.access {
		s.applyAccessDeliveryOpened(ctx, sc.channel, opened)
		return false
	}
	if err := s.ApplyOpened(ctx, sc.plane, channel, opened); err != nil {
		if errors.Is(err, ErrClosed) {
			return true
		}
		s.emitError("apply", err)
	}
	return false
}

func (s *Session) finishRun() {
	s.mu.Lock()
	s.running = false
	s.cancel = nil
	s.mu.Unlock()
}

func filterFor(sc planeScope) nostr.Filter {
	filter := nostr.Filter{Kinds: []nostr.Kind{nostr.KindGiftWrap}}
	if sc.address != nostr.ZeroPK {
		filter.Authors = []nostr.PubKey{sc.address}
	}
	return filter
}

// RoleMentions resolves which Roles in a chat rumor actually notify a
// reader (CORD-04 §8): text binding, standing Role, membership, mentionable
// or MENTION_EVERYONE, and a non-banned author. The GUI uses it to render a
// ping rather than plain @text. Callers hold no lock on entry.
func (s *Session) RoleMentions(rumor nostr.Event, reader nostr.PubKey) []community.RoleMention {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.RoleMentions(rumor, reader)
}

// MentionsEveryone reports whether a chat rumor carries an effective
// @everyone ping (CORD-04 §3): the text names @everyone and the author holds
// MENTION_EVERYONE server-wide (the owner always does). Callers hold no lock
// on entry.
func (s *Session) MentionsEveryone(rumor nostr.Event) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.MentionsEveryone(rumor)
}

// CanAct reports whether actor may apply one permission bit to target: the bit
// must be held server-wide and the actor must strictly outrank the target
// (CORD-04 §3). The owner is exempt. Frontends use it to hide moderation
// actions the engine would reject; every write still re-checks.
func (s *Session) CanAct(actor, target nostr.PubKey, bit uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Roster.CanAct(actor, target, bit)
}

// CanModerate implements voice.DirectiveAuthority (CORD-07 §7): a directive
// needs the same bit and strict outrank as any other moderation action.
func (s *Session) CanModerate(actor, target nostr.PubKey, bit uint64) bool {
	return s.CanAct(actor, target, bit)
}

// applyDirectiveLocked judges one voice directive and updates the call's
// moderation state. Callers hold s.mu.
func (s *Session) applyDirectiveLocked(channelID [32]byte, rumor nostr.Event) {
	d, err := voice.ParseDirective(rumor)
	if err != nil {
		return // malformed realtime traffic is dropped silently
	}
	epoch, ok := s.channelEpochLocked(channelID)
	if !ok || d.Channel != channelID || d.Epoch != epoch {
		return
	}
	tracker := s.presenceTrackerLocked(channelID)
	if tracker == nil {
		return
	}
	tracker.ObserveDirective(d, s.client.Now(), s)
	s.client.bus.Publish(DirectiveEvent{
		Community: s.communityID, Channel: channelID,
		Author: d.Author, Target: d.Target, Verb: d.Verb, To: d.To, At: d.At,
	})
}

// DirectiveState reports the standing orders on a target in this call
// (muted, deafened, move destination, disconnect).
func (s *Session) DirectiveState(channelID [32]byte, target nostr.PubKey) (bool, bool, *[32]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tracker := s.presence[channelID]
	if tracker == nil {
		return false, false, nil, false
	}
	return tracker.DirectiveFor(target)
}

// SendDirective publishes an ephemeral voice directive (CORD-07 §7) on the
// Channel's Chat Plane and applies it locally.
func (s *Session) SendDirective(ctx context.Context, channelID [32]byte, target nostr.PubKey, verb string, to *[32]byte, at wire.Millis) (nostr.Event, error) {
	s.mu.Lock()
	ch, ok := s.channels[channelID]
	epoch := uint64(0)
	if ok {
		epoch = ch.Epoch
		if !ch.Private {
			epoch = s.access.RootEpoch
		}
	}
	s.mu.Unlock()
	if !ok {
		return nostr.Event{}, ErrUnknownChannel
	}
	keys, err := community.ChatKeys(s.access, ch)
	if err != nil {
		return nostr.Event{}, err
	}
	set, err := keys.KeySet()
	if err != nil {
		return nostr.Event{}, err
	}
	rumor, err := voice.DirectiveRumor(s.account, channelID, epoch, target, verb, to, at)
	if err != nil {
		return nostr.Event{}, err
	}
	expiresAt := nostr.Timestamp(at/1000 + wire.Millis(voice.StaleAfter/time.Second))
	wrap, err := s.publishEphemeral(ctx, community.PlaneChat, set, rumor, expiresAt)
	if err != nil {
		return nostr.Event{}, err
	}
	s.mu.Lock()
	s.applyDirectiveLocked(channelID, rumor)
	s.mu.Unlock()
	return wrap, nil
}

// holdMessageLocked buffers one future-dated message until its time.
func (s *Session) holdMessageLocked(channelID [32]byte, rumor nostr.Event, wrapAuthor nostr.PubKey, due wire.Millis) {
	if _, ok := s.heldMessages[rumor.ID]; ok {
		return // the first relay copy already holds it
	}
	s.heldMessages[rumor.ID] = heldMessage{channel: channelID, rumor: rumor, wrapAuthor: wrapAuthor, due: due}
}

// drainHeldMessages re-applies messages whose time has arrived. Held messages
// are not marked seen until they actually land, so a re-fetch before then
// cannot duplicate them; after the drain they take the normal ingest path.
func (s *Session) drainHeldMessages() {
	s.mu.Lock()
	now := s.client.Now()
	var due []heldMessage
	for id, held := range s.heldMessages {
		if held.due <= now {
			due = append(due, held)
			delete(s.heldMessages, id)
		}
	}
	s.mu.Unlock()
	sort.Slice(due, func(i, j int) bool { return due[i].due < due[j].due })
	for _, held := range due {
		s.applyChatFromWrapLocked(held.channel, held.rumor, held.wrapAuthor)
	}
}

// CanInChannel reports whether a member holds all the given bits in a
// Channel, using the folded ACLs (CORD-04 §8).
func (s *Session) CanInChannel(member nostr.PubKey, channelID [32]byte, bits uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.CanInChannel(member, channelID, bits)
}

// ChannelPermissions returns a member's effective permission bits in a
// Channel (CORD-04 §8): the server-wide standing with the @everyone, Role and
// member overwrites applied. Frontends use it to hide per-channel actions the
// engine would reject; every write still re-checks.
//
// Before Roles v2 (CORD-04 §2) a Community has no @everyone standing or
// per-channel overwrite, so an ordinary member's bitmap is zero even though
// the engine lets them read and post. Report the unrestricted legacy behaviour
// in that case: a zero mask means "no Role grants it", not "denied", and
// gating on it hid every channel and composer action from legacy members.
func (s *Session) ChannelPermissions(member nostr.PubKey, channelID [32]byte) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.state.Roster.RolesV2Active() {
		return ^uint64(0)
	}
	return s.state.ChannelPermissions(member, channelID)
}

// ApplyChannelDelivery adopts a CORD-03 §5 access-plane key delivery for a
// Private Channel this account is entitled to read. The delivery advances no
// epoch and removes nobody (CORD-06 §1); it only fills in a key the member
// was owed. After adoption the Channel's sealed metadata is reopened.
func (s *Session) ApplyChannelDelivery(ctx context.Context, rumor nostr.Event) error {
	header, _, err := community.ParseDeliveryRumor(rumor)
	if err != nil || header.Form != community.DeliveryAccess {
		return community.ErrDelivery
	}
	s.mu.Lock()
	_, known := s.channels[header.ScopeID]
	entitled := s.state.CanInChannel(s.account, header.ScopeID, community.PermViewChannel)
	s.mu.Unlock()
	if !known || !entitled {
		return ErrUnknownChannel
	}
	keyer, err := s.authorKeyer()
	if err != nil {
		return err
	}
	key, err := community.OpenChannelDelivery(ctx, rumor, keyer, header.ScopeID, header.Epoch, s.communityID)
	if err != nil {
		return err
	}
	ch := community.Channel{ID: header.ScopeID, Private: true, Key: &key, Epoch: header.Epoch}
	keys, err := community.ChatKeys(s.access, ch)
	if err != nil {
		return err
	}
	if !community.ChannelKeyMatches(key, header.ScopeID, header.Epoch, keys.Address) {
		return community.ErrDelivery
	}
	s.mu.Lock()
	if current, ok := s.channels[header.ScopeID]; ok && current.Epoch > header.Epoch {
		s.mu.Unlock()
		return nil // a newer key already adopted
	}
	current := s.channels[header.ScopeID]
	current.Private, current.Key, current.Epoch = true, &key, header.Epoch
	s.channels[header.ScopeID] = current
	if err := s.state.OpenSealedChannel(header.ScopeID, key); err != nil {
		s.emitError("channel-seal", err)
	}
	s.mu.Unlock()
	return s.client.persistSession(ctx, s)
}

// ApplyHistoryDelivery adopts a CORD-03 §5 read-only history delivery for a
// past epoch of a Private Channel. The member must hold READ_MESSAGE_HISTORY
// there; the delivery grants decryption of old wraps, never the secret to
// sign into the old plane.
func (s *Session) ApplyHistoryDelivery(ctx context.Context, rumor nostr.Event, channelID [32]byte) error {
	s.mu.Lock()
	_, known := s.channels[channelID]
	entitled := s.state.CanInChannel(s.account, channelID, community.PermReadMessageHist)
	s.mu.Unlock()
	if !known || !entitled {
		return ErrUnknownChannel
	}
	keyer, err := s.authorKeyer()
	if err != nil {
		return err
	}
	_, address, conv, err := community.OpenHistoryDelivery(ctx, rumor, keyer, channelID, s.communityID)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.rememberChatScopeLocked(channelID, planeScope{
		plane: community.PlaneChat, channel: channelID,
		address: address,
		keys:    stream.KeySet{PublicKey: address, ConvKey: conv},
	})
	s.mu.Unlock()
	return s.client.persistChatPast(ctx, s)
}

// applyChatFromWrapLocked checks a restricted Channel's Writers ledger
// (CORD-03 §1) before folding a message. A post that does not stand is held:
// it is neither persisted nor emitted, so a reader never renders a post from
// someone who could not write there. The local-send path bypasses this
// check: our own posts are authored at the address our writer state dictates.
func (s *Session) applyChatFromWrapLocked(channelID [32]byte, rumor nostr.Event, wrapAuthor nostr.PubKey) {
	s.heldWrapAuthor = wrapAuthor
	defer func() { s.heldWrapAuthor = nostr.PubKey{} }()
	if rumor.Kind != s.client.chatKind() && rumor.Kind != DefaultThreadKind {
		s.applyChatLocked(channelID, rumor)
		return
	}
	if ch, ok := s.channels[channelID]; ok {
		if keys, err := community.ChatKeys(s.access, ch); err == nil {
			if !s.state.WriterPostStands(channelID, keys.Address, wrapAuthor, rumor, int64(rumorMillis(rumor))) {
				s.holdPostLocked(channelID, rumor, wrapAuthor)
				return
			}
		}
	}
	s.applyChatLocked(channelID, rumor)
}

// ApplyWriterDelivery adopts a writer secret and this account's certificate
// for a restricted Channel epoch (CORD-03 §1). The certificate is checked
// against the folded ledger's certifier before anything is stored.
func (s *Session) ApplyWriterDelivery(ctx context.Context, rumor nostr.Event, channelID [32]byte) error {
	keyer, err := s.authorKeyer()
	if err != nil {
		return err
	}
	epoch, secret, sig, err := community.OpenWriterDelivery(ctx, rumor, keyer, channelID, s.communityID)
	if err != nil {
		return err
	}
	s.mu.Lock()
	ledger, ok := s.state.Writers[channelID]
	s.mu.Unlock()
	if !ok {
		return community.ErrWritersLedger
	}
	var certifier *[32]byte
	for i := range ledger.Ledger {
		if ledger.Ledger[i].Kind == "writer" && ledger.Ledger[i].Epoch == epoch {
			certifier = ledger.Ledger[i].Certifier
		}
	}
	if certifier == nil || !community.VerifyWriterCert(s.communityID, channelID, epoch,
		nostr.PubKey(*certifier), s.account, sig) {
		return community.ErrWritersLedger
	}
	s.mu.Lock()
	if s.writerSecrets[channelID] == nil {
		s.writerSecrets[channelID] = map[uint64][32]byte{}
	}
	if s.writerCerts[channelID] == nil {
		s.writerCerts[channelID] = map[uint64][]byte{}
	}
	s.writerSecrets[channelID][epoch] = secret
	s.writerCerts[channelID][epoch] = append([]byte(nil), sig...)
	s.mu.Unlock()
	return nil
}

// WriterCertificate returns this account's certificate for a Channel epoch,
// for the `wcert` tag on a post at the writer address (CORD-03 §1).
func (s *Session) WriterCertificate(channelID [32]byte, epoch uint64) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sig, ok := s.writerCerts[channelID][epoch]
	return append([]byte(nil), sig...), ok
}

// RestrictChannel mints the first writer epoch, publishes the vsk 18 ledger
// that moves posting to the writer address, and delivers the writer secret
// and this account's certificate to the owner (CORD-03 §1). Fan-out to every
// entitled member is the backstop's job in a later tranche.
func (s *Session) RestrictChannel(ctx context.Context, channelID [32]byte, at wire.Millis) error {
	ts, err := timestamp(at)
	if err != nil {
		return err
	}
	s.mu.Lock()
	ch, ok := s.channels[channelID]
	cid := s.communityID
	s.mu.Unlock()
	if !ok {
		return ErrUnknownChannel
	}
	epoch := uint64(1)
	if ledger, exists := func() (community.WritersLedger, bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		l, ok := s.state.Writers[channelID]
		return l, ok
	}(); exists {
		for _, e := range ledger.Ledger {
			if e.Kind == "writer" && e.Epoch >= epoch {
				epoch = e.Epoch + 1
			}
		}
	}
	secret, certifier, address, err := community.MintWriter(cid, channelID, epoch)
	if err != nil {
		return err
	}
	sig, err := community.WriterCertSignature(certifier, cid, channelID, epoch, s.account)
	if err != nil {
		return err
	}
	entry := community.WriterEntryAt(int64(at), epoch, address, s.account, certifier)
	content, err := community.EncodeWritersLedger(community.WritersLedger{Channel: channelID, Ledger: []community.LedgerEntry{entry}})
	if err != nil {
		return err
	}
	s.mu.Lock()
	eid := community.WritersLocator(cid, channelID)
	head, hash, hasHead := s.state.Fold.Head(eid)
	vac := s.controlVac()
	eb := community.EditionBinding(cid)
	s.mu.Unlock()
	if s.account != s.access.Identity.Owner && vac == nil {
		return ErrNotStaff
	}
	version, prev := uint64(1), (*[32]byte)(nil)
	if hasHead {
		version, prev = head.Version+1, &hash
	}
	rumor, err := community.EditionRumorMarked(s.account, community.VSKWriters, eid, version, prev, content, vac, eb, ts)
	if err != nil {
		return err
	}
	if _, err := s.PublishControl(ctx, rumor); err != nil {
		return err
	}
	keyer, err := s.authorKeyer()
	if err != nil {
		return err
	}
	delivery, err := community.WriterDeliveryRumor(ctx, keyer, channelID, epoch, secret, s.account, sig, ts)
	if err != nil {
		return err
	}
	keys, err := community.ChannelAccessKeys(s.access, ch)
	if err != nil {
		return err
	}
	set, err := keys.KeySet()
	if err != nil {
		return err
	}
	if _, err := s.publishEphemeral(ctx, community.PlaneChat, set, delivery,
		nostr.Timestamp(at/1000+wire.Millis(voice.StaleAfter/time.Second))); err != nil {
		return err
	}
	s.mu.Lock()
	if s.writerSecrets[channelID] == nil {
		s.writerSecrets[channelID] = map[uint64][32]byte{}
	}
	if s.writerCerts[channelID] == nil {
		s.writerCerts[channelID] = map[uint64][]byte{}
	}
	s.writerSecrets[channelID][epoch] = secret
	s.writerCerts[channelID][epoch] = sig
	if s.writerCertifiers[channelID] == nil {
		s.writerCertifiers[channelID] = map[uint64]nostr.SecretKey{}
	}
	s.writerCertifiers[channelID][epoch] = certifier
	s.mu.Unlock()
	return nil
}

type heldPost struct {
	channel    [32]byte
	rumor      nostr.Event
	wrapAuthor nostr.PubKey
	at         wire.Millis
	bytes      int
}

// CORD-03 §1's bounded hold: at most 500 wraps, 4 MiB, and 50 from one author.
const (
	maxHeldPosts     = 500
	maxHeldBytes     = 4 << 20
	maxHeldPerAuthor = 50
)

// holdPostLocked keeps a non-standing post apart from history. A reader who
// manages the Channel can see it flagged via HeldPosts; nobody else is
// notified and it never counts as unread. Callers hold s.mu.
func (s *Session) holdPostLocked(channelID [32]byte, rumor nostr.Event, wrapAuthor nostr.PubKey) {
	if _, exists := s.heldPosts[rumor.ID]; exists {
		return
	}
	size := len(rumor.Content) + len(rumor.Tags)*64 + 256
	now := s.client.Now()
	s.heldPosts[rumor.ID] = heldPost{
		channel: channelID, rumor: rumor, wrapAuthor: wrapAuthor,
		at: rumorMillis(rumor), bytes: size,
	}
	total, bytes, perAuthor := 0, 0, map[nostr.PubKey]int{}
	for _, h := range s.heldPosts {
		total++
		bytes += h.bytes
		perAuthor[h.rumor.PubKey]++
	}
	var drop []nostr.ID
	for id, h := range s.heldPosts {
		furthest := now-h.at > 0
		if h.bytes > 0 && (total > maxHeldPosts || bytes > maxHeldBytes || perAuthor[h.rumor.PubKey] > maxHeldPerAuthor) && furthest {
			drop = append(drop, id)
			total--
			bytes -= h.bytes
			perAuthor[h.rumor.PubKey]--
		}
	}
	for _, id := range drop {
		delete(s.heldPosts, id)
	}
}

// rejudgeHeldPostsLocked re-applies held posts when a fold change (ledger,
// roster, ban) may have made them stand. Late arrivals are not notified
// (§1). Callers hold s.mu.
func (s *Session) rejudgeHeldPostsLocked() {
	for id, held := range s.heldPosts {
		ch, ok := s.channels[held.channel]
		if !ok {
			continue
		}
		keys, err := community.ChatKeys(s.access, ch)
		if err != nil || !s.state.WriterPostStands(held.channel, keys.Address, held.wrapAuthor, held.rumor, int64(held.at)) {
			continue
		}
		delete(s.heldPosts, id)
		s.quietHeld = true
		s.applyChatFromWrapLocked(held.channel, held.rumor, held.wrapAuthor)
		s.quietHeld = false
	}
}

// HeldPosts lists non-standing posts in a Channel for a manager's flag.
func (s *Session) HeldPosts(channelID [32]byte) []nostr.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []nostr.Event
	for _, h := range s.heldPosts {
		if h.channel == channelID {
			out = append(out, h.rumor)
		}
	}
	return out
}

// StopWriter appends a CORD-03 §1 stop to the Channel's Writers ledger:
// from its time, the named writer's certificate vouches for nothing. The
// stop takes effect at its own date (or `from` when supplied), and no key
// moves — a certificate alone gates posting at the writer address.
func (s *Session) StopWriter(ctx context.Context, channelID [32]byte, member nostr.PubKey, from wire.Millis, at wire.Millis) error {
	return s.appendLedgerEntry(ctx, channelID, community.LedgerEntry{
		Kind: "stop", At: int64(at), Stop: [32]byte(member), From: int64(from),
	}, at)
}

// OpenChannelWriters appends a CORD-03 §1 open entry: posts return to the
// Channel's read address from that time.
func (s *Session) OpenChannelWriters(ctx context.Context, channelID [32]byte, at wire.Millis) error {
	return s.appendLedgerEntry(ctx, channelID, community.LedgerEntry{Kind: "open", At: int64(at)}, at)
}

// appendLedgerEntry publishes the next vsk 18 edition with the existing
// ledger carried over verbatim (CORD-03 §1: each edition appends one entry).
func (s *Session) appendLedgerEntry(ctx context.Context, channelID [32]byte, entry community.LedgerEntry, at wire.Millis) error {
	ts, err := timestamp(at)
	if err != nil {
		return err
	}
	s.mu.Lock()
	cid := s.communityID
	ledger, ok := s.state.Writers[channelID]
	eid := community.WritersLocator(cid, channelID)
	head, hash, hasHead := s.state.Fold.Head(eid)
	vac := s.controlVac()
	eb := community.EditionBinding(cid)
	s.mu.Unlock()
	if !ok {
		return community.ErrWritersLedger
	}
	if s.account != s.access.Identity.Owner && vac == nil {
		return ErrNotStaff
	}
	ledger.Ledger = append(ledger.Ledger, entry)
	content, err := community.EncodeWritersLedger(ledger)
	if err != nil {
		return err
	}
	version, prev := uint64(1), (*[32]byte)(nil)
	if hasHead {
		version, prev = head.Version+1, &hash
	}
	rumor, err := community.EditionRumorMarked(s.account, community.VSKWriters, eid,
		version, prev, content, vac, eb, ts)
	if err != nil {
		return err
	}
	_, err = s.PublishControl(ctx, rumor)
	return err
}

type shownPost struct {
	channel [32]byte
	// rumor is a trimmed copy: only the author and the writer tags
	// WriterPostStands reads, never the message body. Keeping every shown
	// message whole made a long-lived session grow with all live traffic across
	// all channels, which dominated the Web worker's heap.
	rumor      nostr.Event
	wrapAuthor nostr.PubKey
	at         wire.Millis
}

func (s *Session) recordShownLocked(channelID [32]byte, rumor nostr.Event) {
	if rumor.Kind != s.client.chatKind() && rumor.Kind != DefaultThreadKind {
		return
	}
	// Only a restricted Channel's Writers ledger can take a shown post back.
	// An open Channel has no ledger, so WriterPostStands stands every post, and
	// a later ledger does not reach back past its first writer window. Skip
	// those posts instead of retaining the whole live view of an open community.
	if _, restricted := s.state.Writers[channelID]; !restricted {
		return
	}
	kept := nostr.Event{PubKey: rumor.PubKey}
	for _, name := range [...]string{"wepoch", "wcert"} {
		if tag := rumor.Tags.Find(name); tag != nil {
			kept.Tags = append(kept.Tags, tag)
		}
	}
	s.shownPosts[rumor.ID] = shownPost{
		channel: channelID, rumor: kept,
		wrapAuthor: s.heldWrapAuthor, at: rumorMillis(rumor),
	}
}

// rejudgeShownPostsLocked withdraws messages that no longer stand after a
// fold (CORD-03 §1 take-backs). Only the in-memory shown set is re-judged;
// a full re-fetch of each wrap by id is a later optimization.
func (s *Session) rejudgeShownPostsLocked() {
	for id, shown := range s.shownPosts {
		ch, ok := s.channels[shown.channel]
		if !ok {
			// A deleted Channel can never retract again; drop its entry rather
			// than retaining it for the rest of the session.
			delete(s.shownPosts, id)
			continue
		}
		if _, restricted := s.state.Writers[shown.channel]; !restricted {
			// The ledger was retired: nothing can take these posts back.
			delete(s.shownPosts, id)
			continue
		}
		keys, err := community.ChatKeys(s.access, ch)
		if err != nil {
			continue
		}
		if s.state.WriterPostStands(shown.channel, keys.Address, shown.wrapAuthor, shown.rumor, int64(shown.at)) {
			continue
		}
		delete(s.shownPosts, id)
		s.client.bus.Publish(MessageRetractedEvent{
			Community: s.communityID, Channel: shown.channel, ID: id,
		})
	}
}

// MakeChannelPrivate converts a Public Channel to Private (CORD-03 §2): it
// mints the Channel's first independent key, delivers it on the rekey stream
// under the current community_root to every member who will hold VIEW_CHANNEL
// once private, then publishes the first private metadata edition (sealed on a
// Roles v2 Roster), naming the converter as creator and the conversion time.
// The edition carries the whole definition, so a forum view, topic, place and
// custom fields survive.
func (s *Session) MakeChannelPrivate(ctx context.Context, channelID [32]byte, at wire.Millis) error {
	s.mu.Lock()
	meta, known := s.state.Channel[channelID]
	name := s.channelNameLocked(channelID)
	s.mu.Unlock()
	if !known {
		return ErrUnknownChannel
	}
	def := community.ChannelDefinition{
		Name:    name,
		Private: true,
		Custom:  meta.Custom,
		Extra:   meta.Extra,
	}
	_, err := s.convertChannelPrivate(ctx, channelID, def, at)
	return err
}

// RotateChannelKey rotates a private Channel's key to the next epoch and
// delivers it only to members who may view the Channel (CORD-03 §2). It is the
// standalone rotation a leaked key or a lost VIEW_CHANNEL needs; a Refounding
// rotates every private Channel at once (CORD-06 §3).
//
// The rotator must hold MANAGE_CHANNELS and the current key. The old Chat Plane
// scope is retained, so history encrypted under the outgoing key stays
// readable. Returns the new channel epoch.
func (s *Session) RotateChannelKey(ctx context.Context, channelID [32]byte, at wire.Millis) (uint64, error) {
	ts, err := timestamp(at)
	if err != nil {
		return 0, err
	}
	keyer, err := s.authorKeyer()
	if err != nil {
		return 0, err
	}

	s.mu.Lock()
	current, ok := s.channels[channelID]
	meta, known := s.state.Channel[channelID]
	if !known || !ok {
		s.mu.Unlock()
		return 0, ErrUnknownChannel
	}
	if meta.Deleted {
		s.mu.Unlock()
		return 0, community.ErrChannelDeleted
	}
	if !current.Private || current.Key == nil {
		s.mu.Unlock()
		return 0, ErrChannelNotPrivate
	}
	vac := s.controlVac()
	if s.account != s.access.Identity.Owner && vac == nil {
		s.mu.Unlock()
		return 0, ErrNotStaff
	}
	if !s.state.CanInChannel(s.account, channelID, community.PermManageChannels) {
		s.mu.Unlock()
		return 0, ErrNotStaff
	}
	// The next epoch must continue the channel's chain: adopters accept only
	// ch.Epoch+1 with a matching prevcommit.
	nextEpoch := current.Epoch + 1
	members := s.state.Guest.Memberlist()
	recipients := members
	if s.state.Roster.RolesV2Active() {
		recipients = s.channelViewersLocked(members, channelID)
	}
	s.mu.Unlock()

	newKey, err := community.NewChannelKey()
	if err != nil {
		return 0, err
	}
	// Seal the rotation under the prior community root (CORD-06 §3), the root
	// adopters derive their read key from; the prevcommit names the channel key
	// the rotator held, so an adopter must already hold it.
	wraps, err := community.BuildChannelRekey(ctx, keyer, s.access.CommunityRoot, community.ChannelRekey{
		ID:      channelID,
		Epoch:   current.Epoch,
		PrevKey: *current.Key,
		NewKey:  newKey,
		Members: recipients,
	}, ts, 0, vac)
	if err != nil {
		return 0, err
	}
	for _, wrap := range wraps {
		if err := s.client.publishEvent(ctx, s.relays, wrap); err != nil {
			return 0, err
		}
	}

	updated := current
	updated.Key = &newKey
	updated.Epoch = nextEpoch
	if err := s.AddChannel(updated); err != nil {
		return 0, err
	}
	s.mu.Lock()
	s.state.PrivateEpoch[channelID] = nextEpoch
	s.mu.Unlock()

	// Republish the sealed metadata under the new key; a legacy Channel keeps
	// its plain form and has nothing to reseal. The key itself already rotated,
	// so a reseal failure is reported but does not undo the rotation.
	if err := s.resealChannelAfterRekey(ctx, current, updated, at); err != nil {
		s.emitError("channel-rotate", err)
	}
	s.mu.Lock()
	if err := s.state.OpenSealedChannel(channelID, newKey); err != nil {
		s.emitError("channel-seal", err)
	}
	s.mu.Unlock()
	return nextEpoch, nil
}

func ptr32(id [32]byte) *[32]byte { return &id }

// applyAccessDeliveryOpened dispatches one opened access-plane delivery by
// its scope and form (CORD-03 §5). A malformed or unexpected delivery is
// ignored: it is realtime key distribution, never consensus state.
func (s *Session) applyAccessDeliveryOpened(ctx context.Context, channelID [32]byte, opened stream.Opened) {
	header, _, err := community.ParseDeliveryRumor(opened.Rumor)
	if err != nil {
		return
	}
	switch {
	case header.Form == community.DeliveryAccess && header.ScopeID == channelID:
		if err := s.ApplyChannelDelivery(ctx, opened.Rumor); err != nil {
			s.emitError("channel-delivery", err)
		}
	case header.Form == community.DeliveryAccess && header.ScopeID == community.WriterScope(channelID):
		if err := s.ApplyWriterDelivery(ctx, opened.Rumor, channelID); err != nil {
			s.emitError("writer-delivery", err)
		}
	case header.Form == community.DeliveryHistory && header.ScopeID == community.HistoryScope(channelID):
		if err := s.ApplyHistoryDelivery(ctx, opened.Rumor, channelID); err != nil {
			s.emitError("history-delivery", err)
		}
	}
}

// BackfillChannelAccess implements CORD-03 §5's backstop: a holder of a
// Channel's key finds entitled members with no delivery blob at their locator
// on the access plane and sends the missing key (and writer certificate when
// the Channel is restricted). It returns the number of deliveries published.
// Callers should stagger invocations; this method does the check-and-send
// part, with no long-running timer inside the engine.
func (s *Session) BackfillChannelAccess(ctx context.Context, channelID [32]byte, at wire.Millis) (int, error) {
	return s.backfillChannelAccess(ctx, channelID, nil, at)
}

// backfillChannelAccess is BackfillChannelAccess with an optional recipient
// filter. only == nil means every entitled member; a non-nil slice restricts
// the sweep to those members, which is how a fresh grant or join delivers just
// the keys that became due.
func (s *Session) backfillChannelAccess(ctx context.Context, channelID [32]byte, only []nostr.PubKey, at wire.Millis) (int, error) {
	if s.client.cfg.Store == nil {
		return 0, ErrNoStore
	}
	wanted := map[nostr.PubKey]bool{}
	if only != nil {
		if len(only) == 0 {
			return 0, nil
		}
		for _, member := range only {
			wanted[member] = true
		}
	}
	s.mu.Lock()
	ch, ok := s.channels[channelID]
	if !ok {
		s.mu.Unlock()
		return 0, ErrUnknownChannel
	}
	cid := s.communityID
	rootEpoch := s.access.RootEpoch
	var recipients []nostr.PubKey
	seen := map[nostr.PubKey]bool{}
	for _, member := range s.state.Guest.Memberlist() {
		if member == s.account || seen[member] {
			continue
		}
		if only != nil && !wanted[member] {
			continue
		}
		if member == s.access.Identity.Owner || s.state.WouldViewPrivate(member, channelID) {
			seen[member] = true
			recipients = append(recipients, member)
		}
	}
	ledger, restricted := s.state.Writers[channelID]
	s.mu.Unlock()
	if len(recipients) == 0 {
		return 0, nil
	}

	accessKeys, err := community.ChannelAccessKeys(s.access, ch)
	if err != nil {
		return 0, err
	}
	sc := planeScope{access: true, channel: channelID, address: accessKeys.Address, keys: accessKeys.ReadView()}
	served := map[[32]byte]bool{}
	if err := s.forEachOpened(ctx, sc, store.Query{}, func(ev store.OpenedEvent) error {
		if !ev.HasRumor {
			return nil
		}
		if _, _, err := community.ParseDeliveryRumor(ev.Rumor); err != nil {
			return nil
		}
		var blobs []community.WrappedBlob
		if json.Unmarshal([]byte(ev.Rumor.Content), &blobs) != nil {
			return nil
		}
		for _, blob := range blobs {
			served[blob.Locator] = true
		}
		return nil
	}); err != nil {
		return 0, err
	}

	keyer, err := s.authorKeyer()
	if err != nil {
		return 0, err
	}
	set, err := accessKeys.KeySet()
	if err != nil {
		return 0, err
	}
	epoch := ch.Epoch
	if !ch.Private {
		epoch = rootEpoch
	}
	published := 0
	if ch.Key != nil { // a Public Channel's read key is derived by every member
		for _, recipient := range recipients {
			loc, err := community.RecipientLocator(s.account, recipient, channelID, epoch)
			if err != nil || served[loc] {
				continue
			}
			rumor, err := community.ChannelDeliveryRumor(ctx, keyer, channelID, epoch, *ch.Key, recipient, nostr.Timestamp(at/1000))
			if err != nil {
				return published, err
			}
			if _, err := s.publish(ctx, community.PlaneChat, set, rumor, nil); err != nil {
				return published, err
			}
			published++
		}
	}
	// A writer's certificate rides the same access plane when the Channel is
	// restricted; deliver it to writers who still lack one.
	if restricted {
		for _, recipient := range recipients {
			if !s.state.CanInChannel(recipient, channelID, community.PermSendMessages) {
				continue
			}
			for i := range ledger.Ledger {
				e := ledger.Ledger[i]
				if e.Kind != "writer" || e.Certifier == nil {
					continue
				}
				certifier, hasCertifier := s.writerCertifiers[channelID][e.Epoch]
				if !hasCertifier {
					continue // only the epoch's minter can certify new writers
				}
				sig, err := community.WriterCertSignature(certifier, cid, channelID, e.Epoch, recipient)
				if err != nil {
					return published, err
				}
				rumor, err := community.WriterDeliveryRumor(ctx, keyer, channelID, e.Epoch,
					s.writerSecretLocked(channelID, e.Epoch), recipient, sig, nostr.Timestamp(at/1000))
				if err != nil || rumor.Kind == 0 {
					continue
				}
				if _, err := s.publish(ctx, community.PlaneChat, set, rumor, nil); err != nil {
					return published, err
				}
				published++
			}
		}
	}
	return published, nil
}

func (s *Session) writerSecretLocked(channelID [32]byte, epoch uint64) [32]byte {
	return s.writerSecrets[channelID][epoch]
}

// applyStoredAccessDeliveries replays persisted key deliveries on open. The
// live subscription covers new ones; a warm start would otherwise miss a
// delivery that arrived while the session was closed (CORD-03 §5).
func (s *Session) applyStoredAccessDeliveries(ctx context.Context, scopes []planeScope) {
	for _, sc := range scopes {
		if !sc.access {
			continue
		}
		// Best-effort per scope, as before: a store failure skips the scope
		// and the live subscription still covers new deliveries.
		_ = s.forEachOpened(ctx, sc, store.Query{}, func(ev store.OpenedEvent) error {
			if !ev.HasRumor {
				return nil
			}
			s.applyAccessDeliveryOpened(ctx, sc.channel, stream.Opened{
				Wrap: ev.Event, Rumor: ev.Rumor,
			})
			return nil
		})
	}
}
