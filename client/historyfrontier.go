package client

import (
	"context"
	"encoding/hex"
	"encoding/json"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// historyFrontier is the deepest cursor at which a relay probe proved that
// wraps older than it exist. The store is trimmed, so its own end says nothing
// about the relays: without this proof a page that the store already holds but
// that sits at the store's bottom had to re-ask the relays before answering
// "more" (one round-trip per warm boundary, GUI-27 follow-up).
//
// The proof is monotone in the useful direction: wraps older than X are also
// older than any cursor at or newer than X, so one probe covers every later
// read of the same boundary. Only positive proofs are recorded; a probe that
// finds nothing is not stored, because that answer would hide history a relay
// added later (and the reader stops asking once "more" is false anyway).
type historyFrontier struct {
	At wire.Millis `json:"at"`
	ID string      `json:"id,omitempty"`
}

// covers reports whether the frontier proves that wraps older than c exist. The
// cursor comparison matches HistoryBefore's ordering: milliseconds first, then
// the rumor id inside the same millisecond.
func (f historyFrontier) covers(c HistoryCursor) bool {
	if f.At == 0 || c.At == 0 {
		return false
	}
	if f.At != c.At {
		return f.At < c.At
	}
	if f.ID == "" || c.ID == (nostr.ID{}) {
		// Same millisecond with no id tiebreak: the boundary second is the bind,
		// which is exactly what the probe covered.
		return true
	}
	return f.ID <= c.ID.Hex()
}

func frontierPersistKey(account nostr.PubKey, communityID [32]byte) string {
	return "concord/frontier/" + account.Hex() + "/" + hex.EncodeToString(communityID[:])
}

// loadFrontiers returns the persisted per-channel history frontiers, reading the
// blob at most once per session.
func (s *Session) loadFrontiers(ctx context.Context) map[[32]byte]historyFrontier {
	s.mu.Lock()
	if s.frontiersLoaded {
		out := s.frontiers
		s.mu.Unlock()
		return out
	}
	s.frontiersLoaded = true
	s.mu.Unlock()

	if s.client.cfg.Store == nil {
		return nil
	}
	raw, ok, err := s.client.cfg.Store.Blob(ctx, frontierPersistKey(s.account, s.communityID))
	if err != nil || !ok || len(raw) == 0 {
		return nil
	}
	var decoded map[string]historyFrontier
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil
	}
	out := make(map[[32]byte]historyFrontier, len(decoded))
	for key, f := range decoded {
		id, err := parseHex32(key)
		if err != nil {
			continue
		}
		out[id] = f
	}
	s.mu.Lock()
	s.frontiers = out
	s.mu.Unlock()
	return out
}

// historyFrontier returns the recorded proof for one channel, if any.
func (s *Session) historyFrontier(ctx context.Context, channelID [32]byte) (historyFrontier, bool) {
	s.mu.Lock()
	if s.frontiersLoaded {
		f, ok := s.frontiers[channelID]
		s.mu.Unlock()
		return f, ok
	}
	s.mu.Unlock()
	f, ok := s.loadFrontiers(ctx)[channelID]
	return f, ok
}

// noteHistoryFrontier records that the relays held wraps older than cursor, so a
// later read at or above that cursor can answer without another probe.
// Best-effort: a store failure only costs the probe it was meant to save.
func (s *Session) noteHistoryFrontier(ctx context.Context, channelID [32]byte, cursor HistoryCursor) {
	if cursor.isZero() || s.client.cfg.Store == nil {
		return
	}
	// Load first: noting into a not-yet-loaded map would rewrite the blob with
	// this channel alone and drop every other channel's persisted frontier.
	_ = s.loadFrontiers(ctx)
	entry := historyFrontier{At: cursor.At, ID: cursor.ID.Hex()}
	s.mu.Lock()
	if s.frontiers == nil {
		s.frontiers = map[[32]byte]historyFrontier{}
	}
	s.frontiers[channelID] = entry
	encoded := make(map[string]historyFrontier, len(s.frontiers))
	for id, f := range s.frontiers {
		encoded[hex.EncodeToString(id[:])] = f
	}
	s.mu.Unlock()
	raw, err := json.Marshal(encoded)
	if err != nil {
		return
	}
	_ = s.client.cfg.Store.PutBlob(ctx, frontierPersistKey(s.account, s.communityID), raw)
}
