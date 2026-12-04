package invite

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip44"
)

// KindInviteList is the creator's self-encrypted Invite List (CORD-05 §4),
// replaceable, signed by their real key.
const KindInviteList nostr.Kind = 13303

// ErrInviteList reports a malformed or oversized Invite List.
var ErrInviteList = errors.New("invite: invalid invite list")

// InviteEntry is one minted link: its unlock secret, the signer secret that
// owns the bundle coordinate, and the shareable URL (CORD-05 §4).
type InviteEntry struct {
	// Token is the link's unlock secret AND its merge key.
	Token [16]byte
	// SignerSK is the link_signer secret: refreshing or retiring the bundle
	// needs it (CORD-05 §2).
	SignerSK    nostr.SecretKey
	CommunityID [32]byte
	URL         string
	Label       string
	// CreatedAt and ExpiresAt follow the spec's unix-second example; the
	// units are the caller's, never interpreted by the merge.
	CreatedAt int64
	ExpiresAt int64
	// Epoch is the root epoch the link was minted at (CORD-05 §4);
	// absent reads as 0, which fails toward a Severing Refounding's door
	// closure (CORD-06 §3).
	Epoch uint64
	// Extra preserves unknown fields for round-tripping (CORD-02 §6).
	Extra map[string]json.RawMessage
}

// InviteTombstone permanently retires a link's token (CORD-05 §4).
type InviteTombstone struct {
	Token       [16]byte
	CommunityID [32]byte
	Extra       map[string]json.RawMessage
}

// InviteList is the kind 13303 document: a creator's private bookkeeping of
// minted links and their tombstones.
type InviteList struct {
	Entries    []InviteEntry
	Tombstones []InviteTombstone
	Extra      map[string]json.RawMessage
}

var (
	entryJSONKeys = map[string]struct{}{
		"token": {}, "signer_sk": {}, "community_id": {}, "url": {},
		"label": {}, "created_at": {}, "expires_at": {}, "epoch": {},
	}
	tombstoneJSONKeys = map[string]struct{}{"token": {}, "community_id": {}}
	listJSONKeys      = map[string]struct{}{"entries": {}, "tombstones": {}}
)

// MarshalJSON renders one entry with hex ids, preserving unknown fields.
func (e InviteEntry) MarshalJSON() ([]byte, error) {
	m := make(map[string]json.RawMessage, len(e.Extra)+7)
	for k, v := range e.Extra {
		m[k] = v
	}
	fields := []struct {
		key string
		val any
	}{
		{"token", hex.EncodeToString(e.Token[:])},
		{"signer_sk", hex.EncodeToString(e.SignerSK[:])},
		{"community_id", hex.EncodeToString(e.CommunityID[:])},
		{"url", e.URL},
	}
	if e.Label != "" {
		fields = append(fields, struct {
			key string
			val any
		}{"label", e.Label})
	}
	if e.CreatedAt != 0 {
		fields = append(fields, struct {
			key string
			val any
		}{"created_at", e.CreatedAt})
	}
	if e.ExpiresAt != 0 {
		fields = append(fields, struct {
			key string
			val any
		}{"expires_at", e.ExpiresAt})
	}
	if e.Epoch != 0 {
		fields = append(fields, struct {
			key string
			val any
		}{"epoch", e.Epoch})
	}
	for _, f := range fields {
		raw, err := json.Marshal(f.val)
		if err != nil {
			return nil, err
		}
		m[f.key] = raw
	}
	return json.Marshal(m)
}

