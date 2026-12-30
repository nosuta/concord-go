package client

import (
	"context"
	"sort"
	"time"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/ephemeral"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// truncDiag bounds a diagnostic log field so a long message cannot flood the
// browser console.
func truncDiag(s string) string {
	if len(s) > 80 {
		return s[:80]
	}
	return s
}

// DefaultChannelHistoryPage is the newest chat messages an initial History page
// returns. It is the single source of truth for the reader's page size, so the
// GUI's "load older" unit and this default stay in step. Older messages stay
// reachable through BackfillChannelBefore.
const DefaultChannelHistoryPage = 200

// DefaultChannelHistoryRetention is how many of a channel's newest chat wraps
// the store keeps. The store is a cache, not a full mirror, but a deep local
// tail is exactly what makes scrolling back a store read instead of a relay
// round-trip: one page of retention would send every older scroll to the
// network. It is deliberately much larger than DefaultChannelHistoryPage and
// matches the GUI's loaded-window bound, so history this session already walked
// is still local next time; disk stays bounded per channel and a trim only
// removes wraps beyond the tail (CACHE_TODO.md).
const DefaultChannelHistoryRetention = 2000

// historyReadWindow and historyReadWindowMax bound the store read behind one
// history page. A chat scope also holds the channel's thread replies, reactions,
// edits and deletes, so the newest `limit` messages can sit behind several
// non-message wraps. The read starts at limit*historyReadWindow wraps and
// doubles (historyReadWindowMax bounds the doubling) until the page is full or
// the scope is exhausted, so a channel that is mostly messages decrypts a
// page-sized window instead of its whole stored tail (STORE_TODO S1). Widening
// only ever adds older wraps and the exact millisecond cursor and the seen-set
// are unchanged, so ordering and results are identical to an unbounded read.
const (
	historyReadWindow    = 2
	historyReadWindowMax = 8
)

// HistoryMessage is one stored chat message: the local, decrypted view of a
// Chat Plane rumor.
type HistoryMessage struct {
	Community [32]byte
	Channel   [32]byte
	Author    nostr.PubKey
	Content   string
	At        wire.Millis
	// ExpiresAt is the NIP-40 deadline in unix seconds for a disappearing
	// message (CORD-08), or 0 for a durable one.
	ExpiresAt nostr.Timestamp
	ID        nostr.ID
	// QuoteID/QuoteAuthor name the message this one inline-quotes (NIP-C7 q
	// tag): the quoted rumor id and its author. Both are zero for a plain
	// message.
	QuoteID     nostr.ID
	QuoteAuthor nostr.PubKey
	// Subject is the CORD-03 §3 titled-post subject, or empty for an untitled
	// message.
	Subject string
	// Emojis are the NIP-30 custom emojis the rumor defines for its own
	// content, mapping a `:shortcode:` token to an image URL.
	Emojis []CustomEmoji
	// Media are the NIP-92 `imeta` attachments the message carries (Blossom
	// blobs, possibly AES-GCM encrypted).
	Media []MediaAttachment
	// Tags are the rumor's tags. A NIP-27 mention carries a p tag for the
	// mentioned profile.
	Tags nostr.Tags
	// RoleMentions are the CORD-04 §8 role pings that notify this account.
	// The fold resolves them from the stored rumor and the current Roster.
	RoleMentions []community.RoleMention
	// MentionsEveryone is true when the message carries an effective
	// @everyone ping: its text names @everyone and its author holds
	// MENTION_EVERYONE server-wide (the owner always does) — CORD-04 §3.
	MentionsEveryone bool
}

// latestMessage caches a channel's newest live chat message so repeated unread
// checks (the community rail reloads on many events) are an O(1) map lookup
// instead of a store scan plus decrypt. A miss is cached too. expiredAt guards
// a CORD-08 message: the entry is only valid until that message expires.
type latestMessage struct {
	at        wire.Millis
	expiresAt nostr.Timestamp
	found     bool
	cached    bool
}

// valid reports whether the cached entry is still usable: cached, and its
// newest message (if a disappearing one) has not expired.
func (e latestMessage) valid(now time.Time) bool {
	if !e.cached {
		return false
	}
	if e.expiresAt != 0 && int64(e.expiresAt) <= now.Unix() {
		return false
	}
	return true
}

// HistoryCursor is a paging position in one channel's history. Messages are
// ordered by the sender-declared millisecond timestamp and then by rumor id;
// the cursor names a message boundary so paging is stable even when several
// messages share a millisecond. The zero value means "no position", i.e. the
// newest page.
type HistoryCursor struct {
	At wire.Millis
	ID nostr.ID
}

// isZero reports whether the cursor carries no position.
func (c HistoryCursor) isZero() bool {
	return c.At == 0 && c.ID == (nostr.ID{})
}

// olderThan reports whether m sorts strictly older than the cursor.
func (c HistoryCursor) olderThan(m HistoryMessage) bool {
	if m.At != c.At {
		return m.At < c.At
	}
	return m.ID.Hex() < c.ID.Hex()
}

// History returns up to limit stored chat messages for one channel in
// ascending time order. A limit below 1 returns every stored message.
// Messages whose NIP-40 expiration has passed are omitted, mirroring the
// ingest rule. It requires a store and a known channel.
func (s *Session) History(ctx context.Context, channelID [32]byte, limit int) ([]HistoryMessage, error) {
	messages, _, err := s.HistoryBefore(ctx, channelID, HistoryCursor{}, limit)
	return messages, err
}

// MessageByID returns one stored chat or thread-reply message by its rumor id,
// scanning the channel's newest stored wraps. It is what a frontend uses to
// resolve a NIP-C7 inline quote when the quoted message is outside its loaded
// window. The scan is bounded by DefaultThreadScan, so a much older target is
// reported not found rather than read back from relays; expired CORD-08
// messages are skipped, as History does.
func (s *Session) MessageByID(ctx context.Context, channelID [32]byte, id nostr.ID) (HistoryMessage, bool, error) {
	rumor, found, err := s.findRumorByID(ctx, channelID, id)
	if err != nil || !found {
		return HistoryMessage{}, false, err
	}
	if (rumor.Kind != s.client.chatKind() && rumor.Kind != DefaultThreadKind) || expired(rumor, s.client.cfg.Now()) {
		return HistoryMessage{}, false, nil
	}
	if deleted, err := s.messageWasDeleted(ctx, channelID, rumor.ID, rumor.PubKey); err != nil {
		return HistoryMessage{}, false, err
	} else if deleted {
		return HistoryMessage{}, false, nil
	}
	return s.historyMessage(channelID, rumor), true, nil
}

// RawEvent returns the JSON of the decrypted (opened) rumor with the given id in
// one channel. It backs the GUI's debug-only "Copy Event JSON" action and
// applies no kind filter, so a message, thread reply, or reaction all resolve.
// Like MessageByID it scans the channel's newest stored wraps, bounded by
// DefaultThreadScan.
func (s *Session) RawEvent(ctx context.Context, channelID [32]byte, id nostr.ID) (string, bool, error) {
	rumor, found, err := s.findRumorByID(ctx, channelID, id)
	if err != nil || !found {
		return "", false, err
	}
	return rumor.String(), true, nil
}

// findRumorByID returns the newest stored opened rumor with the given id across
// the channel's retained chat scopes, or false when it is not within the bounded
// scan.
func (s *Session) findRumorByID(ctx context.Context, channelID [32]byte, id nostr.ID) (nostr.Event, bool, error) {
	if s.client.cfg.Store == nil {
		return nostr.Event{}, false, ErrNoStore
	}
	scopes := s.chatScopesFor(channelID)
	if len(scopes) == 0 {
		return nostr.Event{}, false, ErrUnknownChannel
	}
	// A store with a rumor-id index answers in one row read. Scanning the
	// newest wraps of every retained scope instead allocated tens of MiB per
	// quote lookup on the Web worker, whose heap never shrinks.
	if lookup, ok := store.Unwrap(s.client.cfg.Store).(store.RumorLookup); ok {
		for _, sc := range scopes {
			row, found, err := lookup.RumorByID(ctx, s.scope(sc.address), id)
			if err != nil {
				return nostr.Event{}, false, err
			}
			if found && row.HasRumor {
				return row.Rumor, true, nil
			}
		}
		return nostr.Event{}, false, nil
	}
	for _, sc := range scopes {
		rows, err := s.queryOpened(ctx, sc, store.Query{Limit: DefaultThreadScan, Descending: true})
		if err != nil {
			return nostr.Event{}, false, err
		}
		for _, row := range rows {
			if row.HasRumor && row.Rumor.ID == id {
				return row.Rumor, true, nil
			}
		}
	}
	return nostr.Event{}, false, nil
}

// historyMessage builds the local view of one opened chat rumor.
func (s *Session) historyMessage(channelID [32]byte, rumor nostr.Event) HistoryMessage {
	at, err := wire.ParseMS(rumor)
	if err != nil {
		at = wire.Millis(int64(rumor.CreatedAt) * 1000)
	}
	expiresAt, _, _ := ephemeral.Expiration(rumor)
	message := HistoryMessage{
		Community: s.communityID,
		Channel:   channelID,
		Author:    rumor.PubKey,
		Content:   rumor.Content,
		At:        at,
		ExpiresAt: expiresAt,
		ID:        rumor.ID,
		Tags:      rumor.Tags,
	}
	message.QuoteID, message.QuoteAuthor = quoteOf(rumor)
	message.Subject = subjectOf(rumor)
	message.Emojis = emojiTagsOf(rumor.Tags)
	message.Media = mediaTagsOf(rumor.Tags)
	message.RoleMentions = s.state.RoleMentions(rumor, s.account)
	message.MentionsEveryone = s.state.MentionsEveryone(rumor)
	return message
}

// LatestMessageAt returns the sender timestamp (unix milliseconds) of the
// newest stored chat message in a channel, and whether the channel has any.
// It scans only the newest wraps, so it is cheap enough to call once per
// channel for an unread badge. Non-chat Chat Plane rumors (timer notices,
// presence) and expired CORD-08 messages are skipped so the value matches
// History, which is what the UI stores as its read marker. It is the
// store-derived replacement for the backfilled MessageEvents GUI-26 stopped
// emitting.
func (s *Session) LatestMessageAt(ctx context.Context, channelID [32]byte) (wire.Millis, bool, error) {
	if s.client.cfg.Store == nil {
		return 0, false, ErrNoStore
	}
	scopes := s.chatScopesFor(channelID)
	if len(scopes) == 0 {
		return 0, false, ErrUnknownChannel
	}
	now := s.client.cfg.Now()
	// Fast path: a value noted at ingest or a previous scan. The rail asks per
	// channel on every reload, so this avoids a store query and decrypts each
	// time (perf).
	s.mu.Lock()
	if entry, ok := s.latest[channelID]; ok && entry.valid(now) {
		s.mu.Unlock()
		return entry.at, entry.found, nil
	}
	s.mu.Unlock()

	// Persisted fast path: when the current Chat-Plane scope's newest stored
	// wrap is unchanged since the last scan, reuse that scan's result. It saves
	// a query plus a decrypt per channel (a NIP-44 round-trip to an external
	// signer) on every rail build.
	if wm, ok := s.loadLatestPersist(ctx)[channelID]; ok && wm.valid(now) {
		if newest, err := s.newestStoredWrapID(ctx, scopes[0]); err == nil && newest == wm.NewestID {
			s.storeLatestCache(channelID, wm)
			return wm.At, wm.Found, nil
		}
	}

	// Chat, timer notices, and other control-like rumors share the Chat Plane
	// wrap kind, so scan newest-first and skip non-chat rumors rather than
	// trusting the single newest wrap (a timer notice would otherwise look
	// like unread activity forever).
	const scan = 64
	chatKind := s.client.chatKind()
	best := wire.Millis(0)
	var bestExpires nostr.Timestamp
	found := false
	// The current epoch's scope holds the newest messages; fall back to the
	// retained superseded scopes only when it has none, so a rekeyed channel's
	// unread still reflects history that predates the rotation.
	newestID := ""
	authorized := s.deleteAuthorizer(channelID)
	for i, chatScope := range scopes {
		rows, err := s.queryOpened(ctx, chatScope, store.Query{Limit: scan, Descending: true})
		if err != nil {
			return 0, false, err
		}
		// The first scope is the current epoch's; its newest stored wrap is the
		// watermark's validity bound.
		if i == 0 && len(rows) > 0 {
			newestID = rows[0].Event.ID.Hex()
		}
		deletes := s.deleteFilter()
		for _, row := range rows {
			if row.HasRumor {
				noteMessageDelete(deletes, row.Rumor)
			}
		}
		var second nostr.Timestamp
		for _, row := range rows {
			if !row.HasRumor {
				continue
			}
			opened := row.Rumor
			if opened.Kind != chatKind && opened.Kind != DefaultThreadKind {
				continue
			}
			// History omits expired (CORD-08) and deleted messages, so the read
			// marker the UI stores never covers them; skip them here too or the
			// badge would never clear.
			if expired(opened, now) || messageDeleted(deletes, opened.ID, opened.PubKey, authorized) {
				continue
			}
			expiresAt, _, _ := ephemeral.Expiration(opened)
			if !found {
				// Results are newest-first by created_at, so the first chat rumor
				// fixes the newest chat second.
				second, found = row.Event.CreatedAt, true
			}
			if row.Event.CreatedAt != second {
				break
			}
			at, err := wire.ParseMS(opened)
			if err != nil {
				at = wire.Millis(int64(opened.CreatedAt) * 1000)
			}
			if at > best {
				best = at
				bestExpires = expiresAt
			}
		}
		if found {
			break
		}
	}

	s.mu.Lock()
	if s.latest == nil {
		s.latest = map[[32]byte]latestMessage{}
	}
	s.latest[channelID] = latestMessage{
		at:        best,
		expiresAt: bestExpires,
		found:     found,
		cached:    true,
	}
	s.mu.Unlock()
	s.saveLatestPersist(ctx, channelID, latestWatermark{
		NewestID:  newestID,
		At:        best,
		Found:     found,
		ExpiresAt: bestExpires,
	})
	if !found {
		return 0, false, nil
	}
	return best, true, nil
}

// RecentMessages returns up to limit stored chat messages drawn from the
// newest messages of every channel of the session, in ascending time order
// (newest last). It backs the merged "All messages" view. Each channel is
// queried for at most its newest limit wraps before decryption, so the work is
// bounded by channels×limit rather than by the total stored history; the same
// rumor seen through two scopes is counted once.
func (s *Session) RecentMessages(ctx context.Context, limit int) ([]HistoryMessage, error) {
	if s.client.cfg.Store == nil {
		return nil, ErrNoStore
	}
	if limit < 1 {
		return nil, nil
	}
	now := s.client.cfg.Now()
	chatKind := s.client.chatKind()
	seen := make(map[nostr.ID]struct{})
	out := make([]HistoryMessage, 0, limit)
	// Read every channel's scopes in one store pass (STORE_TODO S4) with cached
	// rumors where present (S2), so the merged feed does not pay one query plus
	// a decrypt per channel per view.
	type channelScope struct {
		channel [32]byte
		scope   planeScope
	}
	var reads []channelScope
	for _, ch := range s.Channels() {
		for _, sc := range s.chatScopesFor(ch.ID) {
			reads = append(reads, channelScope{channel: ch.ID, scope: sc})
		}
	}
	scopes := make([]planeScope, len(reads))
	queries := make([]store.Query, len(reads))
	for i := range reads {
		scopes[i] = reads[i].scope
		queries[i] = store.Query{Limit: limit, Descending: true}
	}
	results, err := s.queryOpenedScopes(ctx, scopes, queries)
	if err != nil {
		return nil, err
	}
	// Hand control back to the Web event loop periodically: without it a large
	// merged feed's decrypt loop starves the single worker's queued RPCs
	// (GUI-27). It is a no-op on native builds.
	scanned := 0
	for i := range reads {
		deletes := s.deleteFilter()
		authorized := s.deleteAuthorizer(reads[i].channel)
		for _, row := range results[i] {
			if row.HasRumor {
				noteMessageDelete(deletes, row.Rumor)
			}
		}
		for _, row := range results[i] {
			if !row.HasRumor {
				continue
			}
			scanned++
			if scanned%64 == 0 {
				yieldToRuntime()
			}
			rumor := row.Rumor
			if rumor.Kind != chatKind || expired(rumor, now) {
				continue
			}
			if messageDeleted(deletes, rumor.ID, rumor.PubKey, authorized) {
				continue
			}
			if _, ok := seen[rumor.ID]; ok {
				continue
			}
			seen[rumor.ID] = struct{}{}
			out = append(out, s.historyMessage(reads[i].channel, rumor))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].At != out[j].At {
			return out[i].At < out[j].At
		}
		return out[i].ID.Hex() < out[j].ID.Hex()
	})
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

// HistoryBefore returns up to limit stored messages strictly older than the
// before cursor, in ascending time order (newest last), together with whether
// any older messages remain beyond the returned page. A zero cursor returns
// the newest page; a limit below 1 returns every message older than the
// cursor. It is the paging primitive behind "load older messages".
func (s *Session) HistoryBefore(ctx context.Context, channelID [32]byte, before HistoryCursor, limit int) ([]HistoryMessage, bool, error) {
	if s.client.cfg.Store == nil {
		return nil, false, ErrNoStore
	}
	// Read every retained epoch: after a CORD-06 rekey/refound the current
	// scope holds only the newest messages, and older history lives under the
	// superseded scopes.
	scopes := s.chatScopesFor(channelID)
	if len(scopes) == 0 {
		return nil, false, ErrUnknownChannel
	}
	query := store.Query{}
	if !before.isZero() {
		// A wrap's created_at mirrors the inner rumor's second-precision
		// timestamp, so it is a sound lower bound for paging backward without
		// opening every older wrap; the millisecond cursor is applied exactly
		// after decryption below.
		query.Until = nostr.Timestamp(before.At / 1000)
	}
	now := s.client.cfg.Now()
	chatKind := s.client.chatKind()
	seen := make(map[nostr.ID]struct{})
	opened := make(map[nostr.ID]struct{})
	deletes := s.deleteFilter()
	authorized := s.deleteAuthorizer(channelID)
	out := make([]HistoryMessage, 0)
	// appendWrap records one stored wrap and appends it when it is an in-window,
	// unseen chat message. A wrap seen by an earlier widening pass is skipped,
	// so the extra store reads a wider window costs never repeat the (expensive)
	// decrypt. A wrap with no cached rumor failed to open (or is junk) and is
	// dropped. Kind-5 message deletes collected from the same rows suppress
	// their author's target letters from the returned page.
	appendWrap := func(row store.OpenedEvent) {
		if _, done := opened[row.Event.ID]; done {
			return
		}
		opened[row.Event.ID] = struct{}{}
		if !row.HasRumor {
			return
		}
		rumor := row.Rumor
		if isMessageDelete(rumor) {
			noteMessageDelete(deletes, rumor)
			return
		}
		if rumor.Kind != chatKind {
			return
		}
		if expired(rumor, now) {
			return
		}
		if _, dup := seen[rumor.ID]; dup {
			return
		}
		seen[rumor.ID] = struct{}{}
		message := s.historyMessage(channelID, rumor)
		if !before.isZero() && !before.olderThan(message) {
			return
		}
		out = append(out, message)
	}

	truncated := false
	if limit < 1 {
		// Unbounded: every message older than the cursor, streamed one wrap
		// at a time so the read never holds a whole scope twice over.
		for _, chatScope := range scopes {
			err := s.forEachOpened(ctx, chatScope, query, func(row store.OpenedEvent) error {
				appendWrap(row)
				return nil
			})
			if err != nil {
				return nil, false, err
			}
		}
		out = filterDeletedMessages(out, deletes, authorized)
	} else {
		// Bounded: read the newest wraps first and widen until the page is full
		// or every scope is exhausted (STORE_TODO S1).
		exhausted := make([]bool, len(scopes))
		window := limit * historyReadWindow
		for {
			truncated = false
			for i, chatScope := range scopes {
				if exhausted[i] {
					continue
				}
				rows, scoped, err := s.historyWindow(ctx, chatScope, query, window, true)
				if err != nil {
					return nil, false, err
				}
				if scoped {
					exhausted[i] = true
				} else {
					truncated = true
				}
				for _, row := range rows {
					appendWrap(row)
				}
			}
			out = filterDeletedMessages(out, deletes, authorized)
			if len(out) >= limit || !truncated || window >= limit*historyReadWindowMax {
				break
			}
			window *= 2
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].At != out[j].At {
			return out[i].At < out[j].At
		}
		return out[i].ID.Hex() < out[j].ID.Hex()
	})
	more := false
	if limit > 0 && len(out) > limit {
		more = true
		out = out[len(out)-limit:]
	} else if truncated {
		// A truncated scope still holds older wraps we did not read, so the
		// page can page onward.
		more = true
	}
	return out, more, nil
}

