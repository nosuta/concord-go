package rpc

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nosuta/concord-go/client"
	"github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip19"
)

// InviteServer implements InviteRPCHandler. Created link signers are retained
// in Go memory keyed by their pubkey, so Revoke never needs the secret.
type InviteServer struct{}

// Create mints an invite link and returns the shareable form.
func (s *InviteServer) Create(ctx context.Context, req *pb.CreateInviteRequest) (*pb.CreateInviteResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	invite, err := session.CreateInvite(ctx, client.InviteOptions{
		Label:     req.Label,
		ExpiresAt: req.ExpiresAt,
	}, engine.Now())
	if err != nil {
		return nil, err
	}
	state.rememberInvite(invite.LinkSigner.Public(), invite.LinkSigner)
	return &pb.CreateInviteResponse{
		Link:     invite.Locator + "#" + invite.Fragment,
		Locator:  invite.Locator,
		Fragment: invite.Fragment,
		Signer:   invite.LinkSigner.Public().Hex(),
	}, nil
}

// Revoke publishes the tombstone for a previously created link.
func (s *InviteServer) Revoke(ctx context.Context, req *pb.RevokeInviteRequest) (*pb.RevokeInviteResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	signer, ok := state.lookupInvite(req.Signer)
	if !ok {
		return nil, errors.New("invite: unknown signer (create the link in this session)")
	}
	if err := session.RevokeInvite(ctx, signer, engine.Now()); err != nil {
		return nil, err
	}
	state.forgetInvite(req.Signer)
	return &pb.RevokeInviteResponse{}, nil
}

// SendDirect giftwraps the invite bundle straight to a known recipient as a
// CORD-05 §6 Direct Invite.
func (s *InviteServer) SendDirect(ctx context.Context, req *pb.SendDirectInviteRequest) (*pb.SendDirectInviteResponse, error) {
	recipient, err := parseRecipient(req.GetRecipient())
	if err != nil {
		return nil, err
	}
	engine, session, err := state.session(ctx, req.GetCommunity())
	if err != nil {
		return nil, err
	}
	if err := session.SendDirectInvite(ctx, recipient, client.InviteOptions{
		Label:     req.GetLabel(),
		ExpiresAt: req.GetExpiresAt(),
	}, engine.Now()); err != nil {
		return nil, err
	}
	return &pb.SendDirectInviteResponse{}, nil
}

// parseRecipient accepts an npub/nprofile code or a 64-hex pubkey.
func parseRecipient(raw string) (nostr.PubKey, error) {
	raw = strings.TrimSpace(raw)
	if pk, err := nostr.PubKeyFromHex(raw); err == nil {
		return pk, nil
	}
	prefix, data, err := nip19.Decode(raw)
	if err != nil {
		return nostr.PubKey{}, fmt.Errorf("concord gui: invalid recipient: %q", raw)
	}
	switch prefix {
	case "npub":
		if pk, ok := data.(nostr.PubKey); ok {
			return pk, nil
		}
	case "nprofile":
		if pointer, ok := data.(nostr.ProfilePointer); ok {
			return pointer.PublicKey, nil
		}
	}
	return nostr.PubKey{}, fmt.Errorf("concord gui: invalid recipient: %q", raw)
}

func (a *app) rememberInvite(signer nostr.PubKey, sk nostr.SecretKey) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.invites == nil {
		a.invites = map[string]nostr.SecretKey{}
	}
	a.invites[signer.Hex()] = sk
}

func (a *app) lookupInvite(signerHex string) (nostr.SecretKey, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	sk, ok := a.invites[signerHex]
	return sk, ok
}

func (a *app) forgetInvite(signerHex string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.invites, signerHex)
}
