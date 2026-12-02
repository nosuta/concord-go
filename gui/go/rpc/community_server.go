package rpc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nosuta/concord-go/client"
	"github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/godash/v2/fetch"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip19"
)

// communityListSyncTimeout bounds the best-effort Community List fetch that
// List performs before returning, so a slow relay cannot stall the home screen.
const communityListSyncTimeout = 10 * time.Second

// genesisPublishTimeout bounds the genesis publish inside Create. The engine
// publishes it best-effort (the first accepting relay completes it), and the
// bound stays below the bridge's 10s unary deadline so an all-relays-unreachable
// case fails with a clear error instead of a bare "context deadline exceeded".
const genesisPublishTimeout = 8 * time.Second

// leaveTimeout bounds a Leave. Leaving publishes the Guestbook Leave and a
// Community List tombstone, both best-effort per relay; it gets more budget than
// the background Community List sync so a slow relay being tried (and skipped)
// cannot push the operation past the deadline.
const leaveTimeout = 20 * time.Second

// mediaFetchTimeout and mediaMaxBytes bound a media fetch so a slow or
// oversized blob cannot hang or exhaust the worker. The same path serves CORD-02
// §6 community media (icons/banners) and NIP-92 chat attachments (including
// images and short videos), so the bound accommodates a modest video blob.
const (
	mediaFetchTimeout = 60 * time.Second
	mediaMaxBytes     = 32 << 20
)

// CommunityServer implements CommunityRPCHandler. Each method is a thin
// translation over client.Client; no protocol logic lives here.
type CommunityServer struct{}

// List returns the active account's communities. A persisted rail snapshot is
// served immediately when present, so a reload paints the rail from disk instead
// of folding every session's control plane first; the full fold then runs in the
// background and announces a Ready event for any community whose entry changed.
// Mutations that affect the rail (read markers, local sends) drop the snapshot so
// the next List is exact. The self-encrypted Community List sync (CORD-02 §8)
// also runs in the background so a slow relay never stalls the home screen.
func (s *CommunityServer) List(ctx context.Context, _ *pb.ListCommunitiesRequest) (*pb.ListCommunitiesResponse, error) {
	state.mu.Lock()
	engine, err := state.ensureEngineLocked(ctx)
	if err != nil {
		state.mu.Unlock()
		return nil, err
	}
	if engine == nil {
		state.mu.Unlock()
		return &pb.ListCommunitiesResponse{}, nil
	}
	accounts := state.accountPubKeysLocked()
	active := state.active
	state.mu.Unlock()

	// Restore opens any sessions persisted since the engine was built (cheap: no
	// relay traffic). Runs are not started here (GUI-27 (A)).
	if _, err := engine.Restore(ctx); err != nil && !errors.Is(err, client.ErrNoStore) {
		return nil, err
	}

	// Fast path: a snapshot from the previous session is served as-is so the rail
	// renders at once; the fold that recomputes it runs in the background.
	if active != (nostr.PubKey{}) {
		if cached, ok := loadRailSnapshot(ctx, active); ok {
			// A community left on this device must not reappear from a snapshot
			// written before the leave (an in-flight reconcile can race the
			// invalidate). The engine refuses to reopen it; hide it here too.
			cached = dropLeftCommunities(engine, active, cached)
			refreshRailUnread(ctx, engine, active, cached)
			state.reconcileRailAsync(engine, active, accounts)
			return &pb.ListCommunitiesResponse{Communities: cached}, nil
		}
	}

	out, pending := buildRail(ctx, engine, active, true)
	if active != (nostr.PubKey{}) {
		persistRailSnapshot(ctx, active, out)
	}
	if len(pending) > 0 {
		state.syncMetadataAsync(engine, pending)
	}
	state.syncCommunityListAsync(engine, accounts)
	return &pb.ListCommunitiesResponse{
		Communities: out,
		// An empty rail on a fresh store only means the background Community
		// List fetch above has not adopted any membership yet; report it as
		// pending so the client keeps its spinner instead of showing "no
		// communities" to an account that has some.
		Pending: active != (nostr.PubKey{}) && len(out) == 0 &&
			!state.communityListSettledFor(engine, active),
	}, nil
}

