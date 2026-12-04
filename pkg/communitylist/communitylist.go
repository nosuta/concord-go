// Package communitylist implements CORD-02 §8, a member's self-encrypted
// Community List: the memberships a key holds, synced across that key's
// devices and clients.
//
// The List is fragmented. Each fragment is an addressable kind 33302 event,
// NIP-44-encrypted to its own author and signed by them, with the fragment
// index in the `d` tag. The plaintext document carries membership snapshots
// and tombstones. Every 32-byte value in the named fields is unpadded
// base64url at any depth; unknown fields are round-tripped verbatim so that
// a client never destroys key material it does not understand.
//
// The package is wire-level and I/O-free: it encodes, decodes, and merges
// fragments and leaves relay interaction and key storage to callers.
package communitylist

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"

	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip44"
)

// KindCommunityList is the addressable Community List event kind.
const KindCommunityList nostr.Kind = 33302

// MaxEventSize is the NIP-01 ceiling every fragment must stay under.
const MaxEventSize = 65536

// TargetFragmentSize is the reference implementation's comfortable packing
// target, well below the ceiling a relay may enforce.
const TargetFragmentSize = 56 * 1024

var (
	// ErrList reports a malformed fragment or snapshot.
	ErrList = errors.New("communitylist: invalid community list")
	// ErrNotList reports an event that is not a Community List fragment.
	ErrNotList = errors.New("communitylist: event is not a community list fragment")
)

// Channel is one Channel's key material inside a snapshot.
type Channel struct {
	ID    [32]byte
	Key   [32]byte
	Epoch uint64
	Name  string
	// Custom preserves unknown channel fields verbatim.
	Custom map[string]json.RawMessage
}

// Snapshot is the bundle's membership subset: everything needed to rejoin a
// Community at one epoch.
type Snapshot struct {
	Owner         [32]byte
	OwnerSalt     [32]byte
	CommunityRoot [32]byte
	RootEpoch     uint64
	// Rev orders same-epoch writes (CORD-02 §8): absent/0 on a fresh
	// snapshot, one past the copy read whenever its content changes.
	// A value above 2^53−1 reads as 0.
	Rev uint64
	// ControlPK may be absent for a legacy, pre-split community.
	ControlPK   *[32]byte
	ControlRoot *[32]byte
	Channels    []Channel
	Relays      []string
	Name        string
	// CommunityID is present only on a standalone snapshot (a dissolution
	// payload); an embedded snapshot inherits its entry's.
	CommunityID *[32]byte
	// Custom preserves unknown snapshot fields verbatim.
	Custom map[string]json.RawMessage
}

// Entry is one membership with its earliest (seed) and latest (current)
// key snapshots.
type Entry struct {
	CommunityID [32]byte
	Seed        *Snapshot
	Current     Snapshot
	AddedAt     int64
	// Custom preserves unknown entry fields verbatim.
	Custom map[string]json.RawMessage
}

// Tombstone retires a membership permanently.
type Tombstone struct {
	CommunityID [32]byte
	RemovedAt   int64
	// Custom preserves unknown tombstone fields verbatim.
	Custom map[string]json.RawMessage
}

// Fragment is one fragment of a List, or a merged aggregate. CreatedAt and
// Index are runtime provenance set when a fragment is opened from its event
// and are not part of the encrypted document.
type Fragment struct {
	Frags      int
	Entries    []Entry
	Tombstones []Tombstone
	// Custom preserves unknown fragment-level fields verbatim. They belong
	// to the List, not the fragment (CORD-02 §8).
	Custom    map[string]json.RawMessage
	Index     int
	CreatedAt nostr.Timestamp
}

// --- base64url helpers --------------------------------------------------

func b64(v [32]byte) string { return base64.RawURLEncoding.EncodeToString(v[:]) }

func unb64(s string) ([32]byte, error) {
	var out [32]byte
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return out, fmt.Errorf("%w: %v", ErrList, err)
	}
	if len(b) != 32 {
		return out, fmt.Errorf("%w: expected 32 bytes, got %d", ErrList, len(b))
	}
	copy(out[:], b)
	return out, nil
}