// historyWindow reads one scope's wraps in the requested direction, up to
// `window` rows, and completes the boundary second so a second is never split.
// Wrap created_at is only second-granular, so a partial second could hide a
// message that is newer in milliseconds and mis-order the page (the same reason
// TrimChannelHistory preserves the whole boundary second). It reports whether
// the scope is exhausted (fewer than `window` rows existed), which bounds the
// widening loop in HistoryBefore/HistoryFrom (STORE_TODO S1).
func (s *Session) historyWindow(ctx context.Context, sc planeScope, base store.Query, window int, descending bool) ([]store.OpenedEvent, bool, error) {
	q := base
	q.Descending = descending
	q.Limit = window
	rows, err := s.queryOpened(ctx, sc, q)
	if err != nil {
		return nil, false, err
	}
	if len(rows) < window {
		return rows, true, nil
	}
	// Every wrap sharing the boundary second belongs to the same page.
	boundary := rows[len(rows)-1].Event.CreatedAt
	seen := make(map[nostr.ID]struct{}, len(rows))
	for _, row := range rows {
		seen[row.Event.ID] = struct{}{}
	}
	edge, err := s.queryOpened(ctx, sc, store.Query{Since: boundary, Until: boundary})
	if err != nil {
		return nil, false, err
	}
	for _, row := range edge {
		if _, ok := seen[row.Event.ID]; ok {
			continue
		}
		rows = append(rows, row)
	}
	return rows, false, nil
}

