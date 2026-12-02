package community

import (
	"testing"

	"github.com/nosuta/nostr"
)

func TestCommunityIDRoundTrip(t *testing.T) {
	access, err := NewAccess(nostr.SecretKey{1}.Public())
	if err != nil {
		t.Fatal(err)
	}
	if err := access.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := access.MemberView().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyValidation(t *testing.T) {
	access, err := NewAccess(nostr.SecretKey{1}.Public())
	if err != nil {
		t.Fatal(err)
	}
	access.Legacy = true
	if err := access.Validate(); err == nil {
		t.Fatal("legacy access must drop control material")
	}
	access.ControlRoot = nil
	access.ControlPK = nostr.PubKey{}
	if err := access.Validate(); err != nil {
		t.Fatal(err)
	}
}
