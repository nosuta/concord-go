package community

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
)

// The November 2026 revision (Concord PR #25) adds Control entities whose
// content is byte-pinned by Vector's contents_match_the_spec_vectors test
// (examples.md §4.1). Writers MUST emit these key orders; readers accept any
// order but round-trip the fields they do not understand on Roles and
// Categories (CORD-02 §6).

var (
	ErrV2Entity    = errors.New("community: malformed v2 entity content")
	ErrRankKey     = errors.New("community: invalid rank key")
	ErrPermissions = errors.New("community: invalid permissions")
)

// RoleV2 is a vsk 13 Role (CORD-04 §2): a named permission bundle at a
// rank key, replacing the legacy vsk 1 position-based Role once a Community
// activates Roles v2. A deleted Role is terminal.
type RoleV2 struct {
	RoleID      [32]byte
	Name        string
	Rank        string
	Permissions uint64
	Color       uint32
	Display     bool
	Mentionable bool
	Deleted     bool
	Extra       map[string]json.RawMessage // unknown fields ride through edits
}

// Everyone is the vsk 13 @everyone Role (CORD-04 §2): the bits every member
// starts with. Its publication activates Roles v2 for the Community; the
// legacy list names the Channels that stood at the switch so unmarked
// Channel editions from another Community cannot add one here.
type Everyone struct {
	Permissions uint64
	Legacy      [][32]byte
}

// ACL is a vsk 14 overwrite (CORD-04 §8): one entity per (scope, kind,
// target), so editors of different overwrites never race on one document.
type ACL struct {
	Scope    [32]byte
	Kind     ACLTargetKind
	TargetID [32]byte // meaningless for kind "everyone", but always 32 bytes
	Allow    uint64
	Deny     uint64
}

// Sync is a vsk 17 entity (CORD-04 §8): a Channel resolves against its
// Category's overwrites instead of its own. A nil Category unsyncs.
type Sync struct {
	Channel [32]byte
	SyncTo  *[32]byte
}

// Category is a vsk 15 entity (CORD-03 §4): a sidebar group that can carry
// the overwrites its Channels sync to.
type Category struct {
	CategoryID [32]byte
	Name       string
	Position   string
	Deleted    bool
	Extra      map[string]json.RawMessage
}

// SealedStanding is one Tenure entry (CORD-04 §9): the listed editions,
// by marked hash, are judged as if their author held Permissions through a
// Role at Rank, on top of whatever the current Roster gives them.
type SealedStanding struct {
	Rank        string
	Permissions uint64
	Heads       [][32]byte
}

// Tenure is a vsk 16 entity (CORD-04 §9): one per member per sealer,
// written by whoever reduces that member's authority so the decisions they
// made while in office keep standing.
type Tenure struct {
	Member [32]byte
	Sealed []SealedStanding
}

// ValidRankKey reports whether s is a CORD-04 §3 rank key: 1..32 bytes
// over 0-9A-Za-z, compared byte by byte, never ending in "0" (which is
// what guarantees a key strictly between any two keys always exists).
func ValidRankKey(s string) bool {
	if len(s) == 0 || len(s) > 32 || s[len(s)-1] == '0' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')) {
			return false
		}
	}
	return true
}

func decodeV2Hex32(s string) ([32]byte, error) {
	id, err := parseHex32EitherCase(s)
	if err != nil {
		return [32]byte{}, err
	}
	return id, nil
}

// DecodeRoleV2 parses a vsk 13 content. A role_id that isn't the edition's
// eid, a malformed rank key, or a length-violating name makes the content
// unparseable (§2). Unknown fields are kept for round-tripping.
func DecodeRoleV2(content []byte) (RoleV2, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(content, &raw); err != nil {
		return RoleV2{}, err
	}
	var r RoleV2
	idStr, ok := stringField(raw, "role_id")
	if !ok {
		return RoleV2{}, ErrV2Entity
	}
	id, err := decodeV2Hex32(idStr)
	if err != nil {
		return RoleV2{}, err
	}
	r.RoleID = id
	if deleted, ok := boolField(raw, "deleted"); ok {
		r.Deleted = deleted
	}
	if name, ok := stringField(raw, "name"); ok {
		r.Name = truncateUTF8(name, 64)
	}
	if rank, ok := stringField(raw, "rank"); ok {
		if !ValidRankKey(rank) {
			return RoleV2{}, ErrRankKey
		}
		r.Rank = rank
	}
	if !r.Deleted && r.Rank == "" {
		return RoleV2{}, ErrV2Entity // rank is required on a live Role
	}
	if perm, ok := raw["permissions"]; ok {
		r.Permissions, err = ParsePermissionsJSON(perm)
		if err != nil {
			return RoleV2{}, err
		}
	}
	if color, ok := raw["color"]; ok {
		var n uint32
		if err := json.Unmarshal(color, &n); err != nil {
			return RoleV2{}, ErrV2Entity
		}
		r.Color = n
	}
	r.Display, _ = boolField(raw, "display")
	r.Mentionable, _ = boolField(raw, "mentionable")
	r.Extra = unknownFields(raw, "role_id", "name", "rank", "permissions", "color", "display", "mentionable", "deleted")
	return r, nil
}

