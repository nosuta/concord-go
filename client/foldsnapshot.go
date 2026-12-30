package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

// foldSnapshotVersion tags the legacy JSON fold snapshot blob; a mismatch
// discards it and the client folds normally. New writes use the framed
// format below (foldSnapshotFramedVersion), which stores the raw state
// bytes behind a 1-byte version and the 32-byte digest so persisting does
// not re-marshal the whole state into a second full copy — the snapshot of
// a large community is itself tens of MiB, and doubling it on every sync
// was a standing peak on the Web worker.
const foldSnapshotVersion = 1

const foldSnapshotFramedVersion = 2

// foldSnapshotBlob persists a community's folded state together with the digest
// of the wrap ids it was folded from. On a warm open the digest is recomputed
// from the store: when it matches, the state is restored instead of re-folded
// (the expensive part of a warm open on the single Web worker, R2/P2-A).
type foldSnapshotBlob struct {
	Version int             `json:"version"`
	Digest  string          `json:"digest"`
	State   json.RawMessage `json:"state"`
}

func foldSnapshotKey(account nostr.PubKey, communityID [32]byte) string {
	return "concord/fold/" + account.Hex() + "/" + hex.EncodeToString(communityID[:])
}

// foldStateScopes keeps only the planes the fold snapshot covers: Control,
// Guestbook, and the dissolution tombstone. Chat planes are history and the
// rekey watch is adopted separately.
func foldStateScopes(scopes []planeScope) []planeScope {
	out := make([]planeScope, 0, len(scopes))
	for _, sc := range scopes {
		if sc.rekey || sc.channelRekey || sc.plane == community.PlaneChat {
			continue
		}
		out = append(out, sc)
	}
	return out
}

// foldDigest hashes the sorted ids of the wraps stored for the state planes and
// returns that set, so a restored snapshot can be validated against exactly the
// wraps a fold would have consumed.
func (s *Session) foldDigest(ctx context.Context, scopes []planeScope) (string, map[nostr.ID]struct{}, error) {
	var ids []nostr.ID
	for _, sc := range scopes {
		scopeIDs, err := s.client.cfg.Store.IDs(ctx, s.scope(sc.address), store.Query{})
		if err != nil {
			return "", nil, err
		}
		ids = append(ids, scopeIDs...)
	}
	sort.Slice(ids, func(i, j int) bool { return bytes.Compare(ids[i][:], ids[j][:]) < 0 })
	h := sha256.New()
	set := make(map[nostr.ID]struct{}, len(ids))
	for _, id := range ids {
		h.Write(id[:])
		set[id] = struct{}{}
	}
	return hex.EncodeToString(h.Sum(nil)), set, nil
}

// restoreFoldSnapshot restores the persisted fold when it matches the stored
// wraps, marking them folded so the live wire skips re-opening them. It returns
// false (and no error) when there is no usable snapshot, leaving the caller to
// fold normally.
func (s *Session) restoreFoldSnapshot(ctx context.Context, scopes []planeScope) (bool, error) {
	st := s.client.cfg.Store
	if st == nil {
		return false, nil
	}
	raw, ok, err := st.Blob(ctx, foldSnapshotKey(s.account, s.communityID))
	if err != nil || !ok || len(raw) == 0 {
		return false, nil
	}
	storedDigest, stateBytes, parsed := parseFoldSnapshot(raw)
	if !parsed {
		return false, nil
	}
	digest, ids, err := s.foldDigest(ctx, scopes)
	if err != nil {
		return false, err
	}
	if storedDigest != digest {
		// The stored wraps changed since the snapshot: fall back to folding.
		return false, nil
	}
	state, err := community.RestoreState(stateBytes)
	if err != nil {
		// A corrupt or outdated snapshot: discard it and fold.
		_ = st.DeleteBlob(ctx, foldSnapshotKey(s.account, s.communityID))
		return false, nil
	}
	// A refounding rotates the Control keys; the snapshot must describe the
	// access this session actually holds.
	if state.Access.ControlPK != s.access.ControlPK ||
		state.Access.RootEpoch != s.access.RootEpoch ||
		state.Access.CommunityRoot != s.access.CommunityRoot ||
		state.Access.Identity.ID != s.access.Identity.ID {
		return false, nil
	}
	s.mu.Lock()
	s.state = state
	for id := range ids {
		s.folded[id] = struct{}{}
	}
	// The snapshot just restored matches the stored wraps, so a following sync
	// pass can skip re-marshalling it.
	s.foldSnapshotSaved = true
	s.foldSnapshotDigest = digest
	s.mu.Unlock()
	return true, nil
}

// encodeFoldSnapshot frames the digest and raw state bytes for storage:
// [version byte][digest (32 bytes)][state]. One allocation beyond the
// state bytes Snapshot already produced.
func encodeFoldSnapshot(digest string, state []byte) ([]byte, error) {
	rawDigest, err := hex.DecodeString(digest)
	if err != nil || len(rawDigest) != 32 {
		return nil, fmt.Errorf("client: fold snapshot digest: %w", err)
	}
	out := make([]byte, 0, 1+len(rawDigest)+len(state))
	out = append(out, foldSnapshotFramedVersion)
	out = append(out, rawDigest...)
	out = append(out, state...)
	return out, nil
}

// parseFoldSnapshot reads either the framed format or the legacy JSON blob
// (version 1), returning the hex digest and the raw state bytes.
func parseFoldSnapshot(raw []byte) (digest string, state []byte, ok bool) {
	if len(raw) == 0 {
		return "", nil, false
	}
	if raw[0] == '{' {
		var blob foldSnapshotBlob
		if err := json.Unmarshal(raw, &blob); err != nil || blob.Version != foldSnapshotVersion {
			return "", nil, false
		}
		return blob.Digest, blob.State, true
	}
	if raw[0] == foldSnapshotFramedVersion && len(raw) > 33 {
		return hex.EncodeToString(raw[1:33]), raw[33:], true
	}
	return "", nil, false
}

// persistFoldSnapshot writes the current folded state and the digest of the
// wraps it covers. Best-effort: a store failure only costs a re-fold later.
func (s *Session) persistFoldSnapshot(ctx context.Context, scopes []planeScope) {
	st := s.client.cfg.Store
	if st == nil {
		return
	}
	s.foldSnapshotMu.Lock()
	defer s.foldSnapshotMu.Unlock()
	digest, _, err := s.foldDigest(ctx, scopes)
	if err != nil {
		return
	}
	s.mu.Lock()
	if s.foldSnapshotSaved && s.foldSnapshotDigest == digest {
		// The stored wraps are the same as the persisted snapshot's, so the
		// folded state is unchanged: re-marshalling it here was one of the
		// largest allocation sites in a Web worker's profile.
		s.mu.Unlock()
		return
	}
	state, err := s.state.Snapshot()
	s.mu.Unlock()
	if err != nil {
		return
	}
	encoded, err := encodeFoldSnapshot(digest, state)
	if err != nil {
		return
	}
	if err := st.PutBlob(ctx, foldSnapshotKey(s.account, s.communityID), encoded); err != nil {
		return
	}
	s.mu.Lock()
	s.foldSnapshotSaved = true
	s.foldSnapshotDigest = digest
	s.mu.Unlock()
}
