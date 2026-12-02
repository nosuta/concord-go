package bot

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/livekit/protocol/livekit"
	lksdk "github.com/livekit/server-sdk-go/v2"
	"github.com/pion/webrtc/v4"

	"github.com/nosuta/concord-go/pkg/voice"
)

var (
	// ErrNoURL reports a missing LiveKit URL.
	ErrNoURL = errors.New("bot: livekit url is required")
	// ErrNoToken reports a missing access token.
	ErrNoToken = errors.New("bot: token is required")
	// ErrNotConnected reports an operation before Connect.
	ErrNotConnected = errors.New("bot: not connected")
)

// MediaMode selects the frame layer the bot publishes and opens.
type MediaMode string

const (
	// MediaCord07 is the raw CORD-07 per-sender AES-128-GCM layer (our bots).
	MediaCord07 MediaMode = "cord07"
	// MediaLiveKit is LiveKit's client GCM frame cryptor (HKDF/AES-128), the
	// layer the GUI and native clients ride. Our clients are 128; Armada's
	// 256 is intentionally not interoperable (CORD-07_128_TODO.md).
	MediaLiveKit MediaMode = "livekit"
)

// Config configures one headless participant.
type Config struct {
	// URL is the LiveKit websocket URL.
	URL string
	// Token is the broker-minted access token (room + identity).
	Token string
	// Identity is the broker-assigned SFU identity, the per-sender key input.
	Identity string
	// MediaKey is the Channel's raw voice_media_key.
	MediaKey [32]byte
	// MediaMode selects the frame layer (default MediaCord07).
	MediaMode MediaMode
	// Tone publishes a real decodable Opus tone instead of the synthetic
	// sealed payload (so a human peer hears it).
	Tone bool
	// FrameDuration and FrameSize shape the synthetic track (20ms/160B).
	FrameDuration time.Duration
	FrameSize     int
	// TrackName names the published track.
	TrackName string
	// OnFrame is called for every decrypted remote frame.
	OnFrame func(identity string, frame SyntheticFrame)
	// OnDecrypted is called with every successfully E2EE-opened remote payload
	// (a real Opus packet in livekit mode), for recording.
	OnDecrypted func(identity string, packet []byte)
	// OnError is called for recoverable errors.
	OnError func(error)
}

// sampleProvider is what the bot publishes: an lksdk sample source that also
// counts its frames.
type sampleProvider interface {
	lksdk.SampleProvider
	Seq() uint32
}

// Bot is one headless participant connected to a room.
type Bot struct {
	cfg      Config
	room     *lksdk.Room
	track    *lksdk.LocalTrack
	provider sampleProvider

	received  atomic.Uint64
	decrypted atomic.Uint64
	remote    atomic.Int64

	mu      sync.Mutex
	lastErr error
}

// New validates a config and returns an unconnected bot.
func New(cfg Config) (*Bot, error) {
	if cfg.URL == "" {
		return nil, ErrNoURL
	}
	if cfg.Token == "" {
		return nil, ErrNoToken
	}
	if cfg.FrameDuration <= 0 {
		cfg.FrameDuration = 20 * time.Millisecond
	}
	if cfg.FrameSize < SyntheticHeaderLen {
		cfg.FrameSize = 160
	}
	if cfg.TrackName == "" {
		cfg.TrackName = "cord07"
	}
	if cfg.MediaMode == "" {
		cfg.MediaMode = MediaCord07
	}
	return &Bot{cfg: cfg}, nil
}

// Identity returns the bot's SFU identity.
func (b *Bot) Identity() string { return b.cfg.Identity }

// Connect joins the room and starts consuming subscribed tracks.
func (b *Bot) Connect(_ context.Context) error {
	cb := &lksdk.RoomCallback{}
	cb.OnTrackSubscribed = func(track *webrtc.TrackRemote, _ *lksdk.RemoteTrackPublication, rp *lksdk.RemoteParticipant) {
		b.remote.Add(1)
		go b.consume(track, rp.Identity())
	}
	room, err := lksdk.ConnectToRoomWithToken(b.cfg.URL, b.cfg.Token, cb, lksdk.WithAutoSubscribe(true))
	if err != nil {
		return err
	}
	b.room = room
	return nil
}

