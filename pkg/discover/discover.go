// Package discover implements the Armada "Discover" community-listing
// convention: a regular kind-3314 event whose content carries a shareable
// CORD-05 invite link. It is not a CORD kind, but it is how public Concord
// communities are listed for onboarding, so this package mirrors Armada's
// parsing to read the same directory.
//
// The announcement itself carries no community metadata: name, icon, owner and
// channels come from the encrypted bundle (kind 33301) the link resolves to.
package discover

import (
	"regexp"
	"sort"

	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/nostr"
)

// KindCommunityAnnouncement is the regular event Armada publishes to list a
// community publicly. Its content is a shareable invite link (secret
// included), and nothing else is meaningful.
const KindCommunityAnnouncement nostr.Kind = 3314

// Announcement is one Discover listing mined from a kind-3314 event.
type Announcement struct {
	// Event is the announcement that carried the link.
	Event nostr.Event
	// Link is the invite link as found in the content: a full URL of the form
	// <origin>/invite/<naddr>#<fragment>, or the bare <naddr>#<fragment> form.
	Link string
	// LinkSigner is the bundle coordinate's author, the de-duplication key:
	// one community may be announced through several of its links.
	LinkSigner nostr.PubKey
}

// inviteLinkRe matches a shareable invite link embedded in free text, either
// as a full URL or as the bare <naddr>#<fragment> form. The naddr body is
// bech32; the fragment is base64url.
var inviteLinkRe = regexp.MustCompile(`(?i)(?:https?://\S+?/invite/naddr1[0-9a-z]+#[A-Za-z0-9_-]+)|(?:naddr1[0-9a-z]+#[A-Za-z0-9_-]+)`)

// ExtractLinks returns every distinct, well-formed invite link in free text,
// de-duplicated by link signer and in first-seen order. A malformed candidate
// is skipped rather than failing the whole text, since announcement content is
// attacker-controlled.
func ExtractLinks(text string) []string {
	matches := inviteLinkRe.FindAllString(text, -1)
	if len(matches) == 0 {
		return nil
	}
	var out []string
	seen := make(map[nostr.PubKey]bool, len(matches))
	for _, m := range matches {
		signer, ok := linkSignerOf(m)
		if !ok || seen[signer] {
			continue
		}
		seen[signer] = true
		out = append(out, m)
	}
	return out
}

// linkSignerOf parses a link and returns its bundle coordinate author.
func linkSignerOf(link string) (nostr.PubKey, bool) {
	locator, _, err := invite.ParseLink(link)
	if err != nil {
		return nostr.PubKey{}, false
	}
	signer, _, err := invite.ParseLocator(locator)
	if err != nil {
		return nostr.PubKey{}, false
	}
	return signer, true
}

// AnnouncementFromEvent parses a kind-3314 event into its first valid
// announcement. It reports ok=false when the event is not an announcement or
// carries no well-formed invite link.
func AnnouncementFromEvent(ev nostr.Event) (Announcement, bool) {
	if ev.Kind != KindCommunityAnnouncement {
		return Announcement{}, false
	}
	links := ExtractLinks(ev.Content)
	if len(links) == 0 {
		return Announcement{}, false
	}
	signer, ok := linkSignerOf(links[0])
	if !ok {
		return Announcement{}, false
	}
	return Announcement{Event: ev, Link: links[0], LinkSigner: signer}, true
}

// Standing folds announcements and NIP-09 deletions into the surviving
// listings, newest first: a deletion removes only announcements by the same
// author, and the newest standing announcement wins per link signer.
func Standing(announcements, deletions []nostr.Event) []Announcement {
	authorOf := make(map[string]nostr.PubKey, len(announcements))
	for _, ev := range announcements {
		authorOf[ev.ID.Hex()] = ev.PubKey
	}
	deleted := make(map[string]bool)
	for _, del := range deletions {
		if del.Kind != nostr.KindDeletion {
			continue
		}
		for _, tag := range del.Tags {
			// NIP-09: only the announcement's own author can un-list it.
			if len(tag) >= 2 && tag[0] == "e" && authorOf[tag[1]] == del.PubKey {
				deleted[tag[1]] = true
			}
		}
	}

	bySigner := make(map[nostr.PubKey]Announcement)
	for _, ev := range announcements {
		if deleted[ev.ID.Hex()] {
			continue
		}
		ann, ok := AnnouncementFromEvent(ev)
		if !ok {
			continue
		}
		prev, exists := bySigner[ann.LinkSigner]
		if !exists || ann.Event.CreatedAt > prev.Event.CreatedAt {
			bySigner[ann.LinkSigner] = ann
		}
	}

	out := make([]Announcement, 0, len(bySigner))
	for _, ann := range bySigner {
		out = append(out, ann)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Event.CreatedAt != out[j].Event.CreatedAt {
			return out[i].Event.CreatedAt > out[j].Event.CreatedAt
		}
		// Deterministic tie-break so tests and repeat reads agree.
		return out[i].Event.ID.Hex() < out[j].Event.ID.Hex()
	})
	return out
}
