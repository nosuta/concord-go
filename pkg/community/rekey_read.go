package community

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// KindRekey is the rekey-blob rumor kind (CORD-06 §1).
const KindRekey nostr.Kind = 3303

// RollAccess mints the next epoch's split access from the current one: a
// fresh community_root, a fresh control_root, RootEpoch+1, and the recomputed
// control_pk. Identity and owner_salt never change across a refounding
// (CORD-06 §3). The source must be a split, staff-held epoch.
func RollAccess(from Access) (Access, error) {
	if err := from.Validate(); err != nil {
		return Access{}, err
	}
	if from.Legacy || from.ControlRoot == nil {
		return Access{}, fmt.Errorf("%w: cannot roll a legacy or member access", ErrControlKey)
	}
	var root, control [32]byte
	if _, err := rand.Read(root[:]); err != nil {
		return Access{}, err
	}
	if _, err := rand.Read(control[:]); err != nil {
		return Access{}, err
	}
	to := from
	to.CommunityRoot = root
	to.ControlRoot = &control
	to.RootEpoch = from.RootEpoch + 1
	key, err := derive(LabelControlSigner, control, from.Identity.ID, to.RootEpoch)
	if err != nil {
		return Access{}, err
	}
	to.ControlPK = key.PublicKey
	return to, nil
}

// BaseRekeyReadView returns the readable stream for the next base rotation:
// group_key("concord/base-rekey-pseudonym", prior_root, community_id,
// new_epoch). Because it derives from the prior root, any member can open
// the rotation it is meant to receive (CORD-06 §2).
func BaseRekeyReadView(priorRoot, communityID [32]byte, newEpoch uint64) (stream.KeySet, error) {
	return baseRekeyKeys(priorRoot, communityID, newEpoch)
}

// ChannelRekeyReadView returns the readable stream for a private channel's
// next rotation, sealed under the prior community_root (CORD-06 §3).
func ChannelRekeyReadView(priorRoot, channelID [32]byte, newEpoch uint64) (stream.KeySet, error) {
	return channelRekeyKeys(priorRoot, channelID, newEpoch)
}

// RekeyHeader is the parsed continuity envelope of a kind 3303 rumor.
type RekeyHeader struct {
	ScopeID    [32]byte
	NewEpoch   uint64
	PrevEpoch  uint64
	PrevCommit [32]byte
	ChunkIndex int
	ChunkCount int
	Vac        *Vac
	// Sever marks a base rotation as a containment: every link creator
	// should retire the public links they minted before the new epoch
	// (CORD-06 §3). It means nothing on a Channel-scoped rotation.
	Sever bool
}

