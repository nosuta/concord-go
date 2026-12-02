package client

import (
	"context"
	"encoding/hex"
	"time"

	"github.com/nosuta/concord-go/pkg/communitylist"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// localForgetTimeout bounds the local cleanup of a leave/forget. It runs on a
// context detached from the network budget, so a slow or rejecting relay that
// consumes the caller's deadline cannot leave the local records half-dropped.
const localForgetTimeout = 5 * time.Second

// LeaveCommunity makes the local account depart a community: it publishes the
// Guestbook Leave (CORD-05 §2) and retires the membership with a Community
// List tombstone (CORD-02 §8) so other devices of the same key do not re-adopt
// it, then forgets the session's local records.
//
// Both network notices are best-effort. A relay that does not support Concord
// (rejecting the Guestbook or Community List kind) or demands a NIP-42 auth
// this account cannot satisfy must not trap the user in the community: leaving
// is a local decision, so the local records are dropped even when no relay
// accepts. An error is returned only when that local cleanup fails.
func (c *Client) LeaveCommunity(ctx context.Context, account nostr.PubKey, communityID [32]byte, at wire.Millis) error {
	if _, ok := c.accountSigner(account); !ok {
		return ErrNoAccount
	}
	// Courtesy notice to the community. Ignore its error: an unsupported relay
	// rejects the Guestbook kind and the user still expects to leave.
	if session, ok := c.SessionFor(account, communityID); ok {
		_ = session.SendLeave(ctx, at)
	}
	// Retire the membership for the key's other devices. This is best-effort
	// too: the tombstone is published to the account's own relays (never the
	// community's), and a relay that rejects it must not block the local leave.
	tombstone := communitylist.Tombstone{
		CommunityID: communityID,
		RemovedAt:   int64(at / 1000),
	}
	_ = c.publishCommunityListOutbox(ctx, account, nostr.Timestamp(at/1000), []communitylist.Tombstone{tombstone})
	// The local cleanup must complete even if the network notices consumed the
	// caller's deadline (or the caller cancelled): detach it.
	forgetCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), localForgetTimeout)
	defer cancel()
	if err := c.forgetCommunity(forgetCtx, account, communityID); err != nil {
		return err
	}
	// Record the leave locally too. A relay that still serves the pre-leave
	// Community List must not resurrect the community on the next background
	// sync, even when no relay accepted the tombstone.
	_ = c.addLocalTombstones(forgetCtx, account, tombstone)
	return nil
}

// ForgetAccount retires every community membership of account with a Community
// List tombstone (CORD-02 §8) so the key's other devices stop re-adopting
// them, then drops the account's local session records. It is the broadcast
// half of deleting a local account and does not send Guestbook Leaves.
//
// Like LeaveCommunity, the tombstone publish is best-effort: a relay that does
// not support Concord must not stop the user from deleting the local account.
// An error is returned only when dropping a local record fails.
func (c *Client) ForgetAccount(ctx context.Context, account nostr.PubKey, at wire.Millis) error {
	if _, ok := c.accountSigner(account); !ok {
		return ErrNoAccount
	}
	var ids [][32]byte
	for _, session := range c.Sessions() {
		if session.Account() == account {
			ids = append(ids, session.CommunityID())
		}
	}
	if len(ids) == 0 {
		return nil
	}
	tombstones := make([]communitylist.Tombstone, 0, len(ids))
	for _, id := range ids {
		tombstones = append(tombstones, communitylist.Tombstone{
			CommunityID: id,
			RemovedAt:   int64(at / 1000),
		})
	}
	// Best-effort: the local records are dropped even if no relay accepts the
	// tombstone, so deleting an account on an unsupported relay still works.
	_ = c.publishCommunityListOutbox(ctx, account, nostr.Timestamp(at/1000), tombstones)
	forgetCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), localForgetTimeout)
	defer cancel()
	for _, id := range ids {
		if err := c.forgetCommunity(forgetCtx, account, id); err != nil {
			return err
		}
	}
	return nil
}

// forgetCommunity closes a session and drops its persisted access, channel
// keys, and index entry. It has no network side effect; callers publish the
// Leave and tombstone first.
func (c *Client) forgetCommunity(ctx context.Context, account nostr.PubKey, communityID [32]byte) error {
	if session, ok := c.SessionFor(account, communityID); ok {
		_ = session.Close()
	}
	if c.cfg.Store == nil {
		return nil
	}
	if err := c.cfg.Store.DeleteBlob(ctx, accessKey(communityID, account)); err != nil {
		return err
	}
	if err := c.cfg.Store.DeleteBlob(ctx, channelsKey(communityID, account)); err != nil {
		return err
	}
	refs, err := c.loadRefs(ctx)
	if err != nil {
		return err
	}
	key := hex.EncodeToString(communityID[:])
	kept := make([]sessionRef, 0, len(refs))
	for _, ref := range refs {
		if ref.Community == key && ref.Account == account.Hex() {
			continue
		}
		kept = append(kept, ref)
	}
	return c.saveRefs(ctx, kept)
}
