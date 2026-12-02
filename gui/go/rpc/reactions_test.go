package rpc

import (
	"context"
	"strings"
	"testing"

	"github.com/nosuta/concord-go/client"
	"github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/nostr"
)

// TestReactionHandlers covers the MessageService reaction path end to end: send
// a message, react to it, read the tally back, then retract it.
func TestReactionHandlers(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Reactions"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	community := created.Community.Id
	channel, err := (&ChannelServer{}).Create(ctx, &pb.CreateChannelRequest{Community: community, Name: "general"})
	if err != nil {
		t.Fatalf("Create channel: %v", err)
	}
	channelID := channel.Channel.Id

	message, err := (&MessageServer{}).Send(ctx, &pb.SendMessageRequest{
		Community: community,
		Channel:   channelID,
		Text:      "react to me",
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}

	reaction, err := (&MessageServer{}).SendReaction(ctx, &pb.SendReactionRequest{
		Community:    community,
		Channel:      channelID,
		Target:       message.Message.Id,
		TargetAuthor: sk.Public().Hex(),
		Content:      "+",
	})
	if err != nil {
		t.Fatalf("SendReaction: %v", err)
	}
	if reaction.Id == "" {
		t.Fatalf("SendReaction returned no id")
	}

	summaries, err := (&MessageServer{}).ReactionSummaries(ctx, &pb.ReactionSummariesRequest{
		Community: community,
		Channel:   channelID,
		Targets:   []string{message.Message.Id},
	})
	if err != nil {
		t.Fatalf("ReactionSummaries: %v", err)
	}
	if len(summaries.Messages) != 1 || summaries.Messages[0].Target != message.Message.Id {
		t.Fatalf("summaries = %#v", summaries.Messages)
	}
	pills := summaries.Messages[0].Reactions
	if len(pills) != 1 || pills[0].Key != "👍" || pills[0].Count != 1 || !pills[0].Mine {
		t.Fatalf("pills = %#v", pills)
	}
	if pills[0].MineId != reaction.Id {
		t.Fatalf("mine id = %q, want %q", pills[0].MineId, reaction.Id)
	}

	if _, err := (&MessageServer{}).RetractReaction(ctx, &pb.RetractReactionRequest{
		Community: community,
		Channel:   channelID,
		Id:        reaction.Id,
	}); err != nil {
		t.Fatalf("RetractReaction: %v", err)
	}
	after, err := (&MessageServer{}).ReactionSummaries(ctx, &pb.ReactionSummariesRequest{
		Community: community,
		Channel:   channelID,
		Targets:   []string{message.Message.Id},
	})
	if err != nil {
		t.Fatalf("ReactionSummaries after retract: %v", err)
	}
	if len(after.Messages) != 0 {
		t.Fatalf("summaries after retract = %#v", after.Messages)
	}
}

// TestRawEventHandler returns the decrypted rumor JSON for a stored message.
func TestRawEventHandler(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Raw"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	community := created.Community.Id
	channel, err := (&ChannelServer{}).Create(ctx, &pb.CreateChannelRequest{Community: community, Name: "general"})
	if err != nil {
		t.Fatalf("Create channel: %v", err)
	}
	channelID := channel.Channel.Id

	message, err := (&MessageServer{}).Send(ctx, &pb.SendMessageRequest{
		Community: community,
		Channel:   channelID,
		Text:      "raw hi",
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	res, err := (&MessageServer{}).RawEvent(ctx, &pb.RawEventRequest{
		Community: community,
		Channel:   channelID,
		Id:        message.Message.Id,
	})
	if err != nil || !res.Found || !strings.Contains(res.Json, `"raw hi"`) {
		t.Fatalf("RawEvent = %#v, err %v", res, err)
	}
}

// TestEventToProtoReaction maps the engine's live reaction event, including a
// removal.
func TestEventToProtoReaction(t *testing.T) {
	community := [32]byte{7}
	channel := [32]byte{8}
	author := nostr.Generate().Public()
	target := nostr.ID{9}
	id := nostr.ID{10}
	proto := eventToProto(client.ReactionEvent{
		Community: community,
		Channel:   channel,
		Target:    target,
		Author:    author,
		ID:        id,
		Key:       "🎉",
		URL:       "https://example.com/party.png",
		At:        1234,
		Removed:   true,
	}).GetReaction()
	if proto == nil {
		t.Fatalf("no reaction event")
	}
	if proto.Target != target.Hex() || proto.Id != id.Hex() || proto.Key != "🎉" || proto.Url != "https://example.com/party.png" || !proto.Removed || proto.At != 1234 {
		t.Fatalf("reaction proto = %#v", proto)
	}
}
