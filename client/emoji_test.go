package client

import (
	"testing"

	"github.com/nosuta/nostr"
)

// TestEmojiTagsOf checks the NIP-30 extraction rules: well-formed
// ["emoji", shortcode, url] tags become definitions, the first definition of a
// shortcode wins, and malformed, non-http(s), or invalid-shortcode tags are
// skipped so a relay cannot make the frontend fetch an arbitrary scheme.
func TestEmojiTagsOf(t *testing.T) {
	tags := nostr.Tags{
		{"emoji", "party", "https://example.com/party.png"},
		{"emoji", "party", "https://example.com/other.png"},
		{"emoji", "ok", "http://example.com/ok.gif"},
		{"emoji", "nodata"},
		{"emoji", "ftp", "ftp://example.com/x.png"},
		{"emoji", "colon:code", "https://example.com/c.png"},
		{"emoji", "with space", "https://example.com/s.png"},
		{"emoji", "empty", ""},
		{"emoji"},
		{"t", "title"},
		{"emoji", "no-host", "https://"},
	}
	got := emojiTagsOf(tags)
	want := []CustomEmoji{
		{Shortcode: "party", URL: "https://example.com/party.png"},
		{Shortcode: "ok", URL: "http://example.com/ok.gif"},
	}
	if len(got) != len(want) {
		t.Fatalf("emojiTagsOf = %#v, want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("emojiTagsOf[%d] = %#v, want %#v", i, got[i], want[i])
		}
	}
}

// TestHistoryMessageCarriesEmojis checks a rumor's NIP-30 tags reach the
// history view so a frontend can render :shortcode: inline.
func TestHistoryMessageCarriesEmojis(t *testing.T) {
	channelID := [32]byte{9}
	_, owner, session := threadTestSession(t, 73, channelID)

	rumor := nostr.Event{
		Kind:      DefaultChatKind,
		PubKey:    owner,
		Content:   "hello :party:",
		CreatedAt: 1_700_000_000,
		Tags: nostr.Tags{
			{"emoji", "party", "https://example.com/party.png"},
		},
	}
	message := session.historyMessage(channelID, rumor)
	if len(message.Emojis) != 1 {
		t.Fatalf("Emojis = %#v, want one", message.Emojis)
	}
	if message.Emojis[0].Shortcode != "party" || message.Emojis[0].URL != "https://example.com/party.png" {
		t.Fatalf("Emojis[0] = %#v", message.Emojis[0])
	}
}
