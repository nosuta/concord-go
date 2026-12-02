package client

import (
	"context"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/nostr"
)

// RoleMentionsByID resolves the role pings in one stored chat message for this
// session's account (CORD-04 §8). The strict rules — text binding, standing
// Role, membership, mentionability and the author's standing — are applied by
// the fold, not by the caller, so a frontend cannot manufacture a ping.
func (s *Session) RoleMentionsByID(ctx context.Context, channelID [32]byte, id nostr.ID) ([]community.RoleMention, error) {
	rumor, found, err := s.findRumorByID(ctx, channelID, id)
	if err != nil || !found {
		return nil, err
	}
	return s.RoleMentions(rumor, s.account), nil
}
