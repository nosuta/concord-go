package rpc

import (
	"context"
	"encoding/hex"

	"github.com/nosuta/concord-go/client"
	"github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/nostr"
)

// PinsServer implements PinsRPCHandler (CORD-04 §7). It is a thin layer over
// client.Session's Pin List accessors.
type PinsServer struct{}

// List returns a channel's verified pinned messages. A Pin List that cannot be
// read is advisory: it yields an empty list rather than an RPC error.
func (s *PinsServer) List(ctx context.Context, req *pb.ListPinsRequest) (*pb.ListPinsResponse, error) {
	_, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	pinned, err := session.Pins(ctx, channelID)
	if err != nil {
		return &pb.ListPinsResponse{}, nil
	}
	return &pb.ListPinsResponse{Messages: pinsToProto(pinned)}, nil
}

// pinsToProto maps verified pinned messages to their wire view, shared by
// PinsService.List and the composite ChannelService.Open (RPC_TODO R3).
func pinsToProto(pinned []client.PinnedMessage) []*pb.PinnedMessage {
	out := make([]*pb.PinnedMessage, 0, len(pinned))
	for _, message := range pinned {
		out = append(out, &pb.PinnedMessage{
			Id:        message.ID.Hex(),
			Community: hex.EncodeToString(message.Community[:]),
			Channel:   hex.EncodeToString(message.Channel[:]),
			Author:    message.Author.Hex(),
			Content:   message.Content,
			At:        uint64(message.At),
			Edited:    message.Edited,
			Emojis:    emojisToProto(message.Emojis),
		})
	}
	return out
}

// Pin adds a stored message to the channel's Pin List.
func (s *PinsServer) Pin(ctx context.Context, req *pb.PinMessageRequest) (*pb.PinMessageResponse, error) {
	_, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	messageID, err := parseHex32(req.Message)
	if err != nil {
		return nil, err
	}
	if err := session.PinMessage(ctx, channelID, nostr.ID(messageID)); err != nil {
		return nil, err
	}
	return &pb.PinMessageResponse{}, nil
}

// Unpin removes a message from the channel's Pin List.
func (s *PinsServer) Unpin(ctx context.Context, req *pb.UnpinMessageRequest) (*pb.UnpinMessageResponse, error) {
	_, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	messageID, err := parseHex32(req.Message)
	if err != nil {
		return nil, err
	}
	if err := session.UnpinMessage(ctx, channelID, nostr.ID(messageID)); err != nil {
		return nil, err
	}
	return &pb.UnpinMessageResponse{}, nil
}
