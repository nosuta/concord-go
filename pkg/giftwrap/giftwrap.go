// Package giftwrap implements CORD-01 stream wraps on top of NIP-59.
//
// NIP-59 uses ephemeral authors and fixed p tags; streams reverse this:
// fixed author (the stream group key), ephemeral p tag. The wrap is
// NIP-44-encrypted under the stream conversation key, never the p-tagged
// key. Seals are kind 20013 (encrypted) or 20014 (plaintext).
package giftwrap

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip44"
)

const (
	// KindStreamWrap is the durable stream wrap kind (shared with NIP-59).
	KindStreamWrap = nostr.KindGiftWrap // 1059
	// KindEphemeralWrap is the ephemeral stream wrap (relays MUST NOT store).
	KindEphemeralWrap nostr.Kind = 21059
	// KindSealEncrypted is the encrypted seal (Chat, Guestbook, rekey planes).
	KindSealEncrypted nostr.Kind = 20013
	// KindSealPlaintext is the plaintext seal (Control Plane ONLY).
	KindSealPlaintext nostr.Kind = 20014
)

var (
	ErrWrongSealKind = errors.New("giftwrap: seal kind must be 20013 or 20014")
	ErrNotStreamWrap = errors.New("giftwrap: event is not a stream wrap (fixed author, ephemeral p)")
)

// EphemeralPubKey mints the random ephemeral p-tag keypair. A client MAY
// retain it to best-effort NIP-09-scrub the wrap later.
func EphemeralPubKey() (sk nostr.SecretKey, pk nostr.PubKey, err error) {
	for {
		if _, err = rand.Read(sk[:]); err != nil {
			return
		}
		if validSecret(sk) {
			pk = sk.Public()
			return
		}
	}
}

// WrapSeal wraps a signed seal into the outer durable stream event:
// content = NIP-44 under the stream conversation key, signed by the group
// key, one random ephemeral p tag. extraTags ride the outer wrap (the chat
// plane mirrors NIP-40 expiration there; every other plane passes none).
func WrapSeal(seal nostr.Event, group ckGroup, extraTags nostr.Tags) (nostr.Event, error) {
	return WrapSealKind(KindStreamWrap, seal, group, extraTags)
}

// WrapEphemeral wraps a seal as an ephemeral stream event (kind 21059)
// carrying a NIP-40 expiration, so relays MUST NOT store it and receivers
// drop it once the deadline passes (CORD-08). expiresAt is unix seconds and
// must be positive.
func WrapEphemeral(seal nostr.Event, group ckGroup, expiresAt nostr.Timestamp) (nostr.Event, error) {
	if expiresAt <= 0 {
		return nostr.Event{}, errors.New("giftwrap: expiration must be positive")
	}
	return WrapSealKind(KindEphemeralWrap, seal, group, nostr.Tags{
		{"expiration", wire.TagNumber(uint64(expiresAt))},
	})
}

// WrapSealKind wraps a signed seal under an explicit outer kind. Only the
// durable stream wrap (1059) and the ephemeral wrap (21059) are valid.
func WrapSealKind(kind nostr.Kind, seal nostr.Event, group ckGroup, extraTags nostr.Tags) (nostr.Event, error) {
	if kind != KindStreamWrap && kind != KindEphemeralWrap {
		return nostr.Event{}, ErrNotStreamWrap
	}
	if !validSecret(group.SecretKey) || group.SecretKey.Public() != group.PublicKey {
		return nostr.Event{}, errors.New("giftwrap: invalid stream signing key")
	}
	if _, err := OpenRumor(seal, group.ConvKey); err != nil {
		return nostr.Event{}, err
	}
	plain := seal.String()
	if err := wire.CheckPlaintext(len(plain)); err != nil {
		return nostr.Event{}, err
	}
	ciphertext, err := nip44.Encrypt(plain, group.ConvKey)
	if err != nil {
		return nostr.Event{}, err
	}

	ephSk, _, err := EphemeralPubKey()
	if err != nil {
		return nostr.Event{}, err
	}

	wrap := nostr.Event{
		Kind:      kind,
		PubKey:    group.PublicKey,
		Content:   ciphertext,
		CreatedAt: seal.CreatedAt,
		Tags: append(nostr.Tags{
			nostr.Tag{"p", ephSk.Public().Hex()},
		}, extraTags...),
	}
	if err := validateWrapTags(wrap.Tags); err != nil {
		return nostr.Event{}, err
	}
	if err := wrap.Sign(group.SecretKey); err != nil {
		return nostr.Event{}, err
	}
	if err := wire.CheckEventSize([]byte(wrap.String())); err != nil {
		return nostr.Event{}, err
	}
	return wrap, nil
}

// ckGroup is the subset of ckdf.GroupKey this package needs, so the package
// does not import ckdf (the caller converts).
type ckGroup struct {
	PublicKey nostr.PubKey
	SecretKey nostr.SecretKey
	ConvKey   [32]byte
}

