package community

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// EditionKind is the Control Plane edition rumor kind (CORD-04 §1).
const EditionKind nostr.Kind = 3308

// VSK names the entity type of an edition (CORD-02 Appendix B).
type VSK int

const (
	VSKMetadata VSK = iota // 0: Community metadata
	VSKRole                // 1: Role
	VSKChannel             // 2: Channel metadata
	VSKGrant               // 3: Grant
	VSKBanlist             // 4: Banlist
	// 5 reserved, 6/9 claimed elsewhere, 7 retired.
	// The November 2026 revision (PR #25): marked in every Community.
	VSKPinList  VSK = 11
	VSKRoleV2   VSK = 13 // Role and @everyone
	VSKACL      VSK = 14 // one overwrite per (scope, kind, target)
	VSKCategory VSK = 15
	VSKTenure   VSK = 16
	VSKSync     VSK = 17 // Channel → Category overwrites
	VSKWriters  VSK = 18 // restricted Channel's Writers ledger
	// VSKDissolved is the owner-signed dissolution tombstone (CORD-02 §9):
	// chainless and exempt from version discipline, it rides the dissolved
	// address rather than the Control Plane.
	VSKDissolved VSK = 10
)

// VSKInviteRegistry is the Invite-link Registry entity (CORD-05 §5),
// declared separately to keep the iota block's retired slots explicit.
const VSKInviteRegistry VSK = 8

// Edition is a parsed kind-3308 rumor: one entity's versioned state change.
type Edition struct {
	Rumor   nostr.Event // the verified 3308 rumor (id checked, sig zeroed)
	VSK     VSK
	EID     [32]byte
	Version uint64
	Prev    *[32]byte // nil on the first edition
	Content []byte    // the exact rumor content bytes (hashed verbatim)
	Vac     *Vac      // authority citation; nil when the owner acts
	// Marked (Roles v2, CORD-04 §1): the edition carries ["eh","2"] and its
	// hash covers the signer, and Eb (never nil when Marked) names this
	// Community via edition_binding — a reader refuses one bound elsewhere,
	// and a copy re-signed under another key is another edition.
	Marked bool
	Eb     *[32]byte
}

var (
	ErrEditionTag  = errors.New("community: malformed edition tags")
	ErrNotEdition  = errors.New("community: event is not an edition (kind 3308)")
	ErrEditionHash = errors.New("community: edition hash mismatch")
	ErrVersion     = errors.New("community: edition version must start at 1")
	ErrTimestamp   = errors.New("community: edition timestamp must not be negative")
)

// EditionRumor assembles a relay-ready 3308 edition rumor: sub-kind, entity
// id, version, chain citation, optional authority citation, content, and the
// computed id. The caller seals it on the Control Plane (CORD-04 §1).
func EditionRumor(actor nostr.PubKey, vsk VSK, eid [32]byte, version uint64, prev *[32]byte, content []byte, vac *Vac, createdAt nostr.Timestamp) (nostr.Event, error) {
	return editionRumor(actor, vsk, eid, version, prev, content, vac, nil, createdAt)
}

// EditionRumorMarked assembles a marked edition rumor (CORD-04 §1): the same
// fields as EditionRumor plus ["eh","2"] and ["eb", <edition_binding>]. Every
// vsk 13..18 edition is marked in every Community, and in a Community on
// Roles v2 every Control edition is; a marked edition's chain identity is
// MarkedEditionHash, whose preimage covers its signer, so the `prev` the
// caller passes for the next edition must be that hash.
func EditionRumorMarked(actor nostr.PubKey, vsk VSK, eid [32]byte, version uint64, prev *[32]byte, content []byte, vac *Vac, eb [32]byte, createdAt nostr.Timestamp) (nostr.Event, error) {
	return editionRumor(actor, vsk, eid, version, prev, content, vac, &eb, createdAt)
}

