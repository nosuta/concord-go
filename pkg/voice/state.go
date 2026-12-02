package voice

import (
	"bytes"
	"sort"
	"time"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// Participant is one rendered call participant: a member whose fresh signed
// presence claims an SFU identity (CORD-07 §4).
type Participant struct {
	Author   nostr.PubKey
	Identity string
	Broker   string
	At       wire.Millis
	// Verified is true only when exactly one fresh author claims this
	// identity. A contested claim proves nothing about either author, so all
	// claimants of a duplicated identity render unverified until they age
	// out (CORD-07 §4).
	Verified bool
	// OtherTransport is set for a member in a call this client cannot join
	// (e.g. iroh while we speak only the brokered transport).
	OtherTransport bool
	Transport      string
	Endpoint       string
	Relay          string
}

// Tracker folds presence announcements per Channel: the latest announcement
// per author wins on the millisecond basis, and a joined announcement older
// than StaleAfter stops counting.
//
// A Tracker is not safe for concurrent use; callers serialize access (the
// client holds its session mutex while folding).
type trackerEntry struct {
	presence Presence
	arrived  wire.Millis
}

type Tracker struct {
	authors    map[nostr.PubKey]trackerEntry
	directives map[nostr.PubKey]*directiveState
}

// NewTracker builds an empty presence tracker.
func NewTracker() *Tracker {
	return &Tracker{
		authors:    map[nostr.PubKey]trackerEntry{},
		directives: map[nostr.PubKey]*directiveState{},
	}
}

// Observe folds one announcement, keeping the latest per author. Equal
// millisecond stamps break on the lower rumor id (CORD-02 §4), matching the
// reference client's fold.
func (t *Tracker) Observe(p Presence) { t.ObserveAt(p, p.At) }

// ObserveAt folds one announcement, recording when it ARRIVED. CORD-07 §4
// ages presence from arrival, not from the author's clock, so a member whose
// clock runs behind is not aged out between heartbeats.
func (t *Tracker) ObserveAt(p Presence, arrived wire.Millis) {
	if t.authors == nil {
		t.authors = map[nostr.PubKey]trackerEntry{}
	}
	if existing, ok := t.authors[p.Author]; ok {
		old := existing.presence
		if p.At < old.At {
			return
		}
		if p.At == old.At && bytes.Compare(p.RumorID[:], old.RumorID[:]) >= 0 {
			return
		}
	}
	t.authors[p.Author] = trackerEntry{presence: p, arrived: arrived}
}

// ForAuthor returns the latest announcement for an author, if any.
func (t *Tracker) ForAuthor(author nostr.PubKey) (Presence, bool) {
	entry, ok := t.authors[author]
	return entry.presence, ok
}

// Live returns fresh joined announcements (within StaleAfter of now), sorted
// by author for determinism.
func (t *Tracker) Live(now wire.Millis) []Presence {
	stale := wire.Millis(StaleAfter / time.Millisecond)
	var out []Presence
	for _, entry := range t.authors {
		p := entry.presence
		if !p.Joined() || !freshAt(entry.arrived, now, stale) || !withinSkew(p.At, now) {
			continue
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Author.Hex() < out[j].Author.Hex() })
	return out
}

// Participants renders the fresh joined announcements with identity
// verification applied (CORD-07 §4).
func (t *Tracker) Participants(now wire.Millis) []Participant {
	live := t.Live(now)
	counts := map[string]int{}
	for _, p := range live {
		counts[p.Identity]++
	}
	out := make([]Participant, 0, len(live))
	for _, p := range live {
		out = append(out, Participant{
			Author:         p.Author,
			Identity:       p.Identity,
			Broker:         p.Broker,
			At:             p.At,
			Verified:       counts[p.Identity] == 1,
			OtherTransport: p.OtherTransport(),
			Transport:      p.Transport,
			Endpoint:       p.Endpoint,
			Relay:          p.Relay,
		})
	}
	return out
}

// Brokers returns the distinct canonical broker origins among fresh joined
// announcements, sorted. Pass it to Decide for rendezvous.
func (t *Tracker) Brokers(now wire.Millis) []string {
	seen := map[string]struct{}{}
	var out []string
	for _, p := range t.Live(now) {
		if p.OtherTransport() {
			continue
		}
		if _, ok := seen[p.Broker]; ok {
			continue
		}
		seen[p.Broker] = struct{}{}
		out = append(out, p.Broker)
	}
	sort.Strings(out)
	return out
}

// fresh reports whether an announcement at ms is within stale of now. A
// future timestamp within the same window is clock skew and still counts;
// one further ahead is rejected, so a member cannot pin an identity as
// "claimed" indefinitely with a far-future joined.
func fresh(at, now, stale wire.Millis) bool {
	if at-now > stale {
		return false
	}
	return now-at <= stale
}

// OtherTransport returns the fresh participants the client cannot hear:
// they are still in the call, just on a different transport (CORD-07 §4).
func (t *Tracker) OtherTransport(now wire.Millis) []Participant {
	var out []Participant
	for _, p := range t.Participants(now) {
		if p.OtherTransport {
			out = append(out, p)
		}
	}
	return out
}

// withinSkew drops a presence dated more than 60s ahead of the receiver or
// more than 5 minutes behind it (CORD-07 §4). The latter bound stops a
// replayed old announcement standing in for a live member.
func withinSkew(at, now wire.Millis) bool {
	return at-now <= wire.Millis(time.Minute/time.Millisecond) &&
		now-at <= wire.Millis(5*time.Minute/time.Millisecond)
}

// freshAt ages a presence from when it arrived, not from its claimed time.
func freshAt(arrived, now, stale wire.Millis) bool {
	return now-arrived <= stale && arrived-now <= stale
}
