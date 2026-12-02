package rpc

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/nostr"
)

// TestListChannelsCachedSnapshotRefreshesUnread covers the channel-list fast
// path: a snapshot persisted by a previous session carries an old
// LastMessageAt, and the frontend badges a channel by comparing that value with
// its read marker. Serving the stale value hid messages that arrived while the
// community was not live-subscribed, so List must refresh the unread input from
// the store before returning the cached list.
func TestListChannelsCachedSnapshotRefreshesUnread(t *testing.T) {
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
	channel, err := (&ChannelServer{}).Create(ctx, &pb.CreateChannelRequest{
		Community: community,
		Name:      "general",
	})
	if err != nil {
		t.Fatalf("Create channel: %v", err)
	}
	sent, err := (&MessageServer{}).Send(ctx, &pb.SendMessageRequest{
		Community: community,
		Channel:   channel.Channel.Id,
		Text:      "hello",
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}

	// Build and persist a snapshot, then age its unread input the way a
	// previous session's snapshot would be.
	if _, err := (&ChannelServer{}).List(ctx, &pb.ListChannelsRequest{Community: community}); err != nil {
		t.Fatalf("List channels: %v", err)
	}
	_, session, err := state.session(ctx, community)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	account := session.Account()
	communityID, err := parseHex32(community)
	if err != nil {
		t.Fatalf("parse community: %v", err)
	}
	cached, categories, ok := loadChannelSnapshot(ctx, account, communityID)
	if !ok || len(cached) != 1 {
		t.Fatalf("snapshot = %d channels, %v; want the created one", len(cached), ok)
	}
	cached[0].LastMessageAt = 0
	persistChannelSnapshot(ctx, account, communityID, cached, categories)

	list, err := (&ChannelServer{}).List(ctx, &pb.ListChannelsRequest{Community: community})
	if err != nil {
		t.Fatalf("List channels (cached): %v", err)
	}
	if len(list.Channels) != 1 {
		t.Fatalf("channels = %d, want 1", len(list.Channels))
	}
	if got, want := list.Channels[0].LastMessageAt, sent.Message.At; got != want {
		t.Fatalf("LastMessageAt = %d, want the stored message time %d", got, want)
	}
}

// TestListCommunitiesCachedSnapshotRefreshesUnread covers the rail fast path:
// the rail exists to tell the user about traffic in communities they have not
// opened, so a snapshot from a previous session must not keep a stale (or
// missing) dot until the background reconcile lands.
func TestListCommunitiesCachedSnapshotRefreshesUnread(t *testing.T) {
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
	channel, err := (&ChannelServer{}).Create(ctx, &pb.CreateChannelRequest{
		Community: community,
		Name:      "general",
	})
	if err != nil {
		t.Fatalf("Create channel: %v", err)
	}
	sent, err := (&MessageServer{}).Send(ctx, &pb.SendMessageRequest{
		Community: community,
		Channel:   channel.Channel.Id,
		Text:      "hello",
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}

	// Persist a rail snapshot whose unread flag is stale (false).
	persistRailSnapshot(ctx, sk.Public(), []*pb.CommunityInfo{{
		Id:      community,
		Account: sk.Public().Hex(),
		Name:    "Test",
		Unread:  false,
	}})
	list, err := (&CommunityServer{}).List(ctx, &pb.ListCommunitiesRequest{})
	if err != nil {
		t.Fatalf("List communities: %v", err)
	}
	if len(list.Communities) != 1 || !list.Communities[0].Unread {
		t.Fatalf("Unread = %#v, want true for a stored message above the marker", list.Communities)
	}

	// A marker covering the message clears it on the same cached path.
	if _, err := (&AppServer{}).SetReadMarker(ctx, &pb.SetReadMarkerRequest{
		Community: community,
		Channel:   channel.Channel.Id,
		At:        uint64(sent.Message.At),
	}); err != nil {
		t.Fatalf("SetReadMarker: %v", err)
	}
	persistRailSnapshot(ctx, sk.Public(), []*pb.CommunityInfo{{
		Id:      community,
		Account: sk.Public().Hex(),
		Name:    "Test",
		Unread:  true,
	}})
	list, err = (&CommunityServer{}).List(ctx, &pb.ListCommunitiesRequest{})
	if err != nil {
		t.Fatalf("List communities after read: %v", err)
	}
	if len(list.Communities) != 1 || list.Communities[0].Unread {
		t.Fatalf("Unread = %#v, want false after the read marker covers the message", list.Communities)
	}
}
