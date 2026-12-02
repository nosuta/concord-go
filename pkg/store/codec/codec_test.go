package codec

import (
	"bytes"
	"testing"

	"github.com/nosuta/nostr"
)

func sampleEvent() nostr.Event {
	var id nostr.ID
	var pk nostr.PubKey
	var sig [64]byte
	for i := range id {
		id[i] = byte(i)
		pk[i] = byte(255 - i)
	}
	for i := range sig {
		sig[i] = byte(i * 3)
	}
	return nostr.Event{
		ID:        id,
		PubKey:    pk,
		CreatedAt: 1_700_000_123,
		Kind:      1059,
		Tags: nostr.Tags{
			{"e", "abc", "wss://relay.example"},
			{"p", "def"},
			{"e", "abc"}, // duplicate element value and repeated tag kind
			{},           // empty tag
		},
		Content: "hello world — with unicode ✓",
		Sig:     sig,
	}
}

// TestRoundTrip proves the binary form is lossless, including tag order and
// duplicate tags (STORE_TODO S3).
func TestRoundTrip(t *testing.T) {
	evt := sampleEvent()
	raw := Encode(evt)
	if len(raw) == 0 || raw[0] != VersionBinary {
		t.Fatalf("Encode did not write a version byte: %v", raw[:1])
	}
	got, err := Decode(raw)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if got.ID != evt.ID || got.PubKey != evt.PubKey || got.Sig != evt.Sig {
		t.Fatalf("identity fields differ: %+v", got)
	}
	if got.CreatedAt != evt.CreatedAt || got.Kind != evt.Kind || got.Content != evt.Content {
		t.Fatalf("scalar fields differ: %+v", got)
	}
	if len(got.Tags) != len(evt.Tags) {
		t.Fatalf("tags = %v, want %v", got.Tags, evt.Tags)
	}
	for i := range evt.Tags {
		if len(got.Tags[i]) != len(evt.Tags[i]) {
			t.Fatalf("tag %d = %v, want %v", i, got.Tags[i], evt.Tags[i])
		}
		for j := range evt.Tags[i] {
			if got.Tags[i][j] != evt.Tags[i][j] {
				t.Fatalf("tag %d elem %d = %q, want %q", i, j, got.Tags[i][j], evt.Tags[i][j])
			}
		}
	}
}

// TestBinaryIsSmallerThanJSON is the point of S3: the binary form is materially
// smaller than canonical JSON, so less is read and parsed per row.
func TestBinaryIsSmallerThanJSON(t *testing.T) {
	evt := sampleEvent()
	raw := Encode(evt)
	if len(raw) >= len(evt.String()) {
		t.Fatalf("binary %d bytes is not smaller than JSON %d bytes", len(raw), len(evt.String()))
	}
}

// TestDecodeLegacyJSON proves rows written before S3 (canonical JSON) still
// decode, so an existing database keeps working.
func TestDecodeLegacyJSON(t *testing.T) {
	evt := sampleEvent()
	got, err := Decode([]byte(evt.String()))
	if err != nil {
		t.Fatalf("Decode(json): %v", err)
	}
	if got.ID != evt.ID || got.Content != evt.Content || len(got.Tags) != len(evt.Tags) {
		t.Fatalf("legacy json round-trip differs: %+v", got)
	}
}

func TestDecodeRejectsCorrupt(t *testing.T) {
	evt := sampleEvent()
	raw := Encode(evt)
	cases := map[string][]byte{
		"empty":               {},
		"truncated header":    {VersionBinary, 1, 2, 3},
		"truncated content":   raw[:len(raw)-1],
		"unsupported version": {9, 9, 9},
	}
	for name, blob := range cases {
		if _, err := Decode(blob); err == nil {
			t.Fatalf("%s: Decode succeeded, want an error", name)
		}
	}
}

// TestEncodeStable proves encoding is deterministic.
func TestEncodeStable(t *testing.T) {
	evt := sampleEvent()
	if !bytes.Equal(Encode(evt), Encode(evt)) {
		t.Fatal("Encode is not deterministic")
	}
}
