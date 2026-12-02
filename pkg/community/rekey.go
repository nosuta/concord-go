package community

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nosuta/concord-go/pkg/ckdf"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// Rekey scope forms (CORD-06 §1). The all-zero scope id is the
// community_root (a base rotation) and never collides with a channel id.
var BaseScopeID [32]byte

// Blob plaintext widths declare the form (CORD-06 §1).
const (
	// BlobChannelSize: scope_id[32] ‖ epoch_be[8] ‖ new_key[32].
	BlobChannelSize = 72
	// BlobBaseMemberSize: scope_id[32] ‖ epoch_be[8] ‖ new_root[32] ‖ new_control_pk[32].
	BlobBaseMemberSize = 104
	// BlobBaseStaffSize: member form + new_control_root[32].
	BlobBaseStaffSize = 136
	// BlobLegacyBaseSize is the pre-split base form, honored when reading
	// old epochs, never minted anew.
	BlobLegacyBaseSize = 72
)

const (
	LabelRekeyPseudonym     = "concord/rekey-pseudonym"
	LabelBaseRekeyPseudonym = "concord/base-rekey-pseudonym"
	LabelRecipientPseudonym = "concord/recipient-pseudonym"
)

var ErrRekeyBlob = errors.New("community: rekey blob rejected")

// RecipientLocator derives where a recipient finds its blob:
// hkdf(rotator_xonly ‖ recipient_xonly, "concord/recipient-pseudonym",
// scope_id, new_epoch) (CORD-02 A.6, CORD-06 §2).
func RecipientLocator(rotator, recipient nostr.PubKey, scopeID [32]byte, newEpoch uint64) ([32]byte, error) {
	var ikm [64]byte
	copy(ikm[:32], rotator[:])
	copy(ikm[32:], recipient[:])
	out, err := ckdf.Derive32(ikm[:], scopeID[:], LabelRecipientPseudonym, &newEpoch)
	if err != nil {
		return [32]byte{}, err
	}
	var loc [32]byte
	copy(loc[:], out)
	return loc, nil
}

// ChannelBlob is the 72-byte channel-rotation plaintext.
type ChannelBlob struct {
	ScopeID [32]byte
	Epoch   uint64
	NewKey  [32]byte
}

func (b ChannelBlob) encode() []byte {
	out := make([]byte, 0, BlobChannelSize)
	out = append(out, b.ScopeID[:]...)
	out = binary.BigEndian.AppendUint64(out, b.Epoch)
	return append(out, b.NewKey[:]...)
}

// BaseMemberBlob is the 104-byte base-rotation plaintext.
type BaseMemberBlob struct {
	ScopeID      [32]byte
	Epoch        uint64
	NewRoot      [32]byte
	NewControlPK nostr.PubKey
}

func (b BaseMemberBlob) encode() []byte {
	out := make([]byte, 0, BlobBaseMemberSize)
	out = append(out, b.ScopeID[:]...)
	out = binary.BigEndian.AppendUint64(out, b.Epoch)
	out = append(out, b.NewRoot[:]...)
	return append(out, b.NewControlPK[:]...)
}

// BaseStaffBlob is the 136-byte base-rotation plaintext for staff: the
// member form plus the new control_root (CORD-06 §1).
type BaseStaffBlob struct {
	ScopeID        [32]byte
	Epoch          uint64
	NewRoot        [32]byte
	NewControlPK   nostr.PubKey
	NewControlRoot [32]byte
}

func (b BaseStaffBlob) encode() []byte {
	out := make([]byte, 0, BlobBaseStaffSize)
	out = append(out, b.ScopeID[:]...)
	out = binary.BigEndian.AppendUint64(out, b.Epoch)
	out = append(out, b.NewRoot[:]...)
	out = append(out, b.NewControlPK[:]...)
	return append(out, b.NewControlRoot[:]...)
}

// WrappedBlob is one located rekey blob on the wire.
type WrappedBlob struct {
	Locator [32]byte
	Wrapped string // NIP-44 base64 payload under the rotator↔recipient key
}

func (b WrappedBlob) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Locator string `json:"locator"`
		Wrapped string `json:"wrapped"`
	}{Locator: hex32(b.Locator), Wrapped: b.Wrapped})
}

func (b *WrappedBlob) UnmarshalJSON(data []byte) error {
	var blob struct {
		Locator string `json:"locator"`
		Wrapped string `json:"wrapped"`
	}
	if err := json.Unmarshal(data, &blob); err != nil {
		return err
	}
	locator, err := parseHex32(blob.Locator)
	if err != nil {
		return err
	}
	*b = WrappedBlob{Locator: locator, Wrapped: blob.Wrapped}
	return nil
}

