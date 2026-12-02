package rpc

import (
	"context"
	"strings"
	"time"

	"github.com/nosuta/concord-go/client"
	"github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/nostr"
)

// profileFetchTimeout bounds a profile lookup so a slow relay cannot stall the
// members list or timeline. The engine may make two relay hops (the requested
// relays, then each author's outbox), so it is generous.
const profileFetchTimeout = 12 * time.Second

// profilePublishTimeout bounds a profile edit: a bounded best-effort read of
// the current kind-0 event plus one publish across the account's relays.
const profilePublishTimeout = 20 * time.Second

// ProfileServer implements ProfileRPCHandler. It resolves and publishes kind-0
// metadata through client.Client; no protocol logic lives here.
type ProfileServer struct{}

// GetProfiles returns the kind-0 metadata the engine could find for pubkeys.
// Authors without metadata are omitted, so the UI falls back to a short key.
// When community is set, the community's relays are queried; otherwise the
// configured relays are used.
func (s *ProfileServer) GetProfiles(ctx context.Context, req *pb.GetProfilesRequest) (*pb.GetProfilesResponse, error) {
	pubkeys := make([]nostr.PubKey, 0, len(req.Pubkeys))
	for _, hexKey := range req.Pubkeys {
		pk, err := nostr.PubKeyFromHex(strings.TrimSpace(hexKey))
		if err != nil {
			continue
		}
		pubkeys = append(pubkeys, pk)
	}
	if len(pubkeys) == 0 {
		return &pb.GetProfilesResponse{}, nil
	}

	fetchCtx, cancel := context.WithTimeout(ctx, profileFetchTimeout)
	defer cancel()

	var (
		profiles []client.Profile
		err      error
	)
	if req.Community != "" {
		_, session, serr := state.session(ctx, req.Community)
		if serr != nil {
			return nil, serr
		}
		profiles, err = session.FetchProfiles(fetchCtx, pubkeys)
	} else {
		engine, _, _, eerr := state.engineSnapshot(ctx, "")
		if eerr != nil {
			return nil, eerr
		}
		profiles, err = engine.FetchProfiles(fetchCtx, pubkeys)
	}
	if err != nil {
		return nil, err
	}

	out := make([]*pb.ProfileInfo, 0, len(profiles))
	for _, profile := range profiles {
		out = append(out, profileToProto(profile))
	}
	return &pb.GetProfilesResponse{Profiles: out}, nil
}

// PublishProfile republishes the account's kind-0 metadata from the request and
// returns the profile the engine cached, so the UI can repaint without another
// lookup. Empty fields clear their key; keys the engine does not model are
// preserved. Works for local, NIP-46, and NIP-07 accounts because the engine
// signs through the account's keyer.
func (s *ProfileServer) PublishProfile(ctx context.Context, req *pb.PublishProfileRequest) (*pb.PublishProfileResponse, error) {
	engine, account, _, err := state.engineSnapshot(ctx, req.Account)
	if err != nil {
		return nil, err
	}
	publishCtx, cancel := context.WithTimeout(ctx, profilePublishTimeout)
	defer cancel()

	profile, err := engine.PublishProfile(publishCtx, account, client.ProfileDraft{
		Name:        req.Name,
		DisplayName: req.DisplayName,
		About:       req.About,
		Picture:     req.Picture,
		NIP05:       req.Nip05,
		Bot:         req.Bot,
	}, engine.Now())
	if err != nil {
		return nil, err
	}
	return &pb.PublishProfileResponse{Profile: profileToProto(profile)}, nil
}

// profileToProto maps an engine profile onto the RPC shape shared by the lookup
// and publish responses.
func profileToProto(profile client.Profile) *pb.ProfileInfo {
	return &pb.ProfileInfo{
		Pubkey:      profile.PubKey.Hex(),
		Name:        profile.Name,
		DisplayName: profile.DisplayName,
		About:       profile.About,
		Picture:     profile.Picture,
		Nip05:       profile.NIP05,
		UpdatedAt:   uint64(profile.UpdatedAt),
		Bot:         profile.Bot,
	}
}
