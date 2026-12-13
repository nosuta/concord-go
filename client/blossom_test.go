package client

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nipb0/blossom"
)

// fakeBlossom records the last upload so a test can assert the URL, body, and
// BUD-11 authorization token the engine built.
type fakeBlossom struct {
	mu            sync.Mutex
	url           string
	contentType   string
	data          []byte
	authorization string
	descriptor    blossom.BlobDescriptor
	err           error
}

func (f *fakeBlossom) Put(_ context.Context, url, contentType string, data []byte, authorization string) (blossom.BlobDescriptor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.url, f.contentType = url, contentType
	f.data = append([]byte(nil), data...)
	f.authorization = authorization
	if f.err != nil {
		return blossom.BlobDescriptor{}, f.err
	}
	desc := f.descriptor
	if desc.URL == "" {
		desc.URL = url
	}
	return desc, nil
}

// parseAuthHeader decodes and verifies a BUD-11 `Nostr <base64>` token.
func parseAuthHeader(t *testing.T, header string) nostr.Event {
	t.Helper()
	if !strings.HasPrefix(header, "Nostr ") {
		t.Fatalf("authorization = %q, want a Nostr token", header)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(header, "Nostr "))
	if err != nil {
		t.Fatalf("decode token: %v", err)
	}
	var evt nostr.Event
	if err := json.Unmarshal(raw, &evt); err != nil {
		t.Fatalf("unmarshal token: %v", err)
	}
	if !evt.CheckID() || !evt.VerifySignature() {
		t.Fatalf("token is not a valid signed event")
	}
	return evt
}

func TestUploadMediaEncryptsAndAuthorizes(t *testing.T) {
	fb := &fakeBlossom{descriptor: blossom.BlobDescriptor{SHA256: "deadbeef"}}
	c, err := New(Config{Blossom: fb, BlossomServers: []string{"https://blossom.example/"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	pub, err := c.AddAccount(nostr.Generate())
	if err != nil {
		t.Fatalf("add account: %v", err)
	}

	plain := []byte("hello media")
	ptr, err := c.UploadMedia(context.Background(), pub, "", "image/png", plain, true)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if fb.url != "https://blossom.example/upload" {
		t.Fatalf("url = %q, want the BUD-02 endpoint", fb.url)
	}
	if fb.contentType != "image/png" {
		t.Fatalf("content type = %q", fb.contentType)
	}
	if ptr.Key == "" || ptr.Nonce == "" {
		t.Fatalf("encrypted pointer missing key/nonce: %#v", ptr)
	}
	sum := sha256.Sum256(plain)
	if ptr.Hash != hex.EncodeToString(sum[:]) {
		t.Fatalf("hash = %q, want the plaintext sha256", ptr.Hash)
	}
	// The stored blob is the ciphertext and decrypts back to the plaintext.
	// DecryptMedia overwrites its input, so hand it a copy and keep fb.data for
	// the authorization-hash check below.
	got, err := community.DecryptMedia(append([]byte(nil), fb.data...), ptr.Key, ptr.Nonce, ptr.Hash)
	if err != nil || string(got) != string(plain) {
		t.Fatalf("round trip = %q, %v", got, err)
	}
	if ptr.URL != fb.url {
		t.Fatalf("pointer url = %q, want the descriptor url %q", ptr.URL, fb.url)
	}

	evt := parseAuthHeader(t, fb.authorization)
	if evt.Kind != blossom.KindAuth {
		t.Fatalf("auth kind = %d, want %d", evt.Kind, blossom.KindAuth)
	}
	blobSum := sha256.Sum256(fb.data)
	if !hasAuthTag(evt.Tags, "t", "upload") {
		t.Fatalf("auth missing t=upload: %v", evt.Tags)
	}
	if !hasAuthTag(evt.Tags, "x", hex.EncodeToString(blobSum[:])) {
		t.Fatalf("auth missing x=<blob hash>: %v", evt.Tags)
	}
}

func TestUploadMediaPlainHashesBlob(t *testing.T) {
	fb := &fakeBlossom{}
	c, err := New(Config{Blossom: fb, BlossomServers: []string{"https://blossom.example"}})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	pub, _ := c.AddAccount(nostr.Generate())

	plain := []byte("plain bytes")
	ptr, err := c.UploadMedia(context.Background(), pub, "https://other.example", "image/jpeg", plain, false)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if ptr.Key != "" || ptr.Nonce != "" {
		t.Fatalf("plain upload carries key/nonce: %#v", ptr)
	}
	sum := sha256.Sum256(plain)
	if ptr.Hash != hex.EncodeToString(sum[:]) {
		t.Fatalf("hash = %q", ptr.Hash)
	}
	if fb.url != "https://other.example/upload" {
		t.Fatalf("explicit server not used: %q", fb.url)
	}
}

func TestUploadMediaErrors(t *testing.T) {
	c, err := New(Config{})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	pub, _ := c.AddAccount(nostr.Generate())
	if _, err := c.UploadMedia(context.Background(), pub, "https://blossom.example", "image/png", []byte("x"), false); !errors.Is(err, ErrNoBlossom) {
		t.Fatalf("no uploader: err = %v, want ErrNoBlossom", err)
	}

	fb := &fakeBlossom{}
	c2, err := New(Config{Blossom: fb})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	pub2, _ := c2.AddAccount(nostr.Generate())
	if _, err := c2.UploadMedia(context.Background(), pub2, "", "image/png", []byte("x"), false); !errors.Is(err, ErrNoBlossomServer) {
		t.Fatalf("no server: err = %v, want ErrNoBlossomServer", err)
	}
}

func hasAuthTag(tags nostr.Tags, key, value string) bool {
	for _, tag := range tags {
		if len(tag) >= 2 && tag[0] == key && tag[1] == value {
			return true
		}
	}
	return false
}
