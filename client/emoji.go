package client

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/nosuta/nostr"
)

// emojiShortcodePattern is the set of shortcode characters a custom emoji may
// use. It mirrors the frontend's inline matcher so the engine never reports a
// definition the renderer would not substitute. NIP-30 requires only
// alphanumerics, hyphens and underscores; `+` is kept for definitions already
// published under that looser matcher.
var emojiShortcodePattern = regexp.MustCompile(`^[A-Za-z0-9_+-]+$`)

// CustomEmoji is one NIP-30 custom emoji defined by a message: the shortcode
// used in the content as `:shortcode:` and the image URL it renders as.
type CustomEmoji struct {
	Shortcode string
	URL       string
}

// parseCustomEmoji validates one NIP-30 shortcode/URL pair. A malformed
// shortcode or a non-http(s) URL is rejected so a relay cannot make the
// frontend fetch an arbitrary scheme.
func parseCustomEmoji(shortcode, raw string) (CustomEmoji, bool) {
	if !emojiShortcodePattern.MatchString(shortcode) {
		return CustomEmoji{}, false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return CustomEmoji{}, false
	}
	return CustomEmoji{Shortcode: shortcode, URL: raw}, true
}

// emojiTagsOf extracts a rumor's NIP-30 emoji definitions. A definition is a
// `["emoji", <shortcode>, <url>]` tag; a malformed tag, an invalid shortcode,
// or a non-http(s) URL is skipped. The first definition of a shortcode wins.
func emojiTagsOf(tags nostr.Tags) []CustomEmoji {
	var out []CustomEmoji
	seen := make(map[string]struct{})
	for _, tag := range tags {
		if len(tag) < 3 || tag[0] != "emoji" {
			continue
		}
		emoji, ok := parseCustomEmoji(tag[1], tag[2])
		if !ok {
			continue
		}
		if _, dup := seen[emoji.Shortcode]; dup {
			continue
		}
		seen[emoji.Shortcode] = struct{}{}
		out = append(out, emoji)
	}
	return out
}

// EmojiTagsOf exposes the NIP-30 definition parser to frontends that shape a
// just-sent message before its live event arrives. The rules match the ones the
// engine applies while folding history and live rumors.
func EmojiTagsOf(tags nostr.Tags) []CustomEmoji { return emojiTagsOf(tags) }

// emojiTagsForContent returns the NIP-30 tags a message must carry for the
// emojis its content uses. NIP-30 ties each tag to a `:shortcode:` token in the
// content, so a definition with no matching token is omitted and a shortcode is
// emitted at most once.
func emojiTagsForContent(content string, emojis []CustomEmoji) nostr.Tags {
	var tags nostr.Tags
	seen := make(map[string]struct{}, len(emojis))
	for _, emoji := range emojis {
		if _, dup := seen[emoji.Shortcode]; dup {
			continue
		}
		if !strings.Contains(content, ":"+emoji.Shortcode+":") {
			continue
		}
		valid, ok := parseCustomEmoji(emoji.Shortcode, emoji.URL)
		if !ok {
			continue
		}
		seen[valid.Shortcode] = struct{}{}
		tags = append(tags, nostr.Tag{"emoji", valid.Shortcode, valid.URL})
	}
	return tags
}

// dedupeEmojis concatenates lists of NIP-30 definitions, keeping the first
// definition of each shortcode.
func dedupeEmojis(lists ...[]CustomEmoji) []CustomEmoji {
	var out []CustomEmoji
	seen := make(map[string]struct{})
	for _, list := range lists {
		for _, emoji := range list {
			if _, dup := seen[emoji.Shortcode]; dup {
				continue
			}
			seen[emoji.Shortcode] = struct{}{}
			out = append(out, emoji)
		}
	}
	return out
}
