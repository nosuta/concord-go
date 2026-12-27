package client

import (
	"container/list"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"sync"
	"time"

	"github.com/nosuta/concord-go/pkg/ckdf"
	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip44"
	"github.com/nosuta/nostr/nipb0/blossom"
)

// Errors returned by the facade.
var (
	ErrClosed         = errors.New("client: closed")
	ErrNoAccount      = errors.New("client: account is not in the keyring")
	ErrSessionExists  = errors.New("client: session already open for community")
	ErrUnknownSession = errors.New("client: no session for community")
	ErrNoPool         = errors.New("client: no relay pool configured")
	ErrNoStore        = errors.New("client: no store configured")
	ErrUnknownChannel = errors.New("client: unknown channel")
	// ErrChannelNotPrivate reports a rotation of a channel that carries no key,
	// so it has nothing to rotate (CORD-03 §2).
	ErrChannelNotPrivate = errors.New("client: channel is not private")
	// ErrBadBlobKey reports a Config.BlobKey that is neither empty nor 32 bytes.
	ErrBadBlobKey = errors.New("client: blob key must be 32 bytes")
	// ErrInviteListLocked reports an encrypted Invite List read without the
	// blob key that sealed it.
	ErrInviteListLocked = errors.New("client: invite list is encrypted and Config.BlobKey is not set")
	ErrBadBundle        = errors.New("client: invalid invite bundle")
	// ErrNoDmRelays reports that the account has no DM relay set, so it cannot
	// send or receive NIP-17 direct messages.
	ErrNoDmRelays = errors.New("client: no DM relays configured")
	// ErrPeerNoDmRelays reports that a DM recipient advertises no kind-10050
	// relay list, so per NIP-17 it is not ready to receive messages.
	ErrPeerNoDmRelays = errors.New("client: recipient advertises no DM relays (kind 10050)")
	// ErrDmBlocked reports a DM send to a peer the account has blocked.
	ErrDmBlocked = errors.New("client: peer is blocked")
	// ErrExternalSigner marks an operation that needs the raw account secret
	// (NIP-44 rekey/refound), which an external signer such as NIP-07 does not
	// expose.
	ErrExternalSigner = errors.New("client: operation requires a local secret key (external signer)")
	// ErrReactionTarget reports a reaction send/retract without a target rumor id.
	ErrReactionTarget = errors.New("client: reaction needs a target rumor id")
	// ErrMessageTarget reports a delete without a target message rumor id.
	ErrMessageTarget = errors.New("client: delete needs a target message rumor id")
	// ErrMessageAuthor reports an attempt to delete another account's
	// message without being an authorized moderator for it.
	ErrMessageAuthor = errors.New("client: cannot delete another author's message")
	// ErrCommunityLeft reports that a community was left on this device. Its
	// local leave tombstone blocks re-adoption from any path (Restore, a
	// background Community List sync); an explicit rejoin clears the tombstone.
	ErrCommunityLeft = errors.New("client: community was left on this device")
	// ErrNoBlossom reports a media upload without a configured Blossom uploader.
	ErrNoBlossom = errors.New("client: no Blossom uploader configured")
	// ErrNoBlossomServer reports a media upload without a Blossom server to use.
	ErrNoBlossomServer = errors.New("client: no Blossom server configured")
)

// Pool is the relay capability the engine needs: subscriptions for the live
// Run loop, one-shot fetches for differential sync, and publication. The
// nostr pool satisfies both halves.
type Pool interface {
	stream.Pool
	store.Fetcher
}

// Blossom is the HTTP capability the engine needs to upload a blob to a Blossom
// server (BUD-02). It is injected by the frontend (net/http on native, the
// browser fetch API on Web), so the engine stays free of HTTP I/O.
type Blossom interface {
	// Put uploads data to url with the given content type and BUD-11
	// authorization header and returns the parsed Blob Descriptor.
	Put(ctx context.Context, url, contentType string, data []byte, authorization string) (blossom.BlobDescriptor, error)
}

// Config injects the engine's dependencies. Nothing here is global: a
// frontend constructs exactly the Client it needs, and tests substitute a
// fake pool and an in-memory store.
type Config struct {
	// Relays is the default relay set for communities that name none. It is
	// also the Outbox (NIP-65 write) set and the last-resort fallback for
	// reads.
	Relays []string
	// ReadRelays is the Inbox (NIP-65 read) relay set: where the account
	// listens for general events. Empty falls back to Relays. Direct messages
	// fall back here only when no DM relay set is available.
	ReadRelays []string
	// DmRelays is the DM (NIP-17 kind 10050) relay set: direct messages are
	// read only from here when it is set. Empty falls back to the account's
	// advertised kind-10050 list, then to ReadRelays, then Relays.
	DmRelays []string
	// DiscoveryRelays is a best-effort set queried *only* by SyncRelayLists,
	// and only when the configured relays do not carry the account's NIP-65
	// (kind 10002) or NIP-17 (kind 10050) list. Discovering an account's relay
	// list is chicken-and-egg — the list says where to look — so a small
	// well-known set (indexers, app relays) bootstraps accounts whose list is
	// not on the configured relays. It is never used for community or DM
	// traffic, so it sees only the account's own relay-list query. Empty
	// disables the fallback.
	DiscoveryRelays []string
	// Pool carries all relay I/O. It may be nil for purely local use; only
	// Run/Sync/Send then fail.
	Pool Pool
	// Store persists events, cursors, and community access. Optional.
	Store store.Store
	// BlobKey, when set, encrypts engine-owned local blobs that hold secrets at
	// rest. Today that is the per-account Invite List (link tokens and link
	// signer secrets). Frontends own the 32-byte key and must pass the same one
	// to read the blob back; the engine derives a per-account key from it.
	// Empty keeps the legacy plaintext form (tests, headless bots).
	BlobKey []byte
	// Bus is the event bus. When nil, New creates one.
	Bus *Bus
	// BusBuffer is the buffer size Client.Subscribe uses for new
	// subscriptions. Values below 1 become 64.
	BusBuffer int
	// Now is the clock, injectable for deterministic tests. Nil uses
	// time.Now.
	Now func() time.Time
	// ChatKind is the rumor kind chat messages use. Zero uses the
	// NIP-29-style group chat message kind (9).
	ChatKind nostr.Kind
	// Blossom carries media uploads (BUD-02). When nil, UploadMedia fails with
	// ErrNoBlossom; a purely local/test client can still fetch media.
	Blossom Blossom
	// BlossomServers is the default Blossom server set media is uploaded to,
	// tried in order. Empty falls back to the frontend's own selection.
	BlossomServers []string
}