// buildRail folds the active account's sessions into rail entries and returns
// the sessions whose CORD-02 §6 metadata still needs a background fold. When
// fold is false the rail is built from seeded/persisted metadata only: the
// per-community fold is what the login warm-up and syncMetadataAsync do in the
// background, and forcing it here made every home load re-fold every community
// on the single Web worker.
func buildRail(ctx context.Context, engine *client.Client, active nostr.PubKey, fold bool) ([]*pb.CommunityInfo, []*client.Session) {
	sessions := engine.OrderedSessions()
	out := make([]*pb.CommunityInfo, 0, len(sessions))
	// Snapshot the read markers once so unread checks do not take the app lock
	// per channel (GUI-54).
	markers := state.readMarkersSnapshot()
	var pendingMetadata []*client.Session
	for _, session := range sessions {
		// The engine can hold sessions for several accounts (a NIP-07 switch adds
		// one without rebuilding it). The rail shows only the active account's
		// communities, so switching accounts never leaves the previous account's
		// rail on screen.
		if session.Account() != active {
			continue
		}
		info := communityInfoFolded(ctx, session, fold)
		info.Unread = sessionHasUnread(ctx, session, markers)
		out = append(out, info)
		if metadataUnfolded(session) {
			pendingMetadata = append(pendingMetadata, session)
		}
	}
	return out, pendingMetadata
}

// railEntry is the persisted, folded rail view of one community. It is stored as
// JSON so the next launch can paint the rail without folding the control plane.
type railEntry struct {
	Id                string           `json:"id"`
	Account           string           `json:"account"`
	Name              string           `json:"name,omitempty"`
	Description       string           `json:"description,omitempty"`
	Relays            []string         `json:"relays,omitempty"`
	MessageExpiration uint64           `json:"messageExpiration,omitempty"`
	Owner             string           `json:"owner,omitempty"`
	Icon              *pb.MediaPointer `json:"icon,omitempty"`
	Banner            *pb.MediaPointer `json:"banner,omitempty"`
	Unread            bool             `json:"unread,omitempty"`
}

func railSnapshotKey(account nostr.PubKey) string {
	return "concord/rail/" + account.Hex()
}

// invalidateRailSnapshotLocked drops the active account's cached rail so the
// next List recomputes it. Callers must hold a.mu or otherwise be single-flight.
func (a *app) invalidateRailSnapshotLocked(ctx context.Context) {
	if a.store == nil || a.active == (nostr.PubKey{}) {
		return
	}
	_ = a.store.DeleteBlob(ctx, railSnapshotKey(a.active))
}

// invalidateRailSnapshot drops the active account's cached rail. It takes a.mu.
func (a *app) invalidateRailSnapshot(ctx context.Context) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.invalidateRailSnapshotLocked(ctx)
}

func railEntries(communities []*pb.CommunityInfo) []railEntry {
	entries := make([]railEntry, 0, len(communities))
	for _, c := range communities {
		entries = append(entries, railEntry{
			Id:                c.Id,
			Account:           c.Account,
			Name:              c.Name,
			Description:       c.Description,
			Relays:            c.Relays,
			MessageExpiration: c.MessageExpiration,
			Owner:             c.Owner,
			Icon:              c.Icon,
			Banner:            c.Banner,
			Unread:            c.Unread,
		})
	}
	return entries
}

// dropLeftCommunities removes cached rail entries whose community was left on
// this device (its local leave tombstone is still present), so a snapshot
// written before the leave cannot resurrect it. The engine refuses to reopen a
// left community, so showing it would be a dead entry.
func dropLeftCommunities(engine *client.Client, active nostr.PubKey, cached []*pb.CommunityInfo) []*pb.CommunityInfo {
	kept := cached[:0]
	for _, c := range cached {
		id, err := parseHex32(c.Id)
		if err == nil && engine.IsLeft(active, id) {
			continue
		}
		kept = append(kept, c)
	}
	return kept
}

// refreshRailUnread recomputes each cached rail entry's unread flag from the
// store, so a snapshot written by a previous session neither hides a new
// message nor keeps a stale dot until the background reconcile lands. The dot
// exists to tell the user about traffic in communities they have not opened,
// which is exactly the case a snapshot cannot answer. Session.LatestMessageAt
// is O(1) once cached (GUI-65), so this stays cheap; the reconcile runs for
// metadata, not for unread.
func refreshRailUnread(ctx context.Context, engine *client.Client, active nostr.PubKey, communities []*pb.CommunityInfo) {
	markers := state.readMarkersSnapshot()
	for _, info := range communities {
		id, err := parseHex32(info.Id)
		if err != nil {
			continue
		}
		session, ok := engine.SessionFor(active, id)
		if !ok {
			continue
		}
		info.Unread = sessionHasUnread(ctx, session, markers)
	}
}