// EncodeRoleV2 emits Vector's exact key order (examples.md §4.1).
func EncodeRoleV2(r RoleV2) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	first := true
	add := func(key, value string) {
		if !first {
			buf.WriteByte(',')
		}
		first = false
		b, _ := json.Marshal(key)
		buf.Write(b)
		buf.WriteByte(':')
		buf.WriteString(value)
	}
	if r.Deleted {
		add("deleted", "true")
		b, _ := json.Marshal(hex32(r.RoleID))
		add("role_id", string(b))
	} else {
		b, _ := json.Marshal(hex32(r.RoleID))
		add("role_id", string(b))
		b, _ = json.Marshal(r.Name)
		add("name", string(b))
		b, _ = json.Marshal(r.Rank)
		add("rank", string(b))
		add("permissions", fmt.Sprintf("%q", decimalString(r.Permissions)))
		add("color", fmt.Sprint(r.Color))
		add("display", fmt.Sprint(r.Display))
		add("mentionable", fmt.Sprint(r.Mentionable))
	}
	writeUnknownFields(&buf, r.Extra, &first)
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// DecodeEveryone parses the @everyone content. A malformed legacy entry is
// dropped; a reader keeps at most 256 ids and lowercases what it reads.
func DecodeEveryone(content []byte) (Everyone, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(content, &raw); err != nil {
		return Everyone{}, err
	}
	permRaw, ok := raw["permissions"]
	if !ok {
		return Everyone{}, ErrV2Entity
	}
	perms, err := ParsePermissionsJSON(permRaw)
	if err != nil {
		return Everyone{}, err
	}
	e := Everyone{Permissions: perms}
	var legacy []string
	if v, ok := raw["legacy"]; ok {
		if err := json.Unmarshal(v, &legacy); err != nil {
			return Everyone{}, ErrV2Entity
		}
	}
	for _, s := range legacy {
		id, err := decodeV2Hex32(s)
		if err != nil {
			continue
		}
		e.Legacy = append(e.Legacy, id)
		if len(e.Legacy) == 256 {
			break
		}
	}
	return e, nil
}

// EncodeEveryone emits Vector's byte-exact order: permissions, legacy.
func EncodeEveryone(e Everyone) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString(`{"permissions":`)
	buf.WriteString(fmt.Sprintf("%q", decimalString(e.Permissions)))
	buf.WriteString(`,"legacy":[`)
	for i, id := range e.Legacy {
		if i > 0 {
			buf.WriteByte(',')
		}
		b, _ := json.Marshal(hex32(id))
		buf.Write(b)
	}
	buf.WriteString(`]}`)
	return buf.Bytes(), nil
}

