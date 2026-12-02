package rpc

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/godash/v2/fetch"
	"github.com/nosuta/nostr/nipb0/blossom"
)

// mediaUploadTimeout bounds one Blossom upload. It is generous: a video or
// banner can be several megabytes over a slow link, and the RPC bridge's
// streaming path carries the progress.
const mediaUploadTimeout = 120 * time.Second

// blossomUploader is the engine's Blossom transport (client.Blossom). It uses
// the platform fetch primitive: net/http on native builds and the browser Fetch
// API on Web/TinyGo, so the engine performs no HTTP I/O itself and the same
// engine builds for every target.
type blossomUploader struct{}

// Put uploads data to url with the BUD-11 authorization header and returns the
// parsed BUD-02 Blob Descriptor. A server that answers without a JSON body (or
// with a non-descriptor body) yields a zero descriptor; the engine then falls
// back to server/<sha256>.
func (blossomUploader) Put(ctx context.Context, url, contentType string, data []byte, authorization string) (blossom.BlobDescriptor, error) {
	body, err := fetch.Put(ctx, url, contentType, data, map[string]string{"Authorization": authorization})
	if err != nil {
		return blossom.BlobDescriptor{}, err
	}
	var desc blossom.BlobDescriptor
	_ = json.Unmarshal(body, &desc)
	return desc, nil
}

// UploadMedia encrypts (optionally) and uploads one blob to a Blossom server,
// returning the CORD-02 §6 pointer to store. The Web worker does the network
// and AES work, so the Dart UI thread only supplies the bytes.
func (s *CommunityServer) UploadMedia(ctx context.Context, req *pb.UploadMediaRequest) (*pb.UploadMediaResponse, error) {
	engine, account, _, err := state.engineSnapshot(ctx, req.GetAccount())
	if err != nil {
		return nil, err
	}
	upCtx, cancel := context.WithTimeout(ctx, mediaUploadTimeout)
	defer cancel()
	pointer, err := engine.UploadMedia(upCtx, account, req.GetServer(), req.GetContentType(), req.GetData(), req.GetEncrypt())
	if err != nil {
		return nil, err
	}
	return &pb.UploadMediaResponse{Pointer: mediaPointerProto(&pointer)}, nil
}
