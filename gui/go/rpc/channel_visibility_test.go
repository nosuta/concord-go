package rpc

import (
	"testing"

	"github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/concord-go/pkg/community"
)

func TestFilterVisibleChannels(t *testing.T) {
	channels := []*pb.ChannelInfo{
		{Id: "all-bits", Permissions: ^uint64(0)},
		{Id: "public-visible", Permissions: community.PermViewChannel},
		{Id: "public-denied", Permissions: 0},
		{Id: "private-denied", Private: true, Permissions: 0},
	}
	got := filterVisibleChannels(channels)
	ids := make(map[string]bool, len(got))
	for _, info := range got {
		ids[info.Id] = true
	}
	if !ids["all-bits"] || !ids["public-visible"] {
		t.Fatalf("visible channels dropped: %v", ids)
	}
	if ids["public-denied"] {
		t.Fatalf("public channel without VIEW_CHANNEL still listed: %v", ids)
	}
	// A private channel's key is the entitlement until the sealed-creator
	// exception folds; do not hide it on a missing VIEW bit.
	if !ids["private-denied"] {
		t.Fatalf("private channel hidden: %v", ids)
	}
}
