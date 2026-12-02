package client

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip44"
)

// fakeBunker answers NIP-46 requests over a fakePool. It holds the user's
// secret key on behalf of the "remote signer", which is exactly what a bunker
// keyer must never do.
type fakeBunker struct {
	pool          *fakePool
	signerKey     nostr.SecretKey
	userKey       nostr.SecretKey
	connectSecret string

	mu      sync.Mutex
	methods []string
}

func newFakeBunker(t *testing.T, pool *fakePool, signerKey, userKey nostr.SecretKey) *fakeBunker {
	t.Helper()
	fb := &fakeBunker{pool: pool, signerKey: signerKey, userKey: userKey}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	events := pool.SubscribeMany(ctx, nil, nostr.Filter{}, nostr.SubscriptionOptions{})
	go func() {
		for ev := range events {
			fb.handle(ev.Event)
		}
	}()
	return fb
}

func (fb *fakeBunker) called(method string) bool {
	fb.mu.Lock()
	defer fb.mu.Unlock()
	for _, m := range fb.methods {
		if m == method {
			return true
		}
	}
	return false
}

func (fb *fakeBunker) handle(ev nostr.Event) {
	if ev.Kind != nostr.KindNostrConnect || ev.PubKey == fb.signerKey.Public() {
		return
	}
	conv, err := nip44.GenerateConversationKey(ev.PubKey, fb.signerKey)
	if err != nil {
		return
	}
	plain, err := nip44.Decrypt(ev.Content, conv)
	if err != nil {
		return
	}
	var req bunkerRequest
	if err := json.Unmarshal([]byte(plain), &req); err != nil {
		return
	}
	fb.mu.Lock()
	fb.methods = append(fb.methods, req.Method)
	fb.mu.Unlock()

	resp := bunkerResponse{ID: req.ID}
	switch req.Method {
	case "connect":
		if fb.connectSecret != "" && (len(req.Params) < 2 || req.Params[1] != fb.connectSecret) {
			resp.Error = "invalid secret"
		} else {
			resp.Result = "ack"
		}
	case "ping":
		resp.Result = "pong"
	case "get_public_key":
		resp.Result = fb.userKey.Public().Hex()
	case "sign_event":
		var toSign nostr.Event
		if len(req.Params) < 1 || json.Unmarshal([]byte(req.Params[0]), &toSign) != nil {
			resp.Error = "bad event"
			break
		}
		if err := toSign.Sign(fb.userKey); err != nil {
			resp.Error = err.Error()
			break
		}
		resp.Result = toSign.String()
	case "nip44_encrypt":
		recipient, err := nostr.PubKeyFromHex(req.Params[0])
		if err != nil {
			resp.Error = err.Error()
			break
		}
		ck, err := nip44.GenerateConversationKey(recipient, fb.userKey)
		if err != nil {
			resp.Error = err.Error()
			break
		}
		ct, err := nip44.Encrypt(req.Params[1], ck)
		if err != nil {
			resp.Error = err.Error()
			break
		}
		resp.Result = ct
	case "nip44_decrypt":
		sender, err := nostr.PubKeyFromHex(req.Params[0])
		if err != nil {
			resp.Error = err.Error()
			break
		}
		ck, err := nip44.GenerateConversationKey(sender, fb.userKey)
		if err != nil {
			resp.Error = err.Error()
			break
		}
		pt, err := nip44.Decrypt(req.Params[1], ck)
		if err != nil {
			resp.Error = err.Error()
			break
		}
		resp.Result = pt
	default:
		resp.Error = "unsupported method " + req.Method
	}
	fb.reply(ev.PubKey, resp)
}

func (fb *fakeBunker) reply(to nostr.PubKey, resp bunkerResponse) {
	conv, err := nip44.GenerateConversationKey(to, fb.signerKey)
	if err != nil {
		return
	}
	payload, err := json.Marshal(resp)
	if err != nil {
		return
	}
	content, err := nip44.Encrypt(string(payload), conv)
	if err != nil {
		return
	}
	ev := nostr.Event{
		Kind:      nostr.KindNostrConnect,
		Content:   content,
		CreatedAt: nostr.Now(),
		Tags:      nostr.Tags{{"p", to.Hex()}},
	}
	if err := ev.Sign(fb.signerKey); err != nil {
		return
	}
	fb.pool.PublishMany(context.Background(), nil, ev)
}

