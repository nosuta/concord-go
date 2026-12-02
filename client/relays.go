package client

import (
	"context"
	"strings"
	"time"

	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip65"
)

// relayListTTL bounds how long a discovered NIP-65 relay set is trusted before
// it is fetched again. Relay lists change rarely, so a short cache keeps the
// Community List sync from re-querying kind 10002 on every home-screen load.
const relayListTTL = 10 * time.Minute

// relayListLookupTimeout bounds a cold NIP-65/NIP-17 discovery so a dead
// outbox cannot eat the context a Community List sync needs to read from the
// stock relays.
const relayListLookupTimeout = 2 * time.Second

// maxMetadataRelays caps how many relays a community's metadata may contribute
// to a session's set, so a hostile edition cannot force a subscription fan-out
// across an unbounded relay list.
const maxMetadataRelays = 20

// relayListCache is one account's cached NIP-65 write set.
type relayListCache struct {
	write []string
	at    time.Time
}

// RelayList fetches the account's NIP-65 relay list (kind 10002) from the
// configured relays and returns its read and write sets. The newest event
// wins. A missing list yields empty sets and a nil error: the configured
// relays remain the effective bootstrap set.
func (c *Client) RelayList(ctx context.Context, account nostr.PubKey) (read, write []string, err error) {
	return c.relayListFrom(ctx, c.cfg.Relays, account)
}

// relayListFrom is RelayList with an explicit relay set, so callers that hold a
// better hint (for example an author's outbox lookup) can query there.
func (c *Client) relayListFrom(ctx context.Context, relays []string, account nostr.PubKey) (read, write []string, err error) {
	if c.cfg.Pool == nil {
		return nil, nil, ErrNoPool
	}
	filter := nostr.Filter{
		Kinds:   []nostr.Kind{nostr.KindRelayListMetadata},
		Authors: []nostr.PubKey{account},
	}
	var newest nostr.Event
	var found bool
	for result := range c.cfg.Pool.FetchMany(ctx, relays, filter, nostr.SubscriptionOptions{}) {
		evt := result.Event
		// A relay could return a forged list; only trust a well-formed,
		// correctly-signed event authored by the account.
		if evt.Kind != nostr.KindRelayListMetadata || evt.PubKey != account {
			continue
		}
		if !evt.CheckID() || !evt.VerifySignature() {
			continue
		}
		if !found || evt.CreatedAt > newest.CreatedAt {
			newest, found = evt, true
		}
	}
	if !found {
		return nil, nil, nil
	}
	read, write = nip65.ParseRelayList(newest)
	return mergeRelays(read), mergeRelays(write), nil
}

// accountRelays returns the effective relay set for the account's own events:
// the configured relays, a NIP-46 account's signer relays, the account's NIP-65
// write relays (its outbox), and the relays of the account's open sessions. The
// NIP-65 lookup is cached for relayListTTL and never fails the caller; a fetch
// error simply leaves the configured and session relays in place.
func (c *Client) accountRelays(ctx context.Context, account nostr.PubKey) []string {
	return mergeRelays(c.cfg.Relays, c.signerRelaysFor(account), c.accountWriteRelays(ctx, account), c.sessionRelays(account))
}

// accountWriteRelays returns the account's cached NIP-65 write relays,
// refreshing them when the cache is cold or stale.
func (c *Client) accountWriteRelays(ctx context.Context, account nostr.PubKey) []string {
	if c.cfg.Pool == nil {
		return nil
	}
	c.relayMu.Lock()
	if entry, ok := c.relayCache[account]; ok && c.cfg.Now().Sub(entry.at) < relayListTTL {
		c.relayMu.Unlock()
		return entry.write
	}
	c.relayMu.Unlock()

	// A NIP-46 account's NIP-65 list may live on the signer's relays, so query
	// those alongside the configured set. The stock dictionary relays carry
	// relay lists as well, and are essential once a remote list has replaced
	// the configured relays with an unreachable write set: without them this
	// lookup blocks until the caller's whole context is spent, leaving no time
	// to fetch the Community List itself.
	via := mergeRelays(c.cfg.Relays, c.signerRelaysFor(account), invite.StockRelays)
	// Bound the discovery independently of the caller's budget: a cold relay
	// list must never consume a Community List sync's entire timeout.
	lookupCtx, cancel := context.WithTimeout(ctx, relayListLookupTimeout)
	defer cancel()
	_, write, err := c.relayListFrom(lookupCtx, via, account)
	if err != nil {
		return nil
	}
	c.relayMu.Lock()
	c.relayCache[account] = relayListCache{write: write, at: c.cfg.Now()}
	c.relayMu.Unlock()
	return write
}

// sessionRelays unions the relay sets of every open session owned by account.
func (c *Client) sessionRelays(account nostr.PubKey) []string {
	var out []string
	for _, s := range c.Sessions() {
		if s.Account() == account {
			out = append(out, s.Relays()...)
		}
	}
	return out
}

// metadataRelays validates the relays a community's metadata names, dropping
// anything that is not a usable relay URL and capping the count. It returns
// the normalized URLs in first-seen order.
func metadataRelays(relays []string) []string {
	out := make([]string, 0, len(relays))
	for _, relay := range relays {
		if len(out) >= maxMetadataRelays {
			break
		}
		relay = strings.TrimSpace(relay)
		if relay == "" || !nostr.IsValidRelayURL(relay) {
			continue
		}
		out = append(out, nostr.NormalizeURL(relay))
	}
	return out
}
