// Package storetest provides a conformance suite every store.Store
// implementation runs, so MemStore and sqlitestore cannot silently drift
// apart in observable behavior.
package storetest

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

// Factory builds a fresh, empty store for one test. The returned cleanup, if
// any, runs at test end.
type Factory func(t *testing.T) (store.Store, func())

// Run executes the shared conformance suite against a factory.
func Run(t *testing.T, factory Factory) {
	t.Helper()

	t.Run("Empty", func(t *testing.T) { testEmpty(t, factory) })
	t.Run("PutIdempotent", func(t *testing.T) { testPutIdempotent(t, factory) })
	t.Run("PutNewCounts", func(t *testing.T) { testPutNew(t, factory) })
	t.Run("ScopeIsolation", func(t *testing.T) { testScopeIsolation(t, factory) })
	t.Run("Query", func(t *testing.T) { testQuery(t, factory) })
	t.Run("IDs", func(t *testing.T) { testIDs(t, factory) })
	t.Run("PutRumors", func(t *testing.T) { testPutRumors(t, factory) })
	t.Run("QueryScopes", func(t *testing.T) { testQueryScopes(t, factory) })
	t.Run("QueryOpenedStream", func(t *testing.T) { testQueryOpenedStream(t, factory) })
	t.Run("GetDelete", func(t *testing.T) { testGetDelete(t, factory) })
	t.Run("CursorMonotonic", func(t *testing.T) { testCursor(t, factory) })
	t.Run("Blobs", func(t *testing.T) { testBlobs(t, factory) })
	t.Run("BlobBatch", func(t *testing.T) { testBlobBatch(t, factory) })
	t.Run("Close", func(t *testing.T) { testClose(t, factory) })
}

func newStore(t *testing.T, factory Factory) (store.Store, context.Context) {
	t.Helper()
	s, cleanup := factory(t)
	if cleanup != nil {
		t.Cleanup(cleanup)
	}
	return s, context.Background()
}

func testEmpty(t *testing.T, factory Factory) {
	s, ctx := newStore(t, factory)
	scope := scopeA()
	if got, err := s.Cursor(ctx, scope); err != nil || got != 0 {
		t.Fatalf("cursor = %d, err = %v; want 0, nil", got, err)
	}
	events, err := s.Query(ctx, scope, store.Query{})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("query on empty store returned %d events", len(events))
	}
	if ok, err := s.Has(ctx, scope, event(t, nostr.KindGiftWrap, 1, 100, "a").ID); err != nil || ok {
		t.Fatalf("has = %v, err = %v; want false, nil", ok, err)
	}
}

func testPutIdempotent(t *testing.T, factory Factory) {
	s, ctx := newStore(t, factory)
	scope := scopeA()
	evt := event(t, nostr.KindGiftWrap, 1, 100, "a")
	for i := 0; i < 3; i++ {
		if err := s.Put(ctx, store.Event{Scope: scope, Event: evt}); err != nil {
			t.Fatalf("put %d: %v", i, err)
		}
	}
	events, err := s.Query(ctx, scope, store.Query{})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(events) != 1 || events[0].ID != evt.ID {
		t.Fatalf("got %d events, want the single put event", len(events))
	}
}

func testPutNew(t *testing.T, factory Factory) {
	s, ctx := newStore(t, factory)
	scope := scopeA()
	a := event(t, nostr.KindGiftWrap, 1, 100, "a")
	b := event(t, nostr.KindGiftWrap, 2, 200, "b")
	added, err := s.PutNew(ctx, store.Event{Scope: scope, Event: a}, store.Event{Scope: scope, Event: b})
	if err != nil {
		t.Fatalf("put new: %v", err)
	}
	if added != 2 {
		t.Fatalf("added = %d, want 2", added)
	}
	// Re-putting is idempotent and reports nothing new.
	added, err = s.PutNew(ctx, store.Event{Scope: scope, Event: a}, store.Event{Scope: scope, Event: b})
	if err != nil {
		t.Fatalf("re-put: %v", err)
	}
	if added != 0 {
		t.Fatalf("added = %d, want 0 on replay", added)
	}
	events, _ := s.Query(ctx, scope, store.Query{})
	if len(events) != 2 {
		t.Fatalf("store holds %d events, want 2", len(events))
	}
}