// wrapBlob encrypts a fixed-width blob plaintext to one recipient. The
// NIP-44 plaintext is the standard base64 of the raw blob (CORD-06 §1
// reference clients base64 the bytes before sealing), not the raw bytes as
// a string: a peer decodes base64 after opening. The rotator holds no raw
// secret (it may be a NIP-07 extension), so the pairwise key is derived
// through keyer.Encrypt with the recipient as the sender's counterparty.
func wrapBlob(ctx context.Context, plain []byte, rotator nostr.Keyer, recipient nostr.PubKey) (WrappedBlob, error) {
	rotatorPub, err := rotator.GetPublicKey(ctx)
	if err != nil {
		return WrappedBlob{}, err
	}
	loc, err := RecipientLocator(rotatorPub, recipient, scopeOf(plain), epochOfBlob(plain))
	if err != nil {
		return WrappedBlob{}, err
	}
	wrapped, err := rotator.Encrypt(ctx, base64.StdEncoding.EncodeToString(plain), recipient)
	if err != nil {
		return WrappedBlob{}, err
	}
	return WrappedBlob{Locator: loc, Wrapped: wrapped}, nil
}

// scopeOf and epochOfBlob read the shared 40-byte prefix layout.
func scopeOf(plain []byte) [32]byte {
	var id [32]byte
	copy(id[:], plain[:32])
	return id
}

func epochOfBlob(plain []byte) uint64 {
	return binary.BigEndian.Uint64(plain[32:40])
}

// OpenBlob finds and opens the caller's blob from a rekey rumor's blob
// list, verifying the scope and epoch against the event tags before
// accepting (unspliceable, CORD-06 §1). staff controls the additional
// derive-check of the control pair. The holder's NIP-44 runs through its
// keyer, so a NIP-07 recipient with no raw secret can still open.
func OpenBlob(ctx context.Context, rumor nostr.Event, holder nostr.Keyer, rotator nostr.PubKey, wantScope [32]byte, wantEpoch uint64, communityID [32]byte) ([]byte, error) {
	var blobs []WrappedBlob
	if err := jsonUnmarshal([]byte(rumor.Content), &blobs); err != nil {
		return nil, fmt.Errorf("community: rekey blobs are not a list: %w", err)
	}
	holderPub, err := holder.GetPublicKey(ctx)
	if err != nil {
		return nil, err
	}
	loc, err := RecipientLocator(rumor.PubKey, holderPub, wantScope, wantEpoch)
	if err != nil {
		return nil, err
	}
	for _, blob := range blobs {
		if blob.Locator != loc {
			continue
		}
		encoded, err := holder.Decrypt(ctx, blob.Wrapped, rotator)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrRekeyBlob, err)
		}
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			// Tolerate an unpadded peer.
			raw, err = base64.RawStdEncoding.DecodeString(encoded)
			if err != nil {
				return nil, fmt.Errorf("%w: blob is not base64: %v", ErrRekeyBlob, err)
			}
		}
		if len(raw) != BlobChannelSize && len(raw) != BlobBaseMemberSize && len(raw) != BlobBaseStaffSize {
			return nil, fmt.Errorf("%w: width %d", ErrRekeyBlob, len(raw))
		}
		gotScope := scopeOf(raw)
		gotEpoch := epochOfBlob(raw)
		if gotScope != wantScope || gotEpoch != wantEpoch {
			return nil, fmt.Errorf("%w: scope/epoch mismatch", ErrRekeyBlob)
		}
		// A 136-byte base blob must carry a control pair that derives to
		// its own control_pk (CORD-06 §1, CORD-02 §5).
		if len(raw) == BlobBaseStaffSize {
			var pk, root [32]byte
			copy(pk[:], raw[72:104])
			copy(root[:], raw[104:])
			epoch := gotEpoch
			key, err := ckdf.NewGroupKey(LabelControlSigner, root[:], communityID[:], &epoch)
			if err != nil {
				return nil, err
			}
			if key.PublicKey != nostr.PubKey(pk) {
				return nil, fmt.Errorf("%w: control pair does not derive", ErrRekeyBlob)
			}
		}
		return raw, nil
	}
	return nil, ErrRemovedFromRotation
}

var ErrRemovedFromRotation = errors.New("community: no blob for this recipient in the complete rotation")

// ChannelRekeyAddress precomputes the NEXT channel-epoch rekey address
// a member subscribes to (CORD-06 §2): group_key("concord/rekey-pseudonym",
// community_root, channel_id, channel_epoch+1).
func ChannelRekeyAddress(communityRoot [32]byte, channelID [32]byte, channelEpoch uint64) (nostr.PubKey, error) {
	next := channelEpoch + 1
	key, err := ckdf.NewGroupKey(LabelRekeyPseudonym, communityRoot[:], channelID[:], &next)
	if err != nil {
		return nostr.PubKey{}, err
	}
	return key.PublicKey, nil
}