// DefaultChatKind is the chat rumor kind when Config.ChatKind is unset.
const DefaultChatKind nostr.Kind = nostr.KindSimpleGroupChatMessage

// Client is the engine facade. It owns a keyring of accounts and a registry
// of open sessions, one per (account, community) pair.
type Client struct {
	cfg Config
	bus *Bus

	mu       sync.RWMutex
	accounts map[nostr.PubKey]account
	sessions map[sessionKey]*Session
	closed   bool

	// relayMu guards relayCache (per-account NIP-65 kind 10002 sets) and
	// dmRelayCache (per-account NIP-17 kind 10050 sets). It is separate from mu
	// so a slow relay fetch never blocks account or session access.
	relayMu      sync.Mutex
	relayCache   map[nostr.PubKey]relayListCache
	dmRelayCache map[nostr.PubKey]relayListCache

	// dmMu guards dmRuns, the set of active per-account DM subscriptions.
	dmMu   sync.Mutex
	dmRuns map[nostr.PubKey]context.CancelFunc

	// profileMu guards profileCache, the short-lived kind-0 metadata per
	// author, and the name indexes derived from it. It is separate from mu for
	// the same reason as relayCache.
	//
	// profileCache is an LRU bounded by profileCacheMax entries, so a long
	// session that resolves many authors cannot grow without bound.
	// nameIndex/shortIndex are the inverted indexes a member name search reads:
	// normalized label (and shortened npub) to the set of pubkeys, kept in sync
	// with the cache and evicted with it.
	profileMu       sync.Mutex
	profileCache    map[nostr.PubKey]profileCacheEntry
	profileCacheMax int
	profileLRU      *list.List
	profileNodes    map[nostr.PubKey]*list.Element
	nameIndex       map[string]map[nostr.PubKey]struct{}
	nameOf          map[nostr.PubKey]string
	shortIndex      map[string]map[nostr.PubKey]struct{}
	shortOf         map[nostr.PubKey]string
	// profileRefreshing is the set of authors a background profile refresh is
	// already fetching, so a burst of lookups coalesces into one fetch.
	profileRefreshing map[nostr.PubKey]struct{}

	// bgCtx is cancelled by Close and bounds every background refresh; bgWG
	// tracks the refresh goroutines so Close can wait for them before releasing
	// the store. bgMu serializes a goroutine's registration with Close's
	// cancel-and-wait, so Add is never concurrent with Wait.
	bgMu     sync.Mutex
	bgCtx    context.Context
	bgCancel context.CancelFunc
	bgWG     sync.WaitGroup

	// inviteListMu guards inviteListFetched, the last time this process tried
	// to recover an account's Invite List from its published kind-13303 copy.
	// The list is NIP-44 to self, so a fresh device with only the account key
	// can rebuild what a lost local blob held.
	inviteListMu      sync.Mutex
	inviteListFetched map[nostr.PubKey]time.Time

	// bunkerMu guards bunkers, the NIP-46 response transports registered by
	// AddBunkerAccount/AddBunkerKeyer. Close cancels them all. It also guards
	// signerRelays.
	bunkerMu sync.Mutex
	bunkers  map[*bunkerTransport]struct{}
	// signerRelays maps a NIP-46 account to its signer's relays. They are the
	// only relay hint the engine has for a remote-signer account, so they join
	// its bootstrap read set: the account's NIP-65 list and Community List
	// commonly live on the signer's relays.
	signerRelays map[nostr.PubKey][]string
}

// account is one signing identity. A local account holds its secret key; an
// external account (NIP-07) holds only a keyer and leaves sk zero.
type account struct {
	sk    nostr.SecretKey
	keyer nostr.Keyer
}

// localSigner adapts a raw secret key to nostr.Keyer so local and external
// accounts share the same signing and NIP-44 paths.
type localSigner struct{ sk nostr.SecretKey }

func (l localSigner) GetPublicKey(context.Context) (nostr.PubKey, error) {
	return l.sk.Public(), nil
}

func (l localSigner) SignEvent(_ context.Context, ev *nostr.Event) error {
	return ev.Sign(l.sk)
}

func (l localSigner) Encrypt(_ context.Context, plaintext string, recipient nostr.PubKey) (string, error) {
	conv, err := nip44.GenerateConversationKey(recipient, l.sk)
	if err != nil {
		return "", err
	}
	return nip44.Encrypt(plaintext, conv)
}

func (l localSigner) Decrypt(_ context.Context, ciphertext string, sender nostr.PubKey) (string, error) {
	conv, err := nip44.GenerateConversationKey(sender, l.sk)
	if err != nil {
		return "", err
	}
	return nip44.Decrypt(ciphertext, conv)
}

// sessionKey identifies one open session. A local account may hold sessions
// in several communities, and one community may be open under several
// accounts, so both halves form the key.
type sessionKey struct {
	account   nostr.PubKey
	community [32]byte
}

