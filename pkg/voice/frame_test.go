package voice

import (
	"bytes"
	"testing"
)

// TestFrameKeyVector pins FrameKey to the fixed media-layer KDF vector also
// used by the bot's LiveKit cryptor (Node WebCrypto, HKDF-SHA256 with salt
// "LKFrameEncryptionKey" and 128 zero info bytes, L=16).
func TestFrameKeyVector(t *testing.T) {
	material := [32]byte{}
	for i := range material {
		material[i] = byte(i)
	}
	want := [FrameKeyLen]byte{0x6d, 0x0d, 0xd7, 0xb3, 0xd6, 0xf4, 0xef, 0xde, 0x47, 0xab, 0x9a, 0x9e, 0x15, 0xab, 0xde, 0x76}
	if got := FrameKey(material); got != want {
		t.Fatalf("frame key = %x, want %x", got, want)
	}
}

func TestFrameRoundTrip(t *testing.T) {
	var material [32]byte
	for i := range material {
		material[i] = byte(i)
	}
	key := FrameKey(material)
	sealer, err := NewFrameSealer(key)
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range [][]byte{{}, []byte("opus frame"), bytes.Repeat([]byte{0xab}, 1200)} {
		frame, err := sealer.Seal(msg)
		if err != nil {
			t.Fatal(err)
		}
		if len(frame) != len(msg)+FrameOverhead {
			t.Fatalf("frame len = %d, want %d", len(frame), len(msg)+FrameOverhead)
		}
		got, err := OpenFrame(key, frame)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		if !bytes.Equal(got, msg) {
			t.Fatalf("round trip = %x, want %x", got, msg)
		}
	}
}

func TestFrameIVNeverRepeats(t *testing.T) {
	var key [FrameKeyLen]byte
	sealer, err := NewFrameSealer(key)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[[frameIVLen]byte]struct{}{}
	for i := 0; i < 256; i++ {
		frame, err := sealer.Seal([]byte("x"))
		if err != nil {
			t.Fatal(err)
		}
		var iv [frameIVLen]byte
		copy(iv[:], frame[:frameIVLen])
		if _, dup := seen[iv]; dup {
			t.Fatalf("IV repeated at frame %d", i)
		}
		seen[iv] = struct{}{}
	}
}

func TestFrameSealerPrefixIsRandom(t *testing.T) {
	var key [FrameKeyLen]byte
	a, err := NewFrameSealer(key)
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewFrameSealer(key)
	if err != nil {
		t.Fatal(err)
	}
	if a.prefix == b.prefix {
		t.Fatal("two sealers for one key share a prefix; IV domains could collide")
	}
}

func TestFrameRejections(t *testing.T) {
	var key, wrong [FrameKeyLen]byte
	key[0], wrong[0] = 1, 2
	sealer, err := NewFrameSealer(key)
	if err != nil {
		t.Fatal(err)
	}
	frame, err := sealer.Seal([]byte("hello"))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := OpenFrame(wrong, frame); err != ErrFrame {
		t.Fatalf("wrong key err = %v, want ErrFrame", err)
	}
	tampered := append([]byte(nil), frame...)
	tampered[len(tampered)-1] ^= 0xff
	if _, err := OpenFrame(key, tampered); err != ErrFrame {
		t.Fatalf("tampered err = %v, want ErrFrame", err)
	}
	if _, err := OpenFrame(key, frame[:FrameOverhead-1]); err != ErrFrame {
		t.Fatalf("short frame err = %v, want ErrFrame", err)
	}
}

func TestSenderSealerMatchesSenderKey(t *testing.T) {
	var media [32]byte
	media[0] = 0x42
	sealer, err := SenderSealer(media, "identity-abc")
	if err != nil {
		t.Fatal(err)
	}
	frame, err := sealer.Seal([]byte("payload"))
	if err != nil {
		t.Fatal(err)
	}
	key, err := SenderKey(media, "identity-abc")
	if err != nil {
		t.Fatal(err)
	}
	got, err := OpenFrame(FrameKey(key), frame)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "payload" {
		t.Fatalf("decoded = %q", got)
	}
}
