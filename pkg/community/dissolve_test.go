package community

import (
	"testing"

	"github.com/nosuta/nostr"
)

func TestLocatorsAndDissolution(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	id := access.Identity.ID

	address := DissolvedAddress(id)
	if address == (nostr.PubKey{}) {
		t.Fatalf("dissolved address is zero")
	}
	if address == DissolvedAddress([32]byte{2}) {
		t.Fatalf("dissolved address does not depend on the community_id")
	}
	keys, err := DissolvedKeys(id)
	if err != nil {
		t.Fatalf("dissolved keys: %v", err)
	}
	if keys.PublicKey != address {
		t.Fatalf("DissolvedKeys address differs from DissolvedAddress")
	}

	tombstone := DissolvedRumor(owner.Public(), id, 100)
	if err := VerifyDissolved(tombstone, owner.Public(), id); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if err := VerifyDissolved(tombstone, (nostr.SecretKey{2}).Public(), id); err == nil {
		t.Fatalf("wrong owner accepted")
	}
	if err := VerifyDissolved(tombstone, owner.Public(), [32]byte{9}); err == nil {
		t.Fatalf("wrong community accepted")
	}
	// The all-zero eid earlier revisions used must be refused.
	zero := DissolvedRumor(owner.Public(), [32]byte{}, 100)
	if err := VerifyDissolved(zero, owner.Public(), id); err == nil {
		t.Fatalf("all-zero eid accepted")
	}

	if GrantLocator(id, owner.Public()) == ([32]byte{}) {
		t.Fatalf("grant locator is zero")
	}
	if BanlistLocator(id) == ([32]byte{}) {
		t.Fatalf("banlist locator is zero")
	}
	pins := PinsLocator(id, [32]byte{7})
	if pins == ([32]byte{}) {
		t.Fatalf("pins locator is zero")
	}
	if pins != PinsLocator(id, [32]byte{7}) || pins == PinsLocator(id, [32]byte{8}) {
		t.Fatalf("pins locator is not deterministic per channel")
	}
	if pins == PinsLocator([32]byte{9}, [32]byte{7}) {
		t.Fatalf("pins locator does not depend on the community_id")
	}
}