// New builds a Client. Pool and Store are optional; the returned client
// still supports local community creation and access persistence.
func New(cfg Config) (*Client, error) {
	if n := len(cfg.BlobKey); n != 0 && n != 32 {
		return nil, ErrBadBlobKey
	}
	cfg.BlobKey = append([]byte(nil), cfg.BlobKey...)
	if cfg.Bus == nil {
		cfg.Bus = NewBus()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.ChatKind == 0 {
		cfg.ChatKind = DefaultChatKind
	}
	if cfg.BusBuffer < 1 {
		cfg.BusBuffer = 64
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	return &Client{
		cfg:               cfg,
		bus:               cfg.Bus,
		accounts:          map[nostr.PubKey]account{},
		sessions:          map[sessionKey]*Session{},
		relayCache:        map[nostr.PubKey]relayListCache{},
		dmRelayCache:      map[nostr.PubKey]relayListCache{},
		profileCache:      map[nostr.PubKey]profileCacheEntry{},
		profileCacheMax:   profileCacheDefaultMax,
		profileLRU:        list.New(),
		profileNodes:      map[nostr.PubKey]*list.Element{},
		nameIndex:         map[string]map[nostr.PubKey]struct{}{},
		nameOf:            map[nostr.PubKey]string{},
		shortIndex:        map[string]map[nostr.PubKey]struct{}{},
		shortOf:           map[nostr.PubKey]string{},
		profileRefreshing: map[nostr.PubKey]struct{}{},
		inviteListFetched: map[nostr.PubKey]time.Time{},
		bunkers:           map[*bunkerTransport]struct{}{},
		signerRelays:      map[nostr.PubKey][]string{},
		dmRuns:            map[nostr.PubKey]context.CancelFunc{},
		bgCtx:             bgCtx,
		bgCancel:          bgCancel,
	}, nil
}

// Bus returns the client's event bus.
func (c *Client) Bus() *Bus { return c.bus }

// Subscribe opens a bus subscription with the configured default buffer.
func (c *Client) Subscribe() *Subscription { return c.bus.Subscribe(c.cfg.BusBuffer) }

// Config returns the effective configuration (with defaults applied).
func (c *Client) Config() Config { return c.cfg }

// Now returns the current engine time in unix milliseconds.
func (c *Client) Now() wire.Millis { return wire.Millis(c.cfg.Now().UnixMilli()) }

func (c *Client) chatKind() nostr.Kind { return c.cfg.ChatKind }

// publishEvent sends a fully-built event (for example an addressable invite
// bundle) to relays, joining any per-relay errors.
func (c *Client) publishEvent(ctx context.Context, relays []string, ev nostr.Event) error {
	if c.cfg.Pool == nil {
		return ErrNoPool
	}
	results := c.cfg.Pool.PublishMany(ctx, relays, ev)
	var errs []error
	for {
		select {
		case <-ctx.Done():
			return errors.Join(append(errs, ctx.Err())...)
		case result, ok := <-results:
			if !ok {
				return errors.Join(errs...)
			}
			if result.Error != nil {
				errs = append(errs, fmt.Errorf("client: publish to %s: %w", result.RelayURL, result.Error))
			}
		}
	}
}

// publishEventBestEffort sends a fully-built event and succeeds as soon as one
// relay accepts it, so a single failing relay cannot block the caller. Used for
// the self-encrypted Community List: it is the account's own state, and one
// relay that rejects it (for example a community authority demanding NIP-42)
// must not stop a leave or a reorder.
func (c *Client) publishEventBestEffort(ctx context.Context, relays []string, ev nostr.Event) error {
	if c.cfg.Pool == nil {
		return ErrNoPool
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := c.cfg.Pool.PublishMany(ctx, relays, ev)
	var errs []error
	for {
		select {
		case <-ctx.Done():
			return errors.Join(append(errs, ctx.Err())...)
		case result, ok := <-results:
			if !ok {
				if len(errs) == 0 {
					return nil
				}
				return errors.Join(errs...)
			}
			if result.Error == nil {
				return nil
			}
			errs = append(errs, fmt.Errorf("client: publish to %s: %w", result.RelayURL, result.Error))
		}
	}
}

// publishEventToAll sends a fully-built event to every relay and waits for
// every result before returning. Unlike publishEventBestEffort it does not
// cancel the remaining publishes when the first relay accepts, so a slower
// community relay is not skipped just because the account's outbox accepted
// first. It still succeeds when at least one relay accepted: a single rejecting
// relay must not fail a profile or relay-list edit. Only a set where no relay
// accepted returns the joined errors.
func (c *Client) publishEventToAll(ctx context.Context, relays []string, ev nostr.Event) error {
	if c.cfg.Pool == nil {
		return ErrNoPool
	}
	results := c.cfg.Pool.PublishMany(ctx, relays, ev)
	var errs []error
	accepted := 0
	for {
		select {
		case <-ctx.Done():
			ctxErr := ctx.Err()
			if accepted > 0 {
				// At least one relay accepted, so the edit succeeded even
				// though a slower relay did not answer before the deadline.
				log.Printf(
					"concord: publish kind=%d id=%s relays=%d accepted=%d timed_out_with_partial_errors=%v ctx_err=%v",
					ev.Kind, ev.ID.Hex(), len(relays), accepted, errors.Join(errs...), ctxErr,
				)
				return nil
			}
			err := errors.Join(append(errs, ctxErr)...)
			log.Printf(
				"concord: publish kind=%d id=%s relays=%d failed before any acceptance: %v",
				ev.Kind, ev.ID.Hex(), len(relays), err,
			)
			return err
		case result, ok := <-results:
			if !ok {
				if accepted > 0 {
					log.Printf(
						"concord: publish kind=%d id=%s relays=%d accepted=%d success=%t partial_errors=%v",
						ev.Kind, ev.ID.Hex(), len(relays), accepted, true, errors.Join(errs...),
					)
					return nil
				}
				if len(errs) == 0 {
					err := errors.New("client: no relay accepted the event")
					log.Printf(
						"concord: publish kind=%d id=%s relays=%d failed: %v",
						ev.Kind, ev.ID.Hex(), len(relays), err,
					)
					return err
				}
				err := errors.Join(errs...)
				log.Printf(
					"concord: publish kind=%d id=%s relays=%d rejected by all: %v",
					ev.Kind, ev.ID.Hex(), len(relays), err,
				)
				return err
			}
			if result.Error == nil {
				accepted++
				continue
			}
			err := fmt.Errorf("client: publish to %s: %w", result.RelayURL, result.Error)
			errs = append(errs, err)
			log.Printf(
				"concord: publish kind=%d id=%s relay=%s error=%v",
				ev.Kind, ev.ID.Hex(), result.RelayURL, result.Error,
			)
		}
	}
}

// AddAccount registers a local signing identity in the keyring and returns its
// public key.
func (c *Client) AddAccount(sk nostr.SecretKey) (nostr.PubKey, error) {
	if sk == (nostr.SecretKey{}) || sk.Public() == nostr.ZeroPK {
		return nostr.PubKey{}, ErrNoAccount
	}
	pub := sk.Public()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nostr.PubKey{}, ErrClosed
	}
	c.accounts[pub] = account{sk: sk, keyer: localSigner{sk: sk}}
	return pub, nil
}

// AddExternalAccount registers a signing identity whose secret never enters
// the engine (for example a NIP-07 browser extension). Signing and NIP-44 go
// through keyer; operations that need the raw secret (CORD-06 rekey/refound)
// fail with ErrExternalSigner.
func (c *Client) AddExternalAccount(pub nostr.PubKey, keyer nostr.Keyer) (nostr.PubKey, error) {
	if pub == nostr.ZeroPK || keyer == nil {
		return nostr.PubKey{}, ErrNoAccount
	}
	got, err := keyer.GetPublicKey(context.Background())
	if err != nil {
		return nostr.PubKey{}, err
	}
	if got != pub {
		return nostr.PubKey{}, ErrNoAccount
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nostr.PubKey{}, ErrClosed
	}
	c.accounts[pub] = account{keyer: keyer}
	return pub, nil
}

// Accounts returns the registered public keys in hex order.
func (c *Client) Accounts() []nostr.PubKey {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]nostr.PubKey, 0, len(c.accounts))
	for pk := range c.accounts {
		out = append(out, pk)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Hex() < out[j].Hex() })
	return out
}

