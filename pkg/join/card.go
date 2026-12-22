// Package join implements CORD-09 Join Requests: the owner-signed Public Card,
// the deterministic Join Inbox, encrypted applicant Join Requests (with
// withdrawals), reviewer Join Decisions, and the pure fold that turns them
// into request outcomes. It is an I/O-free protocol package; callers supply
// scheduling, relay publication, and current Roster/Banlist authority.
//
// The package only deals in wire-level records. The engine facade (client)
// derives the Inbox secret from control_root, fetches and publishes wraps on
// the advertised relays, evaluates Roster/Banlist authority, and delivers the
// CORD-05 Direct Invite after an approved Decision.
package join

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// Wire constants and bounds from CORD-09 Appendix B / §1-§3.
const (
	// KindPublicCard is the owner-signed addressable Public Card (CORD-09 §1).
	KindPublicCard nostr.Kind = 33303
	// KindJoinRequest is the applicant-to-Inbox Join Request rumor kind
	// (CORD-09 §3). It also carries withdrawals.
	KindJoinRequest nostr.Kind = 3316
	// KindJoinDecision is the reviewer-to-Inbox Join Decision rumor kind
	// (CORD-09 §5).
	KindJoinDecision nostr.Kind = 3317

	// RequestOps are the only valid values of Request.Op.
	OpRequest  = "request"
	OpWithdraw = "withdraw"

	// Decision values.
	DecisionApproved = "approved"
	DecisionDeclined = "declined"

	// MaxCardName and MaxCardDescription bound the owner-published display
	// metadata (CORD-09 §1).
	MaxCardName        = 64
	MaxCardDescription = 10000
	// MaxInboxRelays bounds the advertised Join Inbox relay list (CORD-09 §1).
	MaxInboxRelays = 5
	// MaxRelayURLLength bounds every relay hint/entry (CORD-09 §1, §3).
	MaxRelayURLLength = 256
	// MaxRequestBytes bounds the decrypted Request JSON before parsing.
	MaxRequestBytes = 2048
	// MaxDecisionBytes bounds the decrypted Decision JSON before parsing.
	MaxDecisionBytes = 1024
	// MaxRequestDisplayName and MaxRequestNote bound Request display fields.
	MaxRequestDisplayName = 64
	MaxRequestNote        = 512
	// MaxDecisionReason bounds the optional Decision reason.
	MaxDecisionReason = 256
	// MaxRequestRelayHints bounds the applicant's bootstrap hints.
	MaxRequestRelayHints = 5
)

var (
	// ErrPublicCard reports a malformed, tampered, or owner-proof-failing
	// Public Card.
	ErrPublicCard = errors.New("join: invalid public card")
	// ErrNoJoinLane reports a card that carries no join.mode "request"
	// descriptor.
	ErrNoJoinLane = errors.New("join: public card advertises no join request lane")
	// ErrStaleInbox reports a card whose join.inbox does not match the
	// Community's current root epoch derivation.
	ErrStaleInbox = errors.New("join: join inbox does not match the community epoch")
	// ErrRequest reports an oversized or malformed Join Request/withdrawal.
	ErrRequest = errors.New("join: invalid join request")
	// ErrDecision reports an oversized or malformed Join Decision.
	ErrDecision = errors.New("join: invalid join decision")
	// ErrWrap reports a wrong/malformed or unverifiable gift wrap for the
	// join lane.
	ErrWrap = errors.New("join: invalid join gift wrap")
	// ErrExpiredWrap reports an outer wrap whose NIP-40 expiration has passed.
	ErrExpiredWrap = errors.New("join: join wrap has expired")
	// ErrFutureRumor reports a rumor dated more than the allowed skew ahead of
	// the reader's clock.
	ErrFutureRumor = errors.New("join: rumor timestamp is too far in the future")
)

// parseHex32Lower parses a canonical 64-character lowercase hex value.
func parseHex32Lower(s string) ([32]byte, error) {
	var out [32]byte
	if len(s) != 64 || strings.ToLower(s) != s {
		return out, fmt.Errorf("expected 64 lowercase hex characters")
	}
	raw, err := hex.DecodeString(s)
	if err != nil {
		return out, err
	}
	copy(out[:], raw)
	return out, nil
}

