package client

import (
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/nostr"
)

// TestWriterScopesForRestrictedChannel covers the Soapbox announcements case:
// a restricted channel wraps posts at the writer address but encrypts them to
// the channel's read key. A reader must therefore open those wraps with a key
// set whose address is the writer address and whose conv key is the read key.
func TestWriterScopesForRestrictedChannel(t *testing.T) {
	c, session := newOwnerSession(t)
	ch, err := session.CreateChannel(t.Context(), community.ChannelDefinition{Name: "announcements"}, c.Now())
	if err != nil {
		t.Fatalf("create channel: %v", err)
	}

	read, ok := session.chatScopeFor(ch.ID)
	if !ok {
		t.Fatal("no read scope")
	}
	var writer [32]byte
	writer[0] = 0x42
	session.mu.Lock()
	session.state.Writers[ch.ID] = community.WritersLedger{
		Channel: ch.ID,
		Ledger:  []community.LedgerEntry{{Kind: "writer", Epoch: 7, Writer: writer}},
	}
	session.mu.Unlock()

	scopes := session.chatScopesFor(ch.ID)
	found := false
	for _, sc := range scopes {
		if sc.address != nostr.PubKey(writer) {
			continue
		}
		found = true
		if sc.keys.ConvKey != read.keys.ConvKey {
			t.Fatalf("writer scope conv key = %x, want read conv key %x", sc.keys.ConvKey, read.keys.ConvKey)
		}
	}
	if !found {
		t.Fatalf("no writer scope in %d chat scopes", len(scopes))
	}
}
