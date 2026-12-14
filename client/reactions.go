package client

import (
	"context"
	"sort"
	"strconv"
	"strings"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// DefaultReactionKind is the Chat Plane rumor kind for reactions (CORD-02
// Appendix B: 7, NIP-25 shape). A reaction names its target message with an
// `e` tag and optionally its author with a `p` tag.
const DefaultReactionKind nostr.Kind = 7

// DefaultDeleteKind is the Chat Plane rumor kind for NIP-09 deletes (5). A
// reaction is retracted by publishing a delete naming the reaction's own rumor
// id with a `k` tag of "7"; a message delete names the message id with the
// message's kind (9 or 1111) instead.
const DefaultDeleteKind nostr.Kind = 5

// Reaction is one emoji tally for a target message.
type Reaction struct {
	// Key is the normalized display key: "+"/"" becomes 👍, "-" becomes 👎, and
	// anything else is the emoji or `:shortcode:` verbatim.
	Key string
	// URL is the NIP-30 image URL for a custom emoji key, else empty.
	URL string
	// Count is the number of distinct reactors.
	Count int
	// Mine reports whether this account reacted with this key, and MineID is the
	// account's own reaction rumor id, used to retract it.
	Mine   bool
	MineID nostr.ID
	// Reactors lists the reacting pubkeys in reaction order.
	Reactors []nostr.PubKey
}

// reactionActor is one pubkey's reaction to a (target, key): its rumor id and
// millisecond time, so a later reaction by the same pubkey replaces the older.
type reactionActor struct {
	id nostr.ID
	at wire.Millis
}

// reactionTally is the session's running aggregate for one (target, key).
type reactionTally struct {
	channel  [32]byte
	url      string
	reactors map[nostr.PubKey]reactionActor
}

// reactionRef maps a reaction rumor id back to what it tallied, so a kind-5
// delete can remove exactly that reactor.
type reactionRef struct {
	channel [32]byte
	target  nostr.ID
	author  nostr.PubKey
	key     string
	url     string
}

// reactionKeyOf normalizes NIP-25 reaction content into its display key. A `+`
// or empty content is a like (👍), `-` a dislike (👎); anything else (a native
// emoji or a NIP-30 `:shortcode:`) is kept verbatim.
func reactionKeyOf(content string) string {
	switch content {
	case "+", "":
		return "👍"
	case "-":
		return "👎"
	default:
		return content
	}
}

// reactionTargetOf returns the rumor id a reaction names, from its first `e`
// tag (NIP-25).
func reactionTargetOf(rumor nostr.Event) (nostr.ID, bool) {
	tag := rumor.Tags.Find("e")
	if tag == nil || len(tag) < 2 {
		return nostr.ID{}, false
	}
	id, err := nostr.IDFromHex(tag[1])
	if err != nil {
		return nostr.ID{}, false
	}
	return id, true
}

// customEmojiTag builds the NIP-30 `["emoji", shortcode, url]` tag for a
// `:shortcode:` reaction with an image URL, or nil for a native reaction. It
// mirrors the tag shape Armada publishes so reactions interoperate.
func customEmojiTag(content, emojiURL string) nostr.Tag {
	if emojiURL == "" || len(content) < 3 || !strings.HasPrefix(content, ":") || !strings.HasSuffix(content, ":") {
		return nil
	}
	return nostr.Tag{"emoji", content[1 : len(content)-1], emojiURL}
}

// reactionEmojiURL returns the image URL a reaction defines for its own
// `:shortcode:` key, or "" for a native reaction or a missing/!http(s) tag.
func reactionEmojiURL(rumor nostr.Event, key string) string {
	if len(key) < 3 || !strings.HasPrefix(key, ":") || !strings.HasSuffix(key, ":") {
		return ""
	}
	shortcode := key[1 : len(key)-1]
	for _, emoji := range emojiTagsOf(rumor.Tags) {
		if emoji.Shortcode == shortcode {
			return emoji.URL
		}
	}
	return ""
}

// SendReaction seals and publishes a NIP-25 reaction to one message in a
// channel. target is the reacted-to rumor id; targetAuthor (optional) adds the
// NIP-25 `p` tag. content is `+`, `-`, a native emoji, or a `:shortcode:`; a
// custom emoji also passes its image URL so the `emoji` tag is attached. It
// returns the outer wrap and the opened reaction rumor, and folds the reaction
// so its live ReactionEvent is emitted.
func (s *Session) SendReaction(ctx context.Context, channelID [32]byte, target nostr.ID, targetAuthor nostr.PubKey, content, emojiURL string) (nostr.Event, nostr.Event, error) {
	if target == (nostr.ID{}) {
		return nostr.Event{}, nostr.Event{}, ErrReactionTarget
	}
	if strings.TrimSpace(content) == "" {
		content = "+"
	}
	tags := nostr.Tags{{"e", target.Hex()}}
	if targetAuthor != (nostr.PubKey{}) {
		tags = append(tags, nostr.Tag{"p", targetAuthor.Hex()})
	}
	if tag := customEmojiTag(content, emojiURL); tag != nil {
		tags = append(tags, tag)
	}
	return s.sendChatRumor(ctx, channelID, DefaultReactionKind, content, s.client.Now(), tags)
}

// RetractReaction removes this account's reaction by publishing a NIP-09 kind-5
// delete naming the reaction rumor id (with a `k` tag of "7") and folding it, so
// the removal is emitted like any other reaction change. Unlike a message, a
// delete carries no CORD-08 expiration.
func (s *Session) RetractReaction(ctx context.Context, channelID [32]byte, reactionID nostr.ID) (nostr.Event, error) {
	if reactionID == (nostr.ID{}) {
		return nostr.Event{}, ErrReactionTarget
	}
	tags := nostr.Tags{
		{"e", reactionID.Hex()},
		{"k", strconv.FormatUint(uint64(DefaultReactionKind), 10)},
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

// Reactions returns the per-target reaction tallies for the requested messages
// in one channel. An empty targets slice returns every target in the channel.
// Tallies are built once per channel from the store and then updated at ingest,
// so repeated calls are map lookups.
func (s *Session) Reactions(ctx context.Context, channelID [32]byte, targets []nostr.ID) (map[nostr.ID][]Reaction, error) {
	scopes := s.chatScopesFor(channelID)
	if len(scopes) == 0 {
		return nil, ErrUnknownChannel
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reactionIndex == nil {
		s.reactionIndex = map[nostr.ID]map[string]*reactionTally{}
	}
	if s.reactionBuilt == nil {
		s.reactionBuilt = map[[32]byte]bool{}
	}
	if !s.reactionBuilt[channelID] {
		if err := s.buildReactionIndexLocked(ctx, channelID, scopes); err != nil {
			return nil, err
		}
		s.reactionBuilt[channelID] = true
	}
	out := map[nostr.ID][]Reaction{}
	if len(targets) == 0 {
		for target, byKey := range s.reactionIndex {
			if list := s.reactionListLocked(channelID, byKey); list != nil {
				out[target] = list
			}
		}
		return out, nil
	}
	for _, target := range targets {
		if list := s.reactionListLocked(channelID, s.reactionIndex[target]); list != nil {
			out[target] = list
		}
	}
	return out, nil
}

// reactionListLocked renders one target's tallies for the account, sorted by
// count desc then key. It returns nil when the target has no tallies in the
// channel. Callers hold s.mu.
func (s *Session) reactionListLocked(channelID [32]byte, byKey map[string]*reactionTally) []Reaction {
	if len(byKey) == 0 {
		return nil
	}
	out := make([]Reaction, 0, len(byKey))
	for key, tally := range byKey {
		if tally.channel != channelID {
			continue
		}
		type actor struct {
			pk nostr.PubKey
			at wire.Millis
		}
		actors := make([]actor, 0, len(tally.reactors))
		mine := false
		var mineID nostr.ID
		for pk, a := range tally.reactors {
			actors = append(actors, actor{pk: pk, at: a.at})
			if pk == s.account {
				mine = true
				mineID = a.id
			}
		}
		sort.Slice(actors, func(i, j int) bool {
			if actors[i].at != actors[j].at {
				return actors[i].at < actors[j].at
			}
			return actors[i].pk.Hex() < actors[j].pk.Hex()
		})
		reactors := make([]nostr.PubKey, 0, len(actors))
		for _, a := range actors {
			reactors = append(reactors, a.pk)
		}
		out = append(out, Reaction{
			Key:      key,
			URL:      tally.url,
			Count:    len(reactors),
			Mine:     mine,
			MineID:   mineID,
			Reactors: reactors,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// buildReactionIndexLocked rebuilds one channel's reaction tallies from the
// store, dropping any prior entries for that channel. It scans newest wraps
// bounded by DefaultThreadScan, first collecting the reaction ids retracted by
// kind-5 deletes so a folded reaction never resurrects a removed one. Callers
// hold s.mu; the store I/O under the lock mirrors the thread index.
func (s *Session) buildReactionIndexLocked(ctx context.Context, channelID [32]byte, scopes []planeScope) error {
	for target := range s.reactionIndex {
		for _, tally := range s.reactionIndex[target] {
			if tally.channel == channelID {
				for id, ref := range s.reactionIDs {
					if ref.target == target {
						delete(s.reactionIDs, id)
					}
				}
				delete(s.reactionIndex, target)
				break
			}
		}
	}
	now := s.client.cfg.Now()
	deleted := map[nostr.ID]struct{}{}
	reactions := make([]nostr.Event, 0)
	for _, sc := range scopes {
		rows, err := s.queryOpened(ctx, sc, store.Query{Limit: DefaultThreadScan, Descending: true})
		if err != nil {
			return err
		}
		for _, row := range rows {
			if !row.HasRumor {
				continue
			}
			rumor := row.Rumor
			if expired(rumor, now) {
				continue
			}
			switch rumor.Kind {
			case DefaultDeleteKind:
				if isReactionDelete(rumor) {
					for _, id := range deleteTargets(rumor) {
						deleted[id] = struct{}{}
					}
				}
			case DefaultReactionKind:
				reactions = append(reactions, rumor)
			}
		}
	}
	for _, rumor := range reactions {
		if _, retracted := deleted[rumor.ID]; retracted {
			continue
		}
		if _, retracted := s.deletedReactions[rumor.ID]; retracted {
			continue
		}
		s.noteReactionLocked(channelID, rumor)
	}
	return nil
}

// noteReactionLocked folds one reaction rumor into the per-target tallies and
// records it for later retraction. It returns the target, normalized key and
// image URL so the caller can emit a live event. Callers hold s.mu.
func (s *Session) noteReactionLocked(channelID [32]byte, rumor nostr.Event) (nostr.ID, string, string, bool) {
	target, ok := reactionTargetOf(rumor)
	if !ok {
		return nostr.ID{}, "", "", false
	}
	key := reactionKeyOf(rumor.Content)
	if key == "" {
		return nostr.ID{}, "", "", false
	}
	url := reactionEmojiURL(rumor, key)
	at, err := wire.ParseMS(rumor)
	if err != nil {
		at = wire.Millis(int64(rumor.CreatedAt) * 1000)
	}
	if s.reactionIndex == nil {
		s.reactionIndex = map[nostr.ID]map[string]*reactionTally{}
	}
	if s.reactionIDs == nil {
		s.reactionIDs = map[nostr.ID]reactionRef{}
	}
	byKey := s.reactionIndex[target]
	if byKey == nil {
		byKey = map[string]*reactionTally{}
		s.reactionIndex[target] = byKey
	}
	tally := byKey[key]
	if tally == nil {
		tally = &reactionTally{reactors: map[nostr.PubKey]reactionActor{}}
		byKey[key] = tally
	}
	tally.channel = channelID
	if url != "" {
		tally.url = url
	}
	if cur, exists := tally.reactors[rumor.PubKey]; exists {
		if at < cur.at {
			return target, key, url, true
		}
		if cur.id != rumor.ID {
			delete(s.reactionIDs, cur.id)
		}
	}
	tally.reactors[rumor.PubKey] = reactionActor{id: rumor.ID, at: at}
	s.reactionIDs[rumor.ID] = reactionRef{channel: channelID, target: target, author: rumor.PubKey, key: key, url: url}
	return target, key, url, true
}

// applyReactionDeleteLocked removes the reactions a kind-5 delete retracts,
// recording each id so a store rebuild does not re-add it, and emitting a
// removal event for a fresh delete. Callers hold s.mu.
func (s *Session) applyReactionDeleteLocked(channelID [32]byte, rumor nostr.Event) {
	if !isReactionDelete(rumor) {
		return
	}
	at, err := wire.ParseMS(rumor)
	if err != nil {
		at = wire.Millis(int64(rumor.CreatedAt) * 1000)
	}
	fresh := at >= s.liveSince-backfillSlack
	for _, id := range deleteTargets(rumor) {
		if s.deletedReactions == nil {
			s.deletedReactions = map[nostr.ID]struct{}{}
		}
		s.deletedReactions[id] = struct{}{}
		ref, ok := s.reactionIDs[id]
		if !ok {
			continue
		}
		delete(s.reactionIDs, id)
		if byKey := s.reactionIndex[ref.target]; byKey != nil {
			if tally := byKey[ref.key]; tally != nil {
				delete(tally.reactors, ref.author)
				if len(tally.reactors) == 0 {
					delete(byKey, ref.key)
				}
			}
			if len(byKey) == 0 {
				delete(s.reactionIndex, ref.target)
			}
		}
		if fresh {
			s.client.bus.Publish(ReactionEvent{
				Community: s.communityID,
				Channel:   channelID,
				Target:    ref.target,
				Author:    ref.author,
				ID:        id,
				Key:       ref.key,
				URL:       ref.url,
				At:        at,
				Removed:   true,
			})
		}
	}
}

// isReactionDelete reports whether a kind-5 delete targets a reaction, i.e. it
// carries a `k` tag of "7" (the reaction kind). A missing `k` still counts when
// a targeted id is a known reaction, which applyReactionDeleteLocked checks
// separately.
func isReactionDelete(rumor nostr.Event) bool {
	if rumor.Kind != DefaultDeleteKind {
		return false
	}
	tag := rumor.Tags.Find("k")
	return tag != nil && len(tag) >= 2 && tag[1] == strconv.FormatUint(uint64(DefaultReactionKind), 10)
}

// deleteTargets returns the rumor ids a kind-5 delete names in its `e` tags.
func deleteTargets(rumor nostr.Event) []nostr.ID {
	var out []nostr.ID
	for _, tag := range rumor.Tags {
		if tag[0] != "e" || len(tag) < 2 {
			continue
		}
		if id, err := nostr.IDFromHex(tag[1]); err == nil {
			out = append(out, id)
		}
	}
	return out
}
