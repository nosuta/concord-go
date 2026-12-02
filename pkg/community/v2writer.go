package community

import (
	"errors"
	"fmt"

	"github.com/nosuta/nostr"
)

// rankAlphabet is CORD-04 §3's rank-key alphabet, in byte order. Keys are
// compared byte by byte, so this ordering is both the authority order and
// the insertion space.
const rankAlphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

var ErrRankSpace = errors.New("community: no rank key left between the neighbours")

// BetweenRank returns a rank key strictly after a and strictly before b
// (empty bounds mean "below all" / "above all"). A key never ends in "0",
// so appending "0"*k + a non-zero character finds a key in any gap: the
// first non-zero byte after a shared prefix decides the comparison.
//
// The first carry uses "V", the legacy-migration rank key from CORD-04 §2.
func BetweenRank(a, b string) (string, error) {
	if a != "" && b != "" && a >= b {
		return "", ErrRankSpace
	}
	if a == "" && b == "" {
		return "V", nil
	}
	if a == "" {
		for ch := rankAlphabet[1]; ch <= rankAlphabet[len(rankAlphabet)-1]; ch++ {
			cand := string(ch)
			if cand < b {
				return cand, nil
			}
		}
	} else if b == "" {
		// Above a: the migration convention is one alphabet digit up
		// ("V", "W", "X", ...); appending "1" is the fallback when a
		// already ends at the top of the alphabet.
		idx := indexByte(rankAlphabet, a[len(a)-1])
		if idx >= 0 && idx+1 < len(rankAlphabet) {
			cand := a[:len(a)-1] + string(rankAlphabet[idx+1])
			if cand > a && ValidRankKey(cand) {
				return cand, nil
			}
		}
		if len(a) < 32 {
			return a + "1", nil
		}
	} else {
		for zeros := 0; zeros+len(a)+1 <= 32; zeros++ {
			for i := 1; i < len(rankAlphabet); i++ {
				cand := a
				for z := 0; z < zeros; z++ {
					cand += "0"
				}
				cand += string(rankAlphabet[i])
				if cand < b {
					return cand, nil
				}
			}
		}
	}
	// The lower bound is the longest key; descending needs an interior
	// character change. Walk b's bytes looking for room below it.
	for i := 0; i < len(b); i++ {
		idx := indexByte(rankAlphabet, b[i])
		if idx > 1 {
			cand := b[:i] + string(rankAlphabet[idx-1]) + "1"
			if (a == "" || cand > a) && ValidRankKey(cand) {
				return cand, nil
			}
		}
	}
	return "", ErrRankSpace
}

func indexByte(s string, b byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == b {
			return i
		}
	}
	return -1
}

// RoleV2Rumor assembles a marked vsk 13 Role edition (CORD-04 §2/§1).
func RoleV2Rumor(actor nostr.PubKey, role RoleV2, version uint64, prev *[32]byte, vac *Vac, eb [32]byte, createdAt nostr.Timestamp) (nostr.Event, error) {
	content, err := EncodeRoleV2(role)
	if err != nil {
		return nostr.Event{}, err
	}
	return EditionRumorMarked(actor, VSKRoleV2, role.RoleID, version, prev, content, vac, eb, createdAt)
}

// CategoryRumor assembles the marked vsk 15 edition that creates, renames,
// reorders or deletes a sidebar Category (CORD-03 §4). Marked is mandatory:
// vsk 13..18 are marked in every Community, Roles v2 or not.
func CategoryRumor(actor nostr.PubKey, cat Category, version uint64, prev *[32]byte, vac *Vac, eb [32]byte, createdAt nostr.Timestamp) (nostr.Event, error) {
	content, err := EncodeCategory(cat)
	if err != nil {
		return nostr.Event{}, err
	}
	return EditionRumorMarked(actor, VSKCategory, cat.CategoryID, version, prev, content, vac, eb, createdAt)
}

