package rpc

import (
	"context"
	"testing"

	"github.com/nosuta/nostr"
)

// TestPoolAuthSignerSignsWithActiveAccount covers AUTH_TODO: the relay pool's
// NIP-42 AUTH signer signs the challenge as the active account.
func TestPoolAuthSignerSignsWithActiveAccount(t *testing.T) {
	resetState(t)
	sk := nostr.Generate()
	state.secrets[sk.Public()] = sk
	state.active = sk.Public()

	cfg := state.poolAuthConfigLocked()
	if cfg.AuthRequiredHandler == nil {
		t.Fatal("pool AUTH signer missing")
	}
	ev := nostr.Event{
		Kind:      nostr.KindClientAuthentication,
		CreatedAt: 1,
		Tags:      nostr.Tags{{"challenge", "test-challenge"}},
	}
	if err := cfg.AuthRequiredHandler(context.Background(), &ev); err != nil {
		t.Fatalf("sign AUTH: %v", err)
	}
	if ev.PubKey != sk.Public() || !ev.VerifySignature() {
		t.Fatalf("AUTH signed by %s, want %s", ev.PubKey.Hex(), sk.Public().Hex())
	}
}

// TestRefreshAuthSignerSelectsActiveAccount covers the account switch: the AUTH
// signer follows the active account, so an external (NIP-07) account signs
// through the extension without rebuilding the pool.
func TestRefreshAuthSignerSelectsActiveAccount(t *testing.T) {
	resetState(t)
	local := nostr.Generate()
	external := nostr.Generate().Public()
	state.secrets[local.Public()] = local
	state.externals[external] = struct{}{}

	state.active = local.Public()
	state.refreshAuthSignerLocked()
	if _, ok := state.authSigner.(localAuthSigner); !ok {
		t.Fatalf("active local signer = %T, want localAuthSigner", state.authSigner)
	}

	state.active = external
	state.refreshAuthSignerLocked()
	keyer, ok := state.authSigner.(nip07Keyer)
	if !ok || keyer.pub != external {
		t.Fatalf("active external signer = %#v, want nip07Keyer{%s}", state.authSigner, external.Hex())
	}
}
