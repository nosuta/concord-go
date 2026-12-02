package community

import (
	"encoding/hex"
	"testing"

	"github.com/nosuta/concord-go/pkg/giftwrap"
	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/nostr"
)

func TestControlPlaneWrapRoundTrip(t *testing.T) {
	owner := testAccess(t)

	ownerKeys, err := ControlKeys(owner)
	if err != nil {
		t.Fatal(err)
	}
	ownerSet, err := ownerKeys.KeySet()
	if err != nil {
		t.Fatal(err)
	}
	s := NewPlaneStream(ownerSet, PlaneControl, nil)

	authorKey := ownerSecret(t, owner)
	rumor := nostr.Event{Kind: 3308, PubKey: authorKey.Public(), CreatedAt: 7, Content: `{"name":"test"}`}
	wrap, err := s.Publish(giftwrap.KindSealPlaintext, rumor, authorKey, nil)
	if err != nil {
		t.Fatal(err)
	}

	memberSet := stream.KeySet{PublicKey: ownerKeys.Address, ConvKey: ownerKeys.ConvKey}
	opened, err := stream.OpenEvent(wrap, memberSet)
	if err != nil {
		t.Fatal(err)
	}
	if opened.Rumor.Content != rumor.Content || opened.Rumor.PubKey != rumor.PubKey {
		t.Fatal("member could not read owner edition correctly")
	}
}

func TestControlPlaneMemberCannotWrite(t *testing.T) {
	owner := testAccess(t)
	member := owner.MemberView()

	memberKeys, err := ControlKeys(member)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := memberKeys.KeySet(); err == nil {
		t.Fatal("member must not hold the control signer")
	}
}

func TestGuestbookEncryptedRoundTrip(t *testing.T) {
	a := testAccess(t)
	keys, err := GuestbookKeys(a)
	if err != nil {
		t.Fatal(err)
	}
	set, err := keys.KeySet()
	if err != nil {
		t.Fatal(err)
	}
	s := NewPlaneStream(set, PlaneGuestbook, nil)
	author := testAuthor(t)
	rumor := nostr.Event{Kind: 3306, PubKey: author.Public(), CreatedAt: 3, Content: "join"}
	wrap, err := s.Publish(giftwrap.KindSealEncrypted, rumor, author, nil)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := stream.OpenEvent(wrap, keys.ReadView())
	if err != nil {
		t.Fatal(err)
	}
	if opened.Rumor.Content != "join" {
		t.Fatal("guestbook rumor did not roundtrip")
	}
}

func TestChatPlaintextSealRefused(t *testing.T) {
	a := testAccess(t)
	keys, err := GuestbookKeys(a)
	if err != nil {
		t.Fatal(err)
	}
	set, err := keys.KeySet()
	if err != nil {
		t.Fatal(err)
	}
	s := NewPlaneStream(set, PlaneGuestbook, nil)
	author := testAuthor(t)
	rumor := nostr.Event{Kind: 3306, PubKey: author.Public(), CreatedAt: 3, Content: "join"}
	if _, err := s.Publish(giftwrap.KindSealPlaintext, rumor, author, nil); err == nil {
		t.Fatal("non-control plane must not publish plaintext seals")
	}
}

func TestChannelBindingValidation(t *testing.T) {
	a := testAccess(t)
	ch := Channel{ID: [32]byte{5}}
	keys, err := ChatKeys(a, ch)
	if err != nil {
		t.Fatal(err)
	}
	set, err := keys.KeySet()
	if err != nil {
		t.Fatal(err)
	}
	s := NewPlaneStream(set, PlaneChat, nil)
	author := testAuthor(t)
	rumor := nostr.Event{
		Kind:      9,
		PubKey:    author.Public(),
		CreatedAt: 11,
		Content:   "hi",
		Tags: nostr.Tags{
			{"channel", hex.EncodeToString(ch.ID[:])},
			{"epoch", "0"},
		},
	}
	wrap, err := s.Publish(giftwrap.KindSealEncrypted, rumor, author, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenChatEvent(wrap, set, ch, a.RootEpoch); err != nil {
		t.Fatal("bound message rejected:", err)
	}

	mismatch := rumor
	other := [32]byte{6}
	mismatch.Tags = nostr.Tags{
		{"channel", hex.EncodeToString(other[:])},
		{"epoch", "0"},
	}
	bad, err := s.Publish(giftwrap.KindSealEncrypted, mismatch, author, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenChatEvent(bad, set, ch, a.RootEpoch); err == nil {
		t.Fatal("message bound to another channel must be dropped")
	}
}