func testScopeIsolation(t *testing.T, factory Factory) {
	s, ctx := newStore(t, factory)
	a, b := scopeA(), scopeB()
	evtA := event(t, nostr.KindGiftWrap, 1, 100, "a")
	evtB := event(t, nostr.KindGiftWrap, 2, 200, "b")
	if err := s.Put(ctx, store.Event{Scope: a, Event: evtA}, store.Event{Scope: b, Event: evtB}); err != nil {
		t.Fatalf("put: %v", err)
	}
	eventsA, _ := s.Query(ctx, a, store.Query{})
	eventsB, _ := s.Query(ctx, b, store.Query{})
	if len(eventsA) != 1 || eventsA[0].ID != evtA.ID {
		t.Fatalf("scope a returned %d events", len(eventsA))
	}
	if len(eventsB) != 1 || eventsB[0].ID != evtB.ID {
		t.Fatalf("scope b returned %d events", len(eventsB))
	}
	if ok, _ := s.Has(ctx, a, evtB.ID); ok {
		t.Fatalf("scope a leaked an event stored under scope b")
	}
}

func testQuery(t *testing.T, factory Factory) {
	s, ctx := newStore(t, factory)
	scope := scopeA()
	events := []nostr.Event{
		event(t, 10, 10, 1000, "old"),
		event(t, 10, 10, 2000, "mid-a"),
		event(t, 11, 11, 2000, "mid-b"),
		event(t, 10, 10, 3000, "new"),
	}
	batch := make([]store.Event, len(events))
	for i, evt := range events {
		batch[i] = store.Event{Scope: scope, Event: evt}
	}
	if err := s.Put(ctx, batch...); err != nil {
		t.Fatalf("put: %v", err)
	}

	asc, err := s.Query(ctx, scope, store.Query{})
	if err != nil {
		t.Fatalf("query asc: %v", err)
	}
	wantAsc := []int64{1000, 2000, 2000, 3000}
	if got := timestamps(asc); !equalInt64(got, wantAsc) {
		t.Fatalf("asc order = %v, want %v", got, wantAsc)
	}

	desc, _ := s.Query(ctx, scope, store.Query{Descending: true})
	wantDesc := []int64{3000, 2000, 2000, 1000}
	if got := timestamps(desc); !equalInt64(got, wantDesc) {
		t.Fatalf("desc order = %v, want %v", got, wantDesc)
	}

	limited, _ := s.Query(ctx, scope, store.Query{Descending: true, Limit: 2})
	if len(limited) != 2 || limited[0].CreatedAt != 3000 {
		t.Fatalf("limit 2 desc = %v", timestamps(limited))
	}

	kinds, _ := s.Query(ctx, scope, store.Query{Kinds: []nostr.Kind{11}})
	if len(kinds) != 1 || kinds[0].Content != "mid-b" {
		t.Fatalf("kind filter returned %d events", len(kinds))
	}

	// Since/Until are inclusive bounds.
	window, _ := s.Query(ctx, scope, store.Query{Since: 2000, Until: 2000})
	if len(window) != 2 {
		t.Fatalf("inclusive [2000,2000] returned %d events", len(window))
	}

	byID, _ := s.Query(ctx, scope, store.Query{IDs: []nostr.ID{events[2].ID}})
	if len(byID) != 1 || byID[0].ID != events[2].ID {
		t.Fatalf("id filter returned %d events", len(byID))
	}
}

// testIDs checks the id-only query matches Query's ordering and filtering.
func testIDs(t *testing.T, factory Factory) {
	s, ctx := newStore(t, factory)
	scope := scopeA()
	a := event(t, 10, 10, 1000, "old")
	b := event(t, 10, 11, 2000, "mid")
	c := event(t, 10, 12, 3000, "new")
	if err := s.Put(ctx, store.Event{Scope: scope, Event: a}, store.Event{Scope: scope, Event: b}, store.Event{Scope: scope, Event: c}); err != nil {
		t.Fatalf("put: %v", err)
	}
	ids, err := s.IDs(ctx, scope, store.Query{Descending: true, Limit: 2})
	if err != nil {
		t.Fatalf("ids: %v", err)
	}
	if len(ids) != 2 || ids[0] != c.ID || ids[1] != b.ID {
		t.Fatalf("ids = %v, want [%s %s]", ids, c.ID, b.ID)
	}
	window, err := s.IDs(ctx, scope, store.Query{Since: 2000})
	if err != nil {
		t.Fatalf("ids since: %v", err)
	}
	if len(window) != 2 || window[0] != b.ID || window[1] != c.ID {
		t.Fatalf("ids since = %v, want [%s %s]", window, b.ID, c.ID)
	}
}