func unb64Ptr(s string) (*[32]byte, error) {
	if s == "" {
		return nil, nil
	}
	v, err := unb64(s)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// extras splits known keys out of a decoded JSON object, returning the rest.
func extras(raw map[string]json.RawMessage, known ...string) map[string]json.RawMessage {
	for _, key := range known {
		delete(raw, key)
	}
	if len(raw) == 0 {
		return nil
	}
	return raw
}

// marshalObject renders a map as canonical JSON (Go sorts map keys).
func marshalObject(fields map[string]json.RawMessage) ([]byte, error) {
	return json.Marshal(fields)
}

func rawJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}

// --- Channel ------------------------------------------------------------

type channelJSON struct {
	ID    string `json:"id"`
	Key   string `json:"key"`
	Epoch uint64 `json:"epoch"`
	Name  string `json:"name,omitempty"`
}

// MarshalJSON renders the channel with unpadded base64url ids.
func (c Channel) MarshalJSON() ([]byte, error) {
	fields := map[string]json.RawMessage{
		"id":    rawJSON(b64(c.ID)),
		"key":   rawJSON(b64(c.Key)),
		"epoch": rawJSON(c.Epoch),
	}
	if c.Name != "" {
		fields["name"] = rawJSON(c.Name)
	}
	for k, v := range c.Custom {
		fields[k] = v
	}
	return marshalObject(fields)
}

// UnmarshalJSON parses a channel, preserving unknown fields.
func (c *Channel) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out Channel
	if err := unmarshalString(raw, "id", func(s string) error {
		v, err := unb64(s)
		out.ID = v
		return err
	}); err != nil {
		return err
	}
	if err := unmarshalString(raw, "key", func(s string) error {
		v, err := unb64(s)
		out.Key = v
		return err
	}); err != nil {
		return err
	}
	if err := unmarshalUint(raw, "epoch", &out.Epoch); err != nil {
		return err
	}
	if err := unmarshalStringOptional(raw, "name", &out.Name); err != nil {
		return err
	}
	out.Custom = extras(raw, "id", "key", "epoch", "name")
	*c = out
	return nil
}

// --- Snapshot -----------------------------------------------------------

// canonical builds the deterministic object used for both marshaling and the
// canonical-bytes tie-break (CORD-02 §8). Map keys are sorted by encoding/json.
func (s Snapshot) canonical() map[string]json.RawMessage {
	fields := map[string]json.RawMessage{
		"owner":          rawJSON(b64(s.Owner)),
		"owner_salt":     rawJSON(b64(s.OwnerSalt)),
		"community_root": rawJSON(b64(s.CommunityRoot)),
		"root_epoch":     rawJSON(s.RootEpoch),
		"relays":         rawJSON(s.Relays),
	}
	if s.Rev != 0 {
		fields["rev"] = rawJSON(s.Rev)
	}
	if s.ControlPK != nil {
		fields["control_pk"] = rawJSON(b64(*s.ControlPK))
	}
	if s.ControlRoot != nil {
		fields["control_root"] = rawJSON(b64(*s.ControlRoot))
	}
	if len(s.Channels) > 0 {
		fields["channels"] = rawJSON(s.Channels)
	}
	if s.Name != "" {
		fields["name"] = rawJSON(s.Name)
	}
	if s.CommunityID != nil {
		fields["community_id"] = rawJSON(b64(*s.CommunityID))
	}
	for k, v := range s.Custom {
		fields[k] = v
	}
	return fields
}

// Canonical returns the deterministic serialization used for the merge
// tie-break.
func (s Snapshot) Canonical() ([]byte, error) { return marshalObject(s.canonical()) }

// MarshalJSON renders the snapshot canonically.
func (s Snapshot) MarshalJSON() ([]byte, error) { return s.Canonical() }

