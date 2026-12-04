package client

import (
	"sort"

	"github.com/nosuta/nostr"
)

// InviteJoinCount is the number of current members whose Join echoed one
// invite attribution (CORD-05 §1).
type InviteJoinCount struct {
	Creator nostr.PubKey
	Label   string
	Members int
}

// InviteJoinCounts tallies the current memberlist by the invite attribution its
// Join carried. The Join tag names the link's creator and label, never its
// token, so two links of one creator that share a label count together
// (CORD-05 §1). Banned members and members who left are not counted.
func (s *Session) InviteJoinCounts() []InviteJoinCount {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state == nil || s.state.Guest == nil {
		return nil
	}
	type key struct {
		creator nostr.PubKey
		label   string
	}
	counts := map[key]int{}
	for _, attribution := range s.state.Guest.InviteAttributions() {
		counts[key{attribution.Creator, attribution.Label}]++
	}
	out := make([]InviteJoinCount, 0, len(counts))
	for k, members := range counts {
		out = append(out, InviteJoinCount{Creator: k.creator, Label: k.label, Members: members})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Members != out[j].Members {
			return out[i].Members > out[j].Members
		}
		if out[i].Label != out[j].Label {
			return out[i].Label < out[j].Label
		}
		return out[i].Creator.Hex() < out[j].Creator.Hex()
	})
	return out
}
