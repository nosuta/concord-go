package client

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip19"
)

// ErrBundleNotFound reports that no invite-bundle event was returned for a
// link coordinate.
var ErrBundleNotFound = errors.New("client: invite bundle not found")

// ErrNoRelayHints reports a reference (an naddr, a nevent, or an invite
// link) that carries no relay hints. Such a reference is refused rather than
// fetched from the client's configured relays: a coordinate pasted into a chat
// message must not fan a lookup out across every relay the client knows
// (GUI-58).
var ErrNoRelayHints = errors.New("client: reference carries no relay hints")

// ErrReference reports a malformed addressable reference.
var ErrReference = errors.New("client: malformed reference")

// ErrReferenceNotFound reports that no event was returned for a reference.
var ErrReferenceNotFound = errors.New("client: reference not found")

// FetchInviteBundle fetches the addressable invite bundle authored by
// linkSigner and unlocks it with token. Relay hints from the link are tried
// first, then the client's configured relays. Only events with a valid id and
// signature are considered; when several are returned the newest wins, so a
// newer revocation tombstone retires an older live bundle (CORD-05 §2).
func (c *Client) FetchInviteBundle(ctx context.Context, linkSigner nostr.PubKey, relayHints []string, token []byte, opts nostr.SubscriptionOptions) (invite.Bundle, error) {
	if c.cfg.Pool == nil {
		return invite.Bundle{}, ErrNoPool
	}
	relays := mergeRelays(relayHints, c.cfg.Relays)
	if len(relays) == 0 {
		return invite.Bundle{}, errors.New("client: no relays to fetch the invite bundle from")
	}
	filter := nostr.Filter{
		Kinds:   []nostr.Kind{invite.KindInviteBundle},
		Authors: []nostr.PubKey{linkSigner},
		Tags:    nostr.TagMap{"d": {""}},
	}
	events := c.cfg.Pool.FetchMany(ctx, relays, filter, opts)
	newest := nostr.Event{}
	found := false
	seen := 0
	for relayEvent := range events {
		seen++
		evt := relayEvent.Event
		if evt.Kind != invite.KindInviteBundle || evt.PubKey != linkSigner {
			continue
		}
		if !evt.VerifyIDAndSignature() {
			continue
		}
		if !found || evt.CreatedAt > newest.CreatedAt {
			newest, found = evt, true
		}
		// A slow relay can keep the pool's channel open until the deadline. A
		// bundle already received is still the newest known copy, so keep it
		// instead of turning the timeout into "not found".
		if ctx.Err() != nil {
			break
		}
	}
	if !found {
		if err := ctx.Err(); err != nil {
			return invite.Bundle{}, err
		}
		return invite.Bundle{}, fmt.Errorf("%w: hints=%v configured=%v seen=%d",
			ErrBundleNotFound, relayHints, c.cfg.Relays, seen)
	}
	return invite.OpenBundleEvent(newest, token)
}

// ResolveInvite turns a link locator and fragment into an open bundle: it
// decodes the locator's relay hints and the fragment's bootstrap relays,
// fetches the bundle, and decrypts it with the fragment token.
func (c *Client) ResolveInvite(ctx context.Context, locator, fragment string, opts nostr.SubscriptionOptions) (invite.Bundle, error) {
	linkSigner, locatorRelays, err := invite.ParseLocator(locator)
	if err != nil {
		return invite.Bundle{}, err
	}
	token, fragmentRelays, err := invite.DecodeFragment(fragment)
	if err != nil {
		return invite.Bundle{}, err
	}
	bundle, err := c.FetchInviteBundle(ctx, linkSigner, mergeRelays(locatorRelays, fragmentRelays), token[:], opts)
	if err != nil {
		return invite.Bundle{}, err
	}
	bundle.Hints = mergeRelays(locatorRelays, fragmentRelays)
	return bundle, nil
}

// ResolveLink parses a shareable invite URL into its locator and fragment,
// then resolves the bundle.
func (c *Client) ResolveLink(ctx context.Context, link string, opts nostr.SubscriptionOptions) (invite.Bundle, error) {
	locator, fragment, err := invite.ParseLink(link)
	if err != nil {
		return invite.Bundle{}, err
	}
	return c.ResolveInvite(ctx, locator, fragment, opts)
}

