package bot

import (
	"context"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/voice"
)

func TestSyntheticProviderRoundTrip(t *testing.T) {
	var media [32]byte
	media[0] = 7
	const identity = "bot-a"

	sealer, err := voice.SenderSealer(media, identity)
	if err != nil {
		t.Fatal(err)
	}
	key, err := voice.SenderKey(media, identity)
	if err != nil {
		t.Fatal(err)
	}
	provider := NewSyntheticProvider(sealer, 20*time.Millisecond, 160)

	for i := 0; i < 3; i++ {
		sample, err := provider.NextSample(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if sample.Duration != 20*time.Millisecond {
			t.Fatalf("duration = %s", sample.Duration)
		}
		plaintext, err := voice.OpenFrame(voice.FrameKey(key), sample.Data)
		if err != nil {
			t.Fatalf("open frame %d: %v", i, err)
		}
		frame, err := DecodeSynthetic(plaintext)
		if err != nil {
			t.Fatalf("decode frame %d: %v", i, err)
		}
		if frame.Seq != uint32(i) || frame.Size != 160 {
			t.Fatalf("frame %d = %+v", i, frame)
		}
	}
	if provider.Seq() != 3 {
		t.Fatalf("provider seq = %d, want 3", provider.Seq())
	}

	// A frame sealed for one identity must not open under another.
	other, err := voice.SenderKey(media, "bot-b")
	if err != nil {
		t.Fatal(err)
	}
	sample, err := provider.NextSample(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := voice.OpenFrame(voice.FrameKey(other), sample.Data); err == nil {
		t.Fatal("frame opened under the wrong identity")
	}
}

func TestDecodeSyntheticRejects(t *testing.T) {
	if _, err := DecodeSynthetic([]byte{1, 2, 3}); err != ErrShortFrame {
		t.Fatalf("short err = %v", err)
	}
	bad := make([]byte, 16)
	// Declared size 999 disagrees with the 16-byte frame.
	bad[4], bad[5] = 0x03, 0xe7
	if _, err := DecodeSynthetic(bad); err != ErrSizeMismatch {
		t.Fatalf("size err = %v", err)
	}
}