// DecodeACL parses a vsk 14 overwrite and clears every bit outside the
// overwritable mask before any authority judgment (CORD-04 §8).
func DecodeACL(content []byte) (ACL, error) {
	var raw struct {
		Scope  string `json:"scope"`
		Target struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"target"`
		Allow json.RawMessage `json:"allow"`
		Deny  json.RawMessage `json:"deny"`
	}
	if err := json.Unmarshal(content, &raw); err != nil {
		return ACL{}, err
	}
	scope, err := decodeV2Hex32(raw.Scope)
	if err != nil {
		return ACL{}, err
	}
	kind := ACLTargetKind(raw.Target.Kind)
	a := ACL{Scope: scope, Kind: kind}
	switch kind {
	case ACLEveryone:
		if raw.Target.ID != "" {
			return ACL{}, ErrV2Entity // everyone carries no id
		}
	case ACLRole, ACLMember:
		a.TargetID, err = decodeV2Hex32(raw.Target.ID)
		if err != nil {
			return ACL{}, err
		}
	default:
		return ACL{}, ErrV2Entity
	}
	if a.Allow, err = ParsePermissionsJSON(raw.Allow); err != nil {
		return ACL{}, err
	}
	if a.Deny, err = ParsePermissionsJSON(raw.Deny); err != nil {
		return ACL{}, err
	}
	a.Allow &= OverwriteMask
	a.Deny &= OverwriteMask
	return a, nil
}

// EncodeACL emits Vector's byte-exact order: scope, target, allow, deny.
func EncodeACL(a ACL) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString(`{"scope":`)
	b, _ := json.Marshal(hex32(a.Scope))
	buf.Write(b)
	buf.WriteString(`,"target":{"kind":`)
	b, _ = json.Marshal(string(a.Kind))
	buf.Write(b)
	if a.Kind != ACLEveryone {
		buf.WriteString(`,"id":`)
		b, _ = json.Marshal(hex32(a.TargetID))
		buf.Write(b)
	}
	buf.WriteString(`},"allow":`)
	buf.WriteString(fmt.Sprintf("%q", decimalString(a.Allow&OverwriteMask)))
	buf.WriteString(`,"deny":`)
	buf.WriteString(fmt.Sprintf("%q", decimalString(a.Deny&OverwriteMask)))
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// DecodeSync parses a vsk 17 sync. An absent or malformed sync unsyncs.
func DecodeSync(content []byte) (Sync, error) {
	var raw struct {
		Channel string `json:"channel"`
		Sync    string `json:"sync"`
	}
	if err := json.Unmarshal(content, &raw); err != nil {
		return Sync{}, err
	}
	ch, err := decodeV2Hex32(raw.Channel)
	if err != nil {
		return Sync{}, err
	}
	s := Sync{Channel: ch}
	if raw.Sync != "" {
		to, err := decodeV2Hex32(raw.Sync)
		if err != nil {
			return s, nil // a sync that isn't hex reads as absent
		}
		s.SyncTo = &to
	}
	return s, nil
}

// EncodeSync emits Vector's byte-exact order: channel, sync (absent when nil).
func EncodeSync(s Sync) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString(`{"channel":`)
	b, _ := json.Marshal(hex32(s.Channel))
	buf.Write(b)
	if s.SyncTo != nil {
		buf.WriteString(`,"sync":`)
		b, _ = json.Marshal(hex32(*s.SyncTo))
		buf.Write(b)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// DecodeCategory parses a vsk 15 Category. Names over 64 bytes are cut to
// the last whole character; a malformed position reads as absent.
func DecodeCategory(content []byte) (Category, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(content, &raw); err != nil {
		return Category{}, err
	}
	var c Category
	if name, ok := stringField(raw, "name"); ok {
		c.Name = truncateUTF8(name, 64)
	}
	if pos, ok := stringField(raw, "position"); ok && ValidRankKey(pos) {
		c.Position = pos
	}
	c.Deleted, _ = boolField(raw, "deleted")
	c.Extra = unknownFields(raw, "name", "position", "deleted")
	return c, nil
}

// EncodeCategory emits Vector's byte-exact order: name, position (or just
// deleted on a tombstone).
func EncodeCategory(c Category) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	first := true
	add := func(key, value string) {
		if !first {
			buf.WriteByte(',')
		}
		first = false
		b, _ := json.Marshal(key)
		buf.Write(b)
		buf.WriteByte(':')
		buf.WriteString(value)
	}
	if c.Deleted {
		add("deleted", "true")
	} else {
		b, _ := json.Marshal(c.Name)
		add("name", string(b))
		if c.Position != "" {
			b, _ = json.Marshal(c.Position)
			add("position", string(b))
		}
	}
	writeUnknownFields(&buf, c.Extra, &first)
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// DecodeTenure parses a vsk 16 Tenure: at most 16 entries, 512 heads each,
// entries with a malformed rank and heads that aren't hex are dropped.
func DecodeTenure(content []byte) (Tenure, error) {
	var raw struct {
		Member string `json:"member"`
		Sealed []struct {
			Rank        string          `json:"rank"`
			Permissions json.RawMessage `json:"permissions"`
			Heads       []string        `json:"heads"`
		} `json:"sealed"`
	}
	if err := json.Unmarshal(content, &raw); err != nil {
		return Tenure{}, err
	}
	member, err := decodeV2Hex32(raw.Member)
	if err != nil {
		return Tenure{}, err
	}
	t := Tenure{Member: member}
	for _, s := range raw.Sealed {
		if len(t.Sealed) == 16 {
			break
		}
		if !ValidRankKey(s.Rank) {
			continue
		}
		perms, err := ParsePermissionsJSON(s.Permissions)
		if err != nil {
			continue
		}
		standing := SealedStanding{Rank: s.Rank, Permissions: perms}
		for _, h := range s.Heads {
			hash, err := decodeV2Hex32(h)
			if err != nil {
				continue
			}
			standing.Heads = append(standing.Heads, hash)
			if len(standing.Heads) == 512 {
				break
			}
		}
		if len(standing.Heads) > 0 {
			t.Sealed = append(t.Sealed, standing)
		}
	}
	return t, nil
}

// EncodeTenure emits Vector's byte-exact order: member, sealed with each
// standing's rank, permissions, heads.
func EncodeTenure(t Tenure) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString(`{"member":`)
	b, _ := json.Marshal(hex32(t.Member))
	buf.Write(b)
	buf.WriteString(`,"sealed":[`)
	for i, s := range t.Sealed {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.WriteString(`{"rank":`)
		b, _ = json.Marshal(s.Rank)
		buf.Write(b)
		buf.WriteString(`,"permissions":`)
		buf.WriteString(fmt.Sprintf("%q", decimalString(s.Permissions)))
		buf.WriteString(`,"heads":[`)
		for j, h := range s.Heads {
			if j > 0 {
				buf.WriteByte(',')
			}
			b, _ = json.Marshal(hex32(h))
			buf.Write(b)
		}
		buf.WriteString(`]}`)
	}
	buf.WriteString(`]}`)
	return buf.Bytes(), nil
}

// ParsePermissionsJSON accepts a decimal string (normative) or a JSON
// integer in u64 range (older editions) and always reads a u64.
func ParsePermissionsJSON(raw json.RawMessage) (uint64, error) {
	if len(raw) == 0 {
		return 0, ErrPermissions
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return 0, ErrPermissions
		}
		return ParsePermissions(s)
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err != nil {
		return 0, ErrPermissions
	}
	return ParsePermissions(string(n))
}

func decimalString(n uint64) string { return fmt.Sprint(n) }

func stringField(raw map[string]json.RawMessage, key string) (string, bool) {
	v, ok := raw[key]
	if !ok || string(v) == "null" {
		return "", false
	}
	var s string
	if err := json.Unmarshal(v, &s); err != nil {
		return "", false
	}
	return s, true
}

func boolField(raw map[string]json.RawMessage, key string) (bool, bool) {
	v, ok := raw[key]
	if !ok {
		return false, false
	}
	var b bool
	if err := json.Unmarshal(v, &b); err != nil {
		return false, false
	}
	return b, true
}

func unknownFields(raw map[string]json.RawMessage, known ...string) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
outer:
	for k, v := range raw {
		for _, name := range known {
			if k == name {
				continue outer
			}
		}
		out[k] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func writeUnknownFields(buf *bytes.Buffer, extra map[string]json.RawMessage, first *bool) {
	// Sorted keys so two writers of the same state serialize equal bytes.
	keys := make([]string, 0, len(extra))
	for k := range extra {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !*first {
			buf.WriteByte(',')
		}
		*first = false
		b, _ := json.Marshal(k)
		buf.Write(b)
		buf.WriteByte(':')
		buf.Write(extra[k])
	}
}

func truncateUTF8(s string, max int) string {
	if len(s) <= max {
		return s
	}
	end := max
	for end > 0 && end < len(s) && !utf8RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }

// OwnerRoleID is the deterministic id of the legacy Admin Role the owner
// mints at position 1 (CORD-04 §2): sha256("vector/v2/role/admin/" ‖
// lowercase community_id hex). Two of the owner's devices mint one id.
func OwnerRoleID(communityID [32]byte) [32]byte {
	h := sha256.New()
	h.Write([]byte("vector/v2/role/admin/" + hex32(communityID)))
	var out [32]byte
	h.Sum(out[:0])
	return out
}
