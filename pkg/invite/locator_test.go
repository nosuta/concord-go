package invite_test

import (
	"strings"
	"testing"

	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/nostr"
)

func TestLocatorRoundTrip(t *testing.T) {
	signer := nostr.Generate()
	locator := invite.Locator(signer.Public(), []string{"wss://relay.example"})
	pk, relays, err := invite.ParseLocator(locator)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if pk != signer.Public() {
		t.Fatalf("signer = %s, want %s", pk.Hex(), signer.Public().Hex())
	}
	if len(relays) != 1 || relays[0] != "wss://relay.example" {
		t.Fatalf("relays = %v", relays)
	}
	if _, _, err := invite.ParseLocator("npub1notanaddr"); err == nil {
		t.Fatalf("non-naddr accepted")
	}
}

func TestLinkFormat(t *testing.T) {
	signer := nostr.Generate()
	link := invite.Link("https://app.example/", signer.Public(), nil, "FRAGMENT")
	if !strings.HasPrefix(link, "https://app.example/invite/naddr1") {
		t.Fatalf("link = %q", link)
	}
	if !strings.HasSuffix(link, "#FRAGMENT") {
		t.Fatalf("link lacks fragment: %q", link)
	}

	// A base carrying empty query/fragment markers must not leak them into the
	// path: the first '#' would otherwise hide /invite/ from the browser.
	dirty := invite.Link("http://localhost:9999/?", signer.Public(), nil, "FRAGMENT")
	if !strings.HasPrefix(dirty, "http://localhost:9999/invite/naddr1") {
		t.Fatalf("dirty base link = %q", dirty)
	}
}

func TestParseLink(t *testing.T) {
	signer := nostr.Generate()
	locator := invite.Locator(signer.Public(), nil)
	link := invite.Link("https://app.example", signer.Public(), nil, "FRAGMENT")

	gotLocator, gotFragment, err := invite.ParseLink(link)
	if err != nil {
		t.Fatalf("parse link: %v", err)
	}
	if gotLocator != locator || gotFragment != "FRAGMENT" {
		t.Fatalf("parse link = %q, %q", gotLocator, gotFragment)
	}

	// A bare "locator#fragment" pair must parse the same way.
	gotLocator, gotFragment, err = invite.ParseLink(locator + "#FRAGMENT")
	if err != nil {
		t.Fatalf("parse bare: %v", err)
	}
	if gotLocator != locator || gotFragment != "FRAGMENT" {
		t.Fatalf("parse bare = %q, %q", gotLocator, gotFragment)
	}

	if _, _, err := invite.ParseLink("https://app.example/invite/" + locator); err == nil {
		t.Fatalf("link without fragment accepted")
	}
	if _, _, err := invite.ParseLink("#FRAGMENT"); err == nil {
		t.Fatalf("link without locator accepted")
	}

	// A legacy malformed base (`/?#/invite/...`) hides the route behind the
	// first '#'; the last '#' still delimits the token.
	gotLocator, gotFragment, err = invite.ParseLink(
		"http://localhost:9999/?#/invite/" + locator + "#FRAGMENT")
	if err != nil {
		t.Fatalf("parse malformed base: %v", err)
	}
	if gotLocator != locator || gotFragment != "FRAGMENT" {
		t.Fatalf("parse malformed base = %q, %q", gotLocator, gotFragment)
	}
}
