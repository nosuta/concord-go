// Package wire encodes the byte-level conventions Concord shares with other
// implementations: the canonical decimal and hex forms, the `ms` tag that
// carries sub-second precision, and the size caps an event and a NIP-44
// plaintext may not exceed. Interoperability depends on these exact forms, so
// treat changes here as protocol changes.
//
// It is a public package so frontend modules (the GUI, bots) can build and
// compare the values the engine API exchanges without duplicating the rules or
// importing an internal package.
package wire

import (
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/nosuta/nostr"
)

// MaxPlaintextSize is the NIP-44 plaintext cap: a longer message cannot be
// sealed into one event.
const MaxPlaintextSize = 65535

// MaxEventSize is the largest encoded event a relay accepts (NIP-01's 64 KiB
// event cap).
const MaxEventSize = 65536

// Wire-format violations. Callers compare them with errors.Is; the text names
// the package so a wrapped error says which layer rejected the value.
var (
	ErrPlaintextTooLarge = errors.New("wire: plaintext exceeds nip44 cap of 65535 bytes")
	ErrEventTooLarge     = errors.New("wire: encoded event exceeds 65536 bytes")
	ErrInvalidMsTag      = errors.New("wire: malformed ms tag")
	ErrInvalidTimestamp  = errors.New("wire: timestamp is negative or overflows milliseconds")
)

// CheckPlaintext reports whether n plaintext bytes fit one NIP-44 payload.
func CheckPlaintext(n int) error {
	if n > MaxPlaintextSize {
		return ErrPlaintextTooLarge
	}
	return nil
}

// CheckEventSize reports whether an encoded event is within the relay cap.
func CheckEventSize(b []byte) error {
	if len(b) > MaxEventSize {
		return ErrEventTooLarge
	}
	return nil
}

// TagNumber renders a tag value in the canonical decimal form the protocol
// requires: no sign, no leading zeros, no padding.
func TagNumber(n uint64) string {
	return strconv.FormatUint(n, 10)
}

// ParseTagNumber parses a tag value that TagNumber produced. A value with a
// sign, a leading zero or a non-digit byte is rejected rather than normalized,
// so two encodings of the same number cannot both be valid.
func ParseTagNumber(s string) (uint64, error) {
	if len(s) == 0 || (len(s) > 1 && s[0] == '0') {
		return 0, fmt.Errorf("wire: %q is not a canonical decimal", s)
	}
	for i := range s {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("wire: %q is not a canonical decimal", s)
		}
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("wire: %q is not a decimal number: %w", s, err)
	}
	return n, nil
}

// MS returns the `ms` tag that carries the sub-second part of t, which Nostr's
// second-resolution created_at cannot express (CORD-02 §5).
func MS(t Millis) nostr.Tag {
	return nostr.Tag{"ms", strconv.FormatUint(uint64(t%1000), 10)}
}

// Millis is a unix-millisecond instant. The engine API uses it for every
// timestamp it accepts or returns.
type Millis int64

// ParseMS reconstructs the millisecond instant of evt from its `ms` tag and
// created_at. A missing tag yields whole seconds; a duplicate or malformed tag,
// or a created_at that would overflow, is an error.
func ParseMS(evt nostr.Event) (Millis, error) {
	var ms int64
	seen := false
	for _, tag := range evt.Tags {
		if len(tag) == 0 || tag[0] != "ms" {
			continue
		}
		if seen || len(tag) < 2 {
			return 0, ErrInvalidMsTag
		}
		seen = true
		v, err := ParseTagNumber(tag[1])
		if err != nil || v > 999 {
			return 0, ErrInvalidMsTag
		}
		ms = int64(v)
	}
	seconds := int64(evt.CreatedAt)
	if seconds < 0 || seconds > (math.MaxInt64-ms)/1000 {
		return 0, ErrInvalidTimestamp
	}
	return Millis(seconds*1000 + ms), nil
}

// NormalizeHex validates a 64-character hex id (a pubkey, event id or key) and
// returns it lowercased, the form the protocol compares.
func NormalizeHex(s string) (string, error) {
	if len(s) != 64 {
		return "", fmt.Errorf("wire: expected 64 hex chars, got %d", len(s))
	}
	if _, err := hex.DecodeString(s); err != nil {
		return "", fmt.Errorf("wire: invalid hex: %w", err)
	}
	return strings.ToLower(s), nil
}
