package rpc

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/nostr"
)

// TestSessionResolvesAcrossAccountSwitch covers RPC_TODO R7: the lock-free
// session snapshot must never hand one account's session to another, and must
// resolve again after switching back.
func TestSessionResolvesAcrossAccountSwitch(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	skA := nostr.Generate()
	skB := nostr.Generate()

	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: skA.Hex()}); err != nil {
		t.Fatalf("import A: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "A"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	community := created.Community.Id

	if _, session, err := state.session(ctx, community); err != nil || session == nil {
		t.Fatalf("A session = %v, %v", session, err)
	}
	if state.sessionView.Load() == nil {
		t.Fatal("session view was not published")
	}

	// Switching to B must not hand back A's session for A's community.
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: skB.Hex()}); err != nil {
		t.Fatalf("import B: %v", err)
	}
	if _, leaked, err := state.session(ctx, community); err == nil {
		t.Fatalf("B resolved a session for A's community: %v", leaked)
	}

	// Switching back resolves A's session again.
	if _, err := (&AccountServer{}).SelectAccount(ctx, &pb.SelectAccountRequest{Pubkey: skA.Public().Hex()}); err != nil {
		t.Fatalf("select A: %v", err)
	}
	_, session, err := state.session(ctx, community)
	if err != nil || session == nil {
		t.Fatalf("A session after switch back = %v, %v", session, err)
	}
	if session.Account() != skA.Public() {
		t.Fatalf("session account = %s, want A", session.Account().Hex())
	}
}
