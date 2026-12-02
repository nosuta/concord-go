package client

import (
	"context"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/wire"
)

// DefaultGenesisChannel is the public channel every fresh community gets.
const DefaultGenesisChannel = "general"

// PublishGenesis writes a fresh community's first Control Plane editions: the
// vsk 0 metadata and a public channel named DefaultGenesisChannel (CORD-02 §6,
// CORD-03 §2). Other Concord clients (Armada, CORD-06 compaction heads) expect
// a genesis edition to exist, so a community created without one reads as
// uninitialized to them.
//
// The editions are published best-effort: the first relay that accepts them
// completes the call, so one unreachable or auth-demanding relay in the
// community's set cannot stall or fail a fresh community (the editions still
// reach every reachable relay).
func (s *Session) PublishGenesis(ctx context.Context, name string, at wire.Millis) (community.Channel, error) {
	if name == "" {
		name = "community"
	}
	meta := community.Metadata{
		Name:   name,
		Relays: append([]string(nil), s.relays...),
	}
	if err := s.setMetadata(ctx, meta, at, true); err != nil {
		return community.Channel{}, err
	}
	ch, err := s.createChannel(ctx, community.ChannelDefinition{Name: DefaultGenesisChannel}, at, true)
	if err != nil {
		return community.Channel{}, err
	}
	// CORD-02 §1: a client creating a Community on Roles v2 activates it
	// right after genesis, so its first @everyone lists #general. The
	// switch is owner-signed and one-way (CORD-04 §2).
	if err := s.ActivateRolesV2(ctx, at); err != nil {
		return community.Channel{}, err
	}
	return ch, nil
}