func loadRailSnapshot(ctx context.Context, account nostr.PubKey) ([]*pb.CommunityInfo, bool) {
	if state.store == nil {
		return nil, false
	}
	raw, ok, err := state.store.Blob(ctx, railSnapshotKey(account))
	if err != nil || !ok || len(raw) == 0 {
		return nil, false
	}
	var entries []railEntry
	if err := json.Unmarshal(raw, &entries); err != nil || len(entries) == 0 {
		return nil, false
	}
	out := make([]*pb.CommunityInfo, 0, len(entries))
	for _, e := range entries {
		out = append(out, &pb.CommunityInfo{
			Id:                e.Id,
			Account:           e.Account,
			Name:              e.Name,
			Description:       e.Description,
			Relays:            e.Relays,
			MessageExpiration: e.MessageExpiration,
			Owner:             e.Owner,
			Icon:              e.Icon,
			Banner:            e.Banner,
			Unread:            e.Unread,
		})
	}
	return out, true
}

func persistRailSnapshot(ctx context.Context, account nostr.PubKey, communities []*pb.CommunityInfo) {
	if state.store == nil {
		return
	}
	encoded, err := json.Marshal(railEntries(communities))
	if err != nil {
		return
	}
	_ = state.store.PutBlob(ctx, railSnapshotKey(account), encoded)
}

// sameRail reports whether two rail snapshots render the same values, so a
// background reconcile only announces a change when there is one.
func sameRail(a, b []*pb.CommunityInfo) bool {
	ra, _ := json.Marshal(railEntries(a))
	rb, _ := json.Marshal(railEntries(b))
	return string(ra) == string(rb)
}

// mergeRailSnapshot fills a freshly built rail entry from the previously
// persisted one for fields a fold would have refreshed. A reconcile that skips
// the fold (buildRail(..., false)) reads only seeded/persisted metadata, so
// without this a community whose icon was folded in an earlier run would blank
// until syncMetadataAsync folds it again.
func mergeRailSnapshot(previous, current []*pb.CommunityInfo) []*pb.CommunityInfo {
	if len(previous) == 0 {
		return current
	}
	byID := make(map[string]*pb.CommunityInfo, len(previous))
	for _, e := range previous {
		byID[e.Id] = e
	}
	for _, c := range current {
		prev, ok := byID[c.Id]
		if !ok {
			continue
		}
		if c.Name == "" {
			c.Name = prev.Name
		}
		if c.Description == "" {
			c.Description = prev.Description
		}
		if c.Icon == nil {
			c.Icon = prev.Icon
		}
		if c.Banner == nil {
			c.Banner = prev.Banner
		}
		if c.MessageExpiration == 0 {
			c.MessageExpiration = prev.MessageExpiration
		}
		if len(c.Relays) == 0 {
			c.Relays = prev.Relays
		}
	}
	return current
}

// metadataUnfolded reports whether a session still lacks the folded CORD-02 §6
// metadata that carries the community icon (GUI-47). A community whose metadata
// folded without an icon is left alone: only the icon drives the rail, and a
// genuine absence cannot be distinguished from an incomplete fold far enough to
// justify re-syncing forever.
func metadataUnfolded(session *client.Session) bool {
	meta, ok := session.Metadata()
	return !ok || meta.Icon == nil
}

// Create mints a local community owned by the given account and, when asked,
// publishes its genesis editions. The engine lock is released before the
// (networked) genesis publish so other handlers are not blocked.
func (s *CommunityServer) Create(ctx context.Context, req *pb.CreateCommunityRequest) (*pb.CreateCommunityResponse, error) {
	engine, account, relays, err := state.engineSnapshot(ctx, req.Account)
	if err != nil {
		return nil, err
	}
	// A caller-provided relay set wins; otherwise the account's configured
	// outbox relays are the default.
	if len(req.Relays) > 0 {
		relays = req.Relays
	}
	session, err := engine.CreateCommunity(account, client.CommunityOptions{
		Relays: relays,
	})
	if err != nil {
		return nil, err
	}
	state.startSessionRun(session)
	if req.PublishGenesis && engine.Config().Pool != nil {
		name := req.Name
		if name == "" {
			name = "community"
		}
		publishCtx, cancel := context.WithTimeout(ctx, genesisPublishTimeout)
		defer cancel()
		if _, err := session.PublishGenesis(publishCtx, name, engine.Now()); err != nil {
			return nil, fmt.Errorf("concord gui: publish genesis: %w", err)
		}
	}
	publishCommunityList(engine, account)
	state.invalidateRailSnapshot(ctx)
	return &pb.CreateCommunityResponse{Community: communityInfo(ctx, session)}, nil
}

