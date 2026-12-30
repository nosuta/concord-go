// Package store defines Concord's local persistence boundary: a pluggable
// interface the engine uses to cache relay events and resume differential
// sync across restarts. Implementations live in memstore and sqlitestore;
// the interface itself depends only on the Nostr event model, not on any
// Concord message type, so the store stays a reusable low-level layer.
package store

import (
	"context"
	"errors"
	"time"

	"github.com/nosuta/nostr"
)

// ErrClosed is returned by every operation on a closed store.
var ErrClosed = errors.New("store: closed")

// ErrNilStreamCallback is returned by QueryOpenedStream with a nil callback.
var ErrNilStreamCallback = errors.New("store: nil stream callback")

// Scope partitions stored events by the stream they arrived on. Address is
// the stream pubkey (the fixed wrap author a subscription is keyed by);
// Community is the owning community, left zero for streams that are not
// community-scoped. The pair is the unit of differential-sync cursors.
type Scope struct {
	Community [32]byte
	Address   nostr.PubKey
}

// IsZero reports whether the scope carries no partition information.
func (s Scope) IsZero() bool {
	return s.Community == ([32]byte{}) && s.Address == (nostr.PubKey{})
}

// Event pairs a raw relay event with the scope it was fetched from.
type Event struct {
	Scope Scope
	Event nostr.Event
}

// Rumor records the decrypted rumor of a stored wrap, keyed by (scope, wrap id).
// The store never decrypts; a caller that has opened and verified a wrap hands
// the result here so a later read can skip the crypto (STORE_TODO S2).
type Rumor struct {
	Scope Scope
	// ID is the wrap's id, not the rumor's.
	ID    nostr.ID
	Event nostr.Event
}

// OpenedEvent pairs a stored wrap with its cached decrypted rumor. HasRumor is
// false when no rumor was recorded, so the caller must open the wrap itself.
type OpenedEvent struct {
	Event    nostr.Event
	Rumor    nostr.Event
	HasRumor bool
}

// ScopeQuery pairs one scope with the query to run against it. QueryScopes
// takes one per scope so a multi-scope read stays a single pass (STORE_TODO S4).
type ScopeQuery struct {
	Scope Scope
	Query Query
}

// Query selects events within one scope. Zero-valued fields are wildcards:
// Since is an inclusive lower bound and Until an inclusive upper bound, with
// 0 meaning unbounded. Limit, when positive, caps the number of results;
// Descending orders by created_at (then id) from newest to oldest, which is
// the form a "latest N messages" view needs.
type Query struct {
	Kinds      []nostr.Kind
	IDs        []nostr.ID
	Since      nostr.Timestamp
	Until      nostr.Timestamp
	Limit      int
	Descending bool
}

// MatchReports whether an event satisfies every populated field of the query.
// Since/Until are inclusive. It is exposed so sync adapters can filter
// without a round-trip to the store.
func (q Query) Match(evt nostr.Event) bool {
	if q.Since != 0 && evt.CreatedAt < q.Since {
		return false
	}
	if q.Until != 0 && evt.CreatedAt > q.Until {
		return false
	}
	if len(q.Kinds) > 0 && !kindIn(q.Kinds, evt.Kind) {
		return false
	}
	if len(q.IDs) > 0 && !idIn(q.IDs, evt.ID) {
		return false
	}
	return true
}

func kindIn(kinds []nostr.Kind, kind nostr.Kind) bool {
	for _, k := range kinds {
		if k == kind {
			return true
		}
	}
	return false
}

func idIn(ids []nostr.ID, id nostr.ID) bool {
	for _, candidate := range ids {
		if candidate == id {
			return true
		}
	}
	return false
}

// Pruner is the optional history-maintenance extension of [Store]. A backend
// that can delete rows in SQL implements it so a sync pass does not load and
// decode every stored chat wrap just to drop the old ones: on the Web worker
// those eager reads are what raise the wasm high-water mark, and it never
// shrinks. Callers fall back to Query+Delete when the store lacks it.
type Pruner interface {
	// TrimHistory keeps the newest keep events of a scope and removes older
	// ones. The whole boundary second is preserved, because created_at is
	// second-granular and a partial second could drop a newer message.
	// It reports how many rows it removed.
	TrimHistory(ctx context.Context, scope Scope, keep int) (int, error)
	// PurgeExpired removes events whose NIP-40 expiration has passed at now
	// and reports how many it removed. A store that predates the expiry
	// column classifies those rows in bounded batches.
	PurgeExpired(ctx context.Context, scope Scope, now time.Time) (int, error)
}

// OpenedStreamer is the optional streaming extension of [Store]. It delivers
// the matches of a query one event at a time, in exactly the order Query
// would return them, so a caller that folds or scans a whole scope never has
// to materialize every wrap and cached rumor at once. On the Web worker a
// whole-scope materialization is what raises the wasm high-water mark, and
// the reserved heap never shrinks back. Callers fall back to QueryScopes
// when the store lacks it.
//
// The callback runs with no store lock held and no database cursor open, so
// it may write back to the same store (for example PutRumors for a wrap it
// just opened). The event passed to it is valid only for the duration of the
// call: a caller that needs to keep it must copy what it keeps. Returning an
// error from the callback stops the stream and returns that error.
type OpenedStreamer interface {
	QueryOpenedStream(ctx context.Context, scope Scope, q Query, fn func(OpenedEvent) error) error
}

