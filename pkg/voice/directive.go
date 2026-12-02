package voice

import (
	"encoding/hex"
	"errors"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// KindDirective is CORD-07 §7's ephemeral voice directive rumor, carried on
// the Channel's Chat Plane like presence.
const KindDirective nostr.Kind = 23314

// Directive verbs and the permission bit each pair gates (§7).
const (
	VerbMute       = "mute"
	VerbUnmute     = "unmute"
	VerbDeafen     = "deafen"
	VerbUndeafen   = "undeafen"
	VerbMove       = "move"
	VerbDisconnect = "disconnect"
)

var ErrDirective = errors.New("voice: malformed voice directive")

// Directive is one parsed moderator order. A receiver judges it on arrival
// against the Roster as it stands, without waiting on its vac (§7).
type Directive struct {
	Channel [32]byte
	Epoch   uint64
	Author  nostr.PubKey
	Target  nostr.PubKey
	Verb    string
	To      *[32]byte // destination channel, move only
	At      wire.Millis
	RumorID nostr.ID
}

// ParseDirective validates a 23314 rumor. A duplicate p/do/to tag, a move
// without to, or an unknown verb is dropped (§7).
func ParseDirective(rumor nostr.Event) (Directive, error) {
	if rumor.Kind != KindDirective {
		return Directive{}, ErrDirective
	}
	var d Directive
	d.Author, d.Verb, d.RumorID = rumor.PubKey, rumor.Content, rumor.ID
	seenChannel, seenEpoch, seenMS := false, false, false
	seenP, seenDo, seenTo := false, false, false
	for _, tag := range rumor.Tags {
		if len(tag) < 2 {
			return Directive{}, ErrDirective
		}
		switch tag[0] {
		case "channel":
			if seenChannel {
				return Directive{}, ErrDirective
			}
			id, err := parseDirectiveHex32(tag[1])
			if err != nil {
				return Directive{}, ErrDirective
			}
			d.Channel, seenChannel = id, true
		case "epoch":
			if seenEpoch {
				return Directive{}, ErrDirective
			}
			n, err := wire.ParseTagNumber(tag[1])
			if err != nil {
				return Directive{}, ErrDirective
			}
			d.Epoch, seenEpoch = n, true
		case "p":
			if seenP {
				return Directive{}, ErrDirective
			}
			id, err := parseDirectiveHex32(tag[1])
			if err != nil {
				return Directive{}, ErrDirective
			}
			d.Target, seenP = nostr.PubKey(id), true
		case "do":
			if seenDo {
				return Directive{}, ErrDirective
			}
			d.Verb, seenDo = tag[1], true
		case "to":
			if seenTo {
				return Directive{}, ErrDirective
			}
			id, err := parseDirectiveHex32(tag[1])
			if err != nil {
				return Directive{}, ErrDirective
			}
			d.To, seenTo = &id, true
		case "ms":
			if seenMS {
				return Directive{}, ErrDirective
			}
			seenMS = true
		}
	}
	if !seenChannel || !seenEpoch || !seenP || !seenDo || !seenMS {
		return Directive{}, ErrDirective
	}
	switch d.Verb {
	case VerbMute, VerbUnmute, VerbDeafen, VerbUndeafen, VerbDisconnect:
		if seenTo {
			return Directive{}, ErrDirective
		}
	case VerbMove:
		if !seenTo {
			return Directive{}, ErrDirective
		}
	default:
		return Directive{}, ErrDirective
	}
	at, err := wire.ParseMS(rumor)
	if err != nil {
		return Directive{}, ErrDirective
	}
	d.At = at
	return d, nil
}

func parseDirectiveHex32(s string) ([32]byte, error) {
	if len(s) != 64 {
		return [32]byte{}, ErrDirective
	}
	b, err := hex.DecodeString(s)
	if err != nil {
		return [32]byte{}, ErrDirective
	}
	var out [32]byte
	copy(out[:], b)
	return out, nil
}

// Bit returns the permission bit a verb pair gates (CORD-07 §7).
func (d Directive) Bit() uint64 {
	switch d.Verb {
	case VerbMute, VerbUnmute:
		return 1 << 23 // MUTE_MEMBERS
	case VerbDeafen, VerbUndeafen:
		return 1 << 24 // DEAFEN_MEMBERS
	case VerbMove, VerbDisconnect:
		return 1 << 25 // MOVE_MEMBERS
	default:
		return 0
	}
}

// DirectiveRumor builds a 23314 rumor with the canonical tag shape.
func DirectiveRumor(author nostr.PubKey, channel [32]byte, epoch uint64, target nostr.PubKey, verb string, to *[32]byte, at wire.Millis) (nostr.Event, error) {
	tags := nostr.Tags{
		{"channel", hex.EncodeToString(channel[:])},
		{"epoch", wire.TagNumber(epoch)},
		{"p", target.Hex()},
		{"do", verb},
	}
	if to != nil {
		tags = append(tags, nostr.Tag{"to", hex.EncodeToString(to[:])})
	}
	tags = append(tags, wire.MS(at))
	rumor := nostr.Event{
		Kind: KindDirective, PubKey: author, Content: "",
		Tags: tags, CreatedAt: nostr.Timestamp(at / 1000),
	}
	rumor.ID = rumor.GetID()
	return rumor, nil
}
