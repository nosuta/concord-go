// Package client is the engine facade: the single high-level entry point a
// frontend (CLI, GUI, tests) talks to. It bundles the low-level pkg/*
// packages into a Client that owns accounts and per-(account, community)
// sessions, and it exposes everything a frontend needs through typed events
// on a bus plus cancellable methods.
//
// The package never touches stdin/stdout, flags, or any I/O framework: input
// arrives as method arguments and structs, output leaves as events on a
// channel, and every long-running operation takes a context.Context.
package client

import (
	"sync"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/join"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// Event is everything the engine publishes to a frontend. The unexported
// marker keeps the set closed: consumers type-switch, producers are internal.
type Event interface {
	isEvent()
}

// MessageEvent is one chat message opened from a channel's stream.
type MessageEvent struct {
	Community [32]byte
	Channel   [32]byte
	Author    nostr.PubKey
	Content   string
	At        wire.Millis
	// ExpiresAt is the NIP-40 deadline in unix seconds for a disappearing
	// message (CORD-08), or 0 for a durable one.
	ExpiresAt nostr.Timestamp
	// QuoteID/QuoteAuthor name the message this one inline-quotes (NIP-C7 q
	// tag): the quoted rumor id and its author. Both are zero for a plain
	// message.
	QuoteID     nostr.ID
	QuoteAuthor nostr.PubKey
	// Subject is the CORD-03 §3 titled-post subject, or empty for an untitled
	// message.
	Subject string
	// Emojis are the NIP-30 custom emojis the message defines for its own
	// content, mapping a `:shortcode:` token to an image URL.
	Emojis []CustomEmoji
	// Media are the NIP-92 `imeta` attachments the message carries.
	Media []MediaAttachment
	// Rumor is the opened, unsigned chat rumor (kind 9 by default).
	Rumor nostr.Event
	// RoleMentions are the CORD-04 §8 role pings that notify this account.
	RoleMentions []community.RoleMention
	// MentionsEveryone is true when the message carries an effective
	// @everyone ping for this session (CORD-04 §3).
	MentionsEveryone bool
}

func (MessageEvent) isEvent() {}

// ThreadReplyEvent is one live kind-1111 threaded reply opened from a channel.
// It replaces the MessageEvent a top-level chat message would emit: threaded
// replies are not shown individually in the timeline but aggregated by root.
type ThreadReplyEvent struct {
	Community [32]byte
	Channel   [32]byte
	Reply     ThreadReply
}

func (ThreadReplyEvent) isEvent() {}

// ReactionEvent announces one NIP-25 reaction added to or retracted from a
// message in a channel. Target is the reacted-to rumor id, ID the reaction's own
// rumor id (used to retract it), and Key the normalized display key (👍/👎 or an
// emoji or `:shortcode:`). URL carries the NIP-30 image for a custom emoji.
// Removed is true when a kind-5 delete retracted the reaction.
type ReactionEvent struct {
	Community [32]byte
	Channel   [32]byte
	Target    nostr.ID
	Author    nostr.PubKey
	ID        nostr.ID
	Key       string
	URL       string
	At        wire.Millis
	Removed   bool
}

func (ReactionEvent) isEvent() {}

// RefoundedEvent announces an epoch advance: this session has adopted a new
// community_root and control material (CORD-06 §3).
type RefoundedEvent struct {
	Community [32]byte
	Epoch     uint64
	Removed   []nostr.PubKey
	// Sever is set when the adopted rotation was marked as containment
	// (CORD-06 §3): invite links minted before Epoch must be retired and
	// never refreshed into the new epoch (the GUI acts on this signal).
	Sever bool
}

func (RefoundedEvent) isEvent() {}

// DissolvedEvent announces that the community's owner published a
// dissolution tombstone: the community is sealed read-only (CORD-02 §9).
type DissolvedEvent struct {
	Community [32]byte
	Owner     nostr.PubKey
}

func (DissolvedEvent) isEvent() {}

// TimerEvent is a CORD-08 timer notice: staff recorded a new
// disappearing-messages timer for the community.
type TimerEvent struct {
	Community    [32]byte
	Channel      [32]byte
	Author       nostr.PubKey
	TimerSeconds uint64
	At           wire.Millis
}

func (TimerEvent) isEvent() {}

// PresenceEvent is one accepted CORD-07 voice presence announcement: a
// member announced they joined or left a call in a Channel. Verified is
// false when the announced SFU identity is contested (claimed by more than
// one fresh author), in which case it proves nothing about either.
type PresenceEvent struct {
	Community [32]byte
	Channel   [32]byte
	Author    nostr.PubKey
	Joined    bool
	Identity  string
	Broker    string
	At        wire.Millis
	Verified  bool
	// Transport/Endpoint/Relay name a peer-to-peer call presence (CORD-07 §4).
	// OtherTransport marks members the client cannot join: the GUI shows them
	// as "in a call elsewhere" instead of dropping them.
	Transport      string
	Endpoint       string
	Relay          string
	OtherTransport bool
}

func (PresenceEvent) isEvent() {}

// TypingEvent is one accepted typing indicator: a member is composing a
// message in Channel. Until is the unix-millisecond instant the indicator
// stops being live (At + typing.Window); a frontend drops it when a message
// from Author arrives or the deadline passes.
type TypingEvent struct {
	Community [32]byte
	Channel   [32]byte
	Author    nostr.PubKey
	Until     wire.Millis
	At        wire.Millis
}

func (TypingEvent) isEvent() {}

// MembershipEvent is a coalesced Guestbook change: a Join, Leave, or Kick.
type MembershipEvent struct {
	Community [32]byte
	Member    nostr.PubKey
	Present   bool
	Kicked    bool
	At        wire.Millis
	Rumor     nostr.Event
}

func (MembershipEvent) isEvent() {}

// EditionEvent is one accepted Control Plane edition, i.e. one audit-log
// entry the frontend may display or export.
type EditionEvent struct {
	Community [32]byte
	Entry     community.AuditEntry
}

func (EditionEvent) isEvent() {}

// SyncEvent reports the outcome of a differential sync pass.
type SyncEvent struct {
	Community [32]byte
	// Channel is the channel a chat catch-up was scoped to, or the zero id for
	// a full/state sync. A frontend uses it to tell its own channel catch-up
	// (the signal that a store-first empty page is genuinely empty) apart from
	// an unrelated community sync.
	Channel [32]byte
	Stored  int
	Cursor  nostr.Timestamp
}

func (SyncEvent) isEvent() {}

// ProfilesEvent announces that the engine refreshed kind-0 metadata for
// PubKeys in the background, so a frontend can re-resolve names and avatars.
// Profiles are account-global (not owned by one community), so a subscriber
// behind a community filter must still receive it.
type ProfilesEvent struct {
	PubKeys []nostr.PubKey
}

func (ProfilesEvent) isEvent() {}

// JoinInboxEvent announces a fresh fold of a Community's CORD-09 Join Inbox
// from the live RunJoinInbox subscription. View already reflects the current
// Roster authority and Banlist when the event was produced; sensitive queue
// data is only emitted to staff clients that hold control_root and review
// authority.
type JoinInboxEvent struct {
	Account   nostr.PubKey
	Community [32]byte
	Epoch     uint64
	Inbox     nostr.PubKey
	View      join.InboxView
}

func (JoinInboxEvent) isEvent() {}

// ReadyEvent announces that a session is open and its initial views have
// been computed, so a frontend can render before traffic arrives.
type ReadyEvent struct {
	Community [32]byte
	Account   nostr.PubKey
	Members   []nostr.PubKey
	Channels  []community.ChannelMetadata
}

func (ReadyEvent) isEvent() {}

// DmEvent announces one direct message that was opened, sent, or received for
// an account. Peer is the conversation partner; Message.Peer carries the same
// value for convenience.
type DmEvent struct {
	Account nostr.PubKey
	Peer    nostr.PubKey
	Message DmMessage
}

func (DmEvent) isEvent() {}

// ErrorEvent reports a recoverable failure (a malformed relay event, a
// write attempted without the needed key). Fatal errors are returned from
// methods instead.
type ErrorEvent struct {
	Community [32]byte
	Op        string
	Err       error
}

func (ErrorEvent) isEvent() {}

// Subscription is one bus consumer. Receiving stops when the subscription is
// closed; the caller must not close Events itself.
type Subscription struct {
	bus  *Bus
	ch   chan Event
	once sync.Once
}

// Events returns the receive-only event channel.
func (s *Subscription) Events() <-chan Event { return s.ch }

// Close detaches the subscription. It is idempotent.
func (s *Subscription) Close() {
	s.once.Do(func() {
		s.bus.remove(s)
		close(s.ch)
	})
}

// Bus fans events out to subscribers. Publish never blocks: a subscriber
// whose buffer is full loses the event (counted in Dropped) rather than
// stalling the engine goroutines.
type Bus struct {
	mu      sync.RWMutex
	subs    map[*Subscription]struct{}
	onDrop  func(Event)
	dropped uint64
	closed  bool
}

// NewBus creates an empty event bus.
func NewBus() *Bus {
	return &Bus{subs: map[*Subscription]struct{}{}}
}

// Subscribe registers a consumer with the given channel buffer. A buffer
// below 1 is raised to 1 so a consumer always has room for one event.
func (b *Bus) Subscribe(buffer int) *Subscription {
	if buffer < 1 {
		buffer = 1
	}
	sub := &Subscription{bus: b, ch: make(chan Event, buffer)}
	b.mu.Lock()
	if b.closed {
		// A subscription to a retired engine must end immediately, so the
		// frontend re-subscribes to the current one instead of hanging on a
		// bus that will never publish again.
		b.mu.Unlock()
		sub.Close()
		return sub
	}
	b.subs[sub] = struct{}{}
	b.mu.Unlock()
	return sub
}

// Close retires the bus and ends every subscription. A frontend that holds a
// stream from this engine sees onDone and re-subscribes to the replacement
// engine; without this it stays attached to a dead bus forever and misses
// every ReadyEvent published by newly adopted sessions.
func (b *Bus) Close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	subs := make([]*Subscription, 0, len(b.subs))
	for sub := range b.subs {
		subs = append(subs, sub)
	}
	b.subs = map[*Subscription]struct{}{}
	b.mu.Unlock()
	for _, sub := range subs {
		sub.Close()
	}
}

