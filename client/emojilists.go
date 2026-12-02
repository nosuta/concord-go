package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip19"
)

const (
	// KindEmojiList is NIP-51's replaceable kind-10030 "user preferred emojis
	// and pointers to emoji sets" list.
	KindEmojiList nostr.Kind = 10030
	// KindEmojiSet is NIP-51's addressable kind-30030 emoji set.
	KindEmojiSet nostr.Kind = 30030
)

// maxEmojiSets caps how many kind-30030 sets one emoji-list resolution follows,
// so a hostile list cannot fan a lookup out across an unbounded set of
// coordinates.
const maxEmojiSets = 50

// EmojiSet is one NIP-51 kind-30030 emoji set referenced by the account's emoji
// list: the coordinate that identifies it, its display title (optional), and
// the custom emojis it defines.
type EmojiSet struct {
	Author     nostr.PubKey
	Identifier string
	// Address is the canonical `30030:<pubkey>:<d>` coordinate.
	Address string
	Title   string
	Emojis  []CustomEmoji
}

// EmojiFavorites is the account's NIP-51 emoji list resolved into its emoji
// sets plus the list-level definitions, with the flattened set in list order.
type EmojiFavorites struct {
	// Sets are the resolved kind-30030 sets, in the order the list references
	// them. A set that could not be fetched, or defines no valid emoji, is
	// omitted.
	Sets []EmojiSet
	// Addresses are every kind-30030 coordinate the list references, including
	// sets that could not be fetched. They are the favorite state a set preview
	// checks; the order follows the list.
	Addresses []string
	// Emojis is every list-level and set-level definition, deduplicated by
	// shortcode (first definition wins), ready for a composer suggestion list.
	Emojis []CustomEmoji
}

// emojiSetRef is one address pointer parsed from an emoji list's `a` tag.
type emojiSetRef struct {
	author     nostr.PubKey
	identifier string
	hints      []string
}

// EmojiFavorites resolves the account's NIP-51 emoji list (kind 10030) and the
// kind-30030 emoji sets it points at. Public list items are read from the event
// tags; private items are read from the NIP-44-encrypted `content` when the
// account can decrypt it (NIP-51). Emoji set pointers are fetched from the
// account's effective relays plus any relay hints the pointer carries.
//
// A missing list yields an empty result and a nil error: having no favorites is
// not a failure. The newest valid list and set wins, and every returned
// definition has an http(s) URL.
func (c *Client) EmojiFavorites(ctx context.Context, account nostr.PubKey) (EmojiFavorites, error) {
	if c.cfg.Pool == nil {
		return EmojiFavorites{}, ErrNoPool
	}
	relays := c.accountRelays(ctx, account)
	if len(relays) == 0 {
		return EmojiFavorites{}, nil
	}
	list, err := c.fetchNewest(ctx, relays, nostr.Filter{
		Kinds:   []nostr.Kind{KindEmojiList},
		Authors: []nostr.PubKey{account},
	}, nostr.SubscriptionOptions{})
	usedDiscovery := false
	if errors.Is(err, ErrReferenceNotFound) && len(c.cfg.DiscoveryRelays) > 0 {
		// The emoji list usually lives on the account's own (outbox) relays,
		// but a fresh install may only know the configured set. Fall back to
		// the discovery relays before reporting no favorites.
		usedDiscovery = true
		list, err = c.fetchNewest(ctx, mergeRelays(relays, c.cfg.DiscoveryRelays), nostr.Filter{
			Kinds:   []nostr.Kind{KindEmojiList},
			Authors: []nostr.PubKey{account},
		}, nostr.SubscriptionOptions{})
	}
	if errors.Is(err, ErrReferenceNotFound) {
		return EmojiFavorites{}, nil
	}
	if err != nil {
		return EmojiFavorites{}, err
	}

	listTags := c.emojiListTags(ctx, list, account)
	listEmojis := emojiTagsOf(listTags)
	setRelays := relays
	if usedDiscovery {
		// The list was only reachable through the bootstrap set, so its sets
		// may live there too.
		setRelays = mergeRelays(setRelays, c.cfg.DiscoveryRelays)
	}
	refs := emojiSetRefsOf(listTags)
	sets := c.fetchEmojiSets(ctx, setRelays, account, refs)
	if err := ctx.Err(); err != nil {
		return EmojiFavorites{}, err
	}
	lists := make([][]CustomEmoji, 0, len(sets)+1)
	lists = append(lists, listEmojis)
	for _, set := range sets {
		lists = append(lists, set.Emojis)
	}
	addresses := make([]string, 0, len(refs))
	for _, ref := range refs {
		addresses = append(addresses, emojiSetAddress(ref.author, ref.identifier))
	}
	return EmojiFavorites{
		Sets:      sets,
		Addresses: addresses,
		Emojis:    dedupeEmojis(lists...),
	}, nil
}

