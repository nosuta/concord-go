package community

import (
	"encoding/hex"
	"testing"

	"github.com/nosuta/nostr"
)

// TestV2CoordinateGoldenVectors pins the November 2026 revision's A.6
// coordinate vectors (Concord PR #25, CORD-02 A.6): community_id 01×32,
// channel_id/overwrite scope 02×32, member 03×32, sealer 04×32, role_id
// 05×32. Vector pins its own copy in crates/vector-core
// (coordinates_match_the_spec_vectors), so the spec and the reference
// client cannot drift apart quietly — and neither can we.
func TestV2CoordinateGoldenVectors(t *testing.T) {
	var cid, chanID, member, sealer, roleID [32]byte
	for i := range cid {
		cid[i] = 0x01
		chanID[i] = 0x02
		member[i] = 0x03
		sealer[i] = 0x04
		roleID[i] = 0x05
	}
	mem := nostr.PubKey(member)
	everyone := EveryoneLocator(cid)
	if got := hex.EncodeToString(everyone[:]); got != "3fbe677b7b2bbddc50d08a428d4e61c8e4c7fdba586d13f1b0f421ab906eeebd" {
		t.Errorf("everyone = %s, want 3fbe677b…", got)
	}

	cases := []struct {
		name string
		got  [32]byte
		want string
	}{
		{"grant", GrantLocator(cid, mem), "087cc31d524f398b0810e36aa18b9d135427514c3788382c39c50c0bc50381f3"},
		{"banlist", BanlistLocator(cid), "cf2767777adcceb8a2ce51d5c3d3c20de9c74bf4867bc2373e5b12eacb5c73d8"},
		{"edition-binding", EditionBinding(cid), "d09129fb5961dc61a181cdfaa2c6588396465ebbdb2c45d79b3fae0b9ad71955"},
		{"tenure", TenureLocator(cid, mem, nostr.PubKey(sealer)), "e252eea5e2d7172d166c2dc9c6902df736180fb2105bfaf859f990f509be57d1"},
		{"sync", SyncLocator(cid, chanID), "6b08541be1e17ef80f2552273d2534d5b6eac9ab244c4044d2cf150cecfab49f"},
		{"writers", WritersLocator(cid, chanID), "f79c6f82f7076ca71112846c985a42acee711f95e2b37aaf05ed4777b0779324"},
		{"pins", PinsLocator(cid, chanID), "6e1aa2cb6c78baed7d417d2f6432b1b651b8b605db58515d0749f400b0593a00"},
		{"acl everyone", ACLLocator(cid, chanID, ACLEveryone, everyone), "5b337620f7f8d929a0434be597e20ce5c4440bce8c377eb41e0b3b250b6a0ffe"},
		{"acl role", ACLLocator(cid, chanID, ACLRole, roleID), "cf60d1469c48371fe46a8a2643b4dc0e9da025ba3ac1b08c07acc63ca27d1393"},
		{"acl member", ACLLocator(cid, chanID, ACLMember, member), "1ac57124b4398297a2ac7c96099cef0f21b206e3602921f740c89408c3e69ed1"},
	}
	for _, tc := range cases {
		if got := hex.EncodeToString(tc.got[:]); got != tc.want {
			t.Errorf("%s = %s, want %s", tc.name, got, tc.want)
		}
	}
}

