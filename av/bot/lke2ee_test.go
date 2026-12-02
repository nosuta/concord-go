package bot

import (
	"bytes"
	"encoding/hex"
	"testing"
)

// TestLiveKitFrameVector pins the LiveKit GCM frame cryptor to a vector
// produced by Node's WebCrypto using the exact parameters livekit-client uses:
// HKDF-SHA256 over the per-sender key with salt "LKFrameEncryptionKey", 128
// zero info bytes, AES-128-GCM output; frame =
// header(1) || ciphertext+tag || iv(12) || ivLen(1) || kid(1).
func TestLiveKitFrameVector(t *testing.T) {
	senderKey := mustHex(t, "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f")
	plaintext := mustHex(t, "a0a1a2a3a4a5a6a7a8a9aaabacadaeaf")
	wantKey := mustHex(t, "6d0dd7b3d6f4efde47ab9a9e15abde76")
	frame := mustHex(t, "a0701b2b8ec446500978b1c7de0d5d193770ee1e519ad2ca7749aa2e419a31a90102030405060708090a0b0c0c00")

	var sender [32]byte
	copy(sender[:], senderKey)
	frameKey := LiveKitFrameKey(sender)
	if !bytes.Equal(frameKey[:], wantKey) {
		t.Fatalf("frame key = %x, want %x", frameKey, wantKey)
	}

	decoded, err := DecryptLiveKitFrame(frameKey, frame)
	if err != nil {
		t.Fatalf("decrypt node frame: %v", err)
	}
	if !bytes.Equal(decoded, plaintext) {
		t.Fatalf("plaintext = %x, want %x", decoded, plaintext)
	}
}

func TestLiveKitFrameRoundTrip(t *testing.T) {
	var key [16]byte
	for i := range key {
		key[i] = byte(0x40 + i)
	}
	for _, msg := range [][]byte{{0x01}, bytes.Repeat([]byte{0xab}, 160), bytes.Repeat([]byte{0x00}, 1200)} {
		frame, err := EncryptLiveKitFrame(key, 0, msg)
		if err != nil {
			t.Fatal(err)
		}
		got, err := DecryptLiveKitFrame(key, frame)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		if !bytes.Equal(got, msg) {
			t.Fatalf("round trip = %x, want %x", got, msg)
		}
		// The first byte stays in the clear, as LiveKit requires.
		if frame[0] != msg[0] {
			t.Fatalf("header byte = %02x, want %02x", frame[0], msg[0])
		}
	}

	// Tampering with the authenticated header must fail.
	frame, err := EncryptLiveKitFrame(key, 0, []byte{0x01, 0x02, 0x03})
	if err != nil {
		t.Fatal(err)
	}
	frame[0] ^= 0xff
	if _, err := DecryptLiveKitFrame(key, frame); err != ErrLiveKitFrame {
		t.Fatalf("tampered err = %v, want ErrLiveKitFrame", err)
	}
	if _, err := DecryptLiveKitFrame(key, []byte{1, 2}); err != ErrLiveKitFrame {
		t.Fatalf("short err = %v, want ErrLiveKitFrame", err)
	}
}

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
