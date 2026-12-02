package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip44"
)

// ErrBadBunkerURI marks a malformed or unsupported bunker:// URI.
var ErrBadBunkerURI = errors.New("client: invalid bunker:// URI")

// bunkerRequest is the NIP-46 JSON-RPC request carried on kind 24133.
type bunkerRequest struct {
	ID     string   `json:"id"`
	Method string   `json:"method"`
	Params []string `json:"params"`
}

// bunkerResponse is the NIP-46 JSON-RPC response carried on kind 24133.
type bunkerResponse struct {
	ID     string `json:"id"`
	Error  string `json:"error,omitempty"`
	Result string `json:"result,omitempty"`
}

// BunkerURI is a parsed bunker:// remote-signer connection string.
type BunkerURI struct {
	// Target is the remote signer's public key.
	Target nostr.PubKey
	// Relays are the signer's relays the client subscribes to and publishes on.
	Relays []string
	// Secret authorizes the connection when the signer requires one.
	Secret string
}

// ParseBunkerURI parses a bunker:// URI of the form
//
//	bunker://<remote-signer-pubkey>?relay=<wss…>&relay=<wss…>&secret=<hex>
//
// It performs no I/O, so it is also the validator a frontend uses before
// attempting a login.
func ParseBunkerURI(raw string) (BunkerURI, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "bunker" {
		return BunkerURI{}, fmt.Errorf("%w: not a bunker:// URI", ErrBadBunkerURI)
	}
	target, err := nostr.PubKeyFromHex(u.Host)
	if err != nil {
		return BunkerURI{}, fmt.Errorf("%w: invalid signer pubkey", ErrBadBunkerURI)
	}
	relays := make([]string, 0, len(u.Query()["relay"]))
	for _, relay := range u.Query()["relay"] {
		relay = strings.TrimSpace(relay)
		if relay == "" {
			continue
		}
		relays = append(relays, relay)
	}
	if len(relays) == 0 {
		return BunkerURI{}, fmt.Errorf("%w: no relay= parameter", ErrBadBunkerURI)
	}
	return BunkerURI{Target: target, Relays: relays, Secret: u.Query().Get("secret")}, nil
}

// bunkerTransport carries NIP-46 requests to one remote signer over a relay
// pool. A single always-on subscription receives responses; requests are
// correlated by the id echoed in the response. The transport is created once
// per account and lives until Client.Close cancels it.
type bunkerTransport struct {
	pool      Pool
	target    nostr.PubKey
	relays    []string
	clientKey nostr.SecretKey
	clientPub nostr.PubKey
	convKey   [32]byte

	ctx    context.Context
	cancel context.CancelFunc

	startOnce sync.Once
	serial    atomic.Uint64

	mu      sync.Mutex
	pending map[string]chan bunkerResponse
}

// newBunkerTransport builds and starts a transport. startOnce ensures the
// response subscription is opened exactly once, even across an offline restart
// registration and the first signature.
func (c *Client) newBunkerTransport(target nostr.PubKey, relays []string, clientKey nostr.SecretKey) (*bunkerTransport, error) {
	if c.cfg.Pool == nil {
		return nil, ErrNoPool
	}
	if clientKey == (nostr.SecretKey{}) {
		return nil, errors.New("client: bunker client key is required")
	}
	conv, err := nip44.GenerateConversationKey(target, clientKey)
	if err != nil {
		return nil, fmt.Errorf("client: bunker conversation key: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t := &bunkerTransport{
		pool:      c.cfg.Pool,
		target:    target,
		relays:    append([]string(nil), relays...),
		clientKey: clientKey,
		clientPub: clientKey.Public(),
		convKey:   conv,
		ctx:       ctx,
		cancel:    cancel,
		pending:   map[string]chan bunkerResponse{},
	}
	c.bunkerMu.Lock()
	if c.bunkers == nil {
		c.bunkers = map[*bunkerTransport]struct{}{}
	}
	c.bunkers[t] = struct{}{}
	c.bunkerMu.Unlock()
	return t, nil
}

// start opens the response subscription. It is idempotent.
func (t *bunkerTransport) start() {
	t.startOnce.Do(func() {
		events := t.pool.SubscribeMany(t.ctx, t.relays, nostr.Filter{
			Kinds: []nostr.Kind{nostr.KindNostrConnect},
			Tags:  nostr.TagMap{"p": []string{t.clientPub.Hex()}},
		}, nostr.SubscriptionOptions{Label: "concord-nip46"})
		go func() {
			for ev := range events {
				t.dispatch(ev.Event)
			}
		}()
	})
}

// dispatch routes one inbound 24133 event to the waiting caller.
func (t *bunkerTransport) dispatch(ev nostr.Event) {
	if ev.Kind != nostr.KindNostrConnect {
		return
	}
	// Responses come from the signer; our own requests must never be matched
	// as replies (a relay or fake pool may echo them back).
	if ev.PubKey == t.clientPub {
		return
	}
	plain, err := nip44.Decrypt(ev.Content, t.convKey)
	if err != nil {
		return
	}
	var resp bunkerResponse
	if err := json.Unmarshal([]byte(plain), &resp); err != nil {
		return
	}
	t.mu.Lock()
	ch, ok := t.pending[resp.ID]
	t.mu.Unlock()
	if !ok {
		return
	}
	select {
	case ch <- resp:
	default:
	}
}

// rpc sends one NIP-46 request and waits for the matching response. ctx bounds
// the wait so a frontend can cancel a pending signer approval.
func (t *bunkerTransport) rpc(ctx context.Context, method string, params []string) (string, error) {
	t.start()
	id := fmt.Sprintf("concord-%d", t.serial.Add(1))
	payload, err := json.Marshal(bunkerRequest{ID: id, Method: method, Params: params})
	if err != nil {
		return "", err
	}
	content, err := nip44.Encrypt(string(payload), t.convKey)
	if err != nil {
		return "", fmt.Errorf("client: bunker encrypt request: %w", err)
	}
	ev := nostr.Event{
		Kind:      nostr.KindNostrConnect,
		Content:   content,
		CreatedAt: nostr.Now(),
		Tags:      nostr.Tags{{"p", t.target.Hex()}},
	}
	if err := ev.Sign(t.clientKey); err != nil {
		return "", fmt.Errorf("client: bunker sign request: %w", err)
	}

	wait := make(chan bunkerResponse, 1)
	t.mu.Lock()
	t.pending[id] = wait
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		delete(t.pending, id)
		t.mu.Unlock()
	}()

	if err := t.publish(ctx, ev); err != nil {
		return "", err
	}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-t.ctx.Done():
		return "", ErrClosed
	case resp := <-wait:
		if resp.Error != "" {
			return "", fmt.Errorf("client: bunker %s rejected: %s", method, resp.Error)
		}
		return resp.Result, nil
	}
}