// UnmarshalJSON parses one entry, refusing non-canonical hex.
func (e *InviteEntry) UnmarshalJSON(data []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return fmt.Errorf("%w: entry is not an object: %v", ErrInviteList, err)
	}
	tokenHex, ok, err := takeString(m, "token")
	if err != nil || !ok {
		return fmt.Errorf("%w: token missing or not a string", ErrInviteList)
	}
	token, err := parseHex16(tokenHex)
	if err != nil {
		return err
	}
	signerHex, ok, err := takeString(m, "signer_sk")
	if err != nil || !ok {
		return fmt.Errorf("%w: signer_sk missing or not a string", ErrInviteList)
	}
	signer, err := parseSecret(signerHex)
	if err != nil {
		return err
	}
	communityHex, ok, err := takeString(m, "community_id")
	if err != nil || !ok {
		return fmt.Errorf("%w: community_id missing or not a string", ErrInviteList)
	}
	communityID, err := parseHex32(communityHex)
	if err != nil {
		return err
	}
	url, _, err := takeString(m, "url")
	if err != nil {
		return fmt.Errorf("%w: url is not a string", ErrInviteList)
	}
	label, _, err := takeString(m, "label")
	if err != nil {
		return fmt.Errorf("%w: label is not a string", ErrInviteList)
	}
	createdAt, _, err := takeInt(m, "created_at")
	if err != nil {
		return fmt.Errorf("%w: created_at is not a number", ErrInviteList)
	}
	expiresAt, _, err := takeInt(m, "expires_at")
	if err != nil {
		return fmt.Errorf("%w: expires_at is not a number", ErrInviteList)
	}
	epoch, _, err := takeInt(m, "epoch")
	if err != nil {
		return fmt.Errorf("%w: epoch is not a number", ErrInviteList)
	}
	*e = InviteEntry{
		Token:       token,
		SignerSK:    signer,
		CommunityID: communityID,
		URL:         url,
		Label:       label,
		CreatedAt:   createdAt,
		ExpiresAt:   expiresAt,
		Epoch:       uint64(max64(epoch, 0)),
		Extra:       unknown(m, entryJSONKeys),
	}
	return nil
}

// InviteChannelsKey is the extension key under which an entry records the
// private channel ids its bundle vends (CORD-05 §1). It is an extension field,
// not part of CORD-05 §4's core shape, so other implementations preserve and
// ignore it.
const InviteChannelsKey = "channels"

// SetChannels records the private channel ids the invite vends. Empty means
// public channels only, which is the default, and leaves the field absent.
func (e *InviteEntry) SetChannels(ids [][32]byte) error {
	if len(ids) == 0 {
		if e.Extra != nil {
			delete(e.Extra, InviteChannelsKey)
		}
		return nil
	}
	hexes := make([]string, 0, len(ids))
	seen := make(map[[32]byte]struct{}, len(ids))
	for _, id := range ids {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		hexes = append(hexes, hex.EncodeToString(id[:]))
	}
	raw, err := json.Marshal(hexes)
	if err != nil {
		return err
	}
	if e.Extra == nil {
		e.Extra = map[string]json.RawMessage{}
	}
	e.Extra[InviteChannelsKey] = raw
	return nil
}

// Channels returns the private channel ids this entry's bundle vends. A
// missing field reads as none (public channels only).
func (e InviteEntry) Channels() [][32]byte {
	raw, ok := e.Extra[InviteChannelsKey]
	if !ok {
		return nil
	}
	var hexes []string
	if err := json.Unmarshal(raw, &hexes); err != nil {
		return nil
	}
	out := make([][32]byte, 0, len(hexes))
	for _, h := range hexes {
		id, err := parseHex32(h)
		if err != nil {
			continue
		}
		out = append(out, id)
	}
	return out
}

// MarshalJSON renders one tombstone, preserving unknown fields.
func (t InviteTombstone) MarshalJSON() ([]byte, error) {
	m := make(map[string]json.RawMessage, len(t.Extra)+2)
	for k, v := range t.Extra {
		m[k] = v
	}
	for key, val := range map[string]string{
		"token":        hex.EncodeToString(t.Token[:]),
		"community_id": hex.EncodeToString(t.CommunityID[:]),
	} {
		raw, err := json.Marshal(val)
		if err != nil {
			return nil, err
		}
		m[key] = raw
	}
	return json.Marshal(m)
}

// UnmarshalJSON parses one tombstone.
func (t *InviteTombstone) UnmarshalJSON(data []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return fmt.Errorf("%w: tombstone is not an object: %v", ErrInviteList, err)
	}
	tokenHex, ok, err := takeString(m, "token")
	if err != nil || !ok {
		return fmt.Errorf("%w: tombstone token missing", ErrInviteList)
	}
	token, err := parseHex16(tokenHex)
	if err != nil {
		return err
	}
	communityHex, ok, err := takeString(m, "community_id")
	if err != nil || !ok {
		return fmt.Errorf("%w: tombstone community_id missing", ErrInviteList)
	}
	communityID, err := parseHex32(communityHex)
	if err != nil {
		return err
	}
	*t = InviteTombstone{Token: token, CommunityID: communityID, Extra: unknown(m, tombstoneJSONKeys)}
	return nil
}

