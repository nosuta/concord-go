package client

import "github.com/nosuta/nostr"

// TimeoutOf returns the member's live CORD-04 §8 Timeout: the unix second it
// ends and whether it still stands. A lifted or elapsed window reads inactive.
func (s *Session) TimeoutOf(member nostr.PubKey) (until uint64, active bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Guest.TimeoutOf(member)
}

// Nickname returns the community nickname currently shown for a member
// (CORD-04 §10), or "" when none stands.
func (s *Session) Nickname(member nostr.PubKey) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Guest.Nickname(member)
}