// publish delivers the request and requires at least one relay to accept it.
func (t *bunkerTransport) publish(ctx context.Context, ev nostr.Event) error {
	results := t.pool.PublishMany(ctx, t.relays, ev)
	var errs []error
	ok := false
	for result := range results {
		if result.Error == nil {
			ok = true
			continue
		}
		errs = append(errs, fmt.Errorf("client: bunker publish to %s: %w", result.RelayURL, result.Error))
	}
	if ok {
		return nil
	}
	if len(errs) == 0 {
		return errors.New("client: bunker request went to no relay")
	}
	return errors.Join(errs...)
}

func (t *bunkerTransport) close() {
	t.cancel()
	t.mu.Lock()
	t.pending = map[string]chan bunkerResponse{}
	t.mu.Unlock()
}

// nip46Keyer adapts a NIP-46 remote signer to nostr.Keyer. The account secret
// never leaves the signer: every signature and NIP-44 operation is an RPC.
type nip46Keyer struct {
	transport *bunkerTransport
	pub       nostr.PubKey
}

// GetPublicKey returns the account key the signer reported at login; it is
// cached so startup never has to contact the signer.
func (k *nip46Keyer) GetPublicKey(context.Context) (nostr.PubKey, error) {
	return k.pub, nil
}

// SignEvent asks the remote signer for a signature and installs the returned
// id, pubkey, and signature. The result is re-verified so a misbehaving signer
// cannot inject an event under another identity.
func (k *nip46Keyer) SignEvent(ctx context.Context, ev *nostr.Event) error {
	result, err := k.transport.rpc(ctx, "sign_event", []string{ev.String()})
	if err != nil {
		return err
	}
	var signed nostr.Event
	if err := json.Unmarshal([]byte(result), &signed); err != nil {
		return fmt.Errorf("client: bunker decode signed event: %w", err)
	}
	if signed.PubKey != k.pub {
		return errors.New("client: bunker signed with a different key")
	}
	if !signed.CheckID() || !signed.VerifySignature() {
		return errors.New("client: bunker returned an invalid signature")
	}
	*ev = signed
	return nil
}

// Encrypt performs NIP-44 through the signer, which the self-encrypted
// Community List and gift wrap need.
func (k *nip46Keyer) Encrypt(ctx context.Context, plaintext string, recipient nostr.PubKey) (string, error) {
	return k.transport.rpc(ctx, "nip44_encrypt", []string{recipient.Hex(), plaintext})
}

// Decrypt performs NIP-44 through the signer.
func (k *nip46Keyer) Decrypt(ctx context.Context, ciphertext string, sender nostr.PubKey) (string, error) {
	return k.transport.rpc(ctx, "nip44_decrypt", []string{sender.Hex(), ciphertext})
}

