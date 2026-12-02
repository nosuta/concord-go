package voice

import (
	"encoding/hex"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

func TestPresenceRumorRoundTrip(t *testing.T) {
	author := nostr.Generate().Public()
	var channel [32]byte
	channel[0] = 0xab
	at := wire.Millis(1_700_000_000_123)

	rumor, err := PresenceRumor(author, channel, 2, VerbJoined, "sfu-identity", "https://Broker.Example/", at)
	if err != nil {
		t.Fatal(err)
	}
	if rumor.Kind != KindPresence {
		t.Fatalf("kind = %d, want %d", rumor.Kind, KindPresence)
	}
	if rumor.Content != VerbJoined {
		t.Fatalf("content = %q", rumor.Content)
	}
	if !rumor.CheckID() {
		t.Fatal("rumor id invalid")
	}

	got, err := ParsePresence(rumor)
	if err != nil {
		t.Fatal(err)
	}
	if got.Channel != channel || got.Epoch != 2 || got.Author != author {
		t.Fatalf("binding mismatch: %+v", got)
	}
	if got.Identity != "sfu-identity" || got.Broker != "https://broker.example" {
		t.Fatalf("joined fields = %q / %q", got.Identity, got.Broker)
	}
	if got.At != at {
		t.Fatalf("ms = %d, want %d", got.At, at)
	}
	if !got.Joined() {
		t.Fatal("Joined() should be true")
	}
}

func TestPresenceLeftOmitsPayload(t *testing.T) {
	author := nostr.Generate().Public()
	var channel [32]byte
	rumor, err := PresenceRumor(author, channel, 0, VerbLeft, "", "", wire.Millis(10_000))
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParsePresence(rumor)
	if err != nil {
		t.Fatal(err)
	}
	if got.Joined() || got.Identity != "" || got.Broker != "" {
		t.Fatalf("left presence = %+v", got)
	}

	// A left verb must not carry identity or broker.
	if _, err := PresenceRumor(author, channel, 0, VerbLeft, "x", "", 1); err == nil {
		t.Fatal("left with identity should fail to build")
	}
}

func TestPresenceValidation(t *testing.T) {
	author := nostr.Generate().Public()
	var channel [32]byte
	at := wire.Millis(1_700_000_000_000)

	base, err := PresenceRumor(author, channel, 1, VerbJoined, "id", "https://b.example", at)
	if err != nil {
		t.Fatal(err)
	}

	badKind := base
	badKind.Kind = 9
	if _, err := ParsePresence(badKind); err == nil {
		t.Fatal("wrong kind should fail")
	}

	badVerb := base
	badVerb.Content = "here"
	if _, err := ParsePresence(badVerb); err == nil {
		t.Fatal("unknown verb should fail")
	}

	badBroker := base
	for i := range badBroker.Tags {
		if badBroker.Tags[i][0] == "broker" {
			badBroker.Tags[i][1] = "not-a-url"
		}
	}
	if _, err := ParsePresence(badBroker); err == nil {
		t.Fatal("invalid broker origin should fail")
	}

	if _, err := ParsePresence(nostr.Event{Kind: KindPresence, Content: VerbJoined}); err == nil {
		t.Fatal("missing tags should fail")
	}
}

func TestPresenceTimingConstants(t *testing.T) {
	if Heartbeat != 30*time.Second {
		t.Fatalf("Heartbeat = %s", Heartbeat)
	}
	if StaleAfter != 90*time.Second {
		t.Fatalf("StaleAfter = %s", StaleAfter)
	}
}

func TestIrohPresenceIsNotDropped(t *testing.T) {
	author := nostr.Generate().Public()
	var channel [32]byte
	channel[0] = 0xab
	rumor := nostr.Event{
		Kind: KindPresence, PubKey: author, Content: VerbJoined,
		CreatedAt: nostr.Timestamp(1_700_000_000),
		Tags: nostr.Tags{
			{"channel", hex.EncodeToString(channel[:])},
			{"epoch", "0"},
			{"transport", "iroh"},
			{"endpoint", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"},
			{"relay", "https://euc1-1.relay.n0.iroh.link"},
			{"ms", "123"},
		},
	}
	rumor.ID = rumor.GetID()
	p, err := ParsePresence(rumor)
	if err != nil {
		t.Fatalf("iroh presence dropped: %v", err)
	}
	if p.Transport != TransportIroh || !p.OtherTransport() || p.Endpoint == "" || p.Relay == "" {
		t.Errorf("parsed iroh presence = %+v", p)
	}
	tr := NewTracker()
	tr.ObserveAt(p, p.At)
	parts := tr.Participants(p.At)
	if len(parts) != 1 || !parts[0].OtherTransport {
		t.Errorf("participants = %+v, want one other-transport member", parts)
	}
	if others := tr.OtherTransport(p.At); len(others) != 1 {
		t.Errorf("other transports = %+v", others)
	}
	// An iroh `joined` without an endpoint is malformed.
	rumor.Tags = rumor.Tags[:4]
	rumor.ID = rumor.GetID()
	if _, err := ParsePresence(rumor); err == nil {
		t.Error("endpoint-less iroh presence accepted")
	}
}
