package bot

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"testing"
	"time"

	"github.com/livekit/protocol/auth"
)

// TestTwoBotsExchangeSealedFrames is a live SFU check: two bots join one
// LiveKit room, each publishes a synthetic track sealed under its own
// identity, and each decrypts the other's frames under the identity-derived
// sender key. It runs both media layers: the raw CORD-07 frame layer and the
// LiveKit GCM frame cryptor Armada uses. It is skipped unless a LiveKit server
// is configured:
//
//	LIVEKIT_URL=ws://localhost:7880 LIVEKIT_API_KEY=devkey LIVEKIT_API_SECRET=secret go test ./bot -run TwoBots -v
func TestTwoBotsExchangeSealedFrames(t *testing.T) {
	url := os.Getenv("LIVEKIT_URL")
	key := os.Getenv("LIVEKIT_API_KEY")
	secret := os.Getenv("LIVEKIT_API_SECRET")
	if url == "" || key == "" || secret == "" {
		t.Skip("set LIVEKIT_URL, LIVEKIT_API_KEY, LIVEKIT_API_SECRET to run the live SFU test")
	}

	for _, mode := range []MediaMode{MediaCord07, MediaLiveKit} {
		t.Run(string(mode), func(t *testing.T) {
			exchangeSealedFrames(t, url, key, secret, mode)
		})
	}
}

func exchangeSealedFrames(t *testing.T, url, key, secret string, mode MediaMode) {
	suffix := randomHex(t, 4)
	room := "cord07-" + suffix
	idA, idB := "bot-a-"+suffix, "bot-b-"+suffix

	var media [32]byte
	if _, err := rand.Read(media[:]); err != nil {
		t.Fatal(err)
	}

	botA := mustBot(t, url, mintToken(t, key, secret, room, idA), idA, media, mode)
	botB := mustBot(t, url, mintToken(t, key, secret, room, idB), idB, media, mode)
	t.Cleanup(botA.Disconnect)
	t.Cleanup(botB.Disconnect)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := botA.Connect(ctx); err != nil {
		t.Fatalf("connect A: %v", err)
	}
	if err := botB.Connect(ctx); err != nil {
		t.Fatalf("connect B: %v", err)
	}
	if err := botA.PublishTrack(); err != nil {
		t.Fatalf("publish A: %v", err)
	}
	if err := botB.PublishTrack(); err != nil {
		t.Fatalf("publish B: %v", err)
	}

	if err := botA.WaitForFrames(ctx, 20); err != nil {
		t.Fatalf("A received %d frames: %v (last error %v)", botA.Received(), err, botA.LastError())
	}
	if err := botB.WaitForFrames(ctx, 20); err != nil {
		t.Fatalf("B received %d frames: %v (last error %v)", botB.Received(), err, botB.LastError())
	}
	if botA.LastError() != nil || botB.LastError() != nil {
		t.Fatalf("recoverable errors: A=%v B=%v", botA.LastError(), botB.LastError())
	}
	t.Logf("mode=%s A sent=%d received=%d tracks=%d; B sent=%d received=%d tracks=%d",
		mode, botA.Sent(), botA.Received(), botA.RemoteTracks(),
		botB.Sent(), botB.Received(), botB.RemoteTracks())
}

func mustBot(t *testing.T, url, token, identity string, media [32]byte, mode MediaMode) *Bot {
	t.Helper()
	b, err := New(Config{
		URL:           url,
		Token:         token,
		Identity:      identity,
		MediaKey:      media,
		MediaMode:     mode,
		FrameSize:     160,
		FrameDuration: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("new bot: %v", err)
	}
	return b
}

func mintToken(t *testing.T, key, secret, room, identity string) string {
	t.Helper()
	token, err := auth.NewAccessToken(key, secret).
		AddGrant(&auth.VideoGrant{Room: room, RoomJoin: true}).
		SetIdentity(identity).
		SetValidFor(10 * time.Minute).
		ToJWT()
	if err != nil {
		t.Fatalf("mint token: %v", err)
	}
	return token
}

func randomHex(t *testing.T, n int) string {
	t.Helper()
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(buf)
}
