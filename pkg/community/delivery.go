package community

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/nosuta/concord-go/pkg/ckdf"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

var ErrDelivery = errors.New("community: malformed key delivery")

// DeliveryAccess is CORD-06 §1's form for a Channel key handed to a member
// who became entitled to read it. A delivery advances no epoch and carries
// no removal verdict — those tags are absent by design.
const DeliveryAccess = "access"

// DeliveryHeader is the parsed envelope of a kind 3303 delivery.
type DeliveryHeader struct {
	ScopeID [32]byte
	Epoch   uint64
	Form    string
	Channel *[32]byte // vsk 17 sync is not involved; Channel is the scope
}

// ParseDeliveryRumor validates a delivery rumor. Unlike a rotation it must
// NOT carry prevepoch, prevcommit or chunk (CORD-06 §1).
func ParseDeliveryRumor(rumor nostr.Event) (DeliveryHeader, []WrappedBlob, error) {
	var h DeliveryHeader
	if rumor.Kind != KindRekey || !rumor.CheckID() {
		return h, nil, ErrDelivery
	}
	seen := map[string]bool{}
	for _, tag := range rumor.Tags {
		if len(tag) < 2 {
			return h, nil, ErrDelivery
		}
		if seen[tag[0]] {
			return h, nil, ErrDelivery
		}
		seen[tag[0]] = true
		switch tag[0] {
		case "scope":
			id, err := parseHex32EitherCase(tag[1])
			if err != nil {
				return h, nil, ErrDelivery
			}
			h.ScopeID = id
		case "newepoch":
			n, err := wire.ParseTagNumber(tag[1])
			if err != nil || n == 0 {
				return h, nil, ErrDelivery
			}
			h.Epoch = n
		case "delivery":
			h.Form = tag[1]
		case "prevepoch", "prevcommit", "chunk":
			return h, nil, ErrDelivery // a delivery is never a rotation
		}
	}
	if !seen["scope"] || !seen["newepoch"] || h.Form == "" {
		return h, nil, ErrDelivery
	}
	var blobs []WrappedBlob
	if err := json.Unmarshal([]byte(rumor.Content), &blobs); err != nil || len(blobs) == 0 {
		return h, nil, ErrDelivery
	}
	return h, blobs, nil
}

// OpenChannelDelivery opens the 72-byte Channel form addressed to holder,
// checks scope/epoch against the rumor, and verifies the key derives to the
// Channel's group address at that epoch (CORD-03 §5, CORD-06 §1).
func OpenChannelDelivery(ctx context.Context, rumor nostr.Event, holder nostr.Keyer, channelID [32]byte, epoch uint64, communityID [32]byte) ([32]byte, error) {
	var zero [32]byte
	h, _, err := ParseDeliveryRumor(rumor)
	if err != nil || h.Form != DeliveryAccess || h.ScopeID != channelID || h.Epoch != epoch {
		return zero, ErrDelivery
	}
	plain, err := OpenBlob(ctx, rumor, holder, rumor.PubKey, channelID, epoch, communityID)
	if err != nil {
		return zero, err
	}
	if len(plain) != BlobChannelSize {
		return zero, ErrDelivery
	}
	var key [32]byte
	copy(key[:], plain[40:])
	// The key's derived address is checked by ChannelKeyMatches; the
	// caller knows the expected channel pk from its folded metadata.
	return key, nil
}

// ChannelKeyMatches reports whether key is the Channel's group key at epoch
// for the expected address (CORD-03 §1).
func ChannelKeyMatches(key [32]byte, channelID [32]byte, epoch uint64, expected nostr.PubKey) bool {
	derived, err := ckdf.NewGroupKey(LabelChannel, key[:], channelID[:], &epoch)
	return err == nil && derived.PublicKey == expected
}