// BunkerAccount is the persisted material needed to re-register a NIP-46
// remote-signer account without contacting the signer again.
type BunkerAccount struct {
	// Pubkey is the account's public key (what the signer returned from
	// get_public_key).
	Pubkey nostr.PubKey
	// Target is the remote signer's public key.
	Target nostr.PubKey
	// Relays is the signer's relay set.
	Relays []string
	// ClientKey is this device's throwaway key for talking to the signer. It
	// must be persisted so the signer keeps recognizing this device.
	ClientKey nostr.SecretKey
}

// AddBunkerAccount connects to the signer named by a bunker:// URI and
// registers the account it controls. clientKey is the throwaway key this
// device uses with the signer; when zero a fresh one is generated. The
// effective client key is returned so the caller can persist it (sealed)
// alongside the URI for an offline restart.
//
// The account secret never enters the engine: signing and NIP-44 go through
// the signer, and operations that need the raw secret fail with
// ErrExternalSigner.
func (c *Client) AddBunkerAccount(ctx context.Context, uri string, clientKey nostr.SecretKey) (nostr.PubKey, nostr.SecretKey, error) {
	parsed, err := ParseBunkerURI(uri)
	if err != nil {
		return nostr.PubKey{}, nostr.SecretKey{}, err
	}
	if c.cfg.Pool == nil {
		return nostr.PubKey{}, nostr.SecretKey{}, ErrNoPool
	}
	if clientKey == (nostr.SecretKey{}) {
		clientKey = nostr.Generate()
	}
	transport, err := c.newBunkerTransport(parsed.Target, parsed.Relays, clientKey)
	if err != nil {
		return nostr.PubKey{}, nostr.SecretKey{}, err
	}
	transport.start()
	if parsed.Secret != "" {
		if _, err := transport.rpc(ctx, "connect", []string{parsed.Target.Hex(), parsed.Secret}); err != nil {
			transport.close()
			return nostr.PubKey{}, nostr.SecretKey{}, fmt.Errorf("client: bunker connect: %w", err)
		}
	}
	result, err := transport.rpc(ctx, "get_public_key", nil)
	if err != nil {
		transport.close()
		return nostr.PubKey{}, nostr.SecretKey{}, fmt.Errorf("client: bunker get_public_key: %w", err)
	}
	pub, err := nostr.PubKeyFromHex(result)
	if err != nil {
		transport.close()
		return nostr.PubKey{}, nostr.SecretKey{}, fmt.Errorf("client: bunker returned an invalid pubkey: %w", err)
	}
	if _, err := c.AddExternalAccount(pub, &nip46Keyer{transport: transport, pub: pub}); err != nil {
		transport.close()
		return nostr.PubKey{}, nostr.SecretKey{}, err
	}
	c.setSignerRelays(pub, parsed.Relays)
	return pub, clientKey, nil
}

// AddBunkerKeyer registers a NIP-46 account from persisted material without
// contacting the signer. It is the offline restart path: the keyer signs
// lazily, so an unreachable signer only fails the first operation that needs
// it.
func (c *Client) AddBunkerKeyer(acct BunkerAccount) (nostr.PubKey, error) {
	if acct.Pubkey == nostr.ZeroPK || acct.Target == nostr.ZeroPK || acct.ClientKey == (nostr.SecretKey{}) {
		return nostr.PubKey{}, ErrNoAccount
	}
	transport, err := c.newBunkerTransport(acct.Target, acct.Relays, acct.ClientKey)
	if err != nil {
		return nostr.PubKey{}, err
	}
	transport.start()
	c.setSignerRelays(acct.Pubkey, acct.Relays)
	return c.AddExternalAccount(acct.Pubkey, &nip46Keyer{transport: transport, pub: acct.Pubkey})
}

// setSignerRelays records a NIP-46 account's signer relays, which join its
// bootstrap read set so the engine can find the account's NIP-65 list and
// Community List on the relays the signer already uses.
func (c *Client) setSignerRelays(pub nostr.PubKey, relays []string) {
	c.bunkerMu.Lock()
	if c.signerRelays == nil {
		c.signerRelays = map[nostr.PubKey][]string{}
	}
	c.signerRelays[pub] = mergeRelays(relays)
	c.bunkerMu.Unlock()
}

// signerRelaysFor returns a copy of a NIP-46 account's signer relays, or nil
// for a non-bunker account.
func (c *Client) signerRelaysFor(pub nostr.PubKey) []string {
	c.bunkerMu.Lock()
	defer c.bunkerMu.Unlock()
	return append([]string(nil), c.signerRelays[pub]...)
}

// closeBunkers cancels every registered transport. It is called from
// Client.Close so no subscription outlives the client.
func (c *Client) closeBunkers() {
	c.bunkerMu.Lock()
	transports := make([]*bunkerTransport, 0, len(c.bunkers))
	for t := range c.bunkers {
		transports = append(transports, t)
	}
	c.bunkers = nil
	c.bunkerMu.Unlock()
	for _, t := range transports {
		t.close()
	}
}

var _ nostr.Keyer = (*nip46Keyer)(nil)
