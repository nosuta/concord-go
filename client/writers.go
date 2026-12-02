package client

import "github.com/nosuta/concord-go/pkg/community"

// Writers returns the folded Writers ledger for a channel (CORD-03 §1). It is
// a read-only view for frontends: entries are immutable after a fold, and the
// engine re-checks every write against the same ledger.
func (s *Session) Writers(channelID [32]byte) (community.WritersLedger, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ledger, ok := s.state.Writers[channelID]
	return ledger, ok
}
