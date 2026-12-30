package client

import (
	"context"
	"errors"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/pins"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// Pin errors.
var (
	// ErrMessageNotFound reports a pin target that is not in the local store
	// for the channel, so its seal and one-shot keys cannot be carried.
	ErrMessageNotFound = errors.New("client: message not found in local history")
	// ErrPinsFull reports a Pin List already at CORD-04 §7's ceiling.
	ErrPinsFull = errors.New("client: pin list is full")
	// ErrNotPinned reports an unpin of a message that is not pinned.
	ErrNotPinned = errors.New("client: message is not pinned")
)

// PinnedMessage is one verified Pin List entry: the original message, or its
// author's latest bundled edit (CORD-04 §7). The content is readable without
// the account's keys because the pin carries the message's own seal and
// one-shot keys.
type PinnedMessage struct {
	Community [32]byte
	Channel   [32]byte
	Author    nostr.PubKey
	Content   string
	At        wire.Millis
	ID        nostr.ID
	// Edited reports whether Content reflects a bundled author edit.
	Edited bool
	// Emojis are the message's NIP-30 custom emoji definitions (or the edit's
	// when one is bundled), so a pin renders `:shortcode:` like the timeline.
	Emojis []CustomEmoji
}

// PinMessage adds a stored message to its channel's Pin List, publishing a new
// vsk 11 edition (CORD-04 §7). Pinning an already-pinned message is a no-op.
func (s *Session) PinMessage(ctx context.Context, channelID [32]byte, messageID nostr.ID) error {
	if s.client.cfg.Store == nil {
		return ErrNoStore
	}
	state, err := s.pinState(ctx, channelID)
	if err != nil {
		return err
	}
	for _, entry := range state.list.Entries {
		rumor, err := pins.OpenSeal(entry, channelID)
		if err == nil && rumor.ID == messageID {
			return nil // already pinned
		}
	}
	if len(state.list.Entries) >= pins.MaxEntries {
		return ErrPinsFull
	}
	entry, err := s.pinEntry(ctx, channelID, messageID)
	if err != nil {
		return err
	}
	state.list.Entries = append(state.list.Entries, entry)
	return s.publishPins(ctx, state)
}

// UnpinMessage removes a message from its channel's Pin List. Unpinning a
// message that is not pinned is a no-op.
func (s *Session) UnpinMessage(ctx context.Context, channelID [32]byte, messageID nostr.ID) error {
	state, err := s.pinState(ctx, channelID)
	if err != nil {
		return err
	}
	kept := make([]pins.Entry, 0, len(state.list.Entries))
	for _, entry := range state.list.Entries {
		rumor, err := pins.OpenSeal(entry, channelID)
		if err == nil && rumor.ID == messageID {
			continue
		}
		kept = append(kept, entry)
	}
	if len(kept) == len(state.list.Entries) {
		return nil // not pinned
	}
	state.list.Entries = kept
	return s.publishPins(ctx, state)
}

// Pins returns the channel's verified pinned messages in list order. Entries
// that fail verification (or an unreadable list) are skipped.
func (s *Session) Pins(ctx context.Context, channelID [32]byte) ([]PinnedMessage, error) {
	state, err := s.pinState(ctx, channelID)
	if err != nil {
		return nil, err
	}
	out := make([]PinnedMessage, 0, len(state.list.Entries))
	for _, entry := range state.list.Entries {
		rumor, err := pins.OpenSeal(entry, channelID)
		if err != nil {
			continue
		}
		edited := false
		emojis := emojiTagsOf(rumor.Tags)
		if edit, err := pins.OpenEdit(entry, channelID); err == nil {
			rumor.Content = edit.Content
			edited = true
			// A bundled edit restates the definitions it needs, so when it
			// carries any they replace the original's, like the content does.
			if editEmojis := emojiTagsOf(edit.Tags); len(editEmojis) > 0 {
				emojis = editEmojis
			}
		}
		at, err := wire.ParseMS(rumor)
		if err != nil {
			at = wire.Millis(int64(rumor.CreatedAt) * 1000)
		}
		out = append(out, PinnedMessage{
			Community: s.communityID,
			Channel:   channelID,
			Author:    rumor.PubKey,
			Content:   rumor.Content,
			At:        at,
			ID:        rumor.ID,
			Edited:    edited,
			Emojis:    emojis,
		})
	}
	return out, nil
}

// pinState is one channel's Pin List plus the material needed to extend it:
// the current list, the channel (private lists are sealed), and the head
// version its next edition must climb from.
type pinState struct {
	list    pins.List
	convKey [32]byte
	channel community.Channel
	version uint64
	prev    *[32]byte
}

// pinState loads and verifies the channel's Pin List. Callers must hold no
// session lock.
func (s *Session) pinState(_ context.Context, channelID [32]byte) (pinState, error) {
	s.mu.Lock()
	ch, ok := s.channels[channelID]
	head, hash, hasHead := s.state.Fold.Head(community.PinsLocator(s.communityID, channelID))
	s.mu.Unlock()
	if !ok {
		return pinState{}, ErrUnknownChannel
	}
	keys, err := community.ChatKeys(s.access, ch)
	if err != nil {
		return pinState{}, err
	}
	state := pinState{convKey: keys.ConvKey, channel: ch, version: 1}
	if hasHead {
		state.version = head.Version + 1
		prev := hash
		state.prev = &prev
		list, err := pins.Open(head.Content, keys.ConvKey)
		if err != nil {
			return pinState{}, err
		}
		state.list = list
	}
	return state, nil
}

// pinEntry finds a stored message in the channel's Chat Plane and renders the
// Pin List entry: the original seal plus the one-shot keys that open it.
func (s *Session) pinEntry(ctx context.Context, channelID [32]byte, messageID nostr.ID) (pins.Entry, error) {
	sc, ok := s.chatScopeFor(channelID)
	if !ok {
		return pins.Entry{}, ErrUnknownChannel
	}
	// Stream the scope: the entry needs the wrap's seal, which the opened
	// read does not carry, and materializing every wrap of the channel just
	// to find one message was a whole-scope peak on the Web worker.
	var (
		entry  pins.Entry
		found  bool
		keyErr error
	)
	errFound := errors.New("client: pin target found")
	err := s.streamStoredOpened(ctx, sc, store.Query{}, func(ev store.OpenedEvent) error {
		opened, err := stream.OpenStoredEvent(ev.Event, sc.keys)
		if err != nil || opened.Rumor.ID != messageID {
			return nil
		}
		keys, err := pins.OneShotKeys(sc.keys.ConvKey, opened.Seal)
		if err != nil {
			keyErr = err
			return errFound
		}
		entry = pins.Entry{Seal: opened.Seal, Keys: keys}
		found = true
		return errFound
	})
	if keyErr != nil {
		return pins.Entry{}, keyErr
	}
	if err != nil && !errors.Is(err, errFound) {
		return pins.Entry{}, err
	}
	if !found {
		return pins.Entry{}, ErrMessageNotFound
	}
	return entry, nil
}

// publishPins renders and publishes the channel's updated Pin List as a vsk 11
// Control edition.
func (s *Session) publishPins(ctx context.Context, state pinState) error {
	var content []byte
	var err error
	if state.channel.Private {
		content, err = state.list.Seal(state.channel.Epoch, state.convKey)
	} else {
		content, err = state.list.EntriesPlaintext()
	}
	if err != nil {
		return err
	}
	ts, err := timestamp(wire.Millis(s.client.cfg.Now().UnixMilli()))
	if err != nil {
		return err
	}
	rumor, err := s.buildControl(func(vac *community.Vac) (nostr.Event, error) {
		return pins.Rumor(s.account, s.communityID, state.channel.ID, state.version, state.prev, content, vac, ts)
	})
	if err != nil {
		return err
	}
	_, err = s.PublishControl(ctx, rumor)
	return err
}
