package rpc

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/nosuta/nostr"

	"github.com/nosuta/concord-go/gui/pb"
)

// TestDevSigner covers the test-only NIP-07 fake: it is inert until enabled,
// then signs a valid BIP-340 event and round-trips NIP-44 with a peer.
func TestDevSigner(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	app := &AppServer{}
	sk := nostr.Generate()
	t.Cleanup(func() { devSignerEnabled.Store(false) })

	if _, err := app.DevGetPublicKey(ctx, &pb.DevGetPublicKeyRequest{Secret: sk.Hex()}); err == nil {
		t.Fatal("dev signer must be disabled until EnableDevSigner")
	}
	if _, err := app.EnableDevSigner(ctx, &pb.EnableDevSignerRequest{}); err != nil {
		t.Fatalf("EnableDevSigner: %v", err)
	}

	got, err := app.DevGetPublicKey(ctx, &pb.DevGetPublicKeyRequest{Secret: sk.Hex()})
	if err != nil {
		t.Fatalf("DevGetPublicKey: %v", err)
	}
	if got.Pubkey != sk.Public().Hex() {
		t.Fatalf("pubkey = %q, want %q", got.Pubkey, sk.Public().Hex())
	}

	// Sign a NIP-07 signable event and verify the returned NIP-01 event.
	signable, err := json.Marshal(nip07Signable{
		Kind:      1,
		Content:   "hello",
		Tags:      nostr.Tags{{"t", "x"}},
		CreatedAt: 1_700_000_000,
	})
	if err != nil {
		t.Fatalf("marshal signable: %v", err)
	}
	signed, err := app.DevSignEvent(ctx, &pb.DevSignEventRequest{Secret: sk.Hex(), Event: string(signable)})
	if err != nil {
		t.Fatalf("DevSignEvent: %v", err)
	}
	var out nip07Signed
	if err := json.Unmarshal([]byte(signed.Event), &out); err != nil {
		t.Fatalf("unmarshal signed: %v", err)
	}
	ev := nostr.Event{
		PubKey:    sk.Public(),
		Kind:      out.Kind,
		Content:   out.Content,
		Tags:      out.Tags,
		CreatedAt: out.CreatedAt,
	}
	id, err := hex.DecodeString(out.ID)
	if err != nil || len(id) != len(ev.ID) {
		t.Fatalf("bad id: %v", err)
	}
	copy(ev.ID[:], id)
	sig, err := hex.DecodeString(out.Sig)
	if err != nil || len(sig) != len(ev.Sig) {
		t.Fatalf("bad sig: %v", err)
	}
	copy(ev.Sig[:], sig)
	if !ev.CheckID() || !ev.VerifySignature() {
		t.Fatalf("dev-signed event is invalid: %+v", ev)
	}

	// NIP-44 round-trips between the fake signer's secret and a peer.
	peer := nostr.Generate()
	enc, err := app.DevNip44Encrypt(ctx, &pb.DevNip44EncryptRequest{
		Secret:    sk.Hex(),
		Recipient: peer.Public().Hex(),
		Plaintext: "top secret",
	})
	if err != nil {
		t.Fatalf("DevNip44Encrypt: %v", err)
	}
	dec, err := app.DevNip44Decrypt(ctx, &pb.DevNip44DecryptRequest{
		Secret:     peer.Hex(),
		Sender:     sk.Public().Hex(),
		Ciphertext: enc.Ciphertext,
	})
	if err != nil {
		t.Fatalf("DevNip44Decrypt: %v", err)
	}
	if dec.Plaintext != "top secret" {
		t.Fatalf("plaintext = %q, want %q", dec.Plaintext, "top secret")
	}
}
