package voice

import (
	"testing"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

type permitAll struct{}

func (permitAll) CanModerate(nostr.PubKey, nostr.PubKey, uint64) bool { return true }

type denyAll struct{}

func (denyAll) CanModerate(nostr.PubKey, nostr.PubKey, uint64) bool { return false }

func TestDirectiveParse(t *testing.T) {
	owner, target := nostr.Generate().Public(), nostr.Generate().Public()
	var channel, to [32]byte
	channel[0], to[0] = 0xaa, 0xbb
	at := wire.Millis(1_700_000_000_123)
	rumor, err := DirectiveRumor(owner, channel, 2, target, VerbMove, &to, at)
	if err != nil {
		t.Fatal(err)
	}
	d, err := ParseDirective(rumor)
	if err != nil || d.Verb != VerbMove || d.To == nil || *d.To != to || d.Target != target || d.At != at {
		t.Fatalf("parsed = %+v, err %v", d, err)
	}
	if d.Bit() != 1<<25 {
		t.Errorf("move bit = %b, want MOVE_MEMBERS", d.Bit())
	}
	// A move without `to` is dropped.
	rumor.Tags = rumor.Tags[:4]
	rumor.ID = rumor.GetID()
	if _, err := ParseDirective(rumor); err == nil {
		t.Error("move without destination accepted")
	}
	// Duplicate p / unknown verb are dropped.
	rumor, _ = DirectiveRumor(owner, channel, 2, target, VerbMute, nil, at)
	rumor.Tags = append(rumor.Tags, nostr.Tag{"p", target.Hex()})
	rumor.ID = rumor.GetID()
	if _, err := ParseDirective(rumor); err == nil {
		t.Error("duplicate p accepted")
	}
	rumor, _ = DirectiveRumor(owner, channel, 2, target, "banish", nil, at)
	if _, err := ParseDirective(rumor); err == nil {
		t.Error("unknown verb accepted")
	}
}

func TestDirectiveJudgment(t *testing.T) {
	author, target := nostr.Generate().Public(), nostr.Generate().Public()
	var channel [32]byte
	now := wire.Millis(1_700_000_000_000)
	tr := NewTracker()
	// The target must be in the call: its stay begins at the joined.
	tr.ObserveAt(Presence{
		Author: target, Channel: channel, Verb: VerbJoined, Identity: "id", Broker: "https://b.example",
		At: now - 5_000,
	}, now-5_000)
	mk := func(verb string, at wire.Millis) Directive {
		rumor, err := DirectiveRumor(author, channel, 0, target, verb, nil, at)
		if err != nil {
			t.Fatal(err)
		}
		d, err := ParseDirective(rumor)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}

	tr.ObserveDirective(mk(VerbMute, now), now, permitAll{})
	muted, deafened, _, _ := tr.DirectiveFor(target)
	if !muted || deafened {
		t.Errorf("after mute: %v/%v", muted, deafened)
	}
	// A newer unmute lifts it; an older order cannot reinstate it.
	tr.ObserveDirective(mk(VerbUnmute, now+1), now+1, permitAll{})
	tr.ObserveDirective(mk(VerbMute, now-1), now, permitAll{})
	muted, _, _, _ = tr.DirectiveFor(target)
	if muted {
		t.Error("older mute overrode a newer unmute")
	}
	// A tie keeps them muted.
	tr.ObserveDirective(mk(VerbMute, now+1), now+1, permitAll{})
	muted, _, _, _ = tr.DirectiveFor(target)
	if !muted {
		t.Error("tie did not keep the member muted")
	}

	// An order predating the stay by more than 10s is ignored.
	tr2 := NewTracker()
	tr2.ObserveAt(Presence{Author: target, Channel: channel, Verb: VerbJoined, Identity: "id", Broker: "https://b.example", At: now - 5_000}, now-5_000)
	tr2.ObserveDirective(mk(VerbMute, now-16_000), now, permitAll{})
	if muted, _, _, _ := tr2.DirectiveFor(target); muted {
		t.Error("stale pre-stay directive applied")
	}
	// Unauthorized orders are ignored.
	tr2.ObserveDirective(mk(VerbDeafen, now), now, denyAll{})
	if _, deafened, _, _ := tr2.DirectiveFor(target); deafened {
		t.Error("unauthorized directive applied")
	}
	// Deafen implies muted on the rendered state.
	tr2.ObserveDirective(mk(VerbDeafen, now), now, permitAll{})
	if muted, deafened, _, _ := tr2.DirectiveFor(target); !muted || !deafened {
		t.Errorf("deafen state = %v/%v, want both", muted, deafened)
	}
}
