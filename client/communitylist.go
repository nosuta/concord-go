package client

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"time"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/communitylist"
	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/concord-go/pkg/ordering"
	"github.com/nosuta/nostr"
)

// communityListFetchTimeout bounds the remote merge a Community List publish
// performs, so one slow relay cannot consume the caller's whole budget and
// leave no time to publish the (possibly tombstoned) list. On timeout the merge
// proceeds with whatever arrived; the account's own sessions are always local.
const communityListFetchTimeout = 6 * time.Second

// PublishCommunityList merges the account's local memberships into its
// self-encrypted Community List (CORD-02 §8) and publishes the fragments to
// the configured relays, so other clients of the same key (Armada, CLI) see
// the memberships this client holds. Existing remote entries and tombstones
// are preserved.
func (c *Client) PublishCommunityList(ctx context.Context, account nostr.PubKey, at nostr.Timestamp) error {
	return c.publishCommunityList(ctx, account, at, nil)
}

// publishCommunityList is PublishCommunityList with extra tombstones this
// client wants to add (a Leave). A tombstone retires the matching membership
// on every device of the key, including the remote entries merged here.
func (c *Client) publishCommunityList(ctx context.Context, account nostr.PubKey, at nostr.Timestamp, extra []communitylist.Tombstone) error {
	// CORD-02 §8 publishes to the member's own relays and the stock dictionary
	// relays; a reader that only knows the NIP-65 write set must still find it.
	relays := mergeRelays(c.accountRelays(ctx, account), invite.StockRelays)
	return c.publishCommunityListTo(ctx, account, at, extra, relays)
}

// publishCommunityListPersonal republishes the account's Community List to the
// relays that may already hold a copy: the account's own relays (configured,
// signer, NIP-65 write) plus the stock dictionary relays. A leave/forget must
// reach every such copy, otherwise a fresh device with no local leave record
// (cleared storage) reads the pre-leave list from a relay the tombstone never
// reached and re-adopts the community.
//
// Community relays are deliberately excluded: a personal change does not belong
// there, they may demand a NIP-42 auth this account cannot satisfy, and a fresh
// login never reads them before joining.
func (c *Client) publishCommunityListPersonal(ctx context.Context, account nostr.PubKey, at nostr.Timestamp, extra []communitylist.Tombstone) error {
	return c.publishCommunityListTo(ctx, account, at, extra, c.personalListRelays(ctx, account))
}

// personalListRelays is the relay set for a personal Community List change
// (leave, forget, rail reorder): the account's own relays and the stock
// dictionary relays, never the community's.
func (c *Client) personalListRelays(ctx context.Context, account nostr.PubKey) []string {
	return mergeRelays(
		c.cfg.Relays,
		c.signerRelaysFor(account),
		c.accountWriteRelays(ctx, account),
		invite.StockRelays,
	)
}

