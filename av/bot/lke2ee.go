package bot

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"io"

	"golang.org/x/crypto/hkdf"
)

// This file reimplements LiveKit's client-side GCM frame cryptor so the bot
// can ride LiveKit's E2EE layer (the raw CORD-07 frame format is the other
// mode). The derivation and wire layout mirror livekit-client: a per-sender
// key is imported as HKDF material, derived to an AES-128-GCM key with salt
// "LKFrameEncryptionKey", and each frame is
// header(1) || ciphertext+tag || iv(12) || ivLen(1) || kid(1).
//
// The key length is 128, not the 256 Armada's client-sdk-js picks: the
// dominant native stack derives it at a hardcoded 128 bits, so 128 is what our
// clients (web/native/bot) standardize on.

const (
	livekitFrameSalt        = "LKFrameEncryptionKey"
	livekitFrameIVLen       = 12
	livekitFrameHeaderBytes = 1
)

var (
	// ErrLiveKitFrame reports a malformed or unauthentic LiveKit frame.
	ErrLiveKitFrame = errors.New("bot: invalid livekit e2ee frame")
)

// LiveKitFrameKey derives the AES-128-GCM frame key from a CORD-07 per-sender
// key: HKDF-SHA256(ikm, salt="LKFrameEncryptionKey", info=128 zero bytes,
// L=16). It matches livekit-client's deriveKeys with keySize 128, the value
// native libwebrtc derives and every frontend of ours targets.
func LiveKitFrameKey(senderKey [32]byte) [16]byte {
	info := make([]byte, 128)
	reader := hkdf.New(sha256.New, senderKey[:], []byte(livekitFrameSalt), info)
	var out [16]byte
	if _, err := io.ReadFull(reader, out[:]); err != nil {
		panic("bot: hkdf read failed: " + err.Error())
	}
	return out
}

// EncryptLiveKitFrame seals one media sample the way livekit-client's GCM
// frame cryptor does, leaving the first byte in the clear as authenticated
// header.
func EncryptLiveKitFrame(key [16]byte, kid uint8, sample []byte) ([]byte, error) {
	if len(sample) < livekitFrameHeaderBytes {
		return nil, ErrLiveKitFrame
	}
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCMWithNonceSize(block, livekitFrameIVLen)
	if err != nil {
		return nil, err
	}
	header := sample[:livekitFrameHeaderBytes]
	iv := make([]byte, livekitFrameIVLen)
	if _, err := rand.Read(iv); err != nil {
		return nil, err
	}
	ciphertext := gcm.Seal(nil, iv, sample[livekitFrameHeaderBytes:], header)

	out := make([]byte, 0, len(header)+len(ciphertext)+len(iv)+2)
	out = append(out, header...)
	out = append(out, ciphertext...)
	out = append(out, iv...)
	out = append(out, byte(livekitFrameIVLen), kid)
	return out, nil
}

// DecryptLiveKitFrame reverses EncryptLiveKitFrame.
func DecryptLiveKitFrame(key [16]byte, sample []byte) ([]byte, error) {
	if len(sample) < livekitFrameHeaderBytes+2+livekitFrameIVLen {
		return nil, ErrLiveKitFrame
	}
	header := sample[:livekitFrameHeaderBytes]
	trailer := sample[len(sample)-2:]
	ivLength := int(trailer[0])
	if ivLength <= 0 || ivLength > len(sample)-livekitFrameHeaderBytes-2 {
		return nil, ErrLiveKitFrame
	}
	ivStart := len(sample) - 2 - ivLength
	iv := sample[ivStart : ivStart+ivLength]
	ciphertext := sample[livekitFrameHeaderBytes:ivStart]

	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, ErrLiveKitFrame
	}
	gcm, err := cipher.NewGCMWithNonceSize(block, ivLength)
	if err != nil {
		return nil, ErrLiveKitFrame
	}
	plaintext, err := gcm.Open(nil, iv, ciphertext, header)
	if err != nil {
		return nil, ErrLiveKitFrame
	}
	out := make([]byte, 0, len(header)+len(plaintext))
	out = append(out, header...)
	out = append(out, plaintext...)
	return out, nil
}

// liveKitSealer adapts the LiveKit frame cryptor to the SyntheticProvider's
// Seal interface.
type liveKitSealer struct {
	key [16]byte
	kid uint8
}

// NewLiveKitSealer builds a sealer from a CORD-07 per-sender key.
func NewLiveKitSealer(senderKey [32]byte) *liveKitSealer {
	return &liveKitSealer{key: LiveKitFrameKey(senderKey)}
}

func (s *liveKitSealer) Seal(plaintext []byte) ([]byte, error) {
	return EncryptLiveKitFrame(s.key, s.kid, plaintext)
}
