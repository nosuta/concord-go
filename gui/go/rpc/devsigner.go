package rpc

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip44"

	pb "github.com/nosuta/concord-go/gui/pb"
)

// devSignerEnabled gates the test-only NIP-07 fake declared in app.proto. It is
// off until the integration harness calls EnableDevSigner, so these methods are
// inert in production and the app never calls them.
var devSignerEnabled atomic.Bool

// EnableDevSigner turns on the test-only NIP-07 fake. It lets the headless
// integration tests install a `window.nostr` backed by the CONCORD_SECRET, so
// the NIP-07 code path (external account, reverse calls, per-wrap NIP-44) runs
// without a browser extension. The app must not call it.
func (s *AppServer) EnableDevSigner(_ context.Context, _ *pb.EnableDevSignerRequest) (*pb.EnableDevSignerResponse, error) {
	devSignerEnabled.Store(true)
	return &pb.EnableDevSignerResponse{}, nil
}

// devSecret returns the secret for a dev-signer call, refusing while the fake
// is disabled so the RPC cannot be used accidentally.
func devSecret(secret string) (nostr.SecretKey, error) {
	if !devSignerEnabled.Load() {
		return nostr.SecretKey{}, errors.New("devsigner: not enabled")
	}
	sk, err := nostr.SecretKeyFromHex(secret)
	if err != nil {
		return nostr.SecretKey{}, fmt.Errorf("devsigner: invalid secret: %w", err)
	}
	return sk, nil
}

// DevGetPublicKey returns the x-only public key for a secret (test-only).
func (s *AppServer) DevGetPublicKey(_ context.Context, req *pb.DevGetPublicKeyRequest) (*pb.DevGetPublicKeyResponse, error) {
	sk, err := devSecret(req.Secret)
	if err != nil {
		return nil, err
	}
	return &pb.DevGetPublicKeyResponse{Pubkey: sk.Public().Hex()}, nil
}

// DevSignEvent signs a NIP-07 signable event JSON (kind/content/tags/
// created_at) with the secret and returns NIP-01 signed event JSON. It reuses
// the same shapes nip07Keyer parses, so the fake extension behaves like a real
// one (test-only).
func (s *AppServer) DevSignEvent(_ context.Context, req *pb.DevSignEventRequest) (*pb.DevSignEventResponse, error) {
	sk, err := devSecret(req.Secret)
	if err != nil {
		return nil, err
	}
	var signable nip07Signable
	if err := json.Unmarshal([]byte(req.Event), &signable); err != nil {
		return nil, fmt.Errorf("devsigner: decode event: %w", err)
	}
	ev := nostr.Event{
		Kind:      signable.Kind,
		Content:   signable.Content,
		Tags:      signable.Tags,
		CreatedAt: signable.CreatedAt,
	}
	if err := ev.Sign(sk); err != nil {
		return nil, fmt.Errorf("devsigner: sign: %w", err)
	}
	out, err := json.Marshal(nip07Signed{
		ID:        ev.ID.Hex(),
		PubKey:    ev.PubKey.Hex(),
		CreatedAt: ev.CreatedAt,
		Kind:      ev.Kind,
		Tags:      ev.Tags,
		Content:   ev.Content,
		Sig:       hex.EncodeToString(ev.Sig[:]),
	})
	if err != nil {
		return nil, fmt.Errorf("devsigner: encode signed: %w", err)
	}
	return &pb.DevSignEventResponse{Event: string(out)}, nil
}

// DevNip44Encrypt performs NIP-44 encryption with the secret (test-only). It
// uses the same nip44 package as the engine, so the fake extension's output is
// byte-compatible with a real one.
func (s *AppServer) DevNip44Encrypt(_ context.Context, req *pb.DevNip44EncryptRequest) (*pb.DevNip44EncryptResponse, error) {
	sk, err := devSecret(req.Secret)
	if err != nil {
		return nil, err
	}
	recipient, err := nostr.PubKeyFromHex(req.Recipient)
	if err != nil {
		return nil, fmt.Errorf("devsigner: recipient: %w", err)
	}
	convKey, err := nip44.GenerateConversationKey(recipient, sk)
	if err != nil {
		return nil, fmt.Errorf("devsigner: conversation key: %w", err)
	}
	ciphertext, err := nip44.Encrypt(req.Plaintext, convKey)
	if err != nil {
		return nil, fmt.Errorf("devsigner: encrypt: %w", err)
	}
	return &pb.DevNip44EncryptResponse{Ciphertext: ciphertext}, nil
}

// DevNip44Decrypt performs NIP-44 decryption with the secret (test-only).
func (s *AppServer) DevNip44Decrypt(_ context.Context, req *pb.DevNip44DecryptRequest) (*pb.DevNip44DecryptResponse, error) {
	sk, err := devSecret(req.Secret)
	if err != nil {
		return nil, err
	}
	sender, err := nostr.PubKeyFromHex(req.Sender)
	if err != nil {
		return nil, fmt.Errorf("devsigner: sender: %w", err)
	}
	convKey, err := nip44.GenerateConversationKey(sender, sk)
	if err != nil {
		return nil, fmt.Errorf("devsigner: conversation key: %w", err)
	}
	plaintext, err := nip44.Decrypt(req.Ciphertext, convKey)
	if err != nil {
		return nil, fmt.Errorf("devsigner: decrypt: %w", err)
	}
	return &pb.DevNip44DecryptResponse{Plaintext: plaintext}, nil
}
