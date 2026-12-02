// Package invite implements CORD-05 Invites: the encrypted community
// bundle, its shareable-link codec, the addressable bundle event, and the
// Direct Invite giftwrap.
package invite

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nosuta/concord-go/pkg/ckdf"
	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip44"
)

// Wire constants (CORD-02 Appendix B, CORD-05).
const (
	// KindInviteBundle is the addressable event carrying an encrypted
	// CommunityInvite bundle.
	KindInviteBundle nostr.Kind = 33301
	// KindDirectInvite is the rumor kind a Direct Invite carries.
	KindDirectInvite nostr.Kind = 3313
	// LabelInviteKey derives the bundle key from the link token.
	LabelInviteKey = "concord/invite-key"
)

// Bundle vsk sub-kinds (CORD-02 Appendix B).
const (
	VSKInvite        = 6 // a live bundle
	VSKInviteRevoked = 9 // a revocation tombstone
)

// Practical bounds; a bundle is attacker-crafted input reached by following
// a link, so a client MUST bound it before allocating (CORD-05 §1).
const (
	// MaxInviteChannels is Vector's channel ceiling.
	MaxInviteChannels = 256
	// MaxInviteRelays bounds the community relay set carried by a bundle.
	MaxInviteRelays = 10
	// MaxBootstrapRelays bounds the relay dictionary fragment (CORD-05 §3).
	MaxBootstrapRelays = 3
	MaxInviteName      = 64
	MaxInviteLabel     = 128
	MaxInviteURL       = 2048
	MaxInviteIcon      = 1024
	// MaxInviteDescription caps the bundle's description preview, far below the
	// 10,000-byte metadata cap. Hostile bundles are truncated, not refused, so
	// a long description never makes a link unresolvable.
	MaxInviteDescription = 500
)

var (
	ErrBundle        = errors.New("invite: invalid bundle")
	ErrRevoked       = errors.New("invite: link is revoked")
	ErrFragment      = errors.New("invite: malformed link fragment")
	ErrDirectInvite  = errors.New("invite: invalid direct invite")
	ErrNotInviteWrap = errors.New("invite: event is not a direct invite")
)

// Channel is one granted channel in a bundle.
type Channel struct {
	ID    [32]byte
	Key   [32]byte
	Epoch uint64
	Name  string
}

// Bundle is the CommunityInvite of CORD-05 §1: everything a joiner needs,
// minus the link token.
type Bundle struct {
	CommunityID   [32]byte
	Owner         nostr.PubKey
	OwnerSalt     [32]byte
	CommunityRoot [32]byte
	RootEpoch     uint64
	// ControlPK is the Control Plane signer pubkey. Nil marks a legacy,
	// pre-split community.
	ControlPK *nostr.PubKey
	Channels  []Channel
	Relays    []string
	Name      string
	Icon      *community.MediaPointer
	// Banner is the community banner preview (an encrypted-blob pointer).
	Banner *community.MediaPointer
	// Description is the community description preview, capped at
	// MaxInviteDescription bytes.
	Description string
	// ExpiresAt, when non-zero, is a unix-ms deadline; a past one refuses
	// joining while the preview still renders.
	ExpiresAt int64
	Creator   *nostr.PubKey
	Label     string
	// Hints are the relay hints the shareable link carried (locator plus
	// fragment) when the bundle was resolved. They are not part of the bundle's
	// protocol JSON; they let a join reach the control plane on relays the link
	// names even when the bundle's own relay list is absent or stale.
	Hints []string `json:"-"`
}

type channelJSON struct {
	ID    string `json:"id"`
	Key   string `json:"key"`
	Epoch uint64 `json:"epoch"`
	Name  string `json:"name,omitempty"`
}

type bundleJSON struct {
	CommunityID   string        `json:"community_id"`
	Owner         string        `json:"owner"`
	OwnerSalt     string        `json:"owner_salt"`
	CommunityRoot string        `json:"community_root"`
	RootEpoch     uint64        `json:"root_epoch"`
	ControlPK     string        `json:"control_pk,omitempty"`
	Channels      []channelJSON `json:"channels,omitempty"`
	Relays        []string      `json:"relays,omitempty"`
	// Name is always emitted: peers (Armada) read it as a string and crash on
	// an absent field, so it is sent even when empty.
	Name   string                  `json:"name"`
	Icon   *community.MediaPointer `json:"icon,omitempty"`
	Banner *community.MediaPointer `json:"banner,omitempty"`
	// Description is capped on parse; a hostile bundle is truncated, not
	// refused (CORD-05 §1).
	Description string `json:"description,omitempty"`
	ExpiresAt   int64  `json:"expires_at,omitempty"`
	Creator     string `json:"creator_npub,omitempty"`
	Label       string `json:"label,omitempty"`
}

