package client

import (
	"context"
	"sort"
	"strconv"
	"time"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/ephemeral"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// DefaultThreadKind is the chat rumor kind for threaded replies (CORD-02
// Appendix B: 1111, NIP-22 shape). The thread root is an ordinary kind-9
// message; replies and replies-to-replies all carry this kind.
const DefaultThreadKind nostr.Kind = 1111

const (
	// DefaultThreadScan is how many newest stored wraps per channel the thread
	// reads scan. A reply older than this is not found, matching the bounded
	// recent-scan tradeoff of Mentions.
	DefaultThreadScan = 300
	// DefaultThreadReplyLimit caps how many replies ThreadReplies returns when
	// the caller passes a limit below 1.
	DefaultThreadReplyLimit = 200
)

// ThreadRef names one message a reply points at: its rumor id, author, and
// kind. It is both a NIP-22 root and the immediate parent, so the same shape
// serves SendThreadReply's two arguments. Tags carries the referenced rumor's
// tags when known, letting a reply to a reply inherit the root pointer
// verbatim (Armada's buildV2CommentTags does the same).
type ThreadRef struct {
	ID     nostr.ID
	Author nostr.PubKey
	Kind   nostr.Kind
	Tags   nostr.Tags
}

// ThreadReply is one opened kind-1111 threaded reply. Root and Parent are
// rumor ids (the NIP-01 hash of the inner unsigned event), matching Armada's
// buildV2CommentTags convention: Root is the NIP-22 uppercase E tag, Parent
// the lowercase e tag.
type ThreadReply struct {
	Community    [32]byte
	Channel      [32]byte
	Author       nostr.PubKey
	Content      string
	At           wire.Millis
	ExpiresAt    nostr.Timestamp
	ID           nostr.ID
	Root         nostr.ID
	Parent       nostr.ID
	RootAuthor   nostr.PubKey
	ParentAuthor nostr.PubKey
	// QuoteID/QuoteAuthor name the message this reply inline-quotes (NIP-C7 q
	// tag), if any. Zero when the reply has no quote.
	QuoteID     nostr.ID
	QuoteAuthor nostr.PubKey
	// Emojis are the NIP-30 custom emojis the reply defines for its own
	// content, mapping a `:shortcode:` token to an image URL.
	Emojis []CustomEmoji
	// Media are the NIP-92 `imeta` attachments the reply carries.
	Media []MediaAttachment
	// MentionsEveryone is true when the reply carries an effective @everyone
	// ping (CORD-04 §3).
	MentionsEveryone bool
	Tags             nostr.Tags
}

// ThreadSummary is one root's reply aggregate for the timeline's grouped row.

type ThreadSummary struct {
	Root       nostr.ID
	Count      int
	LastAt     wire.Millis
	LastAuthor nostr.PubKey
}

// threadAggregate is the session's in-memory running per-root tally behind
// ThreadSummaries. It records the owning channel so a lazy rebuild can drop
// just that channel's stale entries.
type threadAggregate struct {
	channel    [32]byte
	count      int
	lastAt     wire.Millis
	lastAuthor nostr.PubKey
}

// buildCommentTags mirrors Armada's buildV2CommentTags byte for byte: when the
// immediate parent is itself a comment it inherits that comment's uppercase
// K/E/P root pointer verbatim, so the root stays fixed at any nesting depth;
// otherwise it predicates from the explicit root. The lowercase k/e/p tags
// always name the immediate parent. All ids are rumor ids, and relay hints are
// empty. https://github.com/nostr-protocol/nips/blob/master/22.md
func buildCommentTags(root, parent ThreadRef) nostr.Tags {
	var tags nostr.Tags
	inherited := false
	for _, tag := range parent.Tags {
		if len(tag) >= 1 && (tag[0] == "K" || tag[0] == "E" || tag[0] == "P") {
			tags = append(tags, append(nostr.Tag(nil), tag...))
			inherited = true
		}
	}
	if !inherited {
		// The parent is the thread root (or its root pointer was not supplied):
		// predicate from the explicit root, which equals the parent for a direct
		// reply.
		tags = append(tags,
			nostr.Tag{"K", strconv.FormatUint(uint64(root.Kind), 10)},
			nostr.Tag{"E", root.ID.Hex(), "", root.Author.Hex()},
			nostr.Tag{"P", root.Author.Hex()},
		)
	}
	tags = append(tags,
		nostr.Tag{"k", strconv.FormatUint(uint64(parent.Kind), 10)},
		nostr.Tag{"e", parent.ID.Hex(), "", parent.Author.Hex()},
		nostr.Tag{"p", parent.Author.Hex()},
	)
	return tags
}

// SendThreadReply seals and publishes one kind-1111 threaded reply to a known
// channel and returns the outer wrap and the opened inner rumor, matching
// SendMessageRumor's flow so a frontend can reference the sent reply by id.
// root is the thread's immutable top message, parent the reply being answered
// (equal to root for a direct reply). When the Community's CORD-08 timer is
// set, both the rumor and its wrap carry the computed NIP-40 expiration.
func (s *Session) SendThreadReply(ctx context.Context, channelID [32]byte, root, parent ThreadRef, content string, at wire.Millis) (nostr.Event, nostr.Event, error) {
	return s.SendThreadReplyWithOptions(ctx, channelID, root, parent, content, at, ThreadReplyOptions{})
}

// SendThreadReplyQuote is SendThreadReply with a NIP-C7 inline quote: the reply
// carries a "q" tag naming ref, so a threaded reply can quote another message
// (the thread root, a sibling reply, or any other rumor the caller holds).
func (s *Session) SendThreadReplyQuote(ctx context.Context, channelID [32]byte, root, parent ThreadRef, content string, at wire.Millis, ref QuoteRef) (nostr.Event, nostr.Event, error) {
	return s.SendThreadReplyWithOptions(ctx, channelID, root, parent, content, at, ThreadReplyOptions{Quote: &ref})
}

// ThreadReplyOptions selects the optional parts of one threaded reply.
type ThreadReplyOptions struct {
	// Quote inline-quotes another message (NIP-C7 q tag).
	Quote *QuoteRef
	// Media attaches NIP-92 `imeta` blobs (Blossom media, possibly encrypted).
	Media []MediaAttachment
	// Emojis are the NIP-30 custom emoji definitions available to the sender.
	// Only definitions whose `:shortcode:` appears in the reply are tagged.
	Emojis []CustomEmoji
}

// SendThreadReplyWithOptions is SendThreadReply plus the optional NIP-C7 quote
// and NIP-92 media, so a threaded reply can carry the same attachments as a
// chat message. The second return is the opened inner rumor.
func (s *Session) SendThreadReplyWithOptions(ctx context.Context, channelID [32]byte, root, parent ThreadRef, content string, at wire.Millis, opts ThreadReplyOptions) (nostr.Event, nostr.Event, error) {
	timer := s.MessageExpiration()
	var expiresAt nostr.Timestamp
	var extraTags nostr.Tags
	if timer > 0 {
		computed, err := ephemeral.Expiry(nostr.Timestamp(at/1000), time.Duration(timer)*time.Second)
		if err != nil {
			return nostr.Event{}, nostr.Event{}, err
		}
		expiresAt = computed
		extraTags = nostr.Tags{ephemeral.Tag(expiresAt)}
	}
	commentTags := buildCommentTags(root, parent)
	if opts.Quote != nil && opts.Quote.ID != (nostr.ID{}) {
		commentTags = append(commentTags, quoteTag(*opts.Quote))
	}
	if len(opts.Media) > 0 {
		commentTags = append(commentTags, imetaTagsOf(opts.Media)...)
	}
	commentTags = append(commentTags, emojiTagsForContent(content, opts.Emojis)...)
	set, rumor, err := s.buildChatRumor(channelID, DefaultThreadKind, content, at, expiresAt, commentTags)
	if err != nil {
		return nostr.Event{}, nostr.Event{}, err
	}
	wrap, err := s.publish(ctx, community.PlaneChat, set, rumor, extraTags)
	if err != nil {
		return nostr.Event{}, nostr.Event{}, err
	}
	s.mu.Lock()
	s.applyChatLocked(channelID, rumor)
	s.mu.Unlock()
	return wrap, rumor, nil
}

// ThreadReplyFromRumor converts an opened kind-1111 rumor into its local view.
// It is exported for frontends that already hold the rumor (for example the
// inner event SendThreadReply returns) and need the same decoding the live
// ThreadReplyEvent carries.
func (s *Session) ThreadReplyFromRumor(channelID [32]byte, rumor nostr.Event) ThreadReply {
	return s.threadReplyFromRumor(channelID, rumor)
}

// threadReplyFromRumor converts an opened kind-1111 rumor into its local view,
// pulling the NIP-22 root/parent pointers out of the tags.
func (s *Session) threadReplyFromRumor(channelID [32]byte, rumor nostr.Event) ThreadReply {
	at, err := wire.ParseMS(rumor)
	if err != nil {
		at = wire.Millis(int64(rumor.CreatedAt) * 1000)
	}
	expiresAt, _, _ := ephemeral.Expiration(rumor)
	reply := ThreadReply{
		Community: s.communityID,
		Channel:   channelID,
		Author:    rumor.PubKey,
		Content:   rumor.Content,
		At:        at,
		ExpiresAt: expiresAt,
		ID:        rumor.ID,
		Tags:      rumor.Tags,
	}
	reply.QuoteID, reply.QuoteAuthor = quoteOf(rumor)
	reply.Emojis = emojiTagsOf(rumor.Tags)
	reply.Media = mediaTagsOf(rumor.Tags)
	reply.MentionsEveryone = s.state.MentionsEveryone(rumor)
	if tag := rumor.Tags.Find("E"); tag != nil {
		if id, err := nostr.IDFromHex(tag[1]); err == nil {
			reply.Root = id
		}
		if len(tag) >= 4 {
			if pk, err := nostr.PubKeyFromHex(tag[3]); err == nil {
				reply.RootAuthor = pk
			}
		}
	}
	if tag := rumor.Tags.Find("P"); tag != nil && len(tag) >= 2 {
		if pk, err := nostr.PubKeyFromHex(tag[1]); err == nil {
			reply.RootAuthor = pk
		}
	}
	if tag := rumor.Tags.Find("e"); tag != nil {
		if id, err := nostr.IDFromHex(tag[1]); err == nil {
			reply.Parent = id
		}
		if len(tag) >= 4 {
			if pk, err := nostr.PubKeyFromHex(tag[3]); err == nil {
				reply.ParentAuthor = pk
			}
		}
	}
	if tag := rumor.Tags.Find("p"); tag != nil && len(tag) >= 2 {
		if pk, err := nostr.PubKeyFromHex(tag[1]); err == nil {
			reply.ParentAuthor = pk
		}
	}
	return reply
}

// ThreadReplies returns up to limit stored kind-1111 replies of one thread in
// ascending time order, newest page semantics: when more replies exist the
// returned page is the newest limit and more is true. A limit below 1 uses
// DefaultThreadReplyLimit. The root itself (kind 9) is never included.
func (s *Session) ThreadReplies(ctx context.Context, channelID [32]byte, root nostr.ID, limit int) ([]ThreadReply, bool, error) {
	return s.ThreadRepliesBefore(ctx, channelID, root, HistoryCursor{}, limit)
}

// ThreadRepliesBefore is ThreadReplies paged to replies strictly older than
// the before cursor, in ascending order, so a thread reader can load older
// replies above the newest page. A zero cursor returns the newest page.
func (s *Session) ThreadRepliesBefore(ctx context.Context, channelID [32]byte, root nostr.ID, before HistoryCursor, limit int) ([]ThreadReply, bool, error) {
	if limit < 1 {
		limit = DefaultThreadReplyLimit
	}
	replies, err := s.scanThreadReplies(ctx, channelID, root, true, before, limit)
	if err != nil {
		return nil, false, err
	}
	more := false
	if len(replies) > limit {
		more = true
		replies = replies[len(replies)-limit:]
	}
	return replies, more, nil
}

// RecentThreadReplies returns the channel's newest kind-1111 replies across
// every root, ascending, bounded by DefaultThreadScan. It backs the timeline's
// grouped reply rows, which need the replies' own timestamps and roots rather
// than a per-root count.
func (s *Session) RecentThreadReplies(ctx context.Context, channelID [32]byte, limit int) ([]ThreadReply, error) {
	if limit < 1 {
		limit = DefaultThreadReplyLimit
	}
	replies, err := s.scanThreadReplies(ctx, channelID, nostr.ID{}, false, HistoryCursor{}, limit)
	if err != nil {
		return nil, err
	}
	if len(replies) > limit {
		replies = replies[len(replies)-limit:]
	}
	return replies, nil
}

// scanThreadReplies opens a channel's newest stored wraps and returns the
// kind-1111 replies matching the optional root, ascending. It requests one
// extra wrap so the caller can detect a further page; the caller trims. When
// hasRoot is false every thread's replies are returned (used by Mentions).
// Expired CORD-08 replies are skipped, as History does.
func (s *Session) scanThreadReplies(ctx context.Context, channelID [32]byte, root nostr.ID, hasRoot bool, before HistoryCursor, limit int) ([]ThreadReply, error) {
	if s.client.cfg.Store == nil {
		return nil, ErrNoStore
	}
	scopes := s.chatScopesFor(channelID)
	if len(scopes) == 0 {
		return nil, ErrUnknownChannel
	}
	if limit < 1 {
		limit = DefaultThreadReplyLimit
	}
	query := store.Query{Limit: DefaultThreadScan, Descending: true}
	if !before.isZero() {
		query.Until = nostr.Timestamp(before.At / 1000)
	}
	now := s.client.cfg.Now()
	rootHex := ""
	if hasRoot {
		rootHex = root.Hex()
	}
	seen := make(map[nostr.ID]struct{})
	out := make([]ThreadReply, 0, limit)
	authorized := s.deleteAuthorizer(channelID)
	for _, sc := range scopes {
		rows, err := s.queryOpened(ctx, sc, query)
		if err != nil {
			return nil, err
		}
		deletes := s.deleteFilter()
		for _, row := range rows {
			if row.HasRumor {
				noteMessageDelete(deletes, row.Rumor)
			}
		}
		for _, row := range rows {
			if !row.HasRumor {
				continue
			}
			rumor := row.Rumor
			if rumor.Kind != DefaultThreadKind || expired(rumor, now) {
				continue
			}
			if messageDeleted(deletes, rumor.ID, rumor.PubKey, authorized) {
				continue
			}
			tag := rumor.Tags.Find("E")
			if tag == nil {
				continue
			}
			if hasRoot && tag[1] != rootHex {
				continue
			}
			if _, dup := seen[rumor.ID]; dup {
				continue
			}
			seen[rumor.ID] = struct{}{}
			reply := s.threadReplyFromRumor(channelID, rumor)
			if !before.isZero() && !before.olderThanReply(reply) {
				continue
			}
			out = append(out, reply)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].At != out[j].At {
			return out[i].At < out[j].At
		}
		return out[i].ID.Hex() < out[j].ID.Hex()
	})
	return out, nil
}

