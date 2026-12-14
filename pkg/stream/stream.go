// Package stream implements CORD-01 Private Streams: subscribing by the
// stream pubkey, opening wraps, publishing rumors, and deleting.
package stream

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nosuta/concord-go/pkg/giftwrap"
	"github.com/nosuta/nostr"
)

// Pool is the subset of nostr.Pool the engine uses. Injected as an
// interface so tests can stand in a fake relay set.
type Pool interface {
	SubscribeMany(ctx context.Context, urls []string, filter nostr.Filter, opts nostr.SubscriptionOptions) chan nostr.RelayEvent
	PublishMany(ctx context.Context, urls []string, evt nostr.Event) chan nostr.PublishResult
}

// RelayStore lets callers keep a local copy of stream events (pluggable).
type RelayStore = nostr.Relay

// KeySet holds the material for one stream: the group keypair (address +
// wrap signer) and the conversation key that encrypts the wraps. For an
// ordinary stream both derive from the one shared key; a Write-Restricted
// stream derives them from the writer key and read key respectively.
type KeySet struct {
	PublicKey nostr.PubKey
	SecretKey nostr.SecretKey // zero for read-only views
	ConvKey   [32]byte
}

// ReadView returns the read-only view of this stream.
func (k KeySet) ReadView() giftwrap.ReadView {
	return giftwrap.ReadView{Address: k.PublicKey, ConvKey: k.ConvKey}
}

// CanWrite reports whether the write (wrap-signing) secret is held.
func (k KeySet) CanWrite() bool { return k.SecretKey != (nostr.SecretKey{}) }

// Stream is one private stream bound to relays through a Pool.
type Stream struct {
	Key    KeySet
	Pool   Pool
	Relays []string
	// Since, when non-zero, bounds a subscription to wraps at or after this
	// timestamp. Only the Chat plane sets it (its history is read from the
	// store via History, so re-downloading and re-decrypting it is pure waste
	// on the single Web worker, GUI-27). Control/Guestbook must NOT set it:
	// they carry state whose defining editions can be older than the newest
	// stored wrap, and a too-high Since silently drops them.
	Since nostr.Timestamp
}

// New creates a stream view over an existing keyset. It copies relays because
// the pool normalizes the slice in place on subscribe, and callers routinely
// share one relay slice across concurrent streams.
func New(p Pool, relays []string, key KeySet) *Stream {
	return &Stream{Key: key, Pool: p, Relays: append([]string(nil), relays...)}
}

// Subscribe opens the fixed-address subscription filter
// {"kinds":[1059],"authors":[<stream pubkey>]} and streams opened rumors.
// Rumors whose wrap fails verification or decryption are silently skipped
// (they are invisible to non-members by design).
func (s *Stream) Subscribe(ctx context.Context, out chan<- Opened) error {
	return s.SubscribeKinds(ctx, []nostr.Kind{nostr.KindGiftWrap}, out)
}

// SubscribeKinds is Subscribe with an explicit wrap-kind set, so a caller can
// also receive ephemeral wraps (kind 21059, CORD-08).
func (s *Stream) SubscribeKinds(ctx context.Context, kinds []nostr.Kind, out chan<- Opened) error {
	filter := nostr.Filter{
		Kinds:   kinds,
		Authors: []nostr.PubKey{s.Key.PublicKey},
		Since:   s.Since,
	}
	events := s.Pool.SubscribeMany(ctx, s.Relays, filter, nostr.SubscriptionOptions{})
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case evt, ok := <-events:
			if !ok {
				return nil
			}
			if opened, err := OpenEvent(evt.Event, s.Key); err == nil {
				select {
				case out <- opened:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		}
	}
}

// SubscribeRawKinds is SubscribeKinds without the open step: it yields the raw
// wraps so a caller can drop the ones it has already folded before paying for
// the NIP-44 open (and Schnorr seal verify). For a NIP-07 external signer those
// are round-trips to the browser extension, and a relay backfill redelivers
// wraps a previous session already folded.
func (s *Stream) SubscribeRawKinds(ctx context.Context, kinds []nostr.Kind, out chan<- nostr.Event) error {
	return SubscribeAddressesRawKinds(ctx, s.Pool, s.Relays, kinds,
		[]nostr.PubKey{s.Key.PublicKey}, s.Since, out)
}

