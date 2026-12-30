package community

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

// TestDecryptMedia covers the CORD-02 §6 metadata cipher: AES-256-GCM with a
// 12- and a 16-byte nonce (the Vector/0xChat-compatible form), with the
// pointer hash being the plaintext's SHA-256.
func TestDecryptMedia(t *testing.T) {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	plain := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 1, 2, 3}
	sum := sha256.Sum256(plain)
	hash := hex.EncodeToString(sum[:])

	for _, nonceSize := range []int{12, 16} {
		nonce := make([]byte, nonceSize)
		for i := range nonce {
			nonce[i] = byte(i + 1)
		}
		block, err := aes.NewCipher(key)
		if err != nil {
			t.Fatalf("cipher: %v", err)
		}
		gcm, err := cipher.NewGCMWithNonceSize(block, nonceSize)
		if err != nil {
			t.Fatalf("gcm: %v", err)
		}
		blob := gcm.Seal(nil, nonce, plain, nil)

		// DecryptMedia overwrites its input, so every call gets a copy.
		fresh := func() []byte { return append([]byte(nil), blob...) }
		got, err := DecryptMedia(fresh(), hex.EncodeToString(key), hex.EncodeToString(nonce), hash)
		if err != nil {
			t.Fatalf("nonce %d: %v", nonceSize, err)
		}
		if !bytes.Equal(got, plain) {
			t.Fatalf("nonce %d: plaintext mismatch", nonceSize)
		}

		// A client that hashes the ciphertext still verifies.
		cipherSum := sha256.Sum256(blob)
		if _, err := DecryptMedia(fresh(), hex.EncodeToString(key), hex.EncodeToString(nonce), hex.EncodeToString(cipherSum[:])); err != nil {
			t.Fatalf("nonce %d: ciphertext hash rejected: %v", nonceSize, err)
		}

		// A hash mismatch (and a bogus key) must fail closed.
		if _, err := DecryptMedia(fresh(), hex.EncodeToString(key), hex.EncodeToString(nonce), "00"); err == nil {
			t.Fatalf("nonce %d: hash mismatch accepted", nonceSize)
		}
		if _, err := DecryptMedia(fresh(), hex.EncodeToString(make([]byte, 32)), hex.EncodeToString(nonce), hash); err == nil {
			t.Fatalf("nonce %d: wrong key accepted", nonceSize)
		}
	}
}

