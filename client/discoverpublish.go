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
	if c.cfg.Pool == nil {
		return nostr.Event{}, ErrNoPool
	}
	signer, ok := c.accountSigner(account)
	if !ok {
		return nostr.Event{}, ErrNoAccount
	}
	if announcementID == (nostr.ID{}) {
		return nostr.Event{}, fmt.Errorf("%w: missing announcement id", ErrDiscoverListing)
	}
	if at == 0 {
		at = c.Now()
	}
	if at < 0 {
		return nostr.Event{}, fmt.Errorf("%w: negative timestamp", ErrDiscoverListing)
	}
	ev := nostr.Event{
		Kind:      nostr.KindDeletion,
		PubKey:    account,
		CreatedAt: nostr.Timestamp(int64(at) / 1000),
		Tags: nostr.Tags{
			{"e", announcementID.Hex()},
			{"k", fmt.Sprint(int(discover.KindCommunityAnnouncement))},
		},
	}
	if err := signer.SignEvent(ctx, &ev); err != nil {
		return nostr.Event{}, err
	}
	if err := c.publishDiscoverEvent(ctx, ev); err != nil {
		return nostr.Event{}, err
	}
	return ev, nil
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
