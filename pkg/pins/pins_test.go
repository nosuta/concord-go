package pins

import (
	"encoding/hex"
	"testing"

	"github.com/nosuta/concord-go/pkg/giftwrap"
	"github.com/nosuta/nostr"
)

func testConvKey() [32]byte {
	var key [32]byte
	for i := range key {
		key[i] = byte(i + 1)
	}
	return key
}

func channelID() [32]byte {
	var id [32]byte
	for i := range id {
		id[i] = 0xAB
	}
	return id
}

func messageSeal(t *testing.T, sk nostr.SecretKey, convKey [32]byte, channel [32]byte, kind nostr.Kind, content string, extraTags nostr.Tags) (nostr.Event, nostr.Event) {
	t.Helper()
	tags := nostr.Tags{{"channel", hex.EncodeToString(channel[:])}, {"epoch", "0"}}
	tags = append(tags, extraTags...)
	rumor := nostr.Event{Kind: kind, PubKey: sk.Public(), CreatedAt: 100, Content: content, Tags: tags}
	rumor.ID = rumor.GetID()
	seal, err := giftwrap.BuildSeal(giftwrap.KindSealEncrypted, rumor, sk, convKey)
	if err != nil {
		t.Fatalf("build seal: %v", err)
	}
	return rumor, seal
}

func TestOneShotKeysAndOpenSeal(t *testing.T) {
	convKey := testConvKey()
	sk := nostr.SecretKey{7}
	msg, seal := messageSeal(t, sk, convKey, channelID(), nostr.KindSimpleGroupChatMessage, "hello pin", nil)

	keys, err := OneShotKeys(convKey, seal)
	if err != nil {
		t.Fatalf("keys: %v", err)
	}
	if len(keys) != KeysLen {
		t.Fatalf("keys len = %d", len(keys))
	}
	got, err := OpenSeal(Entry{Seal: seal, Keys: keys}, channelID())
	if err != nil {
		t.Fatalf("open seal: %v", err)
	}
	if got.ID != msg.ID || got.Content != "hello pin" {
		t.Fatalf("opened rumor = %#v", got)
	}
	// A different channel fails the binding check.
	var other [32]byte
	if _, err := OpenSeal(Entry{Seal: seal, Keys: keys}, other); err == nil {
		t.Fatalf("wrong channel accepted")
	}
}

func TestEditVerification(t *testing.T) {
	convKey := testConvKey()
	sk := nostr.SecretKey{7}
	original, seal := messageSeal(t, sk, convKey, channelID(), nostr.KindSimpleGroupChatMessage, "typo", nil)
	_, editSeal := messageSeal(t, sk, convKey, channelID(), 3302, "fixed", nostr.Tags{{"e", original.ID.Hex()}})

	originalKeys, _ := OneShotKeys(convKey, seal)
	editKeys, _ := OneShotKeys(convKey, editSeal)
	entry := Entry{Seal: seal, Keys: originalKeys, Edit: &Edit{Seal: editSeal, Keys: editKeys}}
	got, err := OpenEdit(entry, channelID())
	if err != nil {
		t.Fatalf("open edit: %v", err)
	}
	if got.Content != "fixed" {
		t.Fatalf("edit content = %q", got.Content)
	}
}

func TestPrivateSealAndOpen(t *testing.T) {
	convKey := testConvKey()
	sk := nostr.SecretKey{7}
	_, seal := messageSeal(t, sk, convKey, channelID(), nostr.KindSimpleGroupChatMessage, "secret", nil)
	keys, _ := OneShotKeys(convKey, seal)
	list := List{Entries: []Entry{{Seal: seal, Keys: keys}}}

	content, err := list.Seal(4, convKey)
	if err != nil {
		t.Fatalf("seal list: %v", err)
	}
	opened, err := Open(content, convKey)
	if err != nil {
		t.Fatalf("open list: %v", err)
	}
	if len(opened.Entries) != 1 || opened.Entries[0].Seal.ID != seal.ID {
		t.Fatalf("opened = %#v", opened)
	}
	if _, err := Open(content, [32]byte{}); err == nil {
		t.Fatalf("wrong key opened the list")
	}
}

func TestPublicPlaintextAndCaps(t *testing.T) {
	sk := nostr.SecretKey{7}
	_, seal := messageSeal(t, sk, testConvKey(), channelID(), nostr.KindSimpleGroupChatMessage, "public", nil)
	keys, _ := OneShotKeys(testConvKey(), seal)
	list := List{Entries: []Entry{{Seal: seal, Keys: keys}}}
	plaintext, err := list.EntriesPlaintext()
	if err != nil {
		t.Fatalf("plaintext: %v", err)
	}
	opened, err := Open(plaintext, testConvKey())
	if err != nil || len(opened.Entries) != 1 {
		t.Fatalf("open plaintext = %#v, %v", opened, err)
	}

	tooMany := List{}
	for i := 0; i < MaxEntries+1; i++ {
		tooMany.Entries = append(tooMany.Entries, Entry{Seal: seal, Keys: keys})
	}
	if _, err := tooMany.EntriesPlaintext(); err == nil {
		t.Fatalf("over-cap list accepted")
	}
}