// JoinLink resolves an invite link and joins its community. The engine lock is
// released before the (networked) resolve and join so other handlers continue.
//
// A background relay-list reconciliation can rebuild the engine (closing its
// pool) between the snapshot and the join. Rather than blocking the user until
// that reconciliation finishes, retry once on the replacement engine.
func (s *CommunityServer) JoinLink(ctx context.Context, req *pb.JoinLinkRequest) (*pb.JoinLinkResponse, error) {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		engine, account, _, err := state.engineSnapshot(ctx, req.Account)
		if err != nil {
			return nil, err
		}
		if engine.Config().Pool == nil {
			return nil, client.ErrNoPool
		}

		resolveCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		bundle, err := engine.ResolveLink(resolveCtx, req.Link, nostr.SubscriptionOptions{})
		if err == nil {
			session, joinErr := engine.Join(resolveCtx, account, bundle, engine.Now())
			if joinErr == nil {
				state.startSessionRun(session)
				publishCommunityList(engine, account)
				state.invalidateRailSnapshot(ctx)
				cancel()
				return &pb.JoinLinkResponse{Community: communityInfo(ctx, session)}, nil
			}
			err = joinErr
		}
		cancel()
		lastErr = err
		if attempt == 0 && ctx.Err() == nil {
			// A join started before the account's relay lists are reconciled can
			// miss a relay that only the synced set knows, and a just-published
			// bundle may still be propagating. Wait for the sync, give the relay
			// a moment, then try once more (the UI shows "Joining…").
			state.waitRelayListSync(ctx)
			if !sleepContext(ctx, time.Second) {
				break
			}
			continue
		}
		break
	}
	return nil, lastErr
}

// publishCommunityList best-effort republishes the account's self-encrypted
// Community List (CORD-02 §8) so other clients of the same key see the new
// membership. It runs in the background with its own deadline: the membership
// is already persisted locally, so a slow relay must not extend the create/join
// RPC or push it past the bridge's unary deadline. Failure is ignored.
func publishCommunityList(engine *client.Client, account nostr.PubKey) {
	if engine.Config().Pool == nil {
		return
	}
	go func() {
		pubCtx, cancel := context.WithTimeout(context.Background(), communityListSyncTimeout)
		defer cancel()
		_ = engine.PublishCommunityList(pubCtx, account, nostr.Timestamp(engine.Now()/1000))
	}()
}

// Leave makes the account depart a community: it issues the Guestbook Leave
// and a Community List tombstone (so other devices of the key drop the
// membership), then forgets the session locally. The engine lock is released
// before the networked publish.
func (s *CommunityServer) Leave(ctx context.Context, req *pb.LeaveCommunityRequest) (*pb.LeaveCommunityResponse, error) {
	engine, account, _, err := state.engineSnapshot(ctx, req.Account)
	if err != nil {
		return nil, err
	}
	id, err := parseHex32(req.Community)
	if err != nil {
		return nil, fmt.Errorf("concord gui: invalid community: %w", err)
	}
	leaveCtx, cancel := context.WithTimeout(ctx, leaveTimeout)
	defer cancel()
	if err := engine.LeaveCommunity(leaveCtx, account, id, engine.Now()); err != nil {
		return nil, err
	}
	// The engine closed the session; make sure the Run loop is unwound.
	_, _ = state.stopSessionRun(ctx, id)
	state.invalidateRailSnapshot(ctx)
	return &pb.LeaveCommunityResponse{}, nil
}

// Move reorders a membership in the account's self-encrypted Community List
// (CORD-02 §8) by minting a fractional index between its new neighbours.
// Empty before/after mean the start/end of the rail.
func (s *CommunityServer) Move(ctx context.Context, req *pb.MoveCommunityRequest) (*pb.MoveCommunityResponse, error) {
	engine, account, _, err := state.engineSnapshot(ctx, req.Account)
	if err != nil {
		return nil, err
	}
	if _, err := engine.Restore(ctx); err != nil && !errors.Is(err, client.ErrNoStore) {
		return nil, err
	}
	id, err := parseHex32(req.Community)
	if err != nil {
		return nil, err
	}
	var before, after [32]byte
	if req.Before != "" {
		if before, err = parseHex32(req.Before); err != nil {
			return nil, err
		}
	}
	if req.After != "" {
		if after, err = parseHex32(req.After); err != nil {
			return nil, err
		}
	}
	moveCtx, cancel := context.WithTimeout(ctx, communityListSyncTimeout)
	defer cancel()
	if err := engine.MoveCommunity(moveCtx, account, id, before, after, nostr.Timestamp(engine.Now()/1000)); err != nil {
		return nil, err
	}
	state.invalidateRailSnapshot(ctx)
	return &pb.MoveCommunityResponse{}, nil
}

