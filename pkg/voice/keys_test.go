package voice

import (
	"bytes"
	"encoding/hex"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/nostr"
)

// Golden vectors recomputed independently (Python hashlib/hmac) from the
// frozen CORD-02 A.1 layout with label concord/voice-*.
func TestDeriveKeysGolden(t *testing.T) {
	secret := bytes.Repeat([]byte{0x11}, 32)
	var id [32]byte
	copy(id[:], bytes.Repeat([]byte{0x22}, 32))

	keys, err := DeriveKeys(arr(secret), id, 3)
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(keys.Signer.SecretKey[:]); got != "042721d17bf627094dce9c8aa679cdc6a246abd6a6cc44f3165cc920afa722a4" {
		t.Fatalf("voice-signer seed = %s", got)
	}
	if got := hex.EncodeToString(keys.MediaKey[:]); got != "16901fed299b37c5eeea20aefe06b859e423a821dfd7554ac09f38396731b246" {
		t.Fatalf("voice-media key = %s", got)
	}
	if keys.Signer.PublicKey.Hex() != keys.Signer.SecretKey.Public().Hex() {
		t.Fatal("voice-signer pk/sk mismatch")
	}
}

func TestSenderKeyGolden(t *testing.T) {
	keys, err := DeriveKeys(arr(bytes.Repeat([]byte{0x11}, 32)), arr(bytes.Repeat([]byte{0x22}, 32)), 3)
	if err != nil {
		t.Fatal(err)
	}
	got, err := SenderKey(keys.MediaKey, "identity-xyz")
	if err != nil {
		t.Fatal(err)
	}
	if hex.EncodeToString(got[:]) != "11be0937881fa27dc561d96e4559f98d087b7c1706c14f7207ac0d9cff92456e" {
		t.Fatalf("sender key = %s", hex.EncodeToString(got[:]))
	}
	if _, err := SenderKey(keys.MediaKey, ""); err != ErrIdentity {
		t.Fatalf("empty identity err = %v, want ErrIdentity", err)
	}
}

func TestKeysForVisibility(t *testing.T) {
	owner := nostr.Generate().Public()
	access, err := community.NewAccess(owner)
	if err != nil {
		t.Fatal(err)
	}
	var channelID, channelKey [32]byte
	channelID[0], channelKey[0] = 7, 9

	pub, err := KeysFor(access, community.Channel{ID: channelID})
	if err != nil {
		t.Fatal(err)
	}
	want, err := DeriveKeys(access.CommunityRoot, channelID, access.RootEpoch)
	if err != nil {
		t.Fatal(err)
	}
	if pub.Signer.PublicKey != want.Signer.PublicKey || pub.MediaKey != want.MediaKey {
		t.Fatal("public channel voice keys must derive from community_root/root_epoch")
	}

	priv, err := KeysFor(access, community.Channel{ID: channelID, Private: true, Key: &channelKey, Epoch: 4})
	if err != nil {
		t.Fatal(err)
	}
	wantPriv, err := DeriveKeys(channelKey, channelID, 4)
	if err != nil {
		t.Fatal(err)
	}
	if priv.Signer.PublicKey != wantPriv.Signer.PublicKey || priv.MediaKey != wantPriv.MediaKey {
		t.Fatal("private channel voice keys must derive from channel_key/channel_epoch")
	}
	if pub.Signer.PublicKey == priv.Signer.PublicKey {
		t.Fatal("public and private derivations must differ")
	}
}

func TestRoomRotatesWithEpoch(t *testing.T) {
	owner := nostr.Generate().Public()
	access, err := community.NewAccess(owner)
	if err != nil {
		t.Fatal(err)
	}
	var id [32]byte
	id[0] = 1
	ch := community.Channel{ID: id}
	before, err := Room(access, ch)
	if err != nil {
		t.Fatal(err)
	}
	access.RootEpoch++
	after, err := Room(access, ch)
	if err != nil {
		t.Fatal(err)
	}
	if before == after {
		t.Fatal("voice room must rotate with the channel epoch")
	}
}

func arr(b []byte) [32]byte {
	var out [32]byte
	copy(out[:], b)
	return out
}
