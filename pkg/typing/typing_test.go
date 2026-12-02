package typing_test

import (
	"errors"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/typing"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

func TestRumorAndParseRoundTrip(t *testing.T) {
	author := nostr.PubKey{0x01}
	channelID := [32]byte{0x02}
	now := time.Unix(1_700_000_000, 500_000_000)
	at := wire.Millis(now.UnixMilli())

	rumor, err := typing.Rumor(author, channelID, 7, at)
	if err != nil {
		t.Fatalf("rumor: %v", err)
	}
	if rumor.Kind != typing.KindTyping {
		t.Fatalf("kind = %d, want %d", rumor.Kind, typing.KindTyping)
	}
	if rumor.Content != "" {
		t.Fatalf("content = %q, want empty", rumor.Content)
	}
	if !rumor.CheckID() {
		t.Fatal("rumor id does not match its content")
	}

	ind, err := typing.Parse(rumor, now)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if ind.Author != author || ind.Channel != channelID || ind.Epoch != 7 || ind.At != at {
		t.Fatalf("indicator = %+v", ind)
	}
	if ind.Until != at+wire.Millis(typing.Window/time.Millisecond) {
		t.Fatalf("until = %d, want at+window", ind.Until)
	}
}

func TestParseRejectsMalformed(t *testing.T) {
	author := nostr.PubKey{0x01}
	channelID := [32]byte{0x02}
	now := time.Unix(1_700_000_000, 0)
	at := wire.Millis(now.UnixMilli())

	base, _ := typing.Rumor(author, channelID, 0, at)

	withTag := func(tag nostr.Tag) nostr.Event {
		evt := base
		evt.Tags = append(nostr.Tags{}, base.Tags...)
		evt.Tags = append(evt.Tags, tag)
		evt.ID = evt.GetID()
		return evt
	}

	cases := map[string]nostr.Event{
		"wrong kind":    {Kind: 9, Content: "", Tags: base.Tags},
		"nonempty body": {Kind: typing.KindTyping, Content: "typing", Tags: base.Tags},
		"duplicate tag": withTag(nostr.Tag{"channel", "00"}),
	}
	for name, evt := range cases {
		if _, err := typing.Parse(evt, now); !errors.Is(err, typing.ErrTyping) {
			t.Errorf("%s: err = %v, want ErrTyping", name, err)
		}
	}
}

func TestParseRejectsStaleAndFuture(t *testing.T) {
	author := nostr.PubKey{0x01}
	channelID := [32]byte{0x02}
	now := time.Unix(1_700_000_000, 0)

	stale := wire.Millis(now.Add(-typing.Window - time.Second).UnixMilli())
	staleRumor, _ := typing.Rumor(author, channelID, 0, stale)
	if _, err := typing.Parse(staleRumor, now); !errors.Is(err, typing.ErrTyping) {
		t.Fatalf("stale err = %v, want ErrTyping", err)
	}

	future := wire.Millis(now.Add(typing.Window + time.Second).UnixMilli())
	futureRumor, _ := typing.Rumor(author, channelID, 0, future)
	if _, err := typing.Parse(futureRumor, now); !errors.Is(err, typing.ErrTyping) {
		t.Fatalf("future err = %v, want ErrTyping", err)
	}
}