func editionRumor(actor nostr.PubKey, vsk VSK, eid [32]byte, version uint64, prev *[32]byte, content []byte, vac *Vac, eb *[32]byte, createdAt nostr.Timestamp) (nostr.Event, error) {
	if version == 0 {
		return nostr.Event{}, ErrVersion
	}
	if createdAt < 0 {
		return nostr.Event{}, ErrTimestamp
	}
	tags := nostr.Tags{
		{"vsk", wire.TagNumber(uint64(vsk))},
		{"eid", hex32(eid)},
		{"ev", wire.TagNumber(version)},
	}
	if prev != nil {
		tags = append(tags, nostr.Tag{"ep", hex32(*prev)})
	}
	if vac != nil {
		tags = append(tags, vac.Tag())
	}
	if eb != nil {
		tags = append(tags, nostr.Tag{"eh", "2"}, nostr.Tag{"eb", hex32(*eb)})
	}
	rumor := nostr.Event{
		Kind:      EditionKind,
		PubKey:    actor,
		CreatedAt: createdAt,
		Content:   string(content),
		Tags:      tags,
	}
	rumor.ID = rumor.GetID()
	return rumor, nil
}

// EditionLabel is the domain-separated hash label frozen by CORD-04 §1.
const EditionLabel = "vector-community/v1/edition"

// EditionSignerLabel is appended raw (no length prefix) with the signer's
// 32-byte key to a marked edition's signing bytes (CORD-02 A.7).
const EditionSignerLabel = "concord/edition-signer"

// EditionHash computes the length-prefixed, domain-separated edition hash:
// len64(label) || label || entity_id || version_be || prev_flag || prev? ||
// len64(content) || content.
func EditionHash(eid [32]byte, version uint64, prev *[32]byte, content []byte) [32]byte {
	h := sha256.New()
	writeEditionSigningBytes(h, eid, version, prev, content)
	var out [32]byte
	h.Sum(out[:0])
	return out
}

// MarkedEditionHash computes a marked edition's identity (CORD-04 §1): the
// unmarked signing bytes, then the raw label and the signer's key, so a link
// names a signer as well as content and a re-signed copy links nothing.
func MarkedEditionHash(eid [32]byte, version uint64, prev *[32]byte, content []byte, signer nostr.PubKey) [32]byte {
	h := sha256.New()
	writeEditionSigningBytes(h, eid, version, prev, content)
	h.Write([]byte(EditionSignerLabel))
	h.Write(signer[:])
	var out [32]byte
	h.Sum(out[:0])
	return out
}

func writeEditionSigningBytes(h io.Writer, eid [32]byte, version uint64, prev *[32]byte, content []byte) {
	var lenBuf [8]byte

	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(EditionLabel)))
	h.Write(lenBuf[:])
	h.Write([]byte(EditionLabel))
	h.Write(eid[:])
	binary.BigEndian.PutUint64(lenBuf[:], version)
	h.Write(lenBuf[:])
	if prev != nil {
		h.Write([]byte{0x01})
		h.Write(prev[:])
	} else {
		h.Write(make([]byte, 33)) // 0x00 flag + 32 zero bytes
	}
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(content)))
	h.Write(lenBuf[:])
	h.Write(content)
}

// Vac is the three-part authority citation ["vac", grant_eid, version, hash].
type Vac struct {
	GrantEID [32]byte
	Version  uint64
	Hash     [32]byte
}

