package community

import (
	"errors"
	"fmt"

	"github.com/nosuta/concord-go/pkg/giftwrap"
	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/nostr"
)

// Plane names the three CORD-02 planes.
type Plane int

const (
	PlaneControl Plane = iota
	PlaneGuestbook
	PlaneChat
)

const (
	LabelControl       = "concord/control"
	LabelControlSigner = "concord/control-signer"
	LabelGuestbook     = "concord/guestbook"
	LabelChannel       = "concord/channel"
)

// PlaneKeys is the per-epoch key material for one plane: a read view every
// member holds plus the wrap signer (held only where the plane allows).
type PlaneKeys struct {
	Address nostr.PubKey
	ConvKey [32]byte
	// WriteKey signs wraps at Address. Nil for a read-only view.
	WriteKey *nostr.SecretKey
}

// ReadView renders the read-only key set.
func (p PlaneKeys) ReadView() stream.KeySet {
	return stream.KeySet{PublicKey: p.Address, ConvKey: p.ConvKey}
}

// KeySet renders the full key set; it errors when no write key is held.
func (p PlaneKeys) KeySet() (stream.KeySet, error) {
	if p.WriteKey == nil {
		return stream.KeySet{}, ErrReadOnly
	}
	return stream.KeySet{PublicKey: p.Address, SecretKey: *p.WriteKey, ConvKey: p.ConvKey}, nil
}

// ErrReadOnly reports a read-only plane view asked to write.
var ErrReadOnly = errors.New("community: no write key held for plane")

// ErrNoControlRoot reports an operation that needs the staff-held control_root
// (for example deriving the CORD-09 Join Inbox) on an access view that does
// not hold it, or on a legacy pre-split Community.
var ErrNoControlRoot = errors.New("community: no control root held")

// JoinInboxKeys derives the CORD-09 Join Inbox keypair for the Community's
// current epoch (CORD-02 A.6, CORD-09 §2):
//
//	group_key("concord/join-inbox", control_root, community_id, root_epoch)
//
// The public key is advertised in the owner-signed Public Card; the secret
// opens Join Request and Join Decision gift wraps. Every staff client holding
// control_root can derive it without extra key delivery.
func JoinInboxKeys(a Access) (PlaneKeys, error) {
	if err := a.Identity.Validate(); err != nil {
		return PlaneKeys{}, err
	}
	if a.Legacy || a.ControlRoot == nil {
		return PlaneKeys{}, ErrNoControlRoot
	}
	keys, err := derive(LabelJoinInbox, *a.ControlRoot, a.Identity.ID, a.RootEpoch)
	if err != nil {
		return PlaneKeys{}, err
	}
	if keys.PublicKey != nostr.ZeroPK {
		// Validate the access control key too, so a mismatched control_pk is
		// rejected by the same rule as ControlKeys.
		if err := a.Validate(); err != nil {
			return PlaneKeys{}, err
		}
	}
	write := keys.SecretKey
	return PlaneKeys{Address: keys.PublicKey, ConvKey: keys.ConvKey, WriteKey: &write}, nil
}

// ControlKeys derives the split Control Plane (CORD-02 §5): the signer
// keypair from the staff-held control_root and the read conversation key
// from the community_root.
func ControlKeys(a Access) (PlaneKeys, error) {
	if a.Legacy {
		return PlaneKeys{}, errors.New("community: access is legacy; use LegacyControlKeys")
	}
	if err := a.Validate(); err != nil {
		return PlaneKeys{}, err
	}
	read, err := derive(LabelControl, a.CommunityRoot, a.Identity.ID, a.RootEpoch)
	if err != nil {
		return PlaneKeys{}, err
	}
	// The address is the staff-only signer's pubkey (held as control_pk in
	// invites, never derived by members); the read key only encrypts.
	keys := PlaneKeys{Address: a.ControlPK, ConvKey: read.ConvKey}
	if a.ControlRoot != nil {
		signer, err := derive(LabelControlSigner, *a.ControlRoot, a.Identity.ID, a.RootEpoch)
		if err != nil {
			return PlaneKeys{}, err
		}
		if signer.PublicKey != a.ControlPK {
			return PlaneKeys{}, ErrControlKey
		}
		keys.WriteKey = &signer.SecretKey
	}
	return keys, nil
}

// LegacyControlKeys derives the pre-split Control Plane: one group_key from
// the community_root is both address+signer and encryption key (CORD-02 §5).
func LegacyControlKeys(a Access) (PlaneKeys, error) {
	if !a.Legacy {
		return PlaneKeys{}, errors.New("community: access is not legacy")
	}
	key, err := derive(LabelControl, a.CommunityRoot, a.Identity.ID, a.RootEpoch)
	if err != nil {
		return PlaneKeys{}, err
	}
	write := key.SecretKey
	return PlaneKeys{Address: key.PublicKey, ConvKey: key.ConvKey, WriteKey: &write}, nil
}

// GuestbookKeys derives the Guestbook Plane (member-writable, CORD-02 §5).
func GuestbookKeys(a Access) (PlaneKeys, error) {
	if err := a.Identity.Validate(); err != nil {
		return PlaneKeys{}, err
	}
	key, err := derive(LabelGuestbook, a.CommunityRoot, a.Identity.ID, a.RootEpoch)
	if err != nil {
		return PlaneKeys{}, err
	}
	write := key.SecretKey
	return PlaneKeys{Address: key.PublicKey, ConvKey: key.ConvKey, WriteKey: &write}, nil
}

// Channel is a CORD-03 channel definition.
type Channel struct {
	ID      [32]byte
	Private bool
	// Key is the independent secret of a Private Channel; nil for Public.
	Key   *[32]byte
	Epoch uint64
}

// ChannelSecret selects the (secret, epoch) pair that addresses a Channel's
// planes (CORD-03 §1): the independent key for a Private Channel, the
// community_root for a Public one. Voice Keys (CORD-07 §1) reuse the same
// pair, so this is the single source of that rule.
func ChannelSecret(a Access, ch Channel) ([32]byte, uint64, error) {
	if err := a.Identity.Validate(); err != nil {
		return [32]byte{}, 0, err
	}
	if ch.Private {
		if ch.Key == nil {
			return [32]byte{}, 0, errors.New("community: private channel requires its key")
		}
		return *ch.Key, ch.Epoch, nil
	}
	return a.CommunityRoot, a.RootEpoch, nil
}

// ChatKeys derives the Chat Plane of a Channel (CORD-03 §1).
func ChatKeys(a Access, ch Channel) (PlaneKeys, error) {
	secret, epoch, err := ChannelSecret(a, ch)
	if err != nil {
		return PlaneKeys{}, err
	}
	key, err := derive(LabelChannel, secret, ch.ID, epoch)
	if err != nil {
		return PlaneKeys{}, err
	}
	write := key.SecretKey
	return PlaneKeys{Address: key.PublicKey, ConvKey: key.ConvKey, WriteKey: &write}, nil
}

// SealKind returns the seal kind a plane's wraps MUST use (CORD-02 §5):
// plaintext only for Control, encrypted everywhere else.
func (p Plane) SealKind() (nostr.Kind, error) {
	switch p {
	case PlaneControl:
		return giftwrap.KindSealPlaintext, nil
	case PlaneChat, PlaneGuestbook:
		return giftwrap.KindSealEncrypted, nil
	default:
		return 0, fmt.Errorf("community: unknown plane %d", int(p))
	}
}