func parsePubKeyLower(s string) (nostr.PubKey, error) {
	if len(s) != 64 || strings.ToLower(s) != s {
		return nostr.PubKey{}, fmt.Errorf("expected 64 lowercase hex characters")
	}
	pk, err := nostr.PubKeyFromHex(s)
	if err != nil || pk == nostr.ZeroPK {
		if err == nil {
			err = errors.New("zero pubkey")
		}
		return nostr.PubKey{}, err
	}
	return pk, nil
}

func hexOf(id [32]byte) string { return hex.EncodeToString(id[:]) }

// ValidRelayURL reports whether s is a well-formed wss:// relay URL within
// the CORD-09 length cap.
func ValidRelayURL(s string) bool {
	if s == "" || len(s) > MaxRelayURLLength || strings.TrimSpace(s) != s {
		return false
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "wss" || u.Host == "" {
		return false
	}
	return true
}

// SanitizeInboxRelays keeps the first five distinct, well-formed wss:// URLs
// in order, ignoring malformed entries (CORD-09 §1).
func SanitizeInboxRelays(relays []string) []string {
	out := make([]string, 0, MaxInboxRelays)
	seen := make(map[string]struct{}, MaxInboxRelays)
	for _, relay := range relays {
		if !ValidRelayURL(relay) {
			continue
		}
		if _, dup := seen[relay]; dup {
			continue
		}
		seen[relay] = struct{}{}
		out = append(out, relay)
		if len(out) == MaxInboxRelays {
			break
		}
	}
	return out
}

// JoinDescriptor is the optional `join` object of a Public Card. Only mode
// "request" is defined; other mode values are reserved and preserved for
// round-tripping without activating the request lane.
type JoinDescriptor struct {
	Mode        string
	Inbox       nostr.PubKey
	InboxRelays []string
	// Extra carries fields this revision does not interpret, so a future
	// discovery extension survives a read/re-encode (CORD-02 §6).
	Extra map[string]json.RawMessage
}

var cardFields = map[string]struct{}{
	"community_id": {},
	"owner_salt":   {},
	"name":         {},
	"description":  {},
	"join":         {},
}

var joinFields = map[string]struct{}{
	"mode":         {},
	"inbox":        {},
	"inbox_relays": {},
}

// RequestMode reports whether this descriptor advertises the CORD-09 request
// join lane.
func (d *JoinDescriptor) RequestMode() bool {
	return d != nil && d.Mode == OpRequest
}

type joinDescriptorJSON struct {
	Mode        string   `json:"mode"`
	Inbox       string   `json:"inbox,omitempty"`
	InboxRelays []string `json:"inbox_relays,omitempty"`
}

// MarshalJSON renders the descriptor, preserving unknown fields.
func (d JoinDescriptor) MarshalJSON() ([]byte, error) {
	if err := d.Validate(); err != nil {
		return nil, err
	}
	base := joinDescriptorJSON{Mode: d.Mode}
	if d.Mode == OpRequest {
		base.Inbox = d.Inbox.Hex()
		base.InboxRelays = append([]string(nil), d.InboxRelays...)
	}
	raw, err := json.Marshal(base)
	if err != nil {
		return nil, err
	}
	return appendExtra(raw, d.Extra, joinFields, ErrPublicCard)
}

// UnmarshalJSON parses a join descriptor, sanitizing inbox_relays.
func (d *JoinDescriptor) UnmarshalJSON(data []byte) error {
	parsed, err := ParseJoinDescriptor(data)
	if err != nil {
		return err
	}
	*d = parsed
	return nil
}

// ParseJoinDescriptor parses one `join` object.
func ParseJoinDescriptor(data []byte) (JoinDescriptor, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return JoinDescriptor{}, fmt.Errorf("%w: join: %v", ErrPublicCard, err)
	}
	modeRaw, ok := raw["mode"]
	if !ok {
		return JoinDescriptor{}, fmt.Errorf("%w: join.mode is required", ErrPublicCard)
	}
	var mode string
	if err := json.Unmarshal(modeRaw, &mode); err != nil || mode == "" {
		return JoinDescriptor{}, fmt.Errorf("%w: join.mode is invalid", ErrPublicCard)
	}
	out := JoinDescriptor{Mode: mode}
	if mode != OpRequest {
		// Reserved mode: preserve every field other than the mode itself.
		out.Extra = make(map[string]json.RawMessage, len(raw))
		for name, value := range raw {
			if name == "mode" {
				continue
			}
			out.Extra[name] = value
		}
		return out, nil
	}
	inboxRaw, ok := raw["inbox"]
	if !ok {
		return JoinDescriptor{}, fmt.Errorf("%w: join.inbox is required", ErrPublicCard)
	}
	var inboxHex string
	if err := json.Unmarshal(inboxRaw, &inboxHex); err != nil {
		return JoinDescriptor{}, fmt.Errorf("%w: join.inbox is invalid", ErrPublicCard)
	}
	inbox, err := parsePubKeyLower(inboxHex)
	if err != nil {
		return JoinDescriptor{}, fmt.Errorf("%w: join.inbox: %v", ErrPublicCard, err)
	}
	relaysRaw, ok := raw["inbox_relays"]
	if !ok {
		return JoinDescriptor{}, fmt.Errorf("%w: join.inbox_relays is required", ErrPublicCard)
	}
	var relays []string
	if err := json.Unmarshal(relaysRaw, &relays); err != nil {
		return JoinDescriptor{}, fmt.Errorf("%w: join.inbox_relays is invalid", ErrPublicCard)
	}
	sanitized := SanitizeInboxRelays(relays)
	if len(sanitized) == 0 {
		return JoinDescriptor{}, fmt.Errorf("%w: join.inbox_relays has no valid wss URL", ErrPublicCard)
	}
	out.Inbox = inbox
	out.InboxRelays = sanitized
	out.Extra = unknownFields(raw, joinFields)
	return out, nil
}