// RumorLookup is the optional rumor-id index extension of [Store]. A store
// that records the decrypted rumor's id alongside the wrap can resolve a
// message directly instead of scanning the newest wraps of every retained chat
// scope, which on the Web worker allocated tens of MiB per quote lookup.
type RumorLookup interface {
	// RumorByID returns the stored wrap and cached rumor for a rumor id.
	RumorByID(ctx context.Context, scope Scope, id nostr.ID) (OpenedEvent, bool, error)
}

// BlobAt is the optional random-access extension of [Store]. A backend that can
// read a byte range of a blob implements it so a large value (media) can be
// streamed to its destination without materializing a second full copy. On the
// Web worker a multi-MiB blob is exactly what raises the wasm high-water mark.
type BlobAt interface {
	// BlobSize returns the blob's length; found is false when the key is unset.
	BlobSize(ctx context.Context, key string) (size int64, found bool, err error)
	// ReadBlobAt copies up to len(p) bytes starting at off and returns the
	// number copied. It returns io.EOF when the range reaches the end.
	ReadBlobAt(ctx context.Context, key string, off int64, p []byte) (int, error)
}

// Unwrapper is implemented by a store that wraps another one, such as the
// non-closing view a frontend installs when it may rebuild the engine. A
// capability lookup follows it, so a SQL fast path is not lost behind a
// wrapper.
type Unwrapper interface {
	Unwrap() Store
}

// Unwrap returns the innermost store, following [Unwrapper] links. It stops at
// a nil or self-referential link so a buggy wrapper cannot loop.
func Unwrap(s Store) Store {
	for i := 0; i < 8; i++ {
		u, ok := s.(Unwrapper)
		if !ok {
			return s
		}
		next := u.Unwrap()
		if next == nil || next == s {
			return s
		}
		s = next
	}
	return s
}

// Store is the local persistence boundary. Every method is safe for
// concurrent use and takes a context so callers can cancel long scans. Events
// are keyed idempotently by (scope, event id): re-putting an event replaces
// its row without changing the stored count.
//
// Blobs are an opaque key/value side table for material the store does not
// interpret (community access, channel keys, derived cursors), so persistence
// of engine state does not require widening this interface.
type Store interface {
	// Put persists events idempotently, batched into one transaction where
	// the backend supports it.
	Put(ctx context.Context, events ...Event) error
	// PutNew persists events like Put and reports how many were not already
	// stored. A differential syncer uses it to count new events while writing
	// a whole page in one batch, instead of a Has+Put round-trip per event.
	PutNew(ctx context.Context, events ...Event) (int, error)
	// Has reports whether an event id is stored under the scope.
	Has(ctx context.Context, scope Scope, id nostr.ID) (bool, error)
	// Get returns a stored event by id.
	Get(ctx context.Context, scope Scope, id nostr.ID) (nostr.Event, bool, error)
	// Delete removes one event; deleting a missing event is not an error.
	Delete(ctx context.Context, scope Scope, id nostr.ID) error
	// Query returns matching events ordered per the query.
	Query(ctx context.Context, scope Scope, q Query) ([]nostr.Event, error)
	// IDs returns the ids of the events Query would return, in the same order,
	// without decoding their bodies. Callers that only need ids (for example a
	// content digest) use it to avoid decoding every event.
	IDs(ctx context.Context, scope Scope, q Query) ([]nostr.ID, error)

	// PutRumors records decrypted rumors for already-stored wraps. It updates
	// only rows that exist (a rumor for an unstored wrap is ignored) and never
	// touches the wrap, so a later Put/PutNew of the same wrap cannot lose the
	// cached rumor. The caller supplies the rumor; the store cannot decrypt.
	PutRumors(ctx context.Context, rumors ...Rumor) error
	// QueryScopes returns each query's matching events together with their
	// cached decrypted rumors, aligned with the input order. A missing rumor is
	// reported with HasRumor false. It is one pass over the store rather than N
	// (STORE_TODO S4), and it never decrypts. Scopes should be distinct, though
	// the result is still partitioned correctly when they are not.
	QueryScopes(ctx context.Context, queries []ScopeQuery) ([][]OpenedEvent, error)

	// Cursor returns the scope's sync watermark (0 when unset). It is the
	// highest created_at the engine has deliberately synced past, which can
	// be ahead of the newest stored event when relays returned nothing.
	Cursor(ctx context.Context, scope Scope) (nostr.Timestamp, error)
	// SetCursor records the scope's sync watermark. Implementations only
	// move it forward; a lower value is ignored.
	SetCursor(ctx context.Context, scope Scope, ts nostr.Timestamp) error

	// PutBlob writes an opaque value under a key, replacing any prior value.
	PutBlob(ctx context.Context, key string, value []byte) error
	// Blob reads an opaque value; ok is false when the key is unset.
	Blob(ctx context.Context, key string) (value []byte, ok bool, err error)
	// Blobs reads several opaque values in one call, omitting keys that are
	// unset. A caller that resolves many keys at once (for example a batched
	// profile lookup) uses it to avoid one round-trip per key.
	Blobs(ctx context.Context, keys []string) (map[string][]byte, error)
	// DeleteBlob removes a value; deleting a missing key is not an error.
	DeleteBlob(ctx context.Context, key string) error

	// Close releases the store's resources. Operations after Close return
	// ErrClosed.
	Close() error
}
