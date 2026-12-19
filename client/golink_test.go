package client

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/golink"
	"github.com/nosuta/concord-go/pkg/stream"
)

func TestResolveGoLinkChannelAndMessage(t *testing.T) {
	c, session := newOwnerSession(t)
	ctx := context.Background()
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "general"}, c.Now())
	if err != nil {
		t.Fatalf("CreateChannel: %v", err)
	}
	wrap, err := session.SendMessage(ctx, ch.ID, "hello", c.Now())
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	keys, err := community.ChatKeys(session.Access(), ch)
	if err != nil {
		t.Fatalf("ChatKeys: %v", err)
	}
	opened, err := stream.OpenEvent(wrap, keys.ReadView())
	if err != nil {
		t.Fatalf("OpenEvent: %v", err)
	}
	if err := session.ApplyOpened(ctx, community.PlaneChat, ch.ID, opened); err != nil {
		t.Fatalf("ApplyOpened: %v", err)
	}
	raw := golink.ChannelMessageURL("https://nosuta.xyz", session.CommunityID(), ch.ID, opened.Rumor.ID)

	target, err := c.ResolveGoLink(ctx, session.Account(), raw)
	if err != nil {
		t.Fatalf("ResolveGoLink: %v", err)
	}
	if target.Session != session {
		t.Fatalf("session mismatch")
	}
	if target.Channel == nil || target.Channel.ID != ch.ID {
		t.Fatalf("channel = %+v, want %x", target.Channel, ch.ID)
	}
	if target.Message == nil || target.Message.ID != opened.Rumor.ID {
		t.Fatalf("message = %+v, want %x", target.Message, opened.Rumor.ID)
	}
}

func TestResolveGoLinkRejectsUnjoinedAndDenied(t *testing.T) {
	c, session := newOwnerSession(t)
	ctx := context.Background()
	other := strings.Repeat("a", 64)
	_, err := c.ResolveGoLink(ctx, session.Account(), "https://nosuta.xyz/go#c/"+other)
	if !errors.Is(err, ErrLinkCommunity) {
		t.Fatalf("unjoined error = %v, want ErrLinkCommunity", err)
	}
	raw := golink.ChannelURL("https://nosuta.xyz", session.CommunityID(), [32]byte{0xbb})
	if _, err := c.ResolveGoLink(ctx, session.Account(), raw); !errors.Is(err, ErrLinkChannel) {
		t.Fatalf("unknown channel error = %v, want ErrLinkChannel", err)
	}
	// A DM link parses without a session.
	dm := golink.DirectMessageURL("https://nosuta.xyz", [32]byte{0xcc})
	target, err := c.ResolveGoLink(ctx, session.Account(), dm)
	if err != nil || !target.Link.DM || target.Session != nil {
		t.Fatalf("DM resolve = %+v, %v", target, err)
	}
}
