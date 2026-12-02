package community

import (
	"encoding/hex"
	"testing"

	"github.com/nosuta/nostr"
)

// TestCoordinateGoldenVectors pins the entity coordinates to the frozen
// CORD-02 A.6 derivations, cross-checked against vector-core's golden vectors.
// Coordinates are raw hkdf output, not normalized pubkeys; getting this wrong
// makes every grant, banlist, and invite-registry edition unfoldable.
func TestCoordinateGoldenVectors(t *testing.T) {
	var cid [32]byte
	for i := range cid {
		cid[i] = byte(255 - i)
	}
	var alt [32]byte
	for i := range alt {
		alt[i] = 0x11
	}
	member := nostr.PubKey(alt)

	cases := []struct {
		name string
		got  [32]byte
		want string
	}{
		{"grant", GrantLocator(cid, member), "fd2f88cc7f1eb8d7d862c91dc22afe700c358d1845158b3f353b769ce4898e35"},
		{"banlist", BanlistLocator(cid), "88089214afae6d3c412fd817ada44d6df4d485a53565646471e74476397693c9"},
		{"invite-links", InviteRegistryLocator(cid, member), "f4ae29994165767bac23e8dce630f81b926d2c8aa150e5cbf0bdf75865e8379a"},
	}
	for _, tc := range cases {
		if got := hex.EncodeToString(tc.got[:]); got != tc.want {
			t.Errorf("%s = %s, want %s", tc.name, got, tc.want)
		}
	}
}
