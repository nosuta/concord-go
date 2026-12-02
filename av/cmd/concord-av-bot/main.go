// Command concord-av-bot is the headless CORD-07 participant: it joins a
// Channel's call, announces presence, fetches a token from the broker, and
// exchanges synthetic sealed media over the SFU. It has no user interface.
package main

import (
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/nosuta/concord-go/av/bot"
	"github.com/nosuta/concord-go/client"
	"github.com/nosuta/concord-go/pkg/store/sqlitestore"
	"github.com/nosuta/nostr"
)

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("concord-av-bot", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		storePath  = fs.String("store", defaultStorePath(), "path to the local store database")
		secretHex  = fs.String("secret", os.Getenv("CONCORD_SECRET"), "account secret key (64-char hex; or CONCORD_SECRET)")
		relays     stringList
		community  = fs.String("community", "", "community id (hex)")
		channel    = fs.String("channel", "", "channel id (hex)")
		broker     = fs.String("broker", os.Getenv("CONCORD_BROKER"), "broker origin (required unless --token)")
		tokenFlag  = fs.String("token", "", "pre-minted SFU token (skips the broker)")
		livekitURL = fs.String("livekit-url", os.Getenv("CONCORD_LIVEKIT_URL"), "override the token's SFU URL")
		identity   = fs.String("identity", "", "SFU identity (with --token)")
		duration   = fs.Duration("duration", 30*time.Second, "how long to stay in the call")
		frameSize  = fs.Int("frame-size", 160, "synthetic frame size in bytes")
		frameDur   = fs.Duration("frame-duration", 20*time.Millisecond, "synthetic frame duration")
		media      = fs.String("media", "cord07", "media frame layer: cord07 (raw CORD-07) or livekit (Armada-compatible)")
		tone       = fs.Bool("tone", false, "publish a real 440 Hz Opus tone instead of the synthetic payload")
		record     = fs.String("record", "", "save each remote track as <record>.<identity>.ogg")
		noPublish  = fs.Bool("no-publish", false, "join without publishing media")
		verbose    = fs.Bool("verbose", false, "print every decrypted frame")
	)
	fs.Var(&relays, "relay", "relay URL (repeatable; or CONCORD_RELAYS comma-separated)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *secretHex == "" || *community == "" || *channel == "" {
		fmt.Fprintln(stderr, "error: --secret, --community, and --channel are required")
		return 2
	}
	if len(relays) == 0 {
		relays = splitRelays(os.Getenv("CONCORD_RELAYS"))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := serve(ctx, stdout, stderr, config{
		storePath: *storePath,
		secretHex: *secretHex,
		relays:    []string(relays),
		community: *community,
		channel:   *channel,
		broker:    *broker,
		token:     *tokenFlag,
		livekit:   *livekitURL,
		identity:  *identity,
		duration:  *duration,
		frameSize: *frameSize,
		frameDur:  *frameDur,
		media:     *media,
		tone:      *tone,
		record:    *record,
		noPublish: *noPublish,
		verbose:   *verbose,
	}); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	return 0
}

type config struct {
	storePath string
	secretHex string
	relays    []string
	community string
	channel   string
	broker    string
	token     string
	livekit   string
	identity  string
	duration  time.Duration
	frameSize int
	frameDur  time.Duration
	media     string
	tone      bool
	record    string
	noPublish bool
	verbose   bool
}

