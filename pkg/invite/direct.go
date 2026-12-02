package invite

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip44"
	"github.com/nosuta/nostr/nip59"
)

// DirectInvite hands a bundle straight to a known npub as a standard NIP-59
// giftwrap whose rumor is kind 3313; the outer wrap carries the indexed k
// tag so the recipient can query exactly their invites (CORD-05 §6).
func DirectInvite(b Bundle, inviter nostr.SecretKey, recipient nostr.PubKey) (nostr.Event, error) {
	if err := b.Validate(); err != nil {
		return nostr.Event{}, err
	}
	if _, err := nostr.PubKeyFromHex(recipient.Hex()); err != nil {
		return nostr.Event{}, fmt.Errorf("%w: recipient", ErrDirectInvite)
	}
	plain, err := json.Marshal(b)
	if err != nil {
		return nostr.Event{}, err
	}
	rumor := nostr.Event{
		Kind:      KindDirectInvite,
		PubKey:    inviter.Public(),
		CreatedAt: nostr.Now(),
		Content:   string(plain),
		Tags:      nostr.Tags{},
	}
	senderConv, err := nip44.GenerateConversationKey(recipient, inviter)
	if err != nil {
		return nostr.Event{}, err
	}
	return nip59.GiftWrap(rumor, recipient,
		func(plaintext string) (string, error) { return nip44.Encrypt(plaintext, senderConv) },
		func(seal *nostr.Event) error { return seal.Sign(inviter) },
		func(wrap *nostr.Event) {
			wrap.Tags = append(wrap.Tags, nostr.Tag{"k", fmt.Sprint(int(KindDirectInvite))})
		},
	)
}

// DirectInviteKeyer is DirectInvite for a caller that holds no raw secret
// (NIP-07/NIP-46): the rumor and seal are signed through signer. createdAt is
// the rumor's declared time (unix seconds); zero uses the wall clock.
func DirectInviteKeyer(ctx context.Context, b Bundle, signer nostr.Keyer, recipient nostr.PubKey, createdAt nostr.Timestamp) (nostr.Event, error) {
	if err := b.Validate(); err != nil {
		return nostr.Event{}, err
	}
	if signer == nil || recipient == nostr.ZeroPK {
		return nostr.Event{}, fmt.Errorf("%w: recipient", ErrDirectInvite)
	}
	inviter, err := signer.GetPublicKey(ctx)
	if err != nil {
		return nostr.Event{}, err
	}
	if createdAt == 0 {
		createdAt = nostr.Now()
	}
	plain, err := json.Marshal(b)
	if err != nil {
		return nostr.Event{}, err
	}
	rumor := nostr.Event{
		Kind:      KindDirectInvite,
		PubKey:    inviter,
		CreatedAt: createdAt,
		Content:   string(plain),
		Tags:      nostr.Tags{},
	}
	rumor.ID = rumor.GetID()
	encrypt := func(plaintext string) (string, error) {
		return signer.Encrypt(ctx, plaintext, recipient)
	}
	sign := func(seal *nostr.Event) error { return signer.SignEvent(ctx, seal) }
	return nip59.GiftWrap(rumor, recipient, encrypt, sign, func(wrap *nostr.Event) {
		wrap.Tags = append(wrap.Tags, nostr.Tag{"k", fmt.Sprint(int(KindDirectInvite))})
	})
}

// OpenDirectInvite verifies and opens a Direct Invite addressed to the
// holder, returning the bundle and the inviter's seal-verified npub.
func OpenDirectInvite(wrap nostr.Event, recipient nostr.SecretKey) (Bundle, nostr.PubKey, error) {
	decrypt := func(other nostr.PubKey, ciphertext string) (string, error) {
		conv, err := nip44.GenerateConversationKey(other, recipient)
		if err != nil {
			return "", err
		}
		return nip44.Decrypt(ciphertext, conv)
	}
	rumor, err := nip59.GiftUnwrap(wrap, decrypt)
	if err != nil {
		return Bundle{}, nostr.PubKey{}, fmt.Errorf("%w: %v", ErrDirectInvite, err)
	}
	if rumor.Kind != KindDirectInvite {
		return Bundle{}, nostr.PubKey{}, ErrNotInviteWrap
	}
	var b Bundle
	if err := json.Unmarshal([]byte(rumor.Content), &b); err != nil {
		return Bundle{}, nostr.PubKey{}, err
	}
	b.Sanitize()
	if err := b.Validate(); err != nil {
		return Bundle{}, nostr.PubKey{}, err
	}
	return b, rumor.PubKey, nil
}

// OpenDirectInviteKeyer is OpenDirectInvite for a caller that holds no raw
// secret (NIP-07/NIP-46), and it additionally verifies the outer wrap: kind
// 1059, a valid signature, and a p tag for the recipient. It returns the
// inviter and the rumor's declared time in unix milliseconds (NIP-59 tweaks the
// wrap timestamp, so the rumor is authoritative for when it was sent).
func OpenDirectInviteKeyer(ctx context.Context, wrap nostr.Event, recipient nostr.PubKey, signer nostr.Keyer) (Bundle, nostr.PubKey, wire.Millis, error) {
	if wrap.Kind != nostr.KindGiftWrap {
		return Bundle{}, nostr.PubKey{}, 0, ErrNotInviteWrap
	}
	if !wrap.CheckID() || !wrap.VerifySignature() {
		return Bundle{}, nostr.PubKey{}, 0, fmt.Errorf("%w: bad wrap signature", ErrDirectInvite)
	}
	if !addressedTo(wrap, recipient) {
		return Bundle{}, nostr.PubKey{}, 0, ErrNotInviteWrap
	}
	if signer == nil {
		return Bundle{}, nostr.PubKey{}, 0, fmt.Errorf("%w: no signer", ErrDirectInvite)
	}
	decrypt := func(other nostr.PubKey, ciphertext string) (string, error) {
		return signer.Decrypt(ctx, ciphertext, other)
	}
	rumor, err := nip59.GiftUnwrap(wrap, decrypt)
	if err != nil {
		return Bundle{}, nostr.PubKey{}, 0, fmt.Errorf("%w: %v", ErrDirectInvite, err)
	}
	if rumor.Kind != KindDirectInvite {
		return Bundle{}, nostr.PubKey{}, 0, ErrNotInviteWrap
	}
	if rumor.ID != rumor.GetID() {
		return Bundle{}, nostr.PubKey{}, 0, fmt.Errorf("%w: rumor id", ErrDirectInvite)
	}
	var b Bundle
	if err := json.Unmarshal([]byte(rumor.Content), &b); err != nil {
		return Bundle{}, nostr.PubKey{}, 0, err
	}
	b.Sanitize()
	if err := b.Validate(); err != nil {
		return Bundle{}, nostr.PubKey{}, 0, err
	}
	return b, rumor.PubKey, wire.Millis(int64(rumor.CreatedAt) * 1000), nil
}

// addressedTo reports whether the wrap carries a p tag for account.
func addressedTo(wrap nostr.Event, account nostr.PubKey) bool {
	hex := account.Hex()
	for _, tag := range wrap.Tags {
		if len(tag) >= 2 && tag[0] == "p" && tag[1] == hex {
			return true
		}
	}
	return false
}
