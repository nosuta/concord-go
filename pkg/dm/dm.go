// Package dm implements NIP-17 private direct messages: the account-level
// messaging plane that sits outside Concord's community scope. A direct
// message is an unsigned kind-14 rumor sealed (kind 13) and gift-wrapped
// (kind 1059) with NIP-44, once for the recipient and once as a copy for the
// sender's own other devices.
//
// The package is pure: it never performs I/O. Encryption, signing, and
// decryption are injected as a nostr.Keyer, so the engine can drive local
// keys, NIP-07, or NIP-46 signers through the same path.
package dm

import (
	"context"
	"errors"
	"fmt"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip59"
)

const (
	// KindGiftWrap is the outer NIP-17 gift wrap kind (also NIP-59).
	KindGiftWrap = nostr.KindGiftWrap
	// KindDirectMessage is the NIP-17 rumor kind.
	KindDirectMessage = nostr.KindDirectMessage
	// KindDMRelayList is the NIP-17 DM relay list kind (the account advertises
	// where it wants to receive direct messages).
	KindDMRelayList = nostr.KindDMRelayList
)

// maxDMRelays caps how many relays a kind-10050 event may contribute, matching
// NIP-17's guidance and bounding a subscription fan-out driven by a peer's
// event.
const maxDMRelays = 3

// Errors returned by the package.
var (
	ErrNotGiftWrap      = errors.New("dm: event is not a gift wrap (kind 1059)")
	ErrNotDirectMessage = errors.New("dm: rumor is not a direct message (kind 14)")
	ErrNoRecipient      = errors.New("dm: direct message has no valid recipient")
	ErrBadRumorID       = errors.New("dm: rumor id does not match its content")
)

// Message is one opened direct message. Peer is not stored: callers derive it
// from the account's point of view with Peer, because a self-copied outgoing
// message has Author == account.
type Message struct {
	// ID is the rumor id (stable across the sender's copy and the recipient's).
	ID nostr.ID
	// WrapID is the outer gift-wrap event id, for deduplication by transport.
	WrapID nostr.ID
	// Author is the real sender (the seal's author).
	Author nostr.PubKey
	// Recipient is the p-tagged recipient from the rumor.
	Recipient nostr.PubKey
	// Content is the plaintext message body.
	Content string
	// At is the millisecond send time carried by the rumor.
	At wire.Millis
}

// Peer returns the conversation partner from account's point of view: the
// recipient of an outgoing (self-copied) message, or the author of an incoming
// one.
func (m Message) Peer(account nostr.PubKey) nostr.PubKey {
	if m.Author == account {
		return m.Recipient
	}
	return m.Author
}

// Outgoing reports whether the message was sent by account.
func (m Message) Outgoing(account nostr.PubKey) bool { return m.Author == account }

// Seal builds the NIP-17 covers for one direct message: toSelf is the copy for
// the sender's own relays (multi-device), toPeer is the copy for the
// recipient. Both wrap the same unsigned kind-14 rumor, so opening either
// yields the same ID and timestamp.
func Seal(ctx context.Context, signer nostr.Keyer, recipient nostr.PubKey, content string, at wire.Millis) (Message, nostr.Event, nostr.Event, error) {
	if signer == nil || recipient == nostr.ZeroPK {
		return Message{}, nostr.Event{}, nostr.Event{}, ErrNoRecipient
	}
	if err := wire.CheckPlaintext(len(content)); err != nil {
		return Message{}, nostr.Event{}, nostr.Event{}, err
	}
	author, err := signer.GetPublicKey(ctx)
	if err != nil {
		return Message{}, nostr.Event{}, nostr.Event{}, err
	}
	rumor := nostr.Event{
		Kind:      KindDirectMessage,
		PubKey:    author,
		Content:   content,
		CreatedAt: nostr.Timestamp(int64(at) / 1000),
		Tags:      nostr.Tags{{"p", recipient.Hex()}, wire.MS(at)},
	}
	rumor.ID = rumor.GetID()
	if err := wire.CheckPlaintext(len(rumor.String())); err != nil {
		return Message{}, nostr.Event{}, nostr.Event{}, err
	}

	encrypt := func(peer nostr.PubKey) func(string) (string, error) {
		return func(plaintext string) (string, error) {
			return signer.Encrypt(ctx, plaintext, peer)
		}
	}
	sign := func(evt *nostr.Event) error { return signer.SignEvent(ctx, evt) }

	toSelf, err := nip59.GiftWrap(rumor, author, encrypt(author), sign, nil)
	if err != nil {
		return Message{}, nostr.Event{}, nostr.Event{}, fmt.Errorf("dm: wrap self copy: %w", err)
	}
	toPeer, err := nip59.GiftWrap(rumor, recipient, encrypt(recipient), sign, nil)
	if err != nil {
		return Message{}, nostr.Event{}, nostr.Event{}, fmt.Errorf("dm: wrap recipient copy: %w", err)
	}
	if err := wire.CheckEventSize([]byte(toSelf.String())); err != nil {
		return Message{}, nostr.Event{}, nostr.Event{}, err
	}
	if err := wire.CheckEventSize([]byte(toPeer.String())); err != nil {
		return Message{}, nostr.Event{}, nostr.Event{}, err
	}
	msg := Message{
		ID:        rumor.ID,
		Author:    author,
		Recipient: recipient,
		Content:   content,
		At:        at,
	}
	return msg, toSelf, toPeer, nil
}

