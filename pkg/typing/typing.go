// Package typing implements Concord channel typing indicators (CORD-02
// Appendix B): a kind-23311 rumor with empty content and the channel/epoch/ms
// binding tags, sealed with the channel's stream key and published as an
// ephemeral wrap (kind 21059). Relays never store any layer, so the event's
// mere existence is the signal and it lives only as long as Window.
//
// This mirrors Armada's `useTyping` (src/concord/hooks/useTyping.ts), the
// reference Concord client. It is deliberately not Vector's kind-30078 draft:
// that shape is Vector's own NIP-17 DM indicator (content "typing", a `d` tag,
// a NIP-40 expiration), a different wire format this channel path does not
// speak. The one rule both share is that the indicator is never a message.
//
// The package is pure and I/O-free: it builds and validates rumors, leaving
// sealing, wrapping, and folding to callers.
package typing

import (
	"encoding/hex"
	"errors"
	"time"

	"github.com/nosuta/concord-go/pkg/ephemeral"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

const (
	// KindTyping is the ephemeral Chat Plane typing rumor kind (CORD-02
	// Appendix B, same number Armada uses for channels and DMs).
	KindTyping nostr.Kind = 23311
	// Window is how long a typing signal is considered live. A receiver shows
	// the indicator for at most this long after the signal's send time.
	Window = 8 * time.Second
	// Throttle is the minimum gap between published signals; one every 4s
	// keeps an 8s window alive.
	Throttle = 4 * time.Second
)

// ErrTyping reports a malformed typing indicator.
var ErrTyping = errors.New("typing: malformed typing indicator")

// Indicator is one parsed typing announcement, bound to the Channel whose key
// opened its wrap.
type Indicator struct {
	Channel [32]byte
	Epoch   uint64
	Author  nostr.PubKey
	At      wire.Millis
	// Until is At + Window, in unix milliseconds: the instant the indicator
	// stops being live.
	Until wire.Millis
}

// Rumor builds the unsigned typing rumor for a Channel. The content is empty
// on purpose (the event's existence is the signal) and it carries no NIP-40
// expiration; the caller seals it and publishes it as an ephemeral wrap.
func Rumor(author nostr.PubKey, channelID [32]byte, epoch uint64, at wire.Millis) (nostr.Event, error) {
	if at < 0 {
		return nostr.Event{}, ErrTyping
	}
	rumor := nostr.Event{
		Kind:      KindTyping,
		PubKey:    author,
		CreatedAt: nostr.Timestamp(at / 1000),
		Content:   "",
		Tags: nostr.Tags{
			{"channel", hex.EncodeToString(channelID[:])},
			{"epoch", wire.TagNumber(epoch)},
			wire.MS(at),
		},
	}
	rumor.ID = rumor.GetID()
	return rumor, nil
}

// Parse validates and decodes a typing rumor. It enforces the empty content,
// the channel/epoch/ms binding tags, and that the send time is within Window
// of now (either side, bounding a hostile far-future `ms`). The caller must
// still confirm the returned Channel/Epoch match the channel whose key opened
// the wrap (CORD-03 §3).
func Parse(rumor nostr.Event, now time.Time) (Indicator, error) {
	if rumor.Kind != KindTyping || rumor.Content != "" {
		return Indicator{}, ErrTyping
	}
	ind := Indicator{Author: rumor.PubKey}
	seenChannel, seenEpoch, seenMS := false, false, false
	for _, tag := range rumor.Tags {
		if len(tag) < 2 {
			return Indicator{}, ErrTyping
		}
		switch tag[0] {
		case "channel":
			if seenChannel {
				return Indicator{}, ErrTyping
			}
			raw, err := hex.DecodeString(tag[1])
			if err != nil || len(raw) != 32 {
				return Indicator{}, ErrTyping
			}
			copy(ind.Channel[:], raw)
			seenChannel = true
		case "epoch":
			if seenEpoch {
				return Indicator{}, ErrTyping
			}
			n, err := wire.ParseTagNumber(tag[1])
			if err != nil {
				return Indicator{}, ErrTyping
			}
			ind.Epoch = n
			seenEpoch = true
		case "ms":
			if seenMS {
				return Indicator{}, ErrTyping
			}
			seenMS = true
		}
	}
	if !seenChannel || !seenEpoch || !seenMS {
		return Indicator{}, ErrTyping
	}
	at, err := wire.ParseMS(rumor)
	if err != nil {
		return Indicator{}, ErrTyping
	}
	ind.At = at
	window := int64(Window / time.Millisecond)
	nowMS := now.UnixMilli()
	if int64(at) < nowMS-window || int64(at) > nowMS+window {
		return Indicator{}, ErrTyping
	}
	ind.Until = at + wire.Millis(window)
	return ind, nil
}

// ExpiryFor returns the NIP-40 deadline for the outer ephemeral wrap of an
// indicator created at at. The wrap is kind 21059, which relays must not
// store; the deadline is belt-and-braces so a relay that ignores that rule
// still purges it. The rumor itself carries no expiration.
func ExpiryFor(at wire.Millis) (nostr.Timestamp, error) {
	return ephemeral.Expiry(nostr.Timestamp(at/1000), Window)
}