// UnmarshalJSON parses a snapshot, preserving unknown fields.
func (s *Snapshot) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out Snapshot
	for field, dst := range map[string]*[32]byte{
		"owner":          &out.Owner,
		"owner_salt":     &out.OwnerSalt,
		"community_root": &out.CommunityRoot,
	} {
		if err := unmarshalString(raw, field, func(v string) error {
			id, err := unb64(v)
			*dst = id
			return err
		}); err != nil {
			return err
		}
	}
	if err := unmarshalUint(raw, "root_epoch", &out.RootEpoch); err != nil {
		return err
	}
	if v, ok := raw["rev"]; ok {
		var n uint64
		if err := json.Unmarshal(v, &n); err != nil {
			return err
		}
		if n > 1<<53-1 {
			n = 0 // beyond the safe JSON integer range reads as absent
		}
		out.Rev = n
	}
	if v, ok := raw["control_pk"]; ok {
		var str string
		if err := json.Unmarshal(v, &str); err != nil {
			return err
		}
		pk, err := unb64Ptr(str)
		if err != nil {
			return err
		}
		out.ControlPK = pk
	}
	if v, ok := raw["control_root"]; ok {
		var str string
		if err := json.Unmarshal(v, &str); err != nil {
			return err
		}
		root, err := unb64Ptr(str)
		if err != nil {
			return err
		}
		out.ControlRoot = root
	}
	if v, ok := raw["community_id"]; ok {
		var str string
		if err := json.Unmarshal(v, &str); err != nil {
			return err
		}
		id, err := unb64Ptr(str)
		if err != nil {
			return err
		}
		out.CommunityID = id
	}
	if v, ok := raw["channels"]; ok {
		if err := json.Unmarshal(v, &out.Channels); err != nil {
			return err
		}
	}
	if v, ok := raw["relays"]; ok {
		if err := json.Unmarshal(v, &out.Relays); err != nil {
			return err
		}
	}
	if err := unmarshalStringOptional(raw, "name", &out.Name); err != nil {
		return err
	}
	out.Custom = extras(raw,
		"owner", "owner_salt", "community_root", "root_epoch", "rev",
		"control_pk", "control_root", "channels", "relays", "name", "community_id")
	*s = out
	return nil
}

// WithCommunityID binds a standalone snapshot to a community.
func (s Snapshot) WithCommunityID(id [32]byte) Snapshot {
	s.CommunityID = &id
	return s
}

// --- Entry --------------------------------------------------------------

func (e Entry) canonical() map[string]json.RawMessage {
	fields := map[string]json.RawMessage{
		"community_id": rawJSON(b64(e.CommunityID)),
		"current":      rawJSON(e.Current),
		"added_at":     rawJSON(e.AddedAt),
	}
	if e.Seed != nil {
		fields["seed"] = rawJSON(e.Seed)
	}
	for k, v := range e.Custom {
		fields[k] = v
	}
	return fields
}

// MarshalJSON renders the entry canonically.
func (e Entry) MarshalJSON() ([]byte, error) { return marshalObject(e.canonical()) }

// UnmarshalJSON parses an entry, preserving unknown fields.
func (e *Entry) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out Entry
	if err := unmarshalString(raw, "community_id", func(v string) error {
		id, err := unb64(v)
		out.CommunityID = id
		return err
	}); err != nil {
		return err
	}
	if v, ok := raw["current"]; ok {
		if err := json.Unmarshal(v, &out.Current); err != nil {
			return err
		}
	} else {
		return fmt.Errorf("%w: entry lacks current snapshot", ErrList)
	}
	if v, ok := raw["seed"]; ok {
		var seed Snapshot
		if err := json.Unmarshal(v, &seed); err != nil {
			return err
		}
		out.Seed = &seed
	}
	if err := unmarshalInt(raw, "added_at", &out.AddedAt); err != nil {
		return err
	}
	out.Custom = extras(raw, "community_id", "current", "seed", "added_at")
	*e = out
	return nil
}