// Open verifies and decrypts a received gift wrap addressed to account. It
// rejects anything that is not a kind-1059 event p-tagged to account, a wrap
// or seal with an invalid signature, or a rumor whose id does not match its
// content.
func Open(ctx context.Context, wrap nostr.Event, account nostr.PubKey, signer nostr.Keyer) (Message, error) {
	if wrap.Kind != KindGiftWrap {
		return Message{}, ErrNotGiftWrap
	}
	if !wrap.CheckID() || !wrap.VerifySignature() {
		return Message{}, errors.New("dm: gift wrap signature invalid")
	}
	if !addressedTo(wrap, account) {
		return Message{}, ErrNotGiftWrap
	}
	if signer == nil {
		return Message{}, errors.New("dm: no signer")
	}
	decrypt := func(sender nostr.PubKey, ciphertext string) (string, error) {
		return signer.Decrypt(ctx, ciphertext, sender)
	}
	rumor, err := nip59.GiftUnwrap(wrap, decrypt)
	if err != nil {
		return Message{}, fmt.Errorf("dm: unwrap: %w", err)
	}
	if rumor.Kind != KindDirectMessage {
		return Message{}, ErrNotDirectMessage
	}
	if rumor.ID != rumor.GetID() {
		return Message{}, ErrBadRumorID
	}
	recipient, err := recipientOf(rumor)
	if err != nil {
		return Message{}, err
	}
	at, err := wire.ParseMS(rumor)
	if err != nil {
		return Message{}, fmt.Errorf("dm: %w", err)
	}
	return Message{
		ID:        rumor.ID,
		WrapID:    wrap.ID,
		Author:    rumor.PubKey,
		Recipient: recipient,
		Content:   rumor.Content,
		At:        at,
	}, nil
}

// Relays parses a kind-10050 DM relay list event, returning its relay tags in
// order and capped at maxDMRelays. It does not verify the event: the caller is
// responsible for checking the author and signature.
func Relays(evt nostr.Event) []string {
	if evt.Kind != KindDMRelayList {
		return nil
	}
	out := make([]string, 0, maxDMRelays)
	seen := map[string]bool{}
	for _, tag := range evt.Tags {
		if len(tag) < 2 || tag[0] != "relay" {
			continue
		}
		url := tag[1]
		if url == "" || seen[url] {
			continue
		}
		seen[url] = true
		out = append(out, url)
		if len(out) >= maxDMRelays {
			break
		}
	}
	return out
}

// addressedTo reports whether the gift wrap carries a p tag for account.
func addressedTo(wrap nostr.Event, account nostr.PubKey) bool {
	for _, tag := range wrap.Tags {
		if len(tag) >= 2 && tag[0] == "p" && tag[1] == account.Hex() {
			return true
		}
	}
	return false
}

// recipientOf returns the first valid p tag of a rumor.
func recipientOf(rumor nostr.Event) (nostr.PubKey, error) {
	for _, tag := range rumor.Tags {
		if len(tag) < 2 || tag[0] != "p" {
			continue
		}
		pk, err := nostr.PubKeyFromHex(tag[1])
		if err != nil || pk == nostr.ZeroPK {
			continue
		}
		return pk, nil
	}
	return nostr.ZeroPK, ErrNoRecipient
}