// emojiListTags returns an emoji list event's public tags plus, when the event
// is the account's own and its content decrypts, its NIP-51 private tag array.
func (c *Client) emojiListTags(ctx context.Context, ev nostr.Event, account nostr.PubKey) nostr.Tags {
	tags := append(nostr.Tags(nil), ev.Tags...)
	content := strings.TrimSpace(ev.Content)
	if content == "" || ev.PubKey != account {
		return tags
	}
	keyer, ok := c.accountSigner(account)
	if !ok {
		return tags
	}
	plain, err := keyer.Decrypt(ctx, content, account)
	if err != nil {
		return tags
	}
	var private nostr.Tags
	if err := json.Unmarshal([]byte(plain), &private); err != nil {
		return tags
	}
	return append(tags, private...)
}

// emojiDefinitions returns the NIP-30 definitions an event carries: its public
// `emoji` tags plus, when the event is the account's own and its content
// decrypts, the NIP-51 private tag array.
func (c *Client) emojiDefinitions(ctx context.Context, ev nostr.Event, account nostr.PubKey) []CustomEmoji {
	return emojiTagsOf(c.emojiListTags(ctx, ev, account))
}

// emojiSetRefsOf extracts the kind-30030 address pointers from an emoji list's
// `a` tags. A malformed pointer is skipped; relay hints (any further tag
// elements) must be valid relay URLs.
func emojiSetRefsOf(tags nostr.Tags) []emojiSetRef {
	var out []emojiSetRef
	seen := make(map[string]struct{})
	for _, tag := range tags {
		if len(tag) < 2 || tag[0] != "a" {
			continue
		}
		kind, pk, identifier, ok := parseEventAddress(tag[1])
		if !ok || kind != KindEmojiSet {
			continue
		}
		key := emojiSetAddress(pk, identifier)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		ref := emojiSetRef{author: pk, identifier: identifier}
		for _, hint := range tag[2:] {
			hint = strings.TrimSpace(hint)
			if hint == "" || !nostr.IsValidRelayURL(hint) {
				continue
			}
			ref.hints = append(ref.hints, nostr.NormalizeURL(hint))
		}
		out = append(out, ref)
	}
	return out
}

// parseEventAddress splits a NIP-01 `kind:pubkey:d` address pointer. The
// identifier may itself contain colons, so only the first two are separators.
func parseEventAddress(value string) (kind nostr.Kind, pk nostr.PubKey, identifier string, ok bool) {
	parts := strings.SplitN(value, ":", 3)
	if len(parts) != 3 {
		return 0, nostr.PubKey{}, "", false
	}
	parsed, err := strconv.ParseUint(parts[0], 10, 32)
	if err != nil {
		return 0, nostr.PubKey{}, "", false
	}
	pk, err = nostr.PubKeyFromHex(strings.ToLower(parts[1]))
	if err != nil {
		return 0, nostr.PubKey{}, "", false
	}
	return nostr.Kind(parsed), pk, parts[2], true
}

// emojiSetAddress is the identity of one emoji set coordinate.
func emojiSetAddress(pk nostr.PubKey, identifier string) string {
	return strconv.FormatUint(uint64(KindEmojiSet), 10) + ":" + pk.Hex() + ":" + identifier
}