// MarshalJSON renders the bundle with the exact hex/field names of CORD-05.
func (b Bundle) MarshalJSON() ([]byte, error) {
	raw := bundleJSON{
		CommunityID:   hexOf(b.CommunityID),
		Owner:         b.Owner.Hex(),
		OwnerSalt:     hexOf(b.OwnerSalt),
		CommunityRoot: hexOf(b.CommunityRoot),
		RootEpoch:     b.RootEpoch,
		Relays:        b.Relays,
		Name:          b.Name,
		Icon:          b.Icon,
		Banner:        b.Banner,
		Description:   b.Description,
		ExpiresAt:     b.ExpiresAt,
		Label:         b.Label,
	}
	if b.ControlPK != nil {
		raw.ControlPK = b.ControlPK.Hex()
	}
	if b.Creator != nil {
		raw.Creator = b.Creator.Hex()
	}
	for _, ch := range b.Channels {
		raw.Channels = append(raw.Channels, channelJSON{
			ID: hexOf(ch.ID), Key: hexOf(ch.Key), Epoch: ch.Epoch, Name: ch.Name,
		})
	}
	return json.Marshal(raw)
}

// UnmarshalJSON parses a bundle, refusing non-canonical hex.
func (b *Bundle) UnmarshalJSON(data []byte) error {
	var raw bundleJSON
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("%w: %v", ErrBundle, err)
	}
	communityID, err := parseHex32(raw.CommunityID)
	if err != nil {
		return err
	}
	ownerSalt, err := parseHex32(raw.OwnerSalt)
	if err != nil {
		return err
	}
	communityRoot, err := parseHex32(raw.CommunityRoot)
	if err != nil {
		return err
	}
	owner, err := nostr.PubKeyFromHex(raw.Owner)
	if err != nil {
		return fmt.Errorf("%w: owner: %v", ErrBundle, err)
	}
	out := Bundle{
		CommunityID:   communityID,
		Owner:         owner,
		OwnerSalt:     ownerSalt,
		CommunityRoot: communityRoot,
		RootEpoch:     raw.RootEpoch,
		Relays:        raw.Relays,
		Name:          raw.Name,
		Icon:          raw.Icon,
		Banner:        raw.Banner,
		Description:   raw.Description,
		ExpiresAt:     raw.ExpiresAt,
		Label:         raw.Label,
	}
	if raw.ControlPK != "" {
		pk, err := nostr.PubKeyFromHex(raw.ControlPK)
		if err != nil {
			return fmt.Errorf("%w: control_pk: %v", ErrBundle, err)
		}
		out.ControlPK = &pk
	}
	if raw.Creator != "" {
		pk, err := nostr.PubKeyFromHex(raw.Creator)
		if err != nil {
			return fmt.Errorf("%w: creator_npub: %v", ErrBundle, err)
		}
		out.Creator = &pk
	}
	for _, ch := range raw.Channels {
		id, err := parseHex32(ch.ID)
		if err != nil {
			return err
		}
		key, err := parseHex32(ch.Key)
		if err != nil {
			return err
		}
		out.Channels = append(out.Channels, Channel{ID: id, Key: key, Epoch: ch.Epoch, Name: ch.Name})
	}
	*b = out
	return nil
}

// Sanitize truncates the relay set to the community cap (CORD-05 §1) and the
// description preview to its byte cap. It never errors: a hostile link must
// degrade, not crash the client.
func (b *Bundle) Sanitize() {
	if len(b.Relays) > MaxInviteRelays {
		b.Relays = b.Relays[:MaxInviteRelays]
	}
	b.Description = capInviteDescription(b.Description)
}

// capInviteDescription truncates a description to MaxInviteDescription bytes on
// a UTF-8 code-point boundary, so a hostile bundle cannot smuggle an unbounded
// preview (Armada applies the same cap).
func capInviteDescription(s string) string {
	if len(s) <= MaxInviteDescription {
		return s
	}
	end := MaxInviteDescription
	for end > 0 && s[end]&0xc0 == 0x80 {
		end--
	}
	return s[:end]
}

