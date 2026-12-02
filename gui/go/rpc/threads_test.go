package rpc

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/client"
	"github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/nostr"
)

// TestThreadReplyHandlers covers the MessageService thread RPCs end to end:
// send a reply, read it back, and summarize the root.
func TestThreadReplyHandlers(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Threads"})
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

	reply, err := (&MessageServer{}).SendThreadReply(ctx, &pb.SendThreadReplyRequest{
		Community:    community,
		Channel:      channelID,
		Root:         root.Message.Id,
		Parent:       root.Message.Id,
		RootAuthor:   sk.Public().Hex(),
		ParentAuthor: sk.Public().Hex(),
		Text:         "first reply",
		Media:        []*pb.Media{{Url: "https://blossom.example/a.png", Mime: "image/png", Name: "a.png"}},
	})
	if err != nil {
		t.Fatalf("SendThreadReply: %v", err)
	}
	if reply.Reply == nil || len(reply.Reply.Id) != 64 {
		t.Fatalf("reply = %#v", reply.Reply)
	}
	if len(reply.Reply.Media) != 1 || reply.Reply.Media[0].Url != "https://blossom.example/a.png" {
		t.Fatalf("reply media = %#v", reply.Reply.Media)
	}
	if reply.Reply.Root != root.Message.Id || reply.Reply.Parent != root.Message.Id {
		t.Fatalf("reply root/parent = %q/%q, want %q", reply.Reply.Root, reply.Reply.Parent, root.Message.Id)
	}
	if reply.Reply.RootAuthor != sk.Public().Hex() {
		t.Fatalf("root author = %q", reply.Reply.RootAuthor)
	}

	replies, err := (&MessageServer{}).ThreadReplies(ctx, &pb.ThreadRepliesRequest{
		Community: community,
		Channel:   channelID,
		Root:      root.Message.Id,
	})
	if err != nil {
		t.Fatalf("ThreadReplies: %v", err)
	}
	if len(replies.Replies) != 1 || replies.Replies[0].Content != "first reply" || replies.More {
		t.Fatalf("replies = %#v (more %v)", replies.Replies, replies.More)
	}

	summaries, err := (&MessageServer{}).ThreadSummaries(ctx, &pb.ThreadSummariesRequest{
		Community: community,
		Channel:   channelID,
		Roots:     []string{root.Message.Id},
	})
	if err != nil {
		t.Fatalf("ThreadSummaries: %v", err)
	}
	if len(summaries.Summaries) != 1 || summaries.Summaries[0].Count != 1 {
		t.Fatalf("summaries = %#v", summaries.Summaries)
	}
	if summaries.Summaries[0].Root != root.Message.Id || summaries.Summaries[0].LastAuthor != sk.Public().Hex() {
		t.Fatalf("summary = %#v", summaries.Summaries[0])
	}
}

// TestEventToProtoThreadReply maps the engine's live thread reply event.
func TestEventToProtoThreadReply(t *testing.T) {
	community := [32]byte{9}
	channel := [32]byte{8}
	author := nostr.Generate().Public()
	event := client.ThreadReplyEvent{
		Community: community,
		Channel:   channel,
		Reply: client.ThreadReply{
			Community: community,
			Channel:   channel,
			Author:    author,
			Content:   "hi",
			ID:        nostr.ID{7},
			Root:      nostr.ID{8},
			Parent:    nostr.ID{9},
		},
	}
	if got, scoped := eventCommunity(event); !scoped || got != community {
		t.Fatalf("eventCommunity = %v, %v; want %v, true", got, scoped, community)
	}
	reply := eventToProto(event).GetThreadReply()
	if reply == nil || reply.Content != "hi" || reply.Author != author.Hex() {
		t.Fatalf("thread reply proto = %#v", reply)
	}
}
