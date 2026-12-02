package rpc

import (
	"context"
	"encoding/hex"
	"errors"
	"time"

	"github.com/nosuta/concord-go/client"
	"github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/nostr"
)

// SyncServer implements SyncRPCHandler. It exposes the engine's differential
// sync and per-session Run lifecycle; all protocol work stays in client.
type SyncServer struct{}

// defaultSyncTimeout bounds a manual sync pass so a slow relay set cannot hang
// the UI indefinitely. A full pass syncs one plane at a time, each waiting up
// to the relay EOSE window, so it is generous.
const defaultSyncTimeout = 120 * time.Second

// Sync runs one differential sync pass over a community's session and folds
// whatever it stored. It is state-only (Control/Guestbook/dissolution) by
// default: Chat is fetched per channel on demand, so a large community does not
// pay for every channel here. Set req.Full for the explicit "sync everything"
// pass, which also pulls every channel (used to recover dropped live events).
// The engine also publishes a SyncEvent on the bus.
func (s *SyncServer) Sync(ctx context.Context, req *pb.SyncRequest) (*pb.SyncResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	// Clear the drop warning as soon as the user acts. The pass below may
	// time out on a large community, and a stuck badge that ignores the tap is
	// worse than one that clears while the sync recovers what it can (GUI-26).
	if engine != nil {
		engine.Bus().ResetDropped()
	}
	timeout := defaultSyncTimeout
	if req.TimeoutSeconds > 0 {
		timeout = time.Duration(req.TimeoutSeconds) * time.Second
	}
	syncCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var result client.SyncResult
	if req.Full {
		result, err = session.Sync(syncCtx)
	} else {
		result, err = session.SyncState(syncCtx)
	}
	// A timeout returns whatever was synced so far; the pages already stored
	// are reflected on the next reload, so report a partial success rather
	// than an error the UI would surface as a failure.
	if err != nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		return nil, err
	}
	return &pb.SyncResponse{
		Stored: int32(result.Stored),
		Cursor: uint64(result.Cursor),
	}, nil
}

// Run starts a community's live subscription loop if it is not already
// running, so subsequent relay events reach the event stream.
func (s *SyncServer) Run(ctx context.Context, req *pb.RunRequest) (*pb.RunResponse, error) {
	_, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	state.mu.Lock()
	state.startRunLocked(session)
	state.mu.Unlock()
	return &pb.RunResponse{Running: true}, nil
}

// Stop cancels a community's live subscription loop, if any.
func (s *SyncServer) Stop(ctx context.Context, req *pb.StopRequest) (*pb.StopResponse, error) {
	community, err := parseHex32(req.Community)
	if err != nil {
		return nil, err
	}
	stopped, err := state.stopSessionRun(ctx, community)
	if err != nil {
		return nil, err
	}
	return &pb.StopResponse{Stopped: stopped}, nil
}

// Reconnect forgets the pool's connect-failure cooldowns and dials every relay
// the engine uses, so the offline banner's manual reconnect is as immediate as
// an app restart. The Dart side restarts the Run loops afterwards; dialing here
// (rather than only re-subscribing) is what makes a relay the pool was skipping
// reachable again.
func (s *SyncServer) Reconnect(_ context.Context, _ *pb.ReconnectRequest) (*pb.ReconnectResponse, error) {
	state.mu.Lock()
	engine := state.engine
	pool := state.pool
	configured := append([]string(nil), state.relays...)
	active := state.active
	state.mu.Unlock()

	if pool == nil {
		return &pb.ReconnectResponse{}, nil
	}
	urls := configured
	if engine != nil {
		for _, session := range engine.Sessions() {
			if session.Account() != active {
				continue
			}
			urls = append(urls, session.Relays()...)
		}
	}
	urls = normalizeRelays(urls)
	pool.ClearCooldowns()
	pool.Warm(urls)
	return &pb.ReconnectResponse{Relays: uint32(len(urls))}, nil
}

// Status reports the event-bus drop count, which communities are running, and// Status reports the event-bus drop count, which communities are running, and
// the live connection state of every relay the engine uses, so the UI can warn
// when a slow consumer missed live events or when the client is offline
// (GUI-12).
func (s *SyncServer) Status(_ context.Context, _ *pb.StatusRequest) (*pb.StatusResponse, error) {
	state.mu.Lock()
	engine := state.engine
	pool := state.pool
	running := state.runningCommunitiesLocked()
	configured := append([]string(nil), state.relays...)
	active := state.active
	state.mu.Unlock()

	response := &pb.StatusResponse{}
	if engine == nil {
		return response, nil
	}
	response.DroppedEvents = engine.Bus().Dropped()

	urls := configured
	for _, session := range engine.Sessions() {
		// The engine can hold sessions for several accounts; report only the
		// active account's communities.
		if session.Account() != active {
			continue
		}
		id := session.CommunityID()
		response.Communities = append(response.Communities, &pb.CommunityStatus{
			Community: hex.EncodeToString(id[:]),
			Running:   running[id],
		})
		urls = append(urls, session.Relays()...)
	}
	urls = normalizeRelays(urls)

	var connected map[string]bool
	if pool != nil {
		connected = pool.ConnectedRelays(urls)
	}
	// Cooling relays are skipped by the pool for a while after a connect
	// failure; report until when so the offline banner can count the wait down.
	cooldowns := relayCooldowns{store: state.store}.LoadCooldowns()
	for _, url := range urls {
		until := cooldowns[nostr.NormalizeURL(url)]
		if until == 0 {
			until = cooldowns[url]
		}
		response.Relays = append(response.Relays, &pb.RelayStatus{
			Url:           url,
			Connected:     connected[url],
			CooldownUntil: uint64(until),
		})
	}
	return response, nil
}
