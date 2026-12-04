// Command concord-cli is a thin frontend over the client engine. It owns the
// process boundary (flags, files, stdin/stdout, signals) and nothing else: all
// protocol work happens inside client.Client, which this command only wires to
// a SQLite store and a relay pool.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nosuta/concord-go/client"
	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/concord-go/pkg/store/sqlitestore"
	"github.com/nosuta/concord-go/pkg/voice"
	"github.com/nosuta/nostr"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// stringList collects a repeatable string flag.
type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }

func (s *stringList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("concord-cli", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		storePath string
		secretHex string
		relays    stringList
		offline   bool
	)
	fs.StringVar(&storePath, "store", defaultStorePath(), "path to the local store database")
	// Never use the secret as a flag default: PrintDefaults would echo it in
	// usage and on any parse error. The environment fallback is applied after
	// parsing instead.
	fs.StringVar(&secretHex, "secret", "", "account secret key (64-char hex; or CONCORD_SECRET)")
	fs.Var(&relays, "relay", "relay URL (repeatable; or CONCORD_RELAYS comma-separated)")
	fs.BoolVar(&offline, "offline", false, "do not use a relay pool (build and store events locally)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "concord-cli — Concord Protocol command line")
		fmt.Fprintln(stderr, "\nGlobal flags:")
		fs.PrintDefaults()
		fmt.Fprintln(stderr, "\nCommands:")
		fmt.Fprintln(stderr, "  keygen")
		fmt.Fprintln(stderr, "  create      [--name <n>] [--no-genesis] [--offline]")
		fmt.Fprintln(stderr, "  communities")
		fmt.Fprintln(stderr, "  channels    --community <hex>")
		fmt.Fprintln(stderr, "  members     --community <hex>")
		fmt.Fprintln(stderr, "  history     --community <hex> --channel <hex> [--limit <n>]")
		fmt.Fprintln(stderr, "  channel-create --community <hex> --name <name> [--private]")
		fmt.Fprintln(stderr, "  channel-update --community <hex> --channel <hex> [--name <n>] [--private|--public]")
		fmt.Fprintln(stderr, "  channel-delete --community <hex> --channel <hex>")
		fmt.Fprintln(stderr, "  channel-move --community <hex> --channel <hex> (--before <hex>|--after <hex>|--first|--last)")
		fmt.Fprintln(stderr, "  channel-rekey --community <hex> --channel <hex>")
		fmt.Fprintln(stderr, "  send        --community <hex> --channel <hex> --text <text>")
		fmt.Fprintln(stderr, "  metadata    --community <hex> [--name <n>] [--description <d>] [--timer <seconds>] [--relay <url>]")
		fmt.Fprintln(stderr, "  refound     --community <hex> [--remove <pubkey-hex>]...")
		fmt.Fprintln(stderr, "  dissolve    --community <hex>")
		fmt.Fprintln(stderr, "  role-create --community <hex> --name <n> [--permissions <dec>|--perm <name>]... [--position <n>] [--color <n>] [--channel <hex>]")
		fmt.Fprintln(stderr, "  role-update --community <hex> --role <hex> --name <n> [--permissions <dec>|--perm <name>]... [--position <n>] [--color <n>] [--channel <hex>]")
		fmt.Fprintln(stderr, "  roles       --community <hex>")
		fmt.Fprintln(stderr, "  grant       --community <hex> --member <pubkey-hex> [--role <hex>]... [--control-wrap <hex>]")
		fmt.Fprintln(stderr, "  ban         --community <hex> [--member <pubkey-hex>]...")
		fmt.Fprintln(stderr, "  kick        --community <hex> --member <pubkey-hex>")
		fmt.Fprintln(stderr, "  listen      --community <hex> [--all-channels]")
		fmt.Fprintln(stderr, "  call        status|join|leave|token --community <hex> --channel <hex> [--broker <origin>] [--identity <id>] [--watch <duration>]")
		fmt.Fprintln(stderr, "  invite      --community <hex> [--label <l>] [--expires <unix-ms>]")
		fmt.Fprintln(stderr, "  join        --link <url> | --locator <naddr> --fragment <frag> | --bundle-file <path> --token <hex>")
		fmt.Fprintln(stderr, "  discover    [--limit <n>] [--no-resolve] [--json]")
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if secretHex == "" {
		secretHex = os.Getenv("CONCORD_SECRET")
	}
	rest := fs.Args()
	if len(rest) == 0 {
		fs.Usage()
		return 2
	}
	cmd, cmdArgs := rest[0], rest[1:]

	if len(relays) == 0 {
		relays = splitRelays(os.Getenv("CONCORD_RELAYS"))
	}
	// Discover is a public directory with no account-specific relay set:
	// default to the CORD stock relays so it works without an explicit
	// --relay, mirroring Armada's built-in app relays.
	if cmd == "discover" && !offline && len(relays) == 0 {
		relays = stringList(invite.StockRelays)
	}

	ctx := context.Background()
	e := &env{stdout: stdout, stderr: stderr, relays: []string(relays), offline: offline}

	switch cmd {
	case "keygen":
		return e.keygen()
	case "help", "-h", "--help":
		fs.Usage()
		return 0
	}

	if secretHex == "" {
		fmt.Fprintln(stderr, "error: --secret (or CONCORD_SECRET) is required")
		return 2
	}
	if err := e.open(ctx, storePath, secretHex); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	defer e.close()

	switch cmd {
	case "create":
		return e.create(ctx, cmdArgs)
	case "communities":
		return e.communities(ctx)
	case "channels":
		return e.channels(ctx, cmdArgs)
	case "members":
		return e.members(ctx, cmdArgs)
	case "history":
		return e.history(ctx, cmdArgs)
	case "channel-create":
		return e.channelCreate(ctx, cmdArgs)
	case "channel-update":
		return e.channelUpdate(ctx, cmdArgs)
	case "channel-delete":
		return e.channelDelete(ctx, cmdArgs)
	case "channel-move":
		return e.channelMove(ctx, cmdArgs)
	case "channel-rekey":
		return e.channelRekey(ctx, cmdArgs)
	case "send":
		return e.send(ctx, cmdArgs)
	case "metadata":
		return e.metadata(ctx, cmdArgs)
	case "refound":
		return e.refound(ctx, cmdArgs)
	case "dissolve":
		return e.dissolve(ctx, cmdArgs)
	case "role-create":
		return e.roleCreate(ctx, cmdArgs)
	case "role-update":
		return e.roleUpdate(ctx, cmdArgs)
	case "roles":
		return e.roles(ctx, cmdArgs)
	case "grant":
		return e.grant(ctx, cmdArgs)
	case "ban":
		return e.ban(ctx, cmdArgs)
	case "kick":
		return e.kick(ctx, cmdArgs)
	case "listen":
		return e.listen(ctx, cmdArgs)
	case "call":
		return e.call(ctx, cmdArgs)
	case "invite":
		return e.invite(ctx, cmdArgs)
	case "join":
		return e.join(ctx, cmdArgs)
	case "discover":
		return e.discover(ctx, cmdArgs)
	default:
		fmt.Fprintf(stderr, "error: unknown command %q\n", cmd)
		fs.Usage()
		return 2
	}
}

// env carries the process boundary: output writers and the wired engine.
type env struct {
	stdout  io.Writer
	stderr  io.Writer
	relays  []string
	offline bool

	store  *sqlitestore.Store
	pool   *nostr.Pool
	client *client.Client
	me     nostr.PubKey
}

func (e *env) open(ctx context.Context, storePath, secretHex string) error {
	secret, err := nostr.SecretKeyFromHex(secretHex)
	if err != nil {
		return fmt.Errorf("invalid secret key: %w", err)
	}
	if dir := filepath.Dir(storePath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	st, err := sqlitestore.Open(storePath)
	if err != nil {
		return err
	}
	e.store = st

	cfg := client.Config{Store: st, Relays: e.relays}
	// The CLI has no app-level key; the account secret owns the list, so it
	// seals the engine's secret blobs (the Invite List).
	cfg.BlobKey = append([]byte(nil), secret[:]...)
	switch {
	case e.offline:
		cfg.Pool = nullPool{}
	case len(e.relays) > 0:
		e.pool = nostr.NewPool(nostr.PoolOptions{
			Context: ctx,
			AuthRequiredHandler: func(_ context.Context, ev *nostr.Event) error {
				return ev.Sign(secret)
			},
		})
		cfg.Pool = e.pool
	}
	c, err := client.New(cfg)
	if err != nil {
		_ = st.Close()
		return err
	}
	e.client = c
	e.me, err = c.AddAccount(secret)
	if err != nil {
		_ = c.Close()
		return err
	}
	return nil
}

func (e *env) close() {
	if e.client != nil {
		_ = e.client.Close()
	}
	if e.pool != nil {
		e.pool.Close("cli shutdown")
	}
}

// restore loads every persisted session for the account.
func (e *env) restore(ctx context.Context) ([]*client.Session, error) {
	return e.client.Restore(ctx)
}

func (e *env) sessionFor(ctx context.Context, communityHex string) (*client.Session, error) {
	id, err := parseHex32(communityHex)
	if err != nil {
		return nil, err
	}
	if _, err := e.restore(ctx); err != nil {
		return nil, err
	}
	session, ok := e.client.SessionFor(e.me, id)
	if !ok {
		return nil, fmt.Errorf("no session for community %s", communityHex)
	}
	// Fold whatever the store already holds so accessors reflect local
	// history even when this command never syncs (offline, or a run that
	// only reads metadata/channels).
	if err := session.Load(ctx); err != nil && !errors.Is(err, client.ErrNoStore) {
		return nil, err
	}
	return session, nil
}

func (e *env) keygen() int {
	sk := nostr.Generate()
	fmt.Fprintf(e.stdout, "secret: %s\n", sk.Hex())
	fmt.Fprintf(e.stdout, "pubkey: %s\n", sk.Public().Hex())
	return 0
}

func (e *env) create(ctx context.Context, args []string) int {
	fs := e.flagSet("create")
	name := fs.String("name", "community", "genesis community name")
	noGenesis := fs.Bool("no-genesis", false, "create locally without publishing genesis editions")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	session, err := e.client.CreateCommunity(e.me, client.CommunityOptions{Relays: e.relays})
	if err != nil {
		return e.fail("create", err)
	}
	fmt.Fprintf(e.stdout, "%s\n", hex32(session.CommunityID()))
	if *noGenesis {
		return 0
	}
	if e.client.Config().Pool == nil {
		fmt.Fprintln(e.stderr, "note: no relay pool; genesis editions not published (use --offline or --relay)")
		return 0
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := session.PublishGenesis(ctx, *name, e.client.Now()); err != nil {
		return e.fail("create", err)
	}
	return 0
}

func (e *env) communities(ctx context.Context) int {
	sessions, err := e.restore(ctx)
	if err != nil {
		return e.fail("communities", err)
	}
	if len(sessions) == 0 {
		fmt.Fprintln(e.stdout, "(none)")
		return 0
	}
	for _, s := range sessions {
		// Fold stored editions so the community's name is available without a
		// network round-trip.
		_ = s.Load(ctx)
		name := ""
		if meta, ok := s.Metadata(); ok {
			name = "\t" + meta.Name
		}
		fmt.Fprintf(e.stdout, "%s\t%s%s\n", hex32(s.CommunityID()), s.Account().Hex(), name)
	}
	return 0
}

func (e *env) channels(ctx context.Context, args []string) int {
	fs := e.flagSet("channels")
	communityHex := fs.String("community", "", "community id (hex)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	session, err := e.sessionFor(ctx, *communityHex)
	if err != nil {
		return e.fail("channels", err)
	}
	for _, ch := range session.OrderedChannels() {
		kind := "public"
		if ch.Private {
			kind = "private"
		}
		fmt.Fprintf(e.stdout, "%s\t%s\t%s\n", hex32(ch.ID), kind, session.ChannelName(ch.ID))
	}
	return 0
}

func (e *env) members(ctx context.Context, args []string) int {
	fs := e.flagSet("members")
	communityHex := fs.String("community", "", "community id (hex)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	session, err := e.sessionFor(ctx, *communityHex)
	if err != nil {
		return e.fail("members", err)
	}
	for _, pk := range session.Members() {
		fmt.Fprintln(e.stdout, pk.Hex())
	}
	return 0
}

// history prints a channel's stored messages, oldest first, from the local
// store only (no network). Run `listen` once to fill the store.
func (e *env) history(ctx context.Context, args []string) int {
	fs := e.flagSet("history")
	communityHex := fs.String("community", "", "community id (hex)")
	channelHex := fs.String("channel", "", "channel id (hex)")
	limit := fs.Int("limit", 50, "maximum messages to print (0 = all)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *channelHex == "" {
		return e.fail("history", errors.New("--channel is required"))
	}
	session, err := e.sessionFor(ctx, *communityHex)
	if err != nil {
		return e.fail("history", err)
	}
	channelID, err := parseHex32(*channelHex)
	if err != nil {
		return e.fail("history", err)
	}
	messages, err := session.History(ctx, channelID, *limit)
	if err != nil {
		return e.fail("history", err)
	}
	for _, m := range messages {
		suffix := ""
		if m.ExpiresAt > 0 {
			suffix = fmt.Sprintf(" (expires %d)", int64(m.ExpiresAt))
		}
		fmt.Fprintf(e.stdout, "[%s/%s] %s: %s%s\n",
			hex.EncodeToString(m.Community[:]), hex.EncodeToString(m.Channel[:]), m.Author.Hex(), m.Content, suffix)
	}
	return 0
}

func (e *env) channelCreate(ctx context.Context, args []string) int {
	fs := e.flagSet("channel-create")
	communityHex := fs.String("community", "", "community id (hex)")
	name := fs.String("name", "", "channel name")
	private := fs.Bool("private", false, "create a private channel")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	session, err := e.sessionFor(ctx, *communityHex)
	if err != nil {
		return e.fail("channel-create", err)
	}
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{Name: *name, Private: *private}, e.client.Now())
	if err != nil {
		return e.fail("channel-create", err)
	}
	fmt.Fprintf(e.stdout, "%s\n", hex.EncodeToString(ch.ID[:]))
	return 0
}

// channelUpdate renames a channel, flips its visibility, or both (CORD-03 §2).
// Omitted fields keep their current value.
func (e *env) channelUpdate(ctx context.Context, args []string) int {
	fs := e.flagSet("channel-update")
	communityHex := fs.String("community", "", "community id (hex)")
	channelHex := fs.String("channel", "", "channel id (hex)")
	name := fs.String("name", "", "new channel name (default: keep)")
	private := fs.Bool("private", false, "make the channel private")
	public := fs.Bool("public", false, "make the channel public")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *private && *public {
		return e.fail("channel-update", errors.New("--private and --public are mutually exclusive"))
	}
	session, err := e.sessionFor(ctx, *communityHex)
	if err != nil {
		return e.fail("channel-update", err)
	}
	channelID, err := parseHex32(*channelHex)
	if err != nil {
		return e.fail("channel-update", err)
	}
	var current community.Channel
	found := false
	for _, ch := range session.Channels() {
		if ch.ID == channelID {
			current, found = ch, true
			break
		}
	}
	if !found {
		return e.fail("channel-update", fmt.Errorf("unknown channel %s", *channelHex))
	}
	def := community.ChannelDefinition{Name: *name, Private: current.Private}
	if *name == "" {
		def.Name = session.ChannelName(channelID)
	}
	switch {
	case *private:
		def.Private = true
	case *public:
		def.Private = false
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if _, err := session.UpdateChannel(ctx, channelID, def, e.client.Now()); err != nil {
		return e.fail("channel-update", err)
	}
	return 0
}

func (e *env) channelDelete(ctx context.Context, args []string) int {
	fs := e.flagSet("channel-delete")
	communityHex := fs.String("community", "", "community id (hex)")
	channelHex := fs.String("channel", "", "channel id (hex)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	session, err := e.sessionFor(ctx, *communityHex)
	if err != nil {
		return e.fail("channel-delete", err)
	}
	channelID, err := parseHex32(*channelHex)
	if err != nil {
		return e.fail("channel-delete", err)
	}
	if err := session.DeleteChannel(ctx, channelID, e.client.Now()); err != nil {
		return e.fail("channel-delete", err)
	}
	return 0
}

// channelRekey rotates a private channel's key to the next epoch and delivers
// it only to members who may view the channel (CORD-03 §2). Use it after a link
// that carried the channel's key leaked: revoking the link does not revoke the
// key, the rotation does.
func (e *env) channelRekey(ctx context.Context, args []string) int {
	fs := e.flagSet("channel-rekey")
	communityHex := fs.String("community", "", "community id (hex)")
	channelHex := fs.String("channel", "", "private channel id (hex)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	session, err := e.sessionFor(ctx, *communityHex)
	if err != nil {
		return e.fail("channel-rekey", err)
	}
	channelID, err := parseHex32(*channelHex)
	if err != nil {
		return e.fail("channel-rekey", err)
	}
	epoch, err := session.RotateChannelKey(ctx, channelID, e.client.Now())
	if err != nil {
		return e.fail("channel-rekey", err)
	}
	fmt.Fprintf(e.stdout, "epoch: %d\n", epoch)
	return 0
}

// channelMove reorders a channel by minting a fractional index and publishing
// a single channel edition (CORD-03 §2); it does not renumber the others.
func (e *env) channelMove(ctx context.Context, args []string) int {
	fs := e.flagSet("channel-move")
	communityHex := fs.String("community", "", "community id (hex)")
	channelHex := fs.String("channel", "", "channel id (hex) to move")
	beforeHex := fs.String("before", "", "place immediately before this channel id (hex)")
	afterHex := fs.String("after", "", "place immediately after this channel id (hex)")
	first := fs.Bool("first", false, "move to the top")
	last := fs.Bool("last", false, "move to the bottom")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	chosen := 0
	for _, set := range []bool{*beforeHex != "", *afterHex != "", *first, *last} {
		if set {
			chosen++
		}
	}
	if chosen != 1 {
		return e.fail("channel-move", errors.New("exactly one of --before, --after, --first, --last is required"))
	}
	session, err := e.sessionFor(ctx, *communityHex)
	if err != nil {
		return e.fail("channel-move", err)
	}
	chID, err := parseHex32(*channelHex)
	if err != nil {
		return e.fail("channel-move", err)
	}
	// Resolve neighbors against the other channels in display order, so moving
	// a channel already at an edge is a no-op rather than "next to itself".
	ids := make([][32]byte, 0)
	for _, ch := range session.OrderedChannels() {
		if ch.ID != chID {
			ids = append(ids, ch.ID)
		}
	}
	var before, after [32]byte
	switch {
	case *first:
		if len(ids) > 0 {
			after = ids[0]
		}
	case *last:
		if len(ids) > 0 {
			before = ids[len(ids)-1]
		}
	case *beforeHex != "":
		target, err := parseHex32(*beforeHex)
		if err != nil {
			return e.fail("channel-move", err)
		}
		i := indexOfID(ids, target)
		if i < 0 {
			return e.fail("channel-move", fmt.Errorf("unknown --before channel %s", *beforeHex))
		}
		after = target
		if i > 0 {
			before = ids[i-1]
		}
	case *afterHex != "":
		target, err := parseHex32(*afterHex)
		if err != nil {
			return e.fail("channel-move", err)
		}
		i := indexOfID(ids, target)
		if i < 0 {
			return e.fail("channel-move", fmt.Errorf("unknown --after channel %s", *afterHex))
		}
		before = target
		if i+1 < len(ids) {
			after = ids[i+1]
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := session.MoveChannel(ctx, chID, before, after, e.client.Now()); err != nil {
		return e.fail("channel-move", err)
	}
	return 0
}

func indexOfID(ids [][32]byte, want [32]byte) int {
	for i, id := range ids {
		if id == want {
			return i
		}
	}
	return -1
}

func (e *env) send(ctx context.Context, args []string) int {
	fs := e.flagSet("send")
	communityHex := fs.String("community", "", "community id (hex)")
	channelHex := fs.String("channel", "", "channel id (hex)")
	text := fs.String("text", "", "message text")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	session, err := e.sessionFor(ctx, *communityHex)
	if err != nil {
		return e.fail("send", err)
	}
	channelID, err := parseHex32(*channelHex)
	if err != nil {
		return e.fail("send", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if _, err := session.SendMessage(ctx, channelID, *text, e.client.Now()); err != nil {
		return e.fail("send", err)
	}
	return 0
}

// metadata publishes a Community-metadata edition, including the CORD-08
// disappearing-messages timer.
func (e *env) metadata(ctx context.Context, args []string) int {
	fs := e.flagSet("metadata")
	communityHex := fs.String("community", "", "community id (hex)")
	name := fs.String("name", "", "community name")
	description := fs.String("description", "", "community description")
	timer := fs.Uint64("timer", 0, "disappearing-messages timer in seconds (CORD-08; 0 = off)")
	var relays stringList
	fs.Var(&relays, "relay", "community relay URL to advertise (repeatable)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	session, err := e.sessionFor(ctx, *communityHex)
	if err != nil {
		return e.fail("metadata", err)
	}
	meta, _ := session.Metadata()
	if *name != "" {
		meta.Name = *name
	}
	if *description != "" {
		meta.Description = *description
	}
	if len(relays) > 0 {
		meta.Relays = []string(relays)
	}
	if meta.Name == "" {
		return e.fail("metadata", errors.New("--name is required for a community with no metadata"))
	}
	meta.MessageExpiration = *timer
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := session.SetMetadata(ctx, meta, e.client.Now()); err != nil {
		return e.fail("metadata", err)
	}
	return 0
}

func (e *env) listen(ctx context.Context, args []string) int {
	fs := e.flagSet("listen")
	communityHex := fs.String("community", "", "community id (hex)")
	allChannels := fs.Bool("all-channels", false, "also sync every channel's Chat plane (default: state planes only)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	session, err := e.sessionFor(ctx, *communityHex)
	if err != nil {
		return e.fail("listen", err)
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()

	// Catch up before going live so the folded Control Plane names the
	// public channels to subscribe to, then stream. State planes are enough;
	// per-channel history is read on demand. --all-channels additionally pulls
	// every channel's Chat plane (the explicit sync-everything pass).
	syncCtx, cancelSync := context.WithTimeout(ctx, 90*time.Second)
	var syncErr error
	if *allChannels {
		_, syncErr = session.Sync(syncCtx)
	} else {
		_, syncErr = session.SyncState(syncCtx)
	}
	if syncErr != nil {
		fmt.Fprintf(e.stderr, "warning: initial sync: %v\n", syncErr)
	}
	cancelSync()

	sub := e.client.Subscribe()
	defer sub.Close()
	go func() {
		for ev := range sub.Events() {
			e.printEvent(ev)
		}
	}()
	// A frontend with no live relay set (--offline, or a session created without
	// relays) has nothing to subscribe to, so the catch-up above is the whole
	// job. Run keeps its subscription loop alive and retries after a relay
	// CLOSEs, so waiting here would never return.
	if e.offline || len(session.Relays()) == 0 {
		fmt.Fprintln(e.stderr, "note: no live relays; exiting after the catch-up")
		return 0
	}
	if err := session.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return e.fail("listen", err)
	}
	return 0
}

// call implements the presence-only CORD-07 subcommands. No media is
// handled: join/leave publish signed presence, and status renders the room
// name plus the participants observed while listening.
func (e *env) call(ctx context.Context, args []string) int {
	if len(args) == 0 {
		return e.fail("call", errors.New("usage: call status|join|leave"))
	}
	verb, flagArgs := args[0], args[1:]
	fs := e.flagSet("call")
	communityHex := fs.String("community", "", "community id (hex)")
	channelHex := fs.String("channel", "", "channel id (hex)")
	broker := fs.String("broker", "", "broker origin (required for join; optional for status)")
	identity := fs.String("identity", "", "SFU identity (join; default random)")
	watch := fs.Duration("watch", 3*time.Second, "status: how long to listen for presence")
	if err := fs.Parse(flagArgs); err != nil {
		return 2
	}
	if *channelHex == "" {
		return e.fail("call", errors.New("--channel is required"))
	}
	session, err := e.sessionFor(ctx, *communityHex)
	if err != nil {
		return e.fail("call", err)
	}
	channelID, err := parseHex32(*channelHex)
	if err != nil {
		return e.fail("call", err)
	}
	switch verb {
	case "leave":
		callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		if err := session.LeaveCall(callCtx, channelID); err != nil {
			return e.fail("call", err)
		}
		fmt.Fprintln(e.stdout, "left")
		return 0
	case "status":
		return e.callStatus(ctx, session, channelID, *broker, *watch)
	case "token":
		return e.callToken(ctx, session, channelID, *broker)
	case "join":
		return e.callJoin(ctx, session, channelID, *broker, *identity)
	default:
		return e.fail("call", errors.New("usage: call status|join|leave|token"))
	}
}

func (e *env) callStatus(ctx context.Context, session *client.Session, channelID [32]byte, broker string, watch time.Duration) int {
	room, err := session.VoiceRoom(channelID)
	if err != nil {
		return e.fail("call", err)
	}
	fmt.Fprintf(e.stdout, "room: %s\n", room)

	if watch > 0 {
		// Presence is ephemeral, so a caller must listen before it can see
		// anyone; one heartbeat interval (30s) is the spec's empty-room wait.
		listenCtx, cancel := context.WithTimeout(ctx, watch)
		_ = session.Run(listenCtx)
		cancel()
	}
	parts := session.CallParticipants(channelID, e.client.Now())
	if len(parts) == 0 {
		fmt.Fprintln(e.stdout, "participants: (none)")
	} else {
		for _, p := range parts {
			status := "unverified"
			if p.Verified {
				status = "verified"
			}
			fmt.Fprintf(e.stdout, "participant: %s\t%s\t%s\t%s\n", p.Author.Hex(), p.Identity, p.Broker, status)
		}
	}
	if broker != "" {
		conv, err := session.CallRendezvous(channelID, broker, e.client.Now())
		if err != nil {
			return e.fail("call", err)
		}
		fmt.Fprintf(e.stdout, "rendezvous: %s\n", conv.Target)
	}
	return 0
}

func (e *env) callJoin(ctx context.Context, session *client.Session, channelID [32]byte, broker, identity string) int {
	if broker == "" {
		return e.fail("call", errors.New("--broker is required to join"))
	}
	if identity == "" {
		var raw [16]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return e.fail("call", err)
		}
		identity = hex.EncodeToString(raw[:])
	}
	room, err := session.VoiceRoom(channelID)
	if err != nil {
		return e.fail("call", err)
	}
	keys, err := session.VoiceKeys(channelID)
	if err != nil {
		return e.fail("call", err)
	}
	conv, err := session.CallRendezvous(channelID, broker, e.client.Now())
	if err != nil {
		return e.fail("call", err)
	}
	if conv.Migrate {
		fmt.Fprintf(e.stderr, "note: converging on %s\n", conv.Target)
	}
	// Fetch the broker-assigned SFU identity; presence still works with a
	// local identity if the broker is unreachable (blindness fallback).
	probeCtx, cancelProbe := context.WithTimeout(ctx, 10*time.Second)
	if err := probeBroker(probeCtx, conv.Target); err != nil {
		fmt.Fprintf(e.stderr, "warning: broker capability probe failed: %v\n", err)
	}
	cancelProbe()
	joinCtx, cancelJoin := context.WithTimeout(ctx, 15*time.Second)
	grant, grantErr := fetchBrokerToken(joinCtx, conv.Target, room, keys.Signer.SecretKey)
	cancelJoin()
	if grantErr != nil {
		fmt.Fprintf(e.stderr, "warning: broker token unavailable (%v); using local identity\n", grantErr)
	} else {
		identity = grant.Identity
		fmt.Fprintf(e.stdout, "token: %s\nurl: %s\n", grant.Token, grant.URL)
	}
	fmt.Fprintf(e.stdout, "room: %s\nidentity: %s\nbroker: %s\n", room, identity, conv.Target)

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	sub := e.client.Subscribe()
	defer sub.Close()
	go func() {
		for ev := range sub.Events() {
			e.printEvent(ev)
		}
	}()
	go func() { _ = session.Run(ctx) }()

	err = session.StartCall(ctx, client.CallOptions{Channel: channelID, Broker: conv.Target, Identity: identity})
	if err != nil && !errors.Is(err, context.Canceled) {
		return e.fail("call", err)
	}
	return 0
}

// brokerToken is the CORD-07 §2 broker response.
type brokerToken struct {
	Token    string `json:"token"`
	URL      string `json:"url"`
	Identity string `json:"identity"`
}

// callToken requests an SFU token from a broker, proving possession of the
// Channel's voice_key with a NIP-98 grant (CORD-07 §2). It verifies and
// prints the grant only; no media is involved.
func (e *env) callToken(ctx context.Context, session *client.Session, channelID [32]byte, broker string) int {
	if broker == "" {
		return e.fail("call", errors.New("--broker is required"))
	}
	keys, err := session.VoiceKeys(channelID)
	if err != nil {
		return e.fail("call", err)
	}
	room, err := session.VoiceRoom(channelID)
	if err != nil {
		return e.fail("call", err)
	}
	reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := probeBroker(reqCtx, broker); err != nil {
		fmt.Fprintf(e.stderr, "warning: broker capability probe failed: %v\n", err)
	}
	grant, err := fetchBrokerToken(reqCtx, broker, room, keys.Signer.SecretKey)
	if err != nil {
		return e.fail("call", err)
	}
	fmt.Fprintf(e.stdout, "token: %s\nurl: %s\nidentity: %s\n", grant.Token, grant.URL, grant.Identity)
	return 0
}

// fetchBrokerToken signs a grant with voice_key.sk and fetches the room's
// token from the broker.
func fetchBrokerToken(ctx context.Context, brokerOrigin, room string, sk nostr.SecretKey) (brokerToken, error) {
	origin, err := voice.Origin(brokerOrigin)
	if err != nil {
		return brokerToken{}, err
	}
	url := origin + "/.well-known/concord/av/" + room
	ev, err := voice.GrantEvent(sk, url, http.MethodGet, nostr.Timestamp(time.Now().Unix()))
	if err != nil {
		return brokerToken{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return brokerToken{}, err
	}
	req.Header.Set("Authorization", voice.AuthHeader(ev))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return brokerToken{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return brokerToken{}, fmt.Errorf("broker returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out brokerToken
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return brokerToken{}, err
	}
	if out.Token == "" || out.Identity == "" {
		return brokerToken{}, errors.New("broker response missing token or identity")
	}
	return out, nil
}

// probeBroker checks the capability endpoint (204) before trusting a broker.
func probeBroker(ctx context.Context, brokerOrigin string) error {
	origin, err := voice.Origin(brokerOrigin)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/.well-known/concord/av", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("broker probe returned %d", resp.StatusCode)
	}
	return nil
}

func (e *env) invite(ctx context.Context, args []string) int {
	fs := e.flagSet("invite")
	communityHex := fs.String("community", "", "community id (hex)")
	label := fs.String("label", "", "link label")
	expires := fs.Int64("expires", 0, "expiry as unix milliseconds")
	base := fs.String("base", "", "link base URL (adds a shareable <base>/invite/<naddr>#<fragment> line)")
	list := fs.Bool("list", false, "list the links this account minted")
	refresh := fs.String("refresh", "", "refresh the link with this signer pubkey (hex)")
	revoke := fs.String("revoke", "", "revoke the link with this signer pubkey (hex)")
	forget := fs.String("forget", "", "remove this signer from the Registry when its secret is lost (orphan)")
	prune := fs.Bool("prune", false, "retire this community's expired links and drop them from the Registry")
	rotate := fs.Bool("rotate", true, "on revoke, rotate the keys of private channels the link vended (--rotate=false to keep them)")
	var channels stringList
	fs.Var(&channels, "channel", "private channel id (hex) whose key the link vends; repeatable; none = public channels only")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	session, err := e.sessionFor(ctx, *communityHex)
	if err != nil {
		return e.fail("invite", err)
	}
	switch {
	case *list:
		return e.listInvites(ctx, session)
	case *refresh != "":
		return e.refreshInvite(ctx, session, *refresh)
	case *revoke != "":
		return e.revokeInvite(ctx, session, *revoke, *rotate)
	case *forget != "":
		return e.forgetInvite(ctx, session, *forget)
	case *prune:
		return e.pruneInvites(ctx, session)
	}
	selected := make([][32]byte, 0, len(channels))
	for _, raw := range channels {
		id, err := parseHex32(strings.TrimSpace(raw))
		if err != nil {
			return e.fail("invite", err)
		}
		selected = append(selected, id)
	}
	created, err := session.CreateInvite(ctx, client.InviteOptions{
		Label:     *label,
		ExpiresAt: *expires,
		Channels:  selected,
	}, e.client.Now())
	if err != nil {
		return e.fail("invite", err)
	}
	eventJSON, err := json.Marshal(created.Event)
	if err != nil {
		return e.fail("invite", err)
	}
	fmt.Fprintf(e.stdout, "token: %s\n", hex.EncodeToString(created.Token[:]))
	fmt.Fprintf(e.stdout, "locator: %s\n", created.Locator)
	fmt.Fprintf(e.stdout, "fragment: %s\n", created.Fragment)
	fmt.Fprintf(e.stdout, "signer: %s\n", created.LinkSigner.Public().Hex())
	if *base != "" {
		fmt.Fprintf(e.stdout, "link: %s\n", invite.Link(*base, created.LinkSigner.Public(), e.relays, created.Fragment))
	}
	fmt.Fprintf(e.stdout, "bundle-event: %s\n", eventJSON)
	return 0
}

// listInvites prints this account's persisted links for the session's
// community, newest first, with the epoch each was last sealed at. A link
// behind the community's current epoch needs --refresh to keep carrying new
// joiners (CORD-06 §3).
func (e *env) listInvites(ctx context.Context, session *client.Session) int {
	list, err := e.client.LoadInviteList(ctx, e.me)
	if err != nil {
		return e.fail("invite", err)
	}
	now := int64(e.client.Now())
	epoch := session.Access().RootEpoch
	names := map[[32]byte]string{}
	for _, ch := range session.ActiveChannels() {
		names[ch.ChannelID] = ch.Name
	}
	joined := map[string]client.InviteJoinCount{}
	for _, count := range session.InviteJoinCounts() {
		if count.Creator == e.me {
			joined[count.Label] = count
		}
	}
	var rows []invite.InviteEntry
	for _, entry := range list.Entries {
		if entry.CommunityID != session.CommunityID() {
			continue
		}
		if _, ok := list.Find(entry.Token); !ok {
			continue // tombstoned by an older list edition
		}
		rows = append(rows, entry)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].CreatedAt > rows[j].CreatedAt })
	for _, entry := range rows {
		state := "live"
		if entry.ExpiresAt != 0 && now >= entry.ExpiresAt {
			state = "expired"
		}
		if entry.Epoch < epoch {
			state += ", needs refresh"
		}
		label := entry.Label
		if label == "" {
			label = "-"
		}
		count := joined[entry.Label]
		fmt.Fprintf(e.stdout, "%s %s epoch=%d created=%d channels=%s joined=%d/%d state=%s\n",
			entry.SignerSK.Public().Hex(), label, entry.Epoch, entry.CreatedAt,
			formatChannelNames(entry.Channels(), names), count.Members, count.Total, state)
	}
	// A Registry entry with no local list entry is an orphan: its secret is
	// gone, so it can only be forgotten. Print it so --forget has a target.
	local := make(map[nostr.PubKey]bool, len(rows))
	for _, entry := range rows {
		local[entry.SignerSK.Public()] = true
	}
	for _, link := range session.InviteLinksByCreator() {
		if link.Creator != e.me || local[link.Signer] {
			continue
		}
		fmt.Fprintf(e.stdout, "%s - epoch=- created=0 channels=- joined=0/0 state=orphan\n", link.Signer.Hex())
	}
	return 0
}

// formatChannelNames renders a link's private-channel selection by the names
// this community currently folds. A channel the community no longer has, or
// one not yet named, falls back to the id prefix.
func formatChannelNames(ids [][32]byte, names map[[32]byte]string) string {
	if len(ids) == 0 {
		return "-"
	}
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		name := names[id]
		if name == "" {
			name = hex.EncodeToString(id[:])[:8]
		}
		parts = append(parts, name)
	}
	return strings.Join(parts, ",")
}

// refreshInvite re-seals a minted link at the current epoch. The URL does not
// change, so it can be re-shared as-is.
func (e *env) refreshInvite(ctx context.Context, session *client.Session, signerHex string) int {
	signer, err := nostr.PubKeyFromHex(strings.TrimSpace(signerHex))
	if err != nil {
		return e.fail("invite", err)
	}
	refreshed, err := session.RefreshInvite(ctx, signer, e.client.Now())
	if err != nil {
		return e.fail("invite", err)
	}
	fmt.Fprintf(e.stdout, "signer: %s\n", signer.Hex())
	fmt.Fprintf(e.stdout, "link: %s\n", refreshed.URL())
	fmt.Fprintf(e.stdout, "epoch: %d\n", refreshed.Bundle.RootEpoch)
	return 0
}

// revokeInvite tombstones a minted link, resolving its signer secret from the
// persisted Invite List, and by default rotates the private channel keys the
// link vended so copies already extracted stop decrypting new messages.
func (e *env) revokeInvite(ctx context.Context, session *client.Session, signerHex string, rotate bool) int {
	signer, err := nostr.PubKeyFromHex(strings.TrimSpace(signerHex))
	if err != nil {
		return e.fail("invite", err)
	}
	list, err := e.client.LoadInviteList(ctx, e.me)
	if err != nil {
		return e.fail("invite", err)
	}
	for _, entry := range list.Entries {
		if entry.SignerSK.Public() != signer || entry.CommunityID != session.CommunityID() {
			continue
		}
		result, err := session.RevokeInvite(ctx, entry.SignerSK, client.RevokeOptions{
			RotateChannels: rotate,
		}, e.client.Now())
		if err != nil {
			return e.fail("invite", err)
		}
		fmt.Fprintf(e.stdout, "revoked: %s\n", signer.Hex())
		if result.DiscoverUnlisted > 0 {
			fmt.Fprintf(e.stdout, "unlisted: %d\n", result.DiscoverUnlisted)
		}
		ids := make([][32]byte, 0, len(result.Rotated)+len(result.Skipped))
		for id := range result.Rotated {
			ids = append(ids, id)
		}
		for id := range result.Skipped {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool {
			return bytes.Compare(ids[i][:], ids[j][:]) < 0
		})
		for _, id := range ids {
			if epoch, ok := result.Rotated[id]; ok {
				fmt.Fprintf(e.stdout, "rotated: %x epoch=%d\n", id, epoch)
				continue
			}
			fmt.Fprintf(e.stderr, "not rotated: %x: %v\n", id, result.Skipped[id])
		}
		for _, signer := range result.Refreshed {
			fmt.Fprintf(e.stdout, "refreshed: %s\n", signer.Hex())
		}
		failed := make([]nostr.PubKey, 0, len(result.RefreshFailed))
		for signer := range result.RefreshFailed {
			failed = append(failed, signer)
		}
		sort.Slice(failed, func(i, j int) bool { return failed[i].Hex() < failed[j].Hex() })
		for _, signer := range failed {
			fmt.Fprintf(e.stderr, "refresh failed: %s: %v\n", signer.Hex(), result.RefreshFailed[signer])
		}
		return 0
	}
	return e.fail("invite", errors.New("no link with that signer in this account's invite list"))
}

// forgetInvite removes an orphaned signer from this account's Registry when the
// link's secret is gone. The bundle itself cannot be revoked; forgetting stops
// the stale entry from keeping the Community Public.
// pruneInvites retires this community's expired links. Expiry refuses new
// joins, but the Registry still lists the signer, so the Community would keep
// reading as Public until the link is pruned.
func (e *env) pruneInvites(ctx context.Context, session *client.Session) int {
	result, err := session.PruneExpiredInvites(ctx, e.client.Now())
	if err != nil {
		return e.fail("invite", err)
	}
	if len(result.Pruned) == 0 {
		fmt.Fprintln(e.stdout, "no expired links")
		return 0
	}
	for _, signer := range result.Pruned {
		if failure := result.RegistryFailed[signer]; failure != nil {
			fmt.Fprintf(e.stderr, "pruned locally, registry update failed: %s: %v\n",
				signer.Hex(), failure)
			continue
		}
		fmt.Fprintf(e.stdout, "pruned: %s\n", signer.Hex())
	}
	if result.DiscoverUnlisted > 0 {
		fmt.Fprintf(e.stdout, "unlisted: %d\n", result.DiscoverUnlisted)
	}
	return 0
}

func (e *env) forgetInvite(ctx context.Context, session *client.Session, signerHex string) int {
	signer, err := nostr.PubKeyFromHex(strings.TrimSpace(signerHex))
	if err != nil {
		return e.fail("invite", err)
	}
	if err := session.ForgetInviteLink(ctx, signer, e.client.Now()); err != nil {
		return e.fail("invite", err)
	}
	fmt.Fprintf(e.stdout, "forgot: %s\n", signer.Hex())
	return 0
}

func (e *env) join(ctx context.Context, args []string) int {
	fs := e.flagSet("join")
	bundleFile := fs.String("bundle-file", "", "path to the bundle event JSON")
	tokenHex := fs.String("token", "", "link token (hex)")
	link := fs.String("link", "", "shareable invite link URL (<base>/invite/<naddr>#<fragment>)")
	locator := fs.String("locator", "", "invite-bundle naddr locator")
	fragment := fs.String("fragment", "", "link fragment carrying the token codec")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	switch {
	case *link != "":
		bundle, err := e.client.ResolveLink(ctx, *link, nostr.SubscriptionOptions{})
		if err != nil {
			return e.fail("join", err)
		}
		return e.acceptInvite(ctx, bundle)
	case *locator != "" || *fragment != "":
		if *locator == "" || *fragment == "" {
			return e.fail("join", errors.New("--locator and --fragment must be given together"))
		}
		bundle, err := e.client.ResolveInvite(ctx, *locator, *fragment, nostr.SubscriptionOptions{})
		if err != nil {
			return e.fail("join", err)
		}
		return e.acceptInvite(ctx, bundle)
	default:
		raw, err := os.ReadFile(*bundleFile)
		if err != nil {
			return e.fail("join", err)
		}
		var event nostr.Event
		if err := json.Unmarshal(raw, &event); err != nil {
			return e.fail("join", fmt.Errorf("bundle event is not valid JSON: %w", err))
		}
		token, err := hex.DecodeString(*tokenHex)
		if err != nil {
			return e.fail("join", err)
		}
		bundle, err := invite.OpenBundleEvent(event, token)
		if err != nil {
			return e.fail("join", err)
		}
		return e.acceptInvite(ctx, bundle)
	}
}

// acceptInvite opens a session from a validated bundle and publishes the
// Guestbook Join.
func (e *env) acceptInvite(ctx context.Context, bundle invite.Bundle) int {
	session, err := e.client.Join(ctx, e.me, bundle, e.client.Now())
	if err != nil {
		return e.fail("join", err)
	}
	fmt.Fprintf(e.stdout, "%s\n", hex32(session.CommunityID()))
	return 0
}

// discoverJSONRow is the --json shape of one Discover listing.
type discoverJSONRow struct {
	LinkSigner   string   `json:"link_signer"`
	Link         string   `json:"link"`
	EventID      string   `json:"event_id"`
	CreatedAt    int64    `json:"created_at"`
	CommunityID  string   `json:"community_id,omitempty"`
	Name         string   `json:"name,omitempty"`
	Owner        string   `json:"owner,omitempty"`
	Channels     int      `json:"channels,omitempty"`
	Relays       []string `json:"relays,omitempty"`
	ExpiresAt    int64    `json:"expires_at,omitempty"`
	ResolveError string   `json:"resolve_error,omitempty"`
}

// discover lists public Concord communities announced to Armada's Discover
// directory (kind-3314 events carrying invite links), newest first. With
// resolution on (the default) each link's encrypted bundle is fetched and
// decrypted so the community's name, owner and channel count are shown.
func (e *env) discover(ctx context.Context, args []string) int {
	fs := e.flagSet("discover")
	limit := fs.Int("limit", client.DefaultDiscoverLimit, "maximum announcements to request per relay")
	noResolve := fs.Bool("no-resolve", false, "list links only; do not fetch and decrypt bundles for names")
	asJSON := fs.Bool("json", false, "emit a JSON array instead of tab-separated lines")
	publish := fs.String("publish", "", "publish this shareable invite link as a Discover listing")
	unlist := fs.String("unlist", "", "unlist the announcement with this event id (hex)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if e.offline || e.client.Config().Pool == nil {
		return e.fail("discover", errors.New("discover needs relays; omit --offline and pass --relay or set CONCORD_RELAYS"))
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	switch {
	case *publish != "":
		ev, err := e.client.PublishDiscoverListing(ctx, e.me, *publish, e.client.Now())
		if err != nil {
			return e.fail("discover", err)
		}
		fmt.Fprintf(e.stdout, "event: %s\n", ev.ID.Hex())
		return 0
	case *unlist != "":
		id, err := nostr.IDFromHex(strings.TrimSpace(*unlist))
		if err != nil {
			return e.fail("discover", err)
		}
		if _, err := e.client.RemoveDiscoverListing(ctx, e.me, id, e.client.Now()); err != nil {
			return e.fail("discover", err)
		}
		fmt.Fprintf(e.stdout, "unlisted: %s\n", id.Hex())
		return 0
	}
	invites, err := e.client.DiscoverInvites(ctx, client.DiscoverOptions{Limit: *limit, Resolve: !*noResolve})
	if err != nil {
		return e.fail("discover", err)
	}
	if *asJSON {
		return e.discoverJSON(invites)
	}
	for _, inv := range invites {
		community, owner, name := "-", "-", "-"
		if b := inv.Bundle; b != nil {
			community = hex32(b.CommunityID)
			owner = b.Owner.Hex()
			if b.Name != "" {
				name = b.Name
			}
		}
		fmt.Fprintf(e.stdout, "%s\t%s\t%s\t%s\t%s\n",
			inv.LinkSigner.Hex(), community, owner, name, inv.Link)
	}
	if len(invites) == 0 {
		fmt.Fprintln(e.stdout, "(none)")
	}
	return 0
}

// discoverJSON renders the listings as a JSON array for scripting.
func (e *env) discoverJSON(invites []client.DiscoveredInvite) int {
	rows := make([]discoverJSONRow, 0, len(invites))
	for _, inv := range invites {
		row := discoverJSONRow{
			LinkSigner: inv.LinkSigner.Hex(),
			Link:       inv.Link,
			EventID:    inv.Announcement.ID.Hex(),
			CreatedAt:  int64(inv.Announcement.CreatedAt),
		}
		if inv.ResolveErr != nil {
			row.ResolveError = inv.ResolveErr.Error()
		}
		if b := inv.Bundle; b != nil {
			row.CommunityID = hex32(b.CommunityID)
			row.Name = b.Name
			row.Owner = b.Owner.Hex()
			row.Channels = len(b.Channels)
			row.Relays = b.Relays
			row.ExpiresAt = b.ExpiresAt
		}
		rows = append(rows, row)
	}
	enc := json.NewEncoder(e.stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(rows); err != nil {
		return e.fail("discover", err)
	}
	return 0
}

// refound rolls the Community to the next epoch, cutting off removed members
// (CORD-06 §3).
func (e *env) refound(ctx context.Context, args []string) int {
	fs := e.flagSet("refound")
	communityHex := fs.String("community", "", "community id (hex)")
	var remove stringList
	fs.Var(&remove, "remove", "member pubkey (hex) to cut off; repeatable")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	session, err := e.sessionFor(ctx, *communityHex)
	if err != nil {
		return e.fail("refound", err)
	}
	removed := make([]nostr.PubKey, 0, len(remove))
	for _, hexPK := range remove {
		pk, err := nostr.PubKeyFromHex(hexPK)
		if err != nil {
			return e.fail("refound", err)
		}
		removed = append(removed, pk)
	}
	// A refounding derives its recipient set from the folded Guestbook, so
	// catch up the state planes first when a pool is available. Chat is
	// irrelevant here and would make a large community pay for every channel.
	if e.client.Config().Pool != nil {
		syncCtx, cancelSync := context.WithTimeout(ctx, 90*time.Second)
		if _, err := session.SyncState(syncCtx); err != nil {
			fmt.Fprintf(e.stderr, "warning: pre-refound sync: %v\n", err)
		}
		cancelSync()
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	newAccess, err := session.Refound(ctx, client.RefoundOptions{Removed: removed, At: e.client.Now()})
	if err != nil {
		return e.fail("refound", err)
	}
	fmt.Fprintf(e.stdout, "epoch: %d\n", newAccess.RootEpoch)
	return 0
}

// dissolve seals the community read-only with the owner's signed tombstone
// (CORD-02 §9). It is terminal: there is no un-dissolve.
func (e *env) dissolve(ctx context.Context, args []string) int {
	fs := e.flagSet("dissolve")
	communityHex := fs.String("community", "", "community id (hex)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	session, err := e.sessionFor(ctx, *communityHex)
	if err != nil {
		return e.fail("dissolve", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if _, err := session.Dissolve(ctx, e.client.Now()); err != nil {
		return e.fail("dissolve", err)
	}
	fmt.Fprintln(e.stdout, "dissolved")
	return 0
}

// rolePerms maps the CORD-04 permission bit names to their values.
var rolePerms = map[string]uint64{
	"manage-roles":     community.PermManageRoles,
	"manage-channels":  community.PermManageChannels,
	"manage-metadata":  community.PermManageMetadata,
	"kick":             community.PermKick,
	"ban":              community.PermBan,
	"manage-messages":  community.PermManageMessages,
	"create-invite":    community.PermCreateInvite,
	"view-audit-log":   community.PermViewAuditLog,
	"mention-everyone": community.PermMentionEveryone,
	"pin-messages":     community.PermPinMessages,
}

// parseRolePerms folds a decimal --permissions value and repeatable named
// --perm flags into the CORD-04 §3 bitfield.
func parseRolePerms(decimal string, named []string) (uint64, error) {
	var perms uint64
	if decimal != "" {
		p, err := strconv.ParseUint(decimal, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid --permissions %q: %w", decimal, err)
		}
		perms = p
	}
	for _, n := range named {
		bit, ok := rolePerms[strings.ToLower(n)]
		if !ok {
			return 0, fmt.Errorf("unknown permission %q", n)
		}
		perms |= bit
	}
	return perms, nil
}

// roleScope resolves the --channel flag into a server- or channel-scoped role.
func roleScope(channelHex string) (bool, [32]byte, error) {
	if channelHex == "" {
		return true, [32]byte{}, nil
	}
	id, err := parseHex32(channelHex)
	if err != nil {
		return false, [32]byte{}, err
	}
	return false, id, nil
}

// roleCreate mints and publishes a vsk 1 Role edition (CORD-04 §2).
func (e *env) roleCreate(ctx context.Context, args []string) int {
	fs := e.flagSet("role-create")
	communityHex := fs.String("community", "", "community id (hex)")
	name := fs.String("name", "", "role name")
	permissions := fs.String("permissions", "", "permission bits as a decimal u64")
	var named stringList
	fs.Var(&named, "perm", "named permission bit (repeatable)")
	position := fs.Uint("position", 1, "role position")
	color := fs.Uint("color", 0, "role color")
	channelHex := fs.String("channel", "", "restrict the role to this channel id (hex)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	session, err := e.sessionFor(ctx, *communityHex)
	if err != nil {
		return e.fail("role-create", err)
	}
	perms, err := parseRolePerms(*permissions, named)
	if err != nil {
		return e.fail("role-create", err)
	}
	serverScope, channelID, err := roleScope(*channelHex)
	if err != nil {
		return e.fail("role-create", err)
	}
	role := community.Role{
		Name:        *name,
		Position:    uint32(*position),
		Permissions: perms,
		ScopeServer: serverScope,
		ScopeChan:   channelID,
		Color:       uint32(*color),
	}
	created, err := session.CreateRole(ctx, role, e.client.Now())
	if err != nil {
		return e.fail("role-create", err)
	}
	fmt.Fprintf(e.stdout, "%s\n", hex.EncodeToString(created.RoleID[:]))
	return 0
}

// roleUpdate replaces an existing role's definition (CORD-04 §2). The whole
// role is supplied: unchanged fields must be repeated.
func (e *env) roleUpdate(ctx context.Context, args []string) int {
	fs := e.flagSet("role-update")
	communityHex := fs.String("community", "", "community id (hex)")
	roleHex := fs.String("role", "", "role id (hex)")
	name := fs.String("name", "", "role name")
	permissions := fs.String("permissions", "", "permission bits as a decimal u64")
	var named stringList
	fs.Var(&named, "perm", "named permission bit (repeatable)")
	position := fs.Uint("position", 1, "role position")
	color := fs.Uint("color", 0, "role color")
	channelHex := fs.String("channel", "", "restrict the role to this channel id (hex)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	session, err := e.sessionFor(ctx, *communityHex)
	if err != nil {
		return e.fail("role-update", err)
	}
	roleID, err := parseHex32(*roleHex)
	if err != nil {
		return e.fail("role-update", err)
	}
	perms, err := parseRolePerms(*permissions, named)
	if err != nil {
		return e.fail("role-update", err)
	}
	serverScope, channelID, err := roleScope(*channelHex)
	if err != nil {
		return e.fail("role-update", err)
	}
	role := community.Role{
		RoleID:      roleID,
		Name:        *name,
		Position:    uint32(*position),
		Permissions: perms,
		ScopeServer: serverScope,
		ScopeChan:   channelID,
		Color:       uint32(*color),
	}
	if err := session.UpdateRole(ctx, role, e.client.Now()); err != nil {
		return e.fail("role-update", err)
	}
	e.reportKeyWarnings(session)
	return 0
}

// reportKeyWarnings prints the rotation suggestions a permission change left
// behind: a key already handed out is not recalled by the change itself, only
// by rotating the channel key (CORD-03 §2). Bookkeeping only, so it never
// changes the command's exit status.
func (e *env) reportKeyWarnings(session *client.Session) {
	for _, warn := range session.KeyRotationSuggestions() {
		name := warn.Name
		if name == "" {
			name = hex.EncodeToString(warn.Channel[:])
		}
		fmt.Fprintf(e.stderr,
			"warning: %s: %d member(s) lost access but may still hold the key; run channel-rekey --channel %x\n",
			name, len(warn.Members), warn.Channel)
	}
}

// roles lists the folded Role definitions.
func (e *env) roles(ctx context.Context, args []string) int {
	fs := e.flagSet("roles")
	communityHex := fs.String("community", "", "community id (hex)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	session, err := e.sessionFor(ctx, *communityHex)
	if err != nil {
		return e.fail("roles", err)
	}
	for _, r := range session.Roles() {
		scope := "server"
		if !r.ScopeServer {
			scope = "channel:" + hex.EncodeToString(r.ScopeChan[:])
		}
		fmt.Fprintf(e.stdout, "%s\t%d\t%d\t%s\t%s\n",
			hex.EncodeToString(r.RoleID[:]), r.Position, r.Permissions, scope, r.Name)
	}
	return 0
}

// grant assigns roles to a member (or revokes every role when none is given).
func (e *env) grant(ctx context.Context, args []string) int {
	fs := e.flagSet("grant")
	communityHex := fs.String("community", "", "community id (hex)")
	memberHex := fs.String("member", "", "member pubkey (hex)")
	var roleHexes stringList
	fs.Var(&roleHexes, "role", "role id (hex) to grant; repeatable; none revokes all")
	controlWrap := fs.String("control-wrap", "", "control_wrap ciphertext (hex, optional)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	session, err := e.sessionFor(ctx, *communityHex)
	if err != nil {
		return e.fail("grant", err)
	}
	member, err := nostr.PubKeyFromHex(*memberHex)
	if err != nil {
		return e.fail("grant", err)
	}
	roleIDs := make([][32]byte, 0, len(roleHexes))
	for _, h := range roleHexes {
		id, err := parseHex32(h)
		if err != nil {
			return e.fail("grant", err)
		}
		roleIDs = append(roleIDs, id)
	}
	var wrap []byte
	if *controlWrap != "" {
		wrap, err = hex.DecodeString(*controlWrap)
		if err != nil {
			return e.fail("grant", err)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := session.Grant(ctx, member, roleIDs, wrap, e.client.Now()); err != nil {
		return e.fail("grant", err)
	}
	e.reportKeyWarnings(session)
	return 0
}

// ban replaces the whole Banlist with the given members (CORD-04 §4).
func (e *env) ban(ctx context.Context, args []string) int {
	fs := e.flagSet("ban")
	communityHex := fs.String("community", "", "community id (hex)")
	var memberHexes stringList
	fs.Var(&memberHexes, "member", "member pubkey (hex) to ban; repeatable; replaces the list")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	session, err := e.sessionFor(ctx, *communityHex)
	if err != nil {
		return e.fail("ban", err)
	}
	members := make([]nostr.PubKey, 0, len(memberHexes))
	for _, h := range memberHexes {
		pk, err := nostr.PubKeyFromHex(h)
		if err != nil {
			return e.fail("ban", err)
		}
		members = append(members, pk)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := session.SetBanlist(ctx, members, e.client.Now()); err != nil {
		return e.fail("ban", err)
	}
	e.reportKeyWarnings(session)
	return 0
}

// kick removes a member via an authorized Guestbook Kick (CORD-04 §6).
func (e *env) kick(ctx context.Context, args []string) int {
	fs := e.flagSet("kick")
	communityHex := fs.String("community", "", "community id (hex)")
	memberHex := fs.String("member", "", "member pubkey (hex)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	session, err := e.sessionFor(ctx, *communityHex)
	if err != nil {
		return e.fail("kick", err)
	}
	member, err := nostr.PubKeyFromHex(*memberHex)
	if err != nil {
		return e.fail("kick", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := session.Kick(ctx, member, e.client.Now()); err != nil {
		return e.fail("kick", err)
	}
	e.reportKeyWarnings(session)
	return 0
}

func (e *env) printEvent(ev client.Event) {
	switch v := ev.(type) {
	case client.MessageEvent:
		suffix := ""
		if v.ExpiresAt > 0 {
			suffix = fmt.Sprintf(" (expires %d)", int64(v.ExpiresAt))
		}
		fmt.Fprintf(e.stdout, "[%s/%s] %s: %s%s\n",
			hex.EncodeToString(v.Community[:]), hex.EncodeToString(v.Channel[:]), v.Author.Hex(), v.Content, suffix)
	case client.MembershipEvent:
		action := "left"
		switch {
		case v.Kicked:
			action = "kicked"
		case v.Present:
			action = "joined"
		}
		fmt.Fprintf(e.stdout, "[%s] %s %s\n", hex.EncodeToString(v.Community[:]), v.Member.Hex(), action)
	case client.TimerEvent:
		fmt.Fprintf(e.stdout, "[%s] %s set disappearing messages to %ds\n",
			hex.EncodeToString(v.Community[:]), v.Author.Hex(), v.TimerSeconds)
	case client.PresenceEvent:
		if v.Joined {
			fmt.Fprintf(e.stdout, "[%s] %s joined call identity=%s broker=%s\n",
				hex.EncodeToString(v.Community[:]), v.Author.Hex(), v.Identity, v.Broker)
		} else {
			fmt.Fprintf(e.stdout, "[%s] %s left call\n", hex.EncodeToString(v.Community[:]), v.Author.Hex())
		}
	case client.EditionEvent:
		fmt.Fprintf(e.stdout, "[%s] edition vsk=%d v=%d by %s\n",
			hex.EncodeToString(v.Community[:]), int(v.Entry.VSK), v.Entry.Version, v.Entry.Actor.Hex())
	case client.ErrorEvent:
		fmt.Fprintf(e.stderr, "error (%s): %v\n", v.Op, v.Err)
	}
}

func (e *env) flagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(e.stderr)
	return fs
}

func (e *env) fail(op string, err error) int {
	fmt.Fprintf(e.stderr, "error: %s: %v\n", op, err)
	return 1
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

func hex32(id [32]byte) string { return hex.EncodeToString(id[:]) }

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

// nullPool is the offline pool: subscriptions close immediately and
// publications succeed without touching a relay, so events are built and
// stored locally.
type nullPool struct{}

func (nullPool) SubscribeMany(context.Context, []string, nostr.Filter, nostr.SubscriptionOptions) chan nostr.RelayEvent {
	ch := make(chan nostr.RelayEvent)
	close(ch)
	return ch
}

func (nullPool) FetchMany(context.Context, []string, nostr.Filter, nostr.SubscriptionOptions) chan nostr.RelayEvent {
	ch := make(chan nostr.RelayEvent)
	close(ch)
	return ch
}

func (nullPool) PublishMany(context.Context, []string, nostr.Event) chan nostr.PublishResult {
	ch := make(chan nostr.PublishResult, 1)
	ch <- nostr.PublishResult{}
	close(ch)
	return ch
}
