package client

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// pageFixture builds a channel with three stored messages and a store trimmed
// to the newest one, plus a couple of older non-message wraps on the relays.
// That is the shape that used to cost a relay probe on every read: the probe
// page (limit+1 wraps) holds fewer messages than the page size, so the store
// read comes up short at its own tail.
type pageFixture struct {
	client    *Client
	session   *Session
	pool      *fakePool
	mem       *store.MemStore
	channelID [32]byte
	cursor    HistoryCursor
	older     HistoryCursor
}

func newPageFixture(t *testing.T, secretByte byte, channelID [32]byte) pageFixture {
	t.Helper()
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, err := c.AddAccount(nostr.SecretKey{secretByte})
	if err != nil {
		t.Fatalf("add account: %v", err)
	}
	session, err := c.CreateCommunity(owner, CommunityOptions{
		Channels: []community.Channel{{ID: channelID}},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	ctx := context.Background()
	texts := []string{"one", "two", "three"}
	ids := make([]nostr.ID, 0, len(texts))
	wraps := make([]nostr.Event, 0, len(texts))
	for i, text := range texts {
		at := wire.Millis(1_700_000_000_000 + int64(i)*1000)
		wrap, rumor, err := session.SendMessageRumor(ctx, channelID, text, at)
		if err != nil {
			t.Fatalf("send %q: %v", text, err)
		}
		wraps = append(wraps, wrap)
		ids = append(ids, rumor.ID)
	}
	sc, ok := session.chatScopeFor(channelID)
	if !ok {
		t.Fatal("no chat scope for channel")
	}
	// Older non-message wraps on the relays only: a reaction or edit the channel
	// collected long ago. They count as history below the cursor without being
	// chat messages, exactly like the production wrap overhead.
	for i := 0; i < 2; i++ {
		junk := nostr.Event{
			Kind:      nostr.Kind(1059),
			PubKey:    sc.address,
			CreatedAt: nostr.Timestamp(1_699_999_000 + i),
			Content:   "junk",
		}
		junk.ID = junk.GetID()
		pool.mu.Lock()
		pool.stored = append(pool.stored, junk)
		pool.mu.Unlock()
	}
	// The store keeps only the newest message, like the trimmed tail after a
	// sync: everything below it has to come from the relays.
	for _, wrap := range wraps[:len(wraps)-1] {
		if err := mem.Delete(ctx, session.scope(sc.address), wrap.ID); err != nil {
			t.Fatalf("delete %s: %v", wrap.ID.Hex(), err)
		}
	}
	return pageFixture{
		client:    c,
		session:   session,
		pool:      pool,
		mem:       mem,
		channelID: channelID,
		cursor:    HistoryCursor{At: wire.Millis(1_700_000_000_000 + 2000), ID: ids[2]},
		older:     HistoryCursor{At: wire.Millis(1_700_000_000_000 + 1000), ID: ids[1]},
	}
}

// probes returns how many relay fetches the pool has seen.
func (f pageFixture) probes() int {
	f.pool.mu.Lock()
	defer f.pool.mu.Unlock()
	return len(f.pool.fetchURLs)
}

// TestHistoryPageServesWarmedPageWithoutProbe covers the boundary the prefetch
// warms: a page the store can already answer at the edge of its trimmed tail is
// served with more=true from the recorded frontier, instead of paying another
// relay round-trip just to learn that older wraps exist.
func TestHistoryPageServesWarmedPageWithoutProbe(t *testing.T) {
	f := newPageFixture(t, 51, [32]byte{31})
	ctx := context.Background()

	// First read: the store is short, so it probes and records the frontier.
	messages, more, err := f.session.HistoryPage(ctx, f.channelID, f.cursor, 3)
	if err != nil {
		t.Fatalf("first page: %v", err)
	}
	if !more {
		t.Fatal("first page more = false; want true (relays hold older wraps)")
	}
	if len(messages) != 2 {
		t.Fatalf("first page = %d messages, want 2 (two of the three are stored)", len(messages))
	}
	if f.probes() == 0 {
		t.Fatal("first page did not probe; the store was short")
	}

	// Second read of the same boundary: the frontier settles "more" locally.
	before := f.probes()
	messages, more, err = f.session.HistoryPage(ctx, f.channelID, f.cursor, 3)
	if err != nil {
		t.Fatalf("second page: %v", err)
	}
	if !more {
		t.Fatal("second page more = false; want true from the frontier")
	}
	if len(messages) != 2 {
		t.Fatalf("second page = %d messages, want 2", len(messages))
	}
	if got := f.probes(); got != before {
		t.Fatalf("second page probed the relays (%d -> %d); want a local answer", before, got)
	}
}

// TestHistoryPageProbesOlderThanFrontier keeps the proof honest: it covers the
// cursor it was taken at and anything newer, never an older page the store has
// not reached.
func TestHistoryPageProbesOlderThanFrontier(t *testing.T) {
	f := newPageFixture(t, 52, [32]byte{32})
	ctx := context.Background()
	if _, _, err := f.session.HistoryPage(ctx, f.channelID, f.cursor, 3); err != nil {
		t.Fatalf("first page: %v", err)
	}
	before := f.probes()

	// A cursor older than the frontier: the proof says nothing about what is
	// below it, so the page must probe.
	if _, _, err := f.session.HistoryPage(ctx, f.channelID, f.older, 3); err != nil {
		t.Fatalf("older page: %v", err)
	}
	if got := f.probes(); got == before {
		t.Fatal("older page did not probe; the frontier must not cover an older cursor")
	}
}

// TestHistoryPageFrontierSurvivesRestart proves the proof is persisted per
// account+community: a new session answers the same warmed boundary locally.
func TestHistoryPageFrontierSurvivesRestart(t *testing.T) {
	f := newPageFixture(t, 53, [32]byte{33})
	ctx := context.Background()
	if _, _, err := f.session.HistoryPage(ctx, f.channelID, f.cursor, 3); err != nil {
		t.Fatalf("first page: %v", err)
	}
	if _, ok, err := f.mem.Blob(ctx, frontierPersistKey(f.session.account, f.session.communityID)); err != nil || !ok {
		t.Fatalf("frontier not persisted (ok=%v err=%v)", ok, err)
	}

	restarted, err := New(Config{Pool: f.pool, Store: f.mem})
	if err != nil {
		t.Fatalf("restart client: %v", err)
	}
	if _, err := restarted.AddAccount(nostr.SecretKey{53}); err != nil {
		t.Fatalf("restart add account: %v", err)
	}
	sessions, err := restarted.Restore(ctx)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("restored %d sessions, want 1", len(sessions))
	}
	session := sessions[0]

	before := f.probes()
	if _, more, err := session.HistoryPage(ctx, f.channelID, f.cursor, 3); err != nil {
		t.Fatalf("restarted page: %v", err)
	} else if !more {
		t.Fatal("restarted page more = false; want true from the persisted frontier")
	}
	if got := f.probes(); got != before {
		t.Fatalf("restarted session probed the relays (%d -> %d); want the persisted frontier", before, got)
	}
}

// TestHistoryPageEmptyPageStillProbes keeps the frontier from serving nothing:
// a read with no stored messages cannot answer the reader, so it must fetch.
func TestHistoryPageEmptyPageStillProbes(t *testing.T) {
	f := newPageFixture(t, 54, [32]byte{34})
	ctx := context.Background()
	if _, _, err := f.session.HistoryPage(ctx, f.channelID, f.cursor, 3); err != nil {
		t.Fatalf("first page: %v", err)
	}
	// Drop every stored wrap: the frontier is still recorded, but the page has
	// nothing to serve.
	sc, ok := f.session.chatScopeFor(f.channelID)
	if !ok {
		t.Fatal("no chat scope")
	}
	wraps, err := f.mem.Query(ctx, f.session.scope(sc.address), store.Query{})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	for _, wrap := range wraps {
		if err := f.mem.Delete(ctx, f.session.scope(sc.address), wrap.ID); err != nil {
			t.Fatalf("delete: %v", err)
		}
	}
	before := f.probes()
	if _, _, err := f.session.HistoryPage(ctx, f.channelID, f.cursor, 3); err != nil {
		t.Fatalf("empty page: %v", err)
	}
	if got := f.probes(); got == before {
		t.Fatal("empty page did not probe; it has nothing to serve without fetching")
	}
}
