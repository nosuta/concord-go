package client

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/nostr"
)

// TestTitledPostRoundTrip covers CORD-03 §3: a kind-9 message may carry a
// NIP-14 subject, senders cap it at 256 UTF-8 bytes, and readers surface it on
// both the stored and live views.
func TestTitledPostRoundTrip(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{
		Name:  "discussions",
		Extra: map[string]json.RawMessage{"view": json.RawMessage(`"forum"`)},
	}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create channel: %v", err)
	}
	if got := session.ChannelView(ch.ID); got != "forum" {
		t.Fatalf("channel view = %q, want forum", got)
	}

	_, rumor, err := session.SendMessageWithOptions(ctx, ch.ID, "body", 1_700_000_001_000, SendMessageOptions{Subject: "Release notes"})
	if err != nil {
		t.Fatalf("send titled post: %v", err)
	}
	tag := rumor.Tags.Find("subject")
	if tag == nil || len(tag) < 2 || tag[1] != "Release notes" {
		t.Fatalf("subject tag = %v", tag)
	}

	messages, err := session.History(ctx, ch.ID, 10)
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(messages) != 1 || messages[0].Subject != "Release notes" {
		t.Fatalf("history = %#v, want the titled post", messages)
	}

	if _, _, err := session.SendMessageWithOptions(ctx, ch.ID, "body", 1_700_000_002_000, SendMessageOptions{
		Subject: strings.Repeat("x", MaxSubjectBytes+1),
	}); !errors.Is(err, ErrSubject) {
		t.Fatalf("over-long subject = %v, want ErrSubject", err)
	}
}

// TestOverlongSubjectIsTruncated covers the reader half of CORD-03 §3: an
// over-long subject is cut for display, and the message is never dropped.
func TestOverlongSubjectIsTruncated(t *testing.T) {
	long := strings.Repeat("あ", 100) // 300 UTF-8 bytes
	rumor := nostr.Event{Tags: nostr.Tags{{"subject", long}}}
	got := subjectOf(rumor)
	if len(got) > MaxSubjectBytes {
		t.Fatalf("subject length = %d bytes, want <= %d", len(got), MaxSubjectBytes)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("subject = %q, want valid UTF-8", got)
	}
	if !strings.HasPrefix(long, got) {
		t.Fatalf("subject = %q, want a prefix of the original", got)
	}
	if got == "" {
		t.Fatal("short subject was dropped")
	}
}

// TestChannelViewDefaults covers the presentation-hint reader: absent values
// read as chat, unknown values pass through for the frontend to render as chat.
func TestChannelViewDefaults(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: "general"}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if got := session.ChannelView(ch.ID); got != "chat" {
		t.Fatalf("absent view = %q, want chat", got)
	}
	meta, ok := session.ChannelMetadata(ch.ID)
	if !ok || meta.View() != "chat" {
		t.Fatalf("metadata view = %q, %v", meta.View(), ok)
	}
}