// fetchEmojiSets resolves the referenced kind-30030 sets in one relay query: a
// filter matches the cross product of the referenced authors and `d` tags, and
// the result is narrowed back to the exact coordinates. The newest valid event
// per coordinate wins; the returned order follows refs.
func (c *Client) fetchEmojiSets(ctx context.Context, relays []string, account nostr.PubKey, refs []emojiSetRef) []EmojiSet {
	if len(refs) == 0 {
		return nil
	}
	if len(refs) > maxEmojiSets {
		refs = refs[:maxEmojiSets]
	}
	wanted := make(map[string]emojiSetRef, len(refs))
	authors := make([]nostr.PubKey, 0, len(refs))
	identifiers := make([]string, 0, len(refs))
	seenAuthors := make(map[nostr.PubKey]struct{}, len(refs))
	seenIdentifiers := make(map[string]struct{}, len(refs))
	var hints []string
	for _, ref := range refs {
		key := emojiSetAddress(ref.author, ref.identifier)
		if _, dup := wanted[key]; dup {
			continue
		}
		wanted[key] = ref
		if _, ok := seenAuthors[ref.author]; !ok {
			seenAuthors[ref.author] = struct{}{}
			authors = append(authors, ref.author)
		}
		if _, ok := seenIdentifiers[ref.identifier]; !ok {
			seenIdentifiers[ref.identifier] = struct{}{}
			identifiers = append(identifiers, ref.identifier)
		}
		hints = append(hints, ref.hints...)
	}
	if len(authors) == 0 || len(identifiers) == 0 {
		return nil
	}

	filter := nostr.Filter{
		Kinds:   []nostr.Kind{KindEmojiSet},
		Authors: authors,
		Tags:    nostr.TagMap{"d": identifiers},
	}
	newest := make(map[string]nostr.Event, len(wanted))
	for result := range c.cfg.Pool.FetchMany(ctx, mergeRelays(relays, hints), filter, nostr.SubscriptionOptions{MaxWaitForEOSE: profileEOSEWait}) {
		evt := result.Event
		if evt.Kind != KindEmojiSet || !evt.CheckID() || !evt.VerifySignature() {
			continue
		}
		d := evt.Tags.GetD()
		key := emojiSetAddress(evt.PubKey, d)
		if _, ok := wanted[key]; !ok {
			continue
		}
		if prior, ok := newest[key]; ok && prior.CreatedAt >= evt.CreatedAt {
			continue
		}
		newest[key] = evt
	}

	out := make([]EmojiSet, 0, len(newest))
	for _, ref := range refs {
		key := emojiSetAddress(ref.author, ref.identifier)
		evt, ok := newest[key]
		if !ok {
			continue
		}
		emojis := c.emojiDefinitions(ctx, evt, account)
		if len(emojis) == 0 {
			continue
		}
		title := ""
		if tag := evt.Tags.Find("title"); tag != nil && len(tag) > 1 {
			title = strings.TrimSpace(tag[1])
		}
		out = append(out, EmojiSet{
			Author:     ref.author,
			Identifier: ref.identifier,
			Address:    key,
			Title:      title,
			Emojis:     emojis,
		})
	}
	return out
}

// EmojiSetFromEvent parses a kind-30030 event into its NIP-30 view. It reports
// false for another kind, a missing `d` identifier, or no valid emoji, so a
// reference preview never renders an empty pack.
func EmojiSetFromEvent(ev nostr.Event) (EmojiSet, bool) {
	if ev.Kind != KindEmojiSet {
		return EmojiSet{}, false
	}
	identifier := ev.Tags.GetD()
	if identifier == "" {
		return EmojiSet{}, false
	}
	emojis := emojiTagsOf(ev.Tags)
	if len(emojis) == 0 {
		return EmojiSet{}, false
	}
	title := ""
	if tag := ev.Tags.Find("title"); tag != nil && len(tag) > 1 {
		title = strings.TrimSpace(tag[1])
	}
	return EmojiSet{
		Author:     ev.PubKey,
		Identifier: identifier,
		Address:    emojiSetAddress(ev.PubKey, identifier),
		Title:      title,
		Emojis:     emojis,
	}, true
}

