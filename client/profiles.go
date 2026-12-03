package client

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip19"
)

// profileTTL bounds how long a fetched kind-0 profile is trusted before it is
// fetched again. Metadata changes rarely, so a short cache keeps the GUI from
// re-querying every author on each screen load. A miss is cached for the same
// window so an author with no metadata is not re-fetched on every screen.
const profileTTL = 10 * time.Minute

// profileCacheDefaultMax bounds how many kind-0 profiles (and their derived
// name-index entries) the client keeps in memory. It is generous enough to hold
// a large memberlist's metadata during one name search, while still capping a
// long-lived session so profiles cannot accumulate without bound.
const profileCacheDefaultMax = 10000

// profileEOSEWait bounds how long a profile lookup waits for a relay's stored
// events before giving up. The engine may do two hops (the requested relays,
// then the authors' outboxes), so a shorter wait than the pool default keeps a
// silent relay from stalling the whole lookup.
const profileEOSEWait = 4 * time.Second

// profileRefreshTimeout bounds one background refresh pass. It is longer than a
// foreground lookup because a stale profile is already displayed, so the pass
// may afford the NIP-65 outbox hop without delaying a caller.
const profileRefreshTimeout = 20 * time.Second

// profileRefreshChunk caps how many authors one background refresh query
// covers, matching the member warm-up chunk so a large memberlist refreshes in
// bounded relay queries.
const profileRefreshChunk = 200

// profileBlobPrefix keys a persisted profile snapshot in the store's blob side
// table, one entry per author.
const profileBlobPrefix = "concord/profile/"

// Profile is the local view of one account's kind-0 metadata (NIP-01). Every
// field is optional: authors publish only what they care about.
type Profile struct {
	PubKey      nostr.PubKey
	Name        string
	DisplayName string
	About       string
	Picture     string
	NIP05       string
	// Bot reports the NIP-24 "bot" flag: the author self-identifies as an
	// automated account. It is a client-independent signal (Armada's "Bot"
	// badge), unlike a role named "bot".
	Bot       bool
	UpdatedAt nostr.Timestamp
	// raw is the exact kind-0 content this profile was parsed from. It is kept
	// so an edit can republish keys this engine does not model (banner, lud16,
	// website, ...) even when the relays cannot be read at that moment, and so
	// the merged content survives a restart.
	raw string
}

// Label returns the best human-readable handle: the display name, then the
// name, then an empty string. Callers fall back to a shortened key.
func (p Profile) Label() string {
	if p.DisplayName != "" {
		return p.DisplayName
	}
	return p.Name
}

// profileContent is the JSON body of a kind-0 event. Unknown fields are
// ignored, matching the permissive NIP-01 shape.
type profileContent struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	About       string `json:"about"`
	Picture     string `json:"picture"`
	NIP05       string `json:"nip05"`
	Bot         bool   `json:"bot"`
}

// profileCacheEntry is one cached profile with the time it was stored. A zero
// profile records a completed lookup that found nothing, so a metadata-less
// author is not re-fetched.
type profileCacheEntry struct {
	profile Profile
	at      time.Time
}