// accountKey returns the raw secret for a local account. External accounts
// report false; callers that need to sign should use accountSigner.
func (c *Client) accountKey(pk nostr.PubKey) (nostr.SecretKey, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	acct, ok := c.accounts[pk]
	if !ok || acct.sk == (nostr.SecretKey{}) {
		return nostr.SecretKey{}, false
	}
	return acct.sk, true
}

// accountSigner returns the keyer for any registered account, local or
// external. nostr.Keyer satisfies nostr.Signer, so callers that only sign can
// use it directly.
func (c *Client) accountSigner(pk nostr.PubKey) (nostr.Keyer, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	acct, ok := c.accounts[pk]
	return acct.keyer, ok
}

// CommunityOptions tunes a local community's first session.
type CommunityOptions struct {
	// Relays overrides Config.Relays for this community.
	Relays []string
	// Channels are known channel definitions (channel_id plus, for private
	// channels, the independent key).
	Channels []community.Channel
}

// CreateCommunity mints a fresh community owned by account and opens it as a
// session. The owner holds the control root and can write the Control Plane.
func (c *Client) CreateCommunity(account nostr.PubKey, opts CommunityOptions) (*Session, error) {
	if _, ok := c.accountSigner(account); !ok {
		return nil, ErrNoAccount
	}
	access, err := community.NewAccess(account)
	if err != nil {
		return nil, err
	}
	return c.openSession(account, access, opts.Relays, opts.Channels, nil)
}

// AccessFromBundle converts a validated invite bundle into the member-side
// access material. It performs no network I/O.
func AccessFromBundle(b invite.Bundle) (community.Access, error) {
	if err := b.Validate(); err != nil {
		return community.Access{}, fmt.Errorf("%w: %v", ErrBadBundle, err)
	}
	a := community.Access{
		Identity: community.Identity{
			ID:        b.CommunityID,
			Owner:     b.Owner,
			OwnerSalt: b.OwnerSalt,
		},
		CommunityRoot: b.CommunityRoot,
		RootEpoch:     b.RootEpoch,
	}
	if b.ControlPK == nil {
		a.Legacy = true
	} else {
		a.ControlPK = *b.ControlPK
	}
	// A bundle carries the channel keys the joiner may read; synthesize the
	// session's channel set from them.
	if err := a.Validate(); err != nil {
		return community.Access{}, fmt.Errorf("%w: %v", ErrBadBundle, err)
	}
	return a, nil
}

// Join accepts an invite bundle for account, opens a session from it, and
// publishes the Guestbook Join (CORD-05 §1).
func (c *Client) Join(ctx context.Context, account nostr.PubKey, b invite.Bundle, at wire.Millis) (*Session, error) {
	if err := b.CanJoin(int64(at)); err != nil {
		return nil, err
	}
	access, err := AccessFromBundle(b)
	if err != nil {
		return nil, err
	}
	vendedChannels := make([]community.Channel, 0, len(b.Channels))
	vendedNames := map[[32]byte]string{}
	for _, ch := range b.Channels {
		key := ch.Key
		vendedChannels = append(vendedChannels, community.Channel{ID: ch.ID, Private: true, Key: &key, Epoch: ch.Epoch})
		if ch.Name != "" {
			vendedNames[ch.ID] = ch.Name
		}
	}
	channels := vendedChannels
	names := vendedNames
	// CORD-05 §1: a bundle for a Community this client already holds may only
	// fill gaps, never steer. Its base must match the held one, and the base
	// advances only through a CORD-06 rotation, not an invite.
	if held, ok := c.loadAccess(ctx, access.Identity.ID, account); ok {
		if !sameBundleBase(held, access) {
			return nil, ErrBundleBase
		}
		heldChannels, heldNames := c.loadChannels(ctx, access.Identity.ID, account)
		channels, names = mergeVendedChannels(heldChannels, heldNames, vendedChannels, vendedNames)
	} else if err := c.verifyBundleAnchor(ctx, b, access); err != nil {
		// A fresh join authenticates the delivered root against the owner's
		// genesis. Absence or an unreachable plane defers, never admits.
		return nil, err
	}
	// An explicit rejoin clears a previous local leave tombstone before the
	// session is opened, so the open is not refused and the membership is not
	// retired again by the next Community List merge.
	_ = c.clearLocalTombstone(ctx, account, access.Identity.ID)
	session, err := c.openSession(account, access, b.Relays, channels, names)
	if err != nil {
		return nil, err
	}
	if err := session.SendJoin(ctx, &b, at); err != nil {
		return session, err
	}
	return session, nil
}

// OpenSession opens a session from existing access material (for example,
// after Client.Restore decoded it from the store). Any channel key material
// persisted for the session is restored alongside the access.
func (c *Client) OpenSession(account nostr.PubKey, access community.Access) (*Session, error) {
	channels, names := c.loadChannels(context.Background(), access.Identity.ID, account)
	relays := c.loadRelays(context.Background(), access.Identity.ID, account)
	return c.openSession(account, access, relays, channels, names)
}

func (c *Client) openSession(account nostr.PubKey, access community.Access, relays []string, channels []community.Channel, names map[[32]byte]string) (*Session, error) {
	if _, ok := c.accountSigner(account); !ok {
		return nil, ErrNoAccount
	}
	if err := access.Validate(); err != nil {
		return nil, err
	}
	id := access.Identity.ID
	// A local leave tombstone blocks re-adoption from every open path
	// (Restore, a background Community List sync, a manual OpenSession). An
	// explicit rejoin clears the tombstone before opening.
	if c.hasLocalTombstone(account, id) {
		return nil, ErrCommunityLeft
	}
	key := sessionKey{account: account, community: id}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrClosed
	}
	if _, exists := c.sessions[key]; exists {
		c.mu.Unlock()
		return nil, ErrSessionExists
	}
	if len(relays) == 0 {
		relays = c.cfg.Relays
	}
	session, err := newSession(c, account, access, relays, channels, names)
	if err != nil {
		c.mu.Unlock()
		return nil, err
	}
	c.sessions[key] = session
	c.mu.Unlock()

	// A Community List entry's name hint lets a restored session show the
	// community's name before the Control Plane is folded.
	if name := c.loadCommunityName(context.Background(), id, account); name != "" {
		session.SeedMetadata(context.Background(), name, nil)
	}
	// The rail-order key from the Community List keeps the community's place
	// until the list is synced again.
	if order, at := c.loadCommunityOrder(context.Background(), id, account); order != "" {
		session.setOrder(order, at)
	}
	// Retained superseded Chat Plane scopes keep pre-rotation history readable
	// across a restart (CORD-06).
	if past := c.loadChatPast(context.Background(), id, account); len(past) > 0 {
		session.mu.Lock()
		session.chatPast = past
		session.mu.Unlock()
	}
	// A base rotation can be adopted before its channel rekeys arrive; the
	// previous root must be restored before the first persist or the blob that
	// holds it would be deleted as stale (CORD-06 §3).
	if raw, ok, err := c.cfg.Store.Blob(context.Background(), priorAccessKey(id, account)); err == nil && ok {
		if prior, err := decodeAccess(raw); err == nil && prior.RootEpoch+1 == access.RootEpoch {
			session.priorAccess = &prior
		}
	}
	// Persist outside the registry lock: persistence reads the session's
	// channel set and never touches the registry.
	if err := c.persistSession(context.Background(), session); err != nil {
		c.removeSession(key)
		return nil, err
	}
	c.bus.Publish(ReadyEvent{
		Community: id,
		Account:   account,
		Members:   session.Members(),
		Channels:  session.ActiveChannels(),
	})
	return session, nil
}

