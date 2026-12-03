package client

import "encoding/hex"

// SessionDebugStats is a diagnostic snapshot of one session's in-memory
// caches. It exists to investigate Web heap growth; the counts are not
// protocol data and may change between releases.
type SessionDebugStats struct {
	Community        string
	Channels         int
	ShownPosts       int
	Seen             int
	Folded           int
	HeldMessages     int
	HeldPosts        int
	Latest           int
	ChatScopes       int
	ChatPast         int
	ThreadIndex      int
	ReactionIndex    int
	ReactionIDs      int
	DeletedReactions int
	Presence         int
	Editions         int
	GroupedMembers   int
	StateEntities    int
	StateEditions    int
	StateContent     int
	StateRumor       int
	StateTags        int
	GuestStates      int
	GuestGrantChains int
	GuestEditions    int
	GuestContent     int
	GuestRumor       int
	GuestTags        int
}

// DebugStats returns per-session diagnostics for every open session.
func (c *Client) DebugStats() []SessionDebugStats {
	sessions := c.Sessions()
	out := make([]SessionDebugStats, 0, len(sessions))
	for _, session := range sessions {
		out = append(out, session.DebugStats())
	}
	return out
}

// DebugStats snapshots the session's in-memory cache sizes. It takes the
// session lock, so a caller should treat it as a diagnostic, not a hot path.
func (s *Session) DebugStats() SessionDebugStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	stats := SessionDebugStats{
		Community:        hex.EncodeToString(s.communityID[:]),
		Channels:         len(s.channels),
		ShownPosts:       len(s.shownPosts),
		Seen:             len(s.seen),
		Folded:           len(s.folded),
		HeldMessages:     len(s.heldMessages),
		HeldPosts:        len(s.heldPosts),
		Latest:           len(s.latest),
		ChatScopes:       len(s.chatScopes),
		ThreadIndex:      len(s.threadIndex),
		ReactionIndex:    len(s.reactionIndex),
		ReactionIDs:      len(s.reactionIDs),
		DeletedReactions: len(s.deletedReactions),
		Presence:         len(s.presence),
		GroupedMembers:   len(s.groupedMembers),
	}
	for _, scopes := range s.chatPast {
		stats.ChatPast += len(scopes)
	}
	for _, byEpoch := range s.editions {
		for _, events := range byEpoch {
			stats.Editions += len(events)
		}
	}
	state := s.state.DebugStats()
	stats.StateEntities = state.FoldEntities
	stats.StateEditions = state.FoldEditions
	stats.StateContent = state.FoldContentBytes
	stats.StateRumor = state.FoldRumorBytes
	stats.StateTags = state.FoldTagBytes
	stats.GuestStates = state.GuestStates
	stats.GuestGrantChains = state.GuestGrantChains
	stats.GuestEditions = state.GuestGrantEditions
	stats.GuestContent = state.GuestContentBytes
	stats.GuestRumor = state.GuestRumorBytes
	stats.GuestTags = state.GuestTagBytes
	return stats
}
