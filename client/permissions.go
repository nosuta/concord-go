package client

import "github.com/nosuta/nostr"

// EffectivePermissions returns the member's server-wide permission bits from
// the folded Roster (CORD-04 §3). On Roles v2 this includes @everyone and the
// member's standing Roles; the owner holds every bit. Frontends use it to
// present only the actions the engine will actually authorize. The engine
// still re-checks every write, so this is a UI affordance, not a security
// boundary.
func (s *Session) EffectivePermissions(member nostr.PubKey) (permissions uint64, owner bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if member == s.access.Identity.Owner {
		return ^uint64(0), true
	}
	_, permissions = s.state.Roster.Rank(member)
	return permissions, false
}
