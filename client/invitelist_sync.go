package client

import (
	"bytes"
	"context"
	"encoding/json"
	"time"

	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/nostr"
)

// inviteListRecoveryInterval bounds how often one process tries to merge the
// published Invite List. It is a cross-device recovery path, not a hot read:
// the local blob stays authoritative between attempts.
const inviteListRecoveryInterval = 10 * time.Minute

// publishInviteList republishes the account's self-encrypted Invite List
// (CORD-05 §4) so a fresh device can rebuild its link tokens and signer
// secrets. Best effort: the local save already succeeded.
func (c *Client) publishInviteList(ctx context.Context, account nostr.PubKey, list invite.InviteList) {
	if c.cfg.Pool == nil || len(c.cfg.Relays) == 0 {
		return
	}
	keyer, ok := c.accountSigner(account)
	if !ok {
		return
	}
	ev, err := invite.InviteListEventWith(ctx, list, account, keyer, nostr.Timestamp(int64(c.Now())/1000))
	if err != nil {
		return
	}
	_ = c.publishEventToAll(ctx, c.cfg.Relays, ev)
}

// recoverInviteList merges the published copy into the local list, at most once
// per recovery window. A missing or unreadable copy leaves the local list
// untouched; a successful merge is persisted and republished so every device
// converges on the same token set.
func (c *Client) recoverInviteList(ctx context.Context, account nostr.PubKey, local invite.InviteList) invite.InviteList {
	if c.cfg.Pool == nil || len(c.cfg.Relays) == 0 {
		return local
	}
	if !c.claimInviteListRecovery(account) {
		return local
	}
	remote, ok := c.fetchPublishedInviteList(ctx, account)
	if !ok {
		return local
	}
	localJSON, errLocal := json.Marshal(local)
	merged := local
	merged.Merge(remote)
	mergedJSON, errMerged := json.Marshal(merged)
	if errLocal == nil && errMerged == nil && bytes.Equal(localJSON, mergedJSON) {
		return local
	}
	if err := c.saveInviteListLocal(ctx, account, merged); err != nil {
		return local
	}
	c.publishInviteList(ctx, account, merged)
	return merged
}

// claimInviteListRecovery reserves the next recovery attempt for account,
// returning false while a recent attempt is still fresh. Reserving before the
// fetch coalesces concurrent loads and keeps a failing relay from being hit on
// every invite operation.
func (c *Client) claimInviteListRecovery(account nostr.PubKey) bool {
	c.inviteListMu.Lock()
	defer c.inviteListMu.Unlock()
	now := c.cfg.Now()
	if last, ok := c.inviteListFetched[account]; ok && now.Sub(last) < inviteListRecoveryInterval {
		return false
	}
	c.inviteListFetched[account] = now
	return true
}

// fetchPublishedInviteList reads the newest kind-13303 event this account
// signed and opens it. Newest wins, matching the relay replaceable rule.
func (c *Client) fetchPublishedInviteList(ctx context.Context, account nostr.PubKey) (invite.InviteList, bool) {
	keyer, ok := c.accountSigner(account)
	if !ok {
		return invite.InviteList{}, false
	}
	filter := nostr.Filter{
		Kinds:   []nostr.Kind{invite.KindInviteList},
		Authors: []nostr.PubKey{account},
	}
	var newest nostr.Event
	for _, ev := range c.drainEvents(ctx, filter) {
		if newest.ID == (nostr.ID{}) || ev.CreatedAt > newest.CreatedAt ||
			(ev.CreatedAt == newest.CreatedAt && ev.ID.Hex() > newest.ID.Hex()) {
			newest = ev
		}
	}
	if newest.ID == (nostr.ID{}) {
		return invite.InviteList{}, false
	}
	list, err := invite.OpenInviteListEventWith(ctx, newest, account, keyer)
	if err != nil {
		return invite.InviteList{}, false
	}
	return list, true
}