// publishCommunityListTo republishes the account's Community List to an
// explicit relay set.
func (c *Client) publishCommunityListTo(ctx context.Context, account nostr.PubKey, at nostr.Timestamp, extra []communitylist.Tombstone, relays []string) error {
	if c.cfg.Pool == nil {
		return ErrNoPool
	}
	keyer, ok := c.accountSigner(account)
	if !ok {
		return ErrNoAccount
	}

	fetchCtx, cancel := context.WithTimeout(ctx, communityListFetchTimeout)
	merged, err := c.fetchCommunityListFrom(fetchCtx, account, keyer, relays)
	cancel()
	if err != nil {
		return err
	}
	// Addressable events are replaced by created_at. A rapid second write (or a
	// writer with clock skew) can carry the same or an older timestamp, which a
	// relay may ignore — a leave tombstone would then never replace the list.
	// Keep the next write strictly newer than every fragment just read.
	if merged.CreatedAt >= at {
		at = merged.CreatedAt + 1
	}
	entries := make(map[[32]byte]communitylist.Entry, len(merged.Entries))
	for _, entry := range merged.Entries {
		entries[entry.CommunityID] = entry
	}
	for _, session := range c.Sessions() {
		if session.Account() != account {
			continue
		}
		entry, err := entryFromSession(session, int64(at))
		if err != nil {
			continue
		}
		if existing, ok := entries[entry.CommunityID]; ok {
			// Keep the original seed and added time; refresh the current keys,
			// and carry over any custom fields this client did not write.
			entry = preserveListEntry(entry, existing)
		}
		entries[entry.CommunityID] = entry
	}
	tombstones := mergeTombstones(merged.Tombstones, extra)
	// Carry this device's local leave tombstones too, so a republish also
	// retires communities whose leave no relay accepted here.
	tombstones = mergeTombstones(tombstones, c.loadLocalTombstones(ctx, account))
	// Do not resurrect a membership another client tombstoned at or after it
	// was added.
	for _, tombstone := range tombstones {
		if entry, ok := entries[tombstone.CommunityID]; ok && entry.AddedAt <= tombstone.RemovedAt {
			delete(entries, tombstone.CommunityID)
		}
	}
	ordered := make([]communitylist.Entry, 0, len(entries))
	for _, entry := range entries {
		ordered = append(ordered, entry)
	}

	fragments, err := communitylist.Pack(ordered, tombstones)
	if err != nil {
		return err
	}
	// Preserve the List-level unknown fields on the lowest-index fragment
	// (CORD-02 §8); this client does not author them.
	if len(fragments) > 0 {
		fragments[0].Custom = mergeRawFields(merged.Custom, fragments[0].Custom)
	}
	// Republish every index the previous list used, blanking any fragment the
	// new (possibly smaller) list no longer fills.
	count := len(fragments)
	if merged.Frags > count {
		count = merged.Frags
	}
	for i := 0; i < count; i++ {
		fragment := communitylist.Fragment{Frags: count}
		if i < len(fragments) {
			fragment = fragments[i]
			fragment.Frags = count
		}
		event, err := communitylist.EncodeEventKeyer(ctx, fragment, i, keyer, at)
		if err != nil {
			return err
		}
		// Reach every relay that may hold a copy, not just the first that
		// accepts: a later leave tombstone must replace the list everywhere, and
		// a fresh login reads the stock relays. Best-effort publish cancels the
		// remaining relay attempts as soon as one succeeds, which can leave an
		// older copy standing where it is then re-adopted.
		if err := c.publishEventToAll(ctx, relays, event); err != nil {
			return err
		}
	}
	return nil
}

// mergeTombstones unions two tombstone sets, keeping the newest removed_at per
// community, sorted by community id for deterministic packing.
func mergeTombstones(a, extra []communitylist.Tombstone) []communitylist.Tombstone {
	if len(a) == 0 && len(extra) == 0 {
		return nil
	}
	byID := make(map[[32]byte]communitylist.Tombstone, len(a)+len(extra))
	for _, set := range [][]communitylist.Tombstone{a, extra} {
		for _, t := range set {
			if existing, ok := byID[t.CommunityID]; !ok || t.RemovedAt > existing.RemovedAt {
				byID[t.CommunityID] = t
			}
		}
	}
	out := make([]communitylist.Tombstone, 0, len(byID))
	for _, t := range byID {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool {
		return bytes.Compare(out[i].CommunityID[:], out[j].CommunityID[:]) < 0
	})
	return out
}

// localTombstonesKey keys the account's locally recorded leave tombstones. A
// leave whose Community List publish no relay accepted still must not be
// re-adopted from a relay that serves the pre-leave list, so the tombstone is
// kept locally too (CORD-02 §8).
func localTombstonesKey(account nostr.PubKey) string {
	return "concord/left/" + account.Hex()
}

// loadLocalTombstones reads the account's locally recorded leave tombstones.
// A missing or corrupt value is treated as none.
func (c *Client) loadLocalTombstones(ctx context.Context, account nostr.PubKey) []communitylist.Tombstone {
	if c.cfg.Store == nil {
		return nil
	}
	raw, ok, err := c.cfg.Store.Blob(ctx, localTombstonesKey(account))
	if err != nil || !ok {
		return nil
	}
	var tombstones []communitylist.Tombstone
	if err := json.Unmarshal(raw, &tombstones); err != nil {
		return nil
	}
	return tombstones
}

// saveLocalTombstones persists the account's local leave tombstones.
func (c *Client) saveLocalTombstones(ctx context.Context, account nostr.PubKey, tombstones []communitylist.Tombstone) error {
	if c.cfg.Store == nil {
		return nil
	}
	encoded, err := json.Marshal(tombstones)
	if err != nil {
		return err
	}
	return c.cfg.Store.PutBlob(ctx, localTombstonesKey(account), encoded)
}

