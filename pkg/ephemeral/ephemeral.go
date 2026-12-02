// Package ephemeral implements the NIP-40 expiration machinery behind
// CORD-08. Disappearing messages are Community state: a single staff-set
// timer (message_expiration) makes every durable Chat rumor — and its outer
// wrap — carry ["expiration", created_at + timer], so receivers refuse
// expired rumors and relays purge the ciphertext.
//
// The package also classifies ephemeral wraps (kind 21059), used for
// realtime-only chat signals such as typing and voice presence, which no
// layer of asks to be stored.
//
// It stays wire-level and I/O-free: it computes and parses expirations and
// classifies wraps, leaving sending and folding to callers.
package ephemeral

import (
	"errors"
	"math"
	"time"

	"github.com/nosuta/concord-go/pkg/giftwrap"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// TagExpiration is the NIP-40 expiration tag name.
const TagExpiration = "expiration"

var (
	// ErrExpiration reports a malformed or duplicated expiration tag.
	ErrExpiration = errors.New("ephemeral: malformed expiration tag")
	// ErrTTL reports a non-positive time-to-live.
	ErrTTL = errors.New("ephemeral: ttl must be positive")
)

// Expiry derives the NIP-40 unix-seconds deadline for a message created at
// createdAt and living for ttl. A sub-second ttl still yields one second so
// the deadline is strictly in the future.
func Expiry(createdAt nostr.Timestamp, ttl time.Duration) (nostr.Timestamp, error) {
	if ttl <= 0 {
		return 0, ErrTTL
	}
	seconds := int64(ttl / time.Second)
	if seconds < 1 {
		seconds = 1
	}
	return createdAt + nostr.Timestamp(seconds), nil
}

// Tag renders the NIP-40 expiration tag for a deadline.
func Tag(expiresAt nostr.Timestamp) nostr.Tag {
	return nostr.Tag{TagExpiration, wire.TagNumber(uint64(expiresAt))}
}

// Expiration reads a wrap's expiration tag. ok is false when none is present.
func Expiration(evt nostr.Event) (expiresAt nostr.Timestamp, ok bool, err error) {
	for _, tag := range evt.Tags {
		if len(tag) < 2 || tag[0] != TagExpiration {
			continue
		}
		if ok {
			return 0, false, ErrExpiration
		}
		n, err := wire.ParseTagNumber(tag[1])
		if err != nil || n > math.MaxInt64 {
			return 0, false, ErrExpiration
		}
		expiresAt, ok = nostr.Timestamp(n), true
	}
	return expiresAt, ok, nil
}

// Expired reports whether evt carries a deadline at or before now. An event
// without an expiration never expires.
func Expired(evt nostr.Event, now time.Time) bool {
	expiresAt, ok, err := Expiration(evt)
	if err != nil || !ok {
		return false
	}
	return int64(expiresAt) <= now.Unix()
}

// IsEphemeralWrap reports whether evt is an ephemeral stream wrap (21059).
func IsEphemeralWrap(evt nostr.Event) bool {
	return evt.Kind == giftwrap.KindEphemeralWrap
}