// MarshalJSON renders the list, preserving unknown fields.
func (l InviteList) MarshalJSON() ([]byte, error) {
	m := make(map[string]json.RawMessage, len(l.Extra)+2)
	for k, v := range l.Extra {
		m[k] = v
	}
	entries := l.Entries
	if entries == nil {
		entries = []InviteEntry{}
	}
	tombstones := l.Tombstones
	if tombstones == nil {
		tombstones = []InviteTombstone{}
	}
	for key, val := range map[string]any{"entries": entries, "tombstones": tombstones} {
		raw, err := json.Marshal(val)
		if err != nil {
			return nil, err
		}
		m[key] = raw
	}
	return json.Marshal(m)
}

// UnmarshalJSON parses the list, preserving unknown fields.
func (l *InviteList) UnmarshalJSON(data []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return fmt.Errorf("%w: list is not an object: %v", ErrInviteList, err)
	}
	var entries []InviteEntry
	if raw, ok := m["entries"]; ok {
		if err := json.Unmarshal(raw, &entries); err != nil {
			return fmt.Errorf("%w: entries: %v", ErrInviteList, err)
		}
	}
	var tombstones []InviteTombstone
	if raw, ok := m["tombstones"]; ok {
		if err := json.Unmarshal(raw, &tombstones); err != nil {
			return fmt.Errorf("%w: tombstones: %v", ErrInviteList, err)
		}
	}
	*l = InviteList{Entries: entries, Tombstones: tombstones, Extra: unknown(m, listJSONKeys)}
	if len(l.Entries) == 0 {
		l.Entries = nil
	}
	if len(l.Tombstones) == 0 {
		l.Tombstones = nil
	}
	return nil
}

// Add mints a new entry, ignoring a duplicate token (entries are immutable
// once minted).
func (l *InviteList) Add(e InviteEntry) {
	for _, cur := range l.Entries {
		if cur.Token == e.Token {
			return
		}
	}
	l.Entries = append(l.Entries, e)
}

// Revoke records a tombstone; a tombstone always beats an entry, terminally
// (CORD-05 §4).
func (l *InviteList) Revoke(token [16]byte, communityID [32]byte) {
	for _, cur := range l.Tombstones {
		if cur.Token == token && cur.CommunityID == communityID {
			return
		}
	}
	l.Tombstones = append(l.Tombstones, InviteTombstone{Token: token, CommunityID: communityID})
}

// Find returns the entry for a token when it is still live.
func (l InviteList) Find(token [16]byte) (InviteEntry, bool) {
	if l.tombstoned(token) {
		return InviteEntry{}, false
	}
	for _, e := range l.Entries {
		if e.Token == token {
			return e, true
		}
	}
	return InviteEntry{}, false
}

func (l InviteList) tombstoned(token [16]byte) bool {
	for _, t := range l.Tombstones {
		if t.Token == token {
			return true
		}
	}
	return false
}

// Live returns the entries that are neither tombstoned nor past their
// expiry. now is in whatever unit ExpiresAt carries.
func (l InviteList) Live(now int64) []InviteEntry {
	out := make([]InviteEntry, 0, len(l.Entries))
	for _, e := range l.Entries {
		if l.tombstoned(e.Token) {
			continue
		}
		if e.ExpiresAt != 0 && now >= e.ExpiresAt {
			continue
		}
		out = append(out, e)
	}
	return out
}

// Merge folds another copy of the list without coordination: the token is
// the entry merge key, entries are immutable, tombstones union, and a
// tombstone beats an entry terminally (CORD-05 §4). The result is canonical
// and independent of merge order.
func (l *InviteList) Merge(other InviteList) {
	byToken := make(map[[16]byte]InviteEntry, len(l.Entries)+len(other.Entries))
	for _, e := range l.Entries {
		byToken[e.Token] = e
	}
	for _, e := range other.Entries {
		if cur, ok := byToken[e.Token]; ok {
			if bytes.Compare(canonical(e), canonical(cur)) >= 0 {
				continue
			}
		}
		byToken[e.Token] = e
	}
	l.Entries = l.Entries[:0]
	for _, e := range byToken {
		l.Entries = append(l.Entries, e)
	}
	sort.Slice(l.Entries, func(i, j int) bool { return tokenLess(l.Entries[i].Token, l.Entries[j].Token) })

	tombs := make(map[[16]byte]map[[32]byte]InviteTombstone, len(l.Tombstones)+len(other.Tombstones))
	for _, t := range l.Tombstones {
		if tombs[t.Token] == nil {
			tombs[t.Token] = map[[32]byte]InviteTombstone{}
		}
		tombs[t.Token][t.CommunityID] = t
	}
	for _, t := range other.Tombstones {
		if tombs[t.Token] == nil {
			tombs[t.Token] = map[[32]byte]InviteTombstone{}
		}
		tombs[t.Token][t.CommunityID] = t
	}
	l.Tombstones = l.Tombstones[:0]
	for _, byCommunity := range tombs {
		for _, t := range byCommunity {
			l.Tombstones = append(l.Tombstones, t)
		}
	}
	sort.Slice(l.Tombstones, func(i, j int) bool {
		if l.Tombstones[i].Token != l.Tombstones[j].Token {
			return tokenLess(l.Tombstones[i].Token, l.Tombstones[j].Token)
		}
		return bytes.Compare(l.Tombstones[i].CommunityID[:], l.Tombstones[j].CommunityID[:]) < 0
	})

	for k, v := range other.Extra {
		if l.Extra == nil {
			l.Extra = map[string]json.RawMessage{}
		}
		if _, ok := l.Extra[k]; !ok {
			l.Extra[k] = v
		}
	}
}