// addLocalTombstones merges tombstones into the account's local set, keeping
// the newest removed_at per community.
func (c *Client) addLocalTombstones(ctx context.Context, account nostr.PubKey, extra ...communitylist.Tombstone) error {
	if c.cfg.Store == nil || len(extra) == 0 {
		return nil
	}
	return c.saveLocalTombstones(ctx, account, mergeTombstones(c.loadLocalTombstones(ctx, account), extra))
}

// hasLocalTombstone reports whether communityID was left on this device.
func (c *Client) hasLocalTombstone(account nostr.PubKey, communityID [32]byte) bool {
	for _, t := range c.loadLocalTombstones(context.Background(), account) {
		if t.CommunityID == communityID {
			return true
		}
	}
	return false
}

// IsLeft reports whether account left communityID on this device: its local
// leave tombstone is present and no rejoin has cleared it. A frontend uses it
// to hide a cached community the engine would refuse to reopen.
func (c *Client) IsLeft(account nostr.PubKey, communityID [32]byte) bool {
	return c.hasLocalTombstone(account, communityID)
}

// clearLocalTombstone drops one community's local leave tombstone, so an
// explicit rejoin is not blocked by this device's earlier leave.
func (c *Client) clearLocalTombstone(ctx context.Context, account nostr.PubKey, communityID [32]byte) error {
	if c.cfg.Store == nil {
		return nil
	}
	current := c.loadLocalTombstones(ctx, account)
	if len(current) == 0 {
		return nil
	}
	kept := current[:0]
	changed := false
	for _, t := range current {
		if t.CommunityID == communityID {
			changed = true
			continue
		}
		kept = append(kept, t)
	}
	if !changed {
		return nil
	}
	return c.saveLocalTombstones(ctx, account, kept)
}

// fetchCommunityList fetches and merges the account's current remote list.
func (c *Client) fetchCommunityList(ctx context.Context, account nostr.PubKey, keyer nostr.Keyer) (communitylist.Fragment, error) {
	// CORD-02 §8: the Community List lives on the member's own write relays
	// *and* the stock dictionary relays (CORD-05 §3), and is read from both.
	// Adopting a remote NIP-65 list replaces the configured relays with the
	// write set (which may be unreachable), so without the stock set a fresh
	// device can lose access to the very list that carries its memberships.
	relays := mergeRelays(c.accountRelays(ctx, account), invite.StockRelays)
	return c.fetchCommunityListFrom(ctx, account, keyer, relays)
}

// fetchCommunityListFrom fetches and merges the account's Community List from an
// explicit relay set. The caller picks the set so a personal-list publish does
// not depend on community relays (which may demand NIP-42 auth).
func (c *Client) fetchCommunityListFrom(ctx context.Context, account nostr.PubKey, keyer nostr.Keyer, relays []string) (communitylist.Fragment, error) {
	filter := nostr.Filter{
		Kinds:   []nostr.Kind{communitylist.KindCommunityList},
		Authors: []nostr.PubKey{account},
	}
	var fragments []communitylist.Fragment
	var events, failures int
	var lastErr error
	for result := range c.cfg.Pool.FetchMany(ctx, relays, filter, nostr.SubscriptionOptions{}) {
		events++
		fragment, _, err := communitylist.OpenEventKeyer(ctx, result.Event, keyer)
		if err != nil {
			// A NIP-07 signer that cannot NIP-44-decrypt (missing API, a denied
			// permission, or a rejected promise) used to be indistinguishable
			// from "the account has no list": the error was dropped here and
			// the caller saw an empty rail with no diagnosis. Surface it.
			failures++
			lastErr = err
			log.Printf("concord: community list fragment %s could not be opened: %v",
				result.Event.ID.Hex(), err)
			continue
		}
		fragments = append(fragments, fragment)
	}
	log.Printf("concord: community list fetch: %d events, %d fragments, %d failures (last: %v)",
		events, len(fragments), failures, lastErr)
	if len(fragments) == 0 {
		return communitylist.Fragment{}, nil
	}
	return communitylist.Merge(fragments), nil
}

