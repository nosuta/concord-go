package rpc

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nosuta/nostr"

	pb "github.com/nosuta/concord-go/gui/pb"
)

// nip07Keyer adapts a browser NIP-07 extension to nostr.Signer. The secret
// never leaves the extension: every signature is a reverse call to Dart,
// which invokes window.nostr.signEvent.
type nip07Keyer struct{ pub nostr.PubKey }

// GetPublicKey returns the key the extension reported at login; it is cached
// so startup never has to prompt the extension.
func (k nip07Keyer) GetPublicKey(context.Context) (nostr.PubKey, error) {
	return k.pub, nil
}

// nip07Signable is the event shape NIP-07's signEvent expects.
type nip07Signable struct {
	Kind      nostr.Kind      `json:"kind"`
	Content   string          `json:"content"`
	Tags      nostr.Tags      `json:"tags"`
	CreatedAt nostr.Timestamp `json:"created_at"`
}

// nip07Signed is the NIP-01 event JSON the extension returns.
type nip07Signed struct {
	ID        string          `json:"id"`
	PubKey    string          `json:"pubkey"`
	CreatedAt nostr.Timestamp `json:"created_at"`
	Kind      nostr.Kind      `json:"kind"`
	Tags      nostr.Tags      `json:"tags"`
	Content   string          `json:"content"`
	Sig       string          `json:"sig"`
}

// SignEvent asks the extension to sign ev and installs the returned id,
// pubkey, and signature. The result is re-verified so a misbehaving extension
// cannot inject an event under another identity.
func (k nip07Keyer) SignEvent(ctx context.Context, ev *nostr.Event) error {
	payload, err := json.Marshal(nip07Signable{
		Kind:      ev.Kind,
		Content:   ev.Content,
		Tags:      ev.Tags,
		CreatedAt: ev.CreatedAt,
	})
	if err != nil {
		return fmt.Errorf("nip07: encode event: %w", err)
	}
	resp, err := pb.Nip07ReverseRPCSignEvent(ctx, &pb.SignEventRequest{Event: string(payload)})
	if err != nil {
		return fmt.Errorf("nip07: sign: %w", err)
	}
	var signed nip07Signed
	if err := json.Unmarshal([]byte(resp.Event), &signed); err != nil {
		return fmt.Errorf("nip07: decode signed event: %w", err)
	}
	pub, err := nostr.PubKeyFromHex(signed.PubKey)
	if err != nil {
		return fmt.Errorf("nip07: invalid pubkey: %w", err)
	}
	if pub != k.pub {
		return errors.New("nip07: extension signed with a different key")
	}
	id, err := hex.DecodeString(signed.ID)
	if err != nil || len(id) != len(ev.ID) {
		return errors.New("nip07: invalid event id")
	}
	sig, err := hex.DecodeString(signed.Sig)
	if err != nil || len(sig) != len(ev.Sig) {
		return errors.New("nip07: invalid event signature")
	}
	ev.PubKey = pub
	ev.Kind = signed.Kind
	ev.Content = signed.Content
	ev.Tags = signed.Tags
	ev.CreatedAt = signed.CreatedAt
	copy(ev.ID[:], id)
	copy(ev.Sig[:], sig)
	if !ev.CheckID() || !ev.VerifySignature() {
		return errors.New("nip07: extension returned an invalid signature")
	}
	return nil
}

// Encrypt performs NIP-44 through the extension (nip44.encrypt), which the
// self-encrypted Community List needs.
func (k nip07Keyer) Encrypt(ctx context.Context, plaintext string, recipient nostr.PubKey) (string, error) {
	resp, err := pb.Nip07ReverseRPCNip44Encrypt(ctx, &pb.Nip44EncryptRequest{
		Plaintext: plaintext,
		Recipient: recipient.Hex(),
	})
	if err != nil {
		return "", fmt.Errorf("nip07: encrypt: %w", err)
	}
	return resp.Ciphertext, nil
}

// Decrypt performs NIP-44 through the extension (nip44.decrypt).
func (k nip07Keyer) Decrypt(ctx context.Context, ciphertext string, sender nostr.PubKey) (string, error) {
	resp, err := pb.Nip07ReverseRPCNip44Decrypt(ctx, &pb.Nip44DecryptRequest{
		Ciphertext: ciphertext,
		Sender:     sender.Hex(),
	})
	if err != nil {
		return "", fmt.Errorf("nip07: decrypt: %w", err)
	}
	// The generated reverse handler answers a rejected Dart promise with an
	// empty response. Without this check the caller sees a successful decrypt
	// of an empty string and the Community List is silently discarded.
	if resp.Plaintext == "" {
		return "", errors.New("nip07: decrypt: extension returned no plaintext (nip44.decrypt missing, denied, or rejected)")
	}
	return resp.Plaintext, nil
}