// SubscribeAddressesRawKinds opens one subscription covering several stream
// addresses and yields the raw wraps. A wrap can only be opened with the
// keyset of the address it was wrapped at (giftwrap.OpenWrap checks
// wrap.PubKey), so the caller demuxes on wrap.PubKey to pick the keyset.
//
// One REQ per group is what keeps a session's live subscription count low:
// Concord derives a stream per plane, per channel, per restricted-channel
// writer and per watched rotation, and one REQ each fans a single community out
// to dozens of subscriptions on every relay.
func SubscribeAddressesRawKinds(
	ctx context.Context,
	pool Pool,
	relays []string,
	kinds []nostr.Kind,
	authors []nostr.PubKey,
	since nostr.Timestamp,
	out chan<- nostr.Event,
) error {
	filter := nostr.Filter{Kinds: kinds, Authors: authors, Since: since}
	events := pool.SubscribeMany(ctx, relays, filter, nostr.SubscriptionOptions{})
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case evt, ok := <-events:
			if !ok {
				return nil
			}
			select {
			case out <- evt.Event:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}

// Opened is a fully verified stream message: the wrap, the seal, and the
// inner rumor with its real author.
type Opened struct {
	Wrap  nostr.Event
	Seal  nostr.Event
	Rumor nostr.Event
}

// OpenEvent opens a single wrap against a keyset, verifying the wrap and its
// seal.
func OpenEvent(wrap nostr.Event, key KeySet) (Opened, error) {
	return measuredOpen(wrap, key, false)
}

// OpenStoredEvent is OpenEvent for a wrap read back from the local store, which
// was verified when it was written. It skips the Schnorr checks (the NIP-44
// decryption stays) so folding a large community does not re-verify its whole
// history on every start.
func OpenStoredEvent(wrap nostr.Event, key KeySet) (Opened, error) {
	return measuredOpen(wrap, key, true)
}

// measuredOpen wraps openEvent in the census instrumentation, so the measured
// path stays a single pair of atomic adds regardless of how the open ends.
func measuredOpen(wrap nostr.Event, key KeySet, stored bool) (Opened, error) {
	start := time.Now()
	opened, err := openEvent(wrap, key, stored)
	openEventCount.Add(1)
	openEventNanos.Add(int64(time.Since(start)))
	return opened, err
}

// openEvent decrypts a wrap once and returns both the seal and its rumor.
// Opening the seal twice (OpenWrap then OpenRumor) doubled the decrypt and
// parse cost of every wrap in the allocation profile.
func openEvent(wrap nostr.Event, key KeySet, stored bool) (Opened, error) {
	var (
		seal  nostr.Event
		rumor nostr.Event
		err   error
	)
	if stored {
		seal, rumor, err = giftwrap.OpenStoredWrap(wrap, key.ReadView())
	} else {
		seal, rumor, err = giftwrap.OpenWrapAndRumor(wrap, key.ReadView())
	}
	if err != nil {
		return Opened{}, err
	}
	return Opened{Wrap: wrap, Seal: seal, Rumor: rumor}, nil
}

var ErrReadOnly = errors.New("stream: no signing key held (read-only view)")

// Publish seals a rumor (encrypted or plaintext per sealKind) and wraps it
// at the stream address. The seal is signed by the author's real key; the
// wrap by the stream group key.
func (s *Stream) Publish(sealKind nostr.Kind, rumor nostr.Event, authorKey nostr.SecretKey, extraTags nostr.Tags) (nostr.Event, error) {
	if !s.Key.CanWrite() {
		return nostr.Event{}, ErrReadOnly
	}
	seal, err := giftwrap.BuildSeal(sealKind, rumor, authorKey, s.Key.ConvKey)
	if err != nil {
		return nostr.Event{}, err
	}
	return s.wrapSeal(seal, extraTags)
}

// PublishSigner is Publish for a caller that holds no raw secret key (for
// example a NIP-07 browser extension): the seal is signed through signer.
func (s *Stream) PublishSigner(ctx context.Context, sealKind nostr.Kind, rumor nostr.Event, signer nostr.Signer, extraTags nostr.Tags) (nostr.Event, error) {
	if !s.Key.CanWrite() {
		return nostr.Event{}, ErrReadOnly
	}
	seal, err := giftwrap.BuildSealSigner(ctx, sealKind, rumor, signer, s.Key.ConvKey)
	if err != nil {
		return nostr.Event{}, err
	}
	return s.wrapSeal(seal, extraTags)
}

func (s *Stream) wrapSeal(seal nostr.Event, extraTags nostr.Tags) (nostr.Event, error) {
	group := giftwrap.GroupAdapter(s.Key.PublicKey, s.Key.SecretKey, s.Key.ConvKey)
	wrap, err := giftwrap.WrapSeal(seal, group, extraTags)
	if err != nil {
		return nostr.Event{}, err
	}
	return wrap, nil
}

// Send publishes a rumor to all relays, returning any per-relay errors.
func (s *Stream) Send(ctx context.Context, wrap nostr.Event) error {
	results := s.Pool.PublishMany(ctx, s.Relays, wrap)
	var errs []error
	for {
		select {
		case <-ctx.Done():
			return errors.Join(append(errs, ctx.Err())...)
		case result, ok := <-results:
			if !ok {
				return errors.Join(errs...)
			}
			if result.Error != nil {
				errs = append(errs, fmt.Errorf("stream: publish to %s: %w", result.RelayURL, result.Error))
			}
		}
	}
}

// SendBestEffort publishes a wrap and succeeds as soon as one relay accepts it,
// so a single failing relay — for example one demanding a NIP-42 auth this
// account cannot satisfy — cannot block the send. It returns the joined
// per-relay errors only when no relay accepted before the context expired.
func (s *Stream) SendBestEffort(ctx context.Context, wrap nostr.Event) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := s.Pool.PublishMany(ctx, s.Relays, wrap)
	var errs []error
	for {
		select {
		case <-ctx.Done():
			return errors.Join(append(errs, ctx.Err())...)
		case result, ok := <-results:
			if !ok {
				if len(errs) == 0 {
					return nil
				}
				return errors.Join(errs...)
			}
			if result.Error == nil {
				return nil
			}
			errs = append(errs, fmt.Errorf("stream: publish to %s: %w", result.RelayURL, result.Error))
		}
	}
}
