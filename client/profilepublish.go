package client

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// profileMergeTimeout bounds the best-effort read of the account's current
// kind-0 event before an edit is published. The read exists only to preserve
// keys this engine does not model (banner, website, lud16, ...), so a slow relay
// must not stall the save: once it expires the edit is published from the
// edited fields alone.
const profileMergeTimeout = 3 * time.Second

// ProfileDraft is the editable part of one account's kind-0 metadata (NIP-01).
// Every field is optional. An empty value removes that key from the published
// content rather than writing an empty string, so a cleared field really is
// cleared on every conforming client.
type ProfileDraft struct {
	Name        string
	DisplayName string
	About       string
	Picture     string
	NIP05       string
	// Bot publishes the NIP-24 "bot" flag: the account self-identifies as
	// automated. False omits the key.
	Bot bool
}

// PublishProfile publishes an edited kind-0 profile for account and updates the
// local profile cache, so callers see the new metadata without waiting for a
// relay round trip. The event is sent to every effective relay (configured,
// outbox, signer, and open community sessions) and the call waits for each
// result, so community members can resolve the new avatar/name from the
// community relays too.
//
// Unknown kind-0 keys already published (banner, website, lud16, ...) are
// preserved by merging over the newest stored event: a client that only models
// the common fields must not silently drop the rest. The merge is best-effort
// and bounded by profileMergeTimeout.
//
// at is the millisecond edit time; the event's created_at is its whole seconds.
// A zero at uses the engine clock.
func (c *Client) PublishProfile(ctx context.Context, account nostr.PubKey, draft ProfileDraft, at wire.Millis) (Profile, error) {
	if c.cfg.Pool == nil {
		return Profile{}, ErrNoPool
	}
	signer, ok := c.accountSigner(account)
	if !ok {
		return Profile{}, ErrNoAccount
	}
	if at == 0 {
		at = c.Now()
	}

	relays := c.accountRelays(ctx, account)
	if len(relays) == 0 {
		return Profile{}, errors.New("client: no relays to publish the profile to")
	}

	content, previous := c.profileEditContent(ctx, relays, account, draft)
	createdAt := nostr.Timestamp(int64(at) / 1000)
	// kind-0 is a replaceable event, so a relay keeps the newest created_at and
	// breaks a tie by event id. Bump past the current event so a second edit
	// within the same second always replaces the first instead of racing it.
	if previous >= createdAt {
		createdAt = previous + 1
	}

	ev := nostr.Event{
		Kind:      nostr.KindProfileMetadata,
		PubKey:    account,
		CreatedAt: createdAt,
		Content:   content,
	}
	if err := signer.SignEvent(ctx, &ev); err != nil {
		return Profile{}, err
	}
	if err := c.publishEventToAll(ctx, relays, ev); err != nil {
		return Profile{}, err
	}

	profile := Profile{
		PubKey:      account,
		Name:        strings.TrimSpace(draft.Name),
		DisplayName: strings.TrimSpace(draft.DisplayName),
		About:       strings.TrimSpace(draft.About),
		Picture:     strings.TrimSpace(draft.Picture),
		NIP05:       strings.TrimSpace(draft.NIP05),
		Bot:         draft.Bot,
		UpdatedAt:   createdAt,
		raw:         content,
	}
	now := c.cfg.Now()
	c.profileMu.Lock()
	c.storeProfileLocked(account, profile, now)
	c.evictProfilesLocked()
	c.profileMu.Unlock()
	c.persistProfileEntries(map[nostr.PubKey]profileCacheEntry{
		account: {profile: profile, at: now},
	})
	c.bus.Publish(ProfilesEvent{PubKeys: []nostr.PubKey{account}})
	return profile, nil
}

// profileEditContent builds the kind-0 JSON body for draft and reports the
// created_at of the newest event it merged over (zero when none was known). The
// merge preserves keys this engine does not model so a UI that only edits the
// common fields cannot silently drop them.
//
// The live newest event is preferred. When it cannot be read — a missing profile
// and a slow relay are indistinguishable — the last content this client
// resolved is used instead, so an offline or degraded start still cannot erase
// a banner, lightning address, or website. Only a profile this client has never
// seen is published as the draft alone.
func (c *Client) profileEditContent(ctx context.Context, relays []string, account nostr.PubKey, draft ProfileDraft) (string, nostr.Timestamp) {
	fields := map[string]any{}
	var previous nostr.Timestamp

	mergeCtx, cancel := context.WithTimeout(ctx, profileMergeTimeout)
	defer cancel()
	filter := nostr.Filter{
		Kinds:   []nostr.Kind{nostr.KindProfileMetadata},
		Authors: []nostr.PubKey{account},
	}
	opts := nostr.SubscriptionOptions{MaxWaitForEOSE: profileMergeTimeout}
	// A relay can ignore the filter, so only a genuinely authored event is
	// merged: forged fields must never enter the account's own profile.
	find := func(via []string) (nostr.Event, bool) {
		ev, err := c.fetchNewest(mergeCtx, via, filter, opts)
		return ev, err == nil && ev.PubKey == account
	}
	ev, found := find(relays)
	if !found && len(c.cfg.DiscoveryRelays) > 0 {
		// The profile may live on a bootstrap/index relay the account set does
		// not cover; a second hop is bounded by the same merge deadline.
		ev, found = find(mergeRelays(relays, c.cfg.DiscoveryRelays))
	}
	switch {
	case found:
		previous = ev.CreatedAt
		fields = decodeProfileFields(ev.Content)
	default:
		if raw, at, ok := c.cachedProfileRaw(ctx, account); ok {
			previous = at
			fields = decodeProfileFields(raw)
		}
	}

	set := func(key, value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			delete(fields, key)
			return
		}
		fields[key] = value
	}
	set("name", draft.Name)
	set("display_name", draft.DisplayName)
	set("about", draft.About)
	set("picture", draft.Picture)
	set("nip05", draft.NIP05)
	if draft.Bot {
		fields["bot"] = true
	} else {
		delete(fields, "bot")
	}

	raw, err := json.Marshal(fields)
	if err != nil {
		// A map of JSON values cannot fail to marshal; keep the edit usable if it
		// somehow does by publishing only the fields this call owns.
		raw, _ = json.Marshal(profileContent{
			Name:        draft.Name,
			DisplayName: draft.DisplayName,
			About:       draft.About,
			Picture:     draft.Picture,
			NIP05:       draft.NIP05,
			Bot:         draft.Bot,
		})
	}
	return string(raw), previous
}

// decodeProfileFields parses kind-0 content into a mutable field map. Malformed
// content yields an empty map, so the draft still publishes a valid event.
func decodeProfileFields(content string) map[string]any {
	fields := map[string]any{}
	if json.Unmarshal([]byte(content), &fields) != nil || fields == nil {
		return map[string]any{}
	}
	return fields
}

// cachedProfileRaw returns the kind-0 content this client last resolved for
// account, from the in-memory cache or its persisted snapshot, together with the
// event's created_at. It reports false when nothing was ever resolved, which is
// the only case where an edit has no known fields to preserve.
func (c *Client) cachedProfileRaw(ctx context.Context, account nostr.PubKey) (string, nostr.Timestamp, bool) {
	c.profileMu.Lock()
	entry, ok := c.profileCache[account]
	c.profileMu.Unlock()
	if !ok {
		persisted := c.loadPersistedProfiles(ctx, []nostr.PubKey{account})
		entry, ok = persisted[account]
	}
	if !ok || entry.profile.raw == "" {
		return "", 0, false
	}
	return entry.profile.raw, entry.profile.UpdatedAt, true
}