// EveryoneRumor assembles a marked @everyone edition. Its publication
// activates Roles v2; the legacy Channel list must be the Channels that
// stood at the switch (CORD-04 §2).
func EveryoneRumor(actor nostr.PubKey, communityID [32]byte, everyone Everyone, version uint64, prev *[32]byte, vac *Vac, createdAt nostr.Timestamp) (nostr.Event, error) {
	content, err := EncodeEveryone(everyone)
	if err != nil {
		return nostr.Event{}, err
	}
	return EditionRumorMarked(actor, VSKRoleV2, EveryoneLocator(communityID), version, prev, content, vac, EditionBinding(communityID), createdAt)
}

// TenureRumor assembles the marked vsk 16 edition a reduction writes before
// (and in the same action as) the strip, ban or Role edit that lowers a
// member's authority (CORD-04 §9). The sealer is the actor: the coordinate
// binds member and sealer so nobody else can replace the entry.
func TenureRumor(actor nostr.PubKey, communityID [32]byte, member nostr.PubKey, standing SealedStanding, version uint64, prev *[32]byte, vac *Vac, createdAt nostr.Timestamp) (nostr.Event, error) {
	content, err := EncodeTenure(Tenure{Member: member, Sealed: []SealedStanding{standing}})
	if err != nil {
		return nostr.Event{}, err
	}
	eid := TenureLocator(communityID, member, actor)
	return EditionRumorMarked(actor, VSKTenure, eid, version, prev, content, vac, EditionBinding(communityID), createdAt)
}

// MigrationRoles carries legacy vsk 1 Roles into vsk 13 in the same order
// (CORD-04 §2): keyed "V", "W", "X"..., Roles at one legacy position share a
// key and stay peers, a carried Role holding any management bit sets
// display, and a channel-scoped Role becomes unscoped (the overwrite that
// keeps its viewers in is the next tranche's work).
func MigrationRoles(legacy []Role) []RoleV2 {
	out := make([]RoleV2, 0, len(legacy))
	key := "V"
	lastPos := uint32(0)
	for _, r := range legacy {
		if len(out) > 0 && r.Position != lastPos {
			next, err := BetweenRank(key, "")
			if err != nil {
				next = key + "1"
			}
			key = next
		}
		lastPos = r.Position
		out = append(out, RoleV2{
			RoleID: r.RoleID, Name: r.Name, Rank: key,
			Permissions: r.Permissions, Color: r.Color,
			Display: r.Permissions&StaffBits != 0,
		})
	}
	return out
}

// MigrationEveryone builds the switching @everyone content from the
// Community's standing Channels (CORD-02 §1, CORD-04 §2/§3).
func MigrationEveryone(channels [][32]byte) Everyone {
	if len(channels) > 256 {
		channels = channels[:256]
	}
	ids := append([][32]byte(nil), channels...)
	sortByte32(ids)
	return Everyone{Permissions: EveryoneDefaultPerms, Legacy: ids}
}

func sortByte32(ids [][32]byte) {
	for i := 1; i < len(ids); i++ {
		for j := i; j > 0 && compare32(ids[j], ids[j-1]) < 0; j-- {
			ids[j], ids[j-1] = ids[j-1], ids[j]
		}
	}
}

func compare32(a, b [32]byte) int {
	for i := range a {
		if a[i] != b[i] {
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}

// LegacyRankKeys is the frozen migration sequence from CORD-04 §2:
// "V", "W", "X", ... one key per distinct legacy position.
func LegacyRankKeys(positions int) ([]string, error) {
	out := make([]string, 0, positions)
	key := "V"
	for i := 0; i < positions; i++ {
		if i > 0 {
			next, err := BetweenRank(key, "")
			if err != nil {
				return nil, fmt.Errorf("%w: position %d", err, i)
			}
			key = next
		}
		out = append(out, key)
	}
	return out, nil
}