// HistoryFrom returns up to limit stored messages at or after the from cursor,
// in ascending time order, so a caller can open a timeline at a specific
// message. The cursor's own message is included when present. It reads every
// retained epoch like HistoryBefore. The second result reports whether older
// messages remain before the returned page; it is true whenever the page is
// non-empty, since the page starts at the cursor.
func (s *Session) HistoryFrom(ctx context.Context, channelID [32]byte, from HistoryCursor, limit int) ([]HistoryMessage, bool, error) {
	if s.client.cfg.Store == nil {
		return nil, false, ErrNoStore
	}
	scopes := s.chatScopesFor(channelID)
	if len(scopes) == 0 {
		return nil, false, ErrUnknownChannel
	}

	query := store.Query{}
	if !from.isZero() {
		// A wrap's created_at mirrors the inner rumor's second, so it is a sound
		// lower bound; the exact millisecond cursor is applied after decryption.
		query.Since = nostr.Timestamp(from.At / 1000)
	}
	now := s.client.cfg.Now()
	chatKind := s.client.chatKind()
	seen := make(map[nostr.ID]struct{})
	opened := make(map[nostr.ID]struct{})
	deletes := s.deleteFilter()
	authorized := s.deleteAuthorizer(channelID)
	out := make([]HistoryMessage, 0)
	// appendWrap records one stored wrap and appends it when it is an in-window,
	// unseen chat message; a wrap seen by an earlier widening pass is skipped.
	appendWrap := func(row store.OpenedEvent) {
		if _, done := opened[row.Event.ID]; done {
			return
		}
		opened[row.Event.ID] = struct{}{}
		if !row.HasRumor {
			return
		}
		rumor := row.Rumor
		if isMessageDelete(rumor) {
			noteMessageDelete(deletes, rumor)
			return
		}
		if rumor.Kind != chatKind || expired(rumor, now) {
			return
		}
		if _, dup := seen[rumor.ID]; dup {
			return
		}
		seen[rumor.ID] = struct{}{}
		message := s.historyMessage(channelID, rumor)
		// Keep only messages at or after the cursor.
		if !from.isZero() && from.olderThan(message) {
			return
		}
		out = append(out, message)
	}

	if limit < 1 {
		// Unbounded: every message at or after the cursor, streamed one wrap
		// at a time so the read never holds a whole scope twice over.
		for _, chatScope := range scopes {
			err := s.forEachOpened(ctx, chatScope, query, func(row store.OpenedEvent) error {
				appendWrap(row)
				return nil
			})
			if err != nil {
				return nil, false, err
			}
		}
		out = filterDeletedMessages(out, deletes, authorized)
	} else {
		// Bounded: read the oldest wraps after the cursor first (ascending) and
		// widen until the page is full or every scope is exhausted (STORE_TODO
		// S1).
		exhausted := make([]bool, len(scopes))
		window := limit * historyReadWindow
		for {
			truncated := false
			for i, chatScope := range scopes {
				if exhausted[i] {
					continue
				}
				rows, scoped, err := s.historyWindow(ctx, chatScope, query, window, false)
				if err != nil {
					return nil, false, err
				}
				if scoped {
					exhausted[i] = true
				} else {
					truncated = true
				}
				for _, row := range rows {
					appendWrap(row)
				}
			}
			out = filterDeletedMessages(out, deletes, authorized)
			if len(out) >= limit || !truncated || window >= limit*historyReadWindowMax {
				break
			}
			window *= 2
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].At != out[j].At {
			return out[i].At < out[j].At
		}
		return out[i].ID.Hex() < out[j].ID.Hex()
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, len(out) > 0, nil
}

// backfillEoseWait bounds how long one relay may stay silent on a backfill page
// before it is treated as done. The pool waits for every relay's EOSE, and a
// single quiet relay would otherwise hold the whole page for the subscription
// default (7s) — the reader is waiting on it. A relay that has nothing older
// than the cursor normally answers immediately.
const backfillEoseWait = 3 * time.Second

// BackfillChannelBefore fetches one page of chat wraps older than the cursor
// from relays, opens and stores them, so "load older messages" can reach
// history that was never synced. SyncChannel only pulls the newest page and
// HistoryBefore reads the store, so without this a fresh session's older
// history is unreachable. A zero cursor is a no-op.
//
// It reports whether the relays hold even older wraps: the page plus one extra
// is what proves it, so a full probe page returns true. That flag is what keeps
// a "load older" affordance alive after the local store's trimmed tail is
// exhausted — HistoryBefore's own more only knows about the store, so a caller
// must OR the two. Filling the probe page also ends the fetch: waiting for the
// remaining relays cannot change the answer, and the reader is blocked on this
// call.
//
// The fetch is bounded and only runs for a paged (older) request, so a scroll
// costs one relay round-trip plus a page of decryptions rather than a full
// history re-download (GUI-27). The scope is the channel's current epoch: after
// a CORD-06 rekey the previous epoch's wraps are not reachable here.
func (s *Session) BackfillChannelBefore(ctx context.Context, channelID [32]byte, before HistoryCursor, limit int) (bool, error) {
	if s.client.cfg.Store == nil {
		return false, ErrNoStore
	}
	if s.client.cfg.Pool == nil {
		return false, ErrNoPool
	}
	if before.isZero() {
		return false, nil
	}
	scopes := s.chatScopesFor(channelID)
	if len(scopes) == 0 {
		return false, ErrUnknownChannel
	}
	if limit < 1 {
		limit = DefaultChannelHistoryPage
	}
	// The page plus one wrap: a full probe page is proof that older wraps exist.
	// The relay is asked for one more than that because its page is bounded by
	// created_at alone and its newest wrap can be the cursor's own, which is not
	// older history.
	need := limit + 1
	fetchLimit := need + 1
	// Wraps can repeat across relays (and across retained epochs' filters), so
	// count each wrap once; duplicates must not make a short page look full.
	seen := make(map[nostr.ID]struct{}, fetchLimit)
	// Fetch from every retained epoch, newest scope first. The current scope
	// usually has nothing older than the cursor, so this is what lets "load
	// older messages" cross a CORD-06 rekey into the previous epoch.
	for _, sc := range scopes {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		filter := filterFor(sc)
		// A wrap's created_at mirrors the inner rumor's second, so the cursor's
		// second is a sound upper bound; the exact millisecond boundary is
		// applied again by HistoryBefore after decryption.
		filter.Until = nostr.Timestamp(before.At / 1000)
		filter.Limit = fetchLimit
		// Cancel the fetch once the probe page is full: the remaining relays
		// have nothing the reader needs this pass.
		fetchCtx, cancel := context.WithCancel(ctx)
		got := 0
		for relayEvent := range s.client.cfg.Pool.FetchMany(fetchCtx, s.relays, filter, nostr.SubscriptionOptions{
			MaxWaitForEOSE: backfillEoseWait,
		}) {
			if err := ctx.Err(); err != nil {
				cancel()
				return false, err
			}
			evt := relayEvent.Event
			if !s.acceptChatWrap(sc, evt) {
				continue
			}
			if _, dup := seen[evt.ID]; dup {
				continue
			}
			seen[evt.ID] = struct{}{}
			// The probe counts WRAPS, not messages: a wrap this device cannot open
			// (an older channel key, a rotated epoch) still proves the relays hold
			// history below the cursor, and treating it as exhaustion is what
			// permanently hides older messages. The cursor's own wrap is the one
			// exception — it shares the cursor's second and is already stored.
			isCursor := false
			if opened, err := sc.open(evt); err == nil {
				isCursor = opened.Rumor.ID == before.ID
				if err := s.ApplyOpened(ctx, community.PlaneChat, channelID, opened); err != nil {
					s.emitError("chat", err)
				}
			}
			if isCursor {
				continue
			}
			got++
			if got >= need {
				cancel()
				break
			}
		}
		cancel()
		if got >= need {
			// Record the proof so a read at this boundary (a prefetched page the
			// reader is about to consume) can answer without another probe.
			s.noteHistoryFrontier(ctx, channelID, before)
			return true, nil
		}
	}
	return false, nil
}

// historyPageProbeTimeout bounds the one relay probe HistoryPage may run, so a
// slow relay cannot hold a scroll page past the frontend's own read timeout.
const historyPageProbeTimeout = 10 * time.Second

// HistoryPage returns up to limit stored messages older than the cursor plus
// whether older messages remain, touching the network only when the store cannot
// answer both.
//
// The store read comes first: a full page with older rows still behind it is a
// cache hit. When the page ended at the store's trimmed tail, the store's own
// more flag cannot tell "the relays have nothing older" from "this device has
// nothing older", so answering needs a probe — unless an earlier probe recorded
// a history frontier at or below the cursor: that proof plus the stored page
// settles it, which is what makes a prefetched page free on the read that
// consumes it.
//
// An empty page is never answered from a frontier: only a probe can fetch the
// wraps, so a read that has nothing stored always probes.
func (s *Session) HistoryPage(ctx context.Context, channelID [32]byte, before HistoryCursor, limit int) ([]HistoryMessage, bool, error) {
	messages, more, err := s.HistoryBefore(ctx, channelID, before, limit)
	if err != nil || more || limit < 1 {
		return messages, more, err
	}
	if len(messages) > 0 {
		if f, ok := s.historyFrontier(ctx, channelID); ok && f.covers(before) {
			return messages, true, nil
		}
	}
	probeCtx, cancel := context.WithTimeout(ctx, historyPageProbeTimeout)
	defer cancel()
	relayMore, backfillErr := s.BackfillChannelBefore(probeCtx, channelID, before, limit)
	if backfillErr != nil {
		// Older history is best-effort: the stored page is still an answer.
		return messages, more, nil
	}
	messages, more, err = s.HistoryBefore(ctx, channelID, before, limit)
	if err != nil {
		return nil, false, err
	}
	return messages, more || relayMore, nil
}

// acceptChatWrap applies the chat scope's author and id checks before a
// backfilled wrap is opened, matching the differential syncer so a relay cannot
// inject a forged wrap.
func (s *Session) acceptChatWrap(sc planeScope, evt nostr.Event) bool {
	if sc.address != nostr.ZeroPK && evt.PubKey != sc.address {
		return false
	}
	return evt.CheckID()
}
