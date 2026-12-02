package dm

import (
	"context"
	"errors"
	"testing"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip44"
)

// testKeyer is a minimal local NIP-44 signer for tests, so the package test
// does not depend on nostr/keyer (which pulls in NIP-49 tooling).
type testKeyer struct{ sk nostr.SecretKey }

func (k testKeyer) GetPublicKey(context.Context) (nostr.PubKey, error) { return k.sk.Public(), nil }

func (k testKeyer) SignEvent(_ context.Context, evt *nostr.Event) error { return evt.Sign(k.sk) }

func (k testKeyer) Encrypt(_ context.Context, plaintext string, recipient nostr.PubKey) (string, error) {
	conv, err := nip44.GenerateConversationKey(recipient, k.sk)
	if err != nil {
		return "", err
	}
	return nip44.Encrypt(plaintext, conv)
}

func (k testKeyer) Decrypt(_ context.Context, ciphertext string, sender nostr.PubKey) (string, error) {
	conv, err := nip44.GenerateConversationKey(sender, k.sk)
	if err != nil {
		return "", err
	}
	return nip44.Decrypt(ciphertext, conv)
}

func TestSealOpenRoundTrip(t *testing.T) {
	ctx := context.Background()
	senderSk := nostr.Generate()
	recvSk := nostr.Generate()
	sender := testKeyer{sk: senderSk}
	recv := testKeyer{sk: recvSk}
	recipient := recvSk.Public()
	at := wire.Millis(1_700_000_000_123)

	msg, toSelf, toPeer, err := Seal(ctx, sender, recipient, "hello there", at)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if msg.ID == (nostr.ID{}) || msg.Content != "hello there" || msg.At != at {
		t.Fatalf("sealed message = %+v", msg)
	}
	if msg.Author != senderSk.Public() || msg.Recipient != recipient {
		t.Fatalf("message parties = %s -> %s", msg.Author, msg.Recipient)
	}
	if toSelf.Kind != KindGiftWrap || toPeer.Kind != KindGiftWrap {
		t.Fatalf("wrap kinds = %d/%d, want 1059", toSelf.Kind, toPeer.Kind)
	}
	if !toSelf.CheckID() || !toSelf.VerifySignature() || !toPeer.CheckID() || !toPeer.VerifySignature() {
		t.Fatal("gift wrap not validly signed")
	}

	got, err := Open(ctx, toPeer, recipient, recv)
	if err != nil {
		t.Fatalf("Open recipient copy: %v", err)
	}
	if got.ID != msg.ID || got.Author != senderSk.Public() || got.Recipient != recipient {
		t.Fatalf("opened recipient copy = %+v", got)
	}
	if got.Content != "hello there" || got.At != at {
		t.Fatalf("opened content/at = %q/%d", got.Content, got.At)
	}
	if got.Outgoing(recipient) || got.Peer(recipient) != senderSk.Public() {
		t.Fatalf("recipient peer = %s, outgoing=%v", got.Peer(recipient), got.Outgoing(recipient))
	}

	// The sender's own copy opens on another device and points back at the
	// recipient.
	self, err := Open(ctx, toSelf, senderSk.Public(), sender)
	if err != nil {
		t.Fatalf("Open self copy: %v", err)
	}
	if self.ID != msg.ID || !self.Outgoing(senderSk.Public()) || self.Peer(senderSk.Public()) != recipient {
		t.Fatalf("opened self copy = %+v", self)
	}
}

func TestOpenRejectsForeignAndTampered(t *testing.T) {
	ctx := context.Background()
	sender := testKeyer{sk: nostr.Generate()}
	recv := testKeyer{sk: nostr.Generate()}
	other := testKeyer{sk: nostr.Generate()}
	recvPub := recv.sk.Public()

	_, _, toPeer, err := Seal(ctx, sender, recvPub, "hi", wire.Millis(1_700_000_000_000))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	// A wrap addressed to someone else is not even attempted.
	if _, err := Open(ctx, toPeer, other.sk.Public(), other); !errors.Is(err, ErrNotGiftWrap) {
		t.Fatalf("Open foreign account = %v, want ErrNotGiftWrap", err)
	}
	// A tampered wrap fails its signature check.
	tampered := toPeer
	tampered.Content = tampered.Content[:len(tampered.Content)-2] + "AA"
	if _, err := Open(ctx, tampered, recvPub, recv); err == nil {
		t.Fatal("Open tampered wrap succeeded, want error")
	}
}

func TestRelaysParse(t *testing.T) {
	evt := nostr.Event{
		Kind: KindDMRelayList,
		Tags: nostr.Tags{
			{"relay", "wss://a.example"},
			{"relay", "wss://b.example", "read"},
			{"relay", "wss://a.example"},
			{"relay", "wss://c.example"},
			{"relay", "wss://d.example"},
			{"client", "concord"},
		},
	}
	got := Relays(evt)
	want := []string{"wss://a.example", "wss://b.example", "wss://c.example"}
	if len(got) != len(want) {
		t.Fatalf("Relays = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Relays[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if Relays(nostr.Event{Kind: 1}) != nil {
		t.Fatal("Relays accepted a non-10050 event")
	}
}

// TestSealPlaintextCap guards the NIP-44 plaintext bound before any wrap is
// produced.
func TestSealPlaintextCap(t *testing.T) {
	ctx := context.Background()
	sender := testKeyer{sk: nostr.Generate()}
	big := make([]byte, wire.MaxPlaintextSize+1)
	for i := range big {
		big[i] = 'a'
	}
	if _, _, _, err := Seal(ctx, sender, nostr.Generate().Public(), string(big), 1); err == nil {
		t.Fatal("Seal accepted an oversized body")
	}
}
