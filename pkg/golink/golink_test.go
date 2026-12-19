package golink

import (
	"errors"
	"strings"
	"testing"
)

func TestParseAcceptsAnyBaseAndShapes(t *testing.T) {
	community := strings.Repeat("a", 64)
	channel := strings.Repeat("b", 64)
	message := strings.Repeat("c", 64)
	cases := []string{
		"https://vectorapp.io/go#c/" + community,
		"https://nosuta.xyz/go#c/" + community + "/" + channel,
		"https://app.example/subpath/go#c/" + community + "/" + channel + "/" + message,
		"http://localhost:8080/go/#c/" + community + "/" + channel,
		"https://example.com/go#m/" + message,
		"vector://go#c/" + community + "/" + channel,
		"https://web.vectorapp.io/#go/c/" + community + "/" + channel,
		// Case folds to canonical lowercase in Payload/URL.
		"https://nosuta.xyz/go#c/" + strings.ToUpper(community) + "/" + strings.ToUpper(channel),
	}
	for _, raw := range cases {
		link, err := Parse(raw)
		if err != nil {
			t.Fatalf("Parse(%q): %v", raw, err)
		}
		if !IsURL(raw) {
			t.Fatalf("IsURL(%q) = false", raw)
		}
		if got := link.Payload(); got != strings.ToLower(got) {
			t.Fatalf("Payload(%q) = %q, want lowercase", raw, got)
		}
	}
}

func TestParseRoundTripsThroughURL(t *testing.T) {
	community := [32]byte{1}
	channel := [32]byte{2}
	message := [32]byte{3}
	cases := []struct {
		link Link
		url  string
	}{
		{Link{Community: community}, CommunityURL("https://nosuta.xyz/", community)},
		{Link{Community: community, Channel: &channel}, ChannelURL("https://nosuta.xyz", community, channel)},
		{Link{Community: community, Channel: &channel, Message: &message}, ChannelMessageURL("https://nosuta.xyz/?x=1#y", community, channel, message)},
		{Link{Message: &message, DM: true}, DirectMessageURL("https://nosuta.xyz", message)},
	}
	for _, tc := range cases {
		if !strings.HasPrefix(tc.url, "https://nosuta.xyz/go#") {
			t.Fatalf("URL %q did not keep the base clean", tc.url)
		}
		got, err := Parse(tc.url)
		if err != nil {
			t.Fatalf("Parse(%q): %v", tc.url, err)
		}
		if got.Payload() != tc.link.Payload() || got.DM != tc.link.DM {
			t.Fatalf("round trip = %+v (%q), want %+v (%q)", got, got.Payload(), tc.link, tc.link.Payload())
		}
	}
}

func TestParseRejectsMalformed(t *testing.T) {
	a := strings.Repeat("a", 64)
	bad := []string{
		"",
		"https://nosuta.xyz/notgo#c/" + a,
		"https://nosuta.xyz/go",
		"https://nosuta.xyz/go#",
		"https://nosuta.xyz/go#x/" + a,
		"https://nosuta.xyz/go#c/" + a[1:],
		"https://nosuta.xyz/go#c/" + a + "g",
		"https://nosuta.xyz/go#c/" + a + "/" + a + "/" + a + "/" + a,
		"https://nosuta.xyz/go#m/" + a + "/" + a,
		"ftp://nosuta.xyz/go#c/" + a,
		"not a url",
	}
	for _, raw := range bad {
		if _, err := Parse(raw); !errors.Is(err, ErrLink) {
			t.Errorf("Parse(%q) error = %v, want ErrLink", raw, err)
		}
		if IsURL(raw) {
			t.Errorf("IsURL(%q) = true, want false", raw)
		}
	}
}