// GroupAdapter converts a ckdf.GroupKey-shaped value into the wrapper input.
func GroupAdapter(publicKey nostr.PubKey, secretKey nostr.SecretKey, convKey [32]byte) ckGroup {
	return ckGroup{PublicKey: publicKey, SecretKey: secretKey, ConvKey: convKey}
}

// openMode selects how much of a wrap is re-verified while opening it.
type openMode struct {
	// verify checks the wrap and seal signatures and the rumor id. Only a wrap
	// read back from the local store (where it was verified when written) may
	// skip those checks.
	verify bool
}

var (
	verifiedOpen = openMode{verify: true}
	storedOpen   = openMode{}
)

// OpenWrap opens and fully verifies a stream wrap against the plane's group
// key view: checks the author, verifies the wrap signature, decrypts the
// content, and verifies the seal signature.
func OpenWrap(wrap nostr.Event, view ReadView) (seal nostr.Event, err error) {
	seal, _, err = openWrap(wrap, view, verifiedOpen)
	return seal, err
}

// OpenWrapAndRumor opens a wrap once and returns both the seal and the rumor it
// carries. OpenWrap followed by OpenRumor decrypts and parses the seal twice,
// which is the hot path when a store fold opens many wraps.
func OpenWrapAndRumor(wrap nostr.Event, view ReadView) (seal, rumor nostr.Event, err error) {
	return openWrap(wrap, view, verifiedOpen)
}

// OpenStoredWrap is OpenWrapAndRumor for a wrap read back from the local store.
//
// Store writes happen only after ingest has verified the wrap and its seal, so
// the expensive Schnorr checks are skipped here: a fold of a large community
// otherwise re-serializes and re-verifies every stored event on every start.
// The structural checks (kind, tags, address, seal and rumor identity) are
// still applied, so a corrupt row cannot produce a mismatched rumor.
func OpenStoredWrap(wrap nostr.Event, view ReadView) (seal, rumor nostr.Event, err error) {
	return openWrap(wrap, view, storedOpen)
}

func openWrap(wrap nostr.Event, view ReadView, mode openMode) (seal, rumor nostr.Event, err error) {
	if wrap.Kind != KindStreamWrap && wrap.Kind != KindEphemeralWrap {
		return seal, rumor, ErrNotStreamWrap
	}
	if mode.verify {
		// A live wrap is size-checked before it is parsed; a stored wrap was
		// checked at ingest, and serializing it again here was a measurable
		// share of the fold's allocation.
		if err := wire.CheckEventSize([]byte(wrap.String())); err != nil {
			return seal, rumor, err
		}
	}
	if err := validateWrapTags(wrap.Tags); err != nil {
		return seal, rumor, err
	}
	if wrap.PubKey != view.Address {
		return seal, rumor, fmt.Errorf("giftwrap: wrap pubkey %s does not match stream address %s", wrap.PubKey, view.Address)
	}
	if mode.verify && !wrap.VerifyIDAndSignature() {
		return seal, rumor, errors.New("giftwrap: wrap signature invalid")
	}
	plain, err := nip44.Decrypt(wrap.Content, view.ConvKey)
	if err != nil {
		return seal, rumor, fmt.Errorf("giftwrap: cannot open wrap: %w", err)
	}
	if err := wire.CheckPlaintext(len(plain)); err != nil {
		return seal, rumor, err
	}
	if err := unmarshalEvent([]byte(plain), &seal); err != nil {
		return seal, rumor, fmt.Errorf("giftwrap: seal is invalid json: %w", err)
	}
	if seal.Kind != KindSealEncrypted && seal.Kind != KindSealPlaintext {
		return seal, rumor, ErrWrongSealKind
	}
	// The wrap timestamp is deliberately free to differ from the seal's:
	// CORD-06 compaction re-wraps a signed seal into a new epoch, so the new
	// wrap carries the compaction time while the seal (and its rumor) keep
	// their original, signature-bound created_at (CORD-01).
	rumor, err = openSeal(seal, view.ConvKey, mode)
	if err != nil {
		return nostr.Event{}, nostr.Event{}, err
	}
	return seal, rumor, nil
}

// SealContent returns the seal's content for a rumor: NIP-44 ciphertext
// under the stream conversation key (encrypted form) or the rumor's
// serialized JSON string verbatim (plaintext form).
func SealContent(sealKind nostr.Kind, rumor nostr.Event, convKey [32]byte) (string, error) {
	rumor.Sig = [64]byte{}
	rumor.ID = rumor.GetID()
	plain := rumor.String()
	if err := wire.CheckPlaintext(len(plain)); err != nil {
		return "", err
	}
	switch sealKind {
	case KindSealEncrypted:
		return nip44.Encrypt(plain, convKey)
	case KindSealPlaintext:
		return plain, nil
	default:
		return "", ErrWrongSealKind
	}
}