// memberPageDefault caps how many members ListMembers returns when the caller
// does not ask for a limit, so the first paint never serialises an entire
// (potentially 100k-member) list over the RPC bridge (perf).
const memberPageDefault = 200

// ListMembers returns a page of the folded Complete Memberlist with each
// member's presence, filtered by an optional query and offset/limit. A request
// with Pubkeys returns exactly those members (used to resolve roles for a known
// author set without loading the whole memberlist); query/paging are ignored.
func (s *CommunityServer) ListMembers(ctx context.Context, req *pb.ListMembersRequest) (*pb.ListMembersResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	loadCtx, cancel := context.WithTimeout(ctx, sessionLoadTimeout)
	_ = session.Load(loadCtx)
	cancel()

	// A query that is not a key (hex/npub) is a display-name search: resolve
	// member kind-0 metadata best-effort so names can match. The client caches
	// every lookup, so the first search warms the memberlist and later ones are
	// cache hits (GUI-62).
	query := strings.TrimSpace(req.Query)
	if query != "" && !isKeyQuery(query) {
		warmMemberProfiles(ctx, engine, session)
	}

	if len(req.Pubkeys) > 0 {
		out := make([]*pb.MemberInfo, 0, len(req.Pubkeys))
		for _, hexKey := range req.Pubkeys {
			pk, perr := nostr.PubKeyFromHex(strings.TrimSpace(hexKey))
			if perr != nil {
				continue
			}
			out = append(out, memberInfo(session, pk))
		}
		return &pb.ListMembersResponse{Members: out, Total: uint32(len(out))}, nil
	}

	if req.Grouped {
		grouped, groupOf, cached := session.MembersGrouped()
		// No ranking here: the grouped order must keep each role section
		// contiguous, so a name query only filters it.
		filtered := filterMembers(engine, grouped, req.Query, false)
		// Without a query the cached counts already describe `filtered`, so no
		// O(N) recount per page is needed (perf at 100k members).
		var groups []*pb.MemberGroupInfo
		if strings.TrimSpace(req.Query) == "" {
			groups = memberGroupInfos(cached)
		} else {
			groups = groupSummaries(filtered, groupOf)
		}
		window := memberWindow(filtered, int(req.Offset), int(req.Limit))
		out := make([]*pb.MemberInfo, 0, len(window))
		for _, pk := range window {
			out = append(out, memberInfoGrouped(session, pk, groupOf[pk]))
		}
		return &pb.ListMembersResponse{
			Members: out,
			Total:   uint32(len(filtered)),
			Groups:  groups,
		}, nil
	}

	page, total := pageMembers(engine, session.Members(), req.Query, int(req.Offset), int(req.Limit))
	out := make([]*pb.MemberInfo, 0, len(page))
	for _, pk := range page {
		out = append(out, memberInfo(session, pk))
	}
	return &pb.ListMembersResponse{Members: out, Total: uint32(total)}, nil
}

// memberProfileWarmChunk caps how many member kind-0 profiles one warm pass
// queries at once, and memberProfileWarmBudget bounds the whole pass so a name
// search over a large memberlist responds promptly. A pass that runs out of
// budget leaves the rest uncached; the next search continues from there (the
// client's profile cache skips what was already resolved).
const (
	memberProfileWarmChunk  = 200
	memberProfileWarmBudget = 4 * time.Second
)

// warmMemberProfiles resolves the community's member kind-0 metadata,
// best-effort, so a display-name member search can match. It is bounded and
// cache-aware: already-resolved chunks return immediately, and callers ignore
// its return value (a warm failure only means fewer name matches).
func warmMemberProfiles(ctx context.Context, engine *client.Client, session *client.Session) {
	if engine == nil || session == nil {
		return
	}
	warmCtx, cancel := context.WithTimeout(ctx, memberProfileWarmBudget)
	defer cancel()
	members := session.Members()
	for start := 0; start < len(members); start += memberProfileWarmChunk {
		end := start + memberProfileWarmChunk
		if end > len(members) {
			end = len(members)
		}
		if _, err := session.FetchProfiles(warmCtx, members[start:end]); err != nil {
			return
		}
		if warmCtx.Err() != nil {
			return
		}
	}
}

