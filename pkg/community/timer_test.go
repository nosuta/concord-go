package community

import (
	"strings"
	"testing"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

func TestMetadataMessageExpirationRoundTrip(t *testing.T) {
	meta := Metadata{Name: "Vector", Description: "hi", MessageExpiration: 2592000}
	encoded, err := meta.Encode()
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	decoded, err := DecodeMetadata(encoded)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if decoded.Name != "Vector" || decoded.MessageExpiration != 2592000 {
		t.Fatalf("decoded = %#v", decoded)
	}
	// The protocol field must be spelled exactly.
	if got := string(encoded); !strings.Contains(got, `"message_expiration":2592000`) {
		t.Fatalf("encoded metadata = %s", got)
	}
}

func TestTimerNoticeRumor(t *testing.T) {
	channelID := [32]byte{7}
	actor := (nostr.SecretKey{3}).Public()
	rumor, err := TimerNoticeRumor(actor, channelID, 4, 2592000, 1_700_000_000_123)
	if err != nil {
		t.Fatalf("timer notice: %v", err)
	}
	if rumor.Kind != KindTimerNotice || !rumor.CheckID() {
		t.Fatalf("rumor = %#v", rumor)
	}
	if len(rumor.Tags) != 4 {
		t.Fatalf("tags = %#v", rumor.Tags)
	}
	if timer, ok := TimerOf(rumor); !ok || timer != 2592000 {
		t.Fatalf("timer = %d, %v", timer, ok)
	}
	if ms, err := wire.ParseMS(rumor); err != nil || ms != 1_700_000_000_123 {
		t.Fatalf("ms = %d, %v", ms, err)
	}
	if _, ok := TimerOf(nostr.Event{}); ok {
		t.Fatalf("empty rumor yielded a timer")
	}
}
