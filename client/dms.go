package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nosuta/concord-go/pkg/dm"
	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// maxDmMessagesPerPeer caps how many decoded messages are retained per
// conversation, so a long-lived DM thread cannot grow a blob without bound.
const maxDmMessagesPerPeer = 2000

// dmRelayListTTL bounds how long an account's advertised kind-10050 DM relay
// list is trusted before it is fetched again.
const dmRelayListTTL = 10 * time.Minute

// DefaultDmPage is the page size DmMessages uses when the caller asks for none.
const DefaultDmPage = 100

// DmMessage is one decoded direct message as the frontend sees it. Peer is the
// conversation partner from the account's point of view; a self-copied
// outgoing message has Outgoing true.
type DmMessage struct {
	ID        nostr.ID
	WrapID    nostr.ID
	Peer      nostr.PubKey
	Author    nostr.PubKey
	Recipient nostr.PubKey
	Content   string
	At        wire.Millis
	Outgoing  bool
}

// DmThread is one conversation summary for the Inbox list. Unread is true when
// the newest incoming message is newer than the read marker.
type DmThread struct {
	Peer     nostr.PubKey
	LastAt   wire.Millis
	LastText string
	Unread   bool
	Muted    bool
	// Request is true when the peer has sent messages but the account has
	// never replied, i.e. an unknown sender the user may want to isolate.
	Request bool
	// Blocked is true when the account has blocked the peer: sends are refused
	// and incoming messages are dropped.
	Blocked bool
}

// dmMessageRecord is the persisted form of one decoded message.
type dmMessageRecord struct {
	ID        string `json:"id"`
	WrapID    string `json:"wrap_id,omitempty"`
	Peer      string `json:"peer"`
	Author    string `json:"author"`
	Recipient string `json:"recipient"`
	Content   string `json:"content"`
	At        int64  `json:"at"`
	Outgoing  bool   `json:"outgoing,omitempty"`
}

// dmThreadRecord is the persisted conversation summary.
type dmThreadRecord struct {
	Peer           string `json:"peer"`
	LastAt         int64  `json:"last_at"`
	LastText       string `json:"last_text,omitempty"`
	LastIncomingAt int64  `json:"last_incoming_at,omitempty"`
	Muted          bool   `json:"muted,omitempty"`
	// Sent records that the account has sent at least one message to the peer,
	// which retires the "message request" state (see DmThread.Request).
	Sent bool `json:"sent,omitempty"`
	// Blocked records that the account has blocked the peer.
	Blocked bool `json:"blocked,omitempty"`
}

// SendDm seals text into a NIP-17 gift wrap for peer, publishes the sender's
// copy to the account's own DM relays and the recipient's copy to the peer's
// kind-10050 relays, and records the message locally.
//
// NIP-17 is strict about relays: the account must have a DM relay set, and the
// recipient must advertise one (kind 10050). A peer without a list is treated
// as not ready to receive messages and SendDm fails before storing anything.
// A publish failure still returns the locally stored message alongside the
// error, so the caller can show it as unsent.
func (c *Client) SendDm(ctx context.Context, account, peer nostr.PubKey, text string, at wire.Millis) (DmMessage, error) {
	if account == nostr.ZeroPK || peer == nostr.ZeroPK || account == peer {
		return DmMessage{}, dm.ErrNoRecipient
	}
	signer, ok := c.accountSigner(account)
	if !ok {
		return DmMessage{}, ErrNoAccount
	}
	if c.cfg.Pool == nil {
		return DmMessage{}, ErrNoPool
	}
	blocked, err := c.dmThreadBlocked(ctx, account, peer)
	if err != nil {
		return DmMessage{}, err
	}
	if blocked {
		return DmMessage{}, ErrDmBlocked
	}
	ourRelays := c.dmOwnRelays(ctx, account)
	if len(ourRelays) == 0 {
		return DmMessage{}, ErrNoDmRelays
	}
	theirRelays, err := c.dmPeerRelays(ctx, peer)
	if err != nil {
		return DmMessage{}, err
	}
	if at == 0 {
		at = c.Now()
	}
	msg, toSelf, toPeer, err := dm.Seal(ctx, signer, peer, text, at)
	if err != nil {
		return DmMessage{}, err
	}
	stored, _, err := c.recordDm(ctx, account, msg)
	if err != nil {
		return DmMessage{}, err
	}

	// The self copy is best-effort (multi-device): the account's other devices
	// read it, but failing to publish it must not hide the message here.
	_ = c.publishEventBestEffort(ctx, ourRelays, toSelf)
	if err := c.publishEventBestEffort(ctx, theirRelays, toPeer); err != nil {
		c.bus.Publish(DmEvent{Account: account, Peer: peer, Message: stored})
		return stored, fmt.Errorf("client: send dm: %w", err)
	}
	c.bus.Publish(DmEvent{Account: account, Peer: peer, Message: stored})
	return stored, nil
}

