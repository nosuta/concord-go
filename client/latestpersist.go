package client

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// latestWatermark persists one channel's newest-message scan so a warm rail
// build does not re-query and re-decrypt the channel's newest wraps. NewestID
// is the id of the channel's current Chat-Plane scope's newest stored wrap at
// scan time: if it is unchanged, no newer wrap was stored, so the scan result
// (At/Found) is still the latest. A late arrival with an older timestamp cannot
// change the newest id and cannot change "latest", so the bound is sound.
type latestWatermark struct {
	NewestID  string          `json:"newest_id,omitempty"`
	At        wire.Millis     `json:"at"`
	Found     bool            `json:"found"`
	ExpiresAt nostr.Timestamp `json:"expires_at,omitempty"`
}

// valid reports whether the watermark is still usable: a cached entry whose
// newest message (if a disappearing one) has not expired.
func (w latestWatermark) valid(now time.Time) bool {
	if w.ExpiresAt != 0 && int64(w.ExpiresAt) <= now.Unix() {
		return false
	}
	return true
}

func latestPersistKey(account nostr.PubKey, communityID [32]byte) string {
	return "concord/latest/" + account.Hex() + "/" + hex.EncodeToString(communityID[:])
}

// loadLatestPersist returns the persisted per-channel watermarks, reading the
// blob at most once per session.
func (s *Session) loadLatestPersist(ctx context.Context) map[[32]byte]latestWatermark {
	s.mu.Lock()
	if s.latestPersistLoaded {
		out := s.latestPersist
		s.mu.Unlock()
		return out
	}
	s.latestPersistLoaded = true
	s.mu.Unlock()

	if s.client.cfg.Store == nil {
		return nil
	}
	raw, ok, err := s.client.cfg.Store.Blob(ctx, latestPersistKey(s.account, s.communityID))
	if err != nil || !ok || len(raw) == 0 {
		return nil
	}
	var decoded map[string]latestWatermark
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil
	}
	out := make(map[[32]byte]latestWatermark, len(decoded))
	for key, wm := range decoded {
		id, err := parseHex32(key)
		if err != nil {
			continue
		}
		out[id] = wm
	}
	s.mu.Lock()
	s.latestPersist = out
	s.mu.Unlock()
	return out
}

// saveLatestPersist records one channel's watermark and rewrites the blob.
// Best-effort: a store failure only costs a rescan later.
func (s *Session) saveLatestPersist(ctx context.Context, channelID [32]byte, wm latestWatermark) {
	if s.client.cfg.Store == nil {
		return
	}
	s.mu.Lock()
	if s.latestPersist == nil {
		s.latestPersist = map[[32]byte]latestWatermark{}
	}
	s.latestPersist[channelID] = wm
	encoded := make(map[string]latestWatermark, len(s.latestPersist))
	for id, entry := range s.latestPersist {
		encoded[hex.EncodeToString(id[:])] = entry
	}
	s.mu.Unlock()
	raw, err := json.Marshal(encoded)
	if err != nil {
		return
	}
	_ = s.client.cfg.Store.PutBlob(ctx, latestPersistKey(s.account, s.communityID), raw)
}

// forgetLatest drops the cached and persisted newest-message scan for the given
// channels so the next LatestMessageAt recomputes them from the store. Ingest
// paths that store chat wraps outside ApplyOpened use it: the persisted
// watermark is only trusted while the channel's newest stored wrap id is
// unchanged, and a message in the same wall-clock second (the wrap's created_at
// has second resolution) can leave that id where it was.
func (s *Session) forgetLatest(ctx context.Context, channels map[[32]byte]struct{}) {
	if len(channels) == 0 {
		return
	}
	// Load once: deleting only from a not-yet-loaded map would let a later warm
	// read resurrect the stale scan from the blob.
	_ = s.loadLatestPersist(ctx)
	s.mu.Lock()
	for channel := range channels {
		delete(s.latest, channel)
		delete(s.latestPersist, channel)
	}
	encoded := make(map[string]latestWatermark, len(s.latestPersist))
	for id, entry := range s.latestPersist {
		encoded[hex.EncodeToString(id[:])] = entry
	}
	s.mu.Unlock()
	if s.client.cfg.Store == nil {
		return
	}
	raw, err := json.Marshal(encoded)
	if err != nil {
		return
	}
	_ = s.client.cfg.Store.PutBlob(ctx, latestPersistKey(s.account, s.communityID), raw)
}

// newestStoredWrapID returns the hex id of a scope's newest stored wrap, or ""
// when the scope holds none. It is one indexed query and no decrypt.
func (s *Session) newestStoredWrapID(ctx context.Context, scope planeScope) (string, error) {
	ids, err := s.client.cfg.Store.IDs(ctx, s.scope(scope.address), store.Query{Descending: true, Limit: 1})
	if err != nil {
		return "", err
	}
	if len(ids) == 0 {
		return "", nil
	}
	return ids[0].Hex(), nil
}

// storeLatestCache seeds the in-memory latest-message cache from a persisted
// watermark so later rail builds are an O(1) map lookup.
func (s *Session) storeLatestCache(channelID [32]byte, wm latestWatermark) {
	s.mu.Lock()
	if s.latest == nil {
		s.latest = map[[32]byte]latestMessage{}
	}
	s.latest[channelID] = latestMessage{at: wm.At, expiresAt: wm.ExpiresAt, found: wm.Found, cached: true}
	s.mu.Unlock()
}
