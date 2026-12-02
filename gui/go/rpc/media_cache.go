package rpc

import (
	"context"
	"encoding/json"
	"sync"
	"time"
)

// The persisted media cache (community icons/banners and chat attachments,
// which share GetMedia) is content-addressed and shared across accounts. It is
// bounded by total bytes and entry count so a heavy media user cannot grow the
// store without limit; the oldest entries are evicted first (FIFO, no read
// promotion). A blob larger than the cap is served but not persisted. The caps
// are vars so tests can shrink them.
var (
	mediaCacheMaxBytes   = 32 << 20 // 32 MiB
	mediaCacheMaxEntries = 2048
)

const mediaCacheIndexKey = "concord/media/index"

// mediaIndexEntry is one persisted blob's bookkeeping, in insertion order.
type mediaIndexEntry struct {
	Key  string `json:"key"`
	Size int    `json:"size"`
	At   int64  `json:"at"`
}

// mediaCacheMu serialises the index read-modify-write across concurrent
// GetMedia calls (the worker may serve several media requests at once).
var mediaCacheMu sync.Mutex

func loadMediaIndex(ctx context.Context) []mediaIndexEntry {
	if state.store == nil {
		return nil
	}
	raw, ok, err := state.store.Blob(ctx, mediaCacheIndexKey)
	if err != nil || !ok || len(raw) == 0 {
		return nil
	}
	var entries []mediaIndexEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil
	}
	return entries
}

func saveMediaIndex(ctx context.Context, entries []mediaIndexEntry) {
	if state.store == nil {
		return
	}
	encoded, err := json.Marshal(entries)
	if err != nil {
		return
	}
	_ = state.store.PutBlob(ctx, mediaCacheIndexKey, encoded)
}

// storeCachedMedia persists [data] under [key] and evicts the oldest entries so
// the cache stays within its byte and count caps. A store or encode failure only
// means the next read re-fetches.
func storeCachedMedia(ctx context.Context, key string, data []byte) {
	if state.store == nil || len(data) == 0 || len(data) > mediaCacheMaxBytes {
		return
	}
	mediaCacheMu.Lock()
	defer mediaCacheMu.Unlock()
	if err := state.store.PutBlob(ctx, key, data); err != nil {
		return
	}
	entries := loadMediaIndex(ctx)
	// Re-inserting an existing key must not leave a stale older entry that would
	// evict the fresh blob.
	kept := entries[:0]
	for _, entry := range entries {
		if entry.Key != key {
			kept = append(kept, entry)
		}
	}
	entries = append(kept, mediaIndexEntry{Key: key, Size: len(data), At: time.Now().UnixNano()})
	total := 0
	for _, entry := range entries {
		total += entry.Size
	}
	for len(entries) > 1 && (total > mediaCacheMaxBytes || len(entries) > mediaCacheMaxEntries) {
		oldest := entries[0]
		entries = entries[1:]
		total -= oldest.Size
		_ = state.store.DeleteBlob(ctx, oldest.Key)
	}
	saveMediaIndex(ctx, entries)
}
