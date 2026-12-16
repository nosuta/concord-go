package ckdf

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip44"
	"golang.org/x/crypto/hkdf"
)

var (
	ErrInvalidID     = errors.New("ckdf: id must be exactly 32 bytes")
	ErrInvalidSeed   = errors.New("ckdf: seed must be exactly 32 bytes")
	ErrInvalidSecret = errors.New("ckdf: secret must not be empty")
	ErrInvalidScalar = errors.New("ckdf: secret is not a valid secp256k1 scalar")
	ErrInvalidLabel  = errors.New("ckdf: label must not be empty or contain NUL")
	ErrExhausted     = errors.New("ckdf: scalar normalization exhausted 256 retries")
)

func hkdfInfo(label string, id []byte, epoch *uint64, counter *byte) []byte {
	info := make([]byte, 0, len(label)+1+len(id)+8+1)
	info = append(info, label...)
	info = append(info, 0x00)
	info = append(info, id...)
	if epoch != nil {
		var eb [8]byte
		binary.BigEndian.PutUint64(eb[:], *epoch)
		info = append(info, eb[:]...)
	}
	if counter != nil {
		info = append(info, *counter)
	}
	return info
}

func hkdf32(secret, info []byte) []byte {
	h := hkdf.New(sha256.New, secret, nil, info)
	out := make([]byte, 32)
	if _, err := io.ReadFull(h, out); err != nil {
		panic(fmt.Sprintf("ckdf: hkdf read failed: %v", err))
	}
	return out
}

// Derive32 exposes the frozen hkdf(secret, label, id, epoch) layout
// (CORD-02 A.1) for callers whose labels live outside this package.
func Derive32(secret, id []byte, label string, epoch *uint64) ([]byte, error) {
	if len(secret) == 0 {
		return nil, ErrInvalidSecret
	}
	if err := validLabel(label); err != nil {
		return nil, err
	}
	if err := validID(id); err != nil {
		return nil, err
	}
	return hkdf32(secret, hkdfInfo(label, id, epoch, nil)), nil
}

func ScalarNormalize(firstSeed []byte, secret []byte, label string, id []byte, epoch *uint64) (nostr.SecretKey, error) {
	if len(firstSeed) != 32 {
		return nostr.SecretKey{}, ErrInvalidSeed
	}
	if len(secret) == 0 {
		return nostr.SecretKey{}, ErrInvalidSecret
	}
	if err := validLabel(label); err != nil {
		return nostr.SecretKey{}, err
	}
	if err := validID(id); err != nil {
		return nostr.SecretKey{}, err
	}
	return scalarNormalize(firstSeed, secret, label, id, epoch, hkdf32)
}

func scalarNormalize(firstSeed, secret []byte, label string, id []byte, epoch *uint64, derive func([]byte, []byte) []byte) (nostr.SecretKey, error) {
	if sk, ok := tryScalar(firstSeed); ok {
		return sk, nil
	}
	for counter := 0; counter < 256; counter++ {
		cb := byte(counter)
		info := hkdfInfo(label, id, epoch, &cb)
		out := derive(secret, info)
		if sk, ok := tryScalar(out); ok {
			return sk, nil
		}
	}
	return nostr.SecretKey{}, ErrExhausted
}

func validLabel(label string) error {
	if label == "" {
		return ErrInvalidLabel
	}
	if strings.IndexByte(label, 0x00) >= 0 {
		return ErrInvalidLabel
	}
	return nil
}

func validID(id []byte) error {
	if len(id) != 32 {
		return ErrInvalidID
	}
	return nil
}

func tryScalar(b []byte) (nostr.SecretKey, bool) {
	var sk nostr.SecretKey
	if len(b) != len(sk) {
		return sk, false
	}
	copy(sk[:], b)
	if isZero(sk[:]) {
		return sk, false
	}
	if !lessThanOrder(sk[:]) {
		return sk, false
	}
	return sk, true
}

var secpOrder = [32]byte{
	0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF,
	0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFE,
	0xBA, 0xAE, 0xDC, 0xE6, 0xAF, 0x48, 0xA0, 0x3B,
	0xBF, 0xD2, 0x5E, 0x8C, 0xD0, 0x36, 0x41, 0x41,
}

func isZero(b []byte) bool {
	var acc byte
	for _, v := range b {
		acc |= v
	}
	return acc == 0
}

func lessThanOrder(b []byte) bool {
	for i := 0; i < 32; i++ {
		if b[i] != secpOrder[i] {
			return b[i] < secpOrder[i]
		}
	}
	return false
}

type GroupKey struct {
	SecretKey nostr.SecretKey
	PublicKey nostr.PubKey
	ConvKey   [32]byte
}

// GroupKeyFromSecret turns a raw group secret (already a scalar, not a seed to
// derive from) into its key material. CORD-03 §2 published Channel history
// carries such secrets directly.
func GroupKeyFromSecret(secret []byte) (GroupKey, error) {
	sk, ok := tryScalar(secret)
	if !ok {
		return GroupKey{}, ErrInvalidScalar
	}
	pk := sk.Public()
	conv, err := nip44.GenerateConversationKey(pk, sk)
	if err != nil {
		return GroupKey{}, err
	}
	return GroupKey{SecretKey: sk, PublicKey: pk, ConvKey: conv}, nil
}

func NewGroupKey(label string, secret []byte, id []byte, epoch *uint64) (GroupKey, error) {
	if err := validLabel(label); err != nil {
		return GroupKey{}, err
	}
	if len(secret) == 0 {
		return GroupKey{}, ErrInvalidSecret
	}
	if err := validID(id); err != nil {
		return GroupKey{}, err
	}
	s := hkdf32(secret, hkdfInfo(label, id, epoch, nil))
	sk, err := ScalarNormalize(s, secret, label, id, epoch)
	if err != nil {
		return GroupKey{}, err
	}
	pk := sk.Public()
	conv, err := nip44.GenerateConversationKey(pk, sk)
	if err != nil {
		return GroupKey{}, err
	}
	return GroupKey{SecretKey: sk, PublicKey: pk, ConvKey: conv}, nil
}