// Validate enforces the CORD-09 §1 descriptor rules.
func (d JoinDescriptor) Validate() error {
	if d.Mode == "" {
		return fmt.Errorf("%w: join.mode is required", ErrPublicCard)
	}
	if d.Mode != OpRequest {
		return nil // reserved mode, preserved but inactive
	}
	if d.Inbox == nostr.ZeroPK {
		return fmt.Errorf("%w: join.inbox is required", ErrPublicCard)
	}
	if _, err := parsePubKeyLower(d.Inbox.Hex()); err != nil {
		return fmt.Errorf("%w: join.inbox: %v", ErrPublicCard, err)
	}
	if len(d.InboxRelays) == 0 || len(d.InboxRelays) > MaxInboxRelays {
		return fmt.Errorf("%w: join.inbox_relays must carry 1..%d relays", ErrPublicCard, MaxInboxRelays)
	}
	seen := make(map[string]struct{}, len(d.InboxRelays))
	for _, relay := range d.InboxRelays {
		if !ValidRelayURL(relay) {
			return fmt.Errorf("%w: malformed join.inbox_relays entry", ErrPublicCard)
		}
		if _, dup := seen[relay]; dup {
			return fmt.Errorf("%w: duplicate join.inbox_relays entry", ErrPublicCard)
		}
		seen[relay] = struct{}{}
	}
	return nil
}

// PublicCard is the owner-signed CORD-09 §1 Public Card content. Owner and
// CreatedAt are event metadata filled by OpenPublicCard; they are not part of
// the content JSON.
type PublicCard struct {
	CommunityID [32]byte
	OwnerSalt   [32]byte
	Name        string
	Description string
	Join        *JoinDescriptor
	// Extra preserves unknown top-level content fields (CORD-02 §6).
	Extra map[string]json.RawMessage

	Owner     nostr.PubKey    `json:"-"`
	CreatedAt nostr.Timestamp `json:"-"`
}

type publicCardJSON struct {
	CommunityID string          `json:"community_id"`
	OwnerSalt   string          `json:"owner_salt"`
	Name        string          `json:"name,omitempty"`
	Description string          `json:"description,omitempty"`
	Join        *JoinDescriptor `json:"join,omitempty"`
}

// Encode validates and renders the card content JSON.
func (c PublicCard) Encode() ([]byte, error) {
	if c.Owner != nostr.ZeroPK {
		if err := c.Validate(); err != nil {
			return nil, err
		}
	} else if err := c.validateFields(); err != nil {
		return nil, err
	}
	base, err := json.Marshal(publicCardJSON{
		CommunityID: hexOf(c.CommunityID),
		OwnerSalt:   hexOf(c.OwnerSalt),
		Name:        c.Name,
		Description: c.Description,
		Join:        c.Join,
	})
	if err != nil {
		return nil, err
	}
	return appendExtra(base, c.Extra, cardFields, ErrPublicCard)
}

// MarshalJSON renders the card content with the normative hex field names.
func (c PublicCard) MarshalJSON() ([]byte, error) { return c.Encode() }

