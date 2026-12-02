package community

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/nosuta/concord-go/pkg/giftwrap"
	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/nostr"
)

// Compaction re-wraps each entity's current Control Plane head into a new
// epoch (CORD-06 §3): the plaintext seals carry the signed editions whole,
// so authors' signatures survive and a fresh joiner verifies them under
// the new epoch's keys.
type Compaction struct {
	// From/To are the old and new epoch Control Plane key views.
	From ControlPlaneView
	To   ControlPlaneView
}

// ControlPlaneView is one epoch's split Control Plane material.
type ControlPlaneView struct {
	Address  nostr.PubKey
	ConvKey  [32]byte
	WriteKey nostr.SecretKey
}

// NewControlPlaneView derives the split view for an epoch from access
// material (CORD-02 §5). The epoch parameter selects the derivation; the
// per-epoch control_pk is recomputed, not the held one.
func NewControlPlaneView(a Access, epoch uint64) (ControlPlaneView, error) {
	prev := a.RootEpoch
	a.RootEpoch = epoch
	// Read key always derives from the community_root at this epoch.
	read, err := derive(LabelControl, a.CommunityRoot, a.Identity.ID, epoch)
	if err != nil {
		return ControlPlaneView{}, err
	}
	view := ControlPlaneView{ConvKey: read.ConvKey}
	if a.ControlRoot != nil {
		signer, err := derive(LabelControlSigner, *a.ControlRoot, a.Identity.ID, epoch)
		if err != nil {
			return ControlPlaneView{}, err
		}
		view.Address = signer.PublicKey
		view.WriteKey = signer.SecretKey
	} else {
		// A read-only member derives the address from the held control_pk's
		// epoch-pair only if it matches; otherwise the view is unreadable.
		return ControlPlaneView{}, ErrControlKey
	}
	a.RootEpoch = prev
	return view, nil
}

// ErrNotControlEdition reports a non-Control edition offered to compaction.
var ErrNotControlEdition = errors.New("community: compaction carries control editions only")

// Compact re-wraps the given opened editions (head state) into the target
// epoch. Each source must have been opened with plaintext seals at the
// FROM epoch; the seal events are carried verbatim so rumor ids and
// signatures survive (CORD-01, CORD-06 §3).
func (c Compaction) Compact(opened []stream.Opened) ([]nostr.Event, error) {
	if len(opened) == 0 {
		return nil, errors.New("community: compaction with no heads")
	}
	wraps := make([]nostr.Event, 0, len(opened))
	for _, o := range opened {
		if o.Seal.Kind != giftwrap.KindSealPlaintext {
			return nil, fmt.Errorf("%w: seal kind %d", ErrNotControlEdition, o.Seal.Kind)
		}
		// The seal's content is the rumor JSON verbatim; verify the rumor
		// id still matches the carried bytes before re-wrapping.
		rumor, err := giftwrap.OpenRumor(o.Seal, c.From.ConvKey)
		if err != nil {
			return nil, fmt.Errorf("community: seal does not open at the from-epoch: %w", err)
		}
		if rumor.ID != o.Rumor.ID {
			return nil, errors.New("community: compacted rumor identity drift")
		}
		w, err := giftwrap.RewrapPlaintext(o.Seal, giftwrap.GroupAdapter(c.To.Address, c.To.WriteKey, c.To.ConvKey))
		if err != nil {
			return nil, err
		}
		wraps = append(wraps, w)
	}
	return wraps, nil
}

// Refounding publication stages, published in this order (CORD-06 §3): the
// base root roll must be confirmed before the compacted Control Plane, which
// precedes any channel rekey, with the Guestbook snapshot last and
// best-effort.
const (
	stageBase = iota
	stageCompaction
	stageChannels
	stageSnapshots
	refoundingStages
)

type RefoundingPublication struct {
	mu        sync.Mutex
	batches   [refoundingStages][]nostr.Event
	confirmed [refoundingStages]int
}

type RefoundingPublishResult struct {
	Complete      bool
	SnapshotError error
}

var ErrRefoundingBusy = errors.New("community: refounding publication already running")

func NewRefoundingPublication(base, compaction, channels, snapshots []nostr.Event) (*RefoundingPublication, error) {
	if len(base) == 0 || len(compaction) == 0 {
		return nil, errors.New("community: refounding requires base wraps and compacted heads")
	}
	p := &RefoundingPublication{}
	for stage, events := range [refoundingStages][]nostr.Event{base, compaction, channels, snapshots} {
		p.batches[stage] = make([]nostr.Event, len(events))
		for i, event := range events {
			if event.Kind != nostr.KindGiftWrap || !event.CheckID() || !event.VerifySignature() {
				return nil, fmt.Errorf("community: invalid refounding wrap at stage %d index %d", stage, i)
			}
			p.batches[stage][i] = copyPublicationEvent(event)
		}
	}
	return p, nil
}

func copyPublicationEvent(event nostr.Event) nostr.Event {
	tags := make(nostr.Tags, len(event.Tags))
	for i, tag := range event.Tags {
		tags[i] = append([]string(nil), tag...)
	}
	event.Tags = tags
	return event
}

func (p *RefoundingPublication) Publish(ctx context.Context, publishConfirmed func(context.Context, nostr.Event) error) (RefoundingPublishResult, error) {
	if p == nil || ctx == nil || publishConfirmed == nil {
		return RefoundingPublishResult{}, errors.New("community: missing refounding publisher or context")
	}
	if !p.mu.TryLock() {
		return RefoundingPublishResult{}, ErrRefoundingBusy
	}
	defer p.mu.Unlock()
	if len(p.batches[0]) == 0 || len(p.batches[1]) == 0 {
		return RefoundingPublishResult{}, errors.New("community: uninitialized refounding publication")
	}
	for stage, events := range p.batches {
		for p.confirmed[stage] < len(events) {
			if err := ctx.Err(); err != nil {
				return RefoundingPublishResult{Complete: stage == stageSnapshots}, err
			}
			i := p.confirmed[stage]
			if err := publishConfirmed(ctx, copyPublicationEvent(events[i])); err != nil {
				err = fmt.Errorf("community: refounding stage %d index %d: %w", stage, i, err)
				if stage == stageSnapshots {
					return RefoundingPublishResult{Complete: true, SnapshotError: err}, nil
				}
				return RefoundingPublishResult{}, err
			}
			p.confirmed[stage]++
		}
	}
	return RefoundingPublishResult{Complete: true}, nil
}
