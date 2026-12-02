package wire

import (
	"math"
	"strings"
	"testing"

	"github.com/nosuta/nostr"
)

func TestNormalizeHex(t *testing.T) {
	got, err := NormalizeHex(strings.Repeat("AB", 32))
	if err != nil || got != strings.Repeat("ab", 32) {
		t.Fatalf("normalization failed: %q, %v", got, err)
	}
	for _, value := range []string{"", strings.Repeat("a", 63), strings.Repeat("a", 65), strings.Repeat("z", 64)} {
		if _, err := NormalizeHex(value); err == nil {
			t.Errorf("accepted invalid hex %q", value)
		}
	}
}

func TestCanonicalNumbers(t *testing.T) {
	for _, value := range []uint64{0, 1, 999, math.MaxUint64} {
		got, err := ParseTagNumber(TagNumber(value))
		if err != nil || got != value {
			t.Fatalf("roundtrip failed: %d, %v", got, err)
		}
	}
	for _, value := range []string{"", "+1", "-1", "00", "01", " 1", "1.0", "18446744073709551616"} {
		if _, err := ParseTagNumber(value); err == nil {
			t.Errorf("accepted noncanonical number %q", value)
		}
	}
}

func TestParseMS(t *testing.T) {
	for _, tags := range []nostr.Tags{nil, {{"ms", "0"}}, {{"ms", "999"}}} {
		evt := nostr.Event{CreatedAt: 2, Tags: tags}
		got, err := ParseMS(evt)
		if err != nil || got < 2000 || got > 2999 {
			t.Fatalf("invalid time: %d, %v", got, err)
		}
	}
	for _, tags := range []nostr.Tags{{{"ms"}}, {{"ms", "1000"}}, {{"ms", "-1"}}, {{"ms", "01"}}, {{"ms", "1"}, {"ms", "2"}}} {
		if _, err := ParseMS(nostr.Event{CreatedAt: 2, Tags: tags}); err == nil {
			t.Errorf("accepted malformed tags: %v", tags)
		}
	}
	for _, timestamp := range []nostr.Timestamp{-1, math.MaxInt64} {
		if _, err := ParseMS(nostr.Event{CreatedAt: timestamp}); err == nil {
			t.Errorf("accepted invalid timestamp: %d", timestamp)
		}
	}
}

func TestSizeLimits(t *testing.T) {
	if CheckPlaintext(MaxPlaintextSize) != nil || CheckPlaintext(MaxPlaintextSize+1) == nil {
		t.Fatal("incorrect plaintext size boundary")
	}
	if CheckEventSize(make([]byte, MaxEventSize)) != nil || CheckEventSize(make([]byte, MaxEventSize+1)) == nil {
		t.Fatal("incorrect event size boundary")
	}
}
