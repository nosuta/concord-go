// Package ordering defines the client-side convention for a shared display
// order without renumbering: a fractional index (the rocicorp algorithm,
// wire-compatible with its Dart/JS ports) stored under a client-specific
// custom key. No CORD defines ordering yet, so the key carries a client
// prefix; an item that lacks the key falls back to Armada's integer position
// and, failing that, a stable id.
//
// The package is wire-level and I/O-free: it reads and writes the custom map
// an edition already carries and leaves publishing to callers.
package ordering

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"roci.dev/fracdex"
)

// Key is the custom field holding a fractional index. It is client-specific
// (CORD-02 §6 permits prefixed keys) until a CORD standardizes ordering.
const Key = "nosuta/order"

// AtKey is a companion to Key: the millisecond timestamp at which the order
// key was chosen, so two devices can resolve which edit is newer (last writer
// wins). It is client-specific like Key and is ignored by readers that only
// want the order.
const AtKey = "nosuta/order_at"

// LegacyKey is Armada's integer channel-order field, read only for migration.
// This client never writes it.
const LegacyKey = "armada.order"

// MaxKeyLen bounds a peer-supplied key so a hostile value cannot bloat an
// edition; fracdex keys grow slowly, so this is generous.
const MaxKeyLen = 256

// ErrInvalidKey reports a key that is not a plausible fractional index.
var ErrInvalidKey = errors.New("ordering: invalid order key")

const base62 = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// Valid reports whether key is bounded and plausibly well-formed. It is a
// light check: it bounds length and charset and requires a letter head, which
// is enough to reject hostile input without duplicating the library's full
// integer-part validation.
func Valid(key string) bool {
	if key == "" || len(key) > MaxKeyLen {
		return false
	}
	c := key[0]
	if !(c >= 'A' && c <= 'Z') && !(c >= 'a' && c <= 'z') {
		return false
	}
	for i := 0; i < len(key); i++ {
		if strings.IndexByte(base62, key[i]) < 0 {
			return false
		}
	}
	return true
}

// Between returns a key that sorts lexicographically between a and b. Either
// endpoint may be empty to indicate the smallest or largest position.
func Between(a, b string) (string, error) {
	if (a != "" && !Valid(a)) || (b != "" && !Valid(b)) {
		return "", ErrInvalidKey
	}
	key, err := fracdex.KeyBetween(a, b)
	if err != nil {
		return "", fmt.Errorf("ordering: %w", err)
	}
	return key, nil
}

// BetweenN returns n keys that sort lexicographically between a and b and
// among themselves. It spaces them evenly, so later insertions stay short.
func BetweenN(a, b string, n int) ([]string, error) {
	if (a != "" && !Valid(a)) || (b != "" && !Valid(b)) {
		return nil, ErrInvalidKey
	}
	if n < 0 {
		return nil, ErrInvalidKey
	}
	keys, err := fracdex.NKeysBetween(a, b, uint(n))
	if err != nil {
		return nil, fmt.Errorf("ordering: %w", err)
	}
	return keys, nil
}

// Get returns the fractional index stored in a custom map, if present and
// valid.
func Get(custom map[string]json.RawMessage) (string, bool) {
	raw, ok := custom[Key]
	if !ok {
		return "", false
	}
	var key string
	if err := json.Unmarshal(raw, &key); err != nil || !Valid(key) {
		return "", false
	}
	return key, true
}

// Set stores a fractional index in a custom map, allocating the map when
// needed. A nil input map yields a new one; the returned map is authoritative.
func Set(custom map[string]json.RawMessage, key string) (map[string]json.RawMessage, error) {
	if !Valid(key) {
		return custom, ErrInvalidKey
	}
	if custom == nil {
		custom = map[string]json.RawMessage{}
	}
	custom[Key] = json.RawMessage(strconvQuote(key))
	return custom, nil
}

// GetAt returns the millisecond timestamp stored alongside an order key, if
// present. A missing or malformed timestamp reports 0, false; callers treat 0
// as "unknown age" and fall back to a deterministic tiebreak.
func GetAt(custom map[string]json.RawMessage) (int64, bool) {
	raw, ok := custom[AtKey]
	if !ok {
		return 0, false
	}
	var at int64
	if err := json.Unmarshal(raw, &at); err != nil {
		return 0, false
	}
	return at, true
}

// SetAt stores the millisecond timestamp of an order edit, allocating the map
// when needed.
func SetAt(custom map[string]json.RawMessage, at int64) map[string]json.RawMessage {
	if custom == nil {
		custom = map[string]json.RawMessage{}
	}
	custom[AtKey] = json.RawMessage(strconvInt(at))
	return custom
}

// Newer reports whether a remote order edit (timestamp remoteAt) should
// replace the local one (localAt; hasLocal false when the local has no order).
// Only a strictly higher timestamp wins: an equal or unknown timestamp never
// replaces a local order, so a background sync cannot revert a local reorder.
func Newer(remoteAt, localAt int64, hasLocal bool) bool {
	if !hasLocal {
		return true
	}
	return remoteAt > localAt
}

// LegacyPosition reads Armada's integer position from a custom map.
func LegacyPosition(custom map[string]json.RawMessage) (int64, bool) {
	raw, ok := custom[LegacyKey]
	if !ok {
		return 0, false
	}
	var obj struct {
		Position *int64 `json:"position"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil || obj.Position == nil {
		return 0, false
	}
	return *obj.Position, true
}

// Item is one element to order: its fractional key (if any), Armada's legacy
// integer position (if any), and a stable unique id used as the final tiebreak.
type Item struct {
	Key    string
	HasKey bool
	Pos    int64
	HasPos bool
	// Name is the CORD-03 §2 final tiebreak before id (UTF-8 byte order).
	Name string
	ID   string
}

// Less orders items by the shared convention: items carrying a fractional key
// sort before key-less ones (which await a backfill), keyed items compare by
// key, key-less items by legacy position, and any remaining tie by id.
func Less(a, b Item) bool {
	switch {
	case a.HasKey && b.HasKey:
		if a.Key != b.Key {
			return a.Key < b.Key
		}
	case a.HasKey != b.HasKey:
		return a.HasKey
	default:
		if a.HasPos != b.HasPos {
			return a.HasPos
		}
		if a.HasPos && a.Pos != b.Pos {
			return a.Pos < b.Pos
		}
	}
	if a.Name != b.Name {
		return a.Name < b.Name
	}
	return a.ID < b.ID
}

func strconvQuote(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		return `""`
	}
	return string(b)
}

func strconvInt(v int64) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "0"
	}
	return string(b)
}
