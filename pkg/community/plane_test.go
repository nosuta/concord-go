package community

import (
	"testing"

	"github.com/nosuta/concord-go/pkg/giftwrap"
	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/nostr"
)

func testAccess(t *testing.T) Access {
	t.Helper()
	a, err := NewAccess(nostr.SecretKey{1}.Public())
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestControlSplit(t *testing.T) {
	a := testAccess(t)
	keys, err := ControlKeys(a)
	if err != nil {
		t.Fatal(err)
	}
	if keys.WriteKey == nil {
		t.Fatal("owner must hold the signer")
	}
	read, err := ControlKeys(a.MemberView())
	if err != nil {
		t.Fatal(err)
	}
	if read.WriteKey != nil || read.Address != keys.Address || read.ConvKey != keys.ConvKey {
		t.Fatal("member view must share read material without write key")
	}
	legacy, err := derive(LabelControl, a.CommunityRoot, a.Identity.ID, a.RootEpoch)
	if err != nil {
		t.Fatal(err)
	}
	if keys.Address == legacy.PublicKey {
		t.Fatal("split address must differ from the legacy address")
	}
}

func TestLegacyControlPlane(t *testing.T) {
	a := testAccess(t)
	a.Legacy = true
	a.ControlRoot = nil
	a.ControlPK = nostr.PubKey{}
	keys, err := LegacyControlKeys(a)
	if err != nil {
		t.Fatal(err)
	}
	if keys.WriteKey == nil {
		t.Fatal("legacy plane is member-writable")
	}
	if a.ControlRoot != nil || a.ControlPK != (nostr.PubKey{}) {
		t.Fatal("legacy access must carry no split material")
	}
	_, err = ControlKeys(a)
	if err == nil {
		t.Fatal("split derivation must refuse legacy access")
	}
}

func TestChatPublicDerivesFromRoot(t *testing.T) {
	a := testAccess(t)
	ch := Channel{ID: [32]byte{9}}
	keys, err := ChatKeys(a, ch)
	if err != nil {
		t.Fatal(err)
	}
	if keys.WriteKey == nil {
		t.Fatal("public channel must be member-writable")
	}
	other := a.MemberView()
	otherKeys, err := ChatKeys(other, ch)
	if err != nil {
		t.Fatal(err)
	}
	if otherKeys.Address != keys.Address || otherKeys.ConvKey != keys.ConvKey || otherKeys.WriteKey == nil {
		t.Fatal("public channel keys must derive from community_root for every member")
	}
}

func TestChatPrivateRequiresKey(t *testing.T) {
	a := testAccess(t)
	ch := Channel{ID: [32]byte{7}, Private: true}
	if _, err := ChatKeys(a, ch); err == nil {
		t.Fatal("private channel without key must fail")
	}
	var key [32]byte
	ch.Key = &key
	ch.Epoch = 2
	keys, err := ChatKeys(a, ch)
	if err != nil {
		t.Fatal(err)
	}
	if keys.WriteKey == nil {
		t.Fatal("granted private channel is writable")
	}
	// A member without the channel key must not derive anything.
	without := a.MemberView()
	without.ControlRoot = nil
	noKey := Channel{ID: ch.ID, Private: true, Epoch: ch.Epoch}
	if _, err := ChatKeys(without, noKey); err == nil {
		t.Fatal("member without channel key must fail")
	}
}

func TestGuestbookMemberWritable(t *testing.T) {
	a := testAccess(t)
	keys, err := GuestbookKeys(a)
	if err != nil {
		t.Fatal(err)
	}
	if keys.WriteKey == nil {
		t.Fatal("guestbook is member-writable")
	}
}

func TestSealKindPerPlane(t *testing.T) {
	k, err := PlaneControl.SealKind()
	if err != nil || k != giftwrap.KindSealPlaintext {
		t.Fatalf("control seal kind = %d, %v", k, err)
	}
	for _, p := range []Plane{PlaneChat, PlaneGuestbook} {
		k, err := p.SealKind()
		if err != nil || k != giftwrap.KindSealEncrypted {
			t.Fatalf("plane %d seal kind = %d, %v", int(p), k, err)
		}
	}
}

func TestPlaneKeySetRoundTrip(t *testing.T) {
	a := testAccess(t)
	keys, err := GuestbookKeys(a)
	if err != nil {
		t.Fatal(err)
	}
	set, err := keys.KeySet()
	if err != nil {
		t.Fatal(err)
	}
	if set.PublicKey != keys.Address || set.SecretKey.Public() != keys.Address {
		t.Fatal("keyset mismatch")
	}
	read := keys.ReadView()
	if read.SecretKey != (nostr.SecretKey{}) {
		t.Fatal("read view must not carry a signer")
	}
	if (stream.KeySet{}) != (stream.KeySet{}) {
		t.Fatal("unreachable")
	}
}