// Sessions returns the open sessions ordered by community then account.
func (c *Client) Sessions() []*Session {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]*Session, 0, len(c.sessions))
	for _, s := range c.sessions {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i].CommunityID(), out[j].CommunityID()
		ka, kb := hex.EncodeToString(a[:]), hex.EncodeToString(b[:])
		if ka != kb {
			return ka < kb
		}
		return out[i].Account().Hex() < out[j].Account().Hex()
	})
	return out
}

// Session returns the first open session for a community, if any.
func (c *Client) Session(communityID [32]byte) (*Session, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for key, s := range c.sessions {
		if key.community == communityID {
			return s, true
		}
	}
	return nil, false
}

// SessionFor returns the open session for one (account, community) pair.
func (c *Client) SessionFor(account nostr.PubKey, communityID [32]byte) (*Session, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	s, ok := c.sessions[sessionKey{account: account, community: communityID}]
	return s, ok
}

// Close closes every session and releases the store. It is idempotent.
func (c *Client) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	// End all event streams before tearing the engine down so frontends can
	// re-subscribe to the replacement engine (e.g. after a relay-list rebuild).
	c.bus.Close()
	sessions := make([]*Session, 0, len(c.sessions))
	for _, s := range c.sessions {
		sessions = append(sessions, s)
	}
	c.sessions = map[sessionKey]*Session{}
	c.mu.Unlock()

	// Stop background profile refreshes and wait for them before the store is
	// released, so no goroutine writes to a closed store. bgMu makes the wait
	// exclusive with a concurrent refresh registration.
	c.bgMu.Lock()
	c.bgCancel()
	c.bgWG.Wait()
	c.bgMu.Unlock()

	c.dmMu.Lock()
	dmCancels := make([]context.CancelFunc, 0, len(c.dmRuns))
	for _, cancel := range c.dmRuns {
		dmCancels = append(dmCancels, cancel)
	}
	c.dmRuns = map[nostr.PubKey]context.CancelFunc{}
	c.dmMu.Unlock()
	for _, cancel := range dmCancels {
		cancel()
	}

	c.closeBunkers()
	for _, s := range sessions {
		_ = s.Close()
	}
	if c.cfg.Store != nil {
		return c.cfg.Store.Close()
	}
	return nil
}

// --- access persistence -------------------------------------------------

const (
	accessKeyPrefix      = "concord/access/"
	priorAccessKeyPrefix = "concord/prior-access/"
	channelsKeyPrefix    = "concord/channels/"
	chatPastKeyPrefix    = "concord/chat-past/"
	relaysKeyPrefix      = "concord/relays/"
	metaNameKeyPrefix    = "concord/meta-name/"
	orderKeyPrefix       = "concord/order/"
	sessionIndexKey      = "concord/sessions"
)

type sessionRef struct {
	Community string `json:"community"`
	Account   string `json:"account"`
}

type accessJSON struct {
	CommunityID   string `json:"community_id"`
	Owner         string `json:"owner"`
	OwnerSalt     string `json:"owner_salt"`
	CommunityRoot string `json:"community_root"`
	RootEpoch     uint64 `json:"root_epoch"`
	ControlPK     string `json:"control_pk,omitempty"`
	ControlRoot   string `json:"control_root,omitempty"`
	Legacy        bool   `json:"legacy,omitempty"`
}

type channelRecord struct {
	ID      string `json:"id"`
	Name    string `json:"name,omitempty"`
	Private bool   `json:"private,omitempty"`
	Key     string `json:"key,omitempty"`
	Epoch   uint64 `json:"epoch,omitempty"`
}

// persistSession writes the session's access material, channel keys, and
// index entry. It never runs under the registry lock.
func (c *Client) persistSession(ctx context.Context, s *Session) error {
	if c.cfg.Store == nil {
		return nil
	}
	encoded, err := encodeAccess(s.access)
	if err != nil {
		return err
	}
	if err := c.cfg.Store.PutBlob(ctx, accessKey(s.CommunityID(), s.Account()), encoded); err != nil {
		return err
	}
	// Channel rekeys sealed under the previous root may still be in flight
	// after the base rotation landed; keep that root across restarts.
	if s.priorAccess != nil {
		prior, err := encodeAccess(*s.priorAccess)
		if err != nil {
			return err
		}
		if err := c.cfg.Store.PutBlob(ctx, priorAccessKey(s.CommunityID(), s.Account()), prior); err != nil {
			return err
		}
	} else if err := c.cfg.Store.DeleteBlob(ctx, priorAccessKey(s.CommunityID(), s.Account())); err != nil {
		return err
	}
	channels, err := json.Marshal(channelRecords(s))
	if err != nil {
		return err
	}
	if err := c.cfg.Store.PutBlob(ctx, channelsKey(s.CommunityID(), s.Account()), channels); err != nil {
		return err
	}
	if err := c.persistChatPast(ctx, s); err != nil {
		return err
	}
	if err := c.persistRelays(ctx, s.CommunityID(), s.Account(), s.relays); err != nil {
		return err
	}
	refs, err := c.loadRefs(ctx)
	if err != nil {
		return err
	}
	id := s.CommunityID()
	refs = upsertRef(refs, sessionRef{
		Community: hex.EncodeToString(id[:]),
		Account:   s.Account().Hex(),
	})
	return c.saveRefs(ctx, refs)
}