// entryFromSession snapshots one open session as a list membership.
func entryFromSession(s *Session, addedAt int64) (communitylist.Entry, error) {
	access := s.Access()
	entry := communitylist.Entry{
		CommunityID: access.Identity.ID,
		Current:     snapshotFromSession(s, access),
		AddedAt:     addedAt,
	}
	if order := s.Order(); order != "" {
		entry.Custom, _ = ordering.Set(entry.Custom, order)
		entry.Custom = ordering.SetAt(entry.Custom, s.OrderAt())
	}
	return entry, nil
}

// preserveListEntry carries over the client-specific fields another client
// wrote into a membership: the entry, snapshot, and per-channel custom maps.
// This client reconstructs only the key material it owns from the session, so
// without it a republish silently drops unknown fields the protocol requires
// round-tripping (CORD-02 §8).
func preserveListEntry(next, prev communitylist.Entry) communitylist.Entry {
	next.AddedAt = prev.AddedAt
	// CORD-02 §8: a same-epoch write only sticks when it carries a revision
	// one past the copy it read; unchanged content keeps the read revision.
	next.Current.Rev = prev.Current.Rev
	if !next.Current.SameContent(prev.Current) {
		next.Current.Rev = prev.Current.Rev + 1
	}
	if next.Seed == nil {
		next.Seed = prev.Seed
	} else if prev.Seed != nil {
		next.Seed.Custom = mergeRawFields(prev.Seed.Custom, next.Seed.Custom)
	}
	next.Custom = mergeRawFields(prev.Custom, next.Custom)
	next.Current.Custom = mergeRawFields(prev.Current.Custom, next.Current.Custom)
	for i := range next.Current.Channels {
		for j := range prev.Current.Channels {
			if next.Current.Channels[i].ID == prev.Current.Channels[j].ID {
				next.Current.Channels[i].Custom = mergeRawFields(
					prev.Current.Channels[j].Custom, next.Current.Channels[i].Custom)
				break
			}
		}
	}
	return next
}

// snapshotFromSession captures everything another client needs to rejoin:
// the access roots and the keyed (private) channels.
func snapshotFromSession(s *Session, access community.Access) communitylist.Snapshot {
	snapshot := communitylist.Snapshot{
		Owner:         [32]byte(access.Identity.Owner),
		OwnerSalt:     access.Identity.OwnerSalt,
		CommunityRoot: access.CommunityRoot,
		RootEpoch:     access.RootEpoch,
		ControlRoot:   access.ControlRoot,
		Relays:        append([]string(nil), s.Relays()...),
	}
	if access.ControlPK != (nostr.PubKey{}) {
		pk := [32]byte(access.ControlPK)
		snapshot.ControlPK = &pk
	}
	if meta, ok := s.Metadata(); ok {
		snapshot.Name = meta.Name
	}
	for _, ch := range s.Channels() {
		if ch.Key == nil {
			continue
		}
		snapshot.Channels = append(snapshot.Channels, communitylist.Channel{
			ID:    ch.ID,
			Key:   *ch.Key,
			Epoch: ch.Epoch,
			Name:  s.ChannelName(ch.ID),
		})
	}
	return snapshot
}

// SyncCommunityList fetches the account's self-encrypted Community List
// (CORD-02 §8) from the configured relays, decrypts and merges its fragments,
// and opens a session for every membership this client does not already hold.
// It is how a login — including a NIP-07 one on a fresh device — recovers the
// communities joined elsewhere.
func (c *Client) SyncCommunityList(ctx context.Context, account nostr.PubKey) ([]*Session, error) {
	if c.cfg.Pool == nil {
		return nil, ErrNoPool
	}
	keyer, ok := c.accountSigner(account)
	if !ok {
		return nil, ErrNoAccount
	}
	merged, err := c.fetchCommunityList(ctx, account, keyer)
	if err != nil {
		return nil, err
	}
	// A local leave tombstone wins over a relay that still serves the pre-leave
	// list: drop retired entries so a community left on this device is not
	// re-adopted on the next background sync.
	if local := c.loadLocalTombstones(ctx, account); len(local) > 0 {
		merged = communitylist.Merge([]communitylist.Fragment{merged, {Tombstones: local}})
	}
	log.Printf("concord: community list sync: %d entries, %d tombstones",
		len(merged.Entries), len(merged.Tombstones))
	if len(merged.Entries) == 0 {
		return nil, nil
	}
	var opened []*Session
	for _, entry := range merged.Entries {
		access, channels, names, err := accessFromListEntry(entry)
		if err != nil {
			log.Printf("concord: community list entry %x skipped: %v", entry.CommunityID, err)
			continue
		}
		held := heldRootsFromList(entry.Current)
		log.Printf("concord: community list held roots community=%x count=%d", entry.CommunityID, len(held))
		session, err := c.openSession(account, access, entry.Current.Relays, channels, names)
		if errors.Is(err, ErrSessionExists) {
			// The session is already open, possibly restored with the
			// configured relays before this list was fetched. Adopt the
			// entry's relays and name so the first visit reads where the
			// community actually lives and can show its name.
			if existing, ok := c.SessionFor(account, access.Identity.ID); ok {
				existing.SeedMetadata(ctx, entry.Current.Name, entry.Current.Relays)
				c.seedCommunityOrder(ctx, existing, entry)
				existing.seedHeldRoots(ctx, held)
			}
			continue
		}
		if err != nil {
			log.Printf("concord: community list entry %x not opened: %v", access.Identity.ID, err)
			continue
		}
		session.SeedMetadata(ctx, entry.Current.Name, entry.Current.Relays)
		c.seedCommunityOrder(ctx, session, entry)
		session.seedHeldRoots(ctx, held)
		opened = append(opened, session)
	}
	return opened, nil
}

