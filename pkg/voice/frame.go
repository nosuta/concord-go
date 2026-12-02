package voice

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"

	"golang.org/x/crypto/hkdf"
)

// This file is the reference per-sender frame layer for CORD-07 §3. The GUI
// (Flutter/Web) does not use it — media there rides the platform's SFrame layer
// keyed from the same SenderKey — but the headless bot and tests use it as the
// concrete AES-128-GCM binding.
//
// The media-layer KDF is deliberately the one the native WebRTC frame cryptor
// uses (HKDF-SHA256, salt "LKFrameEncryptionKey", 128 zero info bytes, 16-byte
// output): every one of our clients keys a sender identically at 128 bits, so
// only the frame layout differs.

// Frame layering constants. The IV is 12 bytes: an 8-byte random per-sealer
// prefix followed by a 4-byte big-endian counter, so IVs never repeat within
// a sealer and cannot collide across sealers but with negligible probability.
const (
	frameIVPrefixLen = 8
	frameIVLen       = frameIVPrefixLen + 4
	// frameKeySalt and frameKeyInfo match the fixed LiveKit/native media KDF.
	frameKeySalt    = "LKFrameEncryptionKey"
	frameKeyInfoLen = 128
	// FrameKeyLen is the AES-128-GCM frame key length (CORD-07 §3 pinned to
	// 128 for native interoperability).
	FrameKeyLen = 16
	// FrameOverhead is the fixed per-frame expansion: IV plus the GCM tag.
	FrameOverhead = frameIVLen + 16
)

var (
	// ErrFrame reports a malformed or unauthentic frame.
	ErrFrame = errors.New("voice: invalid media frame")
	// ErrFrameCounterExhausted reports the sealer's 2^32-frame budget spent.
	ErrFrameCounterExhausted = errors.New("voice: media frame counter exhausted")
)

// FrameKey derives the AES-128-GCM media frame key from a CORD-07 32-byte
// per-sender key material with the fixed media-layer KDF: HKDF-SHA256(ikm,
// salt="LKFrameEncryptionKey", info=128 zero bytes, L=16).
func FrameKey(senderKey [32]byte) [FrameKeyLen]byte {
	info := make([]byte, frameKeyInfoLen)
	reader := hkdf.New(sha256.New, senderKey[:], []byte(frameKeySalt), info)
	var out [FrameKeyLen]byte
	if _, err := io.ReadFull(reader, out[:]); err != nil {
		panic("voice: hkdf read failed: " + err.Error())
	}
	return out
}

// FrameSealer encrypts a publisher's frames under its per-sender frame key. A
// sealer owns a single IV stream and MUST NOT be copied or reused across
// calls: a new identity (hence a new sender key) gets a new sealer, and an
// IV must never repeat under one key.
type FrameSealer struct {
	aead    cipher.AEAD
	prefix  [frameIVPrefixLen]byte
	counter uint32
}

// NewFrameSealer builds a sealer for a 16-byte frame key (FrameKey).
func NewFrameSealer(frameKey [FrameKeyLen]byte) (*FrameSealer, error) {
	block, err := aes.NewCipher(frameKey[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	s := &FrameSealer{aead: aead}
	if _, err := rand.Read(s.prefix[:]); err != nil {
		return nil, err
	}
	return s, nil
}

// SenderSealer derives the sender key for an identity and seals under it.
func SenderSealer(mediaKey [32]byte, identity string) (*FrameSealer, error) {
	key, err := SenderKey(mediaKey, identity)
	if err != nil {
		return nil, err
	}
	return NewFrameSealer(FrameKey(key))
}

// Overhead reports the per-frame expansion.
func (s *FrameSealer) Overhead() int { return FrameOverhead }

// Seal encrypts one frame as iv || ciphertext || tag. Each call consumes a
// fresh counter value.
func (s *FrameSealer) Seal(plaintext []byte) ([]byte, error) {
	if s.counter == ^uint32(0) {
		return nil, ErrFrameCounterExhausted
	}
	var iv [frameIVLen]byte
	copy(iv[:frameIVPrefixLen], s.prefix[:])
	binary.BigEndian.PutUint32(iv[frameIVPrefixLen:], s.counter)
	s.counter++
	out := make([]byte, frameIVLen, frameIVLen+len(plaintext)+s.aead.Overhead())
	copy(out, iv[:])
	return s.aead.Seal(out, iv[:], plaintext, nil), nil
}

// OpenFrame decrypts a frame produced by Seal. The receiver derives the
// frame key from the SFU identity the track carries, then decrypts with the
// IV embedded in the frame.
func OpenFrame(frameKey [FrameKeyLen]byte, frame []byte) ([]byte, error) {
	if len(frame) < FrameOverhead {
		return nil, ErrFrame
	}
	block, err := aes.NewCipher(frameKey[:])
	if err != nil {
		return nil, ErrFrame
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, ErrFrame
	}
	plaintext, err := aead.Open(nil, frame[:frameIVLen], frame[frameIVLen:], nil)
	if err != nil {
		return nil, ErrFrame
	}
	return plaintext, nil
}