// --- Tombstone ----------------------------------------------------------

// MarshalJSON renders the tombstone.
func (t Tombstone) MarshalJSON() ([]byte, error) {
	fields := map[string]json.RawMessage{
		"community_id": rawJSON(b64(t.CommunityID)),
		"removed_at":   rawJSON(t.RemovedAt),
	}
	for k, v := range t.Custom {
		fields[k] = v
	}
	return marshalObject(fields)
}

// UnmarshalJSON parses a tombstone, preserving unknown fields.
func (t *Tombstone) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out Tombstone
	if err := unmarshalString(raw, "community_id", func(v string) error {
		id, err := unb64(v)
		out.CommunityID = id
		return err
	}); err != nil {
		return err
	}
	if err := unmarshalInt(raw, "removed_at", &out.RemovedAt); err != nil {
		return err
	}
	out.Custom = extras(raw, "community_id", "removed_at")
	*t = out
	return nil
}

// --- Fragment -----------------------------------------------------------

// MarshalFragment renders a fragment's encrypted-document plaintext.
func (f Fragment) Marshal() ([]byte, error) {
	f = f.Normalize()
	fields := map[string]json.RawMessage{"frags": rawJSON(f.Frags)}
	if len(f.Entries) > 0 {
		fields["entries"] = rawJSON(f.Entries)
	}
	if len(f.Tombstones) > 0 {
		fields["tombstones"] = rawJSON(f.Tombstones)
	}
	for k, v := range f.Custom {
		fields[k] = v
	}
	return marshalObject(fields)
}

// ParseFragment decodes a fragment plaintext.
func ParseFragment(data []byte) (Fragment, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return Fragment{}, fmt.Errorf("%w: %v", ErrList, err)
	}
	var out Fragment
	var frags int64
	if err := unmarshalInt(raw, "frags", &frags); err != nil {
		return Fragment{}, err
	}
	out.Frags = int(frags)
	if out.Frags < 0 {
		return Fragment{}, fmt.Errorf("%w: negative frags", ErrList)
	}
	if v, ok := raw["entries"]; ok {
		if err := json.Unmarshal(v, &out.Entries); err != nil {
			return Fragment{}, err
		}
	}
	if v, ok := raw["tombstones"]; ok {
		if err := json.Unmarshal(v, &out.Tombstones); err != nil {
			return Fragment{}, err
		}
	}
	out.Custom = extras(raw, "frags", "entries", "tombstones")
	return out, nil
}

// --- merge --------------------------------------------------------------

// Normalize canonicalizes a fragment before it is encoded: it drops entries
// retired by a tombstone, rewrites each seed's cosmetic fields from current,
// removes a seed equal to current, and orders entries and tombstones by id.
func (f Fragment) Normalize() Fragment {
	tombs := map[[32]byte]int64{}
	for _, t := range f.Tombstones {
		if rm := tombs[t.CommunityID]; t.RemovedAt > rm {
			tombs[t.CommunityID] = t.RemovedAt
		}
	}
	out := f
	out.Entries = nil
	for _, e := range f.Entries {
		if rm, ok := tombs[e.CommunityID]; ok && e.AddedAt <= rm {
			continue
		}
		out.Entries = append(out.Entries, normalizeEntry(e, Tombstone{}))
	}
	sort.Slice(out.Entries, func(i, j int) bool { return less(out.Entries[i].CommunityID, out.Entries[j].CommunityID) })
	sort.Slice(out.Tombstones, func(i, j int) bool { return less(out.Tombstones[i].CommunityID, out.Tombstones[j].CommunityID) })
	return out
}