// channelRecords snapshots the session's channel key material and names for
// storage.
func channelRecords(s *Session) []channelRecord {
	channels := s.Channels()
	out := make([]channelRecord, 0, len(channels))
	for _, ch := range channels {
		rec := channelRecord{
			ID:      hex.EncodeToString(ch.ID[:]),
			Name:    s.ChannelName(ch.ID),
			Private: ch.Private,
			Epoch:   ch.Epoch,
		}
		if ch.Key != nil {
			rec.Key = hex.EncodeToString(ch.Key[:])
		}
		out = append(out, rec)
	}
	return out
}

// loadAccess restores a persisted session's access material, or false when the
// account holds no such membership.
func (c *Client) loadAccess(ctx context.Context, id [32]byte, account nostr.PubKey) (community.Access, bool) {
	if c.cfg.Store == nil {
		return community.Access{}, false
	}
	raw, ok, err := c.cfg.Store.Blob(ctx, accessKey(id, account))
	if err != nil || !ok || len(raw) == 0 {
		return community.Access{}, false
	}
	access, err := decodeAccess(raw)
	if err != nil {
		return community.Access{}, false
	}
	return access, true
}

// loadChannels restores a session's channel key material and names, or nil
// when none is stored.
func (c *Client) loadChannels(ctx context.Context, id [32]byte, account nostr.PubKey) ([]community.Channel, map[[32]byte]string) {
	if c.cfg.Store == nil {
		return nil, nil
	}
	raw, ok, err := c.cfg.Store.Blob(ctx, channelsKey(id, account))
	if err != nil || !ok {
		return nil, nil
	}
	var records []channelRecord
	if err := json.Unmarshal(raw, &records); err != nil {
		return nil, nil
	}
	channels := make([]community.Channel, 0, len(records))
	names := map[[32]byte]string{}
	for _, rec := range records {
		channelID, err := parseHex32(rec.ID)
		if err != nil {
			continue
		}
		ch := community.Channel{ID: channelID, Private: rec.Private, Epoch: rec.Epoch}
		if rec.Key != "" {
			var key [32]byte
			if _, err := copyHex(key[:], rec.Key); err != nil {
				continue
			}
			ch.Key = &key
		}
		channels = append(channels, ch)
		if rec.Name != "" {
			names[channelID] = rec.Name
		}
	}
	return channels, names
}

// chatScopeRecord persists one channel's superseded Chat Plane read scope (its
// address and NIP-44 conversation key) so a CORD-06 rekey/refound does not hide
// the history stored under it after a restart.
type chatScopeRecord struct {
	Channel string `json:"channel"`
	Address string `json:"address"`
	ConvKey string `json:"conv_key"`
}

// persistChatPast writes the session's retained superseded Chat Plane scopes.
func (c *Client) persistChatPast(ctx context.Context, s *Session) error {
	if c.cfg.Store == nil {
		return nil
	}
	s.mu.Lock()
	records := make([]chatScopeRecord, 0)
	for id, scopes := range s.chatPast {
		for _, sc := range scopes {
			records = append(records, chatScopeRecord{
				Channel: hex.EncodeToString(id[:]),
				Address: sc.address.Hex(),
				ConvKey: hex.EncodeToString(sc.keys.ConvKey[:]),
			})
		}
	}
	s.mu.Unlock()
	encoded, err := json.Marshal(records)
	if err != nil {
		return err
	}
	return c.cfg.Store.PutBlob(ctx, chatPastKey(s.CommunityID(), s.Account()), encoded)
}

// loadChatPast restores a session's retained superseded Chat Plane scopes.
func (c *Client) loadChatPast(ctx context.Context, id [32]byte, account nostr.PubKey) map[[32]byte][]planeScope {
	if c.cfg.Store == nil {
		return nil
	}
	raw, ok, err := c.cfg.Store.Blob(ctx, chatPastKey(id, account))
	if err != nil || !ok {
		return nil
	}
	var records []chatScopeRecord
	if err := json.Unmarshal(raw, &records); err != nil {
		return nil
	}
	out := map[[32]byte][]planeScope{}
	for _, rec := range records {
		chID, err := parseHex32(rec.Channel)
		if err != nil {
			continue
		}
		address, err := nostr.PubKeyFromHex(rec.Address)
		if err != nil {
			continue
		}
		var conv [32]byte
		if _, err := copyHex(conv[:], rec.ConvKey); err != nil {
			continue
		}
		sc := planeScope{
			plane:      community.PlaneChat,
			channel:    chID,
			hasChannel: true,
			address:    address,
			keys:       stream.KeySet{PublicKey: address, ConvKey: conv},
		}
		out[chID] = append(out[chID], sc)
	}
	return out
}

func chatPastKey(id [32]byte, account nostr.PubKey) string {
	return chatPastKeyPrefix + hex.EncodeToString(id[:]) + "/" + account.Hex()
}

// persistRelays stores a session's relay set so a restored session keeps its
// community relays instead of falling back to the configured defaults. It
// never reads Session state, so it is safe to call while a Session's lock is
// held (metadata adoption does exactly that).
func (c *Client) persistRelays(ctx context.Context, id [32]byte, account nostr.PubKey, relays []string) error {
	if c.cfg.Store == nil {
		return nil
	}
	encoded, err := json.Marshal(mergeRelays(relays))
	if err != nil {
		return err
	}
	return c.cfg.Store.PutBlob(ctx, relaysKey(id, account), encoded)
}

// loadRelays restores a session's persisted relay set, or nil when none is
// stored.
func (c *Client) loadRelays(ctx context.Context, id [32]byte, account nostr.PubKey) []string {
	if c.cfg.Store == nil {
		return nil
	}
	raw, ok, err := c.cfg.Store.Blob(ctx, relaysKey(id, account))
	if err != nil || !ok {
		return nil
	}
	var relays []string
	if err := json.Unmarshal(raw, &relays); err != nil {
		return nil
	}
	return relays
}

func relaysKey(id [32]byte, account nostr.PubKey) string {
	return relaysKeyPrefix + hex.EncodeToString(id[:]) + "/" + account.Hex()
}

// persistCommunityName stores the community name hinted by a Community List
// entry, so a restored session can show it before the Control Plane is folded.
func (c *Client) persistCommunityName(ctx context.Context, id [32]byte, account nostr.PubKey, name string) error {
	if c.cfg.Store == nil || name == "" {
		return nil
	}
	return c.cfg.Store.PutBlob(ctx, metaNameKey(id, account), []byte(name))
}

// loadCommunityName restores a persisted community name hint, or "".
func (c *Client) loadCommunityName(ctx context.Context, id [32]byte, account nostr.PubKey) string {
	if c.cfg.Store == nil {
		return ""
	}
	raw, ok, err := c.cfg.Store.Blob(ctx, metaNameKey(id, account))
	if err != nil || !ok {
		return ""
	}
	return string(raw)
}

