package voice

import (
	"time"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// DirectiveAuthority judges whether an actor may order a target around in a
// call. The client implements it from the folded Roster (§7: the bit is held
// server-wide and the signer strictly outranks the target).
type DirectiveAuthority interface {
	CanModerate(actor, target nostr.PubKey, bit uint64) bool
}

// directiveState is the newest decision of each pair for one target. CORD-07
// §7: per pair the newest by time to the millisecond decides, and a tie keeps
// them muted or deafened so disagreeing moderators still agree on a client.
type directiveState struct {
	muteAt     wire.Millis
	muted      bool
	deafAt     wire.Millis
	deafened   bool
	moveAt     wire.Millis
	moveTo     *[32]byte
	disconnect bool
}

// ObserveDirective judges one directive on arrival and, if it stands,
// updates the target's call state. A directive is ignored when it predates
// the target's current stay by more than 10 seconds (an old signed order
// re-wrapped into a later call), when it falls outside the presence skew
// window, or when its signer lacks the pair's bit / does not outrank the
// target.
func (t *Tracker) ObserveDirective(d Directive, now wire.Millis, auth DirectiveAuthority) {
	if d.Bit() == 0 {
		return
	}
	if d.At-now > wire.Millis(time.Minute/time.Millisecond) ||
		now-d.At > wire.Millis(5*time.Minute/time.Millisecond) {
		return
	}
	stay, ok := t.stayStart(d.Target, now)
	if !ok || d.At < stay-wire.Millis(10*time.Second/time.Millisecond) {
		return
	}
	if auth == nil || !auth.CanModerate(d.Author, d.Target, d.Bit()) {
		return
	}
	state := t.directives[d.Target]
	if state == nil {
		state = &directiveState{}
		t.directives[d.Target] = state
	}
	switch d.Verb {
	case VerbMute, VerbUnmute:
		if d.At > state.muteAt || (d.At == state.muteAt && d.Verb == VerbMute && !state.muted) {
			state.muteAt, state.muted = d.At, d.Verb == VerbMute
		}
	case VerbDeafen, VerbUndeafen:
		if d.At > state.deafAt || (d.At == state.deafAt && d.Verb == VerbDeafen && !state.deafened) {
			state.deafAt, state.deafened = d.At, d.Verb == VerbDeafen
		}
	case VerbMove, VerbDisconnect:
		if d.At > state.moveAt || (d.At == state.moveAt && d.Verb == VerbDisconnect && !state.disconnect) {
			state.moveAt = d.At
			state.moveTo, state.disconnect = d.To, d.Verb == VerbDisconnect
		}
	}
}

// stayStart returns when the target's current call stay began: the earlier
// of their joined's own time and when this receiver first heard it (§7).
func (t *Tracker) stayStart(target nostr.PubKey, now wire.Millis) (wire.Millis, bool) {
	entry, ok := t.authors[target]
	if !ok || !entry.presence.Joined() || !freshAt(entry.arrived, now, wire.Millis(StaleAfter/time.Millisecond)) {
		return 0, false
	}
	if entry.presence.At < entry.arrived {
		return entry.presence.At, true
	}
	return entry.arrived, true
}

// DirectiveFor returns the standing orders for a target in this call.
func (t *Tracker) DirectiveFor(target nostr.PubKey) (muted, deafened bool, moveTo *[32]byte, disconnect bool) {
	state := t.directives[target]
	if state == nil {
		return false, false, nil, false
	}
	// A deafened member is muted too (CORD-07 §7): their client stops
	// sending, and every receiver silences them.
	return state.muted || state.deafened, state.deafened, state.moveTo, state.disconnect
}