func newBunkerClient(t *testing.T, pool *fakePool) *Client {
	t.Helper()
	c, err := New(Config{Pool: pool})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func bunkerURI(signer nostr.PubKey, relays []string, secret string) string {
	uri := "bunker://" + signer.Hex()
	sep := "?"
	for _, relay := range relays {
		uri += sep + "relay=" + relay
		sep = "&"
	}
	if secret != "" {
		uri += "&secret=" + secret
	}
	return uri
}

func TestParseBunkerURI(t *testing.T) {
	signer := nostr.Generate().Public()
	got, err := ParseBunkerURI(bunkerURI(signer, []string{"wss://relay.example", "wss://relay2.example"}, "s3cret"))
	if err != nil {
		t.Fatalf("ParseBunkerURI: %v", err)
	}
	if got.Target != signer {
		t.Fatalf("target = %s, want %s", got.Target.Hex(), signer.Hex())
	}
	if len(got.Relays) != 2 || got.Relays[0] != "wss://relay.example" {
		t.Fatalf("relays = %v", got.Relays)
	}
	if got.Secret != "s3cret" {
		t.Fatalf("secret = %q", got.Secret)
	}

	bad := []string{
		"nostrconnect://abc",
		"bunker://nothex?relay=wss://r",
		"bunker://" + signer.Hex(),
		"bunker://" + signer.Hex() + "?relay=",
	}
	for _, raw := range bad {
		if _, err := ParseBunkerURI(raw); !errors.Is(err, ErrBadBunkerURI) {
			t.Fatalf("ParseBunkerURI(%q) err = %v, want ErrBadBunkerURI", raw, err)
		}
	}
}

func TestAddBunkerAccountRegistersAndSigns(t *testing.T) {
	pool := newFakePool()
	signerKey := nostr.Generate()
	userKey := nostr.Generate()
	fb := newFakeBunker(t, pool, signerKey, userKey)
	fb.connectSecret = "s3cret"
	c := newBunkerClient(t, pool)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pub, clientKey, err := c.AddBunkerAccount(ctx, bunkerURI(signerKey.Public(), []string{"wss://relay.example"}, "s3cret"), nostr.SecretKey{})
	if err != nil {
		t.Fatalf("AddBunkerAccount: %v", err)
	}
	if pub != userKey.Public() {
		t.Fatalf("pubkey = %s, want %s", pub.Hex(), userKey.Public().Hex())
	}
	if clientKey == (nostr.SecretKey{}) {
		t.Fatalf("expected a generated client key")
	}
	if !fb.called("connect") || !fb.called("get_public_key") {
		t.Fatalf("signer methods = %v", fb.methods)
	}

	// The raw secret must never be available through the external keyer.
	if _, ok := c.accountKey(pub); ok {
		t.Fatalf("bunker account unexpectedly exposes a raw secret")
	}
	keyer, ok := c.accountSigner(pub)
	if !ok {
		t.Fatalf("bunker account not registered")
	}
	ev := &nostr.Event{Kind: nostr.KindTextNote, CreatedAt: nostr.Now(), Content: "hello"}
	if err := keyer.SignEvent(ctx, ev); err != nil {
		t.Fatalf("SignEvent: %v", err)
	}
	if ev.PubKey != userKey.Public() || !ev.CheckID() || !ev.VerifySignature() {
		t.Fatalf("signed event invalid: %+v", ev)
	}
	if !fb.called("sign_event") {
		t.Fatalf("signer did not see sign_event: %v", fb.methods)
	}
}

func TestBunkerNIP44RoundTrip(t *testing.T) {
	pool := newFakePool()
	signerKey := nostr.Generate()
	userKey := nostr.Generate()
	newFakeBunker(t, pool, signerKey, userKey)
	c := newBunkerClient(t, pool)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pub, _, err := c.AddBunkerAccount(ctx, bunkerURI(signerKey.Public(), []string{"wss://relay.example"}, ""), nostr.SecretKey{})
	if err != nil {
		t.Fatalf("AddBunkerAccount: %v", err)
	}
	keyer, _ := c.accountSigner(pub)
	peer := nostr.Generate()

	cipher, err := keyer.Encrypt(ctx, "hi peer", peer.Public())
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	// The peer decrypts with the user key; verify against a local keyer.
	conv, err := nip44.GenerateConversationKey(pub, peer)
	if err != nil {
		t.Fatalf("conversation key: %v", err)
	}
	plain, err := nip44.Decrypt(cipher, conv)
	if err != nil || plain != "hi peer" {
		t.Fatalf("decrypt = %q, %v", plain, err)
	}

	// And inbound ciphertext from the peer decrypts through the signer.
	peerConv, err := nip44.GenerateConversationKey(pub, peer)
	if err != nil {
		t.Fatalf("conversation key: %v", err)
	}
	inbound, err := nip44.Encrypt("from peer", peerConv)
	if err != nil {
		t.Fatalf("encrypt inbound: %v", err)
	}
	got, err := keyer.Decrypt(ctx, inbound, peer.Public())
	if err != nil || got != "from peer" {
		t.Fatalf("Decrypt = %q, %v", got, err)
	}
}

func TestAddBunkerKeyerIsOffline(t *testing.T) {
	pool := newFakePool()
	signerKey := nostr.Generate()
	userKey := nostr.Generate()
	c := newBunkerClient(t, pool)

	// No signer is reachable yet: registration must not touch the network.
	pub, err := c.AddBunkerKeyer(BunkerAccount{
		Pubkey:    userKey.Public(),
		Target:    signerKey.Public(),
		Relays:    []string{"wss://relay.example"},
		ClientKey: nostr.Generate(),
	})
	if err != nil {
		t.Fatalf("AddBunkerKeyer: %v", err)
	}
	if pub != userKey.Public() {
		t.Fatalf("pubkey = %s", pub.Hex())
	}

	// Once the signer is online the lazily-started transport signs.
	fb := newFakeBunker(t, pool, signerKey, userKey)
	keyer, _ := c.accountSigner(pub)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ev := &nostr.Event{Kind: nostr.KindTextNote, CreatedAt: nostr.Now(), Content: "late"}
	if err := keyer.SignEvent(ctx, ev); err != nil {
		t.Fatalf("SignEvent: %v", err)
	}
	if ev.PubKey != userKey.Public() || !fb.called("sign_event") {
		t.Fatalf("event not signed through the signer")
	}
}

// TestBunkerSignerRelaysJoinAccountRelays covers remote-signer accounts on a
// fresh device: the signer's relays are the only relay hint the engine has, so
// they join the account's bootstrap read set where its NIP-65 list and
// Community List may live.
func TestBunkerSignerRelaysJoinAccountRelays(t *testing.T) {
	pool := newFakePool()
	signerKey := nostr.Generate()
	userKey := nostr.Generate()
	c, err := New(Config{Pool: pool, Relays: []string{"wss://outbox.example"}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })

	pub, err := c.AddBunkerKeyer(BunkerAccount{
		Pubkey:    userKey.Public(),
		Target:    signerKey.Public(),
		Relays:    []string{"wss://signer.example"},
		ClientKey: nostr.Generate(),
	})
	if err != nil {
		t.Fatalf("AddBunkerKeyer: %v", err)
	}
	got := c.accountRelays(context.Background(), pub)
	if !containsRelay(got, "wss://signer.example") {
		t.Fatalf("accountRelays = %v, want the signer relay", got)
	}
	if !containsRelay(got, "wss://outbox.example") {
		t.Fatalf("accountRelays = %v, want the configured outbox", got)
	}
}

func TestAddBunkerAccountRejectsBadSecret(t *testing.T) {
	pool := newFakePool()
	signerKey := nostr.Generate()
	userKey := nostr.Generate()
	fb := newFakeBunker(t, pool, signerKey, userKey)
	fb.connectSecret = "expected"
	c := newBunkerClient(t, pool)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, err := c.AddBunkerAccount(ctx, bunkerURI(signerKey.Public(), []string{"wss://relay.example"}, "wrong"), nostr.SecretKey{})
	if err == nil || !strings.Contains(err.Error(), "rejected") {
		t.Fatalf("err = %v, want a connect rejection", err)
	}
}

func TestCloseStopsBunkerTransport(t *testing.T) {
	pool := newFakePool()
	signerKey := nostr.Generate()
	userKey := nostr.Generate()
	newFakeBunker(t, pool, signerKey, userKey)
	c := newBunkerClient(t, pool)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, _, err := c.AddBunkerAccount(ctx, bunkerURI(signerKey.Public(), []string{"wss://relay.example"}, ""), nostr.SecretKey{}); err != nil {
		t.Fatalf("AddBunkerAccount: %v", err)
	}
	pool.waitForSubscribers(t, 2)
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if pool.subscriberCount() < 2 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("bunker subscription outlived Close: %d subscribers", pool.subscriberCount())
}