// RunDm subscribes to the account's DM gift wraps on its own DM relays and on
// the relays of its joined communities, and records each opened message until
// ctx is cancelled. Community relays are included so Direct Invites (and DMs)
// delivered through the sender's community-relay fallback still arrive when the
// account has no working kind-10050 DM relay of its own. Only one subscription
// may run per account. Messages that are not addressed to account, or that
// fail to decrypt, are ignored.
func (c *Client) RunDm(ctx context.Context, account nostr.PubKey) error {
	if c.cfg.Pool == nil {
		return ErrNoPool
	}
	signer, ok := c.accountSigner(account)
	if !ok {
		return ErrNoAccount
	}
	if c.isClosed() {
		return ErrClosed
	}
	relays := mergeRelays(c.dmOwnRelays(ctx, account), c.sessionRelays(account))
	if len(relays) == 0 {
		return ErrNoDmRelays
	}

	c.dmMu.Lock()
	if _, running := c.dmRuns[account]; running {
		c.dmMu.Unlock()
		return errors.New("client: dm subscription already running")
	}
	runCtx, cancel := context.WithCancel(ctx)
	c.dmRuns[account] = cancel
	c.dmMu.Unlock()
	defer func() {
		c.dmMu.Lock()
		delete(c.dmRuns, account)
		c.dmMu.Unlock()
		cancel()
	}()

	events := c.cfg.Pool.SubscribeMany(runCtx, relays, nostr.Filter{
		Kinds: []nostr.Kind{dm.KindGiftWrap},
		Tags:  nostr.TagMap{"p": []string{account.Hex()}},
	}, nostr.SubscriptionOptions{Label: "concord-dm"})
	for {
		select {
		case <-runCtx.Done():
			return runCtx.Err()
		case relayEvent, ok := <-events:
			if !ok {
				return nil
			}
			msg, err := dm.Open(runCtx, relayEvent.Event, account, signer)
			if err != nil {
				// A CORD-05 §6 Direct Invite is also a kind-1059 wrap p-tagged to
				// the account; it opens to a kind 3313 rumor, not kind 14.
				if bundle, inviter, at, derr := invite.OpenDirectInviteKeyer(runCtx, relayEvent.Event, account, signer); derr == nil {
					_ = c.recordReceivedDirectInvite(runCtx, account, inviter, at, bundle)
				}
				continue
			}
			// Drop messages from a blocked peer.
			if blocked, err := c.dmThreadBlocked(runCtx, account, msg.Peer(account)); err == nil && blocked {
				continue
			}
			stored, fresh, err := c.recordDm(runCtx, account, msg)
			if err != nil || !fresh {
				continue
			}
			c.bus.Publish(DmEvent{Account: account, Peer: stored.Peer, Message: stored})
		}
	}
}