// testPutRumors covers the cached decrypted-rumor side channel (STORE_TODO S2):
// a rumor is only attached to an existing wrap, survives a re-Put of the wrap,
// and is reported by QueryScopes.
func testPutRumors(t *testing.T, factory Factory) {
	s, ctx := newStore(t, factory)
	scope := scopeA()
	wrap := event(t, nostr.KindGiftWrap, 1, 100, "wrap-a")
	other := event(t, nostr.KindGiftWrap, 2, 200, "wrap-b")
	if err := s.Put(ctx, store.Event{Scope: scope, Event: wrap}); err != nil {
		t.Fatalf("put: %v", err)
	}
	// No rumor yet.
	got := queryOpened(t, s, ctx, scope, store.Query{})
	if len(got) != 1 || got[0].HasRumor {
		t.Fatalf("before PutRumors = %#v, want one row without a rumor", got)
	}

	rumor := event(t, 1, 9, 100, "decrypted")
	// A rumor for an unstored wrap must be ignored, not create a row.
	if err := s.PutRumors(ctx, store.Rumor{Scope: scope, ID: other.ID, Event: rumor}); err != nil {
		t.Fatalf("put rumor (unstored): %v", err)
	}
	if n := len(queryEvents(t, s, ctx, scope, store.Query{})); n != 1 {
		t.Fatalf("PutRumors for an unstored wrap created a row (count %d)", n)
	}

	if err := s.PutRumors(ctx, store.Rumor{Scope: scope, ID: wrap.ID, Event: rumor}); err != nil {
		t.Fatalf("put rumor: %v", err)
	}
	got = queryOpened(t, s, ctx, scope, store.Query{})
	if len(got) != 1 || !got[0].HasRumor || got[0].Rumor.Content != "decrypted" {
		t.Fatalf("after PutRumors = %#v, want the cached rumor", got)
	}

	// Re-putting the wrap (replace) must not lose the cached rumor.
	if err := s.Put(ctx, store.Event{Scope: scope, Event: wrap}); err != nil {
		t.Fatalf("re-put: %v", err)
	}
	if got = queryOpened(t, s, ctx, scope, store.Query{}); len(got) != 1 || !got[0].HasRumor {
		t.Fatalf("re-Put lost the cached rumor: %#v", got)
	}
	// PutNew (ignore) must not lose it either.
	if _, err := s.PutNew(ctx, store.Event{Scope: scope, Event: wrap}); err != nil {
		t.Fatalf("put new: %v", err)
	}
	if got = queryOpened(t, s, ctx, scope, store.Query{}); len(got) != 1 || !got[0].HasRumor {
		t.Fatalf("PutNew lost the cached rumor: %#v", got)
	}
}