// FetchNaddr fetches the newest event at the naddr coordinate using only the
// relay hints carried by the naddr. An naddr without hints is refused with
// ErrNoRelayHints, so following a coordinate pasted into a message never
// reaches the client's configured relays (GUI-58). The `d` tag is applied only
// to addressable kinds, so a replaceable coordinate (kind 0/3/10xxx) matches
// too.
func (c *Client) FetchNaddr(ctx context.Context, naddr string, opts nostr.SubscriptionOptions) (nostr.Event, error) {
	return c.FetchNaddrWithRelays(ctx, naddr, nil, opts)
}

// FetchNaddrWithRelays fetches the newest event at the naddr coordinate from
// the naddr's relay hints plus extraRelays supplied by the caller's context
// (for example the relays of the community whose chat carried the reference),
// so a pack whose naddr hints are stale still resolves where it was posted.
// Like FetchNaddr it never falls back to the client's configured relays: the
// extra set is a bounded, caller-chosen context set, not every relay the client
// knows (GUI-58). A coordinate with neither hints nor extraRelays is refused
// with ErrNoRelayHints. The `d` tag is applied only to addressable kinds, so a
// replaceable coordinate (kind 0/3/10xxx) matches too.
func (c *Client) FetchNaddrWithRelays(ctx context.Context, naddr string, extraRelays []string, opts nostr.SubscriptionOptions) (nostr.Event, error) {
	if c.cfg.Pool == nil {
		return nostr.Event{}, ErrNoPool
	}
	prefix, data, err := nip19.Decode(strings.TrimSpace(naddr))
	if err != nil {
		return nostr.Event{}, fmt.Errorf("%w: %v", ErrReference, err)
	}
	if prefix != "naddr" {
		return nostr.Event{}, fmt.Errorf("%w: not an naddr", ErrReference)
	}
	pointer, ok := data.(nostr.EntityPointer)
	if !ok {
		return nostr.Event{}, fmt.Errorf("%w: not an naddr pointer", ErrReference)
	}
	relays := mergeRelays(pointer.Relays, extraRelays)
	if len(relays) == 0 {
		return nostr.Event{}, ErrNoRelayHints
	}
	filter := nostr.Filter{
		Kinds:   []nostr.Kind{pointer.Kind},
		Authors: []nostr.PubKey{pointer.PublicKey},
	}
	if pointer.Kind >= 30000 && pointer.Kind < 40000 {
		filter.Tags = nostr.TagMap{"d": {pointer.Identifier}}
	}
	return c.fetchNewest(ctx, relays, filter, opts)
}

// FetchNevent fetches the exact event a nevent points to, using only the
// relay hints carried by the nevent. A nevent without hints is refused with
// ErrNoRelayHints, so following a reference pasted into a message never
// reaches the client's configured relays (GUI-58). Only the event whose id
// (and, when the pointer carries them, author and kind) matches the pointer
// and whose signature verifies is returned; the id addresses one event, so
// the first valid copy is canonical and no newest-wins pass is needed.
func (c *Client) FetchNevent(ctx context.Context, nevent string, opts nostr.SubscriptionOptions) (nostr.Event, error) {
	return c.FetchNeventWithRelays(ctx, nevent, nil, opts)
}

