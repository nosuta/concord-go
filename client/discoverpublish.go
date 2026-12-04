package client

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nosuta/concord-go/pkg/discover"
	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// ErrDiscoverListing reports a listing that cannot be published or removed.
var ErrDiscoverListing = errors.New("client: invalid discover listing")

// PublishDiscoverListing announces a public community in Armada's Discover
// directory: a regular kind-3314 event whose content is the shareable invite
// link and nothing else. The directory resolves the link's bundle for the
// name, icon and description, so the announcement stays metadata-free.
//
// It is published to the client's configured relays, the same set DiscoverPage
// reads, so the account sees its own listing on the next fetch.
func (c *Client) PublishDiscoverListing(ctx context.Context, account nostr.PubKey, link string, at wire.Millis) (nostr.Event, error) {
	if c.cfg.Pool == nil {
		return nostr.Event{}, ErrNoPool
	}
	signer, ok := c.accountSigner(account)
	if !ok {
		return nostr.Event{}, ErrNoAccount
	}
	link = strings.TrimSpace(link)
	if _, _, err := invite.ParseLink(link); err != nil {
		return nostr.Event{}, fmt.Errorf("%w: %v", ErrDiscoverListing, err)
	}
	if at == 0 {
		at = c.Now()
	}
	if at < 0 {
		return nostr.Event{}, fmt.Errorf("%w: negative timestamp", ErrDiscoverListing)
	}
	ev := nostr.Event{
		Kind:      discover.KindCommunityAnnouncement,
		PubKey:    account,
		CreatedAt: nostr.Timestamp(int64(at) / 1000),
		Content:   link,
	}
	if err := signer.SignEvent(ctx, &ev); err != nil {
		return nostr.Event{}, err
	}
	if err := c.publishDiscoverEvent(ctx, ev); err != nil {
		return nostr.Event{}, err
	}
	return ev, nil
}

// RemoveDiscoverListing un-lists one of the account's own announcements with
// the NIP-09 deletion the directory honours: the event id plus a `k` tag for
// 3314, which is how DiscoverPage asks relays for deletions. Only the
// announcement's author can remove it.
func (c *Client) RemoveDiscoverListing(ctx context.Context, account nostr.PubKey, announcementID nostr.ID, at wire.Millis) (nostr.Event, error) {
	return c.RemoveDiscoverListings(ctx, account, []nostr.ID{announcementID}, at)
}

// RemoveDiscoverListings un-lists several of the account's own announcements
// with one NIP-09 deletion. Deleting only the newest duplicate would let an
// older listing stand again, so callers pass every announcement for a link.
func (c *Client) RemoveDiscoverListings(ctx context.Context, account nostr.PubKey, announcementIDs []nostr.ID, at wire.Millis) (nostr.Event, error) {
	if c.cfg.Pool == nil {
		return nostr.Event{}, ErrNoPool
	}
	signer, ok := c.accountSigner(account)
	if !ok {
		return nostr.Event{}, ErrNoAccount
	}
	ids := make([]nostr.ID, 0, len(announcementIDs))
	seen := make(map[nostr.ID]bool, len(announcementIDs))
	for _, id := range announcementIDs {
		if id == (nostr.ID{}) {
			return nostr.Event{}, fmt.Errorf("%w: missing announcement id", ErrDiscoverListing)
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nostr.Event{}, fmt.Errorf("%w: no announcement ids", ErrDiscoverListing)
	}
	if at == 0 {
		at = c.Now()
	}
	if at < 0 {
		return nostr.Event{}, fmt.Errorf("%w: negative timestamp", ErrDiscoverListing)
	}
	tags := make(nostr.Tags, 0, len(ids)+1)
	for _, id := range ids {
		tags = append(tags, nostr.Tag{"e", id.Hex()})
	}
	tags = append(tags, nostr.Tag{"k", fmt.Sprint(int(discover.KindCommunityAnnouncement))})
	ev := nostr.Event{
		Kind:      nostr.KindDeletion,
		PubKey:    account,
		CreatedAt: nostr.Timestamp(int64(at) / 1000),
		Tags:      tags,
	}
	if err := signer.SignEvent(ctx, &ev); err != nil {
		return nostr.Event{}, err
	}
	if err := c.publishDiscoverEvent(ctx, ev); err != nil {
		return nostr.Event{}, err
	}
	return ev, nil
}

// RemoveDiscoverListingsForLinks un-lists the account's own announcements that
// carry any of linkSigners. It reads the account's announcements from the
// configured relays first; a link that was never listed is a no-op. Callers
// use it when a link is revoked so the directory does not keep showing it.
func (c *Client) RemoveDiscoverListingsForLinks(ctx context.Context, account nostr.PubKey, linkSigners []nostr.PubKey, at wire.Millis) (int, error) {
	if len(linkSigners) == 0 {
		return 0, nil
	}
	if c.cfg.Pool == nil {
		return 0, ErrNoPool
	}
	if len(c.cfg.Relays) == 0 {
		return 0, errors.New("client: no relays to read discover listings from")
	}
	wanted := make(map[nostr.PubKey]bool, len(linkSigners))
	for _, signer := range linkSigners {
		wanted[signer] = true
	}
	filter := nostr.Filter{
		Kinds:   []nostr.Kind{discover.KindCommunityAnnouncement},
		Authors: []nostr.PubKey{account},
	}
	var ids []nostr.ID
	for _, ev := range dedupeEvents(c.drainEvents(ctx, filter)) {
		ann, ok := discover.AnnouncementFromEvent(ev)
		if !ok || !wanted[ann.LinkSigner] {
			continue
		}
		ids = append(ids, ev.ID)
	}
	if len(ids) == 0 {
		return 0, nil
	}
	if _, err := c.RemoveDiscoverListings(ctx, account, ids, at); err != nil {
		return 0, err
	}
	return len(ids), nil
}

// publishDiscoverEvent sends one directory event to every configured relay and
// requires each to accept it: a listing that reached only some relays would
// appear or vanish depending on which relay a reader happens to query.
func (c *Client) publishDiscoverEvent(ctx context.Context, ev nostr.Event) error {
	relays := append([]string(nil), c.cfg.Relays...)
	if len(relays) == 0 {
		return errors.New("client: no relays to publish the discover listing to")
	}
	return c.publishEventToAll(ctx, relays, ev)
}
