package client

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/communitylist"
)

// TestHeldRootsProvidePublicChatScopes covers the Armada interop case: the
// Community List carries one root key per epoch, and a public channel's chat
// stream is addressed under each of them. A session that only derives the
// current root cannot read messages written under a retained earlier root.
func TestHeldRootsProvidePublicChatScopes(t *testing.T) {
	c, session := newOwnerSession(t)
	ctx := context.Background()
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "announcements"}, c.Now())
	if err != nil {
		t.Fatalf("create channel: %v", err)
	}

	var oldRoot [32]byte
	oldRoot[0] = 0x77
	raw, err := json.Marshal([]map[string]any{{"epoch": 1, "key": hex.EncodeToString(oldRoot[:])}})
	if err != nil {
		t.Fatalf("marshal held roots: %v", err)
	}
	snap := communitylist.Snapshot{Custom: map[string]json.RawMessage{"held_roots": raw}}
	roots := heldRootsFromList(snap)
	if len(roots) != 1 || roots[0].Epoch != 1 || roots[0].Key != oldRoot {
		t.Fatalf("held roots = %+v, want one root at epoch 1", roots)
	}

	session.seedHeldRoots(ctx, roots)
	scopes := session.chatScopesFor(ch.ID)
	if len(scopes) != 2 {
		t.Fatalf("chat scopes = %d, want current plus retained root", len(scopes))
	}
	access := session.Access()
	access.CommunityRoot = oldRoot
	access.RootEpoch = 1
	want, ok := chatScopeForChannel(access, community.Channel{ID: ch.ID})
	if !ok {
		t.Fatal("derive expected scope")
	}
	if scopes[1].address != want.address {
		t.Fatalf("retained scope = %s, want %s", scopes[1].address, want.address)
	}
}
