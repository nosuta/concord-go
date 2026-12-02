package voice

import (
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

func TestTrackerLatestWinsPerAuthor(t *testing.T) {
	a := nostr.Generate().Public()
	var channel [32]byte
	tr := NewTracker()
	tr.Observe(Presence{Author: a, Channel: channel, Verb: VerbJoined, Identity: "id1", Broker: "https://a.example", At: 1000})
	tr.Observe(Presence{Author: a, Channel: channel, Verb: VerbLeft, At: 2000})

	if live := tr.Live(2000); len(live) != 0 {
		t.Fatalf("left should supersede joined, got %+v", live)
	}
	// An out-of-order older event must not resurrect the author.
	tr.Observe(Presence{Author: a, Channel: channel, Verb: VerbJoined, Identity: "id1", Broker: "https://a.example", At: 1500})
	if got, _ := tr.ForAuthor(a); got.Verb != VerbLeft {
		t.Fatalf("older joined resurrected: %+v", got)
	}
}

func TestTrackerStaleness(t *testing.T) {
	a := nostr.Generate().Public()
	var channel [32]byte
	tr := NewTracker()
	// Arrival time, not the author's claim, drives staleness (CORD-07 §4).
	tr.ObserveAt(Presence{Author: a, Channel: channel, Verb: VerbJoined, Identity: "id", Broker: "https://a.example", At: 1_000_000}, 1_000_000)

	staleMS := wire.Millis(StaleAfter / time.Millisecond)
	if live := tr.Live(1_000_000 + staleMS); len(live) != 1 {
		t.Fatalf("exactly stale should still count, got %d", len(live))
	}
	if live := tr.Live(1_000_000 + staleMS + 1); len(live) != 0 {
		t.Fatalf("past stale should drop, got %d", len(live))
	}
}

func TestTrackerFutureBound(t *testing.T) {
	a := nostr.Generate().Public()
	var channel [32]byte
	// CORD-07 §4: up to 60s of future skew is tolerated; beyond it a
	// presence could outlast its author's next `left`.
	staleMS := wire.Millis(60_000)

	// Small clock skew counts.
	tr := NewTracker()
	tr.Observe(Presence{Author: a, Channel: channel, Verb: VerbJoined, Identity: "id", Broker: "https://a.example", At: 1_000_000 + staleMS - 1})
	if live := tr.Live(1_000_000); len(live) != 1 {
		t.Fatalf("skewed announcement should count, got %d", len(live))
	}

	// A far-future joined must not pin the identity as claimed.
	far := NewTracker()
	far.Observe(Presence{Author: a, Channel: channel, Verb: VerbJoined, Identity: "id", Broker: "https://a.example", At: 1_000_000 + staleMS + 1})
	if live := far.Live(1_000_000); len(live) != 0 {
		t.Fatalf("far-future announcement should be rejected, got %d", len(live))
	}
}

func TestTrackerIdentityConflict(t *testing.T) {
	a := nostr.Generate().Public()
	b := nostr.Generate().Public()
	c := nostr.Generate().Public()
	var channel [32]byte

	tr := NewTracker()
	tr.Observe(Presence{Author: a, Channel: channel, Verb: VerbJoined, Identity: "dup", Broker: "https://a.example", At: 1000})
	tr.Observe(Presence{Author: b, Channel: channel, Verb: VerbJoined, Identity: "dup", Broker: "https://a.example", At: 1001})
	tr.Observe(Presence{Author: c, Channel: channel, Verb: VerbJoined, Identity: "solo", Broker: "https://a.example", At: 1002})

	parts := tr.Participants(1002)
	if len(parts) != 3 {
		t.Fatalf("participants = %d, want 3", len(parts))
	}
	for _, p := range parts {
		switch p.Identity {
		case "dup":
			if p.Verified {
				t.Fatalf("contested identity must be unverified: %+v", p)
			}
		case "solo":
			if !p.Verified {
				t.Fatalf("solo identity must be verified: %+v", p)
			}
		}
	}

	brokers := tr.Brokers(1002)
	if len(brokers) != 1 || brokers[0] != "https://a.example" {
		t.Fatalf("brokers = %v", brokers)
	}
}

func TestTrackerEqualMsRumorTiebreak(t *testing.T) {
	a := nostr.Generate().Public()
	var channel [32]byte
	low := nostr.ID{0x01}
	high := nostr.ID{0xff}

	// Lower rumor id wins at equal ms, regardless of arrival order.
	tr := NewTracker()
	tr.Observe(Presence{Author: a, Channel: channel, Verb: VerbJoined, Identity: "hi", Broker: "https://a.example", At: 5000, RumorID: high})
	tr.Observe(Presence{Author: a, Channel: channel, Verb: VerbJoined, Identity: "lo", Broker: "https://a.example", At: 5000, RumorID: low})
	if got, _ := tr.ForAuthor(a); got.Identity != "lo" {
		t.Fatalf("lower id did not win: %+v", got)
	}
	tr.Observe(Presence{Author: a, Channel: channel, Verb: VerbJoined, Identity: "hi2", Broker: "https://a.example", At: 5000, RumorID: high})
	if got, _ := tr.ForAuthor(a); got.Identity != "lo" {
		t.Fatalf("higher id replaced the winner: %+v", got)
	}
}