// Merge unions fragments into one normalized aggregate. Memberships present
// in more than one fragment merge once; seed keeps the lower epoch and
// current the higher, with an epoch tie broken by the lexicographically
// lowest canonical snapshot bytes. Tombstones keep the newest removed_at.
// Frags is resolved by creation time (newest wins, larger on a tie).
func Merge(fragments []Fragment) Fragment {
	if len(fragments) == 0 {
		return Fragment{}
	}
	ordered := append([]Fragment(nil), fragments...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].CreatedAt != ordered[j].CreatedAt {
			return ordered[i].CreatedAt < ordered[j].CreatedAt
		}
		return ordered[i].Index < ordered[j].Index
	})

	out := Fragment{}
	var (
		chosenFrags int
		chosenAge   nostr.Timestamp = -1
	)
	for _, f := range ordered {
		// Newest fragment's frags governs; at equal age the larger wins.
		if f.CreatedAt > chosenAge || (f.CreatedAt == chosenAge && f.Frags > chosenFrags) {
			chosenAge, chosenFrags = f.CreatedAt, f.Frags
		}
		// Fragment-level unknown fields belong to the List: lowest index wins.
		if out.Custom == nil {
			out.Custom = map[string]json.RawMessage{}
		}
		for k, v := range f.Custom {
			if _, exists := out.Custom[k]; !exists {
				out.Custom[k] = v
			}
		}
	}
	out.Frags = chosenFrags
	// The aggregate is as new as its newest fragment. Callers use this to make
	// the next replaceable write strictly newer, so a relay cannot keep serving
	// the copy it already has (a leave tombstone must not lose a created_at
	// tie, including against a clock-skewed writer).
	out.CreatedAt = chosenAge
	if len(out.Custom) == 0 {
		out.Custom = nil
	}

	entries := map[[32]byte]Entry{}
	for _, f := range ordered {
		for _, e := range f.Entries {
			if existing, ok := entries[e.CommunityID]; ok {
				entries[e.CommunityID] = mergeEntry(existing, e)
			} else {
				entries[e.CommunityID] = e
			}
		}
	}
	tombstones := map[[32]byte]Tombstone{}
	for _, f := range ordered {
		for _, t := range f.Tombstones {
			if existing, ok := tombstones[t.CommunityID]; !ok || t.RemovedAt > existing.RemovedAt {
				tombstones[t.CommunityID] = t
			}
		}
	}

	for _, t := range tombstones {
		if e, ok := entries[t.CommunityID]; ok && e.AddedAt <= t.RemovedAt {
			delete(entries, t.CommunityID)
		}
	}
	for id := range entries {
		entries[id] = normalizeEntry(entries[id], tombstones[id])
	}

	for _, e := range entries {
		out.Entries = append(out.Entries, e)
	}
	sort.Slice(out.Entries, func(i, j int) bool { return less(out.Entries[i].CommunityID, out.Entries[j].CommunityID) })
	for _, t := range tombstones {
		out.Tombstones = append(out.Tombstones, t)
	}
	sort.Slice(out.Tombstones, func(i, j int) bool { return less(out.Tombstones[i].CommunityID, out.Tombstones[j].CommunityID) })
	out.Index = 0
	return out
}

// mergeEntry merges two entries for the same community.
func mergeEntry(a, b Entry) Entry {
	out := Entry{CommunityID: a.CommunityID, AddedAt: max64(a.AddedAt, b.AddedAt)}
	out.Current = higher(a.Current, b.Current)
	// Seed is the lower-epoch snapshot ever held; an absent seed equals its
	// own current.
	seedA := a.Current
	if a.Seed != nil {
		seedA = *a.Seed
	}
	seedB := b.Current
	if b.Seed != nil {
		seedB = *b.Seed
	}
	lower := lower(seedA, seedB)
	if !sameSnapshot(lower, out.Current) {
		out.Seed = &lower
	}
	// Entry custom is client-owned mutable metadata: the newer fragment wins
	// wholesale, so a merged entry never mixes fields (e.g. an order key from
	// one publish with its timestamp from another) that only make sense
	// together.
	out.Custom = mergeExtras(b.Custom, a.Custom)
	return out
}