// isKeyQuery reports whether a member query looks like a public-key query
// (a hex substring or an npub) rather than a display-name search. Only
// key-shaped hex counts, so a name like "fiatjaf" (which has non-hex letters)
// takes the name path.
func isKeyQuery(query string) bool {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return false
	}
	if strings.HasPrefix(q, "npub1") {
		return true
	}
	for _, r := range q {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// filterMembers applies the query filter to an already-ordered member slice.
// A key-shaped query matches by hex substring or exact npub. Any other query is
// a display-name search served by the engine's kind-0 name index
// ([client.Client.MatchProfileNames]), which already ranks matches: label
// prefix (0) before label substring (1) before shortened-npub prefix (2).
// With [rank] set the output is reordered best-match-first; otherwise the input
// order is preserved (the grouped member panel needs each role section to stay
// contiguous).
func filterMembers(engine *client.Client, members []nostr.PubKey, query string, rank bool) []nostr.PubKey {
	q := strings.TrimSpace(strings.ToLower(query))
	if q == "" {
		return members
	}
	if isKeyQuery(q) {
		npubHex := npubQueryHex(q)
		filtered := make([]nostr.PubKey, 0, len(members))
		for _, pk := range members {
			hexKey := pk.Hex()
			if strings.Contains(hexKey, q) || (npubHex != "" && hexKey == npubHex) {
				filtered = append(filtered, pk)
			}
		}
		return filtered
	}
	if engine == nil {
		return nil
	}
	rankOf := make(map[nostr.PubKey]int)
	for _, match := range engine.MatchProfileNames(q) {
		if current, ok := rankOf[match.PubKey]; !ok || match.Rank < current {
			rankOf[match.PubKey] = match.Rank
		}
	}
	if len(rankOf) == 0 {
		return nil
	}
	type scored struct {
		pk   nostr.PubKey
		rank int
	}
	matches := make([]scored, 0, len(members))
	for _, pk := range members {
		if r, ok := rankOf[pk]; ok {
			matches = append(matches, scored{pk: pk, rank: r})
		}
	}
	if rank {
		sort.SliceStable(matches, func(i, j int) bool {
			return matches[i].rank < matches[j].rank
		})
	}
	filtered := make([]nostr.PubKey, len(matches))
	for i, match := range matches {
		filtered[i] = match.pk
	}
	return filtered
}

// npubQueryHex decodes an "npub1..." query into its pubkey hex, or "" when the
// query is not an npub.
func npubQueryHex(q string) string {
	if !strings.HasPrefix(q, "npub1") {
		return ""
	}
	prefix, value, err := nip19.Decode(q)
	if err != nil || prefix != "npub" {
		return ""
	}
	pk, ok := value.(nostr.PubKey)
	if !ok {
		return ""
	}
	return pk.Hex()
}

// memberWindow applies offset/limit to an ordered member slice, defaulting the
// limit so a first page never serialises an entire large memberlist (perf).
func memberWindow(members []nostr.PubKey, offset, limit int) []nostr.PubKey {
	total := len(members)
	if offset < 0 {
		offset = 0
	}
	if offset > total {
		offset = total
	}
	if limit <= 0 {
		limit = memberPageDefault
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return members[offset:end]
}

// memberGroupInfos maps the engine's cached section summary to the wire shape.
func memberGroupInfos(groups []client.MemberGroup) []*pb.MemberGroupInfo {
	out := make([]*pb.MemberGroupInfo, 0, len(groups))
	for _, g := range groups {
		out = append(out, &pb.MemberGroupInfo{Id: g.ID, Count: uint32(g.Count)})
	}
	return out
}

// groupSummaries counts each section in display order: the order sections first
// appear in the filtered, grouped list.
func groupSummaries(members []nostr.PubKey, groupOf map[nostr.PubKey]string) []*pb.MemberGroupInfo {
	var out []*pb.MemberGroupInfo
	for _, pk := range members {
		id := groupOf[pk]
		if n := len(out); n > 0 && out[n-1].Id == id {
			out[n-1].Count++
			continue
		}
		out = append(out, &pb.MemberGroupInfo{Id: id, Count: 1})
	}
	return out
}

// pageMembers filters members by query and returns the requested window plus the
// total matching count. Matches are ranked so the best display-name matches
// come first.
func pageMembers(engine *client.Client, members []nostr.PubKey, query string, offset, limit int) ([]nostr.PubKey, int) {
	filtered := filterMembers(engine, members, query, true)
	return memberWindow(filtered, offset, limit), len(filtered)
}

// memberInfo maps one pubkey's folded presence and roles to the wire shape.
func memberInfo(session *client.Session, pk nostr.PubKey) *pb.MemberInfo {
	return memberInfoGrouped(session, pk, "")
}

// memberInfoGrouped is memberInfo plus the member's section id, set on a grouped
// request.
func memberInfoGrouped(session *client.Session, pk nostr.PubKey, groupID string) *pb.MemberInfo {
	info := &pb.MemberInfo{Pubkey: pk.Hex(), GroupId: groupID}
	if until, active := session.TimeoutOf(pk); active {
		info.TimeoutUntil = until
	}
	info.Nickname = session.Nickname(pk)
	if memberState, ok := session.MemberState(pk); ok {
		info.Present = memberState.Present
		info.Kicked = memberState.Kicked
	}
	for _, role := range session.MemberRoles(pk) {
		info.RoleIds = append(info.RoleIds, hex.EncodeToString(role.RoleID[:]))
	}
	return info
}

// GetMedia fetches a CORD-02 §6 metadata blob and, when keyed, decrypts it in
// Go. The Web worker does the network and AES work so the Dart UI thread only
// renders the bytes (a Dart-side decrypt froze the screen for large banners,
// GUI-29). Media is advisory: any failure returns an empty, not-found result.
//
// The decrypted bytes are persisted in the store, keyed by the pointer, so a
// reload renders media from disk instead of re-downloading and re-decrypting it
// (banners are large and were the slowest first paint). This is shared by
// community icons/banners and inline chat attachments; the cache is bounded with
// FIFO eviction in media_cache.go. Pointer keys are content-addressed, so it is
// shared across accounts.
func (s *CommunityServer) GetMedia(ctx context.Context, req *pb.GetMediaRequest) (*pb.GetMediaResponse, error) {
	p := req.Pointer
	if p == nil || p.Url == "" {
		return &pb.GetMediaResponse{}, nil
	}
	cacheKey := mediaCacheKey(p)
	if cached, ok := loadCachedMedia(ctx, cacheKey); ok {
		return &pb.GetMediaResponse{Data: cached, Found: true}, nil
	}
	fetchCtx, cancel := context.WithTimeout(ctx, mediaFetchTimeout)
	defer cancel()
	blob, err := fetch.Fetch(fetchCtx, p.Url)
	if err != nil {
		return &pb.GetMediaResponse{}, nil
	}
	if len(blob) == 0 || len(blob) > mediaMaxBytes {
		return &pb.GetMediaResponse{}, nil
	}
	if p.Key != "" && p.Nonce != "" {
		plain, err := community.DecryptMedia(blob, p.Key, p.Nonce, p.Hash)
		if err != nil {
			return &pb.GetMediaResponse{}, nil
		}
		storeCachedMedia(ctx, cacheKey, plain)
		return &pb.GetMediaResponse{Data: plain, Found: true}, nil
	}
	if !community.MediaHashMatches(p.Hash, blob) {
		return &pb.GetMediaResponse{}, nil
	}
	storeCachedMedia(ctx, cacheKey, blob)
	return &pb.GetMediaResponse{Data: blob, Found: true}, nil
}

// mediaCacheKey derives a stable, bounded store key for a media pointer. All
// components are folded in so two blobs sharing a URL but differing by key,
// nonce, or hash never collide.
func mediaCacheKey(p *pb.MediaPointer) string {
	h := sha256.Sum256([]byte(p.Url + "\x00" + p.Key + "\x00" + p.Nonce + "\x00" + p.Hash))
	return "concord/media/" + hex.EncodeToString(h[:])
}

// loadCachedMedia returns the persisted bytes for a pointer, if any. A missing
// store or key is a normal cache miss.
func loadCachedMedia(ctx context.Context, key string) ([]byte, bool) {
	if state.store == nil {
		return nil, false
	}
	raw, ok, err := state.store.Blob(ctx, key)
	if err != nil || !ok || len(raw) == 0 {
		return nil, false
	}
	return raw, true
}

// sessionHasUnread reports whether the community rail should flag this
// community: true when any channel holds a stored chat message newer than its
// read marker, or when the community has never been opened on this client. The
// never-opened case covers a fresh install (empty store) and memberships
// restored from the Community List (CORD-02 §8), where every community should
// start unread. It is deliberately independent of live events, which only flow
// for the open community.
func sessionHasUnread(ctx context.Context, session *client.Session, markers map[string]uint64) bool {
	id := session.CommunityID()
	community := hex.EncodeToString(id[:])
	opened := markers[communityReadKey(community)] != 0
	for _, ch := range session.Channels() {
		marker := markers[readMarkerKey(community, hex.EncodeToString(ch.ID[:]))]
		if marker > 0 {
			opened = true
		}
		at, ok, err := session.LatestMessageAt(ctx, ch.ID)
		if err != nil || !ok {
			continue
		}
		if uint64(at) > marker {
			return true
		}
	}
	return !opened
}

// communityInfo snapshots a session's local view, folding the stored
// editions so metadata is available without a network round-trip.
func communityInfo(ctx context.Context, session *client.Session) *pb.CommunityInfo {
	return communityInfoFolded(ctx, session, true)
}

// communityInfoFolded builds one rail entry. When fold is set it forces a
// local fold first (needed when a caller has no persisted/seeded metadata);
// otherwise it uses whatever metadata the session already holds, leaving the
// fold to the background warm-up / metadata sync.
func communityInfoFolded(ctx context.Context, session *client.Session, fold bool) *pb.CommunityInfo {
	if fold {
		loadCtx, cancel := context.WithTimeout(ctx, sessionLoadTimeout)
		defer cancel()
		_ = session.Load(loadCtx)
	}

	id := session.CommunityID()
	info := &pb.CommunityInfo{
		Id:      hex.EncodeToString(id[:]),
		Account: session.Account().Hex(),
		Owner:   session.Access().Identity.Owner.Hex(),
		Relays:  session.Relays(),
	}
	if meta, ok := session.Metadata(); ok {
		info.Name = meta.Name
		info.Description = meta.Description
		if len(meta.Relays) > 0 {
			info.Relays = meta.Relays
		}
		info.MessageExpiration = meta.MessageExpiration
		info.Icon = mediaPointerProto(meta.Icon)
		info.Banner = mediaPointerProto(meta.Banner)
	}
	return info
}

// mediaPointerProto maps a CORD-02 §6 encrypted-blob pointer (nil-safe).
func mediaPointerProto(p *community.MediaPointer) *pb.MediaPointer {
	if p == nil {
		return nil
	}
	return &pb.MediaPointer{Url: p.URL, Key: p.Key, Nonce: p.Nonce, Hash: p.Hash}
}

// mediaPointerFromProto maps a wire pointer to the engine's view, treating an
// absent or all-empty pointer as nil (nothing to set).
func mediaPointerFromProto(p *pb.MediaPointer) *community.MediaPointer {
	if p == nil || (p.GetUrl() == "" && p.GetKey() == "" && p.GetNonce() == "" && p.GetHash() == "") {
		return nil
	}
	return &community.MediaPointer{URL: p.GetUrl(), Key: p.GetKey(), Nonce: p.GetNonce(), Hash: p.GetHash()}
}

// SetCommunityMedia republishes the community metadata with a new icon and/or
// banner (or clears them). The whole metadata edition is re-signed because the
// Control Plane entity is replaced, not patched.
func (s *CommunityServer) SetCommunityMedia(ctx context.Context, req *pb.SetCommunityMediaRequest) (*pb.SetCommunityMediaResponse, error) {
	engine, session, err := state.session(ctx, req.GetCommunity())
	if err != nil {
		return nil, err
	}
	meta, _ := session.Metadata()
	if req.GetRemoveIcon() {
		meta.Icon = nil
	} else if icon := mediaPointerFromProto(req.GetIcon()); icon != nil {
		meta.Icon = icon
	}
	if req.GetRemoveBanner() {
		meta.Banner = nil
	} else if banner := mediaPointerFromProto(req.GetBanner()); banner != nil {
		meta.Banner = banner
	}
	if err := session.SetMetadata(ctx, meta, engine.Now()); err != nil {
		return nil, err
	}
	state.invalidateRailSnapshot(ctx)
	return &pb.SetCommunityMediaResponse{}, nil
}