func metaNameKey(id [32]byte, account nostr.PubKey) string {
	return metaNameKeyPrefix + hex.EncodeToString(id[:]) + "/" + account.Hex()
}

// communityOrder is the persisted rail-order record: the fractional key and
// the millisecond time it was chosen (for last-writer-wins across devices).
type communityOrder struct {
	Order string `json:"order"`
	At    int64  `json:"at,omitempty"`
}

// persistCommunityOrder stores the fractional rail-order key from a Community
// List entry (CORD-02 §8) and its edit time, so a restored session keeps its
// rail position before the list is synced again.
func (c *Client) persistCommunityOrder(ctx context.Context, id [32]byte, account nostr.PubKey, order string, at int64) error {
	if c.cfg.Store == nil {
		return nil
	}
	encoded, err := json.Marshal(communityOrder{Order: order, At: at})
	if err != nil {
		return err
	}
	return c.cfg.Store.PutBlob(ctx, orderKey(id, account), encoded)
}

// loadCommunityOrder restores a persisted rail-order key and its edit time,
// or ("", 0). A legacy value stored as a bare string loads with at 0.
func (c *Client) loadCommunityOrder(ctx context.Context, id [32]byte, account nostr.PubKey) (string, int64) {
	if c.cfg.Store == nil {
		return "", 0
	}
	raw, ok, err := c.cfg.Store.Blob(ctx, orderKey(id, account))
	if err != nil || !ok {
		return "", 0
	}
	var rec communityOrder
	if err := json.Unmarshal(raw, &rec); err != nil {
		return string(raw), 0
	}
	return rec.Order, rec.At
}

func orderKey(id [32]byte, account nostr.PubKey) string {
	return orderKeyPrefix + hex.EncodeToString(id[:]) + "/" + account.Hex()
}

func (c *Client) loadRefs(ctx context.Context) ([]sessionRef, error) {
	raw, ok, err := c.cfg.Store.Blob(ctx, sessionIndexKey)
	if err != nil || !ok {
		return nil, err
	}
	var refs []sessionRef
	if err := json.Unmarshal(raw, &refs); err != nil {
		return nil, fmt.Errorf("client: corrupt session index: %w", err)
	}
	return refs, nil
}

func (c *Client) saveRefs(ctx context.Context, refs []sessionRef) error {
	encoded, err := json.Marshal(refs)
	if err != nil {
		return err
	}
	return c.cfg.Store.PutBlob(ctx, sessionIndexKey, encoded)
}

func upsertRef(refs []sessionRef, ref sessionRef) []sessionRef {
	for i := range refs {
		if refs[i].Community == ref.Community && refs[i].Account == ref.Account {
			refs[i] = ref
			return refs
		}
	}
	return append(refs, ref)
}

func accessKey(id [32]byte, account nostr.PubKey) string {
	return accessKeyPrefix + hex.EncodeToString(id[:]) + "/" + account.Hex()
}

func priorAccessKey(id [32]byte, account nostr.PubKey) string {
	return priorAccessKeyPrefix + hex.EncodeToString(id[:]) + "/" + account.Hex()
}

func channelsKey(id [32]byte, account nostr.PubKey) string {
	return channelsKeyPrefix + hex.EncodeToString(id[:]) + "/" + account.Hex()
}

// Restore reopens every session recorded in the store, skipping ones already
// open. It requires a configured store; accounts must be registered first.
func (c *Client) Restore(ctx context.Context) ([]*Session, error) {
	if c.cfg.Store == nil {
		return nil, ErrNoStore
	}
	refs, err := c.loadRefs(ctx)
	if err != nil {
		return nil, err
	}
	var opened []*Session
	for _, ref := range refs {
		if session, ok := c.restoreRef(ctx, ref); ok {
			opened = append(opened, session)
		}
	}
	return opened, nil
}

// RestoreSession reopens the one persisted session for
// (account, communityID), returning the already-open session when it is
// open and (nil, nil) when the store holds no usable record for it. It is
// the lazy counterpart of Restore: a frontend that paints from a persisted
// snapshot only needs the last-opened community at startup, and can restore
// each remaining membership when the user actually opens it instead of
// paying every session's store reads on the startup path. Accounts must be
// registered first, as for Restore.
func (c *Client) RestoreSession(ctx context.Context, account nostr.PubKey, communityID [32]byte) (*Session, error) {
	if c.cfg.Store == nil {
		return nil, ErrNoStore
	}
	if session, ok := c.SessionFor(account, communityID); ok {
		return session, nil
	}
	refs, err := c.loadRefs(ctx)
	if err != nil {
		return nil, err
	}
	wantCommunity := hex.EncodeToString(communityID[:])
	wantAccount := account.Hex()
	for _, ref := range refs {
		if ref.Community != wantCommunity || ref.Account != wantAccount {
			continue
		}
		if session, ok := c.restoreRef(ctx, ref); ok {
			return session, nil
		}
		break
	}
	// A concurrent Restore may have opened it while this call ran.
	if session, ok := c.SessionFor(account, communityID); ok {
		return session, nil
	}
	return nil, nil
}

// restoreRef opens the session recorded by ref. It reports false for every
// skippable record: a corrupt ref/access blob, an unregistered account, or
// a session a concurrent restore already opened.
func (c *Client) restoreRef(ctx context.Context, ref sessionRef) (*Session, bool) {
	id, err := parseHex32(ref.Community)
	if err != nil {
		return nil, false
	}
	account, err := nostr.PubKeyFromHex(ref.Account)
	if err != nil {
		return nil, false
	}
	if _, exists := c.SessionFor(account, id); exists {
		return nil, false
	}
	raw, ok, err := c.cfg.Store.Blob(ctx, accessKeyPrefix+ref.Community+"/"+ref.Account)
	if err != nil || !ok {
		return nil, false
	}
	access, err := decodeAccess(raw)
	if err != nil {
		return nil, false
	}
	session, err := c.OpenSession(account, access)
	if err != nil {
		return nil, false
	}
	return session, true
}

func encodeAccess(a community.Access) ([]byte, error) {
	raw := accessJSON{
		CommunityID:   hex.EncodeToString(a.Identity.ID[:]),
		Owner:         a.Identity.Owner.Hex(),
		OwnerSalt:     hex.EncodeToString(a.Identity.OwnerSalt[:]),
		CommunityRoot: hex.EncodeToString(a.CommunityRoot[:]),
		RootEpoch:     a.RootEpoch,
		Legacy:        a.Legacy,
	}
	if a.ControlPK != nostr.ZeroPK {
		raw.ControlPK = a.ControlPK.Hex()
	}
	if a.ControlRoot != nil {
		raw.ControlRoot = hex.EncodeToString(a.ControlRoot[:])
	}
	return json.Marshal(raw)
}

