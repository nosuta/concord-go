package client

import (
	"context"
	"errors"
	"strings"

	"github.com/nosuta/concord-go/pkg/dm"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip65"
)

// RelayLists is an account's advertised relay sets as read from relays, each
// with the created_at (unix milliseconds) of the event it came from. A zero
// timestamp means no such event was found.
type RelayLists struct {
	// Read and Write are the NIP-65 kind-10002 read/write sets.
	Read  []string
	Write []string
	// ReadAt is the kind-10002 created_at in unix milliseconds.
	ReadAt wire.Millis
	// Dm is the NIP-17 kind-10050 DM relay set.
	Dm []string
	// DmAt is the kind-10050 created_at in unix milliseconds.
	DmAt wire.Millis
}

// PublishRelayList publishes the account's NIP-65 relay list (kind 10002):
// write-only relays get a "write" marker, read-only a "read" marker, and relays
// in both get no marker. at is the millisecond edit time; the event's
// created_at is its whole seconds. The event is sent to every effective relay
// (configured, outbox, signer, and open community sessions) and the call waits
// for each result, so a community relay is not skipped when another relay
// accepts first. It succeeds when at least one relay accepted.
func (c *Client) PublishRelayList(ctx context.Context, account nostr.PubKey, read, write []string, at wire.Millis) error {
	ev, err := c.buildRelayList(ctx, account, nostr.KindRelayListMetadata, read, write, at)
	if err != nil {
		return err
	}
	relays := c.accountRelays(ctx, account)
	if len(relays) == 0 {
		return errors.New("client: no relays to publish the relay list to")
	}
	if err := c.publishEventToAll(ctx, relays, ev); err != nil {
		return err
	}
	// Keep the outbox cache in step with what was just published, so the next
	// accountRelays call does not refetch the stale list.
	c.relayMu.Lock()
	c.relayCache[account] = relayListCache{write: normalizeRelaySet(write), at: c.cfg.Now()}
	c.relayMu.Unlock()
	return nil
}

// PublishDmRelayList publishes the account's NIP-17 DM relay list (kind 10050),
// advertising where it wants to receive direct messages. It is sent to every
// effective relay and waits for each result, like PublishRelayList.
func (c *Client) PublishDmRelayList(ctx context.Context, account nostr.PubKey, relays []string, at wire.Millis) error {
	if c.cfg.Pool == nil {
		return ErrNoPool
	}
	if _, ok := c.accountSigner(account); !ok {
		return ErrNoAccount
	}
	if at == 0 {
		at = c.Now()
	}
	normalized := normalizeRelaySet(relays)
	tags := make(nostr.Tags, 0, len(normalized))
	for _, url := range normalized {
		tags = append(tags, nostr.Tag{"relay", url})
	}
	ev := nostr.Event{
		Kind:      dm.KindDMRelayList,
		PubKey:    account,
		CreatedAt: nostr.Timestamp(int64(at) / 1000),
		Tags:      tags,
	}
	signer, _ := c.accountSigner(account)
	if err := signer.SignEvent(ctx, &ev); err != nil {
		return err
	}
	targets := c.accountRelays(ctx, account)
	if len(targets) == 0 {
		return errors.New("client: no relays to publish the DM relay list to")
	}
	if err := c.publishEventToAll(ctx, targets, ev); err != nil {
		return err
	}
	c.relayMu.Lock()
	c.dmRelayCache[account] = relayListCache{write: normalized, at: c.cfg.Now()}
	c.relayMu.Unlock()
	return nil
}