// testQueryScopes covers the multi-scope opened read (STORE_TODO S4): results
// are partitioned by scope, honor each scope's limit and order, and match the
// wraps a per-scope Query returns.
func testQueryScopes(t *testing.T, factory Factory) {
	s, ctx := newStore(t, factory)
	a, b := scopeA(), scopeB()
	aEvents := []nostr.Event{
		event(t, 10, 1, 1000, "a-old"),
		event(t, 10, 1, 2000, "a-mid"),
		event(t, 10, 1, 3000, "a-new"),
	}
	bEvents := []nostr.Event{
		event(t, 10, 2, 1500, "b-old"),
		event(t, 10, 2, 2500, "b-new"),
	}
	for _, evt := range aEvents {
		if err := s.Put(ctx, store.Event{Scope: a, Event: evt}); err != nil {
			t.Fatalf("put a: %v", err)
		}
	}
	for _, evt := range bEvents {
		if err := s.Put(ctx, store.Event{Scope: b, Event: evt}); err != nil {
			t.Fatalf("put b: %v", err)
		}
	}
	// Cache one rumor to prove it rides along.
	if err := s.PutRumors(ctx, store.Rumor{Scope: a, ID: aEvents[2].ID, Event: event(t, 1, 7, 3000, "rumor")}); err != nil {
		t.Fatalf("put rumor: %v", err)
	}

	got, err := s.QueryScopes(ctx, []store.ScopeQuery{
		{Scope: a, Query: store.Query{Descending: true, Limit: 2}},
		{Scope: b, Query: store.Query{Descending: true}},
	})
	if err != nil {
		t.Fatalf("query scopes: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("query scopes returned %d partitions, want 2", len(got))
	}
	if len(got[0]) != 2 || got[0][0].Event.Content != "a-new" || got[0][1].Event.Content != "a-mid" {
		t.Fatalf("partition a = %v, want a-new/a-mid (limit 2 desc)", contents(got[0]))
	}
	if !got[0][0].HasRumor || got[0][0].Rumor.Content != "rumor" {
		t.Fatalf("cached rumor did not ride along: %#v", got[0][0])
	}
	if got[0][1].HasRumor {
		t.Fatalf("uncached row reported a rumor: %#v", got[0][1])
	}
	if len(got[1]) != 2 || got[1][0].Event.Content != "b-new" || got[1][1].Event.Content != "b-old" {
		t.Fatalf("partition b = %v, want b-new/b-old", contents(got[1]))
	}

	// The wraps match a per-scope Query exactly.
	queries := []store.ScopeQuery{
		{Scope: a, Query: store.Query{Descending: true, Limit: 2}},
		{Scope: b, Query: store.Query{Descending: true}},
	}
	for i, sq := range queries {
		want, err := s.Query(ctx, sq.Scope, sq.Query)
		if err != nil {
			t.Fatalf("query %d: %v", i, err)
		}
		if len(want) != len(got[i]) {
			t.Fatalf("partition %d has %d rows, per-scope Query has %d", i, len(got[i]), len(want))
		}
	}
}

// testQueryOpenedStream covers the streaming opened read: delivery follows
// the query's order and limit exactly like QueryScopes, cached rumors ride
// along, a callback error stops the stream, and the callback may write back
// to the store (a fold caches the rumors it opens) without deadlocking on a
// lock or an open cursor.
func testQueryOpenedStream(t *testing.T, factory Factory) {
	s, ctx := newStore(t, factory)
	streamer, ok := s.(store.OpenedStreamer)
	if !ok {
		t.Fatalf("store %T does not implement store.OpenedStreamer", s)
	}
	scope := scopeA()
	events := []nostr.Event{
		event(t, 10, 1, 1000, "old"),
		event(t, 10, 1, 2000, "mid-a"),
		event(t, 11, 1, 2000, "mid-b"),
		event(t, 10, 1, 3000, "new"),
	}
	for _, evt := range events {
		if err := s.Put(ctx, store.Event{Scope: scope, Event: evt}); err != nil {
			t.Fatalf("put: %v", err)
		}
	}
	rumor := event(t, 1, 7, 3000, "rumor")
	if err := s.PutRumors(ctx, store.Rumor{Scope: scope, ID: events[3].ID, Event: rumor}); err != nil {
		t.Fatalf("put rumor: %v", err)
	}

	collect := func(q store.Query) []store.OpenedEvent {
		var got []store.OpenedEvent
		err := streamer.QueryOpenedStream(ctx, scope, q, func(ev store.OpenedEvent) error {
			got = append(got, ev)
			return nil
		})
		if err != nil {
			t.Fatalf("stream %v: %v", q, err)
		}
		return got
	}

	asc := collect(store.Query{})
	if got := contents(asc); len(got) != 4 || got[0] != "old" || got[1] != "mid-a" && got[1] != "mid-b" || got[3] != "new" {
		t.Fatalf("asc stream = %v, want old, mid-*, new", got)
	}
	// The full order must match QueryScopes exactly, tie-break included.
	want, err := s.QueryScopes(ctx, []store.ScopeQuery{{Scope: scope, Query: store.Query{}}})
	if err != nil {
		t.Fatalf("query scopes: %v", err)
	}
	for i := range want[0] {
		if asc[i].Event.ID != want[0][i].Event.ID {
			t.Fatalf("stream order diverges from QueryScopes at %d", i)
		}
	}
	if !asc[3].HasRumor || asc[3].Rumor.Content != "rumor" {
		t.Fatalf("cached rumor did not ride along: %#v", asc[3])
	}
	if asc[0].HasRumor {
		t.Fatalf("uncached row reported a rumor: %#v", asc[0])
	}

	desc := collect(store.Query{Descending: true, Limit: 2})
	if len(desc) != 2 || desc[0].Event.Content != "new" || desc[1].Event.CreatedAt != 2000 {
		t.Fatalf("desc limit 2 stream = %v, want new then a mid", contents(desc))
	}

	// A callback error stops the stream and is returned as-is.
	stop := errors.New("stop")
	calls := 0
	err = streamer.QueryOpenedStream(ctx, scope, store.Query{}, func(store.OpenedEvent) error {
		calls++
		return stop
	})
	if !errors.Is(err, stop) || calls != 1 {
		t.Fatalf("callback error = %v after %d calls, want stop after 1", err, calls)
	}

	// A nil callback is rejected, not a panic.
	if err := streamer.QueryOpenedStream(ctx, scope, store.Query{}, nil); !errors.Is(err, store.ErrNilStreamCallback) {
		t.Fatalf("nil callback = %v, want ErrNilStreamCallback", err)
	}

	// The callback may write back to the store mid-stream: a fold caches the
	// rumors it opens while the stream is running.
	fresh := event(t, 1, 9, 1000, "fresh")
	calls = 0
	err = streamer.QueryOpenedStream(ctx, scope, store.Query{}, func(ev store.OpenedEvent) error {
		calls++
		if calls == 1 {
			if err := s.PutRumors(ctx, store.Rumor{Scope: scope, ID: ev.Event.ID, Event: fresh}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("stream with in-callback PutRumors: %v", err)
	}
	if got := queryOpened(t, s, ctx, scope, store.Query{}); !got[0].HasRumor || got[0].Rumor.Content != "fresh" {
		t.Fatalf("in-callback PutRumors = %#v, want the cached rumor on the first row", got[0])
	}
}

func queryOpened(t *testing.T, s store.Store, ctx context.Context, scope store.Scope, q store.Query) []store.OpenedEvent {
	t.Helper()
	got, err := s.QueryScopes(ctx, []store.ScopeQuery{{Scope: scope, Query: q}})
	if err != nil {
		t.Fatalf("query scopes: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("query scopes returned %d partitions, want 1", len(got))
	}
	return got[0]
}

func queryEvents(t *testing.T, s store.Store, ctx context.Context, scope store.Scope, q store.Query) []nostr.Event {
	t.Helper()
	events, err := s.Query(ctx, scope, q)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	return events
}

func contents(opened []store.OpenedEvent) []string {
	out := make([]string, len(opened))
	for i, e := range opened {
		out[i] = e.Event.Content
	}
	return out
}

func testGetDelete(t *testing.T, factory Factory) {
	s, ctx := newStore(t, factory)
	scope := scopeA()
	evt := event(t, nostr.KindGiftWrap, 1, 100, "x")
	if err := s.Put(ctx, store.Event{Scope: scope, Event: evt}); err != nil {
		t.Fatalf("put: %v", err)
	}
	got, ok, err := s.Get(ctx, scope, evt.ID)
	if err != nil || !ok || got.ID != evt.ID {
		t.Fatalf("get = %v, %v, %v", got.ID, ok, err)
	}
	if err := s.Delete(ctx, scope, evt.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, ok, _ := s.Get(ctx, scope, evt.ID); ok {
		t.Fatalf("event still present after delete")
	}
	if err := s.Delete(ctx, scope, evt.ID); err != nil {
		t.Fatalf("deleting a missing event: %v", err)
	}
}

func testCursor(t *testing.T, factory Factory) {
	s, ctx := newStore(t, factory)
	scope := scopeA()
	if err := s.SetCursor(ctx, scope, 500); err != nil {
		t.Fatalf("set cursor: %v", err)
	}
	if got, _ := s.Cursor(ctx, scope); got != 500 {
		t.Fatalf("cursor = %d, want 500", got)
	}
	if err := s.SetCursor(ctx, scope, 400); err != nil {
		t.Fatalf("set cursor backward: %v", err)
	}
	if got, _ := s.Cursor(ctx, scope); got != 500 {
		t.Fatalf("cursor moved backward to %d", got)
	}
	if err := s.SetCursor(ctx, scope, 900); err != nil {
		t.Fatalf("set cursor forward: %v", err)
	}
	if got, _ := s.Cursor(ctx, scope); got != 900 {
		t.Fatalf("cursor = %d, want 900", got)
	}
}

func testBlobs(t *testing.T, factory Factory) {
	s, ctx := newStore(t, factory)
	if _, ok, err := s.Blob(ctx, "access"); err != nil || ok {
		t.Fatalf("blob missing = %v, %v; want false, nil", ok, err)
	}
	if err := s.PutBlob(ctx, "access", []byte("one")); err != nil {
		t.Fatalf("put blob: %v", err)
	}
	if value, ok, _ := s.Blob(ctx, "access"); !ok || !bytes.Equal(value, []byte("one")) {
		t.Fatalf("blob = %q, %v", value, ok)
	}
	// Overwriting must not alias the caller's buffer.
	buf := []byte("two")
	if err := s.PutBlob(ctx, "access", buf); err != nil {
		t.Fatalf("overwrite blob: %v", err)
	}
	buf[0] = 'X'
	if value, _, _ := s.Blob(ctx, "access"); !bytes.Equal(value, []byte("two")) {
		t.Fatalf("blob aliased caller buffer: %q", value)
	}
	if err := s.DeleteBlob(ctx, "access"); err != nil {
		t.Fatalf("delete blob: %v", err)
	}
	if _, ok, _ := s.Blob(ctx, "access"); ok {
		t.Fatalf("blob still present after delete")
	}
}

// testBlobBatch covers the batched read used by a profile lookup: present keys
// are returned, unset keys are omitted, and a duplicate key is harmless.
func testBlobBatch(t *testing.T, factory Factory) {
	s, ctx := newStore(t, factory)
	if err := s.PutBlob(ctx, "a", []byte("one")); err != nil {
		t.Fatalf("put a: %v", err)
	}
	if err := s.PutBlob(ctx, "b", []byte("two")); err != nil {
		t.Fatalf("put b: %v", err)
	}
	got, err := s.Blobs(ctx, []string{"a", "missing", "b", "a"})
	if err != nil {
		t.Fatalf("blobs: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("blobs returned %d entries, want 2", len(got))
	}
	if !bytes.Equal(got["a"], []byte("one")) || !bytes.Equal(got["b"], []byte("two")) {
		t.Fatalf("blobs = %v, want a=one b=two", got)
	}
	if _, ok := got["missing"]; ok {
		t.Fatalf("blobs returned an unset key")
	}
	if empty, err := s.Blobs(ctx, nil); err != nil || len(empty) != 0 {
		t.Fatalf("blobs(nil) = %v, %v; want empty, nil", empty, err)
	}
}

func testClose(t *testing.T, factory Factory) {
	s, cleanup := factory(t)
	if cleanup != nil {
		t.Cleanup(cleanup)
	}
	ctx := context.Background()
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
	if err := s.Put(ctx, store.Event{Scope: scopeA(), Event: event(t, nostr.KindGiftWrap, 1, 1, "a")}); !errors.Is(err, store.ErrClosed) {
		t.Fatalf("put after close = %v, want ErrClosed", err)
	}
	if err := s.SetCursor(ctx, scopeA(), 1); !errors.Is(err, store.ErrClosed) {
		t.Fatalf("set cursor after close = %v, want ErrClosed", err)
	}
}

func scopeA() store.Scope {
	return store.Scope{Community: [32]byte{1}, Address: pubkey(1)}
}

func scopeB() store.Scope {
	return store.Scope{Community: [32]byte{2}, Address: pubkey(2)}
}

func pubkey(b byte) nostr.PubKey {
	return nostr.SecretKey{b}.Public()
}

// event builds and signs a distinct event.
func event(t *testing.T, kind nostr.Kind, seed byte, createdAt int64, content string) nostr.Event {
	t.Helper()
	sk := nostr.SecretKey{seed}
	evt := nostr.Event{
		Kind:      kind,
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

func timestamps(events []nostr.Event) []int64 {
	out := make([]int64, len(events))
	for i, evt := range events {
		out[i] = int64(evt.CreatedAt)
	}
	return out
}

func equalInt64(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
