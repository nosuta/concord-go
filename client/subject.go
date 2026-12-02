package client

import (
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/nosuta/nostr"
)

// MaxSubjectBytes is CORD-03 §3's cap on a titled post's subject, counted in
// UTF-8 bytes.
const MaxSubjectBytes = 256

// ErrSubject reports a titled post whose subject exceeds MaxSubjectBytes.
var ErrSubject = errors.New("client: subject exceeds 256 bytes")

// subjectTag builds the NIP-14 ["subject", ...] tag that marks a kind-9 chat
// message as a titled post (CORD-03 §3).
func subjectTag(subject string) (nostr.Tag, error) {
	if len(subject) > MaxSubjectBytes {
		return nil, fmt.Errorf("%w: %d bytes", ErrSubject, len(subject))
	}
	return nostr.Tag{"subject", subject}, nil
}

// subjectOf returns a message's subject tag, or "" for an untitled message. An
// over-long subject is truncated to MaxSubjectBytes on a rune boundary: the
// spec makes a reader truncate it for display and never drop the message, so
// a malformed sender cannot grow a feed row without bound.
func subjectOf(rumor nostr.Event) string {
	tag := rumor.Tags.Find("subject")
	if tag == nil || len(tag) < 2 {
		return ""
	}
	return truncateSubject(tag[1])
}

// truncateSubject cuts subject to MaxSubjectBytes without splitting a UTF-8
// sequence.
func truncateSubject(subject string) string {
	if len(subject) <= MaxSubjectBytes {
		return subject
	}
	end := MaxSubjectBytes
	for end > 0 && !utf8.RuneStart(subject[end]) {
		end--
	}
	return subject[:end]
}
