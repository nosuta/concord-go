package store_test

import (
	"context"
	"errors"
	"sort"
	"sync"
	"testing"

	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

// fakeFetcher is a relay stand-in that honors Filter.Matches and models the
// NIP-01 "most recent first when limit is set" ordering. relayCap emulates a
// relay's own per-request cap independent of the request limit.
type fakeFetcher struct {
	mu       sync.Mutex
	events   []nostr.Event
	relayCap int
	requests []nostr.Filter
	// batches counts coalesced multi-filter fetches, so a test can prove N
	// scopes cost one request rather than N.
	batches int
}

func (f *fakeFetcher) add(events ...nostr.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, events...)
}

func (f *fakeFetcher) FetchMany(ctx context.Context, _ []string, filter nostr.Filter, _ nostr.SubscriptionOptions) chan nostr.RelayEvent {
	f.mu.Lock()
	f.requests = append(f.requests, filter)
	events := append([]nostr.Event(nil), f.events...)
	capacity := f.relayCap
	f.mu.Unlock()

	out := make(chan nostr.RelayEvent)
	go func() {
		defer close(out)
		var matched []nostr.Event
		for _, evt := range events {
			if filter.Matches(evt) {
				matched = append(matched, evt)
			}
		}
		sort.SliceStable(matched, func(i, j int) bool {
			return matched[i].CreatedAt > matched[j].CreatedAt
		})
		limit := filter.Limit
		if capacity > 0 && (limit == 0 || capacity < limit) {
			limit = capacity
		}
		if limit > 0 && len(matched) > limit {
			matched = matched[:limit]
		}
		for _, evt := range matched {
			select {
			case out <- nostr.RelayEvent{Event: evt}:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out
}

func (f *fakeFetcher) requestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

// FetchManyFilters emulates a coalesced per-relay request: the events that
// match any of filters, newest first, honoring the shared limit and cap.
func (f *fakeFetcher) FetchManyFilters(ctx context.Context, _ []string, filters []nostr.Filter, _ nostr.SubscriptionOptions) chan nostr.RelayEvent {
	f.mu.Lock()
	f.batches++
	for _, filter := range filters {
		f.requests = append(f.requests, filter)
	}
	events := append([]nostr.Event(nil), f.events...)
	capacity := f.relayCap
	f.mu.Unlock()

	// The coalesced request carries the first filter's limit, matching how
	// The nostr pool merges compatible filters into one.
	limit := filters[0].Limit
	if capacity > 0 && (limit == 0 || capacity < limit) {
		limit = capacity
	}

	out := make(chan nostr.RelayEvent)
	go func() {
		defer close(out)
		var matched []nostr.Event
		for _, evt := range events {
			for _, filter := range filters {
				if filter.Matches(evt) {
					matched = append(matched, evt)
					break
				}
			}
		}
		sort.SliceStable(matched, func(i, j int) bool {
			return matched[i].CreatedAt > matched[j].CreatedAt
		})
		if limit > 0 && len(matched) > limit {
			matched = matched[:limit]
		}
		for _, evt := range matched {
			select {
			case out <- nostr.RelayEvent{Event: evt}:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out
}

func (f *fakeFetcher) batchCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.batches
}

func testKey(seed byte) nostr.SecretKey { return nostr.SecretKey{seed} }

func testEvent(t testing.TB, sk nostr.SecretKey, createdAt int64, content string) nostr.Event {
	t.Helper()
	evt := nostr.Event{
		Kind:      nostr.KindGiftWrap,
		PubKey:    sk.Public(),
		CreatedAt: nostr.Timestamp(createdAt),
		Content:   content,
		Tags:      nostr.Tags{},
	}
	if err := evt.Sign(sk); err != nil {
		t.Fatalf("sign: %v", err)
	}
	return evt
}

func newSyncer(t *testing.T, pageSize int) (*store.Syncer, *store.MemStore, *fakeFetcher) {
	t.Helper()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	fetcher := &fakeFetcher{}
	return &store.Syncer{Store: mem, Pool: fetcher, PageSize: pageSize}, mem, fetcher
}

func TestSyncInitialThenIncremental(t *testing.T) {
	syncer, mem, fetcher := newSyncer(t, 0)
	author := testKey(7)
	scope := store.Scope{Address: author.Public()}
	ctx := context.Background()

	fetcher.add(
		testEvent(t, author, 100, "a"),
		testEvent(t, author, 200, "b"),
		testEvent(t, author, 300, "c"),
	)
	result, err := syncer.Sync(ctx, scope, nil, nostr.Filter{Kinds: []nostr.Kind{nostr.KindGiftWrap}}, nostr.SubscriptionOptions{})
	if err != nil {
		t.Fatalf("first sync: %v", err)
	}
	if result.Stored != 3 || result.Cursor != 300 {
		t.Fatalf("first sync = %+v, want 3 stored, cursor 300", result)
	}

	// No new events: the pass must not re-store anything.
	result, err = syncer.Sync(ctx, scope, nil, nostr.Filter{Kinds: []nostr.Kind{nostr.KindGiftWrap}}, nostr.SubscriptionOptions{})
	if err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if result.Stored != 0 || result.Cursor != 300 {
		t.Fatalf("second sync = %+v, want 0 stored, cursor 300", result)
	}
	events, _ := mem.Query(ctx, scope, store.Query{})
	if len(events) != 3 {
		t.Fatalf("store holds %d events, want 3", len(events))
	}
}

func TestSyncOverlapCatchesLateSameSecond(t *testing.T) {
	syncer, mem, fetcher := newSyncer(t, 0)
	author := testKey(7)
	scope := store.Scope{Address: author.Public()}
	ctx := context.Background()
	filter := nostr.Filter{Kinds: []nostr.Kind{nostr.KindGiftWrap}}

	// Seed a cursor well ahead of the overlap window.
	if err := mem.SetCursor(ctx, scope, 1000); err != nil {
		t.Fatalf("seed cursor: %v", err)
	}
	fetcher.add(
		testEvent(t, author, 950, "before-window"),
		testEvent(t, author, 1000, "at-cursor"),
		testEvent(t, author, 1000, "late-same-second"),
	)
	result, err := syncer.Sync(ctx, scope, nil, filter, nostr.SubscriptionOptions{})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	// The 2-minute overlap opens the window at 880, so the event just before
	// the cursor and both same-second events at the cursor are all read.
	if result.Stored != 3 {
		t.Fatalf("stored = %d, want 3", result.Stored)
	}
	if result.Cursor != 1000 {
		t.Fatalf("cursor = %d, want 1000", result.Cursor)
	}
	if ok, _ := mem.Has(ctx, scope, testEvent(t, author, 1000, "at-cursor").ID); !ok {
		t.Fatalf("at-cursor event missing")
	}
}

func TestSyncIgnoresForeignAuthor(t *testing.T) {
	syncer, mem, fetcher := newSyncer(t, 0)
	author := testKey(7)
	other := testKey(8)
	scope := store.Scope{Address: author.Public()}
	ctx := context.Background()

	fetcher.add(
		testEvent(t, author, 100, "mine"),
		testEvent(t, other, 200, "theirs"),
	)
	result, err := syncer.Sync(ctx, scope, nil, nostr.Filter{}, nostr.SubscriptionOptions{})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if result.Stored != 1 || result.Cursor != 100 {
		t.Fatalf("sync = %+v, want 1 stored, cursor 100", result)
	}
	if ok, _ := mem.Has(ctx, scope, testEvent(t, other, 200, "theirs").ID); ok {
		t.Fatalf("foreign author event was stored")
	}
}

func TestSyncRejectsTamperedID(t *testing.T) {
	syncer, mem, fetcher := newSyncer(t, 0)
	author := testKey(7)
	scope := store.Scope{Address: author.Public()}
	ctx := context.Background()

	bad := testEvent(t, author, 100, "tampered")
	bad.Content = "changed after signing"
	fetcher.add(bad, testEvent(t, author, 200, "good"))

	result, err := syncer.Sync(ctx, scope, nil, nostr.Filter{}, nostr.SubscriptionOptions{})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if result.Stored != 1 || result.Cursor != 200 {
		t.Fatalf("sync = %+v, want 1 stored, cursor 200", result)
	}
	if ok, _ := mem.Has(ctx, scope, bad.ID); ok {
		t.Fatalf("tampered event was stored")
	}
}

func TestSyncPaginationHasNoGaps(t *testing.T) {
	syncer, mem, fetcher := newSyncer(t, 2)
	author := testKey(7)
	scope := store.Scope{Address: author.Public()}
	ctx := context.Background()

	const total = 7
	for i := 1; i <= total; i++ {
		fetcher.add(testEvent(t, author, int64(i), "m"))
	}
	result, err := syncer.Sync(ctx, scope, nil, nostr.Filter{}, nostr.SubscriptionOptions{})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if result.Stored != total || result.Cursor != total {
		t.Fatalf("sync = %+v, want %d stored, cursor %d", result, total, total)
	}
	events, _ := mem.Query(ctx, scope, store.Query{})
	if len(events) != total {
		t.Fatalf("store holds %d events, want %d", len(events), total)
	}
	for _, evt := range events {
		if ok, _ := mem.Has(ctx, scope, evt.ID); !ok {
			t.Fatalf("event %s not retrievable", evt.ID)
		}
	}
}

func TestSyncPaginationRespectsRelayCap(t *testing.T) {
	syncer, mem, fetcher := newSyncer(t, 100)
	fetcher.relayCap = 3
	author := testKey(7)
	scope := store.Scope{Address: author.Public()}
	ctx := context.Background()

	const total = 10
	for i := 1; i <= total; i++ {
		fetcher.add(testEvent(t, author, int64(i), "m"))
	}
	result, err := syncer.Sync(ctx, scope, nil, nostr.Filter{}, nostr.SubscriptionOptions{})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if result.Stored != total {
		t.Fatalf("stored = %d, want %d (relay cap must not cause gaps)", result.Stored, total)
	}
	events, _ := mem.Query(ctx, scope, store.Query{})
	if len(events) != total {
		t.Fatalf("store holds %d events, want %d", len(events), total)
	}
}

// TestSyncStopsOnShortPage covers the complete-read optimisation: once a page
// is shorter than PageSize the pass ends, so a plane that fits costs one
// request rather than two (the second being the redundant boundary page).
func TestSyncStopsOnShortPage(t *testing.T) {
	syncer, mem, fetcher := newSyncer(t, 5)
	syncer.StopOnShortPage = true
	author := testKey(7)
	scope := store.Scope{Address: author.Public()}
	ctx := context.Background()

	const total = 7
	for i := 1; i <= total; i++ {
		fetcher.add(testEvent(t, author, int64(i), "m"))
	}
	result, err := syncer.Sync(ctx, scope, nil, nostr.Filter{}, nostr.SubscriptionOptions{})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if result.Stored != total || result.Cursor != total {
		t.Fatalf("sync = %+v, want %d stored, cursor %d", result, total, total)
	}
	// Page one is full (5), page two is short (2) and ends the pass.
	if got := fetcher.requestCount(); got != 2 {
		t.Fatalf("requests = %d, want 2", got)
	}
	events, _ := mem.Query(ctx, scope, store.Query{})
	if len(events) != total {
		t.Fatalf("store holds %d events, want %d", len(events), total)
	}
}

// TestSyncScopesStopsOnShortPage is the same optimisation through the
// coalesced path: a state-plane-sized batch that fits in one page is one
// request.
func TestSyncScopesStopsOnShortPage(t *testing.T) {
	syncer, _, fetcher := newSyncer(t, 500)
	syncer.StopOnShortPage = true
	ctx := context.Background()
	a, b := testKey(7), testKey(8)
	fetcher.add(testEvent(t, a, 100, "a"), testEvent(t, b, 200, "b"))
	scopes := []store.ScopeFilter{
		{Scope: store.Scope{Address: a.Public()}, Filter: nostr.Filter{}},
		{Scope: store.Scope{Address: b.Public()}, Filter: nostr.Filter{}},
	}
	results, err := syncer.SyncScopes(ctx, scopes, nil, nostr.SubscriptionOptions{})
	if err != nil {
		t.Fatalf("sync scopes: %v", err)
	}
	if results[0].Stored != 1 || results[1].Stored != 1 {
		t.Fatalf("stored = %d, %d; want 1, 1", results[0].Stored, results[1].Stored)
	}
	if got := fetcher.batchCount(); got != 1 {
		t.Fatalf("batched requests = %d, want 1", got)
	}
}

// TestSyncShortPageStopsUnderRelayCap pins the StopOnShortPage trade-off: a
// relay that caps below PageSize answers a wide request with a short page, and
// the pass stops there. Callers must keep PageSize at or below the smallest
// relay cap (see the field doc); this test documents the failure mode so the
// option is never enabled for a pool whose caps are unknown.
func TestSyncShortPageStopsUnderRelayCap(t *testing.T) {
	syncer, mem, fetcher := newSyncer(t, 100)
	syncer.StopOnShortPage = true
	fetcher.relayCap = 3
	author := testKey(7)
	scope := store.Scope{Address: author.Public()}
	ctx := context.Background()

	for i := 1; i <= 10; i++ {
		fetcher.add(testEvent(t, author, int64(i), "m"))
	}
	result, err := syncer.Sync(ctx, scope, nil, nostr.Filter{}, nostr.SubscriptionOptions{})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if result.Stored != 3 {
		t.Fatalf("stored = %d, want 3 (a short page under the relay cap stops the pass)", result.Stored)
	}
	events, _ := mem.Query(ctx, scope, store.Query{})
	if len(events) != 3 {
		t.Fatalf("store holds %d events, want 3", len(events))
	}
}

func TestSyncScopesCoalescesScopes(t *testing.T) {
	syncer, mem, fetcher := newSyncer(t, 0)
	ctx := context.Background()
	a, b, c := testKey(7), testKey(8), testKey(9)
	scopes := []store.ScopeFilter{
		{Scope: store.Scope{Address: a.Public()}, Filter: nostr.Filter{Kinds: []nostr.Kind{nostr.KindGiftWrap}}},
		{Scope: store.Scope{Address: b.Public()}, Filter: nostr.Filter{Kinds: []nostr.Kind{nostr.KindGiftWrap}}},
		{Scope: store.Scope{Address: c.Public()}, Filter: nostr.Filter{Kinds: []nostr.Kind{nostr.KindGiftWrap}}},
	}
	fetcher.add(
		testEvent(t, a, 100, "a1"),
		testEvent(t, a, 200, "a2"),
		testEvent(t, b, 150, "b1"),
		testEvent(t, c, 300, "c1"),
	)

	results, err := syncer.SyncScopes(ctx, scopes, nil, nostr.SubscriptionOptions{})
	if err != nil {
		t.Fatalf("sync scopes: %v", err)
	}
	if len(results) != 3 {
		t.Fatalf("results = %d, want 3", len(results))
	}
	total := 0
	for i, want := range []nostr.Timestamp{200, 150, 300} {
		total += results[i].Stored
		if results[i].Cursor != want {
			t.Fatalf("scope %d cursor = %d, want %d", i, results[i].Cursor, want)
		}
	}
	if total != 4 {
		t.Fatalf("stored = %d, want 4", total)
	}
	// The whole pass is one coalesced request, not one per scope.
	if got := fetcher.batchCount(); got != 1 {
		t.Fatalf("batched requests = %d, want 1", got)
	}
	for i, want := range []int{2, 1, 1} {
		events, _ := mem.Query(ctx, scopes[i].Scope, store.Query{})
		if len(events) != want {
			t.Fatalf("scope %d holds %d events, want %d", i, len(events), want)
		}
	}

	// A replay stores nothing but still costs one coalesced request.
	results, err = syncer.SyncScopes(ctx, scopes, nil, nostr.SubscriptionOptions{})
	if err != nil {
		t.Fatalf("resync: %v", err)
	}
	for i, r := range results {
		if r.Stored != 0 {
			t.Fatalf("scope %d re-stored %d events", i, r.Stored)
		}
	}
	if got := fetcher.batchCount(); got != 2 {
		t.Fatalf("batched requests after replay = %d, want 2", got)
	}
}

func TestSyncScopesPaginationHasNoGaps(t *testing.T) {
	syncer, mem, fetcher := newSyncer(t, 2)
	ctx := context.Background()
	a, b := testKey(7), testKey(8)
	scopes := []store.ScopeFilter{
		{Scope: store.Scope{Address: a.Public()}, Filter: nostr.Filter{}},
		{Scope: store.Scope{Address: b.Public()}, Filter: nostr.Filter{}},
	}
	for i := 1; i <= 5; i++ {
		fetcher.add(testEvent(t, a, int64(i), "a"))
		fetcher.add(testEvent(t, b, int64(100+i), "b"))
	}

	results, err := syncer.SyncScopes(ctx, scopes, nil, nostr.SubscriptionOptions{})
	if err != nil {
		t.Fatalf("sync scopes: %v", err)
	}
	if results[0].Stored != 5 || results[1].Stored != 5 {
		t.Fatalf("stored = %d, %d; want 5, 5", results[0].Stored, results[1].Stored)
	}
	if results[0].Cursor != 5 || results[1].Cursor != 105 {
		t.Fatalf("cursors = %d, %d; want 5, 105", results[0].Cursor, results[1].Cursor)
	}
	for i, want := range []int{5, 5} {
		events, _ := mem.Query(ctx, scopes[i].Scope, store.Query{})
		if len(events) != want {
			t.Fatalf("scope %d holds %d events, want %d", i, len(events), want)
		}
	}
}

// plainFetcher implements only the single-filter Fetcher, so SyncScopes must
// fall back to one Sync per scope.
type plainFetcher struct{ inner *fakeFetcher }

func (f plainFetcher) FetchMany(ctx context.Context, urls []string, filter nostr.Filter, opts nostr.SubscriptionOptions) chan nostr.RelayEvent {
	return f.inner.FetchMany(ctx, urls, filter, opts)
}

func TestSyncScopesFallsBackWithoutBatchFetcher(t *testing.T) {
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	fetcher := &fakeFetcher{}
	syncer := &store.Syncer{Store: mem, Pool: plainFetcher{inner: fetcher}}
	ctx := context.Background()
	a, b := testKey(7), testKey(8)
	fetcher.add(testEvent(t, a, 100, "a"), testEvent(t, b, 200, "b"))

	scopes := []store.ScopeFilter{
		{Scope: store.Scope{Address: a.Public()}, Filter: nostr.Filter{}},
		{Scope: store.Scope{Address: b.Public()}, Filter: nostr.Filter{}},
	}
	results, err := syncer.SyncScopes(ctx, scopes, nil, nostr.SubscriptionOptions{})
	if err != nil {
		t.Fatalf("sync scopes: %v", err)
	}
	if results[0].Stored != 1 || results[1].Stored != 1 {
		t.Fatalf("stored = %d, %d; want 1, 1", results[0].Stored, results[1].Stored)
	}
	if got := fetcher.batchCount(); got != 0 {
		t.Fatalf("batched requests = %d, want 0 on the fallback path", got)
	}
	if got := fetcher.requestCount(); got != 2 {
		t.Fatalf("requests = %d, want one per scope (2)", got)
	}
}

func TestSyncCursorNeverRegresses(t *testing.T) {
	syncer, mem, fetcher := newSyncer(t, 0)
	author := testKey(7)
	scope := store.Scope{Address: author.Public()}
	ctx := context.Background()

	if err := mem.SetCursor(ctx, scope, 500); err != nil {
		t.Fatalf("seed cursor: %v", err)
	}
	fetcher.add(testEvent(t, author, 400, "older"))
	result, err := syncer.Sync(ctx, scope, nil, nostr.Filter{}, nostr.SubscriptionOptions{})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if result.Cursor != 500 {
		t.Fatalf("cursor = %d, want 500", result.Cursor)
	}
	if result.Stored != 1 {
		t.Fatalf("stored = %d, want 1", result.Stored)
	}
}

func TestSyncRequiresDependencies(t *testing.T) {
	ctx := context.Background()
	if _, err := (&store.Syncer{}).Sync(ctx, store.Scope{}, nil, nostr.Filter{}, nostr.SubscriptionOptions{}); err == nil {
		t.Fatalf("sync without store should fail")
	}
	if _, err := (&store.Syncer{Store: store.NewMemStore()}).Sync(ctx, store.Scope{}, nil, nostr.Filter{}, nostr.SubscriptionOptions{}); err == nil {
		t.Fatalf("sync without pool should fail")
	}
}

func TestSyncHonorsContextCancel(t *testing.T) {
	syncer, _, _ := newSyncer(t, 0)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := syncer.Sync(ctx, store.Scope{Address: testKey(7).Public()}, nil, nostr.Filter{}, nostr.SubscriptionOptions{})
	if err == nil {
		t.Fatalf("cancelled sync should fail")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// BenchmarkSyncScopesCoalesced runs a warm pass over many scopes and reports
// the relay requests per pass: the coalesced path must converge on one request
// per pass regardless of the scope count.
func BenchmarkSyncScopesCoalesced(b *testing.B) {
	mem := store.NewMemStore()
	defer func() { _ = mem.Close() }()
	fetcher := &fakeFetcher{}

	const scopesN = 16
	const perScope = 20
	scopes := make([]store.ScopeFilter, scopesN)
	for i := range scopes {
		key := testKey(byte(i + 1))
		for j := 1; j <= perScope; j++ {
			fetcher.add(testEvent(b, key, int64(j), "m"))
		}
		scopes[i] = store.ScopeFilter{
			Scope:  store.Scope{Address: key.Public()},
			Filter: nostr.Filter{Kinds: []nostr.Kind{nostr.KindGiftWrap}},
		}
	}

	syncer := &store.Syncer{Store: mem, Pool: fetcher}
	ctx := context.Background()
	cold, err := syncer.SyncScopes(ctx, scopes, nil, nostr.SubscriptionOptions{})
	if err != nil {
		b.Fatalf("cold sync: %v", err)
	}
	total := 0
	for _, res := range cold {
		total += res.Stored
	}
	if total != scopesN*perScope {
		b.Fatalf("cold stored = %d, want %d", total, scopesN*perScope)
	}
	coldRequests := fetcher.batchCount()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := syncer.SyncScopes(ctx, scopes, nil, nostr.SubscriptionOptions{}); err != nil {
			b.Fatalf("sync: %v", err)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(fetcher.batchCount()-coldRequests)/float64(b.N), "requests/op")
}
