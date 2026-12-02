package community

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"

	"github.com/nosuta/concord-go/pkg/ckdf"
	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/nostr"
)

var (
	ErrIdentity   = errors.New("community: invalid owner identity")
	ErrControlKey = errors.New("community: invalid control key material")
)

type Identity struct {
	ID        [32]byte
	Owner     nostr.PubKey
	OwnerSalt [32]byte
}

func CommunityID(owner nostr.PubKey, salt [32]byte) [32]byte {
	input := append([]byte("concord/community"), owner[:]...)
	input = append(input, salt[:]...)
	return sha256.Sum256(input)
}

func (i Identity) Validate() error {
	if _, err := nostr.PubKeyFromHex(i.Owner.Hex()); err != nil {
		return ErrIdentity
	}
	if i.ID != CommunityID(i.Owner, i.OwnerSalt) {
		return ErrIdentity
	}
	return nil
}

type Access struct {
	Identity      Identity
	CommunityRoot [32]byte
	RootEpoch     uint64
	ControlPK     nostr.PubKey
	ControlRoot   *[32]byte
	Legacy        bool
}

func NewAccess(owner nostr.PubKey) (Access, error) {
	if _, err := nostr.PubKeyFromHex(owner.Hex()); err != nil {
		return Access{}, ErrIdentity
	}
	var salt, root, control [32]byte
	for _, value := range []*[32]byte{&salt, &root, &control} {
		if _, err := rand.Read(value[:]); err != nil {
			return Access{}, err
		}
	}
	a := Access{
		Identity:      Identity{ID: CommunityID(owner, salt), Owner: owner, OwnerSalt: salt},
		CommunityRoot: root,
		ControlRoot:   &control,
	}
	key, err := derive("concord/control-signer", control, a.Identity.ID, a.RootEpoch)
	if err != nil {
		return Access{}, err
	}
	a.ControlPK = key.PublicKey
	return a, nil
}

func (a Access) MemberView() Access {
	a.ControlRoot = nil
	return a
}

func (a Access) Validate() error {
	if err := a.Identity.Validate(); err != nil {
		return err
	}
	if a.Legacy {
		if a.ControlRoot != nil || a.ControlPK != (nostr.PubKey{}) {
			return ErrControlKey
		}
		return nil
	}
	if _, err := nostr.PubKeyFromHex(a.ControlPK.Hex()); err != nil {
		return ErrControlKey
	}
	if a.ControlRoot != nil {
		key, err := derive("concord/control-signer", *a.ControlRoot, a.Identity.ID, a.RootEpoch)
		if err != nil {
			return err
		}
		if key.PublicKey != a.ControlPK {
			return ErrControlKey
		}
	}
	return nil
}

func derive(label string, root, id [32]byte, epoch uint64) (stream.KeySet, error) {
	key, err := ckdf.NewGroupKey(label, root[:], id[:], &epoch)
	if err != nil {
		return stream.KeySet{}, err
	}
	return stream.KeySet{PublicKey: key.PublicKey, SecretKey: key.SecretKey, ConvKey: key.ConvKey}, nil
}