// olderThanReply reports whether a reply sorts strictly older than the cursor.
func (c HistoryCursor) olderThanReply(r ThreadReply) bool {
	if r.At != c.At {
		return r.At < c.At
	}
	return r.ID.Hex() < c.ID.Hex()
}

// ThreadSummaries returns the reply aggregate for the requested roots (all
// roots in the channel when roots is empty), for the timeline's grouped rows.
// Aggregates are built once per channel from the store and then updated at
// ingest, so repeated calls are map lookups.
func (s *Session) ThreadSummaries(ctx context.Context, channelID [32]byte, roots []nostr.ID) (map[nostr.ID]ThreadSummary, error) {
	scopes := s.chatScopesFor(channelID)
	if len(scopes) == 0 {
		return nil, ErrUnknownChannel
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.threadIndex == nil {
		s.threadIndex = map[nostr.ID]threadAggregate{}
	}
	if s.threadBuilt == nil {
		s.threadBuilt = map[[32]byte]bool{}
	}
	if !s.threadBuilt[channelID] {
		if err := s.buildThreadIndexLocked(ctx, channelID, scopes); err != nil {
			return nil, err
		}
		s.threadBuilt[channelID] = true
	}
	out := map[nostr.ID]ThreadSummary{}
	if len(roots) == 0 {
		for root, agg := range s.threadIndex {
			if agg.channel == channelID {
				out[root] = ThreadSummary{Root: root, Count: agg.count, LastAt: agg.lastAt, LastAuthor: agg.lastAuthor}
			}
		}
		return out, nil
	}
	for _, root := range roots {
		if agg, ok := s.threadIndex[root]; ok && agg.channel == channelID {
			out[root] = ThreadSummary{Root: root, Count: agg.count, LastAt: agg.lastAt, LastAuthor: agg.lastAuthor}
		}
	}
	return out, nil
}

// buildThreadIndexLocked rebuilds one channel's aggregate entries from the
// store, replacing any prior entries for that channel. Callers hold s.mu; the
// store I/O under the lock mirrors ApplyOpened's existing pattern.
func (s *Session) buildThreadIndexLocked(ctx context.Context, channelID [32]byte, scopes []planeScope) error {
	for root, agg := range s.threadIndex {
		if agg.channel == channelID {
			delete(s.threadIndex, root)
		}
	}
	now := s.client.cfg.Now()
	authorized := s.deleteAuthorizerLocked(channelID)
	for _, sc := range scopes {
		rows, err := s.queryOpened(ctx, sc, store.Query{Limit: DefaultThreadScan, Descending: true})
		if err != nil {
			return err
		}
		deletes := make(messageDeletes, len(s.deletedMessages))
		for target, deleters := range s.deletedMessages {
			copied := make(map[nostr.PubKey]struct{}, len(deleters))
			for deleter := range deleters {
				copied[deleter] = struct{}{}
			}
			deletes[target] = copied
		}
		for _, row := range rows {
			if row.HasRumor {
				noteMessageDelete(deletes, row.Rumor)
			}
		}
		for _, row := range rows {
			if !row.HasRumor {
				continue
			}
			rumor := row.Rumor
			if rumor.Kind != DefaultThreadKind || expired(rumor, now) {
				continue
			}
			if messageDeleted(deletes, rumor.ID, rumor.PubKey, authorized) {
				continue
			}
			s.noteThreadReplyLocked(channelID, rumor)
		}
	}
	return nil
}

// noteThreadReplyLocked folds one kind-1111 reply into the per-root aggregate.
// Callers hold s.mu.
func (s *Session) noteThreadReplyLocked(channelID [32]byte, rumor nostr.Event) {
	tag := rumor.Tags.Find("E")
	if tag == nil {
		return
	}
	root, err := nostr.IDFromHex(tag[1])
	if err != nil {
		return
	}
	at, err := wire.ParseMS(rumor)
	if err != nil {
		at = wire.Millis(int64(rumor.CreatedAt) * 1000)
	}
	if s.threadIndex == nil {
		s.threadIndex = map[nostr.ID]threadAggregate{}
	}
	agg := s.threadIndex[root]
	agg.channel = channelID
	agg.count++
	if at > agg.lastAt {
		agg.lastAt = at
		agg.lastAuthor = rumor.PubKey
	}
	s.threadIndex[root] = agg
}
