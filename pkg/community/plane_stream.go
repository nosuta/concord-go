package community

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// PlaneStream is a stream bound to one plane's keys and relays.
type PlaneStream struct {
	stream *stream.Stream
	plane  Plane
}

// NewPlaneStream binds a stream to a plane's key set. The seal kind each
// publish may use is enforced from the plane (CORD-02 §5).
func NewPlaneStream(set stream.KeySet, plane Plane, relays []string) *PlaneStream {
	return NewPlaneStreamWithPool(set, plane, relays, nil)
}

// NewPlaneStreamWithPool binds a plane stream to a relay pool so it can send.
func NewPlaneStreamWithPool(set stream.KeySet, plane Plane, relays []string, pool stream.Pool) *PlaneStream {
	return &PlaneStream{stream: stream.New(pool, relays, set), plane: plane}
}

func (p *PlaneStream) sealKind(kind nostr.Kind) error {
	want, err := p.plane.SealKind()
	if err != nil {
		return err
	}
	if kind != want {
		return fmt.Errorf("community: plane %d requires seal kind %d, got %d", int(p.plane), want, kind)
	}
	return nil
}

// Publish seals and wraps a rumor with the plane's enforced seal kind.
func (p *PlaneStream) Publish(sealKind nostr.Kind, rumor nostr.Event, author nostr.SecretKey, extraTags nostr.Tags) (nostr.Event, error) {
	if err := p.sealKind(sealKind); err != nil {
		return nostr.Event{}, err
	}
	return p.stream.Publish(sealKind, rumor, author, extraTags)
}

// PublishSigner is Publish for a caller that holds no raw secret key (for
// example a NIP-07 browser extension): the seal is signed through signer.
func (p *PlaneStream) PublishSigner(ctx context.Context, sealKind nostr.Kind, rumor nostr.Event, signer nostr.Signer, extraTags nostr.Tags) (nostr.Event, error) {
	if err := p.sealKind(sealKind); err != nil {
		return nostr.Event{}, err
	}
	return p.stream.PublishSigner(ctx, sealKind, rumor, signer, extraTags)
}

// Send publishes a wrap to the plane's relays.
func (p *PlaneStream) Send(ctx context.Context, wrap nostr.Event) error {
	return p.stream.Send(ctx, wrap)
}

// SendBestEffort publishes a wrap to the plane's relays and succeeds as soon as
// one accepts it. See stream.Stream.SendBestEffort.
func (p *PlaneStream) SendBestEffort(ctx context.Context, wrap nostr.Event) error {
	return p.stream.SendBestEffort(ctx, wrap)
}

var ErrChannelBinding = errors.New("community: rumor channel/epoch binding mismatch")

// OpenChatEvent opens a chat wrap and enforces CORD-03 §3's channel and
// epoch binding: both tags MUST strictly equal the channel and epoch whose
// key decrypted the wrap.
func OpenChatEvent(wrap nostr.Event, key stream.KeySet, ch Channel, rootEpoch uint64) (stream.Opened, error) {
	opened, err := stream.OpenEvent(wrap, key)
	if err != nil {
		return stream.Opened{}, err
	}
	wantEpoch := ch.Epoch
	if !ch.Private {
		wantEpoch = rootEpoch
	}
	var gotChannel string
	var gotEpoch uint64
	boundChannel, boundEpoch := false, false
	for _, tag := range opened.Rumor.Tags {
		if len(tag) < 2 {
			continue
		}
		switch tag[0] {
		case "channel":
			if boundChannel {
				return stream.Opened{}, ErrChannelBinding
			}
			boundChannel = true
			gotChannel = tag[1]
		case "epoch":
			if boundEpoch {
				return stream.Opened{}, ErrChannelBinding
			}
			boundEpoch = true
			n, err := wire.ParseTagNumber(tag[1])
			if err != nil {
				return stream.Opened{}, ErrChannelBinding
			}
			gotEpoch = n
		}
	}
	if !boundChannel || !boundEpoch {
		return stream.Opened{}, ErrChannelBinding
	}
	if gotChannel != hex.EncodeToString(ch.ID[:]) || gotEpoch != wantEpoch {
		return stream.Opened{}, ErrChannelBinding
	}
	return opened, nil
}
