package client

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// Received invite kinds.
const (
	// InviteKindLink is a shareable invite link found in a message.
	InviteKindLink = "link"
	// InviteKindDirect is a CORD-05 §6 Direct Invite: the bundle delivered
	// person-to-person in a standard NIP-59 gift wrap.
	InviteKindDirect = "direct"
)

// ReceivedInvite is one invite the account received: a shareable link found in
// a message, or a CORD-05 §6 Direct Invite giftwrapped straight to the account.
type ReceivedInvite struct {
	// ID is a stable identifier: the link for a link invite, or the community
	// id (hex) for a direct invite.
	ID string
	// Kind is InviteKindLink or InviteKindDirect.
	Kind string
	// Link/Locator/Fragment/Signer/Relays describe a link invite.
	Link     string
	Locator  string
	Fragment string
	Signer   nostr.PubKey
	Relays   []string
	// From is the sender (may be zero).
	From nostr.PubKey
	// At is when the invite was sent, in unix milliseconds.
	At wire.Millis
	// Handled is true once the user opened or joined the invite.
	Handled bool
	// Name/Label/Description/Icon/Banner/ExpiresAt are the community preview
	// captured from a Direct Invite's bundled metadata. They stay empty for a
	// link invite, whose bundle is encrypted behind the link token and only
	// reachable over the network.
	Name        string
	Label       string
	Description string
	Icon        *community.MediaPointer
	Banner      *community.MediaPointer
	ExpiresAt   int64
	// Direct carries the bundle of a direct invite (nil for a link invite). It
	// is never sent to a frontend: JoinReceivedInvite uses it in-process.
	Direct *invite.Bundle
}

// receivedInviteRecord is the persisted form of one received invite.
type receivedInviteRecord struct {
	ID       string   `json:"id,omitempty"`
	Kind     string   `json:"kind,omitempty"`
	Link     string   `json:"link,omitempty"`
	Locator  string   `json:"locator,omitempty"`
	Fragment string   `json:"fragment,omitempty"`
	Signer   string   `json:"signer,omitempty"`
	Relays   []string `json:"relays,omitempty"`
	From     string   `json:"from,omitempty"`
	At       int64    `json:"at"`
	Handled  bool     `json:"handled,omitempty"`
	// Preview fields mirror a Direct Invite's bundled metadata so ListInvites
	// can show the community name and icon without touching the network.
	Name        string                  `json:"name,omitempty"`
	Label       string                  `json:"label,omitempty"`
	Description string                  `json:"description,omitempty"`
	Icon        *community.MediaPointer `json:"icon,omitempty"`
	Banner      *community.MediaPointer `json:"banner,omitempty"`
	ExpiresAt   int64                   `json:"expires_at,omitempty"`
	Bundle      json.RawMessage         `json:"bundle,omitempty"`
}

// InviteLinks extracts the invite links embedded in arbitrary message text. It
// splits on whitespace, trims common trailing punctuation, and accepts a token
// only when both its locator and fragment parse, so a plain URL or an npub is
// not mistaken for an invite.
func InviteLinks(text string) []string {
	var out []string
	seen := map[string]bool{}
	for _, raw := range strings.Fields(text) {
		token := normalizeInviteToken(raw)
		if token == "" || seen[token] || !strings.Contains(token, "#") {
			continue
		}
		locator, fragment, err := invite.ParseLink(token)
		if err != nil {
			continue
		}
		if _, _, err := invite.ParseLocator(locator); err != nil {
			continue
		}
		if fragment == "" {
			continue
		}
		seen[token] = true
		out = append(out, token)
	}
	return out
}

// normalizeInviteToken isolates one invite token from a whitespace-delimited
// field. Prose can sit directly against a link without a space (especially in
// Japanese: `こちら…/invite/naddr#tokenです`), so a leading sentence prefix and a
// trailing non-fragment run are cut away. The CORD-05 §3 fragment alphabet is
// base64url, which gives an unambiguous end; the naddr is bech32.
func normalizeInviteToken(raw string) string {
	token := strings.TrimSpace(raw)
	token = strings.TrimLeft(token, "([{\"'「『【〔〈《")
	token = strings.TrimRight(token, ".,;:!?)]}\"'、。，．；：！？」』】〕〉》）］｝")
	// Keep a full URL from its scheme; a bare locator from its naddr.
	if i := strings.Index(token, "https://"); i >= 0 {
		token = token[i:]
	} else if i := strings.Index(token, "http://"); i >= 0 {
		token = token[i:]
	} else if i := strings.Index(token, "naddr1"); i > 0 {
		token = token[i:]
	}
	hash := strings.LastIndexByte(token, '#')
	if hash < 0 {
		return token
	}
	end := hash + 1
	for end < len(token) && isFragmentByte(token[end]) {
		end++
	}
	return token[:end]
}