// Validate enforces the bundle's self-certification and structural bounds.
// The owner proof is the only trust anchor: community_id MUST reproduce from
// (owner, owner_salt), so a bundle can never smuggle a false owner.
func (b Bundle) Validate() error {
	if b.Owner == (nostr.PubKey{}) {
		return fmt.Errorf("%w: missing owner", ErrBundle)
	}
	if community.CommunityID(b.Owner, b.OwnerSalt) != b.CommunityID {
		return fmt.Errorf("%w: owner does not certify community_id", ErrBundle)
	}
	if len(b.Channels) > MaxInviteChannels {
		return fmt.Errorf("%w: %d channels exceeds %d", ErrBundle, len(b.Channels), MaxInviteChannels)
	}
	if len(b.Relays) > MaxInviteRelays {
		return fmt.Errorf("%w: %d relays exceeds %d", ErrBundle, len(b.Relays), MaxInviteRelays)
	}
	if len(b.Name) > MaxInviteName || len(b.Label) > MaxInviteLabel {
		return fmt.Errorf("%w: field exceeds its bound", ErrBundle)
	}
	if len(b.Description) > MaxInviteDescription {
		return fmt.Errorf("%w: description exceeds its bound", ErrBundle)
	}
	if b.Icon != nil && len(b.Icon.URL) > MaxInviteIcon {
		return fmt.Errorf("%w: icon url exceeds its bound", ErrBundle)
	}
	for _, ch := range b.Channels {
		if len(ch.Name) > MaxInviteName {
			return fmt.Errorf("%w: channel name exceeds its bound", ErrBundle)
		}
	}
	return nil
}

// InviteKey derives the bundle key from the link token (CORD-05 §2, CORD-02
// A.6): hkdf(token, "concord/invite-key", id = 0…0). Per Appendix A.1 the id
// is always present, 32 zero bytes for a label with no meaningful id; feeding
// only the label produces a key that cannot open a reference-client bundle.
func InviteKey(token []byte) ([32]byte, error) {
	if len(token) == 0 {
		return [32]byte{}, fmt.Errorf("%w: empty token", ErrBundle)
	}
	derived, err := ckdf.Derive32(token, make([]byte, 32), LabelInviteKey, nil)
	if err != nil {
		return [32]byte{}, fmt.Errorf("%w: %v", ErrBundle, err)
	}
	var out [32]byte
	copy(out[:], derived)
	return out, nil
}

// EncryptBundle seals a bundle under the link token. The bundle is sanitized
// first, so an over-long description preview is truncated rather than refusing
// the link.
func EncryptBundle(b Bundle, token []byte) (string, error) {
	b.Sanitize()
	if err := b.Validate(); err != nil {
		return "", err
	}
	key, err := InviteKey(token)
	if err != nil {
		return "", err
	}
	plain, err := json.Marshal(b)
	if err != nil {
		return "", err
	}
	return nip44.Encrypt(string(plain), key)
}

// DecryptBundle opens and validates a token-encrypted bundle.
func DecryptBundle(content string, token []byte) (Bundle, error) {
	key, err := InviteKey(token)
	if err != nil {
		return Bundle{}, err
	}
	plain, err := nip44.Decrypt(content, key)
	if err != nil {
		return Bundle{}, fmt.Errorf("%w: cannot open bundle: %v", ErrBundle, err)
	}
	var b Bundle
	if err := json.Unmarshal([]byte(plain), &b); err != nil {
		return Bundle{}, err
	}
	b.Sanitize()
	if err := b.Validate(); err != nil {
		return Bundle{}, err
	}
	return b, nil
}

// MintToken returns a fresh 16-byte link token.
func MintToken() ([16]byte, error) {
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return [16]byte{}, err
	}
	return token, nil
}