// Publish delivers an event to every subscriber without blocking.
func (b *Bus) Publish(ev Event) {
	if ev == nil {
		return
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.closed {
		return
	}
	for sub := range b.subs {
		select {
		case sub.ch <- ev:
		default:
			b.noteDrop(ev)
		}
	}
}

func (b *Bus) noteDrop(ev Event) {
	b.dropped++
	if b.onDrop != nil {
		b.onDrop(ev)
	}
}

// SetDropHandler installs a callback invoked when an event is dropped
// because a subscriber was full. It must not block.
func (b *Bus) SetDropHandler(fn func(Event)) {
	b.mu.Lock()
	b.onDrop = fn
	b.mu.Unlock()
}

// Dropped reports how many deliveries were skipped due to full buffers.
func (b *Bus) Dropped() uint64 {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.dropped
}

// SubscriberCount reports how many live subscriptions the bus holds. It is a
// diagnostic for a frontend that may be leaking streams.
func (b *Bus) SubscriberCount() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.subs)
}

// BufferedEvents reports how many events are waiting in subscriber buffers.
// With few subscribers a large value means a slow or leaked stream is holding
// events that a smaller buffer would have dropped.
func (b *Bus) BufferedEvents() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	n := 0
	for sub := range b.subs {
		n += len(sub.ch)
	}
	return n
}