// BaseRekeyAddress precomputes the next base-rotation rekey address:
// group_key("concord/base-rekey-pseudonym", prior_community_root,
// community_id, root_epoch + 1) (CORD-06 §2).
func BaseRekeyAddress(priorRoot [32]byte, communityID [32]byte, rootEpoch uint64) (nostr.PubKey, error) {
	next := rootEpoch + 1
	key, err := ckdf.NewGroupKey(LabelBaseRekeyPseudonym, priorRoot[:], communityID[:], &next)
	if err != nil {
		return nostr.PubKey{}, err
	}
	return key.PublicKey, err
}

// EpochKeyCommitment is CORD-02 A.5's continuity anchor:
// sha256("concord/epoch-key-commitment" ‖ prev_epoch_be ‖ prev_key).
func EpochKeyCommitment(prevEpoch uint64, prevKey [32]byte) [32]byte {
	h := sha256.New()
	h.Write([]byte("concord/epoch-key-commitment"))
	var eb [8]byte
	binary.BigEndian.PutUint64(eb[:], prevEpoch)
	h.Write(eb[:])
	h.Write(prevKey[:])
	var out [32]byte
	h.Sum(out[:0])
	return out
}

// RekeyTags renders the rumor tags one 3303 event carries.
func RekeyTags(scopeID [32]byte, newEpoch, prevEpoch uint64, prevCommit [32]byte, chunkIndex, chunkCount int) nostr.Tags {
	return nostr.Tags{
		{"scope", hex32(scopeID)},
		{"newepoch", wire.TagNumber(newEpoch)},
		{"prevepoch", wire.TagNumber(prevEpoch)},
		{"prevcommit", hex32(prevCommit)},
		{"chunk", wire.TagNumber(uint64(chunkIndex)), wire.TagNumber(uint64(chunkCount))},
	}
}

// RekeyRumor is a kind-3303 rumor the Rotator publishes at the rekey
// address: per-recipient blobs plus chunk/continuity tags (CORD-06 §1).
type RekeyRumor struct {
	Rotator   nostr.PubKey // the rotator's real key (the seal's npub)
	ScopeID   [32]byte
	NewEpoch  uint64
	PrevEpoch uint64
	PrevKey   [32]byte // the key the rotator currently holds (for prevcommit)
	Blobs     []WrappedBlob
	ChunkSize int
	Vac       *Vac
	// Sever marks a base rotation as a Severing Refounding (CORD-06 §3):
	// every chunk carries ["sever","1"] so no chunk can launder it away.
	Sever bool
}

const MaxRekeyChunk = 120

// Build renders the chunked 3303 rumors. Every chunk shares the same
// continuity fields and is correlated by the rotator's sealed npub, so two
// concurrent rotators never merge (CORD-06 §2).
func (r RekeyRumor) Build(createdAt nostr.Timestamp) ([]nostr.Event, error) {
	if len(r.Blobs) == 0 {
		return nil, errors.New("community: rekey with no blobs")
	}
	if r.NewEpoch == 0 || r.PrevEpoch != r.NewEpoch-1 {
		return nil, errors.New("community: rekey epochs must be contiguous")
	}
	if createdAt < 0 {
		return nil, errors.New("community: rekey timestamp must not be negative")
	}
	if r.Rotator == nostr.ZeroPK {
		return nil, errors.New("community: invalid rekey rotator")
	}
	perChunk := r.ChunkSize
	if perChunk <= 0 {
		perChunk = MaxRekeyChunk
	}
	if perChunk > MaxRekeyChunk {
		return nil, fmt.Errorf("community: rekey chunk size %d exceeds %d", perChunk, MaxRekeyChunk)
	}
	n := (len(r.Blobs) + perChunk - 1) / perChunk
	commit := EpochKeyCommitment(r.PrevEpoch, r.PrevKey)
	pk := r.Rotator
	out := make([]nostr.Event, 0, n)
	for i := 0; i < n; i++ {
		start, end := i*perChunk, (i+1)*perChunk
		if end > len(r.Blobs) {
			end = len(r.Blobs)
		}
		content, err := json.Marshal(r.Blobs[start:end])
		if err != nil {
			return nil, err
		}
		rumor := nostr.Event{
			Kind:      3303,
			PubKey:    pk,
			CreatedAt: createdAt,
			Content:   string(content),
			Tags:      RekeyTags(r.ScopeID, r.NewEpoch, r.PrevEpoch, commit, i+1, n),
		}
		if r.Vac != nil {
			rumor.Tags = append(rumor.Tags, r.Vac.Tag())
		}
		if r.Sever {
			rumor.Tags = append(rumor.Tags, nostr.Tag{"sever", "1"})
		}
		rumor.ID = rumor.GetID()
		out = append(out, rumor)
	}
	return out, nil
}

// RequiredPermission returns the bit gating this scope (CORD-06,
// Authority): MANAGE_CHANNELS for a channel rotation, BAN for the base.
func (r RekeyRumor) RequiredPermission() uint64 {
	if r.ScopeID == BaseScopeID {
		return PermBan
	}
	return PermManageChannels
}