// isFragmentByte reports whether c belongs to the CORD-05 §3 base64url
// fragment alphabet (no padding).
func isFragmentByte(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') ||
		(c >= '0' && c <= '9') || c == '-' || c == '_'
}

// recordReceivedInvite scans content for invite links and records any new ones.
// It is a no-op when the text carries none. The write is idempotent by link.
func (c *Client) recordReceivedInvite(ctx context.Context, account, from nostr.PubKey, at wire.Millis, content string) error {
	if c.cfg.Store == nil {
		return nil
	}
	links := InviteLinks(content)
	if len(links) == 0 {
		return nil
	}
	records, err := c.loadReceivedInvites(ctx, account)
	if err != nil {
		return err
	}
	changed := false
	for _, link := range links {
		locator, fragment, err := invite.ParseLink(link)
		if err != nil {
			continue
		}
		signer, relays, err := invite.ParseLocator(locator)
		if err != nil {
			continue
		}
		existing := -1
		for i := range records {
			if records[i].Link == link {
				existing = i
				break
			}
		}
		if existing >= 0 {
			// Keep the newest sighting (and sender) for an already-known link;
			// never clear the handled flag.
			if int64(at) > records[existing].At {
				records[existing].At = int64(at)
				records[existing].From = from.Hex()
				changed = true
			}
			continue
		}
		records = append(records, receivedInviteRecord{
			ID:       link,
			Kind:     InviteKindLink,
			Link:     link,
			Locator:  locator,
			Fragment: fragment,
			Signer:   signer.Hex(),
			Relays:   append([]string(nil), relays...),
			From:     from.Hex(),
			At:       int64(at),
		})
		changed = true
	}
	if !changed {
		return nil
	}
	return c.saveReceivedInvites(ctx, account, records)
}

// recordReceivedDirectInvite records a CORD-05 §6 Direct Invite opened from a
// giftwrap. It is idempotent by community id: a re-received invite updates the
// time and sender but never clears the handled flag.
func (c *Client) recordReceivedDirectInvite(ctx context.Context, account, inviter nostr.PubKey, at wire.Millis, bundle invite.Bundle) error {
	if c.cfg.Store == nil {
		return nil
	}
	id := hex.EncodeToString(bundle.CommunityID[:])
	encoded, err := json.Marshal(bundle)
	if err != nil {
		return err
	}
	records, err := c.loadReceivedInvites(ctx, account)
	if err != nil {
		return err
	}
	for i := range records {
		if records[i].ID == id || (records[i].ID == "" && records[i].Link == id) {
			if int64(at) > records[i].At {
				records[i].At = int64(at)
				records[i].From = inviter.Hex()
				records[i].Bundle = encoded
				setDirectInvitePreview(&records[i], bundle)
				return c.saveReceivedInvites(ctx, account, records)
			}
			return nil
		}
	}
	record := receivedInviteRecord{
		ID:     id,
		Kind:   InviteKindDirect,
		From:   inviter.Hex(),
		At:     int64(at),
		Bundle: encoded,
	}
	setDirectInvitePreview(&record, bundle)
	records = append(records, record)
	return c.saveReceivedInvites(ctx, account, records)
}

// setDirectInvitePreview copies a Direct Invite bundle's metadata into the
// record so the Inbox can render the community name and icon without resolving
// anything. The pointers are cloned: the record outlives the decoded bundle.
func setDirectInvitePreview(rec *receivedInviteRecord, bundle invite.Bundle) {
	rec.Name = bundle.Name
	rec.Label = bundle.Label
	rec.Description = bundle.Description
	rec.Icon = cloneMediaPointer(bundle.Icon)
	rec.Banner = cloneMediaPointer(bundle.Banner)
	rec.ExpiresAt = bundle.ExpiresAt
}

func cloneMediaPointer(p *community.MediaPointer) *community.MediaPointer {
	if p == nil {
		return nil
	}
	copied := *p
	return &copied
}

