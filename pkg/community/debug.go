package community

import "github.com/nosuta/nostr"

// StateDebugStats reports the state-plane data a State retains. It exists for
// Web heap investigations: the fold keeps accepted edition history, and the
// same JSON lives both in Edition.Content and Edition.Rumor.Content.
type StateDebugStats struct {
	Channels           int
	Members            int
	FoldEntities       int
	FoldEditions       int
	FoldContentBytes   int
	FoldRumorBytes     int
	FoldTagBytes       int
	GuestStates        int
	GuestGrantChains   int
	GuestGrantEditions int
	GuestContentBytes  int
	GuestRumorBytes    int
	GuestTagBytes      int
}

// DebugStats snapshots the state's retained edition data. It is a diagnostic,
// not a hot path.
func (s *State) DebugStats() StateDebugStats {
	stats := StateDebugStats{
		Channels: len(s.Channel),
		Members:  len(s.Roster.GrantedMembers()),
	}
	for _, chain := range s.Fold.entities {
		stats.FoldEntities++
		stats.FoldEditions += len(chain)
		for _, entry := range chain {
			stats.FoldContentBytes += len(entry.edition.Content)
			stats.FoldRumorBytes += len(entry.edition.Rumor.Content)
			stats.FoldTagBytes += eventTagBytes(entry.edition.Rumor)
		}
	}
	for _, chain := range s.Guest.grantChains {
		stats.GuestGrantChains++
		stats.GuestGrantEditions += len(chain)
		for _, entry := range chain {
			stats.GuestContentBytes += len(entry.edition.Content)
			stats.GuestRumorBytes += len(entry.edition.Rumor.Content)
			stats.GuestTagBytes += eventTagBytes(entry.edition.Rumor)
		}
	}
	stats.GuestStates = len(s.Guest.states)
	return stats
}

func eventTagBytes(ev nostr.Event) int {
	n := 0
	for _, tag := range ev.Tags {
		for _, field := range tag {
			n += len(field)
		}
	}
	return n
}