// DmConversations returns the account's conversations, newest activity first.
func (c *Client) DmConversations(ctx context.Context, account nostr.PubKey) ([]DmThread, error) {
	records, err := c.loadDmThreads(ctx, account)
	if err != nil {
		return nil, err
	}
	read, err := c.loadDmRead(ctx, account)
	if err != nil {
		return nil, err
	}
	out := make([]DmThread, 0, len(records))
	for _, rec := range records {
		peer, err := nostr.PubKeyFromHex(rec.Peer)
		if err != nil {
			continue
		}
		out = append(out, DmThread{
			Peer:     peer,
			LastAt:   wire.Millis(rec.LastAt),
			LastText: rec.LastText,
			Unread:   rec.LastIncomingAt > read[rec.Peer],
			Muted:    rec.Muted,
			Request:  !rec.Sent && rec.LastIncomingAt > 0,
			Blocked:  rec.Blocked,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].LastAt != out[j].LastAt {
			return out[i].LastAt > out[j].LastAt
		}
		return out[i].Peer.Hex() < out[j].Peer.Hex()
	})
	return out, nil
}

// DmMessages returns up to limit messages of the account's conversation with
// peer that are older than before (exclusive; zero means no bound), in
// chronological order. The second result reports whether older messages exist
// beyond the returned page.
func (c *Client) DmMessages(ctx context.Context, account, peer nostr.PubKey, before wire.Millis, limit int) ([]DmMessage, bool, error) {
	records, err := c.loadDmMessages(ctx, account, peer)
	if err != nil {
		return nil, false, err
	}
	if limit <= 0 {
		limit = DefaultDmPage
	}
	eligible := make([]DmMessage, 0, len(records))
	for _, rec := range records {
		msg, ok := rec.toMessage()
		if !ok {
			continue
		}
		if before > 0 && msg.At >= before {
			continue
		}
		eligible = append(eligible, msg)
	}
	hasMore := len(eligible) > limit
	if hasMore {
		eligible = eligible[len(eligible)-limit:]
	}
	return eligible, hasMore, nil
}

// MarkDmRead advances the account's read marker for peer to at. It only moves
// forward, so an out-of-order update cannot un-read messages.
func (c *Client) MarkDmRead(ctx context.Context, account, peer nostr.PubKey, at wire.Millis) error {
	if c.cfg.Store == nil {
		return ErrNoStore
	}
	markers, err := c.loadDmRead(ctx, account)
	if err != nil {
		return err
	}
	if int64(at) <= markers[peer.Hex()] {
		return nil
	}
	markers[peer.Hex()] = int64(at)
	return c.saveDmRead(ctx, account, markers)
}

// recordDm persists one decoded message and its thread summary. It reports
// fresh=false when the message was already stored (for example a relay
// backfill), so the caller does not re-emit it.
func (c *Client) recordDm(ctx context.Context, account nostr.PubKey, msg dm.Message) (DmMessage, bool, error) {
	if c.cfg.Store == nil {
		return DmMessage{}, false, ErrNoStore
	}
	peer := msg.Peer(account)
	if peer == nostr.ZeroPK {
		return DmMessage{}, false, dm.ErrNoRecipient
	}
	out := dmMessageFrom(msg, peer, account)

	records, err := c.loadDmMessages(ctx, account, peer)
	if err != nil {
		return DmMessage{}, false, err
	}
	for _, rec := range records {
		if rec.ID == msg.ID.Hex() {
			return out, false, nil
		}
	}
	records = append(records, dmRecordFrom(out))
	sort.SliceStable(records, func(i, j int) bool {
		if records[i].At != records[j].At {
			return records[i].At < records[j].At
		}
		return records[i].ID < records[j].ID
	})
	if len(records) > maxDmMessagesPerPeer {
		records = records[len(records)-maxDmMessagesPerPeer:]
	}
	if err := c.saveDmMessages(ctx, account, peer, records); err != nil {
		return DmMessage{}, false, err
	}
	if err := c.touchDmThread(ctx, account, peer, records, out); err != nil {
		return DmMessage{}, false, err
	}
	// Aggregate any invite links an incoming message carries (best-effort: the
	// message is already stored).
	if !out.Outgoing {
		_ = c.recordReceivedInvite(ctx, account, out.Author, out.At, out.Content)
	}
	return out, true, nil
}

