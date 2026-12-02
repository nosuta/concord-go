package community

import (
	"errors"
	"strconv"

	"github.com/nosuta/concord-go/pkg/ckdf"
	"github.com/nosuta/nostr"
)

// Permission bits are frozen by CORD-04 §3; retired bits are never reused.
const (
	PermManageRoles     uint64 = 1 << 0
	PermManageChannels  uint64 = 1 << 1
	PermManageMetadata  uint64 = 1 << 2
	PermKick            uint64 = 1 << 3
	PermBan             uint64 = 1 << 4
	PermManageMessages  uint64 = 1 << 5
	PermCreateInvite    uint64 = 1 << 6
	permRetired         uint64 = 1 << 7
	PermViewAuditLog    uint64 = 1 << 8
	PermMentionEveryone uint64 = 1 << 9
	PermPinMessages     uint64 = 1 << 11
	permReservedEmoji   uint64 = 1 << 10
	permReservedEvents  uint64 = 1 << 12

	// Channel permissions (CORD-04 §3, the November 2026 revision): bits
	// 13..26 say what a member may do *in* a Channel, and a Channel's
	// overwrites may carry them (masked by OverwriteMask).
	PermViewChannel      uint64 = 1 << 13
	PermSendMessages     uint64 = 1 << 14
	PermSendInThreads    uint64 = 1 << 15
	PermAttachFiles      uint64 = 1 << 16
	PermAddReactions     uint64 = 1 << 17
	PermReadMessageHist  uint64 = 1 << 18
	PermConnect          uint64 = 1 << 19
	PermSpeak            uint64 = 1 << 20
	PermVideo            uint64 = 1 << 21
	PermPrioritySpeaker  uint64 = 1 << 22
	PermMuteMembers      uint64 = 1 << 23
	PermDeafenMembers    uint64 = 1 << 24
	PermMoveMembers      uint64 = 1 << 25
	PermModerateMembers  uint64 = 1 << 26
	permReservedSlowmode uint64 = 1 << 27
	PermManageNicknames  uint64 = 1 << 28
	PermChangeNickname   uint64 = 1 << 29
	permReservedThreads  uint64 = 1<<30 | 1<<31
)

// OverwriteMask is the set of bits a channel overwrite may carry
// (CORD-04 §8): MANAGE_MESSAGES plus the channel permissions, bits 13 to 26.
// A reader clears every other bit of `allow` and `deny` as it parses an
// overwrite, so the staff set means the same in every Channel.
const OverwriteMask = PermManageMessages | PermViewChannel | PermSendMessages |
	PermSendInThreads | PermAttachFiles | PermAddReactions | PermReadMessageHist |
	PermConnect | PermSpeak | PermVideo | PermPrioritySpeaker | PermMuteMembers |
	PermDeafenMembers | PermMoveMembers | PermModerateMembers

// EveryoneDefaultPerms is what the switching edition's @everyone holds
// (CORD-04 §3): the chat and voice basics every member starts with. A
// Community created on Roles v2 activates with these (CORD-02 §1).
const EveryoneDefaultPerms = PermViewChannel | PermSendMessages | PermSendInThreads |
	PermAttachFiles | PermAddReactions | PermReadMessageHist | PermConnect |
	PermSpeak | PermVideo | PermChangeNickname

// StaffBits is the normative set of bits whose actions land as Control
// editions; holders of any of them (plus the owner) are staff (CORD-04 §3).
const StaffBits = PermManageRoles | PermManageChannels | PermManageMetadata |
	PermBan | PermCreateInvite | PermPinMessages

// ParsePermissions accepts the decimal string form (normative) or a legacy
// bare number, and always writes back the string (CORD-04 §3).
func ParsePermissions(v any) (uint64, error) {
	switch n := v.(type) {
	case string:
		p, err := strconv.ParseUint(n, 10, 64)
		if err != nil {
			return 0, errors.New("community: permissions is not a decimal u64")
		}
		return p, nil
	case float64:
		if n < 0 || n != float64(uint64(n)) {
			return 0, errors.New("community: permissions is not a whole number")
		}
		return uint64(n), nil
	default:
		return 0, errors.New("community: permissions must be a decimal string")
	}
}

// Role is a vsk 1 entity: a named permission bundle at a position. On
// Roles v2 the same view is projected from a vsk 13 Role: RankKey is the
// authority order (lower is higher) and Position is its ordinal among the
// current Roles for callers that still compare legacy positions.
type Role struct {
	RoleID      [32]byte
	Name        string
	Position    uint32
	Permissions uint64
	ScopeServer bool
	ScopeChan   [32]byte // valid when !ScopeServer
	Color       uint32
	// Roles v2 fields (CORD-04 §2). Empty on a legacy vsk 1 Role.
	RankKey     string
	Display     bool
	Mentionable bool
	Deleted     bool
}

// Grant is a vsk 3 entity: a member's roles, optionally carrying the staff
// write key as pairwise ciphertext (delivery, never authority).
type Grant struct {
	Member      nostr.PubKey
	RoleIDs     [][32]byte
	ControlWrap []byte
}

// grantLocator derives the Grant coordinate (CORD-02 A.6:
// concord/grant, secret = community_id, id = member_xonly).
func grantLocator(communityID [32]byte, member nostr.PubKey) [32]byte {
	return coordinateLocator("concord/grant", communityID, member)
}

// GrantLocator exposes a member's Grant coordinate so callers can index the
// folded roster (CORD-02 A.6).
func GrantLocator(communityID [32]byte, member nostr.PubKey) [32]byte {
	return grantLocator(communityID, member)
}

// banlistLocator derives the Banlist coordinate.
func banlistLocator(communityID [32]byte) [32]byte {
	return coordinateLocator("concord/banlist", communityID, [32]byte{})
}

// BanlistLocator exposes the singleton Banlist coordinate (CORD-04 §4).
func BanlistLocator(communityID [32]byte) [32]byte {
	return banlistLocator(communityID)
}

// coordinateLocator renders a non-stream coordinate as the raw 32-byte hkdf
// output (CORD-02 A.6): grant, banlist, invite-links and pin coordinates are
// entity ids, not stream addresses, so they are the label's hkdf bytes
// directly, never normalized into a secp256k1 public key. The inputs are
// fixed-width ids, so the derivation cannot fail.
func coordinateLocator(label string, secret, id [32]byte) [32]byte {
	raw, err := ckdf.Derive32(secret[:], id[:], label, nil)
	if err != nil {
		return [32]byte{}
	}
	var out [32]byte
	copy(out[:], raw)
	return out
}
