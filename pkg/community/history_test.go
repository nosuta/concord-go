package community

import (
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nosuta/concord-go/pkg/ckdf"
)

func TestPublishedHistoryParsesValidPlanes(t *testing.T) {
	var channelID [32]byte
	channelID[0] = 0x42
	root := [32]byte{0x21}
	epoch := uint64(3)
	group, err := ckdf.NewGroupKey(LabelChannel, root[:], channelID[:], &epoch)
	if err != nil {
		t.Fatalf("derive history group: %v", err)
	}
	secretHex := hex.EncodeToString(group.SecretKey[:])
	otherSecret := strings.Repeat("11", 32)
	raw, err := json.Marshal([]any{
		[]any{epoch, secretHex},
		[]any{4, "not-hex"},
		[]any{"5", secretHex},
		[]any{nil, secretHex},
		[]any{9007199254740992.0, secretHex},
		[]any{6, secretHex, "extra"},
		[]any{7, otherSecret},
		[]any{8, strings.Repeat("00", 32)},
	})
	if err != nil {
		t.Fatalf("marshal history: %v", err)
	}
	meta := ChannelMetadata{Extra: map[string]json.RawMessage{HistoryField: raw}}
	got := PublishedHistory(meta)
	if len(got) != 2 {
		t.Fatalf("PublishedHistory returned %d planes (%+v), want 2", len(got), got)
	}
	if got[0].Epoch != epoch || got[0].Address != group.PublicKey || got[0].ConvKey != group.ConvKey {
		t.Fatalf("first plane = %+v, want epoch %d address %x", got[0], epoch, group.PublicKey)
	}
	other, err := ckdf.GroupKeyFromSecret(historyHex32(t, otherSecret))
	if err != nil {
		t.Fatalf("other group: %v", err)
	}
	if got[1].Epoch != 7 || got[1].Address != other.PublicKey || got[1].ConvKey != other.ConvKey {
		t.Fatalf("second plane = %+v, want epoch 7 address %x", got[1], other.PublicKey)
	}
}

func TestPublishedHistoryCapsAt128AndIgnoresMalformedField(t *testing.T) {
	secretHex := strings.Repeat("22", 32)
	entries := make([][]any, 0, 130)
	for i := 0; i < 130; i++ {
		entries = append(entries, []any{i, secretHex})
	}
	raw, err := json.Marshal(entries)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	got := PublishedHistory(ChannelMetadata{Extra: map[string]json.RawMessage{HistoryField: raw}})
	if len(got) != MaxPublishedHistory {
		t.Fatalf("PublishedHistory returned %d, want %d", len(got), MaxPublishedHistory)
	}
	// A non-array or absent field names no planes rather than failing the Channel.
	for _, bad := range []string{`"history"`, `{}`, `null`, `not json`} {
		if out := PublishedHistory(ChannelMetadata{Extra: map[string]json.RawMessage{HistoryField: json.RawMessage(bad)}}); len(out) != 0 {
			t.Errorf("history %s returned %d planes, want 0", bad, len(out))
		}
	}
	if out := PublishedHistory(ChannelMetadata{}); len(out) != 0 {
		t.Errorf("absent history returned %d planes, want 0", len(out))
	}
}

func historyHex32(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 32 {
		t.Fatalf("bad hex32 %q: %v", s, err)
	}
	return b
}
