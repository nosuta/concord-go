package community

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/nosuta/concord-go/pkg/ckdf"
	"github.com/nosuta/nostr"
)

// controlWrapPlaintextSize is the fixed-width control_wrap payload:
// epoch_be[8] || control_root[32] (CORD-04 §3).
const controlWrapPlaintextSize = 40

var ErrControlWrap = errors.New("community: control_wrap rejected")

// BuildControlWrap seals the staff write key for a promotee: NIP-44
// encrypted under the granter↔member pairwise conversation key, plaintext
// fixed-width epoch_be[8] || control_root[32]. The granter's NIP-44 runs
// through keyer, so an external signer (NIP-07) can grant staff too.
func BuildControlWrap(ctx context.Context, granter nostr.Keyer, member nostr.PubKey, epoch uint64, controlRoot [32]byte) (string, error) {
	plain := make([]byte, 0, controlWrapPlaintextSize)
	var eb [8]byte
	binary.BigEndian.PutUint64(eb[:], epoch)
	plain = append(plain, eb[:]...)
	plain = append(plain, controlRoot[:]...)
	return granter.Encrypt(ctx, string(plain), member)
}

// AdoptControlWrap opens a delivered control_wrap (a NIP-44 base64
// payload, carried verbatim inside the Grant content) and adopts the
// secret only if it derives to exactly the control_pk the holder already
// has for the named epoch; any mismatch is dropped, never adopted
// (CORD-04 §3). The holder's NIP-44 runs through keyer.
func AdoptControlWrap(ctx context.Context, holder nostr.Keyer, granter nostr.PubKey, wrapB64 string, communityID [32]byte, expectedPK nostr.PubKey) ([32]byte, uint64, error) {
	plain, err := holder.Decrypt(ctx, wrapB64, granter)
	if err != nil {
		return [32]byte{}, 0, fmt.Errorf("%w: %v", ErrControlWrap, err)
	}
	if len(plain) != controlWrapPlaintextSize {
		return [32]byte{}, 0, fmt.Errorf("%w: payload is %d bytes", ErrControlWrap, len(plain))
	}
	epoch := binary.BigEndian.Uint64([]byte(plain[:8]))
	var root [32]byte
	copy(root[:], plain[8:])
	key, err := ckdf.NewGroupKey(LabelControlSigner, root[:], communityID[:], &epoch)
	if err != nil {
		return [32]byte{}, 0, fmt.Errorf("%w: %v", ErrControlWrap, err)
	}
	if key.PublicKey != expectedPK {
		return [32]byte{}, 0, fmt.Errorf("%w: derives to a different control_pk", ErrControlWrap)
	}
	return root, epoch, nil
}
