package voice

import (
	"encoding/hex"
	"errors"
	"time"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// KindPresence is the CORD-07 §4 voice presence rumor kind, carried on the
// Chat Plane in an ephemeral wrap (21059).
const KindPresence nostr.Kind = 23313

// Presence verbs. They are past-tense on purpose: they describe a call, never
// membership (CORD-02 §5's Guestbook owns that).
const (
	VerbJoined = "joined"
	VerbLeft   = "left"
	// TransportIroh is CORD-07 §8's peer-to-peer transport name.
	TransportIroh = "iroh"
)

// Presence timing rules (CORD-07 §4).
const (
	// Heartbeat is how often a joined participant re-announces.
	Heartbeat = 30 * time.Second
	// StaleAfter is when a joined announcement stops counting as present.
	StaleAfter = 90 * time.Second
)

var (
	// ErrPresence reports a malformed presence rumor.
	ErrPresence = errors.New("voice: malformed presence rumor")
	// ErrPresenceVerb reports an unknown joined/left verb.
	ErrPresenceVerb = errors.New("voice: unknown presence verb")
)

// Presence is one parsed CORD-07 §4 presence announcement. Identity and
// Broker are set for a joined verb and empty for left.
type Presence struct {
	Channel  [32]byte
	Epoch    uint64
	Author   nostr.PubKey
	Verb     string
	Identity string
	Broker   string
	// Transport is empty for the brokered call, or a transport name for a
	// peer-to-peer one (CORD-07 §4/§8: `transport: "iroh"` with Endpoint and
	// Relay in place of identity/broker). A client MUST NOT drop presence
	// for a transport it does not speak.
	Transport string
	Endpoint  string
	Relay     string
	At        wire.Millis
	// RumorID is the inner rumor id, the equal-ms tiebreak (CORD-02 §4).
	RumorID nostr.ID
}

// Bounds on the opaque presence fields, so a hostile member cannot bloat
// presence state (CORD-07 §4).
const (
	maxIdentityLen = 128
	maxBrokerLen   = 512
)

// Joined reports whether the announcement claims an active call.
func (p Presence) Joined() bool { return p.Verb == VerbJoined }

// PresenceRumor builds the relay-ready (unsigned) presence rumor. For a
// joined verb broker is canonicalized to its RFC 6454 origin; for left,
// identity and broker must be empty. The caller seals and wraps it as an
// ephemeral Chat Plane event.
func PresenceRumor(author nostr.PubKey, channelID [32]byte, epoch uint64, verb, identity, broker string, at wire.Millis) (nostr.Event, error) {
	tags := nostr.Tags{
		{"channel", hex.EncodeToString(channelID[:])},
		{"epoch", wire.TagNumber(epoch)},
	}
	switch verb {
	case VerbJoined:
		origin, err := Origin(broker)
		if err != nil {
			return nostr.Event{}, err
		}
		if identity == "" || len(identity) > maxIdentityLen {
			return nostr.Event{}, ErrIdentity
		}
		tags = append(tags, nostr.Tag{"identity", identity}, nostr.Tag{"broker", origin})
	case VerbLeft:
		if identity != "" || broker != "" {
			return nostr.Event{}, ErrPresence
		}
	default:
		return nostr.Event{}, ErrPresenceVerb
	}
	tags = append(tags, wire.MS(at))
	rumor := nostr.Event{
		Kind:      KindPresence,
		PubKey:    author,
		CreatedAt: nostr.Timestamp(at / 1000),
		Content:   verb,
		Tags:      tags,
	}
	rumor.ID = rumor.GetID()
	return rumor, nil
}

// ParsePresence validates and decodes a presence rumor. It enforces the
// joined-vs-left tag split and canonicalizes the broker origin, so a
// malformed announcement is dropped rather than rendered.
func ParsePresence(rumor nostr.Event) (Presence, error) {
	if rumor.Kind != KindPresence {
		return Presence{}, ErrPresence
	}
	p := Presence{Author: rumor.PubKey, Verb: rumor.Content, RumorID: rumor.ID}
	switch p.Verb {
	case VerbJoined, VerbLeft:
	default:
		return Presence{}, ErrPresenceVerb
	}
	seenChannel, seenEpoch, seenMS := false, false, false
	seenTransport, seenEndpoint, seenRelay := false, false, false
	for _, tag := range rumor.Tags {
		if len(tag) < 2 {
			return Presence{}, ErrPresence
		}
		switch tag[0] {
		case "channel":
			if seenChannel {
				return Presence{}, ErrPresence
			}
			raw, err := hex.DecodeString(tag[1])
			if err != nil || len(raw) != 32 {
				return Presence{}, ErrPresence
			}
			copy(p.Channel[:], raw)
			seenChannel = true
		case "epoch":
			if seenEpoch {
				return Presence{}, ErrPresence
			}
			n, err := wire.ParseTagNumber(tag[1])
			if err != nil {
				return Presence{}, ErrPresence
			}
			p.Epoch = n
			seenEpoch = true
		case "identity":
			if p.Identity != "" {
				return Presence{}, ErrPresence
			}
			p.Identity = tag[1]
		case "broker":
			if p.Broker != "" {
				return Presence{}, ErrPresence
			}
			p.Broker = tag[1]
		case "transport":
			if seenTransport {
				return Presence{}, ErrPresence
			}
			p.Transport = tag[1]
			seenTransport = true
		case "endpoint":
			if seenEndpoint || len(tag[1]) != 64 {
				return Presence{}, ErrPresence
			}
			if _, err := hex.DecodeString(tag[1]); err != nil {
				return Presence{}, ErrPresence
			}
			p.Endpoint = tag[1]
			seenEndpoint = true
		case "relay":
			if seenRelay || len(tag[1]) > maxBrokerLen {
				return Presence{}, ErrPresence
			}
			p.Relay = tag[1]
			seenRelay = true
		case "ms":
			if seenMS {
				return Presence{}, ErrPresence
			}
			seenMS = true
		}
	}
	if !seenChannel || !seenEpoch || !seenMS {
		return Presence{}, ErrPresence
	}
	at, err := wire.ParseMS(rumor)
	if err != nil {
		return Presence{}, ErrPresence
	}
	p.At = at
	switch p.Verb {
	case VerbJoined:
		if p.Transport != "" {
			// A peer-to-peer call names an endpoint (and usually a relay)
			// instead of the broker's SFU identity. Unknown transports are
			// accepted as-is: the UI renders them as "in a call elsewhere".
			if p.Transport == TransportIroh && p.Endpoint == "" {
				return Presence{}, ErrPresence
			}
			break
		}
		if p.Identity == "" || len(p.Identity) > maxIdentityLen || p.Broker == "" || len(p.Broker) > maxBrokerLen {
			return Presence{}, ErrPresence
		}
		origin, err := Origin(p.Broker)
		if err != nil {
			return Presence{}, ErrPresence
		}
		p.Broker = origin
	case VerbLeft:
		if p.Identity != "" || p.Broker != "" || p.Transport != "" || p.Endpoint != "" || p.Relay != "" {
			return Presence{}, ErrPresence
		}
	}
	return p, nil
}

// OtherTransport reports whether this presence names a transport this
// client does not speak. The GUI renders such members as in the call on
// another transport rather than dropping them (CORD-07 §4).
func (p Presence) OtherTransport() bool {
	return p.Transport != ""
}