// parseEdition reads an edition's tags under the CORD-04 §1 rules. A writer
// emits `vsk`, `eid`, `ev`, `ep`, `vac`, `eh`, `eb` and no others; a reader
// refuses any of those seven carried twice, an `eh` other than "2", and an
// `eh "2"` with no `eb`, while an `eb` without `eh` is ignored (the edition
// reads unmarked) and unknown tags ride through. A malformed `vac` reads as
// absent rather than refusing the edition, so a forged or forked citation
// parks like an unsynced one instead of dropping the edition it rides on.
func parseEdition(rumor nostr.Event) (Edition, error) {
	if rumor.Kind != EditionKind {
		return Edition{}, ErrNotEdition
	}
	e := Edition{Rumor: rumor, Content: []byte(rumor.Content)}
	var (
		vskSet, eidSet, evSet bool
	)
	known := map[string]bool{}
	for _, tag := range rumor.Tags {
		switch tag[0] {
		case "vsk", "eid", "ev", "ep", "vac", "eh", "eb":
		default:
			continue // unknown tags ride through, whatever their shape
		}
		if len(tag) < 2 {
			return Edition{}, ErrEditionTag
		}
		if known[tag[0]] {
			return Edition{}, ErrEditionTag
		}
		known[tag[0]] = true
		switch tag[0] {
		case "vsk":
			n, err := strconv.Atoi(tag[1])
			if err != nil || n < 0 {
				return Edition{}, ErrEditionTag
			}
			e.VSK, vskSet = VSK(n), true
		case "eid":
			id, err := parseHex32EitherCase(tag[1])
			if err != nil {
				return Edition{}, ErrEditionTag
			}
			e.EID, eidSet = id, true
		case "ev":
			n, err := wire.ParseTagNumber(tag[1])
			if err != nil {
				return Edition{}, ErrVersion
			}
			e.Version, evSet = n, true
		case "ep":
			id, err := parseHex32EitherCase(tag[1])
			if err != nil {
				return Edition{}, ErrEditionTag
			}
			e.Prev = &id
		case "vac":
			vac, ok := parseVacLenient(tag)
			if !ok {
				continue // a malformed citation reads as absent
			}
			e.Vac = &vac
		case "eh":
			if tag[1] != "2" {
				return Edition{}, ErrEditionTag
			}
			e.Marked = true
		case "eb":
			id, err := parseHex32EitherCase(tag[1])
			if err != nil {
				return Edition{}, ErrEditionTag
			}
			e.Eb = &id
		}
	}
	if !vskSet || !eidSet || !evSet {
		return Edition{}, ErrEditionTag
	}
	if e.Marked && e.Eb == nil {
		return Edition{}, ErrEditionTag
	}
	if !e.Marked {
		e.Eb = nil // an eb without an eh is ignored
	}
	return e, nil
}

// parseHex32EitherCase reads an edition tag's id or hash in either case
// (CORD-04 §1: written lowercase, read in either case).
func parseHex32EitherCase(s string) ([32]byte, error) {
	var out [32]byte
	if len(s) != 64 {
		return out, fmt.Errorf("community: %q is not 64-char hex", s)
	}
	b, err := hex.DecodeString(s)
	if err != nil {
		return out, fmt.Errorf("community: invalid hex: %w", err)
	}
	copy(out[:], b)
	return out, nil
}

// parseVacLenient reads the authority citation. A vac with fewer than four
// values, an id or hash that isn't 64 hex digits, or a version that isn't
// canonical decimal reads as absent (CORD-04 §1): the edition it rides on
// survives, uncited, and parks like an unsynced one instead of being
// dropped for a tag a forger wrote.
func parseVacLenient(tag nostr.Tag) (Vac, bool) {
	if len(tag) != 4 {
		return Vac{}, false
	}
	eid, err := parseHex32EitherCase(tag[1])
	if err != nil {
		return Vac{}, false
	}
	version, err := wire.ParseTagNumber(tag[2])
	if err != nil {
		return Vac{}, false
	}
	hash, err := parseHex32EitherCase(tag[3])
	if err != nil {
		return Vac{}, false
	}
	return Vac{GrantEID: eid, Version: version, Hash: hash}, true
}

func (v Vac) Tag() nostr.Tag {
	return nostr.Tag{"vac", hex32(v.GrantEID), wire.TagNumber(v.Version), hex32(v.Hash)}
}

func parseHex32(s string) ([32]byte, error) {
	var out [32]byte
	if len(s) != 64 || strings.ToLower(s) != s {
		return out, fmt.Errorf("community: %q is not 64-char lowercase hex", s)
	}
	b, err := hex.DecodeString(s)
	if err != nil {
		return out, fmt.Errorf("community: invalid hex: %w", err)
	}
	copy(out[:], b)
	return out, nil
}

func hex32(id [32]byte) string { return hex.EncodeToString(id[:]) }