// SetEmojiPackFavorite adds or removes a kind-30030 set coordinate from the
// account's NIP-51 emoji list (kind 10030) and republishes it. naddr is the
// pack's NIP-19 coordinate; its relay hints are kept on the `a` tag so the pack
// remains resolvable.
//
// The newest list is edited in place: public `a`/`emoji` tags and unknown tags
// are preserved, and private items are decrypted, edited, and re-encrypted
// (NIP-44). A list whose private content cannot be decrypted is left untouched
// and the call fails, because publishing a replacement would otherwise silently
// drop the user's private favorites.
func (c *Client) SetEmojiPackFavorite(ctx context.Context, account nostr.PubKey, naddr string, favorite bool, at wire.Millis) error {
	if c.cfg.Pool == nil {
		return ErrNoPool
	}
	keyer, ok := c.accountSigner(account)
	if !ok {
		return ErrNoAccount
	}

	pointer, err := parseEmojiPackNaddr(naddr)
	if err != nil {
		return err
	}
	address := emojiSetAddress(pointer.PublicKey, pointer.Identifier)

	relays := c.accountRelays(ctx, account)
	if len(relays) == 0 {
		return errors.New("client: no relays to publish the emoji list to")
	}
	list, err := c.fetchNewest(ctx, relays, nostr.Filter{
		Kinds:   []nostr.Kind{KindEmojiList},
		Authors: []nostr.PubKey{account},
	}, nostr.SubscriptionOptions{})
	if errors.Is(err, ErrReferenceNotFound) {
		if !favorite {
			return nil
		}
		list = nostr.Event{}
	} else if err != nil {
		return err
	}

	publicTags := append(nostr.Tags(nil), list.Tags...)
	var privateTags nostr.Tags
	content := strings.TrimSpace(list.Content)
	if content != "" {
		plain, derr := keyer.Decrypt(ctx, content, account)
		if derr != nil {
			return fmt.Errorf("client: cannot decrypt emoji list private items: %w", derr)
		}
		if uerr := json.Unmarshal([]byte(plain), &privateTags); uerr != nil {
			return fmt.Errorf("client: invalid emoji list private items: %w", uerr)
		}
	}

	publicHas := containsEmojiSetAddress(publicTags, address)
	privateHas := containsEmojiSetAddress(privateTags, address)
	if favorite {
		if publicHas || privateHas {
			return nil
		}
		tag := nostr.Tag{"a", address}
		for _, relay := range pointer.Relays {
			relay = strings.TrimSpace(relay)
			if relay == "" || !nostr.IsValidRelayURL(relay) {
				continue
			}
			tag = append(tag, nostr.NormalizeURL(relay))
		}
		publicTags = append(publicTags, tag)
	} else {
		if !publicHas && !privateHas {
			return nil
		}
		publicTags, _ = removeEmojiSetAddress(publicTags, address)
		if privateHas {
			privateTags, _ = removeEmojiSetAddress(privateTags, address)
			if len(privateTags) == 0 {
				content = ""
			} else {
				raw, merr := json.Marshal(privateTags)
				if merr != nil {
					return fmt.Errorf("client: encode emoji list private items: %w", merr)
				}
				if content, err = keyer.Encrypt(ctx, string(raw), account); err != nil {
					return fmt.Errorf("client: encrypt emoji list private items: %w", err)
				}
			}
		}
	}

	if at == 0 {
		at = c.Now()
	}
	createdAt := nostr.Timestamp(int64(at) / 1000)
	if list.CreatedAt >= createdAt {
		// A replaceable event with the same created_at could be ignored by a
		// relay (or lose a tie), so a rapid second toggle must move forward.
		createdAt = list.CreatedAt + 1
	}
	ev := nostr.Event{
		Kind:      KindEmojiList,
		PubKey:    account,
		CreatedAt: createdAt,
		Tags:      publicTags,
		Content:   content,
	}
	if err := keyer.SignEvent(ctx, &ev); err != nil {
		return err
	}
	return c.publishEventBestEffort(ctx, relays, ev)
}

// containsEmojiSetAddress reports whether tags already carry an `a` pointer to
// the canonical kind-30030 coordinate.
func containsEmojiSetAddress(tags nostr.Tags, address string) bool {
	for _, tag := range tags {
		if len(tag) < 2 || tag[0] != "a" {
			continue
		}
		kind, pk, identifier, ok := parseEventAddress(tag[1])
		if ok && kind == KindEmojiSet && emojiSetAddress(pk, identifier) == address {
			return true
		}
	}
	return false
}

// removeEmojiSetAddress returns tags without any `a` pointer to the canonical
// kind-30030 coordinate, plus whether at least one was removed.
func removeEmojiSetAddress(tags nostr.Tags, address string) (nostr.Tags, bool) {
	out := make(nostr.Tags, 0, len(tags))
	removed := false
	for _, tag := range tags {
		if len(tag) >= 2 && tag[0] == "a" {
			kind, pk, identifier, ok := parseEventAddress(tag[1])
			if ok && kind == KindEmojiSet && emojiSetAddress(pk, identifier) == address {
				removed = true
				continue
			}
		}
		out = append(out, tag)
	}
	return out, removed
}

// EmojiSetAddressFromNaddr parses a kind-30030 NIP-19 naddr and returns its
// canonical `30030:<pubkey>:<d>` coordinate, the key the favorite state uses.
func EmojiSetAddressFromNaddr(naddr string) (string, error) {
	pointer, err := parseEmojiPackNaddr(naddr)
	if err != nil {
		return "", err
	}
	return emojiSetAddress(pointer.PublicKey, pointer.Identifier), nil
}

// parseEmojiPackNaddr decodes a NIP-19 naddr and checks that it names a kind
// 30030 emoji set.
func parseEmojiPackNaddr(naddr string) (nostr.EntityPointer, error) {
	prefix, value, err := nip19.Decode(strings.TrimSpace(naddr))
	if err != nil {
		return nostr.EntityPointer{}, fmt.Errorf("client: invalid emoji pack naddr: %w", err)
	}
	if prefix != "naddr" {
		return nostr.EntityPointer{}, errors.New("client: emoji pack reference is not an naddr")
	}
	pointer, ok := value.(nostr.EntityPointer)
	if !ok || pointer.Kind != KindEmojiSet {
		return nostr.EntityPointer{}, errors.New("client: emoji pack reference is not a kind-30030 coordinate")
	}
	return pointer, nil
}