// touchDmThread updates the peer's conversation summary from the (sorted)
// message set and the message just recorded.
func (c *Client) touchDmThread(ctx context.Context, account, peer nostr.PubKey, records []dmMessageRecord, msg DmMessage) error {
	threads, err := c.loadDmThreads(ctx, account)
	if err != nil {
		return err
	}
	var rec *dmThreadRecord
	for i := range threads {
		if threads[i].Peer == peer.Hex() {
			rec = &threads[i]
			break
		}
	}
	if rec == nil {
		threads = append(threads, dmThreadRecord{Peer: peer.Hex()})
		rec = &threads[len(threads)-1]
	}
	if len(records) > 0 {
		newest := records[len(records)-1]
		rec.LastAt = newest.At
		rec.LastText = dmPreview(newest.Content)
	}
	if !msg.Outgoing && int64(msg.At) > rec.LastIncomingAt {
		rec.LastIncomingAt = int64(msg.At)
	}
	if msg.Outgoing {
		rec.Sent = true
	}
	return c.saveDmThreads(ctx, account, threads)
}

// SetDmMuted mutes or unmutes a conversation. A muted conversation keeps its
// unread state in the store but frontends suppress the badge.
func (c *Client) SetDmMuted(ctx context.Context, account, peer nostr.PubKey, muted bool) error {
	return c.updateDmThread(ctx, account, peer, func(rec *dmThreadRecord) {
		rec.Muted = muted
	})
}

// BlockDm blocks or unblocks a peer. While blocked, SendDm refuses and incoming
// messages from the peer are dropped.
func (c *Client) BlockDm(ctx context.Context, account, peer nostr.PubKey, blocked bool) error {
	return c.updateDmThread(ctx, account, peer, func(rec *dmThreadRecord) {
		rec.Blocked = blocked
	})
}

// updateDmThread applies fn to a peer's thread record, creating it when absent.
func (c *Client) updateDmThread(ctx context.Context, account, peer nostr.PubKey, fn func(*dmThreadRecord)) error {
	if c.cfg.Store == nil {
		return ErrNoStore
	}
	if peer == nostr.ZeroPK {
		return dm.ErrNoRecipient
	}
	threads, err := c.loadDmThreads(ctx, account)
	if err != nil {
		return err
	}
	index := -1
	for i := range threads {
		if threads[i].Peer == peer.Hex() {
			index = i
			break
		}
	}
	if index < 0 {
		threads = append(threads, dmThreadRecord{Peer: peer.Hex()})
		index = len(threads) - 1
	}
	fn(&threads[index])
	return c.saveDmThreads(ctx, account, threads)
}

// dmThreadBlocked reports whether the account has blocked peer.
func (c *Client) dmThreadBlocked(ctx context.Context, account, peer nostr.PubKey) (bool, error) {
	if c.cfg.Store == nil {
		return false, ErrNoStore
	}
	threads, err := c.loadDmThreads(ctx, account)
	if err != nil {
		return false, err
	}
	for _, rec := range threads {
		if rec.Peer == peer.Hex() {
			return rec.Blocked, nil
		}
	}
	return false, nil
}

// --- relay resolution ---------------------------------------------------

// dmOwnRelays resolves the account's own DM relay set: the configured DM set,
// or the account's advertised kind-10050 list. It returns nil when neither is
// available, which makes the account unable to send or receive DMs (NIP-17
// has no fallback: DMs travel only over DM relays).
func (c *Client) dmOwnRelays(ctx context.Context, account nostr.PubKey) []string {
	if relays := mergeRelays(c.cfg.DmRelays); len(relays) > 0 {
		return relays
	}
	return c.advertisedDmRelays(ctx, account)
}

// advertisedDmRelays returns the account's kind-10050 relay list, cached for
// dmRelayListTTL.
func (c *Client) advertisedDmRelays(ctx context.Context, account nostr.PubKey) []string {
	if c.cfg.Pool == nil {
		return nil
	}
	c.relayMu.Lock()
	if entry, ok := c.dmRelayCache[account]; ok && c.cfg.Now().Sub(entry.at) < dmRelayListTTL {
		c.relayMu.Unlock()
		return entry.write
	}
	c.relayMu.Unlock()

	via := mergeRelays(c.cfg.Relays, c.cfg.ReadRelays, c.signerRelaysFor(account), c.sessionRelays(account))
	list := c.dmRelayListFrom(ctx, via, account)
	c.relayMu.Lock()
	c.dmRelayCache[account] = relayListCache{write: list, at: c.cfg.Now()}
	c.relayMu.Unlock()
	return list
}

