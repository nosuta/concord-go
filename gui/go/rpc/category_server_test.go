package rpc

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/nostr"
)

func TestCategoryRPCFlow(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	created, err := (&CommunityServer{}).Create(ctx, &pb.CreateCommunityRequest{Name: "Test"})
	if err != nil {
		t.Fatalf("Create community: %v", err)
	}
	community := created.Community.Id
	server := &ChannelServer{}
	ch, err := server.Create(ctx, &pb.CreateChannelRequest{Community: community, Name: "general"})
	if err != nil {
		t.Fatalf("Create channel: %v", err)
	}

	upserted, err := server.UpsertCategory(ctx, &pb.UpsertCategoryRequest{Community: community, Name: "APPS"})
	if err != nil {
		t.Fatalf("UpsertCategory: %v", err)
	}
	if upserted.Category.Id == "" || upserted.Category.Name != "APPS" {
		t.Fatalf("category = %#v", upserted.Category)
	}
	id := upserted.Category.Id
	if _, err := server.SetChannelCategory(ctx, &pb.SetChannelCategoryRequest{
		Community: community, Channel: ch.Channel.Id, Category: id,
	}); err != nil {
		t.Fatalf("SetChannelCategory: %v", err)
	}

	listed, err := server.List(ctx, &pb.ListChannelsRequest{Community: community})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(listed.Categories) != 1 || listed.Categories[0].Id != id {
		t.Fatalf("categories = %#v", listed.Categories)
	}
	if len(listed.Channels) != 1 || listed.Channels[0].Category != id {
		t.Fatalf("channels = %#v", listed.Channels)
	}

	if _, err := server.UpsertCategory(ctx, &pb.UpsertCategoryRequest{
		Community: community, Category: id, Name: "Apps",
	}); err != nil {
		t.Fatalf("rename category: %v", err)
	}
	listed, err = server.List(ctx, &pb.ListChannelsRequest{Community: community})
	if err != nil || len(listed.Categories) != 1 || listed.Categories[0].Name != "Apps" {
		t.Fatalf("renamed categories = %#v (err %v)", listed.Categories, err)
	}

	if _, err := server.DeleteCategory(ctx, &pb.DeleteCategoryRequest{Community: community, Category: id}); err != nil {
		t.Fatalf("DeleteCategory: %v", err)
	}
	listed, err = server.List(ctx, &pb.ListChannelsRequest{Community: community})
	if err != nil || len(listed.Categories) != 0 {
		t.Fatalf("categories after delete = %#v (err %v)", listed.Categories, err)
	}
	// The channel's grouping hint is not rewritten by the tombstone; the UI
	// treats a reference to a missing category as uncategorized.
}