// normalizeEntry rewrites seed cosmetic fields from current and drops a seed
// that equals current (CORD-02 §8).
func normalizeEntry(e Entry, _ Tombstone) Entry {
	if e.Seed == nil {
		return e
	}
	seed := *e.Seed
	seed.Name = e.Current.Name
	seed.Relays = append([]string(nil), e.Current.Relays...)
	names := map[[32]byte]string{}
	for _, ch := range e.Current.Channels {
		names[ch.ID] = ch.Name
	}
	for i := range seed.Channels {
		seed.Channels[i].Name = names[seed.Channels[i].ID]
	}
	if sameSnapshot(seed, e.Current) {
		e.Seed = nil
	} else {
		e.Seed = &seed
	}
	return e
}

// higher returns the snapshot with the higher root_epoch, breaking a tie on
// the lexicographically lowest canonical bytes.
func higher(a, b Snapshot) Snapshot {
	if a.RootEpoch != b.RootEpoch {
		if a.RootEpoch > b.RootEpoch {
			return a
		}
		return b
	}
	if a.Rev != b.Rev {
		if a.Rev > b.Rev {
			return a
		}
		return b
	}
	return lowerCanonical(a, b)
}

// lower returns the snapshot with the lower root_epoch, breaking a tie on the
// lexicographically lowest canonical bytes.
func lower(a, b Snapshot) Snapshot {
	if a.RootEpoch != b.RootEpoch {
		if a.RootEpoch < b.RootEpoch {
			return a
		}
		return b
	}
	if a.Rev != b.Rev {
		if a.Rev < b.Rev {
			return a
		}
		return b
	}
	return lowerCanonical(a, b)
}

func lowerCanonical(a, b Snapshot) Snapshot {
	ab, errA := a.Canonical()
	bb, errB := b.Canonical()
	if errA != nil || errB != nil {
		return a
	}
	if string(ab) <= string(bb) {
		return a
	}
	return b
}

// SameContent reports whether two snapshots carry the same state, ignoring
// their revision numbers (CORD-02 §8: a writer keeps the rev when nothing
// changed and bumps it exactly once when the content did).
func (s Snapshot) SameContent(other Snapshot) bool {
	a, b := s, other
	a.Rev, b.Rev = 0, 0
	return sameSnapshot(a, b)
}

func sameSnapshot(a, b Snapshot) bool {
	ab, errA := a.Canonical()
	bb, errB := b.Canonical()
	return errA == nil && errB == nil && string(ab) == string(bb)
}

func mergeExtras(a, b map[string]json.RawMessage) map[string]json.RawMessage {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	out := map[string]json.RawMessage{}
	for k, v := range b {
		out[k] = v
	}
	for k, v := range a {
		out[k] = v
	}
	return out
}

// Pack splits memberships and tombstones into fragments no larger than
// TargetFragmentSize, preserving order and setting Frags and Index on each.
// A single membership larger than the target still gets its own fragment, so
// EncodeEvent can reject it if it truly exceeds MaxEventSize. It returns nil
// when there is nothing to publish.
func Pack(entries []Entry, tombstones []Tombstone) ([]Fragment, error) {
	var fragments []Fragment
	current := Fragment{}

	flush := func() {
		if len(current.Entries) == 0 && len(current.Tombstones) == 0 {
			return
		}
		fragments = append(fragments, current)
		current = Fragment{}
	}
	tooBig := func() bool {
		raw, err := current.Marshal()
		return err != nil || len(raw) > TargetFragmentSize
	}

	for _, e := range entries {
		current.Entries = append(current.Entries, e)
		if len(current.Entries) > 1 && tooBig() {
			last := current.Entries[len(current.Entries)-1]
			current.Entries = current.Entries[:len(current.Entries)-1]
			flush()
			current.Entries = append(current.Entries, last)
		}
	}
	for _, t := range tombstones {
		current.Tombstones = append(current.Tombstones, t)
		if len(current.Tombstones) > 1 && tooBig() {
			last := current.Tombstones[len(current.Tombstones)-1]
			current.Tombstones = current.Tombstones[:len(current.Tombstones)-1]
			flush()
			current.Tombstones = append(current.Tombstones, last)
		}
	}
	flush()

	if len(fragments) == 0 {
		return nil, nil
	}
	for i := range fragments {
		fragments[i].Frags = len(fragments)
		fragments[i].Index = i
	}
	return fragments, nil
}

