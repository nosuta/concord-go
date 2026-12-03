package client

import (
	"context"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/giftwrap"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

// DefaultChatTailLimit bounds how many of a community's newest chat wraps one
// tail probe accepts. It is deliberately small: unread only needs each
// channel's newest message, which the relay returns in the newest `limit`
// wraps across the whole author set.
const DefaultChatTailLimit = 200

// SyncChatTails fetches the newest Chat Plane wraps of every held channel's
// current epoch and stores the ones this store lacks, so the store-derived
// unread inputs (Session.LatestMessageAt, and therefore the rail and channel
// list badges) reflect messages that arrived while no live subscription
// covered the community.
//
// It is the bounded counterpart of Sync for unread: one coalesced relay request
// for all channels, no history backfill, no cursor movement, no folding, and no
// MessageEvents (replaying live traffic would flood a frontend). A frontend may
// therefore run it on a timer, which is what keeps a community that was not
// opened this session from showing stale unread until a channel is opened (that
// catch-up is a full-history SyncChannel).
func (s *Session) SyncChatTails(ctx context.Context, limit int) (int, error) {
	if s.client.cfg.Store == nil {
		return 0, ErrNoStore
	}
	if s.client.cfg.Pool == nil {
		return 0, ErrNoPool
	}
	if limit <= 0 {
		limit = DefaultChatTailLimit
	}
	scopes, err := s.scopes()
	if err != nil {
		return 0, err
	}
	chat := make([]planeScope, 0, len(scopes))
	for _, sc := range scopes {
		if sc.plane == community.PlaneChat && sc.hasChannel {
			chat = append(chat, sc)
		}
	}
	if len(chat) == 0 {
		return 0, nil
	}
	kinds := []nostr.Kind{nostr.KindGiftWrap, giftwrap.KindEphemeralWrap}
	filters := make([]nostr.Filter, 0, len(chat))
	channelOf := make(map[nostr.PubKey][32]byte, len(chat))
	for _, sc := range chat {
		filters = append(filters, nostr.Filter{
			Kinds:   kinds,
			Authors: []nostr.PubKey{sc.address},
			Limit:   limit,
		})
		channelOf[sc.address] = sc.channel
	}
	// A timer-driven probe used to re-fetch the newestLimit wraps of every
	// channel every tick even when the store already had them. When every
	// channel has a cached newest timestamp, bound the shared filter there (with
	// a small overlap for same-second late wraps) so relays return only what is
	// genuinely new. Filters must share Since to still coalesce into one
	// request, so one un-scanned channel keeps the unbounded fallback.
	if since, ok := s.chatProbeSinceLocked(chat); ok {
		for i := range filters {
			filters[i].Since = since
		}
	}

	var batch []store.Event
	affected := make(map[[32]byte]struct{}, len(chat))
	add := func(evt nostr.Event) {
		channel, ok := channelOf[evt.PubKey]
		if !ok || !evt.CheckID() {
			return
		}
		batch = append(batch, store.Event{Scope: s.scope(evt.PubKey), Event: evt})
		affected[channel] = struct{}{}
	}
	drain := func(events <-chan nostr.RelayEvent) {
		for ev := range events {
			add(ev.Event)
		}
	}
	// The pool's batched fetch coalesces the per-channel author filters into one
	// relay request, which is what keeps a timer-driven probe cheap. A pool
	// without it falls back to one bounded fetch per channel.
	if batchFetcher, ok := s.client.cfg.Pool.(store.BatchFetcher); ok {
		drain(batchFetcher.FetchManyFilters(ctx, s.relays, filters, nostr.SubscriptionOptions{}))
	} else {
		for _, filter := range filters {
			if err := ctx.Err(); err != nil {
				return 0, err
			}
			drain(s.client.cfg.Pool.FetchMany(ctx, s.relays, filter, nostr.SubscriptionOptions{}))
		}
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if len(batch) == 0 {
		return 0, nil
	}
	stored, err := s.client.cfg.Store.PutNew(ctx, batch...)
	if err != nil {
		return stored, err
	}
	if stored == 0 {
		return 0, nil
	}
	// LatestMessageAt answers from its cache until it is invalidated, so the
	// channels that gained wraps must rescan.
	s.forgetLatest(ctx, affected)
	return stored, nil
}

// chatProbeSinceLocked derives a common Since for the timer-driven tail probe.
// It returns ok=false when any channel has no cached newest timestamp, because
// a shared Since has to be safe for every filter in the coalesced request.
func (s *Session) chatProbeSinceLocked(channels []planeScope) (nostr.Timestamp, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var since nostr.Timestamp
	for _, sc := range channels {
		entry, ok := s.latest[sc.channel]
		if !ok || !entry.cached || entry.at <= 0 {
			return 0, false
		}
		at := nostr.Timestamp(entry.at / 1000)
		if since == 0 || at < since {
			since = at
		}
	}
	if since == 0 {
		return 0, false
	}
	// Re-read a two-minute overlap so a wrap dated in the same second as the
	// cached newest message is not skipped (relays filter with second
	// precision, and clocks can land slightly behind).
	const overlap = 120
	if since > overlap {
		since -= overlap
	} else {
		since = 1
	}
	return since, true
}
