package store

import (
	"context"
	"errors"
	"time"

	"github.com/nosuta/nostr"
)

// Fetcher is the subset of the relay pool a Syncer needs: a one-shot fetch
// that closes its channel at end-of-stored-events. nostr.Pool and
// nostr.Pool both satisfy it.
type Fetcher interface {
	FetchMany(ctx context.Context, urls []string, filter nostr.Filter, opts nostr.SubscriptionOptions) chan nostr.RelayEvent
}

// BatchFetcher is the optional multi-filter extension of Fetcher. A pool that
// implements it can serve several author-scoped filters with one request per
// relay, which is what lets Syncer.SyncScopes coalesce a session's scopes into
// a single REQ instead of one per scope. nostr.Pool implements it.
type BatchFetcher interface {
	FetchManyFilters(ctx context.Context, urls []string, filters []nostr.Filter, opts nostr.SubscriptionOptions) chan nostr.RelayEvent
}

// ScopeFilter pairs a scope with the subscription filter that selects the
// events belonging to it. SyncScopes takes one per plane it should catch up.
type ScopeFilter struct {
	Scope  Scope
	Filter nostr.Filter
}

// ScopeSyncResult reports one scope's outcome within a SyncScopes pass.
type ScopeSyncResult struct {
	Scope  Scope
	Stored int
	Cursor nostr.Timestamp
}

// Defaults for a Syncer.
const (
	DefaultOverlap  = 2 * time.Minute
	DefaultMaxPages = 1000
)

// SyncResult reports one differential sync pass.
type SyncResult struct {
	// Cursor is the scope's watermark after the pass.
	Cursor nostr.Timestamp
	// Stored counts events that were not already present before the pass.
	Stored int
}

// Syncer implements Concord's differential sync strategy: it walks the
// events a stream produced since its stored cursor, persists them
// idempotently, and advances the cursor only forward. Relays are treated as
// untrusted sources; events that fail the scope's author/id checks are
// dropped rather than stored.
//
// Reconnect strategy (Phase 8): each pass re-reads from
// cursor-overlap, so events that appear a few seconds late (clock skew,
// same-second ordering) are not lost, while idempotent Put makes the
// reprocessing free. When PageSize > 0 the pass paginates backward from
// `until` using per-request limits, so relays that cap responses cannot
// introduce gaps. When PageSize is 0 the pass issues one unbounded request
// and trusts the relay to return the complete set since `since`.
type Syncer struct {
	Store Store
	Pool  Fetcher

	// Overlap is how far before the cursor each pass re-reads. Zero uses
	// DefaultOverlap.
	Overlap time.Duration
	// PageSize caps each fetch when nonzero; zero disables pagination.
	PageSize int
	// MaxPages bounds pagination so a misbehaving relay cannot loop
	// forever. Zero uses DefaultMaxPages.
	MaxPages int
	// VerifySignature additionally checks the schnorr signature of fetched
	// wraps. It is off by default: the stream layer verifies signatures
	// when a wrap is opened, and id+author checks already reject noise.
	VerifySignature bool
	// StopOnShortPage ends a paginated pass as soon as a page carries fewer
	// events than PageSize, on the assumption that a relay only returns a
	// short page when it has nothing more in the window. This is what turns a
	// complete state-plane read into one request when the plane fits in a
	// page (Armada's complete pager). It must only be set when PageSize is at
	// or below the smallest relay cap in the set: a relay that caps below
	// PageSize answers a wide request with a short page too, and the pass
	// would stop early with a gap. The default (false) pages until the
	// window's lower bound moves no further, which is safe against caps of
	// any size.
	StopOnShortPage bool
}

