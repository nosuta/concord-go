package client

import (
	"context"
	"testing"

	"github.com/nosuta/nostr"
)

// TestMatchProfileNames covers the kind-0 name index: a label prefix ranks
// ahead of a label substring, and the shortened npub is indexed too.
func TestMatchProfileNames(t *testing.T) {
	pool := newFakePool()
	ctx := context.Background()

	alice := nostr.SecretKey{41}
	bob := nostr.SecretKey{42}
	pool.store(
		profileEvent(t, alice, map[string]string{"name": "fiatjaf"}, nostr.Timestamp(10)),
		profileEvent(t, bob, map[string]string{"name": "bob"}, nostr.Timestamp(10)),
	)

	c, err := New(Config{Pool: pool, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.FetchProfiles(ctx, []nostr.PubKey{alice.Public(), bob.Public()}); err != nil {
		t.Fatalf("fetch profiles: %v", err)
	}

	rank := func(query string) map[nostr.PubKey]int {
		out := map[nostr.PubKey]int{}
		for _, m := range c.MatchProfileNames(query) {
			out[m.PubKey] = m.Rank
		}
		return out
	}

	// A label prefix is rank 0 and does not match bob.
	prefix := rank("fiat")
	if prefix[alice.Public()] != 0 || len(prefix) != 1 {
		t.Fatalf("MatchProfileNames(fiat) = %v, want alice rank 0 only", prefix)
	}
	// A label substring is rank 1.
	if got := rank("atja"); got[alice.Public()] != 1 {
		t.Fatalf("MatchProfileNames(atja) = %v, want alice rank 1", got)
	}
	// The shortened npub is indexed at rank 2.
	if got := rank(shortNpub(alice.Public())); got[alice.Public()] != 2 {
		t.Fatalf("MatchProfileNames(short npub) = %v, want alice rank 2", got)
	}
	if got := rank("nomatch"); len(got) != 0 {
		t.Fatalf("MatchProfileNames(nomatch) = %v, want empty", got)
	}
}

// TestProfileCacheBounded proves the cache is LRU-bounded and that the indexes
// are evicted with it, so a long session cannot grow without bound.
func TestProfileCacheBounded(t *testing.T) {
	pool := newFakePool()
	ctx := context.Background()

	alice := nostr.SecretKey{43}
	bob := nostr.SecretKey{44}
	carol := nostr.SecretKey{45}
	pool.store(
		profileEvent(t, alice, map[string]string{"name": "alice"}, nostr.Timestamp(10)),
		profileEvent(t, bob, map[string]string{"name": "bob"}, nostr.Timestamp(10)),
		profileEvent(t, carol, map[string]string{"name": "carol"}, nostr.Timestamp(10)),
	)

	c, err := New(Config{Pool: pool, Relays: []string{"wss://relay.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	c.profileCacheMax = 2

	if _, err := c.FetchProfiles(ctx, []nostr.PubKey{
		alice.Public(), bob.Public(), carol.Public(),
	}); err != nil {
		t.Fatalf("fetch profiles: %v", err)
	}

	c.profileMu.Lock()
	cacheLen := len(c.profileCache)
	_, aliceIndexed := c.nameOf[alice.Public()]
	_, carolIndexed := c.nameOf[carol.Public()]
	c.profileMu.Unlock()

	if cacheLen != 2 {
		t.Fatalf("cache size = %d, want 2 (bounded)", cacheLen)
	}
	if aliceIndexed {
		t.Fatalf("alice still indexed after eviction")
	}
	if !carolIndexed {
		t.Fatalf("carol evicted, want retained")
	}
	// The evicted name no longer matches; the retained ones do.
	if matches := c.MatchProfileNames("alice"); len(matches) != 0 {
		t.Fatalf("MatchProfileNames(alice) = %v, want empty after eviction", matches)
	}
	if matches := c.MatchProfileNames("carol"); len(matches) != 1 {
		t.Fatalf("MatchProfileNames(carol) = %v, want one hit", matches)
	}
}
