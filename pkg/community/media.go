package community

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
)

// ErrMediaDecrypt reports a CORD-02 §6 blob that could not be decrypted or
// verified against its hash.
var ErrMediaDecrypt = errors.New("community: media decrypt failed")

// mediaNonceLen is the attachment cipher's nonce length. Vector (which speaks
// the 0xChat convention) builds its GCM with a fixed 16-byte nonce
// (AesGcm<Aes256, U16>) and rejects anything else with "Invalid nonce length",
// while Go's cipher.NewGCM defaults to the 12-byte standard nonce. Encrypting
// with 12 bytes therefore produces blobs Armada and this app can open but
// Vector cannot, so uploads must always use 16.
const mediaNonceLen = 16

// DecryptMedia decrypts a CORD-02 §6 metadata blob. The CORD docs pin the
// pointer shape ({url, key, nonce, hash}) but not the cipher; this follows the
// convention Vector (0xChat-compatible) uses: AES-256-GCM with a 16-byte
// nonce, layout ciphertext||tag, no AAD, and hash = SHA-256 of the plaintext.
// A hash of the stored blob is also accepted, so a client that hashes the
// ciphertext still verifies. key/nonce/hash are hex or base64url.
//
// Decryption accepts any nonce length, not just mediaNonceLen: blobs uploaded
// by earlier builds of this app carry a 12-byte nonce and must keep opening.
//
// The plaintext is decrypted in place: blob is overwritten and must not be used
// afterwards. This keeps one media-sized buffer instead of two, which matters
// on the Web worker, whose wasm memory never shrinks.
func DecryptMedia(blob []byte, key, nonce, hash string) ([]byte, error) {
	rawKey, err := decodeMediaBytes(key)
	if err != nil || len(rawKey) != 32 {
		return nil, ErrMediaDecrypt
	}
	rawNonce, err := decodeMediaBytes(nonce)
	if err != nil || len(rawNonce) == 0 {
		return nil, ErrMediaDecrypt
	}
	block, err := aes.NewCipher(rawKey)
	if err != nil {
		return nil, ErrMediaDecrypt
	}
	gcm, err := cipher.NewGCMWithNonceSize(block, len(rawNonce))
	if err != nil {
		return nil, ErrMediaDecrypt
	}
	// Some uploaders hash the stored ciphertext instead of the plaintext. The
	// decrypt below reuses the blob's storage, so record that answer first.
	ciphertextMatches := hash != "" && MediaHashMatches(hash, blob)
	// Decrypt in place: gcm.Open may reuse the ciphertext's storage when dst is
	// ciphertext[:0]. A second full-size buffer would double the Web worker's
	// media peak, and its wasm heap never shrinks. The caller must not read
	// blob after this returns.
	plain, err := gcm.Open(blob[:0], rawNonce, blob, nil)
	if err != nil {
		return nil, ErrMediaDecrypt
	}
	if !MediaHashMatches(hash, plain) && !ciphertextMatches {
		return nil, ErrMediaDecrypt
	}
	return plain, nil
}

// EncryptMedia encrypts plain with a fresh AES-256-GCM key and 16-byte nonce,
// returning the ciphertext plus the hex key, nonce, and the SHA-256 of the
// plaintext (the `ox`/hash convention DecryptMedia verifies). The ciphertext is
// what a Blossom server stores and addresses by its own SHA-256.
func EncryptMedia(plain []byte) (blob []byte, key, nonce, hash string, err error) {
	rawKey := make([]byte, 32)
	if _, err := rand.Read(rawKey); err != nil {
		return nil, "", "", "", err
	}
	block, err := aes.NewCipher(rawKey)
	if err != nil {
		return nil, "", "", "", err
	}
	gcm, err := cipher.NewGCMWithNonceSize(block, mediaNonceLen)
	if err != nil {
		return nil, "", "", "", err
	}
	rawNonce := make([]byte, mediaNonceLen)
	if _, err := rand.Read(rawNonce); err != nil {
		return nil, "", "", "", err
	}
	blob = gcm.Seal(nil, rawNonce, plain, nil)
	sum := sha256.Sum256(plain)
	return blob, hex.EncodeToString(rawKey), hex.EncodeToString(rawNonce), hex.EncodeToString(sum[:]), nil
}

// MediaHashMatches checks a hex or base64url SHA-256 hash against blob. An
// empty expected hash is accepted (nothing to verify).
func MediaHashMatches(expected string, blob []byte) bool {
	return MediaDigestMatches(expected, sha256.Sum256(blob))
}

// MediaDigestMatches checks an expected hash against a SHA-256 already computed
// by a streaming caller, so a download does not have to be buffered just to
// verify it.
func MediaDigestMatches(expected string, sum [32]byte) bool {
	if expected == "" {
		return true
	}
	if strings.EqualFold(hex.EncodeToString(sum[:]), expected) {
		return true
	}
	unpadded := base64.RawURLEncoding.EncodeToString(sum[:])
	padded := base64.URLEncoding.EncodeToString(sum[:])
	return unpadded == expected || padded == expected
}

// decodeMediaBytes decodes hex or unpadded base64url into bytes.
func decodeMediaBytes(value string) ([]byte, error) {
	if value == "" {
		return nil, errors.New("community: empty media field")
	}
	if b, err := hex.DecodeString(value); err == nil {
		return b, nil
	}
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(value, "="))
}
