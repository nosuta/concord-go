package rpc

import (
	"context"
	"encoding/hex"

	"github.com/nosuta/concord-go/client"
	"github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/concord-go/pkg/voice"
	godashpb "github.com/nosuta/godash/v2/pb"
	"github.com/nosuta/godash/v2/rpc"
	"github.com/nosuta/nostr"
)

// VoiceServer implements VoiceRPCHandler. It exposes CORD-07 derivation,
// presence and moderation directives; media and WebRTC live in Flutter.
type VoiceServer struct{}

// Directive publishes one CORD-07 §7 moderation directive. The engine
// enforces the permission and rank rules before accepting it.
func (s *VoiceServer) Directive(ctx context.Context, req *pb.DirectiveRequest) (*pb.DirectiveResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	target, err := nostr.PubKeyFromHex(req.Target)
	if err != nil {
		return nil, err
	}
	var to *[32]byte
	if req.To != "" {
		id, err := parseHex32(req.To)
		if err != nil {
			return nil, err
		}
		to = &id
	}
	if _, err := session.SendDirective(ctx, channelID, target, req.Verb, to, engine.Now()); err != nil {
		return nil, err
	}
	return &pb.DirectiveResponse{}, nil
}

// DirectiveState reports the standing orders on a target in a call.
func (s *VoiceServer) DirectiveState(ctx context.Context, req *pb.DirectiveStateRequest) (*pb.DirectiveStateResponse, error) {
	_, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	target, err := nostr.PubKeyFromHex(req.Target)
	if err != nil {
		return nil, err
	}
	muted, deafened, moveTo, disconnect := session.DirectiveState(channelID, target)
	out := &pb.DirectiveStateResponse{
		Muted: muted, Deafened: deafened, Disconnect: disconnect,
	}
	if moveTo != nil {
		out.MoveTo = hex.EncodeToString(moveTo[:])
	}
	return out, nil
}

// CanModerate reports whether the active account may apply a directive bit to
// a target. It is a UI affordance; SendDirective re-checks the engine rules.
func (s *VoiceServer) CanModerate(ctx context.Context, req *pb.CanModerateRequest) (*pb.CanModerateResponse, error) {
	_, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	target, err := nostr.PubKeyFromHex(req.Target)
	if err != nil {
		return nil, err
	}
	return &pb.CanModerateResponse{
		Allowed: session.CanModerate(session.Account(), target, req.Bit),
	}, nil
}

// RoomName returns the SFU room a channel's call lives in.
func (s *VoiceServer) RoomName(ctx context.Context, req *pb.RoomNameRequest) (*pb.RoomNameResponse, error) {
	_, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	room, err := session.VoiceRoom(channelID)
	if err != nil {
		return nil, err
	}
	return &pb.RoomNameResponse{Room: room}, nil
}

// SenderKey derives the per-identity E2EE frame key for a publisher. The media
// root stays inside the engine; only this per-identity key is returned.
func (s *VoiceServer) SenderKey(ctx context.Context, req *pb.SenderKeyRequest) (*pb.SenderKeyResponse, error) {
	_, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	key, err := session.SenderKey(channelID, req.Identity)
	if err != nil {
		return nil, err
	}
	return &pb.SenderKeyResponse{Key: key[:]}, nil
}

// Rendezvous resolves which broker the caller should converge on for a channel
// given its own preferred origin and the live presence hints (CORD-07 §5).
func (s *VoiceServer) Rendezvous(ctx context.Context, req *pb.RendezvousRequest) (*pb.RendezvousResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	convergence, err := session.CallRendezvous(channelID, req.Origin, engine.Now())
	if err != nil {
		return nil, err
	}
	return &pb.RendezvousResponse{Target: convergence.Target, Migrate: convergence.Migrate}, nil
}

