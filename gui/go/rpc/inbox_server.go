package rpc

import (
	"context"
	"encoding/hex"

	"github.com/nosuta/concord-go/client"
	pb "github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// InboxServer implements InboxRPCHandler: the account-level Inbox rows that
// are not direct messages (currently received invites).
type InboxServer struct{}

// ListInvites returns the account's aggregated received invites, newest first.
func (s *InboxServer) ListInvites(ctx context.Context, req *pb.ListInvitesRequest) (*pb.ListInvitesResponse, error) {
	engine, account, _, err := state.engineSnapshot(ctx, req.GetAccount())
	if err != nil {
		return nil, err
	}
	invites, err := engine.ReceivedInvites(ctx, account)
	if err != nil {
		return nil, err
	}
	out := make([]*pb.InboxInvite, 0, len(invites))
	for _, invite := range invites {
		from := ""
		if invite.From != (nostr.PubKey{}) {
			from = invite.From.Hex()
		}
		signer := ""
		if invite.Signer != (nostr.PubKey{}) {
			signer = invite.Signer.Hex()
		}
		out = append(out, &pb.InboxInvite{
			Id:      invite.ID,
			Kind:    invite.Kind,
			Link:    invite.Link,
			Signer:  signer,
			Relays:  invite.Relays,
			From:    from,
			At:      uint64(invite.At),
			Handled: invite.Handled,
		})
	}
	return &pb.ListInvitesResponse{Invites: out}, nil
}

// MarkInviteHandled records that the user opened or joined an invite.
func (s *InboxServer) MarkInviteHandled(ctx context.Context, req *pb.MarkInviteHandledRequest) (*pb.MarkInviteHandledResponse, error) {
	engine, account, _, err := state.engineSnapshot(ctx, req.GetAccount())
	if err != nil {
		return nil, err
	}
	if err := engine.MarkInviteHandled(ctx, account, req.GetLink(), req.GetHandled()); err != nil {
		return nil, err
	}
	return &pb.MarkInviteHandledResponse{}, nil
}

// JoinInvite joins a stored received invite by id: a link invite is resolved
// over the network, a Direct Invite uses its locally held bundle.
func (s *InboxServer) JoinInvite(ctx context.Context, req *pb.JoinInviteRequest) (*pb.JoinInviteResponse, error) {
	engine, account, _, err := state.engineSnapshot(ctx, req.GetAccount())
	if err != nil {
		return nil, err
	}
	if engine.Config().Pool == nil {
		return nil, client.ErrNoPool
	}
	session, err := engine.JoinReceivedInvite(ctx, account, req.GetId(), engine.Now())
	if err != nil {
		return nil, err
	}
	state.startSessionRun(session)
	publishCommunityList(engine, account)
	id := session.CommunityID()
	return &pb.JoinInviteResponse{Community: hex.EncodeToString(id[:])}, nil
}

// ListMentions returns the account's recent mentions across communities, newest
// first, plus the mentions read marker.
func (s *InboxServer) ListMentions(ctx context.Context, req *pb.ListMentionsRequest) (*pb.ListMentionsResponse, error) {
	engine, account, _, err := state.engineSnapshot(ctx, req.GetAccount())
	if err != nil {
		return nil, err
	}
	mentions, err := engine.Mentions(ctx, account, 0)
	if err != nil {
		return nil, err
	}
	readAt, err := engine.MentionsReadAt(ctx, account)
	if err != nil {
		return nil, err
	}
	out := make([]*pb.InboxMention, 0, len(mentions))
	for _, mention := range mentions {
		out = append(out, &pb.InboxMention{
			Community: hex.EncodeToString(mention.Community[:]),
			Channel:   hex.EncodeToString(mention.Channel[:]),
			Author:    mention.Author.Hex(),
			Content:   mention.Content,
			At:        uint64(mention.At),
			Id:        mention.ID.Hex(),
		})
	}
	return &pb.ListMentionsResponse{Mentions: out, ReadAt: uint64(readAt)}, nil
}

// MarkMentionsRead advances the account's mentions read marker.
func (s *InboxServer) MarkMentionsRead(ctx context.Context, req *pb.MarkMentionsReadRequest) (*pb.MarkMentionsReadResponse, error) {
	engine, account, _, err := state.engineSnapshot(ctx, req.GetAccount())
	if err != nil {
		return nil, err
	}
	if err := engine.MarkMentionsRead(ctx, account, wire.Millis(req.GetAt())); err != nil {
		return nil, err
	}
	return &pb.MarkMentionsReadResponse{}, nil
}

// GetSystemRead returns the newest bundled release version the user has seen.
func (s *InboxServer) GetSystemRead(ctx context.Context, _ *pb.GetSystemReadRequest) (*pb.GetSystemReadResponse, error) {
	return &pb.GetSystemReadResponse{Version: state.getSystemReadVersion(ctx)}, nil
}

// MarkSystemRead records the newest bundled release version the user has seen.
func (s *InboxServer) MarkSystemRead(ctx context.Context, req *pb.MarkSystemReadRequest) (*pb.MarkSystemReadResponse, error) {
	if err := state.setSystemReadVersion(ctx, req.GetVersion()); err != nil {
		return nil, err
	}
	return &pb.MarkSystemReadResponse{}, nil
}