// ParseRekeyRumor verifies and parses a 3303 rumor's tags and blobs. The
// continuity fields must be present and the epochs contiguous.
func ParseRekeyRumor(rumor nostr.Event) (RekeyHeader, []WrappedBlob, error) {
	if rumor.Kind != KindRekey || !rumor.CheckID() {
		return RekeyHeader{}, nil, ErrRekeyBlob
	}
	var h RekeyHeader
	var chunkIndex, chunkCount uint64
	seen := map[string]bool{}
	for _, tag := range rumor.Tags {
		if len(tag) < 2 {
			return RekeyHeader{}, nil, ErrRekeyBlob
		}
		switch tag[0] {
		case "scope":
			id, err := parseHex32(tag[1])
			if err != nil {
				return RekeyHeader{}, nil, err
			}
			h.ScopeID = id
		case "newepoch":
			n, err := wire.ParseTagNumber(tag[1])
			if err != nil {
				return RekeyHeader{}, nil, err
			}
			h.NewEpoch = n
		case "prevepoch":
			n, err := wire.ParseTagNumber(tag[1])
			if err != nil {
				return RekeyHeader{}, nil, err
			}
			h.PrevEpoch = n
		case "prevcommit":
			id, err := parseHex32(tag[1])
			if err != nil {
				return RekeyHeader{}, nil, err
			}
			h.PrevCommit = id
		case "chunk":
			if len(tag) != 3 {
				return RekeyHeader{}, nil, ErrRekeyBlob
			}
			i, err := wire.ParseTagNumber(tag[1])
			if err != nil {
				return RekeyHeader{}, nil, err
			}
			c, err := wire.ParseTagNumber(tag[2])
			if err != nil {
				return RekeyHeader{}, nil, err
			}
			chunkIndex, chunkCount = i, c
		case "sever":
			if tag[1] != "1" {
				return RekeyHeader{}, nil, ErrRekeyBlob
			}
			h.Sever = true
		case "vac":
			// A malformed citation reads as absent (CORD-04 §1): a
			// non-owner rotation without a valid vac waits, exactly as
			// one citing a Grant not yet synced does.
			if vac, ok := parseVacLenient(tag); ok {
				h.Vac = &vac
			}
		}
		if seen[tag[0]] {
			return RekeyHeader{}, nil, ErrRekeyBlob
		}
		seen[tag[0]] = true
	}
	if !seen["scope"] || !seen["newepoch"] || !seen["prevepoch"] || !seen["prevcommit"] || !seen["chunk"] {
		return RekeyHeader{}, nil, ErrRekeyBlob
	}
	if h.NewEpoch == 0 || h.PrevEpoch != h.NewEpoch-1 {
		return RekeyHeader{}, nil, ErrRekeyBlob
	}
	if chunkCount == 0 || chunkIndex == 0 || chunkIndex > chunkCount {
		return RekeyHeader{}, nil, ErrRekeyBlob
	}
	h.ChunkIndex, h.ChunkCount = int(chunkIndex), int(chunkCount)

	var blobs []WrappedBlob
	if err := json.Unmarshal([]byte(rumor.Content), &blobs); err != nil {
		return RekeyHeader{}, nil, fmt.Errorf("%w: %v", ErrRekeyBlob, err)
	}
	return h, blobs, nil
}

// ParseChannelBlob decodes a 72-byte channel rotation plaintext.
func ParseChannelBlob(plain []byte) (ChannelBlob, error) {
	if len(plain) != BlobChannelSize {
		return ChannelBlob{}, fmt.Errorf("%w: channel blob width %d", ErrRekeyBlob, len(plain))
	}
	blob := ChannelBlob{ScopeID: scopeOf(plain), Epoch: epochOfBlob(plain)}
	copy(blob.NewKey[:], plain[40:72])
	return blob, nil
}

// ParseBaseMemberBlob decodes a 104-byte base rotation plaintext.
func ParseBaseMemberBlob(plain []byte) (BaseMemberBlob, error) {
	if len(plain) != BlobBaseMemberSize {
		return BaseMemberBlob{}, fmt.Errorf("%w: base member blob width %d", ErrRekeyBlob, len(plain))
	}
	blob := BaseMemberBlob{ScopeID: scopeOf(plain), Epoch: epochOfBlob(plain)}
	copy(blob.NewRoot[:], plain[40:72])
	copy(blob.NewControlPK[:], plain[72:104])
	return blob, nil
}

// ParseBaseStaffBlob decodes a 136-byte staff base rotation plaintext.
func ParseBaseStaffBlob(plain []byte) (BaseStaffBlob, error) {
	if len(plain) != BlobBaseStaffSize {
		return BaseStaffBlob{}, fmt.Errorf("%w: base staff blob width %d", ErrRekeyBlob, len(plain))
	}
	blob := BaseStaffBlob{ScopeID: scopeOf(plain), Epoch: epochOfBlob(plain)}
	copy(blob.NewRoot[:], plain[40:72])
	copy(blob.NewControlPK[:], plain[72:104])
	copy(blob.NewControlRoot[:], plain[104:136])
	return blob, nil
}

// ErrBaseRekey is reported when a base rotation cannot be adopted.
var ErrBaseRekey = errors.New("community: base rotation rejected")