// UnmarshalJSON parses a card content; the owner proof cannot be checked
// without the signing key, so callers set Owner and call Validate (or use
// OpenPublicCard on the full event).
func (c *PublicCard) UnmarshalJSON(data []byte) error {
	parsed, err := parseCardContent(data, c.Owner)
	if err != nil {
		return err
	}
	parsed.CreatedAt = c.CreatedAt
	*c = parsed
	return nil
}

// Validate checks the card's owner proof and structural limits. Owner must be
// set (OpenPublicCard fills it from the signed event).
func (c PublicCard) Validate() error {
	if c.Owner == nostr.ZeroPK {
		return fmt.Errorf("%w: missing owner", ErrPublicCard)
	}
	if _, err := parsePubKeyLower(c.Owner.Hex()); err != nil {
		return fmt.Errorf("%w: owner: %v", ErrPublicCard, err)
	}
	if c.CommunityID != community.CommunityID(c.Owner, c.OwnerSalt) {
		return fmt.Errorf("%w: owner does not certify community_id", ErrPublicCard)
	}
	return c.validateFields()
}

func (c PublicCard) validateFields() error {
	if len(c.Name) > MaxCardName {
		return fmt.Errorf("%w: name exceeds %d bytes", ErrPublicCard, MaxCardName)
	}
	if len(c.Description) > MaxCardDescription {
		return fmt.Errorf("%w: description exceeds %d bytes", ErrPublicCard, MaxCardDescription)
	}
	if c.Join != nil {
		if err := c.Join.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// RequestLane returns the request join descriptor when the card advertises
// one.
func (c PublicCard) RequestLane() (*JoinDescriptor, bool) {
	if c.Join == nil || c.Join.Mode != OpRequest || c.Join.Validate() != nil {
		return nil, false
	}
	return c.Join, true
}

func parseCardContent(data []byte, owner nostr.PubKey) (PublicCard, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return PublicCard{}, fmt.Errorf("%w: %v", ErrPublicCard, err)
	}
	idRaw, ok := raw["community_id"]
	if !ok {
		return PublicCard{}, fmt.Errorf("%w: community_id is required", ErrPublicCard)
	}
	var idHex string
	if err := json.Unmarshal(idRaw, &idHex); err != nil {
		return PublicCard{}, fmt.Errorf("%w: community_id is invalid", ErrPublicCard)
	}
	id, err := parseHex32Lower(idHex)
	if err != nil {
		return PublicCard{}, fmt.Errorf("%w: community_id: %v", ErrPublicCard, err)
	}
	saltRaw, ok := raw["owner_salt"]
	if !ok {
		return PublicCard{}, fmt.Errorf("%w: owner_salt is required", ErrPublicCard)
	}
	var saltHex string
	if err := json.Unmarshal(saltRaw, &saltHex); err != nil {
		return PublicCard{}, fmt.Errorf("%w: owner_salt is invalid", ErrPublicCard)
	}
	salt, err := parseHex32Lower(saltHex)
	if err != nil {
		return PublicCard{}, fmt.Errorf("%w: owner_salt: %v", ErrPublicCard, err)
	}
	out := PublicCard{
		CommunityID: id,
		OwnerSalt:   salt,
		Owner:       owner,
	}
	if value, ok := raw["name"]; ok {
		if err := json.Unmarshal(value, &out.Name); err != nil {
			return PublicCard{}, fmt.Errorf("%w: name is invalid", ErrPublicCard)
		}
	}
	if value, ok := raw["description"]; ok {
		if err := json.Unmarshal(value, &out.Description); err != nil {
			return PublicCard{}, fmt.Errorf("%w: description is invalid", ErrPublicCard)
		}
	}
	if value, ok := raw["join"]; ok && !bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
		desc, err := ParseJoinDescriptor(value)
		if err != nil {
			return PublicCard{}, err
		}
		out.Join = &desc
	}
	out.Extra = unknownFields(raw, cardFields)
	if owner != nostr.ZeroPK {
		if err := out.Validate(); err != nil {
			return PublicCard{}, err
		}
	} else if err := out.validateFields(); err != nil {
		return PublicCard{}, err
	}
	return out, nil
}

// ParsePublicCard parses card content for owner and verifies the owner proof.
func ParsePublicCard(data []byte, owner nostr.PubKey) (PublicCard, error) {
	if owner == nostr.ZeroPK {
		return PublicCard{}, fmt.Errorf("%w: missing owner", ErrPublicCard)
	}
	return parseCardContent(data, owner)
}