func validateWrapTags(tags nostr.Tags) error {
	seenRecipient, seenExpiration := false, false
	for _, tag := range tags {
		if len(tag) != 2 {
			return ErrNotStreamWrap
		}
		switch tag[0] {
		case "p":
			value, err := wire.NormalizeHex(tag[1])
			if seenRecipient || err != nil || value != tag[1] {
				return ErrNotStreamWrap
			}
			seenRecipient = true
		case "expiration":
			if _, err := wire.ParseTagNumber(tag[1]); seenExpiration || err != nil {
				return ErrNotStreamWrap
			}
			seenExpiration = true
		default:
			return ErrNotStreamWrap
		}
	}
	if !seenRecipient {
		return ErrNotStreamWrap
	}
	return nil
}

func validSecret(key nostr.SecretKey) bool {
	var scalar secp256k1.ModNScalar
	return !scalar.SetByteSlice(key[:]) && !scalar.IsZero()
}

func OpenRumor(seal nostr.Event, convKey [32]byte) (nostr.Event, error) {
	return openSeal(seal, convKey, verifiedOpen)
}

func openSeal(seal nostr.Event, convKey [32]byte, mode openMode) (nostr.Event, error) {
	var rumor nostr.Event
	if seal.Kind != KindSealEncrypted && seal.Kind != KindSealPlaintext {
		return rumor, ErrWrongSealKind
	}
	if len(seal.Tags) != 0 || (mode.verify && !seal.VerifyIDAndSignature()) {
		return rumor, errors.New("giftwrap: invalid seal")
	}
	plain := seal.Content
	if seal.Kind == KindSealEncrypted {
		var err error
		plain, err = nip44.Decrypt(plain, convKey)
		if err != nil {
			return rumor, fmt.Errorf("giftwrap: decrypt rumor: %w", err)
		}
	}
	if err := wire.CheckPlaintext(len(plain)); err != nil {
		return rumor, err
	}
	if err := unmarshalEvent([]byte(plain), &rumor); err != nil {
		return rumor, fmt.Errorf("giftwrap: decode rumor: %w", err)
	}
	if rumor.PubKey != seal.PubKey || rumor.CreatedAt != seal.CreatedAt || rumor.Sig != ([64]byte{}) {
		return nostr.Event{}, errors.New("giftwrap: invalid rumor identity or timestamp")
	}
	if mode.verify && !rumor.CheckID() {
		return nostr.Event{}, errors.New("giftwrap: invalid rumor id")
	}
	if _, err := wire.ParseMS(rumor); err != nil {
		return nostr.Event{}, err
	}
	return rumor, nil
}

// BuildSeal signs the seal event (seal is (kind, content, created_at =
// rumor.created_at) signed by the author's real key).
func BuildSeal(sealKind nostr.Kind, rumor nostr.Event, authorKey nostr.SecretKey, convKey [32]byte) (nostr.Event, error) {
	if !validSecret(authorKey) || rumor.PubKey != authorKey.Public() {
		return nostr.Event{}, errors.New("giftwrap: rumor author does not match signing key")
	}
	seal, err := unsignedSeal(sealKind, rumor, convKey)
	if err != nil {
		return nostr.Event{}, err
	}
	if err := seal.Sign(authorKey); err != nil {
		return nostr.Event{}, err
	}
	return seal, nil
}

// BuildSealSigner is BuildSeal for a caller that holds no raw secret key
// (for example a NIP-07 browser extension). The signer's public key must match
// the rumor author; the signature is requested through signer.SignEvent.
func BuildSealSigner(ctx context.Context, sealKind nostr.Kind, rumor nostr.Event, signer nostr.Signer, convKey [32]byte) (nostr.Event, error) {
	pub, err := signer.GetPublicKey(ctx)
	if err != nil {
		return nostr.Event{}, err
	}
	if rumor.PubKey != pub {
		return nostr.Event{}, errors.New("giftwrap: rumor author does not match signing key")
	}
	seal, err := unsignedSeal(sealKind, rumor, convKey)
	if err != nil {
		return nostr.Event{}, err
	}
	if err := signer.SignEvent(ctx, &seal); err != nil {
		return nostr.Event{}, err
	}
	return seal, nil
}

// unsignedSeal builds the seal event without signing it, so both the raw-key
// and external-signer paths share the same content layout.
func unsignedSeal(sealKind nostr.Kind, rumor nostr.Event, convKey [32]byte) (nostr.Event, error) {
	content, err := SealContent(sealKind, rumor, convKey)
	if err != nil {
		return nostr.Event{}, err
	}
	return nostr.Event{
		Kind:      sealKind,
		PubKey:    rumor.PubKey,
		Content:   content,
		CreatedAt: rumor.CreatedAt,
		Tags:      make(nostr.Tags, 0),
	}, nil
}

// RewrapPlaintext re-wraps an already-verified PLAINTEXT seal into another
// stream (a compaction carrying a signed edition into a new epoch). The
// seal event is carried whole; its content string holds the rumor bytes
// verbatim, so the rumor id and the author's signature survive.
func RewrapPlaintext(seal nostr.Event, toGroup ckGroup) (nostr.Event, error) {
	if seal.Kind != KindSealPlaintext {
		return nostr.Event{}, ErrWrongSealKind
	}
	return WrapSeal(seal, toGroup, nil)
}