// TestV2KeyGoldenVectors pins the new key/address rows of CORD-02 A.6:
// secret 00 01 … 1f, id ff fe … e0, epoch 0 unless noted. These ride the
// Channel access plane, the writer addresses of restricted Channels, and
// the wrap-owner deletion key — all new wire surface in PR #25.
func TestV2KeyGoldenVectors(t *testing.T) {
	var secret, id, alt [32]byte
	for i := range secret {
		secret[i] = byte(i)
		id[i] = byte(255 - i)
		alt[i] = 0x11
	}

	// The vector constrains only (community_root, channel_id, epoch); the
	// Identity just has to validate, so use the fixed test owner.
	ownerSk := nostr.SecretKey{9}
	owner := ownerSk.Public()
	ident := Identity{ID: CommunityID(owner, [32]byte{}), Owner: owner, OwnerSalt: [32]byte{}}
	access, err := ChannelAccessKeys(Access{Identity: ident, CommunityRoot: secret, RootEpoch: 0}, Channel{ID: id})
	if err != nil {
		t.Fatalf("ChannelAccessKeys: %v", err)
	}
	if got := access.Address.Hex(); got != "901126284c4d1dfd5e753aa866e28b498825c3382611d1f5d5e929de0bcae15e" {
		// NB: this pins vector-core's GOLDEN_CHANNEL_ACCESS_E0_PK, which our
		// derivation reproduces exactly; the CORD-02 A.6 markdown row for
		// channel-access carries a one-character typo of the same value.
		t.Errorf("channel-access pk = %s, want 90112628…", got)
	}

	writer, err := ChannelWriterKeys(secret, Channel{ID: id}, 1)
	if err != nil {
		t.Fatalf("ChannelWriterKeys: %v", err)
	}
	if got := writer.Address.Hex(); got != "7a5b45238020c162ffb7237c680934cf088ddfa47e1d5e2d630450672bc32555" {
		t.Errorf("channel-writer pk = %s, want 7a5b45…", got)
	}

	// The wrap-owner vector: the author's secret IS the ikm, the stream
	// address is the `channel` pk from the same A.6 table, the rumor id is
	// 11×32.
	channelPk := nostr.PubKey(mustHex32(t, "7a5c5dff759a63f1fc2779864487432bae3d1ea72c4ffabd39f4c1fdaf62097a"))
	wrapOwner, err := WrapOwnerKeys(nostr.SecretKey(secret), channelPk, alt)
	if err != nil {
		t.Fatalf("WrapOwnerKeys: %v", err)
	}
	if got := wrapOwner.Address.Hex(); got != "5beb1665f03b5bdbd02dcb3e644a9c7ebca0e0c86b26767c7588470e4603f5dc" {
		t.Errorf("wrap-owner pk = %s, want 5beb16…", got)
	}
}

// TestMarkedEditionHash pins CORD-04 §1's own test vector: entity id 11×32,
// version 2, prev 22×32, content {"name":"Mods"}, signer 33×32.
func TestMarkedEditionHash(t *testing.T) {
	var eid, prev, signer [32]byte
	for i := range eid {
		eid[i] = 0x11
		prev[i] = 0x22
		signer[i] = 0x33
	}
	content := []byte(`{"name":"Mods"}`)

	unmarked := EditionHash(eid, 2, &prev, content)
	if got := hex.EncodeToString(unmarked[:]); got != "3c1d4111bff28cea4c1f237dcce34efbc227db6e304cdd1146e1413657972475" {
		t.Errorf("unmarked hash = %s, want 3c1d41…", got)
	}
	marked := MarkedEditionHash(eid, 2, &prev, content, nostr.PubKey(signer))
	if got := hex.EncodeToString(marked[:]); got != "462cc81a6f74622e5ff660ab3efcc007527c8d108e8242942f7ba7787a27d0ed" {
		t.Errorf("marked hash = %s, want 462cc8…", got)
	}
}

// TestOverwriteMask pins the frozen overwrite mask (CORD-04 §8): only
// MANAGE_MESSAGES and the channel permissions, bits 13 to 26, may ride an
// overwrite. The constant is normative ("the mask 134209568").
func TestOverwriteMask(t *testing.T) {
	if OverwriteMask != 134209568 {
		t.Errorf("OverwriteMask = %d, want 134209568", OverwriteMask)
	}
}

func mustHex32(t *testing.T, s string) [32]byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 32 {
		t.Fatalf("bad hex32 %q", s)
	}
	var out [32]byte
	copy(out[:], b)
	return out
}
