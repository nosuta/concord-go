package rpc

import (
	"testing"

	"github.com/nosuta/concord-go/client"
)

// TestPinsToProtoCarriesEmojis covers the NIP-30 emoji definitions a pinned
// message declares: they reach the GUI so :shortcode: renders as the image in
// the pinned list too, not only in the timeline.
func TestPinsToProtoCarriesEmojis(t *testing.T) {
	out := pinsToProto([]client.PinnedMessage{{
		Content: "hi :party:",
		Emojis:  []client.CustomEmoji{{Shortcode: "party", URL: "https://example.com/party.png"}},
	}})
	if len(out) != 1 {
		t.Fatalf("out = %d messages, want 1", len(out))
	}
	emojis := out[0].GetEmojis()
	if len(emojis) != 1 {
		t.Fatalf("emojis = %d, want 1", len(emojis))
	}
	if emojis[0].Shortcode != "party" || emojis[0].Url != "https://example.com/party.png" {
		t.Fatalf("emoji = %+v", emojis[0])
	}
}
