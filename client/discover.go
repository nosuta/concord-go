package client

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/nosuta/concord-go/pkg/discover"
	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/nostr"
)

// DefaultDiscoverLimit bounds a Discover read when DiscoverOptions.Limit is
// unset.
const DefaultDiscoverLimit = 100

// discoverResolveWorkers bounds concurrent bundle resolutions: each is a relay
// round-trip plus NIP-44 work, so the whole directory must not serialize but
// also must not fan out without bound.
const discoverResolveWorkers = 6

// DiscoverOptions tunes a Discover directory fetch.
type DiscoverOptions struct {
	// Limit bounds how many announcement and deletion events are requested
	// per relay. Zero uses DefaultDiscoverLimit.
	Limit int
	// Resolve fetches and decrypts each listing's bundle so CommunityID,
	// Name, Owner and Channels are populated. It costs one relay round-trip
	// per listing; when false the result carries links only.
	Resolve bool
	// Until, when non-zero, fetches announcements created at or before this
	// unix-second timestamp (inclusive), for keyset pagination. Pass the
	// previous page's NextCursor. Deletions are read with the same bound.
	Until int64
}

// DiscoverPage is one keyset page of the Discover directory, newest first.
type DiscoverPage struct {
	Invites []DiscoveredInvite
	// NextCursor is the `until` to request the next, older page, or 0 when the
	// last page is reached (fewer than Limit announcements came back). The
	// cursor is inclusive, so the boundary listing repeats on the next page;
	// callers de-duplicate by link signer.
	NextCursor int64
}

// DiscoveredInvite is one public community listing from the Discover
// directory (kind 3314).
type DiscoveredInvite struct {
	// Link is the shareable invite link carried by the announcement.
	Link string
	// LinkSigner is the bundle coordinate's author and de-dup key.
	LinkSigner nostr.PubKey
	// Announcement is the kind-3314 event that carried the link.
	Announcement nostr.Event
	// Bundle is the decrypted invite bundle, set only when the listing was
	// resolved.
	Bundle *invite.Bundle
	// ResolveErr records why the bundle could not be resolved. A revoked link
	// is dropped from the result entirely, so this is a transient or
	// unreachable-relay failure and the link is still shown as a fallback.
	ResolveErr error
}

// DiscoverPage fetches one page of the public community listings Armada's
// Discover shows: kind-3314 announcements plus the NIP-09 deletions that
// un-list them, newest standing announcement per link signer. With Resolve set,
// each link's encrypted bundle (kind 33301) is fetched and decrypted so the
// community's name and owner are available; revoked links are dropped, since
// they can no longer be joined. Reads run against the client's configured
// relays. Until pages backwards (keyset) for infinite scroll.
func (c *Client) DiscoverPage(ctx context.Context, opts DiscoverOptions) (DiscoverPage, error) {
	if c.cfg.Pool == nil {
		return DiscoverPage{}, ErrNoPool
	}
	if len(c.cfg.Relays) == 0 {
		return DiscoverPage{}, errors.New("client: no relays to discover from")
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = DefaultDiscoverLimit
	}

	annFilter := nostr.Filter{
		Kinds: []nostr.Kind{discover.KindCommunityAnnouncement},
		Limit: limit,
	}
	// Un-listing always tags ["k", "3314"] (Armada's ShareToDiscoverDialog),
	// so deletions are read by kind rather than by announcement ids.
	delFilter := nostr.Filter{
		Kinds: []nostr.Kind{nostr.KindDeletion},
		Tags:  nostr.TagMap{"k": {fmt.Sprint(int(discover.KindCommunityAnnouncement))}},
		Limit: limit,
	}
	if opts.Until > 0 {
		annFilter.Until = nostr.Timestamp(opts.Until)
		delFilter.Until = nostr.Timestamp(opts.Until)
	}

	announcements := dedupeEvents(c.drainEvents(ctx, annFilter))
	deletions := dedupeEvents(c.drainEvents(ctx, delFilter))

	// More pages exist only while a full page came back. The cursor is the
	// oldest announcement time on this page (inclusive; callers de-dup).
	next := int64(0)
	if len(announcements) >= limit {
		oldest := announcements[0].CreatedAt
		for _, ev := range announcements {
			if ev.CreatedAt < oldest {
				oldest = ev.CreatedAt
			}
		}
		next = int64(oldest)
	}

	standing := discover.Standing(announcements, deletions)
	out := make([]DiscoveredInvite, 0, len(standing))
	for _, ann := range standing {
		out = append(out, DiscoveredInvite{
			Link:         ann.Link,
			LinkSigner:   ann.LinkSigner,
			Announcement: ann.Event,
		})
	}
	if !opts.Resolve || len(out) == 0 {
		return DiscoverPage{Invites: out, NextCursor: next}, nil
	}

	c.resolveDiscovered(ctx, out)

	kept := out[:0]
	for _, inv := range out {
		if errors.Is(inv.ResolveErr, invite.ErrRevoked) {
			continue
		}
		kept = append(kept, inv)
	}
	return DiscoverPage{Invites: kept, NextCursor: next}, nil
}

// DiscoverInvites is DiscoverPage without the cursor: the first page's
// listings. It is the convenience call for a one-shot read (for example the
// CLI).
func (c *Client) DiscoverInvites(ctx context.Context, opts DiscoverOptions) ([]DiscoveredInvite, error) {
	page, err := c.DiscoverPage(ctx, opts)
	if err != nil {
		return nil, err
	}
	return page.Invites, nil
}

// dedupeEvents drops duplicate ids (the same event can arrive from several
// relays) while preserving first-seen order.
func dedupeEvents(events []nostr.Event) []nostr.Event {
	if len(events) < 2 {
		return events
	}
	seen := make(map[nostr.ID]bool, len(events))
	out := events[:0]
	for _, ev := range events {
		if seen[ev.ID] {
			continue
		}
		seen[ev.ID] = true
		out = append(out, ev)
	}
	return out
}

// drainEvents reads one filter from the client's relays, keeping only
// id- and signature-valid events.
func (c *Client) drainEvents(ctx context.Context, filter nostr.Filter) []nostr.Event {
	var out []nostr.Event
	for relayEvent := range c.cfg.Pool.FetchMany(ctx, c.cfg.Relays, filter, nostr.SubscriptionOptions{}) {
		if ctx.Err() != nil {
			break
		}
		ev := relayEvent.Event
		if !ev.CheckID() || !ev.VerifySignature() {
			continue
		}
		out = append(out, ev)
	}
	return out
}

// resolveDiscovered fills each invite's Bundle in place, bounding concurrency.
// Failures are recorded per invite rather than aborting the whole read. It
// always waits for in-flight workers so the caller never observes a slice that
// is still being written.
func (c *Client) resolveDiscovered(ctx context.Context, invites []DiscoveredInvite) {
	sem := make(chan struct{}, discoverResolveWorkers)
	var wg sync.WaitGroup
	for i := range invites {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			bundle, err := c.ResolveLink(ctx, invites[i].Link, nostr.SubscriptionOptions{})
			if err != nil {
				invites[i].ResolveErr = err
				return
			}
			invites[i].Bundle = &bundle
		}(i)
	}
	wg.Wait()
}
