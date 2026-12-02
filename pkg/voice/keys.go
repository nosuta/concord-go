// Package voice implements the CORD-07 (Audio/Video) key derivation, signed
// presence, and rendezvous logic. It is deliberately I/O-free: it derives
// keys, builds and parses presence rumors, and decides which broker to
// converge on. Connecting to an SFU, minting tokens over HTTP, and encrypting
// media frames belong to the frontend (CLI, headless bot, GUI).
package voice

import (
	"crypto/sha256"
	"errors"

	"github.com/nosuta/concord-go/pkg/ckdf"
	"github.com/nosuta/concord-go/pkg/community"
)

// Labels from CORD-02 Appendix A.6 (frozen).
const (
	// LabelSigner yields a Channel's SFU room keypair: pk is the room name,
	// sk signs token grants (CORD-07 §1).
	LabelSigner = "concord/voice-signer"
	// LabelMedia yields the raw 32-byte media encryption root (CORD-07 §1).
	LabelMedia = "concord/voice-media"
	// LabelSender yields a publisher's per-sender frame key (CORD-07 §3).
	LabelSender = "concord/voice-sender"
)

// ErrIdentity reports an empty SFU identity, which would collapse every
// publisher onto one frame key and one IV space.
var ErrIdentity = errors.New("voice: identity must not be empty")

// Keys is a Channel's CORD-07 call material. Signer is voice_key; MediaKey
// is the raw voice_media_key. Neither is ever a stream address.
//
// Both ride the Channel's epoch, so they rotate exactly when its Chat Plane
// key does. Until a Rekey or Refounding (CORD-06) lands, a just-removed
// member can still derive the old room name and media key and join — the same
// window chat itself accepts; the rotation that severs them from chat severs
// them from calls.
type Keys struct {
	Signer   ckdf.GroupKey
	MediaKey [32]byte
}

// DeriveKeys derives both voice keys from the Channel's secret, id, and
// epoch (CORD-07 §1). The caller selects (secret, epoch) exactly as for the
// Chat Plane; KeysFor does that from an Access and Channel.
func DeriveKeys(secret [32]byte, channelID [32]byte, epoch uint64) (Keys, error) {
	signer, err := ckdf.NewGroupKey(LabelSigner, secret[:], channelID[:], &epoch)
	if err != nil {
		return Keys{}, err
	}
	media, err := ckdf.Derive32(secret[:], channelID[:], LabelMedia, &epoch)
	if err != nil {
		return Keys{}, err
	}
	var mediaKey [32]byte
	copy(mediaKey[:], media)
	return Keys{Signer: signer, MediaKey: mediaKey}, nil
}

// KeysFor derives a Channel's voice keys, choosing (secret, epoch) by
// visibility like ChatKeys: (channel_key, channel_epoch) for a Private
// Channel, (community_root, root_epoch) for a Public one.
func KeysFor(a community.Access, ch community.Channel) (Keys, error) {
	secret, epoch, err := community.ChannelSecret(a, ch)
	if err != nil {
		return Keys{}, err
	}
	return DeriveKeys(secret, ch.ID, epoch)
}

// Room returns the SFU room name for a Channel: the x-only hex of
// voice_key.pk, stable for the whole epoch (CORD-07 §1).
func Room(a community.Access, ch community.Channel) (string, error) {
	keys, err := KeysFor(a, ch)
	if err != nil {
		return "", err
	}
	return keys.Signer.PublicKey.Hex(), nil
}

// SenderKey derives a publisher's per-sender frame key material from the
// media root and the broker-assigned SFU identity (CORD-07 §3):
// hkdf(voice_media_key, "concord/voice-sender", sha256(utf8(identity))). The
// epoch field is omitted because voice_media_key already carries it.
func SenderKey(mediaKey [32]byte, identity string) ([32]byte, error) {
	var out [32]byte
	if identity == "" {
		return out, ErrIdentity
	}
	id := sha256.Sum256([]byte(identity))
	raw, err := ckdf.Derive32(mediaKey[:], id[:], LabelSender, nil)
	if err != nil {
		return out, err
	}
	copy(out[:], raw)
	return out, nil
}

// SenderKeyFor derives a sender key straight from a Channel's keys.
func SenderKeyFor(keys Keys, identity string) ([32]byte, error) {
	return SenderKey(keys.MediaKey, identity)
}
