package rpc

import "testing"

// TestNaddrFromReference checks the extraction that lets a pasted web URL or a
// `nostr:` URI resolve the bare naddr the engine fetches.
func TestNaddrFromReference(t *testing.T) {
	const naddr = "naddr1qqqsyqcyq5rqwzqfpg9scrgwpugpzysn"
	cases := map[string]string{
		naddr:                       naddr,
		"nostr:" + naddr:            naddr,
		"https://njump.me/" + naddr: naddr,
		"https://app.example/e/" + naddr + "?ref=chat": naddr,
		"https://example.com/no-pack":                  "https://example.com/no-pack",
	}
	for input, want := range cases {
		if got := naddrFromReference(input); got != want {
			t.Fatalf("naddrFromReference(%q) = %q, want %q", input, got, want)
		}
	}
}
