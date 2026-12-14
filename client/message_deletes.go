package client

import (
	"context"
	"strconv"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

// deleteRef names one message targeted by a NIP-09 kind-5 delete together with
// the delete's author. Matching the delete author to the message author keeps a
// delete from hiding someone else's post.
type deleteRef struct {
	target nostr.ID
	author nostr.PubKey
}

// DeleteMessage removes this account's own chat message by publishing a NIP-09
// kind-5 delete on the channel's Chat Plane. The delete names the message's
// rumor id in an `e` tag and its kind in a `k` tag, matching the reaction
// retraction shape. It returns the outer wrap and folds the delete locally so
// the removal is emitted like any other message removal.
func (s *Session) DeleteMessage(ctx context.Context, channelID [32]byte, messageID nostr.ID) (nostr.Event, error) {
	if messageID == (nostr.ID{}) {
		return nostr.Event{}, ErrMessageTarget
	}
	kind := s.client.chatKind()
	if target, found, err := s.findRumorByID(ctx, channelID, messageID); err == nil && found {
		if target.PubKey != s.account {
			return nostr.Event{}, ErrMessageAuthor
		}
		if target.Kind == DefaultThreadKind {
			kind = DefaultThreadKind
		}
	}
	tags := nostr.Tags{
		{"e", messageID.Hex()},
		{"k", strconv.FormatUint(uint64(kind), 10)},
	}
	set, rumor, err := s.buildChatRumor(channelID, DefaultDeleteKind, "", s.client.Now(), 0, tags)
	if err != nil {
		return nostr.Event{}, err
	}
	wrap, err := s.publish(ctx, community.PlaneChat, set, rumor, nil)
	if err != nil {
		return nostr.Event{}, err
	}
	s.mu.Lock()
	s.applyChatLocked(channelID, rumor)
	s.mu.Unlock()
	return wrap, nil
}

// isMessageDelete reports whether a kind-5 delete is a message deletion rather
// than a reaction retraction. A reaction retraction is identified by its `k`
// tag of "7"; a missing or other numeric `k` is handled as a message delete
// (the target author check decides whether it applies).
func isMessageDelete(rumor nostr.Event) bool {
	return rumor.Kind == DefaultDeleteKind && !isReactionDelete(rumor)
}

// noteMessageDelete folds a delete rumor's targets into a delete set for a
// history read. It returns whether any target was recorded.
func noteMessageDelete(deletes map[deleteRef]struct{}, rumor nostr.Event) bool {
	if !isMessageDelete(rumor) {
		return false
	}
	added := false
	for _, id := range deleteTargets(rumor) {
		deletes[deleteRef{target: id, author: rumor.PubKey}] = struct{}{}
		added = true
	}
	return added
}

// messageDeleted reports whether a message was deleted by its own author in
// the supplied delete set.
func messageDeleted(deletes map[deleteRef]struct{}, id nostr.ID, author nostr.PubKey) bool {
	if len(deletes) == 0 {
		return false
	}
	_, ok := deletes[deleteRef{target: id, author: author}]
	return ok
}

// deleteFilter returns the in-memory delete set plus any deletes found while
// scanning stored rows. Callers add rows with noteMessageDelete.
func (s *Session) deleteFilter() map[deleteRef]struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.deletedMessages) == 0 {
		return map[deleteRef]struct{}{}
	}
	out := make(map[deleteRef]struct{}, len(s.deletedMessages))
	for ref := range s.deletedMessages {
		out[ref] = struct{}{}
	}
	return out
}

// filterDeletedMessages removes messages deleted by their own author.
func filterDeletedMessages(messages []HistoryMessage, deletes map[deleteRef]struct{}) []HistoryMessage {
	if len(deletes) == 0 || len(messages) == 0 {
		return messages
	}
	out := messages[:0]
	for _, message := range messages {
		if messageDeleted(deletes, message.ID, message.Author) {
			continue
		}
		out = append(out, message)
	}
	return out
}

// applyMessageDeleteLocked folds a NIP-09 message delete into the session's
// delete set and emits MessageRetractedEvent for a fresh delete. Callers hold
// s.mu.
func (s *Session) applyMessageDeleteLocked(channelID [32]byte, rumor nostr.Event) {
	if !isMessageDelete(rumor) {
		return
	}
	at := rumorMillis(rumor)
	fresh := at >= s.liveSince-backfillSlack
	if s.deletedMessages == nil {
		s.deletedMessages = map[deleteRef]struct{}{}
	}
	for _, id := range deleteTargets(rumor) {
		s.deletedMessages[deleteRef{target: id, author: rumor.PubKey}] = struct{}{}
		if fresh {
			s.client.bus.Publish(MessageRetractedEvent{
				Community: s.communityID,
				Channel:   channelID,
				ID:        id,
				Author:    rumor.PubKey,
			})
		}
	}
	// The newest-message cache may have pointed at the deleted post; drop it so
	// the next unread/channel-list scan recomputes from the store (the stored
	// delete wrap changes the persisted watermark's newest id as well).
	delete(s.latest, channelID)
	// A deleted threaded reply changes its root's count; invalidate the cached
	// thread aggregates so the next summary rescans the store.
	delete(s.threadBuilt, channelID)
}

// messageWasDeleted reports whether a stored message was deleted by its own
// author, scanning the channel's newest stored wraps for a matching kind-5
// delete. It is used by single-message lookups (MessageByID) that do not read
// history pages.
func (s *Session) messageWasDeleted(ctx context.Context, channelID [32]byte, id nostr.ID, author nostr.PubKey) (bool, error) {
	if messageDeleted(s.deleteFilter(), id, author) {
		return true, nil
	}
	scopes := s.chatScopesFor(channelID)
	for _, sc := range scopes {
		rows, err := s.queryOpened(ctx, sc, store.Query{Limit: DefaultThreadScan, Descending: true})
		if err != nil {
			return false, err
		}
		for _, row := range rows {
			if !row.HasRumor || !isMessageDelete(row.Rumor) {
				continue
			}
			for _, target := range deleteTargets(row.Rumor) {
				if target == id && row.Rumor.PubKey == author {
					return true, nil
				}
			}
		}
	}
	return false, nil
}
