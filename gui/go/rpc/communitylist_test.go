package rpc

import (
	"context"
	"testing"
	"time"

	"github.com/nosuta/concord-go/client"
	"github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/nostr"
)

// TestCommunityListThrottle covers the guard that stops repeated
// CommunityService.List calls (rail reloads after ReadyEvents, re-subscribes
// after an engine rebuild) from re-fetching the list every second on Web.
func TestCommunityListThrottle(t *testing.T) {
	engine, err := client.New(client.Config{})
	if err != nil {
		t.Fatal(err)
	}
	other, err := client.New(client.Config{})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	old := now.Add(-communityListSyncInterval - time.Second)

	cases := []struct {
		name        string
		last        time.Time
		lastEngine  *client.Client
		engine      *client.Client
		hasSessions bool
		want        bool
	}{
		{"never synced", time.Time{}, nil, engine, true, false},
		{"cold first sweep", now, engine, engine, false, false},
		{"adopted and recent", now, engine, engine, true, true},
		{"adopted but stale", old, engine, engine, true, false},
		{"rebuilt engine", now, engine, other, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := communityListThrottled(tc.last, tc.lastEngine, tc.engine, tc.hasSessions)
			if got != tc.want {
				t.Fatalf("throttled = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestCommunityListSettled covers the per-account bookkeeping behind
// ListCommunitiesResponse.Pending: a completed fetch settles one account on one
// engine, and a rebuilt engine starts over so its empty rail is not trusted.
func TestCommunityListSettled(t *testing.T) {
	engine, err := client.New(client.Config{})
	if err != nil {
		t.Fatal(err)
	}
	other, err := client.New(client.Config{})
	if err != nil {
		t.Fatal(err)
	}
	resetState(t)
	state.mu.Lock()
	state.engine = engine
	state.mu.Unlock()
	account := nostr.PubKey{1}

	if state.communityListSettledFor(engine, account) {
		t.Fatal("settled before any fetch")
	}
	state.markCommunityListSettled(engine, []nostr.PubKey{{2}})
	if state.communityListSettledFor(engine, account) {
		t.Fatal("another account's fetch settled this one")
	}
	state.markCommunityListSettled(engine, []nostr.PubKey{account})
	if !state.communityListSettledFor(engine, account) {
		t.Fatal("not settled after its own fetch")
	}
	if state.communityListSettledFor(other, account) {
		t.Fatal("a rebuilt engine inherited the settlement")
	}
	// A fetch that finishes after a rebuild describes the closed client and
	// must not make the live engine's empty rail look conclusive.
	state.markCommunityListSettled(other, []nostr.PubKey{account})
	if state.communityListSettledFor(other, account) {
		t.Fatal("a closed engine settled the account")
	}
}

// TestListPendingClearsAfterCommunityListFetch covers the fresh-store signal
// List reports when it has not fetched the Community List yet: an empty rail is
// pending (the frontend keeps its startup spinner) until the background fetch
// finishes, even when that fetch found nothing.
func TestListPendingClearsAfterCommunityListFetch(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	// The first List serves the empty local rail and starts the background
	// fetch, which fails fast here (the test engine has no relay pool) and
	// still counts as settled: the empty rail is the honest answer.
	if _, err := (&CommunityServer{}).List(ctx, &pb.ListCommunitiesRequest{}); err != nil {
		t.Fatalf("first List: %v", err)
	}
	// A fetch attempt can take a couple of seconds even without a pool (the
	// engine still resolves the account's relay list), so allow well over the
	// engine's 10s sync bound.
	deadline := time.Now().Add(communityListSyncTimeout + 5*time.Second)
	for {
		state.mu.Lock()
		engine := state.engine
		state.mu.Unlock()
		if state.communityListSettledFor(engine, sk.Public()) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("community list fetch never settled")
		}
		time.Sleep(5 * time.Millisecond)
	}

	second, err := (&CommunityServer{}).List(ctx, &pb.ListCommunitiesRequest{})
	if err != nil {
		t.Fatalf("second List: %v", err)
	}
	if second.Pending || len(second.Communities) != 0 {
		t.Fatalf("second List = %d communities, pending = %v; want 0 and not pending",
			len(second.Communities), second.Pending)
	}
}