// heldRoot is one root key the Community List still carries from an earlier
// epoch. Armada publishes these under `held_roots` (one key per root epoch) and
// reads a Public Channel's chat stream under every one of them. Without them a
// session can only derive the current epoch's address, so messages written by
// members still on an earlier root are invisible (CORD-06 §3).
type heldRoot struct {
	Epoch uint64
	Key   [32]byte
}

// heldRootsFromList decodes the Armada `held_roots` extension. The field is
// preserved verbatim in the snapshot's Custom map by the wire layer, so this
// only reads a copy; it never rewrites the list payload.
func heldRootsFromList(snap communitylist.Snapshot) []heldRoot {
	raw, ok := snap.Custom["held_roots"]
	if !ok || len(raw) == 0 {
		return nil
	}
	var rows []struct {
		Epoch uint64 `json:"epoch"`
		Key   string `json:"key"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil
	}
	out := make([]heldRoot, 0, len(rows))
	for _, row := range rows {
		b, err := hex.DecodeString(row.Key)
		if err != nil || len(b) != 32 {
			continue
		}
		var key [32]byte
		copy(key[:], b)
		out = append(out, heldRoot{Epoch: row.Epoch, Key: key})
	}
	return out
}

// seedHeldRoots registers the Chat Plane scopes of every retained root epoch
// for this session's public channels. They are stored as superseded scopes so
// the existing history/read and channel-sync paths cover them unchanged.
func (s *Session) seedHeldRoots(ctx context.Context, roots []heldRoot) {
	if len(roots) == 0 {
		return
	}
	s.mu.Lock()
	access := s.access
	channels := s.channelsLocked()
	s.mu.Unlock()

	changed := false
	for _, root := range roots {
		if root.Epoch == access.RootEpoch || root.Key == access.CommunityRoot {
			continue
		}
		prior := access
		prior.CommunityRoot = root.Key
		prior.RootEpoch = root.Epoch
		for _, ch := range channels {
			if ch.Private {
				continue
			}
			sc, ok := chatScopeForChannel(prior, community.Channel{ID: ch.ID})
			if !ok {
				continue
			}
			s.mu.Lock()
			s.rememberChatScopeLocked(ch.ID, sc)
			s.mu.Unlock()
			changed = true
		}
	}
	if changed {
		if err := s.client.persistChatPast(ctx, s); err != nil {
			s.emitError("held-roots", err)
		}
		log.Printf("concord: seeded held roots community=%x roots=%d channels=%d",
			s.communityID, len(roots), len(channels))
	}
}

// accessFromListEntry converts one merged membership snapshot into the
// member-side access material and its channel key set.
func accessFromListEntry(entry communitylist.Entry) (community.Access, []community.Channel, map[[32]byte]string, error) {
	snap := entry.Current
	access := community.Access{
		Identity: community.Identity{
			ID:        entry.CommunityID,
			Owner:     nostr.PubKey(snap.Owner),
			OwnerSalt: snap.OwnerSalt,
		},
		CommunityRoot: snap.CommunityRoot,
		RootEpoch:     snap.RootEpoch,
	}
	if snap.ControlPK == nil {
		access.Legacy = true
	} else {
		access.ControlPK = nostr.PubKey(*snap.ControlPK)
	}
	if snap.ControlRoot != nil {
		root := *snap.ControlRoot
		access.ControlRoot = &root
	}
	if err := access.Validate(); err != nil {
		return community.Access{}, nil, nil, err
	}
	channels := make([]community.Channel, 0, len(snap.Channels))
	names := map[[32]byte]string{}
	for _, ch := range snap.Channels {
		key := ch.Key
		channels = append(channels, community.Channel{
			ID:      ch.ID,
			Private: true,
			Key:     &key,
			Epoch:   ch.Epoch,
		})
		if ch.Name != "" {
			names[ch.ID] = ch.Name
		}
	}
	return access, channels, names, nil
}

// seedCommunityOrder adopts the rail-order key a Community List entry carries,
// so another device's reorder propagates here. It is last-writer-wins: the
// entry whose edit timestamp is newest wins, with a deterministic key tiebreak
// when the timestamps are equal or unknown (ordering.Newer).
func (c *Client) seedCommunityOrder(ctx context.Context, s *Session, entry communitylist.Entry) {
	remoteKey, ok := ordering.Get(entry.Custom)
	if !ok {
		return
	}
	remoteAt, _ := ordering.GetAt(entry.Custom)
	if !ordering.Newer(remoteAt, s.OrderAt(), s.Order() != "") {
		return
	}
	s.setOrder(remoteKey, remoteAt)
	_ = c.persistCommunityOrder(ctx, s.CommunityID(), s.Account(), remoteKey, remoteAt)
}

// MoveCommunity reorders a membership in the account's self-encrypted
// Community List (CORD-02 §8) by minting a fractional index between the given
// neighbours and republishing the list. Either neighbour may be the zero id to
// mean the start or the end. When a membership has no key yet (first reorder),
// every membership is backfilled once in the current rail order.
func (c *Client) MoveCommunity(ctx context.Context, account nostr.PubKey, id, before, after [32]byte, at nostr.Timestamp) error {
	if c.cfg.Pool == nil {
		return ErrNoPool
	}
	if id == before || id == after {
		return errors.New("client: cannot move a community next to itself")
	}
	ordered := c.accountOrderedSessions(account)
	ids := make([][32]byte, 0, len(ordered))
	for _, s := range ordered {
		ids = append(ids, s.CommunityID())
	}
	if !containsID(ids, id) {
		return fmt.Errorf("client: no open session for community %x", id)
	}
	for _, s := range ordered {
		if s.Order() == "" {
			keys, err := ordering.BetweenN("", "", len(ordered))
			if err != nil {
				return err
			}
			now := int64(c.Now())
			for i, target := range ordered {
				target.setOrder(keys[i], now)
				if err := c.persistCommunityOrder(ctx, target.CommunityID(), account, keys[i], now); err != nil {
					return err
				}
			}
			break
		}
	}

	orderByID := make(map[[32]byte]string, len(ordered))
	for _, s := range ordered {
		orderByID[s.CommunityID()] = s.Order()
	}
	beforeKey, afterKey := "", ""
	if before != ([32]byte{}) {
		k, ok := orderByID[before]
		if !ok {
			return fmt.Errorf("client: unknown before community %x", before)
		}
		beforeKey = k
	}
	if after != ([32]byte{}) {
		k, ok := orderByID[after]
		if !ok {
			return fmt.Errorf("client: unknown after community %x", after)
		}
		afterKey = k
	}
	key, err := ordering.Between(beforeKey, afterKey)
	if err != nil {
		return err
	}
	target, ok := c.SessionFor(account, id)
	if !ok {
		return fmt.Errorf("client: no open session for community %x", id)
	}
	now := int64(c.Now())
	target.setOrder(key, now)
	if err := c.persistCommunityOrder(ctx, id, account, key, now); err != nil {
		return err
	}
	// Best-effort republish to the account's own relays and the stock
	// dictionary relays (never a community's): the rail order is personal, and
	// the local value is already persisted. A relay that rejects the list (or an
	// external account that cannot sign NIP-42) must not fail the reorder.
	_ = c.publishCommunityListTo(ctx, account, at, nil, c.personalListRelays(ctx, account))
	return nil
}
