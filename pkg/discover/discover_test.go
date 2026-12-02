package discover

import (
	"testing"

	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/nostr"
)

// linkFor builds a real shareable link for a fresh link signer, returning the
// full URL form, the bare <naddr>#<fragment> form, and the signer pubkey.
func linkFor(t *testing.T, sk nostr.SecretKey, token [16]byte) (full, bare string, signer nostr.PubKey) {
	t.Helper()
	relays := []string{"wss://relay.example"}
	fragment, err := invite.EncodeFragment(token, relays)
	if err != nil {
		t.Fatalf("encode fragment: %v", err)
	}
	signer = sk.Public()
	locator := invite.Locator(signer, relays)
	full = invite.Link("https://app.example", signer, relays, fragment)
	return full, locator + "#" + fragment, signer
}

func signedAnnouncement(t *testing.T, sk nostr.SecretKey, content string, at nostr.Timestamp) nostr.Event {
	t.Helper()
	ev := nostr.Event{
		Kind:      KindCommunityAnnouncement,
		PubKey:    sk.Public(),
		CreatedAt: at,
		Content:   content,
		Tags:      nostr.Tags{},
	}
	if err := ev.Sign(sk); err != nil {
		t.Fatalf("sign announcement: %v", err)
	}
	return ev
}

func TestExtractLinks(t *testing.T) {
	tokenA, _ := invite.MintToken()
	tokenB, _ := invite.MintToken()
	fullA, bareA, signerA := linkFor(t, nostr.Generate(), tokenA)
	fullB, _, _ := linkFor(t, nostr.Generate(), tokenB)

	// The full and bare forms of the same link collapse to one entry; the
	// second signer adds another; the malformed candidate is skipped.
	text := "join " + fullA + " or " + bareA + " also " + fullB + " and naddr1zzz#bad!"
	links := ExtractLinks(text)
	if len(links) != 2 {
		t.Fatalf("ExtractLinks = %v, want 2 links", links)
	}
	locator, fragment, err := invite.ParseLink(links[0])
	if err != nil {
		t.Fatalf("first link does not parse: %v", err)
	}
	gotSigner, _, err := invite.ParseLocator(locator)
	if err != nil || gotSigner != signerA {
		t.Fatalf("first link signer = %v, %v; want %v", gotSigner, err, signerA)
	}
	if _, _, err := invite.DecodeFragment(fragment); err != nil {
		t.Fatalf("first link fragment does not decode: %v", err)
	}
}

func TestExtractLinksEmpty(t *testing.T) {
	if links := ExtractLinks("no links here"); links != nil {
		t.Fatalf("ExtractLinks = %v, want nil", links)
	}
}

func TestAnnouncementFromEvent(t *testing.T) {
	token, _ := invite.MintToken()
	full, _, signer := linkFor(t, nostr.Generate(), token)
	ev := signedAnnouncement(t, nostr.Generate(), "  "+full+"  ", 100)

	ann, ok := AnnouncementFromEvent(ev)
	if !ok {
		t.Fatal("valid announcement rejected")
	}
	if ann.LinkSigner != signer {
		t.Fatalf("link signer = %v, want %v", ann.LinkSigner, signer)
	}
	if ann.Link != full {
		t.Fatalf("link = %q, want %q", ann.Link, full)
	}

	if _, ok := AnnouncementFromEvent(nostr.Event{Kind: 1, Content: full}); ok {
		t.Fatal("non-announcement kind accepted")
	}
	if _, ok := AnnouncementFromEvent(signedAnnouncement(t, nostr.Generate(), "nothing here", 1)); ok {
		t.Fatal("announcement without a link accepted")
	}
}

func TestStandingUnlistsAndKeepsNewestPerSigner(t *testing.T) {
	skA := nostr.Generate()
	skB := nostr.Generate()
	tokenA, _ := invite.MintToken()
	fullA, _, signerA := linkFor(t, skA, tokenA)
	tokenB, _ := invite.MintToken()
	fullB, _, signerB := linkFor(t, skB, tokenB)

	older := signedAnnouncement(t, skA, fullA, 100)
	newer := signedAnnouncement(t, skA, fullA, 200)
	other := signedAnnouncement(t, skB, fullB, 150)

	// No deletions: the newest announcement per signer survives.
	standing := Standing([]nostr.Event{older, newer, other}, nil)
	if len(standing) != 2 {
		t.Fatalf("standing = %d, want 2", len(standing))
	}
	if standing[0].LinkSigner != signerA || standing[0].Event.CreatedAt != 200 {
		t.Fatalf("newest not first: %+v", standing[0])
	}
	if standing[1].LinkSigner != signerB {
		t.Fatalf("second = %v, want signer B", standing[1].LinkSigner)
	}

	// A NIP-09 delete by the author of `newer` removes it; the older copy of
	// the same link then stands in (un-listing must delete every copy).
	del := nostr.Event{
		Kind:   nostr.KindDeletion,
		PubKey: skA.Public(),
		Tags:   nostr.Tags{{"e", newer.ID.Hex()}, {"k", "3314"}},
	}
	if err := del.Sign(skA); err != nil {
		t.Fatalf("sign deletion: %v", err)
	}
	standing = Standing([]nostr.Event{older, newer, other}, []nostr.Event{del})
	if len(standing) != 2 {
		t.Fatalf("standing after delete = %d, want 2", len(standing))
	}
	if standing[0].Event.CreatedAt != 150 {
		t.Fatalf("expected signer B's 150 listing first, got %+v", standing[0])
	}
	for _, ann := range standing {
		if ann.LinkSigner == signerA && ann.Event.CreatedAt != 100 {
			t.Fatalf("signer A should fall back to the 100 copy, got %+v", ann)
		}
	}

	// A delete from a different author is ignored.
	foreign := nostr.Event{
		Kind:   nostr.KindDeletion,
		PubKey: skB.Public(),
		Tags:   nostr.Tags{{"e", older.ID.Hex()}},
	}
	if err := foreign.Sign(skB); err != nil {
		t.Fatalf("sign foreign deletion: %v", err)
	}
	standing = Standing([]nostr.Event{older, other}, []nostr.Event{foreign})
	if len(standing) != 2 {
		t.Fatalf("foreign delete removed a listing: %+v", standing)
	}
}