func serve(ctx context.Context, stdout, stderr io.Writer, cfg config) error {
	secret, err := nostr.SecretKeyFromHex(cfg.secretHex)
	if err != nil {
		return fmt.Errorf("invalid secret key: %w", err)
	}
	if dir := filepath.Dir(cfg.storePath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	st, err := sqlitestore.Open(cfg.storePath)
	if err != nil {
		return err
	}
	defer st.Close()

	engineCfg := client.Config{Store: st, Relays: cfg.relays}
	var pool *nostr.Pool
	if len(cfg.relays) > 0 {
		pool = nostr.NewPool(nostr.PoolOptions{
			Context: ctx,
			AuthRequiredHandler: func(_ context.Context, ev *nostr.Event) error {
				return ev.Sign(secret)
			},
		})
		engineCfg.Pool = pool
		defer pool.Close("bot shutdown")
	}
	c, err := client.New(engineCfg)
	if err != nil {
		return err
	}
	defer c.Close()
	me, err := c.AddAccount(secret)
	if err != nil {
		return err
	}
	if _, err := c.Restore(ctx); err != nil {
		return err
	}
	session, ok := c.SessionFor(me, parseHex32OrZero(cfg.community))
	if !ok {
		return fmt.Errorf("no session for community %s", cfg.community)
	}
	if err := session.Load(ctx); err != nil && !errors.Is(err, client.ErrNoStore) {
		return err
	}
	// Surface voice presence so a live run shows convergence.
	sub := c.Subscribe()
	defer sub.Close()
	go func() {
		for ev := range sub.Events() {
			p, ok := ev.(client.PresenceEvent)
			if !ok {
				continue
			}
			fmt.Fprintf(stdout, "presence: author=%s joined=%v identity=%s broker=%s verified=%v\n",
				p.Author.Hex(), p.Joined, p.Identity, p.Broker, p.Verified)
		}
	}()
	channelID, err := parseHex32(cfg.channel)
	if err != nil {
		return err
	}
	room, err := session.VoiceRoom(channelID)
	if err != nil {
		return err
	}
	keys, err := session.VoiceKeys(channelID)
	if err != nil {
		return err
	}

	// Resolve a token: pre-minted, or fetched from the broker with a grant.
	access := bot.Token{Token: cfg.token, Identity: cfg.identity, URL: cfg.livekit}
	brokerOrigin := cfg.broker
	if access.Token == "" {
		if brokerOrigin == "" {
			return errors.New("--broker (or --token) is required")
		}
		if err := bot.Probe(ctx, brokerOrigin); err != nil {
			fmt.Fprintf(stderr, "warning: broker probe: %v\n", err)
		}
		fetchCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		access, err = bot.FetchToken(fetchCtx, brokerOrigin, room, keys.Signer.SecretKey)
		cancel()
		if err != nil {
			return err
		}
	}
	if cfg.livekit != "" {
		access.URL = cfg.livekit
	}
	if access.Identity == "" {
		return errors.New("no SFU identity (broker did not assign one and --identity is empty)")
	}
	fmt.Fprintf(stdout, "room: %s\nidentity: %s\nurl: %s\n", room, access.Identity, access.URL)

	var rec *oggRecorder
	if cfg.record != "" {
		rec = newOggRecorder(cfg.record, stderr)
		defer rec.close()
	}

	participant, err := bot.New(bot.Config{
		URL:           access.URL,
		Token:         access.Token,
		Identity:      access.Identity,
		MediaKey:      keys.MediaKey,
		MediaMode:     bot.MediaMode(cfg.media),
		Tone:          cfg.tone,
		FrameSize:     cfg.frameSize,
		FrameDuration: cfg.frameDur,
		OnFrame: func(id string, frame bot.SyntheticFrame) {
			if cfg.verbose {
				fmt.Fprintf(stdout, "frame from %s seq=%d size=%d\n", id, frame.Seq, frame.Size)
			}
		},
		OnDecrypted: func(id string, packet []byte) {
			if rec != nil {
				rec.write(id, packet)
			}
		},
		OnError: func(err error) { fmt.Fprintf(stderr, "bot: %v\n", err) },
	})
	if err != nil {
		return err
	}
	if err := participant.Connect(ctx); err != nil {
		return err
	}
	defer participant.Disconnect()
	if !cfg.noPublish {
		if err := participant.PublishTrack(); err != nil {
			return err
		}
	}

	// Presence rides the Chat Plane; it needs relays and a broker origin.
	// Subscribing (Run) is what lets the bot see other members' presence and
	// their ephemeral wraps.
	if brokerOrigin != "" && len(cfg.relays) > 0 {
		callCtx, cancelCall := context.WithCancel(ctx)
		defer cancelCall()
		go func() { _ = session.Run(callCtx) }()
		go func() {
			_ = session.StartCall(callCtx, client.CallOptions{
				Channel:  channelID,
				Broker:   brokerOrigin,
				Identity: access.Identity,
			})
		}()
	}

	waitCtx, cancel := context.WithTimeout(ctx, cfg.duration)
	defer cancel()

	// Periodic stats so a live run can be watched without stopping the tone.
	stats := time.NewTicker(5 * time.Second)
	defer stats.Stop()
	go func() {
		for {
			select {
			case <-waitCtx.Done():
				return
			case <-stats.C:
				fmt.Fprintf(stdout, "stats: sent=%d decrypted=%d received=%d remote-tracks=%d\n",
					participant.Sent(), participant.Decrypted(), participant.Received(), participant.RemoteTracks())
			}
		}
	}()

	<-waitCtx.Done()
	if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
		fmt.Fprintf(stdout, "done: sent=%d decrypted=%d received=%d remote-tracks=%d\n",
			participant.Sent(), participant.Decrypted(), participant.Received(), participant.RemoteTracks())
		return nil
	}
	// Interrupted: still report what happened.
	fmt.Fprintf(stdout, "interrupted: sent=%d decrypted=%d received=%d remote-tracks=%d\n",
		participant.Sent(), participant.Decrypted(), participant.Received(), participant.RemoteTracks())
	return nil
}

func defaultStorePath() string {
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".concord", "store.db")
	}
	return ".concord.db"
}

func splitRelays(raw string) stringList {
	if raw == "" {
		return nil
	}
	var out stringList
	for _, r := range strings.Split(raw, ",") {
		if r = strings.TrimSpace(r); r != "" {
			out = append(out, r)
		}
	}
	return out
}

func parseHex32(s string) ([32]byte, error) {
	var out [32]byte
	b, err := hex.DecodeString(s)
	if err != nil {
		return out, fmt.Errorf("invalid hex: %w", err)
	}
	if len(b) != len(out) {
		return out, fmt.Errorf("expected 64 hex chars, got %d", len(s))
	}
	copy(out[:], b)
	return out, nil
}

func parseHex32OrZero(s string) [32]byte {
	out, _ := parseHex32(s)
	return out
}
