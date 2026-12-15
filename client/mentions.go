package client

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip19"
)

const (
	// DefaultMentionScan is how many newest stored messages per channel
	// Mentions scans. A mention older than this is not found.
	DefaultMentionScan = 300
	// DefaultMentionLimit caps how many mentions Mentions returns.
	DefaultMentionLimit = 100
)

// Mention is one chat message that mentions the account, across communities.
type Mention struct {
	Community [32]byte
	Channel   [32]byte
	Author    nostr.PubKey
	Content   string
	At        wire.Millis
	ID        nostr.ID
}

// Mentions returns the account's most recent mentions across every open
// session's channels, newest first. It follows NIP-27: a mention is a NIP-21
// code in the message body (optionally "nostr:"-prefixed) that decodes to the
// account, such as npub1... or nprofile1...; a bare npub anywhere also counts,
// and a p tag for the account counts as the mention-notification convention.
// An "@name" spelling is client-specific and never authoritative, so it is
// deliberately not matched, except @everyone from an author holding
// MENTION_EVERYONE server-wide (the owner always does) — CORD-04 §3 — which
// notifies every member. It scans up to DefaultMentionScan newest stored
// messages per channel, so it is a recent-activity view, not a full archive
// search.
func (c *Client) Mentions(ctx context.Context, account nostr.PubKey, limit int) ([]Mention, error) {
	if limit <= 0 {
		limit = DefaultMentionLimit
	}
	var out []Mention
	for _, s := range c.Sessions() {
		if s.Account() != account {
			continue
		}
		for _, ch := range s.Channels() {
			msgs, err := s.History(ctx, ch.ID, DefaultMentionScan)
			if err != nil {
				continue
			}
			for _, m := range msgs {
				if m.Author == account {
					continue
				}
				if !mentionsAccount(m.Content, account) && !taggedMention(m.Tags, account) && !m.MentionsEveryone {
					continue
				}
				out = append(out, Mention{
					Community: s.CommunityID(),
					Channel:   ch.ID,
					Author:    m.Author,
					Content:   m.Content,
					At:        m.At,
					ID:        m.ID,
				})
			}
			// Threaded replies are Chat Plane activity too, so a mention in one
			// must reach the Inbox like a top-level message (THREADS_TODO §3.5).
			replies, err := s.scanThreadReplies(ctx, ch.ID, nostr.ID{}, false, HistoryCursor{}, DefaultMentionScan)
			if err != nil {
				continue
			}
			for _, r := range replies {
				if r.Author == account {
					continue
				}
				if !mentionsAccount(r.Content, account) && !taggedMention(r.Tags, account) && !r.MentionsEveryone {
					continue
				}
				out = append(out, Mention{
					Community: s.CommunityID(),
					Channel:   ch.ID,
					Author:    r.Author,
					Content:   r.Content,
					At:        r.At,
					ID:        r.ID,
				})
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].At != out[j].At {
			return out[i].At > out[j].At
		}
		return out[i].ID.Hex() > out[j].ID.Hex()
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// MentionsReadAt returns the account's mentions read marker in unix
// milliseconds (0 when unset).
func (c *Client) MentionsReadAt(ctx context.Context, account nostr.PubKey) (wire.Millis, error) {
	if c.cfg.Store == nil {
		return 0, ErrNoStore
	}
	raw, ok, err := c.cfg.Store.Blob(ctx, mentionsReadKey(account))
	if err != nil || !ok {
		return 0, err
	}
	var at int64
	if err := json.Unmarshal(raw, &at); err != nil {
		return 0, nil
	}
	return wire.Millis(at), nil
}

// MarkMentionsRead advances the account's mentions read marker. It only moves
// forward.
func (c *Client) MarkMentionsRead(ctx context.Context, account nostr.PubKey, at wire.Millis) error {
	if c.cfg.Store == nil {
		return ErrNoStore
	}
	current, err := c.MentionsReadAt(ctx, account)
	if err != nil {
		return err
	}
	if at <= current {
		return nil
	}
	encoded, err := json.Marshal(int64(at))
	if err != nil {
		return err
	}
	return c.cfg.Store.PutBlob(ctx, mentionsReadKey(account), encoded)
}

// mentionsAccount reports whether content references account, following
// NIP-27: a mention is a NIP-21 code (optionally "nostr:"-prefixed) that
// decodes to the account, such as npub1... or nprofile1.... A bare npub
// anywhere in the body also counts, since some clients paste the raw code.
// An "@name" spelling is client-specific and never matched.
func mentionsAccount(content string, account nostr.PubKey) bool {
	if npub := nip19.EncodeNpub(account); npub != "" && strings.Contains(content, npub) {
		return true
	}
	for _, raw := range strings.Fields(content) {
		token := strings.TrimRight(raw, ".,;:!?)\"]}'")
		token = strings.TrimLeft(token, "([{\"'")
		token = strings.TrimPrefix(token, "nostr:")
		if token == "" {
			continue
		}
		prefix, data, err := nip19.Decode(token)
		if err != nil {
			continue
		}
		switch prefix {
		case "npub":
			if pk, ok := data.(nostr.PubKey); ok && pk == account {
				return true
			}
		case "nprofile":
			if pointer, ok := data.(nostr.ProfilePointer); ok && pointer.PublicKey == account {
				return true
			}
		}
	}
	return false
}

// taggedMention reports whether the rumor's tags carry a NIP-27 p tag for
// account (the mention-notification convention).
func taggedMention(tags nostr.Tags, account nostr.PubKey) bool {
	hex := account.Hex()
	for _, tag := range tags {
		if len(tag) >= 2 && tag[0] == "p" && tag[1] == hex {
			return true
		}
	}
	return false
}

func mentionsReadKey(account nostr.PubKey) string {
	return "concord/mentions-read/" + account.Hex()
}