// ReceivedInvites returns the account's received invites, newest first.
func (c *Client) ReceivedInvites(ctx context.Context, account nostr.PubKey) ([]ReceivedInvite, error) {
	records, err := c.loadReceivedInvites(ctx, account)
	if err != nil {
		return nil, err
	}
	out := make([]ReceivedInvite, 0, len(records))
	for _, rec := range records {
		id := rec.ID
		if id == "" {
			id = rec.Link
		}
		kind := rec.Kind
		if kind == "" {
			kind = InviteKindLink
		}
		var signer nostr.PubKey
		if rec.Signer != "" {
			parsed, err := nostr.PubKeyFromHex(rec.Signer)
			if err != nil {
				continue
			}
			signer = parsed
		}
		var from nostr.PubKey
		if rec.From != "" {
			if parsed, err := nostr.PubKeyFromHex(rec.From); err == nil {
				from = parsed
			}
		}
		inv := ReceivedInvite{
			ID:          id,
			Kind:        kind,
			Link:        rec.Link,
			Locator:     rec.Locator,
			Fragment:    rec.Fragment,
			Signer:      signer,
			Relays:      rec.Relays,
			From:        from,
			At:          wire.Millis(rec.At),
			Handled:     rec.Handled,
			Name:        rec.Name,
			Label:       rec.Label,
			Description: rec.Description,
			Icon:        cloneMediaPointer(rec.Icon),
			Banner:      cloneMediaPointer(rec.Banner),
			ExpiresAt:   rec.ExpiresAt,
		}
		if kind == InviteKindDirect && len(rec.Bundle) > 0 {
			var bundle invite.Bundle
			if err := json.Unmarshal(rec.Bundle, &bundle); err != nil {
				continue
			}
			inv.Direct = &bundle
			// Records written before the preview fields existed still carry the
			// bundle, so derive the preview on read.
			if inv.Name == "" {
				inv.Name = bundle.Name
				inv.Label = bundle.Label
				inv.Description = bundle.Description
				inv.Icon = cloneMediaPointer(bundle.Icon)
				inv.Banner = cloneMediaPointer(bundle.Banner)
				inv.ExpiresAt = bundle.ExpiresAt
			}
		}
		out = append(out, inv)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].At != out[j].At {
			return out[i].At > out[j].At
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// JoinReceivedInvite joins the community of a stored received invite by its ID.
// A link invite is resolved over the network first; a direct invite carries its
// bundle locally. It opens the session and publishes the Guestbook Join, like
// Client.Join.
func (c *Client) JoinReceivedInvite(ctx context.Context, account nostr.PubKey, id string, at wire.Millis) (*Session, error) {
	records, err := c.loadReceivedInvites(ctx, account)
	if err != nil {
		return nil, err
	}
	for _, rec := range records {
		recID := rec.ID
		if recID == "" {
			recID = rec.Link
		}
		if recID != id {
			continue
		}
		switch rec.Kind {
		case InviteKindDirect:
			if len(rec.Bundle) == 0 {
				return nil, invite.ErrDirectInvite
			}
			var bundle invite.Bundle
			if err := json.Unmarshal(rec.Bundle, &bundle); err != nil {
				return nil, err
			}
			if err := bundle.CanJoin(int64(at)); err != nil {
				return nil, err
			}
			return c.Join(ctx, account, bundle, at)
		default:
			if rec.Link == "" {
				return nil, invite.ErrLink
			}
			bundle, err := c.ResolveLink(ctx, rec.Link, nostr.SubscriptionOptions{})
			if err != nil {
				return nil, err
			}
			return c.Join(ctx, account, bundle, at)
		}
	}
	return nil, ErrReferenceNotFound
}

// MarkInviteHandled records that the user opened (or joined) an invite, by its
// ID (or its link for a legacy record).
func (c *Client) MarkInviteHandled(ctx context.Context, account nostr.PubKey, id string, handled bool) error {
	if c.cfg.Store == nil {
		return ErrNoStore
	}
	id = strings.TrimSpace(id)
	records, err := c.loadReceivedInvites(ctx, account)
	if err != nil {
		return err
	}
	for i := range records {
		if records[i].ID == id || records[i].Link == id {
			if records[i].Handled == handled {
				return nil
			}
			records[i].Handled = handled
			return c.saveReceivedInvites(ctx, account, records)
		}
	}
	return nil
}

// ForgetReceivedInvite drops an invite from the account's list by its ID.
func (c *Client) ForgetReceivedInvite(ctx context.Context, account nostr.PubKey, id string) error {
	if c.cfg.Store == nil {
		return ErrNoStore
	}
	records, err := c.loadReceivedInvites(ctx, account)
	if err != nil {
		return err
	}
	kept := records[:0]
	removed := false
	for _, rec := range records {
		if rec.ID == id || rec.Link == id {
			removed = true
			continue
		}
		kept = append(kept, rec)
	}
	if !removed {
		return nil
	}
	return c.saveReceivedInvites(ctx, account, kept)
}

func receivedInvitesKey(account nostr.PubKey) string {
	return "concord/invites/" + account.Hex()
}

func (c *Client) loadReceivedInvites(ctx context.Context, account nostr.PubKey) ([]receivedInviteRecord, error) {
	raw, ok, err := c.cfg.Store.Blob(ctx, receivedInvitesKey(account))
	if err != nil || !ok {
		return nil, err
	}
	var records []receivedInviteRecord
	if err := json.Unmarshal(raw, &records); err != nil {
		return nil, fmt.Errorf("client: corrupt received invites: %w", err)
	}
	return records, nil
}

func (c *Client) saveReceivedInvites(ctx context.Context, account nostr.PubKey, records []receivedInviteRecord) error {
	encoded, err := json.Marshal(records)
	if err != nil {
		return err
	}
	return c.cfg.Store.PutBlob(ctx, receivedInvitesKey(account), encoded)
}
