package client

import (
	"bytes"
	"encoding/hex"
	"sort"
	"strconv"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/nostr"
)

// keyWarning is the session-local record of members who could view a private
// Channel before a permission change and cannot now. The epoch pins it to the
// key that was in force: a later rotation resolves the warning.
type keyWarning struct {
	epoch   uint64
	members []nostr.PubKey
}

// KeyRotationSuggestion reports a private Channel whose current key may still
// be held by members who lost VIEW_CHANNEL. A permission change cannot take a
// key back, so only RotateChannelKey closes the gap.
//
// Suggestions are session-local and in memory: they are recorded while
// role/grant, ACL, ban, kick and leave changes are folded, but a restart starts
// empty even if the key is still current.
type KeyRotationSuggestion struct {
	Channel [32]byte
	Name    string
	// Epoch is the Channel key epoch the lost members may hold.
	Epoch uint64
	// Members are the current accounts that lost view and are no longer
	// entitled. Members who regained access are dropped.
	Members []nostr.PubKey
}

// KeyRotationSuggestions returns the pending warnings, dropping ones a later
// rotation or a regained permission has already resolved. Callers are expected
// to show them to staff next to a RotateChannelKey action.
func (s *Session) KeyRotationSuggestions() []KeyRotationSuggestion {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state == nil {
		return nil
	}
	var out []KeyRotationSuggestion
	for id, warn := range s.keyWarnings {
		ch, ok := s.channels[id]
		if !ok || !ch.Private || ch.Key == nil || ch.Epoch != warn.epoch {
			delete(s.keyWarnings, id)
			continue
		}
		kept := warn.members[:0]
		for _, member := range warn.members {
			if !s.canViewLocked(member, id) {
				kept = append(kept, member)
			}
		}
		warn.members = kept
		if len(kept) == 0 {
			delete(s.keyWarnings, id)
			continue
		}
		members := append([]nostr.PubKey(nil), kept...)
		sort.Slice(members, func(i, j int) bool { return members[i].Hex() < members[j].Hex() })
		out = append(out, KeyRotationSuggestion{
			Channel: id,
			Name:    s.channelNameLocked(id),
			Epoch:   ch.Epoch,
			Members: members,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return bytes.Compare(out[i].Channel[:], out[j].Channel[:]) < 0
	})
	return out
}

// editionViewsLocked captures the members and channels whose VIEW_CHANNEL a
// control edition may change, before it is folded. It reads the edition tags
// and content directly: the edition has already passed verification, so the
// values are authenticated, and a decode failure only skips the warning.
// Callers hold s.mu.
func (s *Session) editionViewsLocked(rumor nostr.Event) map[nostr.PubKey]map[[32]byte]bool {
	vsk, ok := editionTagNumber(rumor, "vsk")
	if !ok {
		return nil
	}
	switch community.VSK(vsk) {
	case community.VSKGrant:
		grant, err := community.DecodeGrant([]byte(rumor.Content))
		if err != nil {
			return nil
		}
		return s.captureViewsLocked([]nostr.PubKey{grant.Member})
	case community.VSKBanlist:
		list, err := community.DecodeBanlist([]byte(rumor.Content))
		if err != nil {
			return nil
		}
		return s.captureViewsLocked(list.Members)
	case community.VSKACL:
		acl, err := community.DecodeACL([]byte(rumor.Content))
		if err != nil {
			return nil
		}
		return s.captureChannelViewsLocked(s.aclMembersLocked(acl), s.channelsInScopeLocked(acl.Scope))
	case community.VSKRole, community.VSKRoleV2:
		roleID, ok := editionTagID(rumor, "eid")
		if !ok {
			return nil
		}
		if roleID == community.EveryoneLocator(s.communityID) {
			return s.captureViewsLocked(s.state.Guest.Memberlist())
		}
		return s.captureViewsLocked(s.roleHoldersLocked(roleID))
	case community.VSKSync:
		sync, err := community.DecodeSync([]byte(rumor.Content))
		if err != nil {
			return nil
		}
		var channels []community.Channel
		if held, ok := s.channels[sync.Channel]; ok && held.Private && held.Key != nil {
			channels = []community.Channel{held}
		}
		return s.captureChannelViewsLocked(s.state.Guest.Memberlist(), channels)
	default:
		return nil
	}
}

// guestbookViewsLocked captures a member a Guestbook rumor may remove. A Kick
// names its target; a Leave names its author. Callers hold s.mu.
func (s *Session) guestbookViewsLocked(rumor nostr.Event) map[nostr.PubKey]map[[32]byte]bool {
	switch {
	case rumor.Kind == community.KindKick:
		if target, ok := community.KickTarget(rumor); ok {
			return s.captureViewsLocked([]nostr.PubKey{target})
		}
	case rumor.Kind == community.KindJoinLeave && rumor.Content == "leave":
		return s.captureViewsLocked([]nostr.PubKey{rumor.PubKey})
	}
	return nil
}

// aclMembersLocked returns the members an overwrite targets: the named member,
// the holders of the named Role, or everyone. Callers hold s.mu.
func (s *Session) aclMembersLocked(acl community.ACL) []nostr.PubKey {
	switch acl.Kind {
	case community.ACLMember:
		return []nostr.PubKey{nostr.PubKey(acl.TargetID)}
	case community.ACLRole:
		return s.roleHoldersLocked(acl.TargetID)
	case community.ACLEveryone:
		return s.state.Guest.Memberlist()
	}
	return nil
}

// roleHoldersLocked lists the present members holding roleID. Callers hold
// s.mu.
func (s *Session) roleHoldersLocked(roleID [32]byte) []nostr.PubKey {
	var out []nostr.PubKey
	for _, member := range s.state.Guest.Memberlist() {
		for _, held := range s.state.Roster.MemberRoles(member) {
			if held.RoleID == roleID {
				out = append(out, member)
				break
			}
		}
	}
	return out
}

// editionTagNumber reads one numeric edition tag. Callers hold s.mu.
func editionTagNumber(rumor nostr.Event, name string) (int, bool) {
	for _, tag := range rumor.Tags {
		if len(tag) >= 2 && tag[0] == name {
			n, err := strconv.Atoi(tag[1])
			if err != nil {
				return 0, false
			}
			return n, true
		}
	}
	return 0, false
}

// editionTagID reads one 32-byte hex edition tag. Callers hold s.mu.
func editionTagID(rumor nostr.Event, name string) ([32]byte, bool) {
	for _, tag := range rumor.Tags {
		if len(tag) < 2 || tag[0] != name {
			continue
		}
		raw, err := hex.DecodeString(tag[1])
		if err != nil || len(raw) != 32 {
			return [32]byte{}, false
		}
		var id [32]byte
		copy(id[:], raw)
		return id, true
	}
	return [32]byte{}, false
}

// captureViewsLocked records whether each member may view each held private
// Channel, immediately before a permission change. Callers hold s.mu.
func (s *Session) captureViewsLocked(members []nostr.PubKey) map[nostr.PubKey]map[[32]byte]bool {
	channels := make([]community.Channel, 0, len(s.channels))
	for _, ch := range s.channels {
		if ch.Private && ch.Key != nil {
			channels = append(channels, ch)
		}
	}
	return s.captureChannelViewsLocked(members, channels)
}

// captureChannelViewsLocked is captureViewsLocked narrowed to channels, so an
// edit whose effect can only land in one scope does not walk every channel.
// Callers hold s.mu.
func (s *Session) captureChannelViewsLocked(members []nostr.PubKey, channels []community.Channel) map[nostr.PubKey]map[[32]byte]bool {
	out := make(map[nostr.PubKey]map[[32]byte]bool, len(members))
	for _, member := range members {
		views := make(map[[32]byte]bool, len(channels))
		for _, ch := range channels {
			views[ch.ID] = s.canViewLocked(member, ch.ID)
		}
		out[member] = views
	}
	return out
}

// channelsInScopeLocked returns the held private Channels whose effective
// permission scope (their own id, or the Category they sync to) is scope.
// Callers hold s.mu.
func (s *Session) channelsInScopeLocked(scope [32]byte) []community.Channel {
	var out []community.Channel
	for id, ch := range s.channels {
		if !ch.Private || ch.Key == nil {
			continue
		}
		effective := id
		if sync, ok := s.state.Syncs[id]; ok && sync.SyncTo != nil {
			effective = *sync.SyncTo
		}
		if effective == scope {
			out = append(out, ch)
		}
	}
	return out
}

// noteLostViewsLocked turns a captureViewsLocked snapshot into warnings: every
// Channel a member could view before and cannot now is one the member may
// still read with its old key. Callers hold s.mu.
func (s *Session) noteLostViewsLocked(before map[nostr.PubKey]map[[32]byte]bool) {
	if len(before) == 0 {
		return
	}
	for member, views := range before {
		for id, could := range views {
			if !could || s.canViewLocked(member, id) {
				continue
			}
			ch, ok := s.channels[id]
			if !ok || !ch.Private || ch.Key == nil {
				continue
			}
			warn := s.keyWarnings[id]
			if warn == nil || warn.epoch != ch.Epoch {
				warn = &keyWarning{epoch: ch.Epoch}
				s.keyWarnings[id] = warn
			}
			if !containsPubKey(warn.members, member) {
				warn.members = append(warn.members, member)
			}
		}
	}
}

// canViewLocked applies the same standing a key delivery would: the owner
// always sees, a non-member never does, and everyone else follows the folded
// Roles/ACL rules. Callers hold s.mu.
func (s *Session) canViewLocked(member nostr.PubKey, channelID [32]byte) bool {
	if member == s.access.Identity.Owner {
		return true
	}
	state, ok := s.state.Guest.State(member)
	if !ok || !state.Present {
		return false
	}
	return s.state.WouldViewPrivate(member, channelID)
}
