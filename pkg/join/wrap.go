package join

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip44"
	"github.com/nosuta/nostr/nip59"
)

// MaxFutureSkew is the Guestbook future-date allowance (CORD-02 §5): a rumor
// dated more than one hour ahead of the reader's clock is ignored.
const MaxFutureSkew wire.Millis = 60 * 60 * 1000

// MaxRequestLifetime is the 30-day ceiling for a request's expires_at and a
// Decision's request_expires_at relative to its rumor time (CORD-09 §3, §5).
const MaxRequestLifetime wire.Millis = 30 * 24 * 60 * 60 * 1000

// RecommendedRequestLifetime is the 7-day expiry clients SHOULD choose.
const RecommendedRequestLifetime wire.Millis = 7 * 24 * 60 * 60 * 1000

// wrapRumor builds a NIP-59 gift wrap for a CORD-09 rumor addressed to the
// Join Inbox, with the outer k tag and an optional NIP-40 expiration tag.
func wrapRumor(
	ctx context.Context,
	rumor nostr.Event,
	signer nostr.Keyer,
	inbox nostr.PubKey,
	kind nostr.Kind,
	expiration nostr.Timestamp,
) (nostr.Event, error) {
	if signer == nil {
		return nostr.Event{}, fmt.Errorf("%w: no signer", ErrWrap)
	}
	if inbox == nostr.ZeroPK {
		return nostr.Event{}, fmt.Errorf("%w: missing inbox", ErrWrap)
	}
	if expiration < 0 {
		return nostr.Event{}, fmt.Errorf("%w: negative expiration", ErrWrap)
	}
	pub, err := signer.GetPublicKey(ctx)
	if err != nil {
		return nostr.Event{}, err
	}
	if rumor.PubKey != pub {
		return nostr.Event{}, fmt.Errorf("%w: rumor author does not match signer", ErrWrap)
	}
	rumor.Sig = [64]byte{}
	rumor.ID = rumor.GetID()
	encrypt := func(plaintext string) (string, error) {
		return signer.Encrypt(ctx, plaintext, inbox)
	}
	sign := func(seal *nostr.Event) error { return signer.SignEvent(ctx, seal) }
	wrap, err := nip59.GiftWrap(rumor, inbox, encrypt, sign, func(wrap *nostr.Event) {
		wrap.Tags = append(wrap.Tags, nostr.Tag{"k", strconv.FormatUint(uint64(kind), 10)})
		if expiration > 0 {
			wrap.Tags = append(wrap.Tags, nostr.Tag{"expiration", wire.TagNumber(uint64(expiration))})
		}
	})
	if err != nil {
		return nostr.Event{}, err
	}
	if err := wire.CheckEventSize([]byte(wrap.String())); err != nil {
		return nostr.Event{}, fmt.Errorf("%w: %v", ErrWrap, err)
	}
	return wrap, nil
}