// PublishTrack publishes the synthetic sealed track and starts writing frames.
func (b *Bot) PublishTrack() error {
	if b.room == nil {
		return ErrNotConnected
	}
	track, err := lksdk.NewLocalSampleTrack(webrtc.RTPCodecCapability{
		MimeType:  webrtc.MimeTypeOpus,
		ClockRate: 48000,
		Channels:  2,
	})
	if err != nil {
		return err
	}
	if _, err := b.room.LocalParticipant.PublishTrack(track, &lksdk.TrackPublicationOptions{
		Name:       b.cfg.TrackName,
		Source:     livekit.TrackSource_MICROPHONE,
		DisableDTX: true,
		// Mark the track as GCM-encrypted so an E2EE peer (Armada) runs its
		// frame decryptor on our frames instead of feeding ciphertext to the
		// Opus decoder.
		Encryption: livekit.Encryption_GCM,
	}); err != nil {
		return err
	}
	sealer, err := b.sealer()
	if err != nil {
		return err
	}
	if b.cfg.Tone {
		tone, err := NewOpusToneProvider(sealer, b.cfg.FrameDuration)
		if err != nil {
			return err
		}
		b.provider = tone
	} else {
		b.provider = NewSyntheticProvider(sealer, b.cfg.FrameDuration, b.cfg.FrameSize)
	}
	b.track = track
	return track.StartWrite(b.provider, nil)
}

// sealer builds the local publisher's frame sealer for the configured mode.
func (b *Bot) sealer() (Sealer, error) {
	senderKey, err := voice.SenderKey(b.cfg.MediaKey, b.cfg.Identity)
	if err != nil {
		return nil, err
	}
	if b.cfg.MediaMode == MediaLiveKit {
		return NewLiveKitSealer(senderKey), nil
	}
	return voice.NewFrameSealer(voice.FrameKey(senderKey))
}

// opener returns a function that decrypts a remote frame for identity under
// the configured mode.
func (b *Bot) opener(identity string) (func([]byte) ([]byte, error), error) {
	senderKey, err := voice.SenderKey(b.cfg.MediaKey, identity)
	if err != nil {
		return nil, err
	}
	if b.cfg.MediaMode == MediaLiveKit {
		key := LiveKitFrameKey(senderKey)
		return func(frame []byte) ([]byte, error) { return DecryptLiveKitFrame(key, frame) }, nil
	}
	frameKey := voice.FrameKey(senderKey)
	return func(frame []byte) ([]byte, error) { return voice.OpenFrame(frameKey, frame) }, nil
}

// consume reads RTP from a remote track, unseals each frame under the
// publisher's identity-derived key, and reports it.
func (b *Bot) consume(track *webrtc.TrackRemote, identity string) {
	open, err := b.opener(identity)
	if err != nil {
		b.report(err)
		return
	}
	for {
		pkt, _, err := track.ReadRTP()
		if err != nil {
			return
		}
		plaintext, err := open(pkt.Payload)
		if err != nil {
			// A foreign or malformed frame; keep listening.
			continue
		}
		if b.cfg.OnDecrypted != nil {
			b.cfg.OnDecrypted(identity, plaintext)
		}
		b.decrypted.Add(1)
		frame, err := DecodeSynthetic(plaintext)
		if err != nil {
			// A real client's payload is Opus, not our synthetic frame: in
			// livekit mode a successful E2EE open is the signal, so only our
			// own cord07 frames are held to the synthetic shape.
			if b.cfg.MediaMode != MediaLiveKit {
				b.report(err)
			}
			continue
		}
		b.received.Add(1)
		if b.cfg.OnFrame != nil {
			b.cfg.OnFrame(identity, frame)
		}
	}
}

// WaitForFrames blocks until n frames have been decrypted or ctx is done.
func (b *Bot) WaitForFrames(ctx context.Context, n uint64) error {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if b.received.Load() >= n {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// Received reports how many remote frames have been decrypted and validated
// as our synthetic shape.
func (b *Bot) Received() uint64 { return b.received.Load() }

// Decrypted reports how many remote frames were successfully E2EE-opened,
// including a real client's Opus frames that fail the synthetic check. Against
// Armada this is the interop signal.
func (b *Bot) Decrypted() uint64 { return b.decrypted.Load() }

// RemoteTracks reports how many remote tracks have been subscribed.
func (b *Bot) RemoteTracks() int64 { return b.remote.Load() }

// Sent reports how many frames the local provider has produced (0 before
// publishing).
func (b *Bot) Sent() uint32 {
	if b.provider == nil {
		return 0
	}
	return b.provider.Seq()
}

// LastError returns the most recent recoverable error, if any.
func (b *Bot) LastError() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.lastErr
}

// Disconnect leaves the room. It is safe to call before Connect.
func (b *Bot) Disconnect() {
	if b.room != nil {
		b.room.Disconnect()
	}
}

func (b *Bot) report(err error) {
	if err == nil {
		return
	}
	b.mu.Lock()
	b.lastErr = err
	b.mu.Unlock()
	if b.cfg.OnError != nil {
		b.cfg.OnError(err)
	}
}
