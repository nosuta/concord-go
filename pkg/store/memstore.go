package store

import (
	"bytes"
	"context"
	"sort"
	"sync"

	"github.com/nosuta/nostr"
)

// MemStore is a reference in-memory Store. It is useful for tests and for
// ephemeral sessions, and defines the observable behavior every other
// implementation must match.
type MemStore struct {
	mu     sync.RWMutex
	closed bool
	events map[Scope]map[nostr.ID]nostr.Event
	// rumors caches each stored wrap's decrypted rumor, keyed like events.
	rumors map[Scope]map[nostr.ID]nostr.Event
	cursor map[Scope]nostr.Timestamp
	blobs  map[string][]byte
}

// NewMemStore creates an empty in-memory store.
func NewMemStore() *MemStore {
	return &MemStore{
		events: map[Scope]map[nostr.ID]nostr.Event{},
		rumors: map[Scope]map[nostr.ID]nostr.Event{},
		cursor: map[Scope]nostr.Timestamp{},
		blobs:  map[string][]byte{},
	}
}

// Put stores events idempotently under their scopes.
func (m *MemStore) Put(ctx context.Context, events ...Event) error {
	_, err := m.PutNew(ctx, events...)
	return err
}

// PutNew stores events idempotently and reports how many were new.
func (m *MemStore) PutNew(ctx context.Context, events ...Event) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return 0, ErrClosed
	}
	added := 0
	for _, ev := range events {
		partition := m.events[ev.Scope]
		if partition == nil {
			partition = map[nostr.ID]nostr.Event{}
			m.events[ev.Scope] = partition
		}
		id := eventID(ev.Event)
		if _, ok := partition[id]; !ok {
			added++
		}
		partition[id] = ev.Event
	}
	return added, nil
}

// Has reports whether an event is stored under the scope.
func (m *MemStore) Has(ctx context.Context, scope Scope, id nostr.ID) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return false, ErrClosed
	}
	_, ok := m.events[scope][id]
	return ok, nil
}

// Get returns a stored event by id.
func (m *MemStore) Get(ctx context.Context, scope Scope, id nostr.ID) (nostr.Event, bool, error) {
	if err := ctx.Err(); err != nil {
		return nostr.Event{}, false, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return nostr.Event{}, false, ErrClosed
	}
	evt, ok := m.events[scope][id]
	return evt, ok, nil
}

// Delete removes one event.
func (m *MemStore) Delete(ctx context.Context, scope Scope, id nostr.ID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ErrClosed
	}
	delete(m.events[scope], id)
	delete(m.rumors[scope], id)
	return nil
}

// Query returns matching events ordered per the query.
func (m *MemStore) Query(ctx context.Context, scope Scope, q Query) ([]nostr.Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return nil, ErrClosed
	}
	out := make([]nostr.Event, 0, len(m.events[scope]))
	for _, evt := range m.events[scope] {
		if q.Match(evt) {
			out = append(out, evt)
		}
	}
	sortEvents(out, q.Descending)
	if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out, nil
}

// IDs returns the ids of the events Query would return, in the same order.
func (m *MemStore) IDs(ctx context.Context, scope Scope, q Query) ([]nostr.ID, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return nil, ErrClosed
	}
	out := make([]nostr.Event, 0, len(m.events[scope]))
	for _, evt := range m.events[scope] {
		if q.Match(evt) {
			out = append(out, evt)
		}
	}
	sortEvents(out, q.Descending)
	if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	ids := make([]nostr.ID, len(out))
	for i, evt := range out {
		ids[i] = eventID(evt)
	}
	return ids, nil
}

// PutRumors records decrypted rumors for already-stored wraps. A rumor for an
// unstored wrap is ignored, and the wrap itself is never modified.
func (m *MemStore) PutRumors(ctx context.Context, rumors ...Rumor) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ErrClosed
	}
	for _, r := range rumors {
		if _, ok := m.events[r.Scope][r.ID]; !ok {
			continue
		}
		partition := m.rumors[r.Scope]
		if partition == nil {
			partition = map[nostr.ID]nostr.Event{}
			m.rumors[r.Scope] = partition
		}
		partition[r.ID] = r.Event
	}
	return nil
}

