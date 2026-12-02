package community

import (
	"context"
	"testing"

	"github.com/nosuta/nostr"
)

func TestControlWrapDelivery(t *testing.T) {
	granter := nostr.SecretKey{1}
	member := nostr.SecretKey{2}
	access, err := NewAccess(granter.Public())
	if err != nil {
		t.Fatal(err)
	}

	wrap, err := BuildControlWrap(context.Background(), keyOf(granter), member.Public(), access.RootEpoch, *access.ControlRoot)
	if err != nil {
		t.Fatal(err)
	}
	root, epoch, err := AdoptControlWrap(context.Background(), keyOf(member), granter.Public(), wrap, access.Identity.ID, access.ControlPK)
	if err != nil {
		t.Fatal("valid wrap must be adopted:", err)
	}
	if root != *access.ControlRoot || epoch != access.RootEpoch {
		t.Fatal("adopted material does not roundtrip")
	}

	// A wrong expected pk fails closed (never adopted).
	if _, _, err := AdoptControlWrap(context.Background(), keyOf(member), granter.Public(), wrap, access.Identity.ID, nostr.SecretKey{9}.Public()); err == nil {
		t.Fatal("mismatched derive must be refused")
	}

	// A wrong holder key cannot open it.
	if _, _, err := AdoptControlWrap(context.Background(), keyOf(nostr.SecretKey{3}), granter.Public(), wrap, access.Identity.ID, access.ControlPK); err == nil {
		t.Fatal("wrong holder must not open the wrap")
	}

	// Garbage payload is refused.
	if _, _, err := AdoptControlWrap(context.Background(), keyOf(member), granter.Public(), "AAAA", access.Identity.ID, access.ControlPK); err == nil {
		t.Fatal("garbage wrap must be refused")
	}
}

func TestControlWrapPayloadShape(t *testing.T) {
	granter := nostr.SecretKey{1}
	member := nostr.SecretKey{2}
	var root [32]byte
	for i := range root {
		root[i] = byte(i)
	}
	wrap, err := BuildControlWrap(context.Background(), keyOf(granter), member.Public(), 7, root)
	if err != nil {
		t.Fatal(err)
	}
	if len(wrap) == 0 {
		t.Fatal("empty wrap")
	}
	// A truncated/garbled payload of the right key fails closed.
	if _, _, err := AdoptControlWrap(context.Background(), keyOf(member), granter.Public(), wrap[:len(wrap)-4]+"AAAA", [32]byte{}, nostr.PubKey{}); err == nil {
		t.Fatal("corrupted wrap must be refused")
	}
}
