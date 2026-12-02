package client

import (
	"context"
	"errors"
	"fmt"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/nostr"
)

var (
	// ErrBundleAnchor reports a bundle whose delivered keys cannot open the
	// Community's genesis metadata (CORD-05 §1). On a rotated plane the anchor
	// is the compaction pair: a Community-bound metadata head plus at least one
	// owner-signed edition. The join is deferred, never admitted on an absent or
	// unreachable plane.
	ErrBundleAnchor = errors.New("client: invite bundle does not open the community genesis")
	// ErrBundleBase reports a bundle for a Community this client already holds
	// whose community_root, control_pk or root_epoch would move the held base
	// (CORD-05 §1). The base advances only through a CORD-06 rotation.
	ErrBundleBase = errors.New("client: invite bundle would move a held community's base")
)

// maxAnchorWraps bounds one anchor read so a hostile relay cannot stream an
// unbounded number of wraps through the join gate.
const maxAnchorWraps = 2048

// sameBundleBase reports whether a bundle's base material is the one the client
// already holds. A held Community accepts only gap-filling channel keys.
func sameBundleBase(held, fromBundle community.Access) bool {
	return held.CommunityRoot == fromBundle.CommunityRoot &&
		held.RootEpoch == fromBundle.RootEpoch &&
		held.ControlPK == fromBundle.ControlPK &&
		held.Legacy == fromBundle.Legacy
}

// verifyBundleAnchor enforces CORD-05 §1's genesis anchor: before a join is
// persisted, the owner's genesis metadata edition (epoch 0) or the rotated
// compaction pair (epoch > 0) must open under the delivered keys. A forged root
// opens none of them, and an unreachable plane yields no verdict, so the join
// defers rather than admitting the bundle.
func (c *Client) verifyBundleAnchor(ctx context.Context, b invite.Bundle, access community.Access) error {
	if c.cfg.Pool == nil {
		return ErrNoPool
	}
	relays := mergeRelays(b.Relays, b.Hints, c.cfg.Relays)
	if len(relays) == 0 {
		return fmt.Errorf("%w: no relays", ErrBundleAnchor)
	}
	var (
		keys community.PlaneKeys
		err  error
	)
	if access.Legacy {
		keys, err = community.LegacyControlKeys(access)
	} else {
		keys, err = community.ControlKeys(access)
	}
	if err != nil {
		return fmt.Errorf("%w: %v", ErrBundleAnchor, err)
	}
	filter := nostr.Filter{
		Kinds:   []nostr.Kind{nostr.KindGiftWrap},
		Authors: []nostr.PubKey{keys.Address},
		Limit:   maxAnchorWraps,
	}
	read := keys.ReadView()
	seen := 0
	metadata := false
	ownerSigned := false
	genesis := false
	for relayed := range c.cfg.Pool.FetchMany(ctx, relays, filter, nostr.SubscriptionOptions{}) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if seen++; seen > maxAnchorWraps {
			break
		}
		evt := relayed.Event
		if evt.Kind != nostr.KindGiftWrap || evt.PubKey != keys.Address {
			continue
		}
		if !evt.CheckID() || !evt.VerifySignature() {
			continue
		}
		opened, err := stream.OpenEvent(evt, read)
		if err != nil {
			continue
		}
		if !opened.Rumor.CheckID() {
			continue
		}
		edition, _, err := community.VerifyEdition(opened.Rumor)
		if err != nil {
			continue
		}
		if edition.VSK == community.VSKMetadata && edition.EID == access.Identity.ID {
			metadata = true
			if access.RootEpoch == 0 && edition.Version == 1 && edition.Prev == nil &&
				opened.Rumor.PubKey == access.Identity.Owner {
				genesis = true
			}
		}
		if opened.Rumor.PubKey == access.Identity.Owner {
			ownerSigned = true
		}
	}
	if access.RootEpoch == 0 {
		if !genesis {
			return fmt.Errorf("%w: no genesis edition (legacy=%v epoch=0 wraps=%d metadata=%v ownerSigned=%v control=%x relays=%v hints=%v)",
				ErrBundleAnchor, access.Legacy, seen, metadata, ownerSigned, keys.Address, b.Relays, b.Hints)
		}
		return nil
	}
	if metadata && ownerSigned {
		return nil
	}
	return fmt.Errorf("%w: no compaction pair (legacy=%v epoch=%d wraps=%d metadata=%v ownerSigned=%v control=%x relays=%v hints=%v)",
		ErrBundleAnchor, access.Legacy, access.RootEpoch, seen, metadata, ownerSigned, keys.Address, b.Relays, b.Hints)
}

// mergeVendedChannels fills the gaps a bundle is allowed to fill for a held
// Community (CORD-05 §1): channel keys the member lacks, including a newer
// private epoch, while an older or equal entry never replaces held material.
func mergeVendedChannels(held []community.Channel, heldNames map[[32]byte]string, vended []community.Channel, vendedNames map[[32]byte]string) ([]community.Channel, map[[32]byte]string) {
	out := append([]community.Channel(nil), held...)
	index := make(map[[32]byte]int, len(out))
	for i, ch := range out {
		index[ch.ID] = i
	}
	for _, ch := range vended {
		if i, ok := index[ch.ID]; ok {
			if ch.Key != nil && ch.Epoch > out[i].Epoch {
				out[i] = ch
			}
			continue
		}
		index[ch.ID] = len(out)
		out = append(out, ch)
	}
	names := make(map[[32]byte]string, len(heldNames)+len(vendedNames))
	for id, name := range heldNames {
		names[id] = name
	}
	for id, name := range vendedNames {
		if names[id] == "" {
			names[id] = name
		}
	}
	return out, names
}
