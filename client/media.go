package client

import (
	"strconv"
	"strings"

	"github.com/nosuta/nostr"
)

// MediaAttachment is one attachment a chat message or thread reply carries in
// its NIP-92 `imeta` tags, the shape Vector/Armada/0xChat send Blossom blobs.
// When Algorithm, Key and Nonce are set the blob is AES-GCM ciphertext and Hash
// is the SHA-256 (hex) of the plaintext; otherwise the blob is plaintext. The
// GUI never sees the ciphertext: it routes Key/Nonce/Hash through the media
// fetch so the Go worker decrypts and verifies off the UI thread.
type MediaAttachment struct {
	URL       string
	Mime      string
	Name      string
	Size      uint64
	Dim       string
	Blurhash  string
	Algorithm string
	Key       string
	Nonce     string
	Hash      string
	Fallbacks []string
}

// imetaTagsOf encodes attachments as NIP-92 `imeta` tags, the inverse of
// mediaTagsOf: `key value` parts, `fallback` repeated. It omits empty fields so
// a plain blob stays compact.
func imetaTagsOf(media []MediaAttachment) nostr.Tags {
	if len(media) == 0 {
		return nil
	}
	tags := make(nostr.Tags, 0, len(media))
	for _, m := range media {
		tag := nostr.Tag{"imeta"}
		add := func(key, value string) {
			if value != "" {
				tag = append(tag, key+" "+value)
			}
		}
		add("url", m.URL)
		add("m", m.Mime)
		add("name", m.Name)
		if m.Size > 0 {
			add("size", strconv.FormatUint(m.Size, 10))
		}
		add("dim", m.Dim)
		add("blurhash", m.Blurhash)
		add("encryption-algorithm", m.Algorithm)
		add("decryption-key", m.Key)
		add("decryption-nonce", m.Nonce)
		add("ox", m.Hash)
		for _, fallback := range m.Fallbacks {
			add("fallback", fallback)
		}
		tags = append(tags, tag)
	}
	return tags
}

// mediaTagsOf parses a rumor's `imeta` tags into attachments, preserving order.
// NIP-92 fields are space-separated `key value` parts after the tag name; a tag
// with no `url` is skipped. `fallback` is the one repeatable field. `thumb` is
// ignored: senders put either a URL or (as in one real Concord client) a
// blurhash there, and a blurhash is Phase 5 work.
func mediaTagsOf(tags nostr.Tags) []MediaAttachment {
	var out []MediaAttachment
	for _, tag := range tags {
		if len(tag) < 2 || tag[0] != "imeta" {
			continue
		}
		fields := make(map[string]string, len(tag))
		var fallbacks []string
		for _, part := range tag[1:] {
			key, value, ok := strings.Cut(part, " ")
			if !ok {
				continue
			}
			if key == "fallback" {
				fallbacks = append(fallbacks, value)
				continue
			}
			fields[key] = value
		}
		url := fields["url"]
		if url == "" {
			continue
		}
		size, _ := strconv.ParseUint(fields["size"], 10, 64)
		out = append(out, MediaAttachment{
			URL:       url,
			Mime:      fields["m"],
			Name:      fields["name"],
			Size:      size,
			Dim:       fields["dim"],
			Blurhash:  fields["blurhash"],
			Algorithm: fields["encryption-algorithm"],
			Key:       fields["decryption-key"],
			Nonce:     fields["decryption-nonce"],
			Hash:      fields["ox"],
			Fallbacks: fallbacks,
		})
	}
	return out
}