// BrokerGrant signs a NIP-98 grant with the channel's voice key and returns
// the URL plus a ready-to-send Authorization header. The actual token fetch is
// left to the frontend so the secret never leaves the engine.
func (s *VoiceServer) BrokerGrant(ctx context.Context, req *pb.BrokerGrantRequest) (*pb.BrokerGrantResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	room, err := session.VoiceRoom(channelID)
	if err != nil {
		return nil, err
	}
	origin, err := voice.Origin(req.Broker)
	if err != nil {
		return nil, err
	}
	keys, err := session.VoiceKeys(channelID)
	if err != nil {
		return nil, err
	}
	url := origin + "/.well-known/concord/av/" + room
	grant, err := voice.GrantEvent(keys.Signer.SecretKey, url, "GET", nostr.Timestamp(engine.Now()/1000))
	if err != nil {
		return nil, err
	}
	return &pb.BrokerGrantResponse{
		Room:          room,
		Url:           url,
		Authorization: voice.AuthHeader(grant),
	}, nil
}

// JoinCall starts the presence heartbeat for a channel. Media is not handled
// here: the frontend connects to the SFU on its own and only presence flows
// through the engine.
func (s *VoiceServer) JoinCall(ctx context.Context, req *pb.JoinCallRequest) (*pb.JoinCallResponse, error) {
	_, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	if req.Identity == "" {
		return nil, voice.ErrIdentity
	}
	origin, err := voice.Origin(req.Broker)
	if err != nil {
		return nil, err
	}
	state.startCall(session, client.CallOptions{
		Channel:  channelID,
		Broker:   origin,
		Identity: req.Identity,
	})
	return &pb.JoinCallResponse{}, nil
}

// LeaveCall cancels the presence heartbeat for a channel and best-effort
// announces left.
func (s *VoiceServer) LeaveCall(ctx context.Context, req *pb.LeaveCallRequest) (*pb.LeaveCallResponse, error) {
	community, err := parseHex32(req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	if _, err := state.stopCall(ctx, community, channelID); err != nil {
		return nil, err
	}
	return &pb.LeaveCallResponse{}, nil
}

// Participants returns the fresh, verified call participants for a channel.
func (s *VoiceServer) Participants(ctx context.Context, req *pb.ParticipantsRequest) (*pb.ParticipantsResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	participants := session.CallParticipants(channelID, engine.Now())
	out := make([]*pb.Participant, 0, len(participants))
	for _, p := range participants {
		out = append(out, &pb.Participant{
			Author:    p.Author.Hex(),
			Identity:  p.Identity,
			Broker:    p.Broker,
			At:        uint64(p.At),
			Verified:  p.Verified,
			Transport: p.Transport, Endpoint: p.Endpoint, Relay: p.Relay,
			OtherTransport: p.OtherTransport,
		})
	}
	return &pb.ParticipantsResponse{Participants: out}, nil
}

// Presence streams the CORD-07 presence events of one channel until the Dart
// side cancels the stream.
func (s *VoiceServer) Presence(ctx context.Context, req *pb.PresenceRequest, ch chan<- *godashpb.Response) error {
	state.mu.Lock()
	engine := state.engine
	state.mu.Unlock()
	if engine == nil {
		<-ctx.Done()
		return ctx.Err()
	}
	community, err := parseHex32(req.Community)
	if err != nil {
		return err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return err
	}

	sub := engine.Subscribe()
	defer sub.Close()
	gate := rpc.FlowFromContext(ctx)

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev, ok := <-sub.Events():
			if !ok {
				return nil
			}
			presence, ok := ev.(client.PresenceEvent)
			if !ok || presence.Community != community || presence.Channel != channelID {
				continue
			}
			message := eventToProto(ev)
			if message == nil {
				continue
			}
			if gate != nil {
				if err := gate.Acquire(ctx); err != nil {
					return err
				}
			}
			select {
			case ch <- &godashpb.Response{
				Responses: &godashpb.Response_RpcResponse{
					RpcResponse: &godashpb.RpcResponse{
						Payload: godashpb.MarshalHelper(message),
					},
				},
			}:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}