// Encode renders the canonical JSON and enforces the NIP-44 plaintext cap
// (CORD-02 Appendix B).
func (l InviteList) Encode() ([]byte, error) {
	if err := l.Validate(); err != nil {
		return nil, err
	}
	data, err := json.Marshal(l)
	if err != nil {
		return nil, err
	}
	if err := wire.CheckPlaintext(len(data)); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInviteList, err)
	}
	return data, nil
}

// Validate enforces the entry/tombstone field shapes.
func (l InviteList) Validate() error {
	seenEntry := make(map[[16]byte]struct{}, len(l.Entries))
	for _, e := range l.Entries {
		if len(e.URL) > MaxInviteURL {
			return fmt.Errorf("%w: entry url exceeds %d bytes", ErrInviteList, MaxInviteURL)
		}
		if len(e.Label) > MaxInviteLabel {
			return fmt.Errorf("%w: entry label exceeds %d bytes", ErrInviteList, MaxInviteLabel)
		}
		if len(e.Channels()) > MaxInviteChannels {
			return fmt.Errorf("%w: entry channels exceeds %d", ErrInviteList, MaxInviteChannels)
		}
		if _, err := parseSecret(hex.EncodeToString(e.SignerSK[:])); err != nil {
			return err
		}
		if _, dup := seenEntry[e.Token]; dup {
			return fmt.Errorf("%w: duplicate entry token", ErrInviteList)
		}
		seenEntry[e.Token] = struct{}{}
	}
	return nil
}

// DecodeInviteList parses a plaintext Invite List document.
func DecodeInviteList(data []byte) (InviteList, error) {
	var l InviteList
	if err := json.Unmarshal(data, &l); err != nil {
		return InviteList{}, err
	}
	if err := l.Validate(); err != nil {
		return InviteList{}, err
	}
	return l, nil
}

// InviteListEvent seals the list NIP-44 to self and signs it as the real
// kind 13303 event (CORD-05 §4).
func InviteListEvent(list InviteList, self nostr.SecretKey, createdAt nostr.Timestamp) (nostr.Event, error) {
	plain, err := list.Encode()
	if err != nil {
		return nostr.Event{}, err
	}
	conv, err := nip44.GenerateConversationKey(self.Public(), self)
	if err != nil {
		return nostr.Event{}, err
	}
	content, err := nip44.Encrypt(string(plain), conv)
	if err != nil {
		return nostr.Event{}, err
	}
	ev := nostr.Event{
		Kind:      KindInviteList,
		PubKey:    self.Public(),
		CreatedAt: createdAt,
		Content:   content,
	}
	if err := ev.Sign(self); err != nil {
		return nostr.Event{}, err
	}
	return ev, nil
}

// InviteListEventWith seals the list NIP-44 to self and signs it through a
// keyer, for accounts whose secret is not in this process (NIP-46). It is the
// published copy a new device recovers when its local list is lost.
func InviteListEventWith(ctx context.Context, list InviteList, self nostr.PubKey, keyer nostr.Keyer, createdAt nostr.Timestamp) (nostr.Event, error) {
	plain, err := list.Encode()
	if err != nil {
		return nostr.Event{}, err
	}
	content, err := keyer.Encrypt(ctx, string(plain), self)
	if err != nil {
		return nostr.Event{}, err
	}
	ev := nostr.Event{
		Kind:      KindInviteList,
		PubKey:    self,
		CreatedAt: createdAt,
		Content:   content,
	}
	if err := keyer.SignEvent(ctx, &ev); err != nil {
		return nostr.Event{}, err
	}
	return ev, nil
}