// TestEncryptMediaUses16ByteNonce pins the upload-side nonce length. Vector's
// attachment cipher is AesGcm<Aes256, U16>, so it rejects a 12-byte nonce (the
// cipher.NewGCM default) with "Invalid nonce length": a blob this app uploads
// must carry 16 bytes to open there, even though Armada tolerates any length.
func TestEncryptMediaUses16ByteNonce(t *testing.T) {
	plain := []byte{0x89, 0x50, 0x4e, 0x47, 1, 2, 3}
	blob, key, nonce, hash, err := EncryptMedia(plain)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	rawNonce, err := hex.DecodeString(nonce)
	if err != nil {
		t.Fatalf("nonce is not hex: %v", err)
	}
	if len(rawNonce) != mediaNonceLen {
		t.Fatalf("nonce = %d bytes, want %d (Vector rejects any other length)", len(rawNonce), mediaNonceLen)
	}
	got, err := DecryptMedia(blob, key, nonce, hash)
	if err != nil {
		t.Fatalf("round trip: %v", err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("round trip plaintext mismatch")
	}
}

// TestDecryptMediaVectorVectors opens ciphertexts pinned by Vector's own
// attachment tests (crates/vector-core/src/crypto/mod.rs): the same key, a
// 16-byte nonce, plaintext of n bytes of (i*7+3), and ciphertext||tag. Matching
// them proves the non-96-bit-IV GCM derivation is byte-compatible with Vector.
func TestDecryptMediaVectorVectors(t *testing.T) {
	const (
		keyHex   = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
		nonceHex = "a0a1a2a3a4a5a6a7a8a9aaabacadaeaf"
	)
	cases := []struct {
		n  int
		ct string
	}{
		{0, "022f841c702b66b0bec8111f67de221d"},
		{1, "292017643f9281af327f9487e3df3e3d7c"},
		{16, "29a932a407ebe042f8dc56e1ba4ae8fc890ce0e3fa7321a07ba4f5bedc8e26e7"},
	}
	for _, tc := range cases {
		plain := make([]byte, tc.n)
		for i := range plain {
			plain[i] = byte(i*7 + 3)
		}
		sum := sha256.Sum256(plain)
		blob, err := hex.DecodeString(tc.ct)
		if err != nil {
			t.Fatalf("len %d: bad fixture: %v", tc.n, err)
		}
		got, err := DecryptMedia(blob, keyHex, nonceHex, hex.EncodeToString(sum[:]))
		if err != nil {
			t.Fatalf("len %d: %v", tc.n, err)
		}
		if !bytes.Equal(got, plain) {
			t.Fatalf("len %d: plaintext mismatch", tc.n)
		}
	}
}

// TestDecryptMediaStreamMatchesDecryptMedia pins the streaming decryptor to
// the buffered one: every plaintext size and chunk boundary (including
// 1-byte writes and sizes straddling the 16-byte GCM block and tag holdback)
// must produce identical plaintext, for both nonce lengths in the wild.
func TestDecryptMediaStreamMatchesDecryptMedia(t *testing.T) {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i * 3)
	}
	for _, nonceSize := range []int{12, 16} {
		nonce := make([]byte, nonceSize)
		for i := range nonce {
			nonce[i] = byte(i + 1)
		}
		block, err := aes.NewCipher(key)
		if err != nil {
			t.Fatalf("cipher: %v", err)
		}
		gcm, err := cipher.NewGCMWithNonceSize(block, nonceSize)
		if err != nil {
			t.Fatalf("gcm: %v", err)
		}
		for _, n := range []int{0, 1, 15, 16, 17, 100, 1000, 70000} {
			plain := make([]byte, n)
			for i := range plain {
				plain[i] = byte(i*7 + 3)
			}
			blob := gcm.Seal(nil, nonce, plain, nil)
			sum := sha256.Sum256(plain)
			hash := hex.EncodeToString(sum[:])
			for _, chunk := range []int{1, 3, 7, 16, 17, 1024, 1 << 20} {
				var out bytes.Buffer
				d, err := NewMediaStreamDecryptor(&out, hex.EncodeToString(key), hex.EncodeToString(nonce), hash)
				if err != nil {
					t.Fatalf("nonce %d len %d chunk %d: new: %v", nonceSize, n, chunk, err)
				}
				for off := 0; off < len(blob); off += chunk {
					end := min(off+chunk, len(blob))
					if _, err := d.Write(blob[off:end]); err != nil {
						t.Fatalf("nonce %d len %d chunk %d: write at %d: %v", nonceSize, n, chunk, off, err)
					}
				}
				if err := d.Finish(); err != nil {
					t.Fatalf("nonce %d len %d chunk %d: finish: %v", nonceSize, n, chunk, err)
				}
				if !bytes.Equal(out.Bytes(), plain) {
					t.Fatalf("nonce %d len %d chunk %d: plaintext mismatch", nonceSize, n, chunk)
				}
			}
			// The pull form must agree, and a ciphertext hash verifies too.
			var out bytes.Buffer
			cipherSum := sha256.Sum256(blob)
			if err := DecryptMediaStream(bytes.NewReader(blob), &out, hex.EncodeToString(key), hex.EncodeToString(nonce), hex.EncodeToString(cipherSum[:])); err != nil {
				t.Fatalf("nonce %d len %d: stream: %v", nonceSize, n, err)
			}
			if !bytes.Equal(out.Bytes(), plain) {
				t.Fatalf("nonce %d len %d: stream plaintext mismatch", nonceSize, n)
			}
		}
	}
}

