package community

import "github.com/nosuta/nostr"

// ChannelPermissions resolves a member's effective permissions in a Channel
// (CORD-04 §8). The owner holds everything; everyone else starts from their
// server-wide bits (@everyone ∪ standing Roles), then channel overwrites are
// applied in Discord's order: @everyone, Roles, the member. A private
// Channel loses VIEW_CHANNEL after the @everyone step, so no overwrite a
// manager can clear is all that keeps it private. Losing VIEW_CHANNEL clears
// only the channel-decided bits; server bits (staff, nicknames, …) survive.
//
// When a Channel syncs to a Category (vsk 17), that Category's overwrites
// replace the Channel's own. A deleted Category's ACLs still apply.
func (s *State) ChannelPermissions(member nostr.PubKey, channelID [32]byte) uint64 {
	return s.channelPermissions(member, channelID, false)
}

// WouldViewPrivate resolves the same rules with the Channel forced private,
// so a converter can choose the members who receive its first key
// (CORD-03 §2). The creator remains entitled through their MANAGE_CHANNELS
// bit, which the caller accounts for separately.
func (s *State) WouldViewPrivate(member nostr.PubKey, channelID [32]byte) bool {
	return s.channelPermissions(member, channelID, true)&PermViewChannel != 0
}

func (s *State) channelPermissions(member nostr.PubKey, channelID [32]byte, forcePrivate bool) uint64 {
	if member == s.Access.Identity.Owner {
		return ^uint64(0)
	}
	if s.Bans.Banned(member) {
		return 0
	}
	_, server := s.Roster.Rank(member)

	scope := channelID
	if sync, ok := s.Syncs[channelID]; ok && sync.SyncTo != nil {
		scope = *sync.SyncTo
	}
	var everyoneAllow, everyoneDeny, roleAllow, roleDeny, memberAllow, memberDeny uint64
	heldRoles := map[[32]byte]bool{}
	for _, role := range s.Roster.MemberRoles(member) {
		heldRoles[role.RoleID] = true
	}
	for _, acl := range s.ACLs {
		if acl.Scope != scope {
			continue
		}
		switch acl.Kind {
		case ACLEveryone:
			everyoneAllow |= acl.Allow
			everyoneDeny |= acl.Deny
		case ACLRole:
			if heldRoles[acl.TargetID] {
				roleAllow |= acl.Allow
				roleDeny |= acl.Deny
			}
		case ACLMember:
			if acl.TargetID == [32]byte(member) {
				memberAllow |= acl.Allow
				memberDeny |= acl.Deny
			}
		}
	}

	p := server
	p = (p &^ everyoneDeny) | everyoneAllow
	if ch, ok := s.Channel[channelID]; ok && (ch.Private || forcePrivate) {
		p &^= PermViewChannel
	}
	p = (p &^ roleDeny) | roleAllow
	// The sealed creator's VIEW_CHANNEL exception (CORD-04 §8) needs the
	// Private Channel seal, which R4 adds; until then it is absent.
	p = (p &^ memberDeny) | memberAllow
	if p&PermViewChannel == 0 {
		p &^= OverwriteMask // P = ∅ for channel-decided bits only
	}

	// Non-channel bits always come from the server-wide standing.
	return (server &^ OverwriteMask) | (p & OverwriteMask)
}

// CanReviewJoinRequests reports whether member is authorized to review CORD-09
// Join Requests and publish Join Decisions: the owner always is, and a member
// whose standing Roles carry CREATE_INVITE is (CORD-09 §4). The authority is
// evaluated against the folded Roster as it stands, with no grandfathering; a
// banned member is not authorized.
func (s *State) CanReviewJoinRequests(member nostr.PubKey) bool {
	if member == s.Access.Identity.Owner {
		return true
	}
	if s.Bans.Banned(member) {
		return false
	}
	_, perms := s.Roster.Rank(member)
	return perms&PermCreateInvite == PermCreateInvite
}

// CanInChannel reports whether a member holds all the given bits in a
// Channel (CORD-04 §8).
func (s *State) CanInChannel(member nostr.PubKey, channelID [32]byte, bits uint64) bool {
	perms := s.ChannelPermissions(member, channelID)
	return perms&bits == bits
}