// --- event codec --------------------------------------------------------

// EncodeEvent renders one fragment as a kind 33302 event, encrypted to the
// author and signed by them, with the fragment index in the `d` tag.
func EncodeEvent(f Fragment, index int, sk nostr.SecretKey, createdAt nostr.Timestamp) (nostr.Event, error) {
	if index < 0 {
		return nostr.Event{}, fmt.Errorf("%w: negative fragment index", ErrList)
	}
	convKey, err := selfConversationKey(sk)
	if err != nil {
		return nostr.Event{}, err
	}
	plaintext, err := f.Marshal()
	if err != nil {
		return nostr.Event{}, err
	}
	ciphertext, err := nip44.Encrypt(string(plaintext), convKey)
	if err != nil {
		return nostr.Event{}, err
	}
	ev := nostr.Event{
		Kind:      KindCommunityList,
		PubKey:    sk.Public(),
		CreatedAt: createdAt,
		Content:   ciphertext,
		Tags:      nostr.Tags{{"d", itoa(index)}},
	}
	if err := ev.Sign(sk); err != nil {
		return nostr.Event{}, err
	}
	if len([]byte(ev.String())) > MaxEventSize {
		return nostr.Event{}, fmt.Errorf("%w: encoded event exceeds %d bytes", ErrList, MaxEventSize)
	}
	return ev, nil
}

// OpenEvent verifies and decrypts one fragment event, returning the fragment
// and its index.
func OpenEvent(ev nostr.Event, sk nostr.SecretKey) (Fragment, int, error) {
	if ev.Kind != KindCommunityList || !ev.CheckID() || !ev.VerifySignature() || ev.PubKey != sk.Public() {
		return Fragment{}, 0, ErrNotList
	}
	index := -1
	for _, tag := range ev.Tags {
		if len(tag) == 2 && tag[0] == "d" {
			n, err := parseIndex(tag[1])
			if err != nil {
				return Fragment{}, 0, err
			}
			index = n
		}
	}
	if index < 0 {
		return Fragment{}, 0, fmt.Errorf("%w: missing d tag", ErrNotList)
	}
	convKey, err := selfConversationKey(sk)
	if err != nil {
		return Fragment{}, 0, err
	}
	plaintext, err := nip44.Decrypt(ev.Content, convKey)
	if err != nil {
		return Fragment{}, 0, err
	}
	fragment, err := ParseFragment([]byte(plaintext))
	if err != nil {
		return Fragment{}, 0, err
	}
	fragment.Index = index
	fragment.CreatedAt = ev.CreatedAt
	return fragment, index, nil
}

// OpenEventKeyer is OpenEvent for a keyer that holds no raw secret (for
// example a NIP-07 browser extension): the fragment is decrypted through
// keyer.Decrypt with the author (self) as sender.
func OpenEventKeyer(ctx context.Context, ev nostr.Event, keyer nostr.Keyer) (Fragment, int, error) {
	pub, err := keyer.GetPublicKey(ctx)
	if err != nil {
		return Fragment{}, 0, err
	}
	if ev.Kind != KindCommunityList || !ev.CheckID() || !ev.VerifySignature() || ev.PubKey != pub {
		return Fragment{}, 0, ErrNotList
	}
	index := -1
	for _, tag := range ev.Tags {
		if len(tag) == 2 && tag[0] == "d" {
			n, err := parseIndex(tag[1])
			if err != nil {
				return Fragment{}, 0, err
			}
			index = n
		}
	}
	if index < 0 {
		return Fragment{}, 0, fmt.Errorf("%w: missing d tag", ErrNotList)
	}
	plaintext, err := keyer.Decrypt(ctx, ev.Content, pub)
	if err != nil {
		return Fragment{}, 0, err
	}
	fragment, err := ParseFragment([]byte(plaintext))
	if err != nil {
		return Fragment{}, 0, err
	}
	fragment.Index = index
	fragment.CreatedAt = ev.CreatedAt
	return fragment, index, nil
}

