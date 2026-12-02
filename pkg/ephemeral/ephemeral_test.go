package ephemeral_test

import (
	"errors"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/ephemeral"
	"github.com/nosuta/concord-go/pkg/giftwrap"
	"github.com/nosuta/nostr"
)

func TestExpiry(t *testing.T) {
	got, err := ephemeral.Expiry(100, 90*time.Second)
	if err != nil || got != 190 {
		t.Fatalf("expiry = %d, %v; want 190", got, err)
	}
	// A sub-second ttl still yields a future deadline.
	got, err = ephemeral.Expiry(100, 200*time.Millisecond)
	if err != nil || got != 101 {
		t.Fatalf("sub-second expiry = %d, %v; want 101", got, err)
	}
	if _, err := ephemeral.Expiry(100, 0); !errors.Is(err, ephemeral.ErrTTL) {
		t.Fatalf("zero ttl err = %v, want ErrTTL", err)
	}
}

func TestExpirationRoundTrip(t *testing.T) {
	evt := nostr.Event{Tags: nostr.Tags{ephemeral.Tag(1700000000)}}
	got, ok, err := ephemeral.Expiration(evt)
	if err != nil || !ok || got != 1700000000 {
		t.Fatalf("expiration = %d, %v, %v", got, ok, err)
	}

	if _, ok, err := ephemeral.Expiration(nostr.Event{}); ok || err != nil {
		t.Fatalf("missing expiration = ok %v, err %v", ok, err)
	}

	dup := nostr.Event{Tags: nostr.Tags{ephemeral.Tag(1), ephemeral.Tag(2)}}
	if _, _, err := ephemeral.Expiration(dup); !errors.Is(err, ephemeral.ErrExpiration) {
		t.Fatalf("duplicate expiration err = %v, want ErrExpiration", err)
	}
}

func TestExpired(t *testing.T) {
	now := time.Unix(1000, 0)
	cases := []struct {
		name string
		evt  nostr.Event
		want bool
	}{
		{"no tag", nostr.Event{}, false},
		{"future", nostr.Event{Tags: nostr.Tags{ephemeral.Tag(1001)}}, false},
		{"at deadline", nostr.Event{Tags: nostr.Tags{ephemeral.Tag(1000)}}, true},
		{"past", nostr.Event{Tags: nostr.Tags{ephemeral.Tag(999)}}, true},
	}
	for _, tc := range cases {
		if got := ephemeral.Expired(tc.evt, now); got != tc.want {
			t.Fatalf("%s: expired = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestWrapEphemeral(t *testing.T) {
	group := giftwrap.GroupAdapter((nostr.SecretKey{7}).Public(), nostr.SecretKey{7}, [32]byte{9})
	rumor := nostr.Event{
		Kind:      nostr.KindSimpleGroupChatMessage,
		PubKey:    (nostr.SecretKey{7}).Public(),
		CreatedAt: 100,
		Content:   "boom",
		Tags:      nostr.Tags{},
	}
	rumor.ID = rumor.GetID()
	seal, err := giftwrap.BuildSeal(giftwrap.KindSealEncrypted, rumor, nostr.SecretKey{7}, group.ConvKey)
	if err != nil {
		t.Fatalf("build seal: %v", err)
	}
	wrap, err := giftwrap.WrapEphemeral(seal, group, 200)
	if err != nil {
		t.Fatalf("wrap ephemeral: %v", err)
	}
	if !ephemeral.IsEphemeralWrap(wrap) {
		t.Fatalf("wrap kind = %d, want ephemeral", wrap.Kind)
	}
	got, ok, err := ephemeral.Expiration(wrap)
	if err != nil || !ok || got != 200 {
		t.Fatalf("wrap expiration = %d, %v, %v", got, ok, err)
	}
	if _, err := giftwrap.WrapEphemeral(seal, group, 0); err == nil {
		t.Fatalf("zero expiration should be refused")
	}
}
