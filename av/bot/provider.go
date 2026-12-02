// Package bot is the headless CORD-07 participant: it connects to a LiveKit
// SFU with a broker-minted token, publishes a synthetic media track whose
// frames are sealed under the publisher's per-sender key, and opens the
// tracks of others under theirs. It carries no user interface.
//
// The synthetic payload is deliberately opaque: it proves the CORD-07 frame
// layer over a real SFU without needing a codec, since the SFU only forwards
// ciphertext.
package bot

import (
	"context"
	"encoding/binary"
	"errors"
	"time"

	lksdk "github.com/livekit/server-sdk-go/v2"
	"github.com/pion/webrtc/v4/pkg/media"
)

// SyntheticHeaderLen is the plaintext prefix before the sealed payload:
// a 4-byte sequence and a 4-byte declared size.
const SyntheticHeaderLen = 8

var (
	// ErrShortFrame reports a decrypted payload too short for its header.
	ErrShortFrame = errors.New("bot: synthetic frame too short")
	// ErrSizeMismatch reports a declared size that disagrees with the frame.
	ErrSizeMismatch = errors.New("bot: synthetic frame size mismatch")
)

// Sealer seals one synthetic plaintext frame into a media payload. Both the
// raw CORD-07 frame layer (voice.FrameSealer) and the LiveKit E2EE layer
// (NewLiveKitSealer) satisfy it.
type Sealer interface {
	Seal(plaintext []byte) ([]byte, error)
}

// SyntheticProvider produces a stream of sealed synthetic frames as a
// lksdk.SampleProvider. Each frame is a counter and a fixed filler pattern,
// sealed by the chosen media layer.
type SyntheticProvider struct {
	lksdk.BaseSampleProvider
	sealer Sealer
	frame  time.Duration
	size   int
	seq    uint32
}

// NewSyntheticProvider builds a provider. Zero frame/size fall back to 20ms
// and 160 bytes.
func NewSyntheticProvider(sealer Sealer, frame time.Duration, size int) *SyntheticProvider {
	if frame <= 0 {
		frame = 20 * time.Millisecond
	}
	if size < SyntheticHeaderLen {
		size = 160
	}
	return &SyntheticProvider{sealer: sealer, frame: frame, size: size}
}

// NextSample returns the next sealed frame.
func (p *SyntheticProvider) NextSample(context.Context) (media.Sample, error) {
	plaintext := make([]byte, p.size)
	binary.BigEndian.PutUint32(plaintext[0:4], p.seq)
	binary.BigEndian.PutUint32(plaintext[4:8], uint32(p.size))
	for i := SyntheticHeaderLen; i < len(plaintext); i++ {
		plaintext[i] = byte(i)
	}
	sealed, err := p.sealer.Seal(plaintext)
	if err != nil {
		return media.Sample{}, err
	}
	p.seq++
	return media.Sample{Data: sealed, Duration: p.frame}, nil
}

// Seq reports how many frames the provider has produced.
func (p *SyntheticProvider) Seq() uint32 { return p.seq }

// SyntheticFrame is a decoded synthetic payload.
type SyntheticFrame struct {
	Seq  uint32
	Size uint32
}

// DecodeSynthetic parses a decrypted synthetic payload and checks its
// self-declared size.
func DecodeSynthetic(plaintext []byte) (SyntheticFrame, error) {
	if len(plaintext) < SyntheticHeaderLen {
		return SyntheticFrame{}, ErrShortFrame
	}
	frame := SyntheticFrame{
		Seq:  binary.BigEndian.Uint32(plaintext[0:4]),
		Size: binary.BigEndian.Uint32(plaintext[4:8]),
	}
	if int(frame.Size) != len(plaintext) {
		return SyntheticFrame{}, ErrSizeMismatch
	}
	for i := SyntheticHeaderLen; i < len(plaintext); i++ {
		if plaintext[i] != byte(i) {
			return SyntheticFrame{}, ErrSizeMismatch
		}
	}
	return frame, nil
}