// EncodeEventKeyer is EncodeEvent for a keyer that holds no raw secret: the
// fragment is NIP-44-encrypted to the author and signed through keyer.
func EncodeEventKeyer(ctx context.Context, f Fragment, index int, keyer nostr.Keyer, createdAt nostr.Timestamp) (nostr.Event, error) {
	if index < 0 {
		return nostr.Event{}, fmt.Errorf("%w: negative fragment index", ErrList)
	}
	pub, err := keyer.GetPublicKey(ctx)
	if err != nil {
		return nostr.Event{}, err
	}
	plaintext, err := f.Marshal()
	if err != nil {
		return nostr.Event{}, err
	}
	ciphertext, err := keyer.Encrypt(ctx, string(plaintext), pub)
	if err != nil {
		return nostr.Event{}, err
	}
	ev := nostr.Event{
		Kind:      KindCommunityList,
		PubKey:    pub,
		CreatedAt: createdAt,
		Content:   ciphertext,
		Tags:      nostr.Tags{{"d", itoa(index)}},
	}
	if err := keyer.SignEvent(ctx, &ev); err != nil {
		return nostr.Event{}, err
	}
	if len([]byte(ev.String())) > MaxEventSize {
		return nostr.Event{}, fmt.Errorf("%w: encoded event exceeds %d bytes", ErrList, MaxEventSize)
	}
	return ev, nil
}

// Complete reports whether a fragment set covers every index below frags,
// which is when a client holds the whole List (CORD-02 §8).
func Complete(fragments []Fragment) bool {
	if len(fragments) == 0 {
		return false
	}
	frags := 0
	for _, f := range fragments {
		if f.Index+1 > frags {
			frags = f.Index + 1
		}
		if f.Frags > frags {
			frags = f.Frags
		}
	}
	if frags == 0 {
		return false
	}
	seen := make([]bool, frags)
	for _, f := range fragments {
		if f.Index >= 0 && f.Index < frags {
			seen[f.Index] = true
		}
	}
	for _, ok := range seen {
		if !ok {
			return false
		}
	}
	return true
}

// --- small helpers ------------------------------------------------------

func less(a, b [32]byte) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func unmarshalString(raw map[string]json.RawMessage, key string, set func(string) error) error {
	v, ok := raw[key]
	if !ok {
		return fmt.Errorf("%w: missing %q", ErrList, key)
	}
	var s string
	if err := json.Unmarshal(v, &s); err != nil {
		return fmt.Errorf("%w: %s must be a string", ErrList, key)
	}
	return set(s)
}

func unmarshalStringOptional(raw map[string]json.RawMessage, key string, dst *string) error {
	v, ok := raw[key]
	if !ok {
		return nil
	}
	if dst == nil {
		return nil
	}
	return json.Unmarshal(v, dst)
}

func unmarshalUint(raw map[string]json.RawMessage, key string, dst *uint64) error {
	v, ok := raw[key]
	if !ok {
		return fmt.Errorf("%w: missing %q", ErrList, key)
	}
	return json.Unmarshal(v, dst)
}

func unmarshalInt(raw map[string]json.RawMessage, key string, dst *int64) error {
	v, ok := raw[key]
	if !ok {
		return fmt.Errorf("%w: missing %q", ErrList, key)
	}
	return json.Unmarshal(v, dst)
}

func selfConversationKey(sk nostr.SecretKey) ([32]byte, error) {
	return nip44.GenerateConversationKey(sk.Public(), sk)
}

func itoa(n int) string { return strconv.Itoa(n) }

func parseIndex(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%w: bad fragment index %q", ErrNotList, s)
	}
	return n, nil
}