// QueryScopes returns each query's matching events with their cached rumors,
// partitioned in the input order.
func (m *MemStore) QueryScopes(ctx context.Context, queries []ScopeQuery) ([][]OpenedEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return nil, ErrClosed
	}
	out := make([][]OpenedEvent, len(queries))
	for i, sq := range queries {
		events := make([]nostr.Event, 0, len(m.events[sq.Scope]))
		for _, evt := range m.events[sq.Scope] {
			if sq.Query.Match(evt) {
				events = append(events, evt)
			}
		}
		sortEvents(events, sq.Query.Descending)
		if sq.Query.Limit > 0 && len(events) > sq.Query.Limit {
			events = events[:sq.Query.Limit]
		}
		opened := make([]OpenedEvent, len(events))
		for j, evt := range events {
			opened[j] = OpenedEvent{Event: evt}
			if rumor, ok := m.rumors[sq.Scope][eventID(evt)]; ok {
				opened[j].Rumor = rumor
				opened[j].HasRumor = true
			}
		}
		out[i] = opened
	}
	return out, nil
}

// QueryOpenedStream delivers each matching opened event in query order, one
// at a time. It implements [OpenedStreamer]. The matching set is snapshotted
// under the read lock and the callback runs after the lock is released, so
// the callback may write back to the store.
func (m *MemStore) QueryOpenedStream(ctx context.Context, scope Scope, q Query, fn func(OpenedEvent) error) error {
	if fn == nil {
		return ErrNilStreamCallback
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.RLock()
	if m.closed {
		m.mu.RUnlock()
		return ErrClosed
	}
	events := make([]nostr.Event, 0, len(m.events[scope]))
	for _, evt := range m.events[scope] {
		if q.Match(evt) {
			events = append(events, evt)
		}
	}
	sortEvents(events, q.Descending)
	if q.Limit > 0 && len(events) > q.Limit {
		events = events[:q.Limit]
	}
	rumors := make(map[nostr.ID]nostr.Event, len(m.rumors[scope]))
	for id, rumor := range m.rumors[scope] {
		rumors[id] = rumor
	}
	m.mu.RUnlock()

	for _, evt := range events {
		if err := ctx.Err(); err != nil {
			return err
		}
		opened := OpenedEvent{Event: evt}
		if rumor, ok := rumors[eventID(evt)]; ok {
			opened.Rumor = rumor
			opened.HasRumor = true
		}
		if err := fn(opened); err != nil {
			return err
		}
	}
	return nil
}

// Cursor returns the sync watermark for a scope.
func (m *MemStore) Cursor(ctx context.Context, scope Scope) (nostr.Timestamp, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return 0, ErrClosed
	}
	return m.cursor[scope], nil
}

// SetCursor records the sync watermark, never moving it backward.
func (m *MemStore) SetCursor(ctx context.Context, scope Scope, ts nostr.Timestamp) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ErrClosed
	}
	if ts > m.cursor[scope] {
		m.cursor[scope] = ts
	}
	return nil
}

// PutBlob writes an opaque value under a key.
func (m *MemStore) PutBlob(ctx context.Context, key string, value []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ErrClosed
	}
	m.blobs[key] = bytes.Clone(value)
	return nil
}

// Blob reads an opaque value.
func (m *MemStore) Blob(ctx context.Context, key string) ([]byte, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return nil, false, ErrClosed
	}
	value, ok := m.blobs[key]
	return bytes.Clone(value), ok, nil
}

// Blobs reads several opaque values in one call, omitting keys that are unset.
func (m *MemStore) Blobs(ctx context.Context, keys []string) (map[string][]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return nil, ErrClosed
	}
	out := make(map[string][]byte, len(keys))
	for _, key := range keys {
		if value, ok := m.blobs[key]; ok {
			out[key] = bytes.Clone(value)
		}
	}
	return out, nil
}

// DeleteBlob removes an opaque value.
func (m *MemStore) DeleteBlob(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ErrClosed
	}
	delete(m.blobs, key)
	return nil
}

// Close releases the store. It is idempotent.
func (m *MemStore) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	m.events = nil
	m.rumors = nil
	m.cursor = nil
	m.blobs = nil
	return nil
}

// eventID returns the event's id, computing it when the caller left it zero.
func eventID(evt nostr.Event) nostr.ID {
	if evt.ID == (nostr.ID{}) {
		return evt.GetID()
	}
	return evt.ID
}

// sortEvents orders events by created_at then id, reversing for descending.
func sortEvents(events []nostr.Event, descending bool) {
	sort.SliceStable(events, func(i, j int) bool {
		if events[i].CreatedAt != events[j].CreatedAt {
			if descending {
				return events[i].CreatedAt > events[j].CreatedAt
			}
			return events[i].CreatedAt < events[j].CreatedAt
		}
		if descending {
			return bytes.Compare(events[i].ID[:], events[j].ID[:]) > 0
		}
		return bytes.Compare(events[i].ID[:], events[j].ID[:]) < 0
	})
}