// dmPeerRelays resolves where to deliver a message for peer: only the peer's
// advertised kind-10050 DM list. Per NIP-17 a client MUST publish only to the
// recipient's kind-10050 relays, and a missing list means the peer is not ready
// to receive messages, so this returns ErrPeerNoDmRelays rather than falling
// back to NIP-65 or the configured relays.
func (c *Client) dmPeerRelays(ctx context.Context, peer nostr.PubKey) ([]string, error) {
	via := mergeRelays(c.cfg.Relays, c.cfg.ReadRelays, c.cfg.DmRelays)
	list := c.dmRelayListFrom(ctx, via, peer)
	if len(list) == 0 {
		return nil, ErrPeerNoDmRelays
	}
	return list, nil
}

// directInviteRelays resolves where to deliver a CORD-05 §6 Direct Invite: the
// recipient's kind-10050 DM relays, then their NIP-65 read relays, then the
// relays of the sender's joined communities. Unlike DM delivery it allows the
// NIP-65 fallback, as the spec specifies. Community relays are both a last
// fallback target and a retry set when the advertised DM relays fail: public
// NIP-17 relays are unreliable and may keep a recipient's stale kind-10050 list
// on the network after the relay itself is gone. The NIP-19 nprofile relay
// hints widen only the query relay set used to discover the recipient's lists;
// they are never addressed as delivery targets themselves.
func (c *Client) directInviteRelays(ctx context.Context, account, recipient nostr.PubKey, hints []string) (primary, fallback []string) {
	communities := c.sessionRelays(account)
	via := mergeRelays(c.cfg.Relays, c.cfg.ReadRelays, c.cfg.DmRelays, communities, normalizeRelaySet(hints))
	if list := c.dmRelayListFrom(ctx, via, recipient); len(list) > 0 {
		return list, communities
	}
	if read, _, err := c.relayListFrom(ctx, via, recipient); err == nil && len(read) > 0 {
		return read, communities
	}
	return communities, nil
}

// dmRelayListFrom fetches the newest valid kind-10050 event authored by account
// from relays and parses its relay tags.
func (c *Client) dmRelayListFrom(ctx context.Context, relays []string, account nostr.PubKey) []string {
	if c.cfg.Pool == nil {
		return nil
	}
	filter := nostr.Filter{
		Kinds:   []nostr.Kind{dm.KindDMRelayList},
		Authors: []nostr.PubKey{account},
	}
	newest := nostr.Event{}
	found := false
	for result := range c.cfg.Pool.FetchMany(ctx, relays, filter, nostr.SubscriptionOptions{}) {
		evt := result.Event
		if evt.Kind != dm.KindDMRelayList || evt.PubKey != account {
			continue
		}
		if !evt.VerifyIDAndSignature() {
			continue
		}
		if !found || evt.CreatedAt > newest.CreatedAt {
			newest, found = evt, true
		}
	}
	if !found {
		return nil
	}
	return dm.Relays(newest)
}

// --- persistence ---------------------------------------------------------

func dmThreadsKey(account nostr.PubKey) string {
	return "concord/dm-threads/" + account.Hex()
}

func dmMessagesKey(account, peer nostr.PubKey) string {
	return "concord/dm-messages/" + account.Hex() + "/" + peer.Hex()
}

func dmReadKey(account nostr.PubKey) string {
	return "concord/dm-read/" + account.Hex()
}

func (c *Client) loadDmThreads(ctx context.Context, account nostr.PubKey) ([]dmThreadRecord, error) {
	if c.cfg.Store == nil {
		return nil, ErrNoStore
	}
	raw, ok, err := c.cfg.Store.Blob(ctx, dmThreadsKey(account))
	if err != nil || !ok {
		return nil, err
	}
	var records []dmThreadRecord
	if err := json.Unmarshal(raw, &records); err != nil {
		return nil, fmt.Errorf("client: corrupt dm threads: %w", err)
	}
	return records, nil
}

