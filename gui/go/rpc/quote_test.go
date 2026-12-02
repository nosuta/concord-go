package rpc

import (
	"context"
	"strings"
	"testing"

	"github.com/nosuta/concord-go/client"
	"github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/nostr"
)

// TestSendQuoteHandlers covers the MessageService inline-quote path end to end:
// send a plain message, quote it, and read the quote target back from history.
func TestSendQuoteHandlers(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Quotes"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	community := created.Community.Id
	channel, err := (&ChannelServer{}).Create(ctx, &pb.CreateChannelRequest{Community: community, Name: "general"})
	if err != nil {
		t.Fatalf("Create channel: %v", err)
	}
	channelID := channel.Channel.Id

	original, err := (&MessageServer{}).Send(ctx, &pb.SendMessageRequest{
		Community: community,
		Channel:   channelID,
		Text:      "original",
	})
	if err != nil {
		t.Fatalf("Send original: %v", err)
	}

	quoted, err := (&MessageServer{}).Send(ctx, &pb.SendMessageRequest{
		Community:   community,
		Channel:     channelID,
		Text:        "quoting",
		QuoteId:     original.Message.Id,
		QuoteAuthor: sk.Public().Hex(),
	})
	if err != nil {
		t.Fatalf("Send quote: %v", err)
	}
	if quoted.Message.QuoteId != original.Message.Id {
		t.Fatalf("quote id = %q, want %q", quoted.Message.QuoteId, original.Message.Id)
	}
	if quoted.Message.QuoteAuthor != sk.Public().Hex() {
		t.Fatalf("quote author = %q", quoted.Message.QuoteAuthor)
	}

	history, err := (&MessageServer{}).History(ctx, &pb.HistoryRequest{
		Community: community,
		Channel:   channelID,
	})
	if err != nil {
		t.Fatalf("History: %v", err)
	}
	var found *pb.ChatMessage
	for _, message := range history.Messages {
		if message.Id == quoted.Message.Id {
			found = message
		}
	}
	if found == nil {
		t.Fatalf("quoted message not in history: %#v", history.Messages)
	}
	if found.QuoteId != original.Message.Id || found.QuoteAuthor != sk.Public().Hex() {
		t.Fatalf("history quote = %q/%q", found.QuoteId, found.QuoteAuthor)
	}
}

// TestEventToProtoMessageQuote maps the engine's live message event's quote
// fields, and leaves them empty for a plain message.
func TestEventToProtoMessageQuote(t *testing.T) {
	community := [32]byte{5}
	channel := [32]byte{6}
	author := nostr.Generate().Public()
	event := client.MessageEvent{
		Community:   community,
		Channel:     channel,
		Author:      author,
		Content:     "hi",
		QuoteID:     nostr.ID{9},
		QuoteAuthor: author,
	}
	message := eventToProto(event).GetMessage()
	if message == nil || message.QuoteId != (nostr.ID{9}).Hex() || message.QuoteAuthor != author.Hex() {
		t.Fatalf("message proto = %#v", message)
	}

	plain := eventToProto(client.MessageEvent{Community: community, Channel: channel, Author: author, Content: "x"}).GetMessage()
	if plain.QuoteId != "" || plain.QuoteAuthor != "" {
		t.Fatalf("plain message carried a quote: %#v", plain)
	}
}

// TestMessageByIdHandler resolves a stored message by id and reports a miss for
// an unknown one.
func TestMessageByIdHandler(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Lookup"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	community := created.Community.Id
	channel, err := (&ChannelServer{}).Create(ctx, &pb.CreateChannelRequest{Community: community, Name: "general"})
	if err != nil {
		t.Fatalf("Create channel: %v", err)
	}
	channelID := channel.Channel.Id

	original, err := (&MessageServer{}).Send(ctx, &pb.SendMessageRequest{
		Community: community,
		Channel:   channelID,
		Text:      "original",
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	found, err := (&MessageServer{}).MessageById(ctx, &pb.MessageByIdRequest{
		Community: community,
		Channel:   channelID,
		Id:        original.Message.Id,
	})
	if err != nil {
		t.Fatalf("MessageById: %v", err)
	}
	if !found.Found || found.Message.Id != original.Message.Id || found.Message.Content != "original" {
		t.Fatalf("found = %#v", found)
	}
	miss, err := (&MessageServer{}).MessageById(ctx, &pb.MessageByIdRequest{
		Community: community,
		Channel:   channelID,
		Id:        strings.Repeat("a", 64),
	})
	if err != nil {
		t.Fatalf("MessageById miss: %v", err)
	}
	if miss.Found {
		t.Fatalf("unknown id reported found: %#v", miss)
	}
}

// TestThreadReplyToProtoQuote maps a thread reply's inline quote fields.
func TestThreadReplyToProtoQuote(t *testing.T) {
	quoted := nostr.ID{3}
	author := nostr.Generate().Public()
	reply := client.ThreadReply{QuoteID: quoted, QuoteAuthor: author}
	proto := threadReplyToProto(reply)
	if proto.QuoteId != quoted.Hex() || proto.QuoteAuthor != author.Hex() {
		t.Fatalf("proto quote = %q/%q", proto.QuoteId, proto.QuoteAuthor)
	}
	plain := threadReplyToProto(client.ThreadReply{})
	if plain.QuoteId != "" || plain.QuoteAuthor != "" {
		t.Fatalf("plain reply carried a quote: %#v", plain)
	}
}

// TestSendThreadReplyQuoteHandler covers a quoted threaded reply end to end: a
// kind-1111 reply carries the NIP-C7 q tag and the handler returns it on the
// reply view.
func TestSendThreadReplyQuoteHandler(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "ThreadQuotes"})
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
	sibling, err := (&MessageServer{}).Send(ctx, &pb.SendMessageRequest{
		Community: community,
		Channel:   channelID,
		Text:      "sibling",
	})
	if err != nil {
		t.Fatalf("Send sibling: %v", err)
	}

	reply, err := (&MessageServer{}).SendThreadReply(ctx, &pb.SendThreadReplyRequest{
		Community:    community,
		Channel:      channelID,
		Root:         root.Message.Id,
		Parent:       root.Message.Id,
		RootAuthor:   sk.Public().Hex(),
		ParentAuthor: sk.Public().Hex(),
		Text:         "quoting a sibling",
		QuoteId:      sibling.Message.Id,
		QuoteAuthor:  sk.Public().Hex(),
	})
	if err != nil {
		t.Fatalf("SendThreadReply: %v", err)
	}
	if reply.Reply == nil {
		t.Fatalf("reply = %#v", reply.Reply)
	}
	if reply.Reply.QuoteId != sibling.Message.Id || reply.Reply.QuoteAuthor != sk.Public().Hex() {
		t.Fatalf("reply quote = %q/%q, want %q/%q", reply.Reply.QuoteId, reply.Reply.QuoteAuthor, sibling.Message.Id, sk.Public().Hex())
	}
	if reply.Reply.Root != root.Message.Id {
		t.Fatalf("reply root = %q, want %q", reply.Reply.Root, root.Message.Id)
	}
}