// Sync runs one differential sync pass for a scope against relays. The
// supplied filter is the subscription skeleton (kinds, tags); Sync overrides
// its Authors with the scope address when empty and controls Since/Until and
// Limit itself.
func (s *Syncer) Sync(ctx context.Context, scope Scope, relays []string, filter nostr.Filter, opts nostr.SubscriptionOptions) (SyncResult, error) {
	if s.Store == nil {
		return SyncResult{}, errors.New("store: syncer has no store")
	}
	if s.Pool == nil {
		return SyncResult{}, errors.New("store: syncer has no pool")
	}
	if len(filter.Authors) == 0 && scope.Address != (nostr.PubKey{}) {
		filter.Authors = []nostr.PubKey{scope.Address}
	}

	cursor, err := s.Store.Cursor(ctx, scope)
	if err != nil {
		return SyncResult{}, err
	}
	since := applyOverlap(cursor, s.overlap())

	until := filter.Until
	lastUntil := until
	maxSeen := cursor
	stored := 0
	pages := 0
	for {
		if err := ctx.Err(); err != nil {
			return SyncResult{}, err
		}
		if s.MaxPages > 0 && pages >= s.maxPages() {
			break
		}
		pages++

		page := filter
		page.Since = since
		if until != 0 {
			page.Until = until
		}
		if s.PageSize > 0 {
			page.Limit = s.PageSize
		}

		count, pageNew, pageMin, pageMax, err := s.fetchPage(ctx, scope, relays, page, opts)
		if err != nil {
			return SyncResult{}, err
		}
		if count == 0 {
			break
		}
		stored += pageNew
		if pageMax > maxSeen {
			maxSeen = pageMax
		}
		// A page shorter than the window's capacity means the relay had
		// nothing more to give (see StopOnShortPage).
		if s.StopOnShortPage && count < s.PageSize {
			break
		}
		// A single unbounded request either returned everything or the
		// relay is capping; one pass is enough (the overlap window covers
		// late same-second events on the next sync).
		if s.PageSize == 0 {
			break
		}
		// Backfill is complete once we reach the window's lower bound, or
		// once the bound can no longer move (a full same-timestamp page the
		// relay cannot split further). Comparing against the previous bound
		// — rather than the raw page size — keeps relays that impose their
		// own cap from truncating the backfill.
		if pageMin <= since || (pages > 1 && until != 0 && pageMin >= lastUntil) {
			break
		}
		lastUntil = pageMin
		until = pageMin
	}

	if err := s.Store.SetCursor(ctx, scope, maxSeen); err != nil {
		return SyncResult{}, err
	}
	return SyncResult{Cursor: maxSeen, Stored: stored}, nil
}

// SyncScopes runs one differential sync pass for several scopes at once.
//
// When the pool implements BatchFetcher the scopes are fetched with one
// coalesced request per relay (one filter per scope, all sharing a window) and
// the returned wraps are demuxed back to their scope by author, so N scopes
// cost one relay round-trip per page instead of N. New events are written in
// per-scope batches rather than one Has+Put per event. A pool without batching
// falls back to a sequential Sync per scope.
//
// The window is shared: every scope is read from the earliest scope cursor
// (minus the overlap), so a warm scope can be re-read alongside a cold one.
// Events are idempotent, and each scope's cursor still only moves forward. The
// result slice is aligned with scopes, and is returned even when a later scope
// fails so the caller can fold whatever landed.
func (s *Syncer) SyncScopes(ctx context.Context, scopes []ScopeFilter, relays []string, opts nostr.SubscriptionOptions) ([]ScopeSyncResult, error) {
	if s.Store == nil {
		return nil, errors.New("store: syncer has no store")
	}
	if s.Pool == nil {
		return nil, errors.New("store: syncer has no pool")
	}
	if len(scopes) == 0 {
		return nil, nil
	}
	if _, ok := s.Pool.(BatchFetcher); !ok {
		return s.syncEach(ctx, scopes, relays, opts)
	}
	return s.syncBatch(ctx, scopes, relays, opts)
}

// syncEach is the non-batched fallback: one Sync per scope, in order.
func (s *Syncer) syncEach(ctx context.Context, scopes []ScopeFilter, relays []string, opts nostr.SubscriptionOptions) ([]ScopeSyncResult, error) {
	results := make([]ScopeSyncResult, len(scopes))
	for i, sf := range scopes {
		res, err := s.Sync(ctx, sf.Scope, relays, sf.Filter, opts)
		results[i] = ScopeSyncResult{Scope: sf.Scope, Stored: res.Stored, Cursor: res.Cursor}
		if err != nil {
			return results, err
		}
	}
	return results, nil
}

// scopePass is the mutable state of one scope during a batched pass.
type scopePass struct {
	scope   Scope
	filter  nostr.Filter
	since   nostr.Timestamp
	maxSeen nostr.Timestamp
	stored  int
}