// EncodeFragment renders [version][flags][relays?][token] as base64url
// without padding (CORD-05 §3).
func EncodeFragment(token [16]byte, relays []string) (string, error) {
	stock := sameRelays(relays, StockRelays)
	if !stock && len(relays) > MaxBootstrapRelays {
		return "", fmt.Errorf("%w: %d bootstrap relays exceeds %d", ErrFragment, len(relays), MaxBootstrapRelays)
	}
	buf := make([]byte, 0, 2+1+len(relays)*2+len(token))
	buf = append(buf, fragmentVersion)
	if stock {
		buf = append(buf, fragmentStockFlag)
	} else {
		buf = append(buf, 0)
		buf = append(buf, byte(len(relays)))
		for _, url := range relays {
			entry, err := encodeRelay(url)
			if err != nil {
				return "", err
			}
			buf = append(buf, entry...)
		}
	}
	buf = append(buf, token[:]...)
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// DecodeFragment parses a link fragment back into its token and bootstrap
// relays. Only the current format version is accepted.
func DecodeFragment(fragment string) ([16]byte, []string, error) {
	var token [16]byte
	data, err := base64.RawURLEncoding.DecodeString(fragment)
	if err != nil {
		return token, nil, fmt.Errorf("%w: not base64url: %v", ErrFragment, err)
	}
	if len(data) < 2 || data[0] != fragmentVersion {
		return token, nil, fmt.Errorf("%w: unsupported version", ErrFragment)
	}
	i := 1
	flags := data[i]
	i++
	var relays []string
	if flags&fragmentStockFlag != 0 {
		relays = append([]string(nil), StockRelays...)
	} else {
		if i >= len(data) {
			return token, nil, fmt.Errorf("%w: missing relay count", ErrFragment)
		}
		count := int(data[i])
		i++
		if count > MaxBootstrapRelays {
			return token, nil, fmt.Errorf("%w: %d bootstrap relays", ErrFragment, count)
		}
		for n := 0; n < count; n++ {
			url, used, err := decodeRelay(data[i:])
			if err != nil {
				return token, nil, err
			}
			relays = append(relays, url)
			i += used
		}
	}
	if len(data)-i != len(token) {
		return token, nil, fmt.Errorf("%w: token width", ErrFragment)
	}
	copy(token[:], data[i:])
	return token, relays, nil
}

// BundleEvent builds the addressable, token-encrypted bundle at the link
// coordinate (kind 33301, empty d) authored by the link signer (CORD-05 §2).
func BundleEvent(b Bundle, linkSigner nostr.SecretKey, token []byte, createdAt nostr.Timestamp) (nostr.Event, error) {
	content, err := EncryptBundle(b, token)
	if err != nil {
		return nostr.Event{}, err
	}
	ev := nostr.Event{
		Kind:      KindInviteBundle,
		PubKey:    linkSigner.Public(),
		CreatedAt: createdAt,
		Content:   content,
		Tags:      nostr.Tags{{"d", ""}, {"vsk", fmt.Sprint(VSKInvite)}},
	}
	if err := ev.Sign(linkSigner); err != nil {
		return nostr.Event{}, err
	}
	return ev, nil
}

// RevocationEvent builds the tombstone that retires a link: same
// coordinate and signer, vsk 9, empty content (CORD-05 §2).
func RevocationEvent(linkSigner nostr.SecretKey, createdAt nostr.Timestamp) (nostr.Event, error) {
	ev := nostr.Event{
		Kind:      KindInviteBundle,
		PubKey:    linkSigner.Public(),
		CreatedAt: createdAt,
		Tags:      nostr.Tags{{"d", ""}, {"vsk", fmt.Sprint(VSKInviteRevoked)}},
	}
	if err := ev.Sign(linkSigner); err != nil {
		return nostr.Event{}, err
	}
	return ev, nil
}

// OpenBundleEvent verifies and opens a fetched bundle at a link
// coordinate. A tombstone yields ErrRevoked.
func OpenBundleEvent(ev nostr.Event, token []byte) (Bundle, error) {
	if ev.Kind != KindInviteBundle || !ev.CheckID() || !ev.VerifySignature() {
		return Bundle{}, fmt.Errorf("%w: not a signed bundle event", ErrBundle)
	}
	if !hasEmptyD(ev.Tags) {
		return Bundle{}, fmt.Errorf("%w: bundle must use an empty d tag", ErrBundle)
	}
	switch vskTag(ev.Tags) {
	case VSKInvite:
		return DecryptBundle(ev.Content, token)
	case VSKInviteRevoked:
		return Bundle{}, ErrRevoked
	default:
		return Bundle{}, fmt.Errorf("%w: unknown vsk", ErrBundle)
	}
}

func hasEmptyD(tags nostr.Tags) bool {
	for _, tag := range tags {
		if len(tag) == 2 && tag[0] == "d" && tag[1] == "" {
			return true
		}
	}
	return false
}

func vskTag(tags nostr.Tags) int {
	for _, tag := range tags {
		if len(tag) == 2 && tag[0] == "vsk" {
			var n int
			if _, err := fmt.Sscan(tag[1], &n); err == nil {
				return n
			}
		}
	}
	return -1
}

func parseHex32(s string) ([32]byte, error) {
	var out [32]byte
	if len(s) != 64 || strings.ToLower(s) != s {
		return out, fmt.Errorf("%w: %q is not 64-char lowercase hex", ErrBundle, s)
	}
	b, err := hex.DecodeString(s)
	if err != nil {
		return out, fmt.Errorf("%w: %v", ErrBundle, err)
	}
	copy(out[:], b)
	return out, nil
}

func hexOf(id [32]byte) string { return hex.EncodeToString(id[:]) }
