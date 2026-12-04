package client

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

// publishURLsAfter returns the relay sets recorded by publish calls at or after
// index start, so a test can isolate the relays one operation targeted.
func (p *fakePool) publishURLsAfter(start int) [][]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if start > len(p.publishURLs) {
		return nil
	}
	out := make([][]string, 0, len(p.publishURLs)-start)
	for _, urls := range p.publishURLs[start:] {
		out = append(out, append([]string(nil), urls...))
	}
	return out
}

// containsAll reports whether every wanted URL appears in urls.
func containsAll(urls, wanted []string) bool {
	set := make(map[string]struct{}, len(urls))
	for _, url := range urls {
		set[url] = struct{}{}
	}
	for _, url := range wanted {
		if _, ok := set[url]; !ok {
			return false
		}
	}
	return true
}

// TestLeaveTombstoneReachesStockRelays covers the cleared-storage resurrection:
// the pre-leave Community List was published to the account's relays and the
// stock dictionary relays, so the leave tombstone must reach both. Publishing
// it only to the NIP-65 outbox left the stock copy behind; clearing local
// storage then re-adopted that copy on the next login.
func TestLeaveTombstoneReachesStockRelays(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	relay := "wss://relay.example"
	sk := nostr.Generate()
	pub := sk.Public()
	c, err := New(Config{Pool: pool, Store: mem, Relays: []string{relay}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddAccount(sk); err != nil {
		t.Fatalf("add account: %v", err)
	}
	session, err := c.CreateCommunity(pub, CommunityOptions{Relays: []string{relay}})
	if err != nil {
		t.Fatalf("create community: %v", err)
	}
	if err := c.PublishCommunityList(ctx, pub, 1_700_000_000); err != nil {
		t.Fatalf("publish community list: %v", err)
	}

	before := pool.publishedCount()
	if err := c.LeaveCommunity(ctx, pub, session.CommunityID(), 1_700_000_100_000); err != nil {
		t.Fatalf("leave community: %v", err)
	}

	wanted := append([]string{relay}, invite.StockRelays...)
	found := false
	for _, urls := range pool.publishURLsAfter(before) {
		if containsAll(urls, wanted) {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("leave tombstone did not target the account relays and stock relays %v: %v",
			wanted, pool.publishURLsAfter(before))
	}

	// Clearing local storage drops the local leave tombstone, so the relay copy
	// is the only record. A fresh store on the same key must not re-adopt the
	// community from the pre-leave list.
	fresh := store.NewMemStore()
	t.Cleanup(func() { _ = fresh.Close() })
	relogin, err := New(Config{Pool: pool, Store: fresh, Relays: []string{relay}})
	if err != nil {
		t.Fatalf("new relogin client: %v", err)
	}
	if _, err := relogin.AddAccount(sk); err != nil {
		t.Fatalf("add relogin account: %v", err)
	}
	opened, err := relogin.SyncCommunityList(ctx, pub)
	if err != nil {
		t.Fatalf("sync after cleared storage: %v", err)
	}
	if len(opened) != 0 {
		t.Fatalf("re-adopted %d sessions after cleared storage, want 0", len(opened))
	}
}

// blockingFirstPublishPool lets a test block the first publish after arming.
// A leave starts with the courtesy Guestbook publish; blocking it until the
// caller's deadline models a community relay that demands AUTH or stalls.
type blockingFirstPublishPool struct {
	*fakePool
	mu      sync.Mutex
	armed   bool
	blocked bool
}

func (p *blockingFirstPublishPool) arm() {
	p.mu.Lock()
	p.armed = true
	p.mu.Unlock()
}

func (p *blockingFirstPublishPool) PublishMany(ctx context.Context, urls []string, evt nostr.Event) chan nostr.PublishResult {
	p.mu.Lock()
	block := p.armed && !p.blocked
	if block {
		p.blocked = true
	}
	p.mu.Unlock()
	if !block {
		return p.fakePool.PublishMany(ctx, urls, evt)
	}
	out := make(chan nostr.PublishResult)
	go func() {
		<-ctx.Done()
		close(out)
	}()
	return out
}

// TestLeaveTombstonePublishesDespiteGuestbookDeadline covers the other half of
// the cleared-storage resurrection: the Guestbook SendLeave shares the RPC
// deadline and can consume all of it. The tombstone publish must run on its own
// budget, or the only durable leave record never reaches a relay.
func TestLeaveTombstonePublishesDespiteGuestbookDeadline(t *testing.T) {
	base := newFakePool()
	pool := &blockingFirstPublishPool{fakePool: base}
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })

	relay := "wss://relay.example"
	sk := nostr.Generate()
	pub := sk.Public()
	c, err := New(Config{Pool: pool, Store: mem, Relays: []string{relay}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.AddAccount(sk); err != nil {
		t.Fatalf("add account: %v", err)
	}
	session, err := c.CreateCommunity(pub, CommunityOptions{Relays: []string{relay}})
	if err != nil {
		t.Fatalf("create community: %v", err)
	}
	if err := c.PublishCommunityList(context.Background(), pub, 1_700_000_000); err != nil {
		t.Fatalf("publish community list: %v", err)
	}

	// A short caller deadline: the blocked Guestbook publish consumes it, and
	// the detached tombstone publish must still run.
	pool.arm()
	leaveCtx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if err := c.LeaveCommunity(leaveCtx, pub, session.CommunityID(), 1_700_000_100_000); err != nil {
		t.Fatalf("leave community: %v", err)
	}

	keyer, ok := c.accountSigner(pub)
	if !ok {
		t.Fatal("account signer missing")
	}
	merged, err := c.fetchCommunityList(context.Background(), pub, keyer)
	if err != nil {
		t.Fatalf("fetch community list: %v", err)
	}
	if len(merged.Entries) != 0 {
		t.Fatalf("entries after leave = %d, want 0", len(merged.Entries))
	}
	if len(merged.Tombstones) != 1 || merged.Tombstones[0].CommunityID != session.CommunityID() {
		t.Fatalf("tombstones after leave = %+v, want one for %x",
			merged.Tombstones, session.CommunityID())
	}
}