// openJoinWrap verifies a kind-1059 gift wrap addressed to inbox for the
// expected inner rumor kind, decrypts its seal and rumor with inboxSecret, and
// returns the unsigned rumor with its computed id. It checks the outer wrap
// and seal signatures, the p/k tags, the seal kind (13), the optional NIP-40
// expiration, and the future-date bound.
func openJoinWrap(
	wrap nostr.Event,
	inboxSecret nostr.SecretKey,
	expectedInbox nostr.PubKey,
	wantKind nostr.Kind,
	now wire.Millis,
) (nostr.Event, error) {
	if wrap.Kind != nostr.KindGiftWrap {
		return nostr.Event{}, fmt.Errorf("%w: not a gift wrap", ErrWrap)
	}
	if !wrap.VerifyIDAndSignature() {
		return nostr.Event{}, fmt.Errorf("%w: bad wrap signature", ErrWrap)
	}
	pCount, kCount, expCount := 0, 0, 0
	var expiration nostr.Timestamp
	for _, tag := range wrap.Tags {
		if len(tag) == 0 {
			return nostr.Event{}, ErrWrap
		}
		switch tag[0] {
		case "p":
			if len(tag) != 2 || tag[1] != expectedInbox.Hex() {
				return nostr.Event{}, fmt.Errorf("%w: wrap is not addressed to the join inbox", ErrWrap)
			}
			pCount++
		case "k":
			if len(tag) != 2 || tag[1] != strconv.FormatUint(uint64(wantKind), 10) {
				return nostr.Event{}, fmt.Errorf("%w: wrap k tag does not match rumor kind", ErrWrap)
			}
			kCount++
		case "expiration":
			if len(tag) != 2 {
				return nostr.Event{}, fmt.Errorf("%w: malformed expiration tag", ErrWrap)
			}
			n, err := wire.ParseTagNumber(tag[1])
			if err != nil || n == 0 || n > math.MaxInt64/1000 {
				return nostr.Event{}, fmt.Errorf("%w: malformed expiration tag", ErrWrap)
			}
			expiration = nostr.Timestamp(n)
			expCount++
		}
	}
	if pCount != 1 || kCount != 1 || expCount > 1 {
		return nostr.Event{}, fmt.Errorf("%w: missing or duplicate outer tags", ErrWrap)
	}
	if expiration > 0 && now >= wire.Millis(int64(expiration)*1000) {
		return nostr.Event{}, ErrExpiredWrap
	}
	if inboxSecret == (nostr.SecretKey{}) {
		return nostr.Event{}, fmt.Errorf("%w: missing inbox secret", ErrWrap)
	}
	outerConv, err := nip44.GenerateConversationKey(wrap.PubKey, inboxSecret)
	if err != nil {
		return nostr.Event{}, fmt.Errorf("%w: %v", ErrWrap, err)
	}
	sealPlain, err := nip44.Decrypt(wrap.Content, outerConv)
	if err != nil {
		return nostr.Event{}, fmt.Errorf("%w: cannot open wrap: %v", ErrWrap, err)
	}
	if err := wire.CheckPlaintext(len(sealPlain)); err != nil {
		return nostr.Event{}, fmt.Errorf("%w: %v", ErrWrap, err)
	}
	var seal nostr.Event
	if err := json.Unmarshal([]byte(sealPlain), &seal); err != nil {
		return nostr.Event{}, fmt.Errorf("%w: seal is invalid json", ErrWrap)
	}
	if seal.Kind != nostr.KindSeal || len(seal.Tags) != 0 || !seal.VerifyIDAndSignature() {
		return nostr.Event{}, fmt.Errorf("%w: invalid seal", ErrWrap)
	}
	sealConv, err := nip44.GenerateConversationKey(seal.PubKey, inboxSecret)
	if err != nil {
		return nostr.Event{}, fmt.Errorf("%w: %v", ErrWrap, err)
	}
	rumorPlain, err := nip44.Decrypt(seal.Content, sealConv)
	if err != nil {
		return nostr.Event{}, fmt.Errorf("%w: cannot open seal: %v", ErrWrap, err)
	}
	if err := wire.CheckPlaintext(len(rumorPlain)); err != nil {
		return nostr.Event{}, fmt.Errorf("%w: %v", ErrWrap, err)
	}
	var rumor nostr.Event
	if err := json.Unmarshal([]byte(rumorPlain), &rumor); err != nil {
		return nostr.Event{}, fmt.Errorf("%w: rumor is invalid json", ErrWrap)
	}
	if rumor.Kind != wantKind {
		return nostr.Event{}, fmt.Errorf("%w: rumor kind does not match k tag", ErrWrap)
	}
	if rumor.PubKey != seal.PubKey {
		return nostr.Event{}, fmt.Errorf("%w: rumor author does not match seal", ErrWrap)
	}
	if rumor.Sig != ([64]byte{}) {
		return nostr.Event{}, fmt.Errorf("%w: rumor must be unsigned", ErrWrap)
	}
	rumor.ID = rumor.GetID()
	at, err := wire.ParseMS(rumor)
	if err != nil {
		return nostr.Event{}, fmt.Errorf("%w: %v", ErrWrap, err)
	}
	if at > now+MaxFutureSkew {
		return nostr.Event{}, ErrFutureRumor
	}
	return rumor, nil
}

// rumorAt returns the millisecond timestamp of a rumor.
func rumorAt(rumor nostr.Event) (wire.Millis, error) {
	at, err := wire.ParseMS(rumor)
	if err != nil {
		return 0, err
	}
	if at > 0 && rumor.CreatedAt < 0 {
		return 0, wire.ErrInvalidTimestamp
	}
	return at, nil
}