// syncBatch coalesces the scopes' filters into one request per page and
// demuxes the returned wraps by author.
func (s *Syncer) syncBatch(ctx context.Context, scopes []ScopeFilter, relays []string, opts nostr.SubscriptionOptions) ([]ScopeSyncResult, error) {
	fetcher := s.Pool.(BatchFetcher)
	pass := make([]scopePass, len(scopes))
	combinedSince := nostr.Timestamp(0)
	for i, sf := range scopes {
		p := &pass[i]
		p.scope = sf.Scope
		p.filter = sf.Filter
		if len(p.filter.Authors) == 0 && p.scope.Address != (nostr.PubKey{}) {
			p.filter.Authors = []nostr.PubKey{p.scope.Address}
		}
		cursor, err := s.Store.Cursor(ctx, p.scope)
		if err != nil {
			return passResults(pass), err
		}
		p.maxSeen = cursor
		p.since = applyOverlap(cursor, s.overlap())
		if i == 0 || p.since < combinedSince {
			combinedSince = p.since
		}
	}

	// Demux table: a wrap's author names its scope. A filter with no author (a
	// wildcard scope) catches anything unmatched.
	byAuthor := make(map[nostr.PubKey]int, len(pass))
	catchAll := -1
	for i := range pass {
		if len(pass[i].filter.Authors) == 0 {
			catchAll = i
			continue
		}
		for _, author := range pass[i].filter.Authors {
			byAuthor[author] = i
		}
	}

	until := sharedUntil(scopes)
	lastUntil := until
	pages := 0
	for {
		if err := ctx.Err(); err != nil {
			return passResults(pass), err
		}
		if s.MaxPages > 0 && pages >= s.maxPages() {
			break
		}
		pages++

		filters := make([]nostr.Filter, len(pass))
		for i := range pass {
			f := pass[i].filter
			f.Since = combinedSince
			if until != 0 {
				f.Until = until
			}
			if s.PageSize > 0 {
				f.Limit = s.PageSize
			}
			filters[i] = f
		}

		count, pageMin, err := s.fetchBatch(ctx, fetcher, pass, filters, byAuthor, catchAll, relays, opts)
		if err != nil {
			return passResults(pass), err
		}
		if count == 0 || s.PageSize == 0 {
			break
		}
		// A page shorter than PageSize across every scope in the batch means
		// the window is exhausted (see StopOnShortPage).
		if s.StopOnShortPage && count < s.PageSize {
			break
		}
		if pageMin <= combinedSince || (pages > 1 && until != 0 && pageMin >= lastUntil) {
			break
		}
		lastUntil = pageMin
		until = pageMin
	}

	var runErr error
	for i := range pass {
		if err := s.Store.SetCursor(ctx, pass[i].scope, pass[i].maxSeen); err != nil {
			runErr = err
			break
		}
	}
	return passResults(pass), runErr
}

// syncFlushBatch bounds how many decoded wraps one scope holds before they are
// written. A coalesced page can carry hundreds of envelopes per scope; keeping
// them all alive until the page ends is what makes a sync burst raise the Web
// worker's wasm high-water mark, and wasm memory never shrinks.
const syncFlushBatch = 128

// fetchBatch drains one coalesced page, demuxes the accepted wraps back to
// their scope by author, and writes each scope's share in one batch. It
// returns the number of accepted wraps and the page's oldest accepted
// timestamp.
func (s *Syncer) fetchBatch(ctx context.Context, fetcher BatchFetcher, pass []scopePass, filters []nostr.Filter, byAuthor map[nostr.PubKey]int, catchAll int, relays []string, opts nostr.SubscriptionOptions) (count int, pageMin nostr.Timestamp, err error) {
	events := fetcher.FetchManyFilters(ctx, relays, filters, opts)
	batches := make([][]Event, len(pass))
	first := true
	for relayEvent := range events {
		if err := ctx.Err(); err != nil {
			return count, pageMin, err
		}
		evt := relayEvent.Event
		idx, ok := byAuthor[evt.PubKey]
		if !ok {
			idx = catchAll
		}
		if idx < 0 || !s.accept(pass[idx].scope, evt) {
			continue
		}
		batches[idx] = append(batches[idx], Event{Scope: pass[idx].scope, Event: evt})
		if first || evt.CreatedAt < pageMin {
			pageMin = evt.CreatedAt
		}
		first = false
		count++
		if evt.CreatedAt > pass[idx].maxSeen {
			pass[idx].maxSeen = evt.CreatedAt
		}
		// Flush a scope's share as it fills, so one wide page cannot pin every
		// decoded event until the relay queue drains.
		if len(batches[idx]) >= syncFlushBatch {
			added, err := s.Store.PutNew(ctx, batches[idx]...)
			if err != nil {
				return count, pageMin, err
			}
			pass[idx].stored += added
			batches[idx] = nil
		}
	}
	if err := ctx.Err(); err != nil {
		return count, pageMin, err
	}
	for i := range pass {
		if len(batches[i]) == 0 {
			continue
		}
		added, err := s.Store.PutNew(ctx, batches[i]...)
		if err != nil {
			return count, pageMin, err
		}
		pass[i].stored += added
	}
	return count, pageMin, nil
}

