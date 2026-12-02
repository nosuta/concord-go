package rpc

import (
	"context"
	"fmt"

	"github.com/nosuta/concord-go/client"
	pb "github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// DmServer implements DmRPCHandler. It is a thin adapter over the engine's
// account-level NIP-17 facade; all protocol logic stays in client.
type DmServer struct{}

// ListConversations returns the account's DM conversations, newest first.
func (s *DmServer) ListConversations(ctx context.Context, req *pb.ListDmConversationsRequest) (*pb.ListDmConversationsResponse, error) {
	engine, account, _, err := state.engineSnapshot(ctx, req.GetAccount())
	if err != nil {
		return nil, err
	}
	threads, err := engine.DmConversations(ctx, account)
	if err != nil {
		return nil, err
	}
	out := make([]*pb.DmConversation, 0, len(threads))
	for _, t := range threads {
		out = append(out, &pb.DmConversation{
			Peer:     t.Peer.Hex(),
			LastAt:   uint64(t.LastAt),
			LastText: t.LastText,
			Unread:   t.Unread,
			Muted:    t.Muted,
			Request:  t.Request,
			Blocked:  t.Blocked,
		})
	}
	return &pb.ListDmConversationsResponse{Conversations: out}, nil
}

// ListMessages returns a page of the account's conversation with peer.
func (s *DmServer) ListMessages(ctx context.Context, req *pb.ListDmMessagesRequest) (*pb.ListDmMessagesResponse, error) {
	peer, err := dmPeer(req.GetPeer())
	if err != nil {
		return nil, err
	}
	engine, account, _, err := state.engineSnapshot(ctx, req.GetAccount())
	if err != nil {
		return nil, err
	}
	msgs, more, err := engine.DmMessages(ctx, account, peer, wire.Millis(req.GetBefore()), int(req.GetLimit()))
	if err != nil {
		return nil, err
	}
	out := make([]*pb.DmMessage, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, dmMessageProto(m))
	}
	return &pb.ListDmMessagesResponse{Messages: out, More: more}, nil
}

// Send seals and publishes a direct message to peer. A message that was stored
// locally but not delivered is returned with a warning rather than an error, so
// the UI can show it as pending.
func (s *DmServer) Send(ctx context.Context, req *pb.SendDmRequest) (*pb.SendDmResponse, error) {
	peer, err := dmPeer(req.GetPeer())
	if err != nil {
		return nil, err
	}
	engine, account, _, err := state.engineSnapshot(ctx, req.GetAccount())
	if err != nil {
		return nil, err
	}
	msg, sendErr := engine.SendDm(ctx, account, peer, req.GetText(), 0)
	if sendErr != nil {
		if msg.ID == (nostr.ID{}) {
			return nil, sendErr
		}
		return &pb.SendDmResponse{Message: dmMessageProto(msg), Warning: sendErr.Error()}, nil
	}
	return &pb.SendDmResponse{Message: dmMessageProto(msg)}, nil
}

// MarkRead advances the account's read marker for peer.
func (s *DmServer) MarkRead(ctx context.Context, req *pb.MarkDmReadRequest) (*pb.MarkDmReadResponse, error) {
	peer, err := dmPeer(req.GetPeer())
	if err != nil {
		return nil, err
	}
	engine, account, _, err := state.engineSnapshot(ctx, req.GetAccount())
	if err != nil {
		return nil, err
	}
	if err := engine.MarkDmRead(ctx, account, peer, wire.Millis(req.GetAt())); err != nil {
		return nil, err
	}
	return &pb.MarkDmReadResponse{}, nil
}

// SetMuted mutes or unmutes a conversation.
func (s *DmServer) SetMuted(ctx context.Context, req *pb.SetDmMutedRequest) (*pb.SetDmMutedResponse, error) {
	peer, err := dmPeer(req.GetPeer())
	if err != nil {
		return nil, err
	}
	engine, account, _, err := state.engineSnapshot(ctx, req.GetAccount())
	if err != nil {
		return nil, err
	}
	if err := engine.SetDmMuted(ctx, account, peer, req.GetMuted()); err != nil {
		return nil, err
	}
	return &pb.SetDmMutedResponse{}, nil
}

// Block blocks or unblocks a peer.
func (s *DmServer) Block(ctx context.Context, req *pb.BlockDmRequest) (*pb.BlockDmResponse, error) {
	peer, err := dmPeer(req.GetPeer())
	if err != nil {
		return nil, err
	}
	engine, account, _, err := state.engineSnapshot(ctx, req.GetAccount())
	if err != nil {
		return nil, err
	}
	if err := engine.BlockDm(ctx, account, peer, req.GetBlocked()); err != nil {
		return nil, err
	}
	return &pb.BlockDmResponse{}, nil
}

func dmPeer(hexKey string) (nostr.PubKey, error) {
	pk, err := nostr.PubKeyFromHex(hexKey)
	if err != nil || pk == nostr.ZeroPK {
		return nostr.PubKey{}, fmt.Errorf("concord gui: invalid DM peer: %q", hexKey)
	}
	return pk, nil
}

func dmMessageProto(m client.DmMessage) *pb.DmMessage {
	return &pb.DmMessage{
		Id:       m.ID.Hex(),
		Peer:     m.Peer.Hex(),
		Author:   m.Author.Hex(),
		Content:  m.Content,
		At:       uint64(m.At),
		Outgoing: m.Outgoing,
	}
}