// ResetDropped clears the drop count. A frontend calls it once it has
// recovered the missed state (an explicit sync), so the warning badge reflects
// drops since the last recovery rather than every drop since startup.
func (b *Bus) ResetDropped() {
	b.mu.Lock()
	b.dropped = 0
	b.mu.Unlock()
}

func (b *Bus) remove(sub *Subscription) {
	b.mu.Lock()
	delete(b.subs, sub)
	b.mu.Unlock()
}

// DirectiveEvent announces a voice directive observed in a call (CORD-07 §7).
type DirectiveEvent struct {
	Community [32]byte
	Channel   [32]byte
	Author    nostr.PubKey
	Target    nostr.PubKey
	Verb      string
	To        *[32]byte
	At        wire.Millis
}

func (DirectiveEvent) isEvent() {}

// MessageRetractedEvent tells a frontend to remove a message it had already
// shown: a later fold (Writers ledger stop, ban, role strip) withdrew the
// standing that admitted it (CORD-03 §1 take-backs), or its author deleted it
// with a NIP-09 kind-5 delete. For an author delete, Author is the delete's
// author and matches the message's author; it is zero for a moderation
// take-back, including a moderator's kind-5 delete of another member's post.
type MessageRetractedEvent struct {
	Community [32]byte
	Channel   [32]byte
	ID        nostr.ID
	Author    nostr.PubKey
}

func (MessageRetractedEvent) isEvent() {}