// profileRecord is the persisted form of one profile snapshot. Found is false
// for a completed lookup that resolved no metadata, so a metadata-less author
// is not re-fetched on the next start; FetchedAt is the local time the lookup
// finished, so an offline start can decide what to refresh lazily.
type profileRecord struct {
	Name        string `json:"name,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	About       string `json:"about,omitempty"`
	Picture     string `json:"picture,omitempty"`
	NIP05       string `json:"nip05,omitempty"`
	Bot         bool   `json:"bot,omitempty"`
	UpdatedAt   int64  `json:"updated_at,omitempty"`
	// Raw is the exact event content, so a profile edit can merge fields this
	// engine does not model even if the relays are unreachable.
	Raw       string `json:"raw,omitempty"`
	FetchedAt int64  `json:"fetched_at"`
	Found     bool   `json:"found,omitempty"`
}

// profileBlobKey is the store key a profile snapshot is persisted under.
func profileBlobKey(pk nostr.PubKey) string {
	return profileBlobPrefix + pk.Hex()
}

// encodeProfileRecord snapshots one cache entry for persistence.
func encodeProfileRecord(entry profileCacheEntry) profileRecord {
	rec := profileRecord{FetchedAt: entry.at.Unix()}
	p := entry.profile
	if p.PubKey == (nostr.PubKey{}) {
		return rec
	}
	return profileRecord{
		Name:        p.Name,
		DisplayName: p.DisplayName,
		About:       p.About,
		Picture:     p.Picture,
		NIP05:       p.NIP05,
		Bot:         p.Bot,
		UpdatedAt:   int64(p.UpdatedAt),
		Raw:         p.raw,
		FetchedAt:   rec.FetchedAt,
		Found:       true,
	}
}

// decodeProfileRecord rebuilds a cache entry from its persisted form. It
// reports false for a value that does not decode, so a corrupt row is ignored
// (and re-fetched) rather than trusted.
func decodeProfileRecord(pk nostr.PubKey, raw []byte) (profileCacheEntry, bool) {
	var rec profileRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return profileCacheEntry{}, false
	}
	entry := profileCacheEntry{at: time.Unix(rec.FetchedAt, 0)}
	if rec.Found {
		entry.profile = Profile{
			PubKey:      pk,
			Name:        rec.Name,
			DisplayName: rec.DisplayName,
			About:       rec.About,
			Picture:     rec.Picture,
			NIP05:       rec.NIP05,
			Bot:         rec.Bot,
			UpdatedAt:   nostr.Timestamp(rec.UpdatedAt),
			raw:         rec.Raw,
		}
	}
	return entry, true
}

// ProfileMatch is one hit from the kind-0 name index: the pubkey and how well
// it matched (lower rank is better).
type ProfileMatch struct {
	PubKey nostr.PubKey
	// Rank: 0 label prefix, 1 label substring, 2 shortened-npub prefix.
	Rank int
}

// MatchProfileNames returns every cached author whose kind-0 label matches
// query (case-insensitive prefix or substring) or whose shortened npub starts
// with it, ranked. It never fetches: callers warm the cache with FetchProfiles
// first (a name search does this bounded, best-effort). It is a single-lock
// scan over the distinct indexed labels, so it does not take the profile lock
// once per member.
func (c *Client) MatchProfileNames(query string) []ProfileMatch {
	q := normalizeProfileLabel(query)
	if q == "" {
		return nil
	}
	c.profileMu.Lock()
	defer c.profileMu.Unlock()
	rank := make(map[nostr.PubKey]int)
	for label, pks := range c.nameIndex {
		var r int
		switch {
		case strings.HasPrefix(label, q):
			r = 0
		case strings.Contains(label, q):
			r = 1
		default:
			continue
		}
		for pk := range pks {
			if current, ok := rank[pk]; !ok || r < current {
				rank[pk] = r
			}
		}
	}
	// The shortened npub is 7 characters, so a longer query cannot be one.
	if len(q) <= 7 {
		for short, pks := range c.shortIndex {
			if !strings.HasPrefix(short, q) {
				continue
			}
			for pk := range pks {
				if _, ok := rank[pk]; !ok {
					rank[pk] = 2
				}
			}
		}
	}
	if len(rank) == 0 {
		return nil
	}
	out := make([]ProfileMatch, 0, len(rank))
	for pk, r := range rank {
		out = append(out, ProfileMatch{PubKey: pk, Rank: r})
	}
	return out
}

// normalizeProfileLabel lowercases and trims a label so the index and the query
// compare the same way.
func normalizeProfileLabel(label string) string {
	return strings.ToLower(strings.TrimSpace(label))
}

// shortNpub returns the first 7 bech32 data characters of a pubkey's npub, the
// placeholder name the UI shows when there is no profile (GUI-52).
func shortNpub(pk nostr.PubKey) string {
	const prefix = "npub1"
	npub := nip19.EncodeNpub(pk)
	if !strings.HasPrefix(npub, prefix) {
		return npub
	}
	body := npub[len(prefix):]
	if len(body) > 7 {
		return body[:7]
	}
	return body
}

// storeProfileLocked caches a profile, refreshes its index entries, and moves
// it to the front of the LRU. Callers must hold profileMu.
func (c *Client) storeProfileLocked(pk nostr.PubKey, profile Profile, at time.Time) {
	// raw is the full kind-0 JSON. Only the client's own accounts can republish
	// it (ProfilePublish merges unknown fields), so retaining it for every
	// cached author would duplicate the profile body and can dominate the Web
	// worker's heap with a large profile cache.
	if profile.raw != "" {
		c.mu.RLock()
		_, own := c.accounts[pk]
		c.mu.RUnlock()
		if !own {
			profile.raw = ""
		}
	}
	c.profileCache[pk] = profileCacheEntry{profile: profile, at: at}
	if node, ok := c.profileNodes[pk]; ok {
		c.profileLRU.MoveToFront(node)
	} else {
		c.profileNodes[pk] = c.profileLRU.PushFront(pk)
	}
	c.indexProfileLocked(pk, profile)
}

// indexProfileLocked keeps the name/short indexes in sync with one cached
// profile, replacing the entry if its label changed. Callers must hold
// profileMu.
func (c *Client) indexProfileLocked(pk nostr.PubKey, profile Profile) {
	label := normalizeProfileLabel(profile.Label())
	if old, ok := c.nameOf[pk]; ok && old != label {
		removeIndex(c.nameIndex, old, pk)
		delete(c.nameOf, pk)
	}
	if label != "" {
		if _, ok := c.nameOf[pk]; !ok {
			addIndex(c.nameIndex, label, pk)
			c.nameOf[pk] = label
		}
	}
	// The shortened npub is derived from the key, so index it once.
	if _, ok := c.shortOf[pk]; !ok {
		short := shortNpub(pk)
		addIndex(c.shortIndex, short, pk)
		c.shortOf[pk] = short
	}
}

// removeProfileLocked drops a profile and every index entry derived from it.
// Callers must hold profileMu.
func (c *Client) removeProfileLocked(pk nostr.PubKey) {
	delete(c.profileCache, pk)
	if node, ok := c.profileNodes[pk]; ok {
		c.profileLRU.Remove(node)
		delete(c.profileNodes, pk)
	}
	if label, ok := c.nameOf[pk]; ok {
		removeIndex(c.nameIndex, label, pk)
		delete(c.nameOf, pk)
	}
	if short, ok := c.shortOf[pk]; ok {
		removeIndex(c.shortIndex, short, pk)
		delete(c.shortOf, pk)
	}
}

// evictProfilesLocked trims the cache to profileCacheMax, oldest first.
// Callers must hold profileMu.
func (c *Client) evictProfilesLocked() {
	for c.profileLRU.Len() > c.profileCacheMax {
		oldest := c.profileLRU.Back()
		if oldest == nil {
			return
		}
		c.removeProfileLocked(oldest.Value.(nostr.PubKey))
	}
}

func addIndex(index map[string]map[nostr.PubKey]struct{}, key string, pk nostr.PubKey) {
	set := index[key]
	if set == nil {
		set = map[nostr.PubKey]struct{}{}
		index[key] = set
	}
	set[pk] = struct{}{}
}

func removeIndex(index map[string]map[nostr.PubKey]struct{}, key string, pk nostr.PubKey) {
	set := index[key]
	if set == nil {
		return
	}
	delete(set, pk)
	if len(set) == 0 {
		delete(index, key)
	}
}

// FetchProfiles returns the kind-0 metadata for pubkeys, fetched from the
// configured relays and, for authors not found there, their NIP-65 outboxes.
// Missing or malformed profiles are simply omitted, so the call is best-effort
// and never fails on a single bad event. Results are cached briefly; a caller
// that ignores unknown keys shows a shortened key.
func (c *Client) FetchProfiles(ctx context.Context, pubkeys []nostr.PubKey) ([]Profile, error) {
	profiles := c.profiles(ctx, c.cfg.Relays, pubkeys)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return profiles, nil
}

// FetchProfiles returns the kind-0 metadata for pubkeys from the community's
// relays plus the configured defaults. It mirrors Client.FetchProfiles but
// prefers the relays this community actually lives on.
func (s *Session) FetchProfiles(ctx context.Context, pubkeys []nostr.PubKey) ([]Profile, error) {
	relays := mergeRelays(s.Relays(), s.client.cfg.Relays)
	profiles := s.client.profiles(ctx, relays, pubkeys)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return profiles, nil
}

// profiles resolves pubkeys to profiles. It serves the in-memory cache first,
// then the persisted L2 snapshots — even a stale one, so an offline start still
// paints names and avatars — and refreshes the stale snapshots in the
// background. Only authors with no snapshot at all take the synchronous relay
// path. A completed lookup that found nothing is cached as a zero profile (and
// persisted) so it is not repeated.
func (c *Client) profiles(ctx context.Context, relays []string, pubkeys []nostr.PubKey) []Profile {
	unique := make([]nostr.PubKey, 0, len(pubkeys))
	seen := make(map[nostr.PubKey]bool, len(pubkeys))
	for _, pk := range pubkeys {
		if pk == nostr.ZeroPK || seen[pk] {
			continue
		}
		seen[pk] = true
		unique = append(unique, pk)
	}
	if len(unique) == 0 {
		return nil
	}

	now := c.cfg.Now()
	result := make(map[nostr.PubKey]Profile, len(unique))
	var missing []nostr.PubKey
	c.profileMu.Lock()
	for _, pk := range unique {
		if entry, ok := c.profileCache[pk]; ok && now.Sub(entry.at) < profileTTL {
			if node, ok := c.profileNodes[pk]; ok {
				c.profileLRU.MoveToFront(node)
			}
			if entry.profile.PubKey != (nostr.PubKey{}) {
				result[pk] = entry.profile
			}
			continue
		}
		missing = append(missing, pk)
	}
	c.profileMu.Unlock()

	if len(missing) == 0 {
		return collectProfiles(unique, result)
	}

	// Serve persisted snapshots immediately and mark the stale ones for a lazy
	// refresh; collect authors with no snapshot at all for a synchronous fetch.
	var (
		cold  []nostr.PubKey
		stale []nostr.PubKey
		known = make(map[nostr.PubKey]Profile, len(missing))
	)
	persisted := c.loadPersistedProfiles(ctx, missing)
	c.profileMu.Lock()
	for _, pk := range missing {
		entry, ok := persisted[pk]
		if !ok {
			cold = append(cold, pk)
			continue
		}
		c.storeProfileLocked(pk, entry.profile, entry.at)
		known[pk] = entry.profile
		if entry.profile.PubKey != (nostr.PubKey{}) {
			result[pk] = entry.profile
		}
		if now.Sub(entry.at) >= profileTTL {
			stale = append(stale, pk)
		}
	}
	c.evictProfilesLocked()
	c.profileMu.Unlock()

	if len(cold) > 0 {
		fetched := c.fetchProfiles(ctx, relays, cold)
		// Only record a completed lookup: a cancelled fetch (a slow relay hit
		// the deadline) must not cache a miss that would hide the profile for
		// the whole TTL.
		if ctx.Err() == nil {
			entries := make(map[nostr.PubKey]profileCacheEntry, len(cold))
			c.profileMu.Lock()
			for _, pk := range cold {
				profile := fetched[pk]
				c.storeProfileLocked(pk, profile, now)
				entries[pk] = profileCacheEntry{profile: profile, at: now}
				if profile.PubKey != (nostr.PubKey{}) {
					result[pk] = profile
				}
			}
			c.evictProfilesLocked()
			c.profileMu.Unlock()
			c.persistProfileEntries(entries)
		} else {
			for pk, profile := range fetched {
				result[pk] = profile
			}
		}
	}
	if len(stale) > 0 {
		c.refreshProfilesAsync(relays, stale, known)
	}

	return collectProfiles(unique, result)
}

// collectProfiles returns the resolved profiles in the caller's input order.
func collectProfiles(order []nostr.PubKey, result map[nostr.PubKey]Profile) []Profile {
	out := make([]Profile, 0, len(result))
	for _, pk := range order {
		if profile, ok := result[pk]; ok {
			out = append(out, profile)
		}
	}
	return out
}

// loadPersistedProfiles reads the L2 snapshots for pubkeys in one batched store
// call. A missing or corrupt row is simply absent, so the caller treats it as a
// cold lookup.
func (c *Client) loadPersistedProfiles(ctx context.Context, pubkeys []nostr.PubKey) map[nostr.PubKey]profileCacheEntry {
	if c.cfg.Store == nil || len(pubkeys) == 0 {
		return nil
	}
	keys := make([]string, 0, len(pubkeys))
	byKey := make(map[string]nostr.PubKey, len(pubkeys))
	for _, pk := range pubkeys {
		key := profileBlobKey(pk)
		keys = append(keys, key)
		byKey[key] = pk
	}
	blobs, err := c.cfg.Store.Blobs(ctx, keys)
	if err != nil || len(blobs) == 0 {
		return nil
	}
	out := make(map[nostr.PubKey]profileCacheEntry, len(blobs))
	for key, raw := range blobs {
		pk, ok := byKey[key]
		if !ok {
			continue
		}
		if entry, ok := decodeProfileRecord(pk, raw); ok {
			out[pk] = entry
		}
	}
	return out
}

// persistProfileEntries writes the snapshots of a freshly resolved batch (hits
// and misses) to the store's blob side table.
func (c *Client) persistProfileEntries(entries map[nostr.PubKey]profileCacheEntry) {
	if c.cfg.Store == nil || len(entries) == 0 {
		return
	}
	for pk, entry := range entries {
		raw, err := json.Marshal(encodeProfileRecord(entry))
		if err != nil {
			continue
		}
		if err := c.cfg.Store.PutBlob(c.bgCtx, profileBlobKey(pk), raw); err != nil {
			return
		}
	}
}

// refreshProfilesAsync re-fetches stale authors in the background, updates the
// L2 snapshots and the in-memory cache, and publishes a ProfilesEvent for the
// authors whose metadata it resolved so a frontend can repaint. A burst of
// lookups coalesces: authors already being refreshed are skipped. known holds
// the snapshot the caller displayed, so a transient empty response keeps it
// instead of blanking the name.
func (c *Client) refreshProfilesAsync(relays []string, pubkeys []nostr.PubKey, known map[nostr.PubKey]Profile) {
	if c.cfg.Pool == nil || len(relays) == 0 || len(pubkeys) == 0 {
		return
	}

	c.profileMu.Lock()
	var todo []nostr.PubKey
	for _, pk := range pubkeys {
		if _, ok := c.profileRefreshing[pk]; ok {
			continue
		}
		c.profileRefreshing[pk] = struct{}{}
		todo = append(todo, pk)
	}
	c.profileMu.Unlock()
	if len(todo) == 0 {
		return
	}

	c.bgMu.Lock()
	c.bgWG.Add(1)
	c.bgMu.Unlock()
	go func() {
		defer c.bgWG.Done()
		defer func() {
			c.profileMu.Lock()
			for _, pk := range todo {
				delete(c.profileRefreshing, pk)
			}
			c.profileMu.Unlock()
		}()
		// A Close that raced the registration cancelled the context; stop
		// before touching the store it may already have released.
		if c.bgCtx.Err() != nil {
			return
		}

		ctx, cancel := context.WithTimeout(c.bgCtx, profileRefreshTimeout)
		defer cancel()
		now := c.cfg.Now()
		var refreshed []nostr.PubKey
		for start := 0; start < len(todo); start += profileRefreshChunk {
			end := start + profileRefreshChunk
			if end > len(todo) {
				end = len(todo)
			}
			chunk := todo[start:end]
			fetched := c.fetchProfiles(ctx, relays, chunk)
			if ctx.Err() != nil {
				return
			}
			entries := make(map[nostr.PubKey]profileCacheEntry, len(chunk))
			c.profileMu.Lock()
			for _, pk := range chunk {
				profile, ok := fetched[pk]
				if !ok {
					// A transient empty response must not blank a known
					// profile: keep the snapshot the caller displayed and
					// refresh only its timestamp, so it is not re-fetched until
					// the next TTL window.
					profile = known[pk]
				}
				c.storeProfileLocked(pk, profile, now)
				entries[pk] = profileCacheEntry{profile: profile, at: now}
				if ok && profile.PubKey != (nostr.PubKey{}) {
					refreshed = append(refreshed, pk)
				}
			}
			c.evictProfilesLocked()
			c.profileMu.Unlock()
			c.persistProfileEntries(entries)
		}
		if len(refreshed) > 0 {
			c.bus.Publish(ProfilesEvent{PubKeys: refreshed})
		}
	}()
}

// fetchProfiles queries the given relays for kind-0 events. It returns the
// newest valid, well-formed profile per author. Profiles are published to the
// community relays as well as the author's outbox, so a community lookup no
// longer has to resolve each author's NIP-65 list and fan out to their outboxes.
func (c *Client) fetchProfiles(ctx context.Context, relays []string, pubkeys []nostr.PubKey) map[nostr.PubKey]Profile {
	out := map[nostr.PubKey]Profile{}
	if c.cfg.Pool == nil || len(relays) == 0 || len(pubkeys) == 0 {
		return out
	}
	mergeProfiles(out, c.queryProfiles(ctx, relays, pubkeys))

	// The account's own profile normally also lives on its NIP-65 write relays,
	// which are not necessarily the configured set (the Community List's
	// relays, a community's relays). The profile editor republishes what the UI
	// loaded, so a miss here could clear fields the user never saw: own
	// metadata always gets the outbox hop.
	var own []nostr.PubKey
	for _, pk := range pubkeys {
		if _, ok := out[pk]; ok {
			continue
		}
		if _, isAccount := c.accountSigner(pk); !isAccount {
			continue
		}
		own = append(own, pk)
	}
	for _, pk := range own {
		if write := c.accountWriteRelays(ctx, pk); len(write) > 0 {
			mergeProfiles(out, c.queryProfiles(ctx, write, []nostr.PubKey{pk}))
		}
	}
	return out
}

// ProfileFromEvent parses a kind-0 event into a Profile. It reports false for a
// non-profile event or malformed JSON, so a reference preview can reuse the
// same parser as the profile lookup (GUI-58).
func ProfileFromEvent(ev nostr.Event) (Profile, bool) {
	if ev.Kind != nostr.KindProfileMetadata {
		return Profile{}, false
	}
	var content profileContent
	if err := json.Unmarshal([]byte(ev.Content), &content); err != nil {
		return Profile{}, false
	}
	return Profile{
		PubKey:      ev.PubKey,
		Name:        strings.TrimSpace(content.Name),
		DisplayName: strings.TrimSpace(content.DisplayName),
		About:       strings.TrimSpace(content.About),
		Picture:     strings.TrimSpace(content.Picture),
		NIP05:       strings.TrimSpace(content.NIP05),
		Bot:         content.Bot,
		UpdatedAt:   ev.CreatedAt,
		raw:         ev.Content,
	}, true
}

// queryProfiles runs one kind-0 query over relays, keeping the newest verified
// event per author. A relay could return a forged event, so each is checked for
// a matching author, id, and signature before it is trusted.
func (c *Client) queryProfiles(ctx context.Context, relays []string, pubkeys []nostr.PubKey) map[nostr.PubKey]Profile {
	out := map[nostr.PubKey]Profile{}
	if len(relays) == 0 || len(pubkeys) == 0 {
		return out
	}
	wanted := make(map[nostr.PubKey]bool, len(pubkeys))
	for _, pk := range pubkeys {
		wanted[pk] = true
	}
	filter := nostr.Filter{
		Kinds:   []nostr.Kind{nostr.KindProfileMetadata},
		Authors: pubkeys,
	}
	opts := nostr.SubscriptionOptions{MaxWaitForEOSE: profileEOSEWait}
	for result := range c.cfg.Pool.FetchMany(ctx, relays, filter, opts) {
		evt := result.Event
		if !wanted[evt.PubKey] || !evt.CheckID() || !evt.VerifySignature() {
			continue
		}
		if existing, ok := out[evt.PubKey]; ok && existing.UpdatedAt >= evt.CreatedAt {
			continue
		}
		if profile, ok := ProfileFromEvent(evt); ok {
			out[evt.PubKey] = profile
		}
	}
	return out
}

// mergeProfiles keeps the newest profile per author from src in dst.
func mergeProfiles(dst, src map[nostr.PubKey]Profile) {
	for pk, profile := range src {
		if existing, ok := dst[pk]; !ok || existing.UpdatedAt < profile.UpdatedAt {
			dst[pk] = profile
		}
	}
}
