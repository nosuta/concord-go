package bot

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"time"

	lksdk "github.com/livekit/server-sdk-go/v2"
	"github.com/pion/webrtc/v4/pkg/media"
)

// toneOgg is a 3-second 440 Hz Opus tone, pre-encoded with ffmpeg
// (libopus, 48 kHz mono, 20 ms frames). Embedding pre-encoded packets keeps
// the bot pure Go: it publishes real, decodable Opus without a cgo encoder.
//
//go:embed testdata/tone.ogg
var toneOgg []byte

// ErrToneParse reports a malformed embedded Opus file.
var ErrToneParse = errors.New("bot: cannot parse embedded opus tone")

// TonePackets returns the audio Opus packets of the embedded tone (OpusHead
// and OpusTags stripped), parsed once.
func TonePackets() ([][]byte, error) {
	packets, err := parseOggPackets(toneOgg)
	if err != nil {
		return nil, err
	}
	var out [][]byte
	for _, p := range packets {
		if bytes.HasPrefix(p, []byte("OpusHead")) || bytes.HasPrefix(p, []byte("OpusTags")) {
			continue
		}
		if len(p) == 0 {
			continue
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return nil, ErrToneParse
	}
	return out, nil
}

// parseOggPackets extracts the logical packets from an Ogg bitstream. Each
// packet is a run of 255-byte lacing segments terminated by a shorter one.
func parseOggPackets(data []byte) ([][]byte, error) {
	var packets [][]byte
	var current []byte
	for i := 0; i+27 <= len(data); {
		if !bytes.Equal(data[i:i+4], []byte("OggS")) {
			return nil, ErrToneParse
		}
		segments := int(data[i+26])
		tableStart := i + 27
		payloadStart := tableStart + segments
		if payloadStart > len(data) {
			return nil, ErrToneParse
		}
		off := payloadStart
		for _, lacing := range data[tableStart:payloadStart] {
			n := int(lacing)
			if off+n > len(data) {
				return nil, ErrToneParse
			}
			current = append(current, data[off:off+n]...)
			off += n
			if n < 255 {
				packets = append(packets, current)
				current = nil
			}
		}
		i = off
	}
	if len(current) > 0 {
		packets = append(packets, current)
	}
	return packets, nil
}

// OpusToneProvider loops the embedded Opus tone as an lksdk.SampleProvider,
// sealing each packet under the publisher's per-sender key so an E2EE peer
// (Armada) can decrypt and play it.
type OpusToneProvider struct {
	lksdk.BaseSampleProvider
	sealer  Sealer
	packets [][]byte
	frame   time.Duration
	index   int
}

// NewOpusToneProvider builds a tone provider.
func NewOpusToneProvider(sealer Sealer, frame time.Duration) (*OpusToneProvider, error) {
	packets, err := TonePackets()
	if err != nil {
		return nil, err
	}
	if frame <= 0 {
		frame = 20 * time.Millisecond
	}
	return &OpusToneProvider{sealer: sealer, packets: packets, frame: frame}, nil
}

// NextSample returns the next sealed Opus packet.
func (p *OpusToneProvider) NextSample(context.Context) (media.Sample, error) {
	packet := p.packets[p.index%len(p.packets)]
	p.index++
	sealed, err := p.sealer.Seal(packet)
	if err != nil {
		return media.Sample{}, err
	}
	return media.Sample{Data: sealed, Duration: p.frame}, nil
}

// Packets reports how many distinct Opus packets the tone loops.
func (p *OpusToneProvider) Packets() int { return len(p.packets) }

// Seq reports how many samples the provider has produced.
func (p *OpusToneProvider) Seq() uint32 { return uint32(p.index) }
