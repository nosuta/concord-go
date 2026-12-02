package invite

import (
	"errors"
	"fmt"
	"strings"

	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip19"
)

// ErrLocator reports a link locator that is not a live invite-bundle naddr.
var ErrLocator = errors.New("invite: malformed link locator")

// ErrLink reports a shareable invite URL that cannot be split into a locator
// and a fragment codec.
var ErrLink = errors.New("invite: malformed invite link")

// Locator renders the bundle's naddr: the coordinate (33301, link_signer, "")
// with the community's relays as fetch hints. A link-holder uses it to fetch
// the bundle; the token in the fragment unlocks it (CORD-05 §2).
func Locator(linkSigner nostr.PubKey, relays []string) string {
	return nip19.EncodeNaddr(linkSigner, KindInviteBundle, "", relays)
}

// ParseLocator decodes a link locator back to the link signer and its relay
// hints. It refuses anything that is not an empty-d 33301 coordinate.
func ParseLocator(locator string) (nostr.PubKey, []string, error) {
	prefix, data, err := nip19.Decode(locator)
	if err != nil {
		return nostr.PubKey{}, nil, err
	}
	if prefix != "naddr" {
		return nostr.PubKey{}, nil, ErrLocator
	}
	pointer, ok := data.(nostr.EntityPointer)
	if !ok || pointer.Kind != KindInviteBundle || pointer.Identifier != "" {
		return nostr.PubKey{}, nil, ErrLocator
	}
	return pointer.PublicKey, pointer.Relays, nil
}

// Link assembles the shareable invite URL from a base origin, the link
// signer, the community relays, and the fragment carrying the token. The link
// carries the locator and the token; it never carries the bundle or the
// signer secret (CORD-05 §2–3).
func Link(base string, linkSigner nostr.PubKey, relays []string, fragment string) string {
	base = strings.TrimSpace(base)
	// Drop any query/fragment markers a caller left on the base. Keeping them
	// would mint `<base>?#/invite/...`; the browser treats the first '#' as the
	// fragment delimiter and the /invite/ route disappears.
	if cut := strings.IndexAny(base, "?#"); cut >= 0 {
		base = base[:cut]
	}
	return strings.TrimRight(base, "/") + "/invite/" + Locator(linkSigner, relays) + "#" + fragment
}

// ParseLink splits a shareable invite link back into its naddr locator and
// its fragment codec. It accepts a full URL of the form
// <origin>/invite/<naddr>#<fragment> and also a bare "<naddr>#<fragment>".
// Query strings after the locator are ignored.
//
// The fragment delimiter is the *last* '#': a malformed base that kept empty
// query/fragment markers (`https://host/?#/invite/<naddr>#<fragment>`) puts the
// route behind the first '#', and the token is still the text after the last
// one. A valid CORD-05 fragment is base64url, so it never contains a '#'.
func ParseLink(raw string) (locator, fragment string, err error) {
	trimmed := strings.TrimSpace(raw)
	fragmentAt := strings.LastIndexByte(trimmed, '#')
	if fragmentAt < 0 {
		return "", "", fmt.Errorf("%w: missing fragment", ErrLink)
	}
	fragment = trimmed[fragmentAt+1:]
	path := trimmed[:fragmentAt]
	if marker := strings.LastIndex(path, "/invite/"); marker >= 0 {
		// Take the locator after the last /invite/. This also repairs a base
		// that carried an empty query marker (`…/?#/invite/<naddr>`), where a
		// naive query strip would cut the route away.
		path = path[marker+len("/invite/"):]
	} else {
		if q := strings.IndexByte(path, '?'); q >= 0 {
			path = path[:q]
		}
		if slash := strings.LastIndexByte(path, '/'); slash >= 0 {
			path = path[slash+1:]
		}
	}
	if q := strings.IndexByte(path, '?'); q >= 0 {
		path = path[:q]
	}
	if path == "" || fragment == "" {
		return "", "", fmt.Errorf("%w: missing locator or fragment", ErrLink)
	}
	return path, fragment, nil
}
