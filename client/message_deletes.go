package client

import (
	"context"
	"strconv"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

// messageDeletes maps a message targeted by a NIP-09 kind-5 delete to the
// set of accounts whose delete named it. A delete only hides the message
// when its author is the message's author (an author self-delete) or an
// authorized moderator (see canModerateDeleteLocked); matching the delete
// author to the message author keeps an ordinary delete from hiding someone
// else's post.
type messageDeletes map[nostr.ID]map[nostr.PubKey]struct{}

// DeleteMessage removes a chat message by publishing a NIP-09 kind-5 delete
// on the channel's Chat Plane. The delete names the message's rumor id in an
// `e` tag and its kind in a `k` tag, matching the reaction retraction shape.
// It returns the outer wrap and folds the delete locally so the removal is
// emitted like any other message removal. The account must be the message's
// author or an authorized moderator (canModerateDeleteLocked); a target
// outside the local scan cannot be judged and publishes unchecked, leaving
// receivers to apply the same rule.
func (s *Session) DeleteMessage(ctx context.Context, channelID [32]byte, messageID nostr.ID) (nostr.Event, error) {
	if messageID == (nostr.ID{}) {
		return nostr.Event{}, ErrMessageTarget
	}
	kind := s.client.chatKind()
	if target, found, err := s.findRumorByID(ctx, channelID, messageID); err == nil && found {
		s.mu.Lock()
		authorized := s.canModerateDeleteLocked(channelID, s.account, target.PubKey)
		s.mu.Unlock()
		if !authorized {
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

// canModerateDeleteLocked reports whether deleter may delete author's
// message in channelID under the current folded roster: the author always
// may; the community owner may delete anyone's; anyone else must hold
// MANAGE_MESSAGES in the channel (server-wide or by channel overwrite,
// CORD-04 §8) and strictly outrank the author, so the owner's and higher
// ranked members' posts are immune (CORD-04 §3: equal cannot act on equal,
// a roleless member outranks nobody). Before Roles v2 a channel overwrite
// carries no MANAGE_MESSAGES grant (and lacking the v2 VIEW_CHANNEL bit
// would clear it), so the server-wide standing decides there. Authority is
// judged against the roster as it stands, with no grandfathering, like
// CanReviewJoinRequests. Callers hold s.mu.
func (s *Session) canModerateDeleteLocked(channelID [32]byte, deleter, author nostr.PubKey) bool {
	if deleter == author {
		return true
	}
	if deleter == s.access.Identity.Owner {
		return true
	}
	if s.state == nil {
		return false
	}
	held := false
	if s.state.Roster.RolesV2Active() {
		held = s.state.CanInChannel(deleter, channelID, community.PermManageMessages)
	} else {
		_, perms := s.state.Roster.Rank(deleter)
		held = perms&community.PermManageMessages == community.PermManageMessages
	}
	if !held {
		return false
	}
	actorPos, _ := s.state.Roster.Rank(deleter)
	if actorPos == ^uint32(0) {
		return false
	}
	targetPos, _ := s.state.Roster.Rank(author)
	return actorPos < targetPos
}

// deletePair keys one cached delete-authority verdict.
type deletePair struct {
	deleter nostr.PubKey
	author  nostr.PubKey
}

// deleteAuthorizer returns the moderator predicate for one history scan in
// channelID, caching verdicts per (deleter, author) pair for the scan. The
// predicate locks per uncached verdict, so callers must not hold s.mu.
func (s *Session) deleteAuthorizer(channelID [32]byte) func(deleter, author nostr.PubKey) bool {
	cache := map[deletePair]bool{}
	return func(deleter, author nostr.PubKey) bool {
		if deleter == author {
			return true
		}
		key := deletePair{deleter: deleter, author: author}
		if verdict, ok := cache[key]; ok {
			return verdict
		}
		s.mu.Lock()
		verdict := s.canModerateDeleteLocked(channelID, deleter, author)
		s.mu.Unlock()
		cache[key] = verdict
		return verdict
	}
}

// deleteAuthorizerLocked is deleteAuthorizer for callers already holding
// s.mu: verdicts read the folded state directly, with no locking.
func (s *Session) deleteAuthorizerLocked(channelID [32]byte) func(deleter, author nostr.PubKey) bool {
	cache := map[deletePair]bool{}
	return func(deleter, author nostr.PubKey) bool {
		if deleter == author {
			return true
		}
		key := deletePair{deleter: deleter, author: author}
		if verdict, ok := cache[key]; ok {
			return verdict
		}
		verdict := s.canModerateDeleteLocked(channelID, deleter, author)
		cache[key] = verdict
		return verdict
	}
}

// noteMessageDelete folds a delete rumor's targets into a delete set for a
// history read. It returns whether any target was recorded.
func noteMessageDelete(deletes messageDeletes, rumor nostr.Event) bool {
	if !isMessageDelete(rumor) {
		return false
	}
	added := false
	for _, id := range deleteTargets(rumor) {
		deleters := deletes[id]
		if deleters == nil {
			deleters = map[nostr.PubKey]struct{}{}
			deletes[id] = deleters
		}
		deleters[rumor.PubKey] = struct{}{}
		added = true
	}
	return added
}

// messageDeleted reports whether a message was effectively deleted in the
// supplied delete set: by its own author, or by a deleter the authorized
// predicate judges a moderator in the message's channel.
func messageDeleted(deletes messageDeletes, id nostr.ID, author nostr.PubKey, authorized func(deleter, author nostr.PubKey) bool) bool {
	deleters, ok := deletes[id]
	if !ok {
		return false
	}
	if _, byAuthor := deleters[author]; byAuthor {
		return true
	}
	for deleter := range deleters {
		if deleter != author && authorized != nil && authorized(deleter, author) {
			return true
		}
	}
	return false
}

// deleteFilter returns a copy of the in-memory delete set. Callers add
// deletes found while scanning stored rows with noteMessageDelete, so the
// per-target deleter sets are copied too.
func (s *Session) deleteFilter() messageDeletes {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.deletedMessages) == 0 {
		return messageDeletes{}
	}
	out := make(messageDeletes, len(s.deletedMessages))
	for target, deleters := range s.deletedMessages {
		copied := make(map[nostr.PubKey]struct{}, len(deleters))
		for deleter := range deleters {
			copied[deleter] = struct{}{}
		}
		out[target] = copied
	}
	return out
}

// filterDeletedMessages removes messages deleted by their author or by an
// authorized moderator.
func filterDeletedMessages(messages []HistoryMessage, deletes messageDeletes, authorized func(deleter, author nostr.PubKey) bool) []HistoryMessage {
	if len(deletes) == 0 || len(messages) == 0 {
		return messages
	}
	out := messages[:0]
	for _, message := range messages {
		if messageDeleted(deletes, message.ID, message.Author, authorized) {
			continue
		}
		out = append(out, message)
	}
	return out
}

// applyMessageDeleteLocked folds a NIP-09 message delete into the session's
// delete set and emits MessageRetractedEvent for a fresh effective delete.
// Every delete is recorded; history reads judge effectiveness against the
// folded roster (messageDeleted), so a delete that arrives before its
// moderator's grant has synced still takes effect once the grant folds.
// Callers hold s.mu.
func (s *Session) applyMessageDeleteLocked(channelID [32]byte, rumor nostr.Event) {
	if !isMessageDelete(rumor) {
		return
	}
	at := rumorMillis(rumor)
	fresh := at >= s.liveSince-backfillSlack
	if s.deletedMessages == nil {
		s.deletedMessages = messageDeletes{}
	}
	for _, id := range deleteTargets(rumor) {
		deleters := s.deletedMessages[id]
		if deleters == nil {
			deleters = map[nostr.PubKey]struct{}{}
			s.deletedMessages[id] = deleters
		}
		deleters[rumor.PubKey] = struct{}{}
		if fresh {
			s.emitMessageRetractedLocked(channelID, rumor, id)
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

// emitMessageRetractedLocked publishes the live retraction for one fresh
// delete target when the delete is effective under the folded roster: the
// event's Author is the deleter for an author self-delete and zero for a
// moderator delete (a moderation take-back, which frontends remove without
// an ownership check). An ineffective delete emits nothing. When the target
// is not found in the channel's current scope the delete cannot be judged
// here, so it keeps the author-labelled emission and receivers' ownership
// check decides. Callers hold s.mu.
func (s *Session) emitMessageRetractedLocked(channelID [32]byte, rumor nostr.Event, target nostr.ID) {
	author := rumor.PubKey
	if found, ok := s.findRumorByIDLocked(channelID, target); ok {
		switch {
		case rumor.PubKey == found.PubKey:
			// Author self-delete: Author stays the deleter, which is the
			// message's author.
		case s.canModerateDeleteLocked(channelID, rumor.PubKey, found.PubKey):
			author = nostr.ZeroPK
		default:
			return
		}
	}
	s.client.bus.Publish(MessageRetractedEvent{
		Community: s.communityID,
		Channel:   channelID,
		ID:        target,
		Author:    author,
	})
}

// findRumorByIDLocked finds one rumor by id in the channel's current Chat
// Plane scope for callers already holding s.mu (the scope helpers lock, so
// findRumorByID cannot be reused here). It is a best-effort lookup for the
// live-retraction decision: a target stored only under a superseded scope
// reports a miss. Stores with a rumor index answer in one row read; others
// scan the newest wraps, mirroring buildThreadIndexLocked's store reads
// under the lock. Deletes are rare, so the scan is acceptable here.
// Callers hold s.mu.
func (s *Session) findRumorByIDLocked(channelID [32]byte, id nostr.ID) (nostr.Event, bool) {
	if s.client.cfg.Store == nil {
		return nostr.Event{}, false
	}
	sc, ok := s.chatScopes[channelID]
	if !ok {
		ch, ok := s.channels[channelID]
		if !ok {
			return nostr.Event{}, false
		}
		chat, err := community.ChatKeys(s.access, ch)
		if err != nil {
			return nostr.Event{}, false
		}
		sc = planeScope{
			plane: community.PlaneChat, channel: channelID, hasChannel: true,
			address: chat.Address, keys: chat.ReadView(),
		}
	}
	ctx := context.Background()
	if lookup, ok := store.Unwrap(s.client.cfg.Store).(store.RumorLookup); ok {
		row, found, err := lookup.RumorByID(ctx, s.scope(sc.address), id)
		if err == nil && found && row.HasRumor {
			return row.Rumor, true
		}
		return nostr.Event{}, false
	}
	wraps, err := s.client.cfg.Store.Query(ctx, s.scope(sc.address), store.Query{Limit: DefaultThreadScan, Descending: true})
	if err != nil {
		return nostr.Event{}, false
	}
	for _, wrap := range wraps {
		opened, err := sc.openStored(wrap)
		if err == nil && opened.Rumor.ID == id {
			return opened.Rumor, true
		}
	}
	return nostr.Event{}, false
}

// messageWasDeleted reports whether a stored message was deleted by its
// author or by an authorized moderator, scanning the channel's newest
// stored wraps for a matching kind-5 delete. It is used by single-message
// lookups (MessageByID) that do not read history pages.
func (s *Session) messageWasDeleted(ctx context.Context, channelID [32]byte, id nostr.ID, author nostr.PubKey) (bool, error) {
	authorized := s.deleteAuthorizer(channelID)
	if messageDeleted(s.deleteFilter(), id, author, authorized) {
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
				if target == id && authorized(row.Rumor.PubKey, author) {
					return true, nil
				}
			}
		}
	}
	return false, nil
}