// SyncRelayLists fetches the newest valid kind-10002 and kind-10050 events
// authored by account and returns their parsed sets with timestamps. A missing
// list yields an empty set and a zero timestamp; a fetch error on either query
// fails the call.
//
// The account's own list is the only pointer to where it lives, so when the
// configured relays (and the NIP-46 signer / open sessions) do not carry it,
// the query is retried once against Config.DiscoveryRelays. That keeps the
// discovery set — which sees the account's pubkey — out of the common case
// where the list is already reachable.
func (c *Client) SyncRelayLists(ctx context.Context, account nostr.PubKey) (RelayLists, error) {
	if c.cfg.Pool == nil {
		return RelayLists{}, ErrNoPool
	}
	via := mergeRelays(c.cfg.Relays, c.cfg.ReadRelays, c.cfg.DmRelays, c.signerRelaysFor(account), c.sessionRelays(account))
	fetch := func(kind nostr.Kind) (nostr.Event, error) {
		filter := nostr.Filter{Kinds: []nostr.Kind{kind}, Authors: []nostr.PubKey{account}}
		ev, err := c.fetchNewest(ctx, via, filter, nostr.SubscriptionOptions{})
		if errors.Is(err, ErrReferenceNotFound) && len(c.cfg.DiscoveryRelays) > 0 {
			discovery := mergeRelays(via, c.cfg.DiscoveryRelays)
			ev, err = c.fetchNewest(ctx, discovery, filter, nostr.SubscriptionOptions{})
		}
		return ev, err
	}
	var out RelayLists
	if ev, err := fetch(nostr.KindRelayListMetadata); err == nil {
		read, write := nip65.ParseRelayList(ev)
		out.Read = mergeRelays(read)
		out.Write = mergeRelays(write)
		out.ReadAt = wire.Millis(int64(ev.CreatedAt) * 1000)
	} else if !errors.Is(err, ErrReferenceNotFound) {
		return out, err
	}
	if ev, err := fetch(dm.KindDMRelayList); err == nil {
		out.Dm = dm.Relays(ev)
		out.DmAt = wire.Millis(int64(ev.CreatedAt) * 1000)
	} else if !errors.Is(err, ErrReferenceNotFound) {
		return out, err
	}
	return out, nil
}

// buildRelayList signs a NIP-65 kind-10002 event for read/write. It has its own
// kind parameter so the caller can validate the account before building.
func (c *Client) buildRelayList(ctx context.Context, account nostr.PubKey, kind nostr.Kind, read, write []string, at wire.Millis) (nostr.Event, error) {
	if c.cfg.Pool == nil {
		return nostr.Event{}, ErrNoPool
	}
	signer, ok := c.accountSigner(account)
	if !ok {
		return nostr.Event{}, ErrNoAccount
	}
	if at == 0 {
		at = c.Now()
	}
	read = normalizeRelaySet(read)
	write = normalizeRelaySet(write)
	inRead := make(map[string]bool, len(read))
	for _, url := range read {
		inRead[url] = true
	}
	inWrite := make(map[string]bool, len(write))
	for _, url := range write {
		inWrite[url] = true
	}
	tags := make(nostr.Tags, 0, len(read)+len(write))
	seen := make(map[string]bool, len(read)+len(write))
	emit := func(url, marker string) {
		if seen[url] {
			return
		}
		seen[url] = true
		tag := nostr.Tag{"r", url}
		if marker != "" {
			tag = append(tag, marker)
		}
		tags = append(tags, tag)
	}
	for _, url := range write {
		if inRead[url] {
			emit(url, "")
		} else {
			emit(url, "write")
		}
	}
	for _, url := range read {
		if !inWrite[url] {
			emit(url, "read")
		}
	}
	ev := nostr.Event{
		Kind:      kind,
		PubKey:    account,
		CreatedAt: nostr.Timestamp(int64(at) / 1000),
		Tags:      tags,
	}
	if err := signer.SignEvent(ctx, &ev); err != nil {
		return nostr.Event{}, err
	}
	return ev, nil
}

// normalizeRelaySet trims, validates, normalizes, and deduplicates relay URLs,
// preserving first-seen order.
func normalizeRelaySet(relays []string) []string {
	out := make([]string, 0, len(relays))
	seen := map[string]bool{}
	for _, url := range relays {
		url = strings.TrimSpace(url)
		if url == "" || !nostr.IsValidRelayURL(url) {
			continue
		}
		url = nostr.NormalizeURL(url)
		if seen[url] {
			continue
		}
		seen[url] = true
		out = append(out, url)
	}
	return out
}