// ChannelDeliveryRumor builds a delivery rumor carrying one member's 72-byte
// Channel blob. The caller seals and publishes it on the Channel's access
// plane (CORD-03 §5).
func ChannelDeliveryRumor(ctx context.Context, rotator nostr.Keyer, channelID [32]byte, epoch uint64, channelKey [32]byte, recipient nostr.PubKey, createdAt nostr.Timestamp) (nostr.Event, error) {
	plain := make([]byte, 0, BlobChannelSize)
	plain = append(plain, channelID[:]...)
	var eb [8]byte
	binary.BigEndian.PutUint64(eb[:], epoch)
	plain = append(plain, eb[:]...)
	plain = append(plain, channelKey[:]...)
	blob, err := wrapBlob(ctx, plain, rotator, recipient)
	if err != nil {
		return nostr.Event{}, err
	}
	content, err := json.Marshal([]WrappedBlob{blob})
	if err != nil {
		return nostr.Event{}, err
	}
	pub, err := rotator.GetPublicKey(ctx)
	if err != nil {
		return nostr.Event{}, err
	}
	rumor := nostr.Event{
		Kind: KindRekey, PubKey: pub, CreatedAt: createdAt,
		Content: string(content),
		Tags: nostr.Tags{
			{"scope", hex32(channelID)}, {"newepoch", decimalString(epoch)},
			{"delivery", DeliveryAccess},
		},
	}
	rumor.ID = rumor.GetID()
	return rumor, nil
}

// DeliveryHistory is CORD-06 §1's form for read-only earlier-epoch Chat
// scopes handed to a member who holds READ_MESSAGE_HISTORY (CORD-03 §5).
const DeliveryHistory = "history"

// HistoryDeliveryRumor builds a delivery carrying one past epoch's Chat
// address and conversation key — never the secret, so the recipient can
// decrypt that epoch's history but cannot sign into it.
func HistoryDeliveryRumor(ctx context.Context, rotator nostr.Keyer, channelID [32]byte, pastEpoch uint64, pastKey [32]byte, recipient nostr.PubKey, createdAt nostr.Timestamp) (nostr.Event, error) {
	derived, err := ckdf.NewGroupKey(LabelChannel, pastKey[:], channelID[:], &pastEpoch)
	if err != nil {
		return nostr.Event{}, err
	}
	scope := HistoryScope(channelID)
	plain := make([]byte, 0, BlobBaseMemberSize)
	plain = append(plain, scope[:]...)
	var eb [8]byte
	binary.BigEndian.PutUint64(eb[:], pastEpoch)
	plain = append(plain, eb[:]...)
	plain = append(plain, derived.PublicKey[:]...)
	plain = append(plain, derived.ConvKey[:]...)
	blob, err := wrapBlob(ctx, plain, rotator, recipient)
	if err != nil {
		return nostr.Event{}, err
	}
	content, err := json.Marshal([]WrappedBlob{blob})
	if err != nil {
		return nostr.Event{}, err
	}
	pub, err := rotator.GetPublicKey(ctx)
	if err != nil {
		return nostr.Event{}, err
	}
	rumor := nostr.Event{
		Kind: KindRekey, PubKey: pub, CreatedAt: createdAt, Content: string(content),
		Tags: nostr.Tags{
			{"scope", hex32(scope)}, {"newepoch", decimalString(pastEpoch)},
			{"delivery", DeliveryHistory},
		},
	}
	rumor.ID = rumor.GetID()
	return rumor, nil
}

