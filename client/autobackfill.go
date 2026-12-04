package client

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// joinBackfillWindow bounds the joins that trigger an automatic key delivery.
// A join folded long after it happened is history; backfilling every past
// member on a fresh load would be a burst, so only a live join asks for keys.
const joinBackfillWindow = 10 * time.Minute

// noteGainedViewsLocked queues the members a control edition newly entitled.
// Only the edition's author acts: every other session folding the same edition
// would publish the same deliveries, and the author is the one who made the
// grant (so it must be online). Callers hold s.mu.
func (s *Session) noteGainedViewsLocked(before map[nostr.PubKey]map[[32]byte]bool, author nostr.PubKey) {
	if author != s.account || len(before) == 0 {
		return
	}
	for member, views := range before {
		for id, could := range views {
			if could || !s.canViewLocked(member, id) {
				continue
			}
			ch, ok := s.channels[id]
			if !ok || !ch.Private || ch.Key == nil {
				continue
			}
			if s.autoBackfill[id] == nil {
				s.autoBackfill[id] = map[nostr.PubKey]bool{}
			}
			s.autoBackfill[id][member] = true
		}
	}
}

// drainAutoBackfill delivers the keys queued by a local permission gain. It is
// called after the control edition has landed, with no session lock held,
// because each delivery is a relay round-trip. Callers must not hold s.mu.
func (s *Session) drainAutoBackfill(ctx context.Context, at wire.Millis) {
	if s.client.cfg.Store == nil {
		return
	}
	s.mu.Lock()
	if len(s.autoBackfill) == 0 {
		s.mu.Unlock()
		return
	}
	queued := s.autoBackfill
	s.autoBackfill = map[[32]byte]map[nostr.PubKey]bool{}
	s.mu.Unlock()

	for channelID, set := range queued {
		members := make([]nostr.PubKey, 0, len(set))
		for member := range set {
			members = append(members, member)
		}
		if _, err := s.backfillChannelAccess(ctx, channelID, members, at); err != nil &&
			!errors.Is(err, ErrUnknownChannel) {
			s.emitError("channel-backfill", err)
		}
	}
}

// backfillMemberChannels delivers a Channel's current key to one member. It is
// the join-time counterpart to drainAutoBackfill and runs with no lock held.
func (s *Session) backfillMemberChannels(ctx context.Context, channelIDs [][32]byte, member nostr.PubKey, at wire.Millis) {
	if s.client.cfg.Store == nil || len(channelIDs) == 0 {
		return
	}
	for _, channelID := range channelIDs {
		if _, err := s.backfillChannelAccess(ctx, channelID, []nostr.PubKey{member}, at); err != nil &&
			!errors.Is(err, ErrUnknownChannel) {
			s.emitError("channel-backfill", err)
		}
	}
}

// joinBackfillChannelsLocked returns the held private Channels a recent join
// is entitled to, when this session should deliver the keys. The owner and the
// invite's attributed creator act; every other member session would otherwise
// duplicate the delivery. Callers hold s.mu.
func (s *Session) joinBackfillChannelsLocked(rumor nostr.Event) [][32]byte {
	if rumor.Kind != community.KindJoinLeave || rumor.Content != "join" {
		return nil
	}
	if rumor.PubKey == s.account {
		return nil // the joining account cannot deliver its own first key
	}
	at, err := wire.ParseMS(rumor)
	if err != nil || at <= 0 {
		return nil
	}
	if s.client.Now()-at > wire.Millis(joinBackfillWindow/time.Millisecond) {
		return nil
	}
	if !s.mayBackfillJoinLocked(rumor) {
		return nil
	}
	var out [][32]byte
	for id, ch := range s.channels {
		if ch.Private && ch.Key != nil && s.canViewLocked(rumor.PubKey, id) {
			out = append(out, id)
		}
	}
	return out
}

// mayBackfillJoinLocked reports whether this session is one of the accounts
// that should answer a join. The invite attribution is self-reported and only
// used to spread the courtesy delivery, never for access. Callers hold s.mu.
func (s *Session) mayBackfillJoinLocked(rumor nostr.Event) bool {
	if s.account == s.access.Identity.Owner {
		return true
	}
	for _, tag := range rumor.Tags {
		if len(tag) >= 3 && tag[0] == "invite" && strings.EqualFold(tag[1], s.account.Hex()) {
			return true
		}
	}
	return false
}
