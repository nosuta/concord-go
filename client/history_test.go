package client

import (
	"context"
	"sync"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

func TestHistoryReturnsStoredMessagesAscending(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, err := c.AddAccount(nostr.SecretKey{11})
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	channelID := [32]byte{5}
	session, err := c.CreateCommunity(owner, CommunityOptions{Channels: []community.Channel{{ID: channelID}}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	ctx := context.Background()
	for i, text := range []string{"one", "two", "three"} {
		at := wire.Millis(1_700_000_000_000 + int64(i))
		if _, err := session.SendMessage(ctx, channelID, text, at); err != nil {
			t.Fatalf("send %q: %v", text, err)
		}
	}

	all, err := session.History(ctx, channelID, 0)
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("history = %d messages, want 3", len(all))
	}
	for i, want := range []string{"one", "two", "three"} {
		if all[i].Content != want {
			t.Fatalf("message %d = %q, want %q", i, all[i].Content, want)
		}
		if all[i].Author != owner || all[i].Channel != channelID {
			t.Fatalf("message %d has wrong author/channel: %#v", i, all[i])
		}
	}

	last, err := session.History(ctx, channelID, 2)
	if err != nil {
		t.Fatalf("limited history: %v", err)
	}
	if len(last) != 2 || last[0].Content != "two" || last[1].Content != "three" {
		t.Fatalf("limited history = %#v", last)
	}
}

// TestHistoryFromStartsAtCursor covers the jump primitive: the page begins at
// the cursor message and runs forward (newer).
func TestHistoryFromStartsAtCursor(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, err := c.AddAccount(nostr.SecretKey{51})
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	channelID := [32]byte{10}
	session, err := c.CreateCommunity(owner, CommunityOptions{Channels: []community.Channel{{ID: channelID}}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	ctx := context.Background()
	for i, text := range []string{"one", "two", "three"} {
		at := wire.Millis(1_700_000_000_000 + int64(i))
		if _, err := session.SendMessage(ctx, channelID, text, at); err != nil {
			t.Fatalf("send %q: %v", text, err)
		}
	}
	all, err := session.History(ctx, channelID, 0)
	if err != nil || len(all) != 3 {
		t.Fatalf("history = %d (err %v), want 3", len(all), err)
	}
	mid := all[1] // "two"
	got, more, err := session.HistoryFrom(ctx, channelID, HistoryCursor{At: mid.At, ID: mid.ID}, 0)
	if err != nil {
		t.Fatalf("HistoryFrom: %v", err)
	}
	if !more || len(got) != 2 || got[0].Content != "two" || got[1].Content != "three" {
		t.Fatalf("HistoryFrom = %+v (more %v), want two/three", got, more)
	}
}

// TestLatestMessageAt covers the store-derived unread input: it returns the
// newest stored message's timestamp without scanning the channel's history.
func TestLatestMessageAt(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, _ := c.AddAccount(nostr.SecretKey{15})
	channelID := [32]byte{6}
	session, err := c.CreateCommunity(owner, CommunityOptions{Channels: []community.Channel{{ID: channelID}}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	ctx := context.Background()

	if at, ok, err := session.LatestMessageAt(ctx, channelID); err != nil || ok {
		t.Fatalf("empty latest = (%v, %v, %v), want not-found", at, ok, err)
	}
	for i, text := range []string{"a", "b", "c"} {
		if _, err := session.SendMessage(ctx, channelID, text, wire.Millis(1_700_000_000_000+int64(i))); err != nil {
			t.Fatalf("send %q: %v", text, err)
		}
	}
	at, ok, err := session.LatestMessageAt(ctx, channelID)
	if err != nil || !ok {
		t.Fatalf("latest = (%v, %v, %v), want found", at, ok, err)
	}
	if want := wire.Millis(1_700_000_000_002); at != want {
		t.Fatalf("latest = %v, want %v", at, want)
	}

	// A newer CORD-08 timer notice rides the Chat Plane but is control-like,
	// not a message: it must not be reported as the newest message, or an
	// unread badge would never clear.
	if err := session.SetMetadata(ctx, community.Metadata{Name: "T", MessageExpiration: 60}, wire.Millis(1_700_000_060_000)); err != nil {
		t.Fatalf("set metadata: %v", err)
	}
	at, ok, err = session.LatestMessageAt(ctx, channelID)
	if err != nil || !ok {
		t.Fatalf("latest after timer notice = (%v, %v, %v), want found", at, ok, err)
	}
	if want := wire.Millis(1_700_000_000_002); at != want {
		t.Fatalf("latest after timer notice = %v, want %v", at, want)
	}
}

// TestLatestMessageAtCachesThenUpdates covers the latest-message cache: a first
// read populates it, and a later message must update it rather than leaving a
// stale value (the rail polls LatestMessageAt on every reload).
func TestLatestMessageAtCachesThenUpdates(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, err := c.AddAccount(nostr.SecretKey{20})
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	channelID := [32]byte{12}
	session, err := c.CreateCommunity(owner, CommunityOptions{Channels: []community.Channel{{ID: channelID}}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	ctx := context.Background()

	if _, err := session.SendMessage(ctx, channelID, "one", wire.Millis(1_700_000_000_000)); err != nil {
		t.Fatalf("send one: %v", err)
	}
	at, ok, err := session.LatestMessageAt(ctx, channelID)
	if err != nil || !ok || at != wire.Millis(1_700_000_000_000) {
		t.Fatalf("latest after one = (%v, %v, %v)", at, ok, err)
	}

	// A newer message must be reflected; a stale cache would return the first.
	if _, err := session.SendMessage(ctx, channelID, "two", wire.Millis(1_700_000_001_000)); err != nil {
		t.Fatalf("send two: %v", err)
	}
	at, ok, err = session.LatestMessageAt(ctx, channelID)
	if err != nil || !ok || at != wire.Millis(1_700_000_001_000) {
		t.Fatalf("latest after two = (%v, %v, %v), want 1700000001000", at, ok, err)
	}
}

func TestHistoryBeforePagesBackward(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, err := c.AddAccount(nostr.SecretKey{13})
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	channelID := [32]byte{7}
	session, err := c.CreateCommunity(owner, CommunityOptions{Channels: []community.Channel{{ID: channelID}}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	ctx := context.Background()
	texts := []string{"one", "two", "three", "four", "five"}
	for i, text := range texts {
		at := wire.Millis(1_700_000_000_000 + int64(i))
		if _, err := session.SendMessage(ctx, channelID, text, at); err != nil {
			t.Fatalf("send %q: %v", text, err)
		}
	}

	// Newest page of two, then page backward using the oldest message as the
	// cursor, until no older messages remain.
	var got []string
	cursor := HistoryCursor{}
	rounds := 0
	for {
		rounds++
		page, more, err := session.HistoryBefore(ctx, channelID, cursor, 2)
		if err != nil {
			t.Fatalf("history before: %v", err)
		}
		contents := make([]string, 0, len(page))
		for _, message := range page {
			contents = append(contents, message.Content)
		}
		got = append(contents, got...)
		if !more {
			break
		}
		if len(page) == 0 {
			t.Fatalf("more=true but empty page")
		}
		oldest := page[0]
		cursor = HistoryCursor{At: oldest.At, ID: oldest.ID}
		if rounds > 5 {
			t.Fatalf("pagination did not terminate")
		}
	}
	if len(got) != len(texts) {
		t.Fatalf("paged %d messages, want %d: %#v", len(got), len(texts), got)
	}
	for i, want := range texts {
		if got[i] != want {
			t.Fatalf("message %d = %q, want %q (all %#v)", i, got[i], want, got)
		}
	}
}

func TestHistoryBeforeSameMillisecondCursor(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, err := c.AddAccount(nostr.SecretKey{14})
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	channelID := [32]byte{8}
	session, err := c.CreateCommunity(owner, CommunityOptions{Channels: []community.Channel{{ID: channelID}}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	ctx := context.Background()
	at := wire.Millis(1_700_000_000_500)
	for _, text := range []string{"a", "b", "c"} {
		if _, err := session.SendMessage(ctx, channelID, text, at); err != nil {
			t.Fatalf("send %q: %v", text, err)
		}
	}

	page, more, err := session.HistoryBefore(ctx, channelID, HistoryCursor{}, 2)
	if err != nil {
		t.Fatalf("history before: %v", err)
	}
	if len(page) != 2 || !more {
		t.Fatalf("first page = %d messages, more=%v; want 2, true", len(page), more)
	}
	cursor := HistoryCursor{At: page[0].At, ID: page[0].ID}
	rest, more, err := session.HistoryBefore(ctx, channelID, cursor, 2)
	if err != nil {
		t.Fatalf("history before: %v", err)
	}
	if len(rest) != 1 || more {
		t.Fatalf("second page = %d messages, more=%v; want 1, false", len(rest), more)
	}
	if rest[0].At != at || rest[0].ID == page[0].ID {
		t.Fatalf("second page cursor not distinguished: %#v", rest[0])
	}
}

// TestRecentMessagesMergesChannels covers the merged "All messages" feed: it
// draws from every channel, orders the union by timestamp, tags each message
// with its channel, and keeps only the newest limit.
func TestRecentMessagesMergesChannels(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, err := c.AddAccount(nostr.SecretKey{16})
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	first := [32]byte{3}
	second := [32]byte{4}
	session, err := c.CreateCommunity(owner, CommunityOptions{
		Channels: []community.Channel{{ID: first}, {ID: second}},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	ctx := context.Background()

	// Interleave channels so a naive per-channel concat would not be ordered:
	// first gets "a"(t0), "c"(t2); second gets "b"(t1), "d"(t3).
	send := func(channel [32]byte, text string, offset int64) {
		t.Helper()
		if _, err := session.SendMessage(ctx, channel, text, wire.Millis(1_700_000_000_000+offset)); err != nil {
			t.Fatalf("send %q: %v", text, err)
		}
	}
	send(first, "a", 0)
	send(second, "b", 1)
	send(first, "c", 2)
	send(second, "d", 3)

	all, err := session.RecentMessages(ctx, 10)
	if err != nil {
		t.Fatalf("recent: %v", err)
	}
	if len(all) != 4 {
		t.Fatalf("recent = %d messages, want 4", len(all))
	}
	for i, want := range []string{"a", "b", "c", "d"} {
		if all[i].Content != want {
			t.Fatalf("message %d = %q, want %q (all %#v)", i, all[i].Content, want, all)
		}
	}
	if all[0].Channel != first || all[1].Channel != second ||
		all[2].Channel != first || all[3].Channel != second {
		t.Fatalf("channel tags wrong: %#v", all)
	}

	last, err := session.RecentMessages(ctx, 2)
	if err != nil {
		t.Fatalf("limited recent: %v", err)
	}
	if len(last) != 2 || last[0].Content != "c" || last[1].Content != "d" {
		t.Fatalf("limited recent = %#v", last)
	}
}

func TestHistoryUnknownChannel(t *testing.T) {
	c, err := New(Config{Store: store.NewMemStore()})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, _ := c.AddAccount(nostr.SecretKey{12})
	session, err := c.CreateCommunity(owner, CommunityOptions{})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := session.History(context.Background(), [32]byte{9}, 0); err != ErrUnknownChannel {
		t.Fatalf("err = %v, want ErrUnknownChannel", err)
	}
}

// TestBackfillChannelBeforeFetchesOlder covers on-demand history paging: when
// the store only holds the newest messages (SyncChannel pulls just one page),
// BackfillChannelBefore pulls older wraps from relays so HistoryBefore can reach
// them. Without it, "load older messages" stalls after the synced window.
func TestBackfillChannelBeforeFetchesOlder(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, err := c.AddAccount(nostr.SecretKey{18})
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	channelID := [32]byte{10}
	session, err := c.CreateCommunity(owner, CommunityOptions{Channels: []community.Channel{{ID: channelID}}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	ctx := context.Background()
	texts := []string{"one", "two", "three", "four", "five"}
	wraps := make([]nostr.Event, 0, len(texts))
	for i, text := range texts {
		// One second apart: a wrap's created_at mirrors its rumor's second, so
		// same-second wraps would let the fake pool's order decide the page.
		at := wire.Millis(1_700_000_000_000 + int64(i)*1000)
		wrap, err := session.SendMessage(ctx, channelID, text, at)
		if err != nil {
			t.Fatalf("send %q: %v", text, err)
		}
		wraps = append(wraps, wrap)
	}

	// Simulate a store that only synced the newest message: remove the older
	// four, leaving the relays (fake pool) as the only source for them.
	sc, ok := session.chatScopeFor(channelID)
	if !ok {
		t.Fatal("no chat scope for channel")
	}
	for _, wrap := range wraps[:len(wraps)-1] {
		if err := mem.Delete(ctx, session.scope(sc.address), wrap.ID); err != nil {
			t.Fatalf("delete %s: %v", wrap.ID.Hex(), err)
		}
	}

	page, more, err := session.HistoryBefore(ctx, channelID, HistoryCursor{}, 2)
	if err != nil {
		t.Fatalf("store page: %v", err)
	}
	if len(page) != 1 || more {
		t.Fatalf("store page = %d messages, more=%v; want 1, false", len(page), more)
	}

	// Backfill older than the newest message, then page again. Two messages were
	// requested, so three wraps is a full probe page: the relays hold more.
	cursor := HistoryCursor{At: page[0].At, ID: page[0].ID}
	moreOnRelays, err := session.BackfillChannelBefore(ctx, channelID, cursor, 2)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if !moreOnRelays {
		t.Fatal("backfill more = false; want true (three wraps older than the cursor)")
	}
	older, more, err := session.HistoryBefore(ctx, channelID, cursor, 2)
	if err != nil {
		t.Fatalf("older page: %v", err)
	}
	if len(older) != 2 || !more {
		t.Fatalf("older page = %d messages, more=%v; want 2, true", len(older), more)
	}
	if older[0].Content != "three" || older[1].Content != "four" {
		t.Fatalf("older page = %q, %q; want three, four", older[0].Content, older[1].Content)
	}
}

// TestBackfillChannelBeforeStopsAtProbePage covers the paging contract that lets
// the GUI keep "load older" alive past the store's trimmed tail: one page plus
// one wrap is fetched, the fetch ends there (a reader waits on it), and the more
// flag says whether the relays still hold wraps below the cursor.
func TestBackfillChannelBeforeStopsAtProbePage(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, err := c.AddAccount(nostr.SecretKey{82})
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	channelID := [32]byte{11}
	session, err := c.CreateCommunity(owner, CommunityOptions{Channels: []community.Channel{{ID: channelID}}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	ctx := context.Background()
	texts := []string{"one", "two", "three", "four", "five", "six"}
	wraps := make([]nostr.Event, 0, len(texts))
	for i, text := range texts {
		// Distinct seconds: a wrap's created_at mirrors its rumor's second, and
		// the fake pool orders by it, so same-second wraps would make the page
		// boundary depend on insertion order.
		at := wire.Millis(1_700_000_000_000 + int64(i)*1000)
		wrap, err := session.SendMessage(ctx, channelID, text, at)
		if err != nil {
			t.Fatalf("send %q: %v", text, err)
		}
		wraps = append(wraps, wrap)
	}
	// Emulate the trimmed store: only the newest message survives locally, so
	// every page below it must come from relays.
	sc, ok := session.chatScopeFor(channelID)
	if !ok {
		t.Fatal("no chat scope for channel")
	}
	for _, wrap := range wraps[:len(wraps)-1] {
		if err := mem.Delete(ctx, session.scope(sc.address), wrap.ID); err != nil {
			t.Fatalf("delete %s: %v", wrap.ID.Hex(), err)
		}
	}
	tail, _, err := session.HistoryBefore(ctx, channelID, HistoryCursor{}, 1)
	if err != nil {
		t.Fatalf("tail page: %v", err)
	}
	if len(tail) != 1 || tail[0].Content != "six" {
		t.Fatalf("tail page = %#v, want six", tail)
	}

	// limit 2 needs three wraps (page + probe), and exactly three of the five
	// older wraps are newer than the one left over: the fetch must stop there.
	cursor := HistoryCursor{At: tail[0].At, ID: tail[0].ID}
	more, err := session.BackfillChannelBefore(ctx, channelID, cursor, 2)
	if err != nil {
		t.Fatalf("backfill 1: %v", err)
	}
	if !more {
		t.Fatal("backfill 1 more = false; want true (five wraps are older)")
	}
	stored, err := mem.Query(ctx, session.scope(sc.address), store.Query{})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(stored) != 4 {
		t.Fatalf("store holds %d wraps after one page, want 4 (tail + page + probe)", len(stored))
	}

	// Another page below those three still fills the probe page.
	page, _, err := session.HistoryBefore(ctx, channelID, cursor, 2)
	if err != nil {
		t.Fatalf("page 2: %v", err)
	}
	if len(page) != 2 {
		t.Fatalf("page 2 = %#v, want two messages", page)
	}
	cursor = HistoryCursor{At: page[0].At, ID: page[0].ID}
	more, err = session.BackfillChannelBefore(ctx, channelID, cursor, 2)
	if err != nil {
		t.Fatalf("backfill 2: %v", err)
	}
	if !more {
		t.Fatal("backfill 2 more = false; want true (three wraps are older)")
	}

	// The next page reaches the bottom of the history: a short probe page is the
	// only sound "no more" signal, and the GUI keeps the affordance until then.
	page, _, err = session.HistoryBefore(ctx, channelID, cursor, 2)
	if err != nil {
		t.Fatalf("page 3: %v", err)
	}
	if len(page) != 2 {
		t.Fatalf("page 3 = %#v, want two messages", page)
	}
	cursor = HistoryCursor{At: page[0].At, ID: page[0].ID}
	more, err = session.BackfillChannelBefore(ctx, channelID, cursor, 2)
	if err != nil {
		t.Fatalf("backfill 3: %v", err)
	}
	if more {
		t.Fatal("backfill 3 more = true; want false (one wrap is older, a short page)")
	}
}

// TestTrimChannelHistoryDefaultsToRetention covers the store's default tail
// depth: a channel the reader has paged back through stays local, so the next
// visit is a store read rather than a relay round-trip. Trimming to one page
// (the sync's newest window) is what used to evict that history.
func TestTrimChannelHistoryDefaultsToRetention(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, err := c.AddAccount(nostr.SecretKey{93})
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	channelID := [32]byte{12}
	session, err := c.CreateCommunity(owner, CommunityOptions{Channels: []community.Channel{{ID: channelID}}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	sc, ok := session.chatScopeFor(channelID)
	if !ok {
		t.Fatal("no chat scope for channel")
	}
	scope := session.scope(sc.address)
	ctx := context.Background()
	// Three times the old one-page tail, in distinct seconds so the trim's
	// boundary-second rule does not blur the count.
	wraps := DefaultChannelHistoryPage * 3
	for i := 0; i < wraps; i++ {
		var id nostr.ID
		id[0], id[1], id[2] = 0xDD, byte(i>>8), byte(i)
		if err := mem.Put(ctx, store.Event{Scope: scope, Event: nostr.Event{
			ID:        id,
			Kind:      nostr.Kind(1059),
			CreatedAt: nostr.Timestamp(1_699_000_000 + i),
			Content:   "wrap",
		}}); err != nil {
			t.Fatalf("put wrap %d: %v", i, err)
		}
	}

	removed, err := session.TrimChannelHistory(ctx, 0)
	if err != nil {
		t.Fatalf("trim (default): %v", err)
	}
	if removed != 0 {
		t.Fatalf("default trim removed %d wraps, want 0 (all inside the retention)", removed)
	}
	// The same tail trimmed to one page drops everything below it, which is the
	// behaviour the default no longer has.
	removed, err = session.TrimChannelHistory(ctx, DefaultChannelHistoryPage)
	if err != nil {
		t.Fatalf("trim (one page): %v", err)
	}
	if want := wraps - DefaultChannelHistoryPage; removed != want {
		t.Fatalf("one-page trim removed %d wraps, want %d", removed, want)
	}
}

// TestTrimChannelHistoryKeepsNewestTail covers the L2 retention pass: the store
// keeps only a channel's newest N wraps, so disk stays bounded. Older messages
// are not lost by the engine, only evicted from the local tail (they remain
// reachable on demand through BackfillChannelBefore).
func TestTrimChannelHistoryKeepsNewestTail(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, err := c.AddAccount(nostr.SecretKey{71})
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	channelID := [32]byte{7}
	session, err := c.CreateCommunity(owner, CommunityOptions{Channels: []community.Channel{{ID: channelID}}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	ctx := context.Background()
	for i, text := range []string{"one", "two", "three", "four", "five"} {
		at := wire.Millis(1_700_000_000_000 + int64(i)*1000)
		if _, err := session.SendMessage(ctx, channelID, text, at); err != nil {
			t.Fatalf("send %q: %v", text, err)
		}
	}

	removed, err := session.TrimChannelHistory(ctx, 2)
	if err != nil {
		t.Fatalf("trim: %v", err)
	}
	if removed != 3 {
		t.Fatalf("trim removed %d, want 3", removed)
	}
	all, err := session.History(ctx, channelID, 0)
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(all) != 2 || all[0].Content != "four" || all[1].Content != "five" {
		t.Fatalf("history after trim = %#v, want four/five", all)
	}
}

// queryRecordingStore wraps a MemStore and records the largest Limit a Query
// carried (and whether any query was unbounded, Limit 0), so a test can prove a
// history read is bounded rather than a full-scope scan.
type queryRecordingStore struct {
	*store.MemStore
	mu     sync.Mutex
	maxLim int
}

func (s *queryRecordingStore) Query(ctx context.Context, scope store.Scope, q store.Query) ([]nostr.Event, error) {
	s.record(q)
	return s.MemStore.Query(ctx, scope, q)
}

// QueryScopes is the read path History uses now, so it records there too.
func (s *queryRecordingStore) QueryScopes(ctx context.Context, queries []store.ScopeQuery) ([][]store.OpenedEvent, error) {
	for _, sq := range queries {
		s.record(sq.Query)
	}
	return s.MemStore.QueryScopes(ctx, queries)
}

// record notes a query's Limit, marking a full-scope scan (no limit, no time
// window) as unbounded.
func (s *queryRecordingStore) record(q store.Query) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// "Unbounded" is a query with no limit and no time window: a full-scope
	// scan. A Limit==0 query with Since/Until set is time-bounded (the
	// boundary-second completion) and is fine.
	if q.Limit == 0 && q.Since == 0 && q.Until == 0 {
		s.maxLim = -1
	} else if q.Limit > s.maxLim {
		s.maxLim = q.Limit
	}
}

func (s *queryRecordingStore) resetLimit() {
	s.mu.Lock()
	s.maxLim = 0
	s.mu.Unlock()
}

func (s *queryRecordingStore) limit() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.maxLim
}

// TestHistoryBeforeBoundsStoreRead covers STORE_TODO S1: a channel open reads a
// page-sized window instead of the whole stored scope. Junk wraps that fail to
// open stand in for the non-message traffic a chat scope also carries (thread
// replies, reactions), and must not be dragged into the newest page.
func TestHistoryBeforeBoundsStoreRead(t *testing.T) {
	rec := &queryRecordingStore{MemStore: store.NewMemStore()}
	t.Cleanup(func() { _ = rec.Close() })
	c, err := New(Config{Pool: newFakePool(), Store: rec})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, err := c.AddAccount(nostr.SecretKey{72})
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	channelID := [32]byte{21}
	session, err := c.CreateCommunity(owner, CommunityOptions{Channels: []community.Channel{{ID: channelID}}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	ctx := context.Background()

	// Five messages, one per second.
	texts := []string{"m0", "m1", "m2", "m3", "m4"}
	for i, text := range texts {
		if _, err := session.SendMessage(ctx, channelID, text, wire.Millis(1_700_000_000_000+int64(i)*1000)); err != nil {
			t.Fatalf("send %q: %v", text, err)
		}
	}

	// 200 older junk wraps in the same chat scope. They fail to open (not valid
	// wraps), which is exactly how a non-message wrap is skipped, and they are
	// older than every message so the newest page must never read them.
	sc, ok := session.chatScopeFor(channelID)
	if !ok {
		t.Fatal("no chat scope for channel")
	}
	scope := session.scope(sc.address)
	for i := 0; i < 200; i++ {
		var id nostr.ID
		id[0], id[1], id[2] = 0xEE, byte(i>>8), byte(i)
		err := rec.Put(ctx, store.Event{Scope: scope, Event: nostr.Event{
			ID:        id,
			Kind:      nostr.Kind(1059),
			CreatedAt: nostr.Timestamp(1_699_000_000 + i),
			Content:   "junk",
		}})
		if err != nil {
			t.Fatalf("put junk %d: %v", i, err)
		}
	}
	rec.resetLimit()

	page, more, err := session.HistoryBefore(ctx, channelID, HistoryCursor{}, 2)
	if err != nil {
		t.Fatalf("history before: %v", err)
	}
	if len(page) != 2 || page[0].Content != "m3" || page[1].Content != "m4" {
		t.Fatalf("page = %#v, want m3/m4", page)
	}
	if !more {
		t.Fatalf("more=false, want true (older messages exist)")
	}
	switch limit := rec.limit(); {
	case limit == 0:
		t.Fatalf("no bounded (Limit) query was issued")
	case limit < 0:
		t.Fatalf("an unbounded query was issued; the read is not bounded")
	case limit > 16:
		t.Fatalf("max Limit = %d, want a page-sized window", limit)
	}
}

// TestHistoryWarmReusesPersistedRumors covers STORE_TODO S2: the first channel
// read opens and persists each wrap's rumor, so a second read of the same wraps
// decrypts none. It asserts the exact wrap count via the stream census.
func TestHistoryWarmReusesPersistedRumors(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, err := c.AddAccount(nostr.SecretKey{73})
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	channelID := [32]byte{23}
	session, err := c.CreateCommunity(owner, CommunityOptions{Channels: []community.Channel{{ID: channelID}}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	ctx := context.Background()
	for i := 0; i < 20; i++ {
		if _, err := session.SendMessage(ctx, channelID, "m", wire.Millis(1_700_000_000_000+int64(i)*1000)); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}

	before, _ := stream.OpenEventStats()
	if _, err := session.History(ctx, channelID, 50); err != nil {
		t.Fatalf("first history: %v", err)
	}
	first, _ := stream.OpenEventStats()
	if first-before == 0 {
		t.Fatalf("first read decrypted nothing; the fixture has no wraps")
	}
	if _, err := session.History(ctx, channelID, 50); err != nil {
		t.Fatalf("second history: %v", err)
	}
	second, _ := stream.OpenEventStats()
	if got := second - first; got != 0 {
		t.Fatalf("second read decrypted %d wraps, want 0 (S2 cache not used)", got)
	}
}

// TestHistoryUsesCachedRumorsAfterCorruption proves the S2 trust model: once a
// wrap's rumor is cached, a later read uses it without re-opening, so even a
// wrap that can no longer be opened still yields its message. Without the cache
// the corrupted wraps would open-fail and be dropped.
func TestHistoryUsesCachedRumorsAfterCorruption(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, err := c.AddAccount(nostr.SecretKey{74})
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	channelID := [32]byte{24}
	session, err := c.CreateCommunity(owner, CommunityOptions{Channels: []community.Channel{{ID: channelID}}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		if _, err := session.SendMessage(ctx, channelID, "m", wire.Millis(1_700_000_000_000+int64(i)*1000)); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	if _, err := session.History(ctx, channelID, 50); err != nil {
		t.Fatalf("warm history: %v", err)
	}

	// Corrupt every stored chat wrap in place: same id (so the rumor key still
	// matches), invalid signature, so stream.OpenEvent would fail.
	sc, ok := session.chatScopeFor(channelID)
	if !ok {
		t.Fatal("no chat scope")
	}
	scope := session.scope(sc.address)
	wraps, err := mem.Query(ctx, scope, store.Query{})
	if err != nil {
		t.Fatalf("query wraps: %v", err)
	}
	if len(wraps) == 0 {
		t.Fatal("no stored chat wraps")
	}
	for _, wrap := range wraps {
		broken := wrap
		broken.Content = "not the real rumor"
		broken.Sig = [64]byte{}
		if err := mem.Put(ctx, store.Event{Scope: scope, Event: broken}); err != nil {
			t.Fatalf("corrupt wrap: %v", err)
		}
	}

	before, _ := stream.OpenEventStats()
	messages, err := session.History(ctx, channelID, 50)
	if err != nil {
		t.Fatalf("history after corruption: %v", err)
	}
	after, _ := stream.OpenEventStats()
	if len(messages) != 5 {
		t.Fatalf("history after corruption = %d messages, want 5 (cached rumors)", len(messages))
	}
	if got := after - before; got != 0 {
		t.Fatalf("read decrypted %d wraps despite the cache", got)
	}
}
