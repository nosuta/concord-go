package bot

import (
	"bytes"
	"testing"
)

func TestOggOpusWriterRoundTrip(t *testing.T) {
	packets, err := TonePackets()
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	w, err := NewOggOpusWriter(&buf, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range packets {
		if err := w.WritePacket(p, 960); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	parsed, err := parseOggPackets(buf.Bytes())
	if err != nil {
		t.Fatalf("reparse: %v", err)
	}
	if len(parsed) != len(packets)+2 {
		t.Fatalf("packets = %d, want %d (+2 headers)", len(parsed), len(packets)+2)
	}
	if !bytes.HasPrefix(parsed[0], []byte("OpusHead")) || !bytes.HasPrefix(parsed[1], []byte("OpusTags")) {
		t.Fatal("missing OpusHead/OpusTags")
	}
	for i, p := range packets {
		if !bytes.Equal(parsed[i+2], p) {
			t.Fatalf("audio packet %d mismatch", i)
		}
	}
}
