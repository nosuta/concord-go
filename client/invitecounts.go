package client

import (
	"sort"

	"github.com/nosuta/nostr"
)

// InviteJoinCount is the number of members whose Join echoed one invite
// attribution (CORD-05 §1). Members counts those still present; Total also
// counts members who have since left or been kicked (cumulative).
type InviteJoinCount struct {
	Creator nostr.PubKey
	Label   string
	Members int
	Total   int
}

// InviteJoinCounts tallies the memberlist by the invite attribution its Join
// carried. The Join tag names the link's creator and label, never its token, so
// two links of one creator that share a label count together (CORD-05 §1).
// Total is cumulative: a Leave or Kick keeps the last attribution, so a link
// that brought members who later left still shows what it brought in. The
// attribution is self-reported and advisory, never a security claim.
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
	counts := map[key]InviteJoinCount{}
	for _, attribution := range s.state.Guest.InviteAttributionsEver() {
		k := key{attribution.Creator, attribution.Label}
		count := counts[k]
		count.Creator, count.Label = k.creator, k.label
		count.Total++
		counts[k] = count
	}
	for _, attribution := range s.state.Guest.InviteAttributions() {
		k := key{attribution.Creator, attribution.Label}
		count := counts[k]
		count.Creator, count.Label = k.creator, k.label
		count.Members++
		counts[k] = count
	}
	out := make([]InviteJoinCount, 0, len(counts))
	for _, count := range counts {
		out = append(out, count)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Total != out[j].Total {
			return out[i].Total > out[j].Total
		}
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
