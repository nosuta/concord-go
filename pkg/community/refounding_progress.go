package community

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nosuta/nostr"
)

// refoundingProgressVersion guards the persisted checkpoint format.
const refoundingProgressVersion = 1

// ErrRefoundingProgress reports a checkpoint that cannot be restored.
var ErrRefoundingProgress = errors.New("community: invalid refounding checkpoint")

// RefoundingProgress is a durable checkpoint of a resumable Refounding
// publication (CORD-06 §3: "resumable, not atomic"). The batches carry the
// exact assembled wraps, so restoring and resuming re-publishes the same
// signed events; Confirmed records how many wraps per stage a relay has
// acknowledged, in stage order (base, compaction, channels, snapshots). It
// is JSON-serializable so it survives a process restart.
type RefoundingProgress struct {
	Version    int           `json:"version"`
	Base       []nostr.Event `json:"base"`
	Compaction []nostr.Event `json:"compaction"`
	Channels   []nostr.Event `json:"channels,omitempty"`
	Snapshots  []nostr.Event `json:"snapshots,omitempty"`
	Confirmed  [4]int        `json:"confirmed"`
}

// Progress returns a deep, persistable checkpoint of the publication. It
// blocks while a Publish is in flight.
func (p *RefoundingPublication) Progress() (RefoundingProgress, error) {
	if p == nil {
		return RefoundingProgress{}, fmt.Errorf("%w: nil publication", ErrRefoundingProgress)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	progress := RefoundingProgress{
		Version:    refoundingProgressVersion,
		Base:       deepCopyEvents(p.batches[stageBase]),
		Compaction: deepCopyEvents(p.batches[stageCompaction]),
		Channels:   deepCopyEvents(p.batches[stageChannels]),
		Snapshots:  deepCopyEvents(p.batches[stageSnapshots]),
	}
	for stage := range p.confirmed {
		progress.Confirmed[stage] = p.confirmed[stage]
	}
	return progress, nil
}

// deepCopyEvents clones a batch so a caller's checkpoint never aliases the
// publication's retained wraps.
func deepCopyEvents(events []nostr.Event) []nostr.Event {
	out := make([]nostr.Event, len(events))
	for i, event := range events {
		out[i] = copyPublicationEvent(event)
	}
	return out
}

// NewRefoundingPublicationFromProgress restores a checkpoint, re-validating
// every retained wrap and the per-stage confirmation counts. A checkpoint
// with an unknown version, a confirmed count beyond its batch, or a later
// stage confirmed before an earlier stage completed is refused.
func NewRefoundingPublicationFromProgress(progress RefoundingProgress) (*RefoundingPublication, error) {
	if progress.Version != refoundingProgressVersion {
		return nil, fmt.Errorf("%w: unsupported version %d", ErrRefoundingProgress, progress.Version)
	}
	p, err := NewRefoundingPublication(progress.Base, progress.Compaction, progress.Channels, progress.Snapshots)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRefoundingProgress, err)
	}
	for stage := range p.batches {
		confirmed := progress.Confirmed[stage]
		if confirmed < 0 || confirmed > len(p.batches[stage]) {
			return nil, fmt.Errorf("%w: stage %d confirmed %d of %d", ErrRefoundingProgress, stage, confirmed, len(p.batches[stage]))
		}
		p.confirmed[stage] = confirmed
	}
	for stage := 1; stage < refoundingStages; stage++ {
		if p.confirmed[stage] > 0 && p.confirmed[stage-1] < len(p.batches[stage-1]) {
			return nil, fmt.Errorf("%w: stage %d confirmed before stage %d completed", ErrRefoundingProgress, stage, stage-1)
		}
	}
	return p, nil
}

// EncodeRefoundingProgress serializes a checkpoint to JSON, stamping the
// current format version.
func EncodeRefoundingProgress(progress RefoundingProgress) ([]byte, error) {
	progress.Version = refoundingProgressVersion
	data, err := json.Marshal(progress)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRefoundingProgress, err)
	}
	return data, nil
}

// DecodeRefoundingProgress parses a checkpoint; the version is checked when
// it is restored with NewRefoundingPublicationFromProgress.
func DecodeRefoundingProgress(data []byte) (RefoundingProgress, error) {
	var progress RefoundingProgress
	if err := json.Unmarshal(data, &progress); err != nil {
		return RefoundingProgress{}, fmt.Errorf("%w: %v", ErrRefoundingProgress, err)
	}
	return progress, nil
}