// FetchNeventWithRelays fetches the exact event a nevent points to from the
// nevent's relay hints plus extraRelays supplied by the caller's context
// (for example the relays of the community whose chat carried the reference
// and the client's configured relays), so a nevent whose hints are stale —
// the hint relay no longer carries the event — still resolves where it was
// posted. A nevent with neither hints nor extraRelays is refused with
// ErrNoRelayHints. Only the event whose id (and, when the pointer carries
// them, author and kind) matches the pointer and whose signature verifies
// is returned.
func (c *Client) FetchNeventWithRelays(ctx context.Context, nevent string, extraRelays []string, opts nostr.SubscriptionOptions) (nostr.Event, error) {
	if c.cfg.Pool == nil {
		return nostr.Event{}, ErrNoPool
	}
	prefix, data, err := nip19.Decode(strings.TrimSpace(nevent))
	if err != nil {
		return nostr.Event{}, fmt.Errorf("%w: %v", ErrReference, err)
	}
	if prefix != "nevent" {
		return nostr.Event{}, fmt.Errorf("%w: not a nevent", ErrReference)
	}
	pointer, ok := data.(nostr.EventPointer)
	if !ok {
		return nostr.Event{}, fmt.Errorf("%w: not a nevent pointer", ErrReference)
	}
	relays := mergeRelays(pointer.Relays, extraRelays)
	if len(relays) == 0 {
		return nostr.Event{}, ErrNoRelayHints
	}
	filter := nostr.Filter{IDs: []nostr.ID{pointer.ID}}
	if pointer.Author != nostr.ZeroPK {
		filter.Authors = []nostr.PubKey{pointer.Author}
	}
	if pointer.Kind != 0 {
		filter.Kinds = []nostr.Kind{pointer.Kind}
	}
	for relayEvent := range c.cfg.Pool.FetchMany(ctx, relays, filter, opts) {
		evt := relayEvent.Event
		if evt.ID != pointer.ID {
			continue
		}
		if pointer.Author != nostr.ZeroPK && evt.PubKey != pointer.Author {
			continue
		}
		if pointer.Kind != 0 && evt.Kind != pointer.Kind {
			continue
		}
		if !evt.VerifyIDAndSignature() {
			continue
		}
		return evt, nil
	}
	if err := ctx.Err(); err != nil {
		return nostr.Event{}, err
	}
	return nostr.Event{}, ErrReferenceNotFound
}

// PreviewInvite resolves a shareable invite link into its open bundle, fetching
// the bundle only from relays carried by the link (the locator's hints plus the
// fragment's bootstrap relays). A link with no relay hints is refused with
// ErrNoRelayHints so a link pasted into a message never reaches the client's
// configured relays (GUI-58). The fragment token is required to decrypt, so a
// fragment-less link yields invite.ErrLink and a revoked one invite.ErrRevoked.
func (c *Client) PreviewInvite(ctx context.Context, link string, opts nostr.SubscriptionOptions) (invite.Bundle, error) {
	if c.cfg.Pool == nil {
		return invite.Bundle{}, ErrNoPool
	}
	locator, fragment, err := invite.ParseLink(link)
	if err != nil {
		return invite.Bundle{}, err
	}
	linkSigner, locatorRelays, err := invite.ParseLocator(locator)
	if err != nil {
		return invite.Bundle{}, err
	}
	token, fragmentRelays, err := invite.DecodeFragment(fragment)
	if err != nil {
		return invite.Bundle{}, err
	}
	hints := mergeRelays(locatorRelays, fragmentRelays)
	if len(hints) == 0 {
		return invite.Bundle{}, ErrNoRelayHints
	}
	ev, err := c.fetchNewest(ctx, hints, nostr.Filter{
		Kinds:   []nostr.Kind{invite.KindInviteBundle},
		Authors: []nostr.PubKey{linkSigner},
		Tags:    nostr.TagMap{"d": {""}},
	}, opts)
	if err != nil {
		return invite.Bundle{}, err
	}
	bundle, err := invite.OpenBundleEvent(ev, token[:])
	if err != nil {
		return invite.Bundle{}, err
	}
	bundle.Hints = hints
	return bundle, nil
}

// fetchNewest fetches from relays and returns the newest id- and
// signature-valid event, or ErrReferenceNotFound when none matched.
func (c *Client) fetchNewest(ctx context.Context, relays []string, filter nostr.Filter, opts nostr.SubscriptionOptions) (nostr.Event, error) {
	newest := nostr.Event{}
	found := false
	for relayEvent := range c.cfg.Pool.FetchMany(ctx, relays, filter, opts) {
		if err := ctx.Err(); err != nil {
			return nostr.Event{}, err
		}
		evt := relayEvent.Event
		if !evt.VerifyIDAndSignature() {
			continue
		}
		if !found || evt.CreatedAt > newest.CreatedAt {
			newest, found = evt, true
		}
	}
	if !found {
		return nostr.Event{}, ErrReferenceNotFound
	}
	return newest, nil
}

// mergeRelays concatenates relay sets, trimming blanks and dropping
// duplicates while preserving first-seen order.
func mergeRelays(sets ...[]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, set := range sets {
		for _, url := range set {
			url = strings.TrimSpace(url)
			if url == "" || seen[url] {
				continue
			}
			seen[url] = true
			out = append(out, url)
		}
	}
	return out
}
