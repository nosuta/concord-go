package client

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nosuta/concord-go/pkg/ckdf"
	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/stream"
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

// TestWriterScopesUsePublishedHistoryReadKeys covers CORD-03 §1 with §2: a
// writer epoch can outlive a root rekey, so a restricted Channel's writer wrap
// may be encrypted to an earlier read key published in the Channel's history.
func TestWriterScopesUsePublishedHistoryReadKeys(t *testing.T) {
	ctx := context.Background()
	c, session := newOwnerSession(t)
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "announcements"}, c.Now())
	if err != nil {
		t.Fatalf("create channel: %v", err)
	}
	historySecret := strings.Repeat("11", 32)
	historyRaw, err := json.Marshal([]any{[]any{0, historySecret}})
	if err != nil {
		t.Fatalf("marshal history: %v", err)
	}
	if _, err := session.UpdateChannel(ctx, ch.ID, community.ChannelDefinition{
		Name:  "announcements",
		Extra: map[string]json.RawMessage{community.HistoryField: historyRaw},
	}, 1_700_000_001_000); err != nil {
		t.Fatalf("publish history: %v", err)
	}
	historyKey, err := ckdf.GroupKeyFromSecret([]byte(mustHex32(t, historySecret)))
	if err != nil {
		t.Fatalf("history group: %v", err)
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

	hasConv := func(keys stream.KeySet, want [32]byte) bool {
		if keys.ConvKey == want {
			return true
		}
		return false
	}
	for _, sc := range session.chatScopesFor(ch.ID) {
		if sc.address != nostr.PubKey(writer) {
			continue
		}
		foundRead := hasConv(sc.keys, read.keys.ConvKey)
		foundHistory := hasConv(sc.keys, historyKey.ConvKey)
		for _, alt := range sc.altKeys {
			foundRead = foundRead || hasConv(alt, read.keys.ConvKey)
			foundHistory = foundHistory || hasConv(alt, historyKey.ConvKey)
		}
		if !foundRead || !foundHistory {
			t.Fatalf("writer scope keys = %+v + %+v, want both current and published-history conv keys", sc.keys, sc.altKeys)
		}
		return
	}
	t.Fatalf("no writer scope among %d chat scopes", len(session.chatScopesFor(ch.ID)))
}

func mustHex32(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 32 {
		t.Fatalf("bad hex32 %q: %v", s, err)
	}
	return b
}
