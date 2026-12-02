package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nipb0/blossom"
)

// UploadMedia uploads data to a Blossom server and returns a CORD-02 §6 media
// pointer that can be stored in community metadata or a chat `imeta` tag. When
// encrypt is true the bytes are AES-256-GCM encrypted (the media convention)
// and the pointer carries the hex key/nonce; Hash is the plaintext SHA-256
// (Vector's `ox`). server may be empty to use Config.BlossomServers.
//
// The upload is a BUD-02 PUT with a BUD-11 kind-24242 authorization token
// signed by account, so the server can attribute and authorize the blob.
func (c *Client) UploadMedia(ctx context.Context, account nostr.PubKey, server, contentType string, data []byte, encrypt bool) (community.MediaPointer, error) {
	if c.cfg.Blossom == nil {
		return community.MediaPointer{}, ErrNoBlossom
	}
	signer, ok := c.accountSigner(account)
	if !ok {
		return community.MediaPointer{}, ErrNoAccount
	}
	if len(data) == 0 {
		return community.MediaPointer{}, errors.New("client: empty media")
	}
	server = strings.TrimSpace(server)
	if server == "" {
		for _, candidate := range c.cfg.BlossomServers {
			if candidate = strings.TrimSpace(candidate); candidate != "" {
				server = candidate
				break
			}
		}
	}
	if server == "" {
		return community.MediaPointer{}, ErrNoBlossomServer
	}

	pointer := community.MediaPointer{}
	blob := data
	if encrypt {
		var key, nonce, hash string
		var err error
		blob, key, nonce, hash, err = community.EncryptMedia(data)
		if err != nil {
			return community.MediaPointer{}, err
		}
		pointer.Key, pointer.Nonce, pointer.Hash = key, nonce, hash
	} else {
		sum := sha256.Sum256(data)
		pointer.Hash = hex.EncodeToString(sum[:])
	}

	// Blossom addresses the blob it stores (the ciphertext when encrypted) by
	// its own SHA-256; BUD-11 scopes the upload token to that hash.
	blobSum := sha256.Sum256(blob)
	blobHash := hex.EncodeToString(blobSum[:])
	auth, err := blossom.AuthorizationHeader(ctx, signer, "upload", []string{blobHash}, server, "Upload Blob", 0)
	if err != nil {
		return community.MediaPointer{}, err
	}
	desc, err := c.cfg.Blossom.Put(ctx, blossom.UploadURL(server), contentType, blob, auth)
	if err != nil {
		return community.MediaPointer{}, err
	}
	if desc.URL != "" {
		pointer.URL = desc.URL
	} else {
		pointer.URL = strings.TrimRight(server, "/") + "/" + blobHash
	}
	return pointer, nil
}
