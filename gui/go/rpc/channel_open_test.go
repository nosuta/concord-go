package rpc

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/nostr"
)

// TestChannelOpenComposite covers RPC_TODO R3: one ChannelService.Open returns
// the newest page plus the channel's thread rows, reaction tallies, pins and
// roles, matching what the granular calls return.
func TestChannelOpenComposite(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Composite"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	community := created.Community.Id
	channel, err := (&ChannelServer{}).Create(ctx, &pb.CreateChannelRequest{Community: community, Name: "general"})
	if err != nil {
		t.Fatalf("Create channel: %v", err)
	}
	channelID := channel.Channel.Id

	root, err := (&MessageServer{}).Send(ctx, &pb.SendMessageRequest{
		Community: community,
		Channel:   channelID,
		Text:      "root",
	})
	if err != nil {
		t.Fatalf("Send root: %v", err)
	}
	if _, err := (&MessageServer{}).SendThreadReply(ctx, &pb.SendThreadReplyRequest{
		Community:    community,
		Channel:      channelID,
		Root:         root.Message.Id,
		Parent:       root.Message.Id,
		RootAuthor:   sk.Public().Hex(),
		ParentAuthor: sk.Public().Hex(),
		Text:         "reply",
	}); err != nil {
		t.Fatalf("SendThreadReply: %v", err)
	}
	if _, err := (&MessageServer{}).SendReaction(ctx, &pb.SendReactionRequest{
		Community: community,
		Channel:   channelID,
		Target:    root.Message.Id,
		Content:   "+",
	}); err != nil {
		t.Fatalf("SendReaction: %v", err)
	}
	if _, err := (&PinsServer{}).Pin(ctx, &pb.PinMessageRequest{
		Community: community,
		Channel:   channelID,
		Message:   root.Message.Id,
	}); err != nil {
		t.Fatalf("Pin: %v", err)
	}

	opened, err := (&ChannelServer{}).Open(ctx, &pb.OpenChannelRequest{
		Community: community,
		Channel:   channelID,
		Limit:     50,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if len(opened.Messages) != 1 || opened.Messages[0].Content != "root" {
		t.Fatalf("messages = %#v, want the root message", opened.Messages)
	}
	if len(opened.ThreadReplies) != 1 || opened.ThreadReplies[0].Content != "reply" {
		t.Fatalf("thread replies = %#v, want the reply", opened.ThreadReplies)
	}
	if len(opened.Reactions) != 1 || opened.Reactions[0].Target != root.Message.Id {
		t.Fatalf("reactions = %#v, want a tally for the root", opened.Reactions)
	}
	if len(opened.Pins) != 1 || opened.Pins[0].Id != root.Message.Id {
		t.Fatalf("pins = %#v, want the pinned root", opened.Pins)
	}
}