func decodeAccess(data []byte) (community.Access, error) {
	var raw accessJSON
	if err := json.Unmarshal(data, &raw); err != nil {
		return community.Access{}, err
	}
	var a community.Access
	if _, err := copyHex(a.Identity.ID[:], raw.CommunityID); err != nil {
		return community.Access{}, err
	}
	owner, err := nostr.PubKeyFromHex(raw.Owner)
	if err != nil {
		return community.Access{}, err
	}
	a.Identity.Owner = owner
	if _, err := copyHex(a.Identity.OwnerSalt[:], raw.OwnerSalt); err != nil {
		return community.Access{}, err
	}
	if _, err := copyHex(a.CommunityRoot[:], raw.CommunityRoot); err != nil {
		return community.Access{}, err
	}
	a.RootEpoch = raw.RootEpoch
	a.Legacy = raw.Legacy
	if raw.ControlPK != "" {
		pk, err := nostr.PubKeyFromHex(raw.ControlPK)
		if err != nil {
			return community.Access{}, err
		}
		a.ControlPK = pk
	}
	if raw.ControlRoot != "" {
		var root [32]byte
		if _, err := copyHex(root[:], raw.ControlRoot); err != nil {
			return community.Access{}, err
		}
		a.ControlRoot = &root
	}
	if err := a.Validate(); err != nil {
		return community.Access{}, err
	}
	return a, nil
}

func copyHex(dst []byte, src string) (int, error) {
	b, err := hex.DecodeString(src)
	if err != nil {
		return 0, err
	}
	if len(b) != len(dst) {
		return 0, fmt.Errorf("client: expected %d hex bytes, got %d", len(dst), len(b))
	}
	return copy(dst, b), nil
}

func parseHex32(s string) ([32]byte, error) {
	var out [32]byte
	if _, err := copyHex(out[:], s); err != nil {
		return out, err
	}
	return out, nil
}

// Invite List persistence (CORD-05 §4). The list is self-encrypted kind 13303
// on relays in other clients; here it is kept in the account's local store so
// a Severing Refounding can retire the right links without a GUI round-trip.
// It holds link tokens and link signer secrets, so a configured Config.BlobKey
// seals it at rest.
const inviteListKeyPrefix = "concord/invite-list/"

const labelInviteListBlob = "concord/invite-list-blob"

func inviteListKey(account nostr.PubKey) string { return inviteListKeyPrefix + account.Hex() }

// inviteListEnvelope marks an encrypted Invite List. Version 1 is NIP-44 under
// a key derived from Config.BlobKey and the account.
type inviteListEnvelope struct {
	Version int    `json:"v"`
	NIP44   string `json:"nip44"`
}

// inviteListConvKey derives the account's at-rest conversation key. ok=false
// means no BlobKey is configured and the legacy plaintext form is in use.
func (c *Client) inviteListConvKey(account nostr.PubKey) ([32]byte, bool, error) {
	var out [32]byte
	if len(c.cfg.BlobKey) == 0 {
		return out, false, nil
	}
	derived, err := ckdf.Derive32(c.cfg.BlobKey, account[:], labelInviteListBlob, nil)
	if err != nil {
		return out, false, err
	}
	copy(out[:], derived)
	return out, true, nil
}

// LoadInviteList reads the account's Invite List. It first reads the local
// blob, then (at most once per recovery window) merges the NIP-44-to-self copy
// published on the account's relays. That is how a fresh device, or one whose
// local blob was lost, rebuilds the link tokens and signer secrets. A missing
// blob reads as an empty list; a blob sealed with a key this client does not
// hold is refused rather than misread.
func (c *Client) LoadInviteList(ctx context.Context, account nostr.PubKey) (invite.InviteList, error) {
	list, err := c.loadInviteListLocal(ctx, account)
	if err != nil {
		return invite.InviteList{}, err
	}
	return c.recoverInviteList(ctx, account, list), nil
}

// loadInviteListLocal reads only the local blob.
func (c *Client) loadInviteListLocal(ctx context.Context, account nostr.PubKey) (invite.InviteList, error) {
	var list invite.InviteList
	if c.cfg.Store == nil {
		return list, nil
	}
	raw, ok, err := c.cfg.Store.Blob(ctx, inviteListKey(account))
	if err != nil || !ok {
		return list, err
	}
	var envelope inviteListEnvelope
	if err := json.Unmarshal(raw, &envelope); err == nil && envelope.Version == 1 && envelope.NIP44 != "" {
		conv, encrypted, err := c.inviteListConvKey(account)
		if err != nil {
			return invite.InviteList{}, err
		}
		if !encrypted {
			return invite.InviteList{}, ErrInviteListLocked
		}
		plain, err := nip44.Decrypt(envelope.NIP44, conv)
		if err != nil {
			return invite.InviteList{}, fmt.Errorf("client: cannot open invite list: %w", err)
		}
		raw = []byte(plain)
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return invite.InviteList{}, fmt.Errorf("client: invalid invite list: %w", err)
	}
	return list, nil
}

// SaveInviteList persists the account's Invite List locally and, best effort,
// republishes the NIP-44-to-self copy so another device can recover it. With
// Config.BlobKey set the local blob is NIP-44 sealed; without it the legacy
// plaintext form is written (tests and headless bots).
func (c *Client) SaveInviteList(ctx context.Context, account nostr.PubKey, list invite.InviteList) error {
	if err := c.saveInviteListLocal(ctx, account, list); err != nil {
		return err
	}
	// The local save is authoritative; a relay that rejects the copy must not
	// fail the operation that changed the list.
	c.publishInviteList(ctx, account, list)
	return nil
}

// saveInviteListLocal writes only the local blob.
func (c *Client) saveInviteListLocal(ctx context.Context, account nostr.PubKey, list invite.InviteList) error {
	if c.cfg.Store == nil {
		return nil
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return err
	}
	conv, encrypted, err := c.inviteListConvKey(account)
	if err != nil {
		return err
	}
	if encrypted {
		sealed, err := nip44.Encrypt(string(raw), conv)
		if err != nil {
			return err
		}
		raw, err = json.Marshal(inviteListEnvelope{Version: 1, NIP44: sealed})
		if err != nil {
			return err
		}
	}
	return c.cfg.Store.PutBlob(ctx, inviteListKey(account), raw)
}
