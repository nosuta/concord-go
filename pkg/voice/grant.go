package voice

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nosuta/nostr"
)

// KindGrant is the NIP-98-style authorization event kind the broker verifies
// (CORD-07 §2).
const KindGrant nostr.Kind = 27235

// GrantFreshness is the ±60s window a grant's created_at must fall in.
const GrantFreshness = 60 * time.Second

var (
	// ErrGrant reports a malformed or invalid token grant.
	ErrGrant = errors.New("voice: invalid token grant")
	// ErrGrantStale reports a created_at outside the freshness window.
	ErrGrantStale = errors.New("voice: token grant is stale")
)

// GrantEvent builds and signs the NIP-98-style grant a client sends in the
// Authorization header (CORD-07 §2). The signing key is voice_key.sk, so the
// resulting pubkey equals the room name the broker checks.
func GrantEvent(secretKey nostr.SecretKey, requestURL, method string, at nostr.Timestamp) (nostr.Event, error) {
	if requestURL == "" || method == "" {
		return nostr.Event{}, ErrGrant
	}
	ev := nostr.Event{
		Kind:      KindGrant,
		PubKey:    secretKey.Public(),
		CreatedAt: at,
		Content:   "",
		Tags: nostr.Tags{
			{"u", requestURL},
			{"method", method},
		},
	}
	if err := ev.Sign(secretKey); err != nil {
		return nostr.Event{}, err
	}
	return ev, nil
}

// AuthHeader renders the Authorization header value: "Concord <base64(event)>".
func AuthHeader(ev nostr.Event) string {
	return "Concord " + base64.StdEncoding.EncodeToString([]byte(ev.String()))
}

// ParseAuthHeader parses an Authorization header value back into the grant
// event. The scheme is case-insensitive per RFC 7235.
func ParseAuthHeader(header string) (nostr.Event, error) {
	var ev nostr.Event
	scheme, payload, ok := strings.Cut(strings.TrimSpace(header), " ")
	if !ok || !strings.EqualFold(scheme, "Concord") {
		return ev, ErrGrant
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(payload))
	if err != nil {
		return ev, ErrGrant
	}
	if err := json.Unmarshal(raw, &ev); err != nil {
		return ev, ErrGrant
	}
	return ev, nil
}

// VerifyGrant checks a grant event against the room, request, and clock
// (CORD-07 §2). Replay protection is the caller's: verify only proves the
// signature, binding, and freshness.
func VerifyGrant(ev nostr.Event, room, requestURL, method string, now nostr.Timestamp) error {
	if ev.Kind != KindGrant {
		return ErrGrant
	}
	if !ev.CheckID() || !ev.VerifySignature() {
		return ErrGrant
	}
	if ev.PubKey.Hex() != strings.ToLower(room) {
		return ErrGrant
	}
	window := nostr.Timestamp(GrantFreshness / time.Second)
	if ev.CreatedAt < 0 || ev.CreatedAt < now-window || ev.CreatedAt > now+window {
		return ErrGrantStale
	}
	seenU, seenMethod := false, false
	for _, tag := range ev.Tags {
		if len(tag) < 2 {
			return ErrGrant
		}
		switch tag[0] {
		case "u":
			if seenU || tag[1] != requestURL {
				return ErrGrant
			}
			seenU = true
		case "method":
			if seenMethod || tag[1] != method {
				return ErrGrant
			}
			seenMethod = true
		default:
			return ErrGrant
		}
	}
	if !seenU || !seenMethod {
		return fmt.Errorf("%w: missing u/method tag", ErrGrant)
	}
	return nil
}
