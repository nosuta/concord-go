package client

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/ordering"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// OrderedChannels returns the session's channels ordered by the CORD-03 §2
// convention: the protocol `position` rank key from folded ChannelMetadata,
// then Armada-era custom/legacy keys for old data, then name and channel_id.
func (s *Session) OrderedChannels() []community.Channel {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.channelsLocked()
	s.sortByOrderLocked(out)
	return out
}

// OrderedSessions returns the open sessions ordered by the shared convention:
// each community's Community List rail-order key (CORD-02 §8), then the
// community id. Frontends use it to order the community rail.
func (c *Client) OrderedSessions() []*Session {
	sessions := c.Sessions()
	sort.SliceStable(sessions, func(i, j int) bool {
		return ordering.Less(sessionOrderItem(sessions[i]), sessionOrderItem(sessions[j]))
	})
	return sessions
}

// accountOrderedSessions filters OrderedSessions to one account, preserving
// the rail order.
func (c *Client) accountOrderedSessions(account nostr.PubKey) []*Session {
	all := c.OrderedSessions()
	out := make([]*Session, 0, len(all))
	for _, s := range all {
		if s.Account() == account {
			out = append(out, s)
		}
	}
	return out
}

func sessionOrderItem(s *Session) ordering.Item {
	key := s.Order()
	id := s.CommunityID()
	return ordering.Item{
		Key:    key,
		HasKey: key != "",
		ID:     hex.EncodeToString(id[:]),
	}
}

// sortByOrderLocked sorts channels by the shared order convention. Callers
// hold s.mu.
func (s *Session) sortByOrderLocked(chans []community.Channel) {
	sort.SliceStable(chans, func(i, j int) bool {
		return ordering.Less(s.orderItemLocked(chans[i]), s.orderItemLocked(chans[j]))
	})
}

// orderItemLocked projects a channel into an ordering.Item. Callers hold s.mu.
func (s *Session) orderItemLocked(ch community.Channel) ordering.Item {
	meta := s.state.Channel[ch.ID]
	key, hasKey := meta.Position(), false
	if key != "" {
		hasKey = true
	} else {
		key, hasKey = ordering.Get(meta.Custom) // legacy migration source
	}
	pos, hasPos := ordering.LegacyPosition(meta.Custom)
	return ordering.Item{
		Key:    key,
		HasKey: hasKey,
		Pos:    pos,
		HasPos: hasPos,
		Name:   meta.Name,
		ID:     hex.EncodeToString(ch.ID[:]),
	}
}

// ChannelOrderKey returns the protocol rank key folded for a channel, if any.
// It is informational for frontends; OrderedChannels already returns the
// display order.
func (s *Session) ChannelOrderKey(id [32]byte) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if key := s.state.Channel[id].Position(); key != "" {
		return key, true
	}
	return ordering.Get(s.state.Channel[id].Custom)
}

// MoveChannel places chID immediately between the before and after channels
// (either may be the zero id to mean the start or the end) by minting a
// fractional index and publishing a single channel edition (CORD-03 §2). When
// a held channel lacks an index (Armada-era data), every channel is backfilled
// once, so subsequent moves stay a one-edition write. The actor must hold
// MANAGE_CHANNELS.
func (s *Session) MoveChannel(ctx context.Context, chID, before, after [32]byte, at wire.Millis) error {
	if chID == before || chID == after {
		return fmt.Errorf("client: cannot move a channel next to itself")
	}
	// Fold the persisted Control Plane first: a session restored from its
	// channel key material may not have folded the editions that carry the
	// channel heads a move needs.
	if err := s.Load(ctx); err != nil && !errors.Is(err, ErrNoStore) {
		return err
	}
	keys, ordered, err := s.channelOrderKeys()
	if err != nil {
		return err
	}
	if !containsID(ordered, chID) {
		return ErrUnknownChannel
	}
	if !s.hasChannelMetadata(chID) {
		return fmt.Errorf("client: channel %x is not loaded yet; sync the community first", chID)
	}

	// Backfill once when any channel lacks a fractional index: assign evenly
	// spaced keys in the current display order. A held channel whose metadata
	// is not folded (a stale persisted key, a channel deleted by compaction)
	// is skipped rather than failing the reorder; it sorts by the fallback
	// until it loads.
	for _, ch := range ordered {
		if _, ok := keys[ch]; !ok {
			folded := s.foldedChannels(ordered)
			// Evenly spaced CORD-04 §3 rank keys ("V", "W", "X", ...).
			assigned := make([]string, 0, len(folded))
			key := ""
			for range folded {
				key, err = community.BetweenRank(key, "")
				if err != nil {
					return err
				}
				assigned = append(assigned, key)
			}
			for i, id := range folded {
				if err := s.setChannelOrder(ctx, id, assigned[i], at); err != nil {
					return err
				}
			}
			if keys, ordered, err = s.channelOrderKeys(); err != nil {
				return err
			}
			break
		}
	}

	beforeKey := ""
	if before != ([32]byte{}) {
		k, ok := keys[before]
		if !ok {
			return fmt.Errorf("client: unknown before channel %x", before)
		}
		beforeKey = k
	}
	afterKey := ""
	if after != ([32]byte{}) {
		k, ok := keys[after]
		if !ok {
			return fmt.Errorf("client: unknown after channel %x", after)
		}
		afterKey = k
	}
	key, err := community.BetweenRank(beforeKey, afterKey)
	if err != nil {
		return err
	}
	return s.setChannelOrder(ctx, chID, key, at)
}

// channelOrderKeys snapshots the held channels in display order together with
// the fractional index each already carries.
func (s *Session) channelOrderKeys() (map[[32]byte]string, [][32]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	chans := s.channelsLocked()
	s.sortByOrderLocked(chans)
	keys := make(map[[32]byte]string, len(chans))
	order := make([][32]byte, 0, len(chans))
	for _, ch := range chans {
		order = append(order, ch.ID)
		if item := s.orderItemLocked(ch); item.HasKey {
			keys[ch.ID] = item.Key
		}
	}
	return keys, order, nil
}

// hasChannelMetadata reports whether the folded Control Plane knows a channel.
func (s *Session) hasChannelMetadata(id [32]byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.state.Channel[id]
	return ok
}

// foldedChannels keeps, in order, the ids whose metadata the Control Plane has
// folded; the rest cannot be republished and are skipped by a backfill.
func (s *Session) foldedChannels(ids [][32]byte) [][32]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([][32]byte, 0, len(ids))
	for _, id := range ids {
		if _, ok := s.state.Channel[id]; ok {
			out = append(out, id)
		}
	}
	return out
}

// setChannelOrder republishes one channel definition with the fractional index
// merged in, preserving every other custom field (client/custom.go).
func (s *Session) setChannelOrder(ctx context.Context, chID [32]byte, key string, at wire.Millis) error {
	s.mu.Lock()
	meta, ok := s.state.Channel[chID]
	name := s.channelNameLocked(chID)
	s.mu.Unlock()
	if !ok {
		return ErrUnknownChannel
	}
	raw, err := json.Marshal(key)
	if err != nil {
		return err
	}
	def := community.ChannelDefinition{
		Name:    name,
		Private: meta.Private,
		// CORD-03 §2: position is a protocol field on ChannelMetadata,
		// round-tripped through Extra like other fields this client doesn't
		// interpret. The old custom key is only a migration read source.
		Extra: map[string]json.RawMessage{"position": raw},
	}
	_, err = s.UpdateChannel(ctx, chID, def, at)
	return err
}

func containsID(ids [][32]byte, want [32]byte) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}
