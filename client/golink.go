package client

import (
	"context"
	"errors"
	"fmt"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/golink"
	"github.com/nosuta/nostr"
)

// ErrLinkCommunity reports that a go link names a community this account has
// not joined (no open session).
var ErrLinkCommunity = errors.New("client: link community is not joined")

// ErrLinkChannel reports that a go link names a channel the account does not
// hold or may not view.
var ErrLinkChannel = errors.New("client: link channel is not accessible")

// GoLinkTarget is the local destination resolved from a go link. Link is the
// parsed payload; Session is the open community session; Channel is set for
// channel links when the account can open it; Message is set when the link
// names a stored chat or thread-reply message.
type GoLinkTarget struct {
	Link    golink.Link
	Session *Session
	Channel *community.Channel
	Message *HistoryMessage
}

// ResolveGoLink parses a go link and resolves it against the account's open
// sessions and local store. It never touches the network: the link carries
// only ids, so an unjoined community or an inaccessible channel fails with
// ErrLinkCommunity / ErrLinkChannel. A DM link (#m/…) parses and returns its
// payload without a session.
func (c *Client) ResolveGoLink(ctx context.Context, account nostr.PubKey, raw string) (GoLinkTarget, error) {
	link, err := golink.Parse(raw)
	if err != nil {
		return GoLinkTarget{}, err
	}
	if link.DM {
		return GoLinkTarget{Link: link}, nil
	}
	session, ok := c.SessionFor(account, link.Community)
	if !ok {
		return GoLinkTarget{}, fmt.Errorf("%w: %x", ErrLinkCommunity, link.Community[:4])
	}
	target := GoLinkTarget{Link: link, Session: session}
	if link.Channel == nil {
		return target, nil
	}
	var found community.Channel
	known := false
	for _, ch := range session.Channels() {
		if ch.ID == *link.Channel {
			found, known = ch, true
			break
		}
	}
	if !known {
		return target, fmt.Errorf("%w: channel %x", ErrLinkChannel, link.Channel[:4])
	}
	if !found.Private {
		perms := session.ChannelPermissions(account, found.ID)
		if perms != ^uint64(0) && perms&community.PermViewChannel == 0 {
			return target, fmt.Errorf("%w: missing VIEW_CHANNEL", ErrLinkChannel)
		}
	}
	target.Channel = &found
	if link.Message != nil {
		message, ok, err := session.MessageByID(ctx, found.ID, nostr.ID(*link.Message))
		if err != nil {
			return target, err
		}
		if ok {
			target.Message = &message
		}
	}
	return target, nil
}