// TestDecryptMediaStreamVectorVectors runs the pinned Vector ciphertexts
// through the streaming decryptor in 1-byte writes.
func TestDecryptMediaStreamVectorVectors(t *testing.T) {
	const (
		keyHex   = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
		nonceHex = "a0a1a2a3a4a5a6a7a8a9aaabacadaeaf"
	)
	cases := []struct {
		n  int
		ct string
	}{
		{0, "022f841c702b66b0bec8111f67de221d"},
		{1, "292017643f9281af327f9487e3df3e3d7c"},
		{16, "29a932a407ebe042f8dc56e1ba4ae8fc890ce0e3fa7321a07ba4f5bedc8e26e7"},
	}
	for _, tc := range cases {
		plain := make([]byte, tc.n)
		for i := range plain {
			plain[i] = byte(i*7 + 3)
		}
		sum := sha256.Sum256(plain)
		blob, err := hex.DecodeString(tc.ct)
		if err != nil {
			t.Fatalf("len %d: bad fixture: %v", tc.n, err)
		}
		var out bytes.Buffer
		d, err := NewMediaStreamDecryptor(&out, keyHex, nonceHex, hex.EncodeToString(sum[:]))
		if err != nil {
			t.Fatalf("len %d: new: %v", tc.n, err)
		}
		for _, b := range blob {
			if _, err := d.Write([]byte{b}); err != nil {
				t.Fatalf("len %d: write: %v", tc.n, err)
			}
		}
		if err := d.Finish(); err != nil {
			t.Fatalf("len %d: finish: %v", tc.n, err)
		}
		if !bytes.Equal(out.Bytes(), plain) {
			t.Fatalf("len %d: plaintext mismatch", tc.n)
		}
	}
}

// TestDecryptMediaStreamRejectsBadBlobs covers the fail-closed cases: a
// tampered tag or ciphertext, a wrong pointer hash, a truncated stream, and
// writes after Finish.
func TestDecryptMediaStreamRejectsBadBlobs(t *testing.T) {
	plain := []byte("streaming media plaintext, long enough to matter")
	blob, key, nonce, hash, err := EncryptMedia(plain)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	run := func(mut func([]byte), wantHash string) error {
		fresh := append([]byte(nil), blob...)
		if mut != nil {
			mut(fresh)
		}
		h := hash
		if wantHash != "" {
			h = wantHash
		}
		var out bytes.Buffer
		d, err := NewMediaStreamDecryptor(&out, key, nonce, h)
		if err != nil {
			return err
		}
		_, _ = d.Write(fresh)
		return d.Finish()
	}
	if err := run(nil, ""); err != nil {
		t.Fatalf("clean blob rejected: %v", err)
	}
	if err := run(func(b []byte) { b[len(b)-1] ^= 1 }, ""); err == nil {
		t.Fatal("tampered tag accepted")
	}
	if err := run(func(b []byte) { b[0] ^= 1 }, ""); err == nil {
		t.Fatal("tampered ciphertext accepted")
	}
	if err := run(nil, "00"); err == nil {
		t.Fatal("wrong hash accepted")
	}
	// An empty expected hash still verifies the tag (DecryptMedia parity).
	if err := run(nil, "x"); err == nil {
		t.Fatal("garbage hash accepted")
	}

	// Truncated below the tag size, and empty input, both fail.
	for _, in := range [][]byte{nil, blob[:8], blob[:15]} {
		var out bytes.Buffer
		if err := DecryptMediaStream(bytes.NewReader(in), &out, key, nonce, hash); err == nil {
			t.Fatalf("truncated input %d bytes accepted", len(in))
		}
	}

	// Write after Finish is an error, not a silent second decrypt.
	var out bytes.Buffer
	d, err := NewMediaStreamDecryptor(&out, key, nonce, hash)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if _, err := d.Write(blob); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := d.Finish(); err != nil {
		t.Fatalf("finish: %v", err)
	}
	if _, err := d.Write(blob); err == nil {
		t.Fatal("write after finish accepted")
	}
}
