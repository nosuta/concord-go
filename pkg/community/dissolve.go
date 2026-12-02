package community

import (
	"errors"

	"github.com/nosuta/concord-go/pkg/ckdf"
	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// LabelPins is the frozen label for a Channel's Pin List coordinate.
const LabelPins = "concord/pins"

// LabelDissolved is the frozen label for a Community's dissolution address.
const LabelDissolved = "concord/dissolved"

// PinsLocator derives a Channel's Pin List coordinate (CORD-02 A.6):
// the edition eid of its vsk 11 entity (CORD-04 §7).
func PinsLocator(communityID, channelID [32]byte) [32]byte {
	return coordinateLocator(LabelPins, communityID, channelID)
}

// DissolvedAddress derives the dissolution tombstone address from the
// community_id alone: the group-key pubkey of
// group_key("concord/dissolved", community_id, 0…0). No secret and no epoch
// are involved, so everyone derives the same stream address (CORD-02 §9).
func DissolvedAddress(communityID [32]byte) nostr.PubKey {
	key, err := ckdf.NewGroupKey(LabelDissolved, communityID[:], make([]byte, 32), nil)
	if err != nil {
		return nostr.PubKey{}
	}
	return key.PublicKey
}

// DissolvedKeys returns the dissolution plane's key set. Because no secret
// feeds the derivation, anyone holding the community_id derives it: reading
// is public, and writing is gated only by the owner's signature on the
// tombstone itself, never by the address (CORD-02 §9).
func DissolvedKeys(communityID [32]byte) (stream.KeySet, error) {
	key, err := ckdf.NewGroupKey(LabelDissolved, communityID[:], make([]byte, 32), nil)
	if err != nil {
		return stream.KeySet{}, err
	}
	return stream.KeySet{PublicKey: key.PublicKey, SecretKey: key.SecretKey, ConvKey: key.ConvKey}, nil
}

// ErrDissolution reports a malformed or mis-bound dissolution tombstone.
var ErrDissolution = errors.New("community: invalid dissolution tombstone")

// DissolvedRumor builds the chainless, owner-signed dissolution tombstone:
// a kind 3308 edition carrying only vsk 10 and the community_id eid, with no
// version and no chain (CORD-02 §9). Presence is the state.
func DissolvedRumor(owner nostr.PubKey, communityID [32]byte, createdAt nostr.Timestamp) nostr.Event {
	rumor := nostr.Event{
		Kind:      EditionKind,
		PubKey:    owner,
		CreatedAt: createdAt,
		Content:   "",
		Tags: nostr.Tags{
			{"vsk", wire.TagNumber(uint64(VSKDissolved))},
			{"eid", hex32(communityID)},
		},
	}
	rumor.ID = rumor.GetID()
	return rumor
}

// VerifyDissolved checks a tombstone against the Community it must kill: it
// must be a kind 3308 rumor, signed by the owner the community_id commits to
// (checked by the caller holding the owner), and name exactly this Community
// via eid. The all-zero eid earlier revisions used is refused (CORD-02 §9).
func VerifyDissolved(rumor nostr.Event, owner nostr.PubKey, communityID [32]byte) error {
	if rumor.Kind != EditionKind || !rumor.CheckID() {
		return ErrNotEdition
	}
	if rumor.PubKey != owner {
		return ErrDissolution
	}
	var (
		vsk VSK
		eid [32]byte
		ok  bool
	)
	for _, tag := range rumor.Tags {
		if len(tag) < 2 {
			return ErrDissolution
		}
		switch tag[0] {
		case "vsk":
			n, err := wire.ParseTagNumber(tag[1])
			if err != nil {
				return ErrDissolution
			}
			vsk, ok = VSK(n), true
		case "eid":
			id, err := parseHex32(tag[1])
			if err != nil {
				return ErrDissolution
			}
			eid = id
		case "ev", "ep", "vac":
			return ErrDissolution // chainless
		}
	}
	if !ok || vsk != VSKDissolved || eid != communityID {
		return ErrDissolution
	}
	return nil
}