// passResults snapshots a batched pass into per-scope results.
func passResults(pass []scopePass) []ScopeSyncResult {
	results := make([]ScopeSyncResult, len(pass))
	for i := range pass {
		results[i] = ScopeSyncResult{Scope: pass[i].scope, Stored: pass[i].stored, Cursor: pass[i].maxSeen}
	}
	return results
}

// sharedUntil returns the tightest common upper bound across the scopes'
// filters, or 0 (unbounded) when any scope is unbounded.
func sharedUntil(scopes []ScopeFilter) nostr.Timestamp {
	var until nostr.Timestamp
	for _, sf := range scopes {
		u := sf.Filter.Until
		if u == 0 {
			return 0
		}
		if until == 0 || u < until {
			until = u
		}
	}
	return until
}

// fetchPage drains one fetch and persists the events that pass the scope
// checks, returning the raw count, the newly stored count, and the page's
// timestamp bounds. The whole page is written in one batch.
func (s *Syncer) fetchPage(ctx context.Context, scope Scope, relays []string, filter nostr.Filter, opts nostr.SubscriptionOptions) (count, stored int, pageMin, pageMax nostr.Timestamp, err error) {
	events := s.Pool.FetchMany(ctx, relays, filter, opts)
	var batch []Event
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		added, putErr := s.Store.PutNew(ctx, batch...)
		if putErr != nil {
			return putErr
		}
		stored += added
		batch = nil
		return nil
	}
	for relayEvent := range events {
		if err := ctx.Err(); err != nil {
			return count, stored, pageMin, pageMax, err
		}
		evt := relayEvent.Event
		if !s.accept(scope, evt) {
			continue
		}
		count++
		if count == 1 || evt.CreatedAt < pageMin {
			pageMin = evt.CreatedAt
		}
		if count == 1 || evt.CreatedAt > pageMax {
			pageMax = evt.CreatedAt
		}
		batch = append(batch, Event{Scope: scope, Event: evt})
		if len(batch) >= syncFlushBatch {
			if err := flush(); err != nil {
				return count, stored, pageMin, pageMax, err
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return count, stored, pageMin, pageMax, err
	}
	if err := flush(); err != nil {
		return count, stored, pageMin, pageMax, err
	}
	return count, stored, pageMin, pageMax, nil
}

// accept applies the scope's event checks. A zero-address scope skips the
// author check; id integrity is always required so bad ids never reach disk.
func (s *Syncer) accept(scope Scope, evt nostr.Event) bool {
	if scope.Address != (nostr.PubKey{}) && evt.PubKey != scope.Address {
		return false
	}
	if !evt.CheckID() {
		return false
	}
	if s.VerifySignature && !evt.VerifySignature() {
		return false
	}
	return true
}

func (s *Syncer) overlap() time.Duration {
	if s.Overlap > 0 {
		return s.Overlap
	}
	return DefaultOverlap
}

func (s *Syncer) maxPages() int {
	if s.MaxPages > 0 {
		return s.MaxPages
	}
	return DefaultMaxPages
}

// applyOverlap subtracts the overlap window from a cursor, clamped at zero.
func applyOverlap(cursor nostr.Timestamp, overlap time.Duration) nostr.Timestamp {
	seconds := int64(overlap / time.Second)
	if seconds <= 0 || int64(cursor) <= seconds {
		return 0
	}
	return cursor - nostr.Timestamp(seconds)
}
