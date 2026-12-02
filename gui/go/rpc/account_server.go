package rpc

import (
	"context"
	"fmt"
	"strings"

	pb "github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip19"
)

// AccountServer implements AccountRPCHandler. It manages the local keyring.
// Secret keys stay on the Go side: only public keys cross the RPC boundary.
type AccountServer struct{}

// GenerateIdentity mints a new key in-process and returns its public key.
func (s *AccountServer) GenerateIdentity(ctx context.Context, _ *pb.GenerateIdentityRequest) (*pb.IdentityResponse, error) {
	pk, err := state.addAccount(ctx, nostr.Generate())
	if err != nil {
		return nil, err
	}
	return &pb.IdentityResponse{Pubkey: pk.Hex()}, nil
}

// ImportSecret registers an existing secret (hex or nsec) and returns its
// public key; the secret is never echoed back.
func (s *AccountServer) ImportSecret(ctx context.Context, req *pb.ImportSecretRequest) (*pb.IdentityResponse, error) {
	sk, err := parseSecret(req.Secret)
	if err != nil {
		return nil, err
	}
	pk, err := state.addAccount(ctx, sk)
	if err != nil {
		return nil, err
	}
	return &pb.IdentityResponse{Pubkey: pk.Hex()}, nil
}

// LoginNip07 registers a web-only account backed by a NIP-07 extension. Only
// the public key crosses the boundary; signatures are fetched later through
// Nip07ReverseService.
func (s *AccountServer) LoginNip07(ctx context.Context, req *pb.LoginNip07Request) (*pb.IdentityResponse, error) {
	pk, err := nostr.PubKeyFromHex(strings.TrimSpace(req.Pubkey))
	if err != nil {
		return nil, fmt.Errorf("account: invalid pubkey: %w", err)
	}
	if _, err := state.loginExternal(ctx, pk); err != nil {
		return nil, err
	}
	return &pb.IdentityResponse{Pubkey: pk.Hex()}, nil
}

// LoginBunker registers a NIP-46 remote-signer account from a bunker:// URI.
// The engine connects to the signer over its relays and registers the account
// it controls; the account secret never crosses the boundary.
func (s *AccountServer) LoginBunker(ctx context.Context, req *pb.LoginBunkerRequest) (*pb.IdentityResponse, error) {
	uri := strings.TrimSpace(req.Uri)
	if uri == "" {
		return nil, fmt.Errorf("account: empty bunker URI")
	}
	pk, err := state.loginBunker(ctx, uri)
	if err != nil {
		return nil, err
	}
	return &pb.IdentityResponse{Pubkey: pk.Hex()}, nil
}

// ListAccounts returns the local public keys and the active one.
func (s *AccountServer) ListAccounts(_ context.Context, _ *pb.ListAccountsRequest) (*pb.ListAccountsResponse, error) {
	accounts, active := state.listAccounts()
	return &pb.ListAccountsResponse{Accounts: accounts, ActiveAccount: active}, nil
}

// SelectAccount makes pubkey the active account for later operations.
func (s *AccountServer) SelectAccount(ctx context.Context, req *pb.SelectAccountRequest) (*pb.SelectAccountResponse, error) {
	if err := state.selectAccount(ctx, req.Pubkey); err != nil {
		return nil, err
	}
	return &pb.SelectAccountResponse{}, nil
}

// ExportSecret returns an nsec for a local account. It is the only RPC that
// hands a secret to the frontend; the UI must gate it behind an explicit,
// user-confirmed backup warning. External (NIP-07) accounts have no secret.
func (s *AccountServer) ExportSecret(_ context.Context, req *pb.ExportSecretRequest) (*pb.ExportSecretResponse, error) {
	sk, err := state.exportSecret(req.Pubkey)
	if err != nil {
		return nil, err
	}
	return &pb.ExportSecretResponse{Nsec: nip19.EncodeNsec(sk)}, nil
}

// EncodeNpub renders a public key as an npub. It works for external (NIP-07)
// accounts too: only the public key is involved, never a secret. The UI uses it
// for "share your profile".
func (s *AccountServer) EncodeNpub(_ context.Context, req *pb.EncodeNpubRequest) (*pb.EncodeNpubResponse, error) {
	pk, err := nostr.PubKeyFromHex(strings.TrimSpace(req.Pubkey))
	if err != nil {
		return nil, fmt.Errorf("account: invalid pubkey: %w", err)
	}
	return &pb.EncodeNpubResponse{Npub: nip19.EncodeNpub(pk)}, nil
}

// DeleteAccount removes a local key or external account, retires its community
// memberships with Community List tombstones, and returns the remaining
// accounts.
func (s *AccountServer) DeleteAccount(ctx context.Context, req *pb.DeleteAccountRequest) (*pb.DeleteAccountResponse, error) {
	accounts, active, err := state.deleteAccount(ctx, req.Pubkey)
	if err != nil {
		return nil, err
	}
	return &pb.DeleteAccountResponse{Accounts: accounts, ActiveAccount: active}, nil
}

// LogoutAccount signs an account out of this device without retiring its
// community memberships, leaving its local community data in the store so a
// later login with the same key restores it, and returns the remaining accounts.
func (s *AccountServer) LogoutAccount(ctx context.Context, req *pb.LogoutAccountRequest) (*pb.LogoutAccountResponse, error) {
	accounts, active, err := state.logoutAccount(ctx, req.Pubkey)
	if err != nil {
		return nil, err
	}
	return &pb.LogoutAccountResponse{Accounts: accounts, ActiveAccount: active}, nil
}

// parseSecret accepts a 64-char hex secret or an nsec bech32 string.
func parseSecret(secret string) (nostr.SecretKey, error) {
	s := strings.TrimSpace(secret)
	if s == "" {
		return nostr.SecretKey{}, fmt.Errorf("account: empty secret")
	}
	if strings.HasPrefix(s, "nsec") {
		_, value, err := nip19.Decode(s)
		if err != nil {
			return nostr.SecretKey{}, fmt.Errorf("account: invalid nsec: %w", err)
		}
		sk, ok := value.(nostr.SecretKey)
		if !ok {
			return nostr.SecretKey{}, fmt.Errorf("account: not an nsec")
		}
		return sk, nil
	}
	s = strings.TrimPrefix(s, "0x")
	// Require the full 64-char form. nostr.SecretKeyFromHex zero-pads anything
	// shorter, so without this check a short hex-like string ("cafe") would be
	// accepted as a real key and silently log the user in with a garbage
	// identity.
	if len(s) != 64 {
		return nostr.SecretKey{}, fmt.Errorf("account: secret must be 64-char hex or an nsec")
	}
	sk, err := nostr.SecretKeyFromHex(s)
	if err != nil {
		return nostr.SecretKey{}, fmt.Errorf("account: invalid secret: %w", err)
	}
	return sk, nil
}