// OpenInviteListEventWith decrypts a self-addressed Invite List through a
// keyer, the counterpart to InviteListEventWith.
func OpenInviteListEventWith(ctx context.Context, ev nostr.Event, self nostr.PubKey, keyer nostr.Keyer) (InviteList, error) {
	if ev.Kind != KindInviteList || !ev.CheckID() || !ev.VerifySignature() {
		return InviteList{}, fmt.Errorf("%w: not a signed invite list", ErrInviteList)
	}
	if ev.PubKey != self {
		return InviteList{}, fmt.Errorf("%w: list is not addressed to the holder", ErrInviteList)
	}
	plain, err := keyer.Decrypt(ctx, ev.Content, ev.PubKey)
	if err != nil {
		return InviteList{}, fmt.Errorf("%w: cannot open list: %v", ErrInviteList, err)
	}
	return DecodeInviteList([]byte(plain))
}

// OpenInviteListEvent decrypts and validates a self-addressed Invite List.
func OpenInviteListEvent(ev nostr.Event, self nostr.SecretKey) (InviteList, error) {
	if ev.Kind != KindInviteList || !ev.CheckID() || !ev.VerifySignature() {
		return InviteList{}, fmt.Errorf("%w: not a signed invite list", ErrInviteList)
	}
	if ev.PubKey != self.Public() {
		return InviteList{}, fmt.Errorf("%w: list is not addressed to the holder", ErrInviteList)
	}
	conv, err := nip44.GenerateConversationKey(ev.PubKey, self)
	if err != nil {
		return InviteList{}, err
	}
	plain, err := nip44.Decrypt(ev.Content, conv)
	if err != nil {
		return InviteList{}, fmt.Errorf("%w: cannot open list: %v", ErrInviteList, err)
	}
	return DecodeInviteList([]byte(plain))
}

func parseHex16(s string) ([16]byte, error) {
	var out [16]byte
	if len(s) != 32 || strings.ToLower(s) != s {
		return out, fmt.Errorf("%w: %q is not 32-char lowercase hex", ErrInviteList, s)
	}
	b, err := hex.DecodeString(s)
	if err != nil {
		return out, fmt.Errorf("%w: %v", ErrInviteList, err)
	}
	copy(out[:], b)
	return out, nil
}

func parseSecret(s string) (nostr.SecretKey, error) {
	var out nostr.SecretKey
	if len(s) != 64 || strings.ToLower(s) != s {
		return out, fmt.Errorf("%w: secret is not 64-char lowercase hex", ErrInviteList)
	}
	b, err := hex.DecodeString(s)
	if err != nil {
		return out, fmt.Errorf("%w: %v", ErrInviteList, err)
	}
	copy(out[:], b)
	if out == (nostr.SecretKey{}) {
		return out, fmt.Errorf("%w: secret is zero", ErrInviteList)
	}
	return out, nil
}

func canonical(e InviteEntry) []byte {
	data, err := json.Marshal(e)
	if err != nil {
		return nil
	}
	return data
}

func tokenLess(a, b [16]byte) bool { return bytes.Compare(a[:], b[:]) < 0 }

func takeString(m map[string]json.RawMessage, key string) (string, bool, error) {
	raw, ok := m[key]
	if !ok {
		return "", false, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", true, err
	}
	return s, true, nil
}

func takeInt(m map[string]json.RawMessage, key string) (int64, bool, error) {
	raw, ok := m[key]
	if !ok {
		return 0, false, nil
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err != nil {
		return 0, true, err
	}
	return n, true, nil
}

func unknown(m map[string]json.RawMessage, known map[string]struct{}) map[string]json.RawMessage {
	var out map[string]json.RawMessage
	for k, v := range m {
		if _, ok := known[k]; ok {
			continue
		}
		if out == nil {
			out = map[string]json.RawMessage{}
		}
		out[k] = v
	}
	return out
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// LinksToRetireOnSever returns the creator's live links for community that
// were minted before a Severing Refounding opened newEpoch (CORD-06 §3).
// A link minted at that epoch or later is deliberately untouched: it is how
// the Community re-opens on purpose after containment. An entry with no
// epoch reads as 0 and is retired with the rest.
func LinksToRetireOnSever(list InviteList, community [32]byte, newEpoch uint64) []InviteEntry {
	var out []InviteEntry
	for _, entry := range list.Entries {
		if entry.CommunityID == community && entry.Epoch < newEpoch {
			out = append(out, entry)
		}
	}
	return out
}