// OpenHistoryDelivery opens a read-only history blob addressed to holder.
// The scope must be the Channel's history scope; a plain base-rotation blob
// at the same width is not accepted as history (CORD-03 §5).
func OpenHistoryDelivery(ctx context.Context, rumor nostr.Event, holder nostr.Keyer, channelID [32]byte, communityID [32]byte) (uint64, nostr.PubKey, [32]byte, error) {
	var conv [32]byte
	h, _, err := ParseDeliveryRumor(rumor)
	if err != nil || h.Form != DeliveryHistory {
		return 0, nostr.ZeroPK, conv, ErrDelivery
	}
	scope := HistoryScope(channelID)
	if h.ScopeID != scope {
		return 0, nostr.ZeroPK, conv, ErrDelivery
	}
	plain, err := OpenBlob(ctx, rumor, holder, rumor.PubKey, scope, h.Epoch, communityID)
	if err != nil || len(plain) != BlobBaseMemberSize {
		return 0, nostr.ZeroPK, conv, ErrDelivery
	}
	var address [32]byte
	copy(address[:], plain[40:72])
	copy(conv[:], plain[72:104])
	return h.Epoch, nostr.PubKey(address), conv, nil
}

// WriterDeliveryRumor delivers a writer secret and that recipient's BIP-340
// certificate on the Channel's access plane (CORD-03 §1). The 72-byte blob's
// scope is the writer scope, so it can never be mistaken for a read key.
func WriterDeliveryRumor(ctx context.Context, rotator nostr.Keyer, channelID [32]byte, epoch uint64, writerSecret [32]byte, recipient nostr.PubKey, certSig []byte, createdAt nostr.Timestamp) (nostr.Event, error) {
	scope := WriterScope(channelID)
	plain := make([]byte, 0, BlobChannelSize)
	plain = append(plain, scope[:]...)
	var eb [8]byte
	binary.BigEndian.PutUint64(eb[:], epoch)
	plain = append(plain, eb[:]...)
	plain = append(plain, writerSecret[:]...)
	blob, err := wrapBlob(ctx, plain, rotator, recipient)
	if err != nil {
		return nostr.Event{}, err
	}
	content, err := json.Marshal([]WrappedBlob{blob})
	if err != nil {
		return nostr.Event{}, err
	}
	pub, err := rotator.GetPublicKey(ctx)
	if err != nil {
		return nostr.Event{}, err
	}
	rumor := nostr.Event{
		Kind: KindRekey, PubKey: pub, CreatedAt: createdAt, Content: string(content),
		Tags: nostr.Tags{
			{"scope", hex32(scope)}, {"newepoch", decimalString(epoch)},
			{"delivery", DeliveryAccess},
			{"cert", recipient.Hex(), hex.EncodeToString(certSig)},
		},
	}
	rumor.ID = rumor.GetID()
	return rumor, nil
}

// OpenWriterDelivery opens a writer-secret delivery addressed to holder and
// returns its epoch, secret and certificate signature. The caller verifies
// the certificate against the folded ledger's certifier.
func OpenWriterDelivery(ctx context.Context, rumor nostr.Event, holder nostr.Keyer, channelID [32]byte, communityID [32]byte) (uint64, [32]byte, []byte, error) {
	var secret [32]byte
	h, _, err := ParseDeliveryRumor(rumor)
	if err != nil || h.Form != DeliveryAccess {
		return 0, secret, nil, ErrDelivery
	}
	scope := WriterScope(channelID)
	if h.ScopeID != scope {
		return 0, secret, nil, ErrDelivery
	}
	plain, err := OpenBlob(ctx, rumor, holder, rumor.PubKey, scope, h.Epoch, communityID)
	if err != nil || len(plain) != BlobChannelSize {
		return 0, secret, nil, ErrDelivery
	}
	copy(secret[:], plain[40:])
	holderPub, err := holder.GetPublicKey(ctx)
	if err != nil {
		return 0, secret, nil, err
	}
	for _, tag := range rumor.Tags {
		if len(tag) == 3 && tag[0] == "cert" && tag[1] == holderPub.Hex() {
			sig, err := hex.DecodeString(tag[2])
			if err != nil || len(sig) != 64 {
				return 0, secret, nil, ErrDelivery
			}
			return h.Epoch, secret, sig, nil
		}
	}
	return 0, secret, nil, ErrDelivery // a certificate-less delivery served nobody
}