func (c *Client) saveDmThreads(ctx context.Context, account nostr.PubKey, records []dmThreadRecord) error {
	encoded, err := json.Marshal(records)
	if err != nil {
		return err
	}
	return c.cfg.Store.PutBlob(ctx, dmThreadsKey(account), encoded)
}

func (c *Client) loadDmMessages(ctx context.Context, account, peer nostr.PubKey) ([]dmMessageRecord, error) {
	if c.cfg.Store == nil {
		return nil, ErrNoStore
	}
	raw, ok, err := c.cfg.Store.Blob(ctx, dmMessagesKey(account, peer))
	if err != nil || !ok {
		return nil, err
	}
	var records []dmMessageRecord
	if err := json.Unmarshal(raw, &records); err != nil {
		return nil, fmt.Errorf("client: corrupt dm messages: %w", err)
	}
	return records, nil
}

func (c *Client) saveDmMessages(ctx context.Context, account, peer nostr.PubKey, records []dmMessageRecord) error {
	encoded, err := json.Marshal(records)
	if err != nil {
		return err
	}
	return c.cfg.Store.PutBlob(ctx, dmMessagesKey(account, peer), encoded)
}

func (c *Client) loadDmRead(ctx context.Context, account nostr.PubKey) (map[string]int64, error) {
	if c.cfg.Store == nil {
		return nil, ErrNoStore
	}
	out := map[string]int64{}
	raw, ok, err := c.cfg.Store.Blob(ctx, dmReadKey(account))
	if err != nil || !ok {
		return out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]int64{}, nil
	}
	return out, nil
}

func (c *Client) saveDmRead(ctx context.Context, account nostr.PubKey, markers map[string]int64) error {
	encoded, err := json.Marshal(markers)
	if err != nil {
		return err
	}
	return c.cfg.Store.PutBlob(ctx, dmReadKey(account), encoded)
}

// --- conversions ---------------------------------------------------------

func dmMessageFrom(msg dm.Message, peer, account nostr.PubKey) DmMessage {
	return DmMessage{
		ID:        msg.ID,
		WrapID:    msg.WrapID,
		Peer:      peer,
		Author:    msg.Author,
		Recipient: msg.Recipient,
		Content:   msg.Content,
		At:        msg.At,
		Outgoing:  msg.Outgoing(account),
	}
}

func dmRecordFrom(msg DmMessage) dmMessageRecord {
	return dmMessageRecord{
		ID:        msg.ID.Hex(),
		WrapID:    msg.WrapID.Hex(),
		Peer:      msg.Peer.Hex(),
		Author:    msg.Author.Hex(),
		Recipient: msg.Recipient.Hex(),
		Content:   msg.Content,
		At:        int64(msg.At),
		Outgoing:  msg.Outgoing,
	}
}

func (r dmMessageRecord) toMessage() (DmMessage, bool) {
	id, err := nostr.IDFromHex(r.ID)
	if err != nil {
		return DmMessage{}, false
	}
	peer, err := nostr.PubKeyFromHex(r.Peer)
	if err != nil {
		return DmMessage{}, false
	}
	author, err := nostr.PubKeyFromHex(r.Author)
	if err != nil {
		return DmMessage{}, false
	}
	recipient, err := nostr.PubKeyFromHex(r.Recipient)
	if err != nil {
		return DmMessage{}, false
	}
	var wrapID nostr.ID
	if r.WrapID != "" {
		if parsed, err := nostr.IDFromHex(r.WrapID); err == nil {
			wrapID = parsed
		}
	}
	return DmMessage{
		ID:        id,
		WrapID:    wrapID,
		Peer:      peer,
		Author:    author,
		Recipient: recipient,
		Content:   r.Content,
		At:        wire.Millis(r.At),
		Outgoing:  r.Outgoing,
	}, true
}

// dmPreview shortens a message body for the conversation list.
func dmPreview(content string) string {
	const max = 120
	content = strings.ReplaceAll(content, "\n", " ")
	if len(content) <= max {
		return content
	}
	return content[:max]
}

// isClosed reports whether Close has run.
func (c *Client) isClosed() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.closed
}