// PublicCardEvent signs and renders the kind-33303 addressable event for a
// card. The owner is card.Owner (or, when zero, the signer's pubkey).
func PublicCardEvent(ctx context.Context, card PublicCard, signer nostr.Keyer, createdAt nostr.Timestamp) (nostr.Event, error) {
	if signer == nil {
		return nostr.Event{}, fmt.Errorf("%w: no signer", ErrPublicCard)
	}
	pub, err := signer.GetPublicKey(ctx)
	if err != nil {
		return nostr.Event{}, err
	}
	if card.Owner == nostr.ZeroPK {
		card.Owner = pub
	} else if card.Owner != pub {
		return nostr.Event{}, fmt.Errorf("%w: signer is not the owner", ErrPublicCard)
	}
	if createdAt < 0 {
		return nostr.Event{}, fmt.Errorf("%w: negative timestamp", ErrPublicCard)
	}
	content, err := card.Encode()
	if err != nil {
		return nostr.Event{}, err
	}
	ev := nostr.Event{
		Kind:      KindPublicCard,
		PubKey:    pub,
		CreatedAt: createdAt,
		Content:   string(content),
		Tags:      nostr.Tags{{"d", hexOf(card.CommunityID)}},
	}
	if err := signer.SignEvent(ctx, &ev); err != nil {
		return nostr.Event{}, err
	}
	if err := wire.CheckEventSize([]byte(ev.String())); err != nil {
		return nostr.Event{}, fmt.Errorf("%w: %v", ErrPublicCard, err)
	}
	return ev, nil
}

// OpenPublicCard verifies a Public Card event: kind 33303, a valid id and
// signature, exactly one 64-hex d tag equal to the content community_id, and
// the owner proof. It returns the validated card with Owner and CreatedAt set.
func OpenPublicCard(ev nostr.Event) (PublicCard, error) {
	if ev.Kind != KindPublicCard || !ev.VerifyIDAndSignature() {
		return PublicCard{}, fmt.Errorf("%w: not a valid signed public card", ErrPublicCard)
	}
	var dTag string
	count := 0
	for _, tag := range ev.Tags {
		if len(tag) >= 1 && tag[0] == "d" {
			count++
			if len(tag) == 2 {
				dTag = tag[1]
			}
		}
	}
	if count != 1 {
		return PublicCard{}, fmt.Errorf("%w: d tag must appear exactly once", ErrPublicCard)
	}
	d, err := parseHex32Lower(dTag)
	if err != nil {
		return PublicCard{}, fmt.Errorf("%w: d tag: %v", ErrPublicCard, err)
	}
	card, err := parseCardContent([]byte(ev.Content), ev.PubKey)
	if err != nil {
		return PublicCard{}, err
	}
	if card.CommunityID != d {
		return PublicCard{}, fmt.Errorf("%w: d tag does not match community_id", ErrPublicCard)
	}
	card.Owner = ev.PubKey
	card.CreatedAt = ev.CreatedAt
	return card, nil
}

// unknownFields extracts object fields not in known, returning nil when empty.
func unknownFields(raw map[string]json.RawMessage, known map[string]struct{}) map[string]json.RawMessage {
	var out map[string]json.RawMessage
	for name, value := range raw {
		if _, ok := known[name]; ok {
			continue
		}
		if out == nil {
			out = make(map[string]json.RawMessage)
		}
		out[name] = value
	}
	return out
}

// appendExtra splices unknown fields into a JSON object, skipping known
// field names and validating each value.
func appendExtra(base []byte, extra map[string]json.RawMessage, known map[string]struct{}, sentinel error) ([]byte, error) {
	names := make([]string, 0, len(extra))
	for name := range extra {
		if _, ok := known[name]; ok {
			continue
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return base, nil
	}
	sort.Strings(names)
	if len(base) < 2 || base[len(base)-1] != '}' {
		return nil, fmt.Errorf("%w: object did not encode as json", sentinel)
	}
	out := make([]byte, 0, len(base)+len(names)*16)
	out = append(out, base[:len(base)-1]...)
	for _, name := range names {
		value := extra[name]
		if !json.Valid(value) {
			return nil, fmt.Errorf("%w: field %q is not valid json", sentinel, name)
		}
		nameJSON, err := json.Marshal(name)
		if err != nil {
			return nil, fmt.Errorf("%w: field name: %v", sentinel, err)
		}
		out = append(out, ',')
		out = append(out, nameJSON...)
		out = append(out, ':')
		out = append(out, value...)
	}
	out = append(out, '}')
	return out, nil
}
