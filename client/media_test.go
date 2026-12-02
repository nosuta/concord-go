package client

import (
	"testing"

	"github.com/nosuta/nostr"
)

// TestMediaTagsOfParsesImeta checks the NIP-92 imeta parse against the shape a
// Concord/Vector client sends: an AES-GCM encrypted Blossom blob whose only URL
// lives in the tag (the message content is empty). The values are synthetic but
// keep the real field lengths and ordering.
func TestMediaTagsOfParsesImeta(t *testing.T) {
	const (
		blobHash = "2011111111111111111111111111111111111111111111111111111111111111"
		key      = "1111111111111111111111111111111111111111111111111111111111111111"
		nonce    = "22222222222222222222222222222222"
		plain    = "3333333333333333333333333333333333333333333333333333333333333333"
		url      = "https://blossom.example/" + blobHash + ".jpeg"
		fallback = "https://blossom2.example/" + blobHash
	)
	tags := nostr.Tags{
		{"channel", "09b39b09a87c59d3a92f9bf8b00b309e6f8da1f52a71e752146fd37b40781334"},
		{"imeta",
			"url " + url,
			"m image/jpeg",
			"x " + blobHash,
			"size 151465",
			"dim 1263x980",
			"blurhash L142M7_3?b-",
			"name image.png",
			"encryption-algorithm aes-gcm",
			"decryption-key " + key,
			"decryption-nonce " + nonce,
			"ox " + plain,
			"thumb ?VBXmBQti#uKYyewsU!K3Fw|[o",
			"fallback " + fallback},
	}

	got := mediaTagsOf(tags)
	if len(got) != 1 {
		t.Fatalf("mediaTagsOf = %d attachments, want 1", len(got))
	}
	m := got[0]
	if m.URL != url {
		t.Errorf("URL = %q", m.URL)
	}
	if m.Mime != "image/jpeg" {
		t.Errorf("Mime = %q, want image/jpeg", m.Mime)
	}
	if m.Algorithm != "aes-gcm" {
		t.Errorf("Algorithm = %q, want aes-gcm", m.Algorithm)
	}
	if m.Key != key {
		t.Errorf("Key = %q", m.Key)
	}
	if m.Nonce != nonce {
		t.Errorf("Nonce = %q", m.Nonce)
	}
	if m.Hash != plain {
		t.Errorf("Hash = %q", m.Hash)
	}
	if m.Size != 151465 {
		t.Errorf("Size = %d, want 151465", m.Size)
	}
	if m.Dim != "1263x980" {
		t.Errorf("Dim = %q", m.Dim)
	}
	if m.Name != "image.png" {
		t.Errorf("Name = %q", m.Name)
	}
	if len(m.Fallbacks) != 1 || m.Fallbacks[0] != fallback {
		t.Errorf("Fallbacks = %#v", m.Fallbacks)
	}
}

// TestMediaTagsOfPlainAndMissing covers a plaintext attachment and tags that
// carry no url.
func TestMediaTagsOfPlainAndMissing(t *testing.T) {
	tags := nostr.Tags{
		{"imeta", "url https://blossom.example/plain.png", "m image/png"},
		{"imeta", "m image/png"}, // no url -> skipped
		{"e", "abc"},
	}
	got := mediaTagsOf(tags)
	if len(got) != 1 {
		t.Fatalf("mediaTagsOf = %d attachments, want 1", len(got))
	}
	if got[0].Algorithm != "" || got[0].Key != "" {
		t.Errorf("plaintext attachment carried encryption: %#v", got[0])
	}
}

// TestImetaTagsRoundTrip checks the imeta encoder against the parser: a sent
// attachment survives imetaTagsOf -> mediaTagsOf with every field preserved.
func TestImetaTagsRoundTrip(t *testing.T) {
	in := []MediaAttachment{{
		URL:       "https://blossom.example/" + "ab12",
		Mime:      "image/png",
		Name:      "photo one.png",
		Size:      1234,
		Dim:       "100x200",
		Blurhash:  "LEHV6n",
		Algorithm: "aes-gcm",
		Key:       "aabb",
		Nonce:     "ccdd",
		Hash:      "eeff",
		Fallbacks: []string{"https://mirror.example/ab12"},
	}}
	got := mediaTagsOf(imetaTagsOf(in))
	if len(got) != 1 {
		t.Fatalf("round trip = %d attachments, want 1", len(got))
	}
	a, b := in[0], got[0]
	if a.URL != b.URL || a.Mime != b.Mime || a.Name != b.Name || a.Size != b.Size ||
		a.Dim != b.Dim || a.Blurhash != b.Blurhash || a.Algorithm != b.Algorithm ||
		a.Key != b.Key || a.Nonce != b.Nonce || a.Hash != b.Hash ||
		len(a.Fallbacks) != len(b.Fallbacks) || a.Fallbacks[0] != b.Fallbacks[0] {
		t.Fatalf("round trip lost fields:\nwant %#v\ngot  %#v", a, b)
	}
	if tags := imetaTagsOf(nil); tags != nil {
		t.Fatalf("imetaTagsOf(nil) = %v, want nil", tags)
	}
}
