// Package golink parses and builds the shareable "go" links used to point at a
// Concord community, channel, or message.
//
// The payload lives in the URL fragment so a browser never sends it to a
// server:
//
//	<base>/go#c/<community>[/<channel>[/<message>]]
//	<base>/go#m/<message>
//
// The format is app-level, not part of the CORD protocol, so any base URL is
// accepted: Vector's vectorapp.io/go is only one deployment of it. Vector's
// alternate shapes (vector://go#… and web.vectorapp.io/#go/…) are recognized
// too.
package golink

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// ErrLink reports a URL or fragment that is not a well-formed go link.
var ErrLink = errors.New("golink: malformed link")

// Link is one parsed go link. DM links carry only a message id; community,
// channel, and channel-message links carry a community id and optional deeper
// ids. Message ids are stored in the same [32]byte form as Concord ids.
type Link struct {
	Community [32]byte
	Channel   *[32]byte
	Message   *[32]byte
	// DM is true for the `#m/<message>` form, where Community is zero.
	DM bool
}

// Parse parses a go link URL. It accepts any http(s) origin whose path ends in
// /go (including a Subpath deployment), plus Vector's vector://go#… and
// <origin>/#go/… shapes.
func Parse(raw string) (Link, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return Link{}, fmt.Errorf("%w: %v", ErrLink, err)
	}
	var payload string
	switch {
	case (u.Scheme == "http" || u.Scheme == "https") && u.Host != "":
		path := strings.TrimRight(u.Path, "/")
		if path == "/go" || strings.HasSuffix(path, "/go") {
			payload = u.Fragment
		} else if strings.HasPrefix(u.Fragment, "go/") {
			payload = strings.TrimPrefix(u.Fragment, "go/")
		} else {
			return Link{}, fmt.Errorf("%w: URL path is not /go", ErrLink)
		}
	case u.Scheme != "" && u.Host == "go" && (u.Path == "" || u.Path == "/"):
		payload = u.Fragment
	default:
		return Link{}, fmt.Errorf("%w: not a go link URL", ErrLink)
	}
	return ParsePayload(payload)
}

// ParsePayload parses the fragment payload (`c/…` or `m/…`) of a go link.
func ParsePayload(payload string) (Link, error) {
	payload = strings.TrimRight(payload, "/")
	if payload == "" {
		return Link{}, fmt.Errorf("%w: empty payload", ErrLink)
	}
	parts := strings.Split(payload, "/")
	switch parts[0] {
	case "c":
		if len(parts) < 2 || len(parts) > 4 {
			return Link{}, fmt.Errorf("%w: bad channel link shape", ErrLink)
		}
		community, err := parseID(parts[1])
		if err != nil {
			return Link{}, err
		}
		link := Link{Community: community}
		if len(parts) >= 3 {
			channel, err := parseID(parts[2])
			if err != nil {
				return Link{}, err
			}
			link.Channel = &channel
		}
		if len(parts) == 4 {
			message, err := parseID(parts[3])
			if err != nil {
				return Link{}, err
			}
			link.Message = &message
		}
		return link, nil
	case "m":
		if len(parts) != 2 {
			return Link{}, fmt.Errorf("%w: bad DM link shape", ErrLink)
		}
		message, err := parseID(parts[1])
		if err != nil {
			return Link{}, err
		}
		return Link{Message: &message, DM: true}, nil
	default:
		return Link{}, fmt.Errorf("%w: unknown payload kind", ErrLink)
	}
}

// IsURL reports whether raw is a well-formed go link. Frontends use it to skip
// link previews: the fragment names a local object, so fetching the URL would
// only leak that someone opened it.
func IsURL(raw string) bool {
	_, err := Parse(raw)
	return err == nil
}

// Payload renders the fragment payload without the leading '#'.
func (l Link) Payload() string {
	if l.DM {
		if l.Message == nil {
			return "m/"
		}
		return "m/" + hexOf(*l.Message)
	}
	var b strings.Builder
	b.WriteString("c/")
	b.WriteString(hexOf(l.Community))
	if l.Channel != nil {
		b.WriteByte('/')
		b.WriteString(hexOf(*l.Channel))
		if l.Message != nil {
			b.WriteByte('/')
			b.WriteString(hexOf(*l.Message))
		}
	}
	return b.String()
}

// URL renders the shareable link under base. Any query or fragment the caller
// left on base is dropped, and a trailing slash is not doubled. An empty base
// yields the root-relative form `/go#<payload>`.
func (l Link) URL(base string) string {
	base = strings.TrimSpace(base)
	if cut := strings.IndexAny(base, "?#"); cut >= 0 {
		base = base[:cut]
	}
	base = strings.TrimRight(base, "/")
	return base + "/go#" + l.Payload()
}

// CommunityURL builds a community link under base.
func CommunityURL(base string, community [32]byte) string {
	return Link{Community: community}.URL(base)
}

// ChannelURL builds a channel link under base.
func ChannelURL(base string, community, channel [32]byte) string {
	return Link{Community: community, Channel: &channel}.URL(base)
}

// ChannelMessageURL builds a channel-message link under base.
func ChannelMessageURL(base string, community, channel, message [32]byte) string {
	return Link{Community: community, Channel: &channel, Message: &message}.URL(base)
}

// DirectMessageURL builds a DM-message link under base.
func DirectMessageURL(base string, message [32]byte) string {
	return Link{Message: &message, DM: true}.URL(base)
}

func parseID(raw string) ([32]byte, error) {
	var out [32]byte
	if len(raw) != 64 {
		return out, fmt.Errorf("%w: id is not 64 hex characters", ErrLink)
	}
	decoded, err := hex.DecodeString(raw)
	if err != nil {
		return out, fmt.Errorf("%w: id is not hex", ErrLink)
	}
	copy(out[:], decoded)
	return out, nil
}

func hexOf(id [32]byte) string {
	return hex.EncodeToString(id[:])
}
