package voice

import (
	"errors"
	"strings"
	"testing"

	"github.com/nosuta/nostr"
)

func TestGrantRoundTrip(t *testing.T) {
	sk := nostr.Generate()
	room := sk.Public().Hex()
	url := "https://broker.example/.well-known/concord/av/" + room
	at := nostr.Timestamp(1_686_840_217)

	ev, err := GrantEvent(sk, url, "GET", at)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyGrant(ev, room, url, "GET", at+30); err != nil {
		t.Fatalf("fresh grant rejected: %v", err)
	}

	header := AuthHeader(ev)
	if !strings.HasPrefix(header, "Concord ") {
		t.Fatalf("header = %q", header)
	}
	parsed, err := ParseAuthHeader(header)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyGrant(parsed, room, url, "GET", at); err != nil {
		t.Fatalf("parsed grant rejected: %v", err)
	}
	// Scheme is case-insensitive.
	if _, err := ParseAuthHeader("concord " + strings.TrimPrefix(header, "Concord ")); err != nil {
		t.Fatalf("lowercase scheme rejected: %v", err)
	}
	if _, err := ParseAuthHeader("Bearer abc"); !errors.Is(err, ErrGrant) {
		t.Fatalf("wrong scheme err = %v", err)
	}
	if _, err := ParseAuthHeader("Concord !!!notbase64"); !errors.Is(err, ErrGrant) {
		t.Fatalf("bad base64 err = %v", err)
	}
}

func TestVerifyGrantRejections(t *testing.T) {
	sk := nostr.Generate()
	room := sk.Public().Hex()
	url := "https://broker.example/.well-known/concord/av/" + room
	at := nostr.Timestamp(1_686_840_217)
	ev, err := GrantEvent(sk, url, "GET", at)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		fn   func() error
		want error
	}{
		{"wrong_room", func() error {
			return VerifyGrant(ev, nostr.Generate().Public().Hex(), url, "GET", at)
		}, ErrGrant},
		{"wrong_url", func() error {
			return VerifyGrant(ev, room, url+"x", "GET", at)
		}, ErrGrant},
		{"wrong_method", func() error {
			return VerifyGrant(ev, room, url, "POST", at)
		}, ErrGrant},
		{"stale_future", func() error {
			return VerifyGrant(ev, room, url, "GET", at+61)
		}, ErrGrantStale},
		{"stale_past", func() error {
			return VerifyGrant(ev, room, url, "GET", at-61)
		}, ErrGrantStale},
		{"wrong_kind", func() error {
			bad := ev
			bad.Kind = 27236
			return VerifyGrant(bad, room, url, "GET", at)
		}, ErrGrant},
		{"bad_sig", func() error {
			bad := ev
			bad.Content = "tampered"
			return VerifyGrant(bad, room, url, "GET", at)
		}, ErrGrant},
		{"missing_method", func() error {
			bad := ev
			bad.Tags = nostr.Tags{bad.Tags[0]}
			if err := bad.Sign(sk); err != nil {
				return err
			}
			return VerifyGrant(bad, room, url, "GET", at)
		}, ErrGrant},
		{"extra_tag", func() error {
			bad := ev
			bad.Tags = append(append(nostr.Tags{}, ev.Tags...), nostr.Tag{"x", "y"})
			if err := bad.Sign(sk); err != nil {
				return err
			}
			return VerifyGrant(bad, room, url, "GET", at)
		}, ErrGrant},
	}
	for _, tc := range cases {
		if err := tc.fn(); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}

	// The freshness window is inclusive on both ends.
	for _, now := range []nostr.Timestamp{at - 60, at + 60} {
		if err := VerifyGrant(ev, room, url, "GET", now); err != nil {
			t.Errorf("boundary %d rejected: %v", now, err)
		}
	}
}
