package rpc

import (
	"context"
	"strings"

	pb "github.com/nosuta/concord-go/gui/pb"
)

// AppServer implements AppRPCHandler. It only forwards to the process-level
// wiring in entrypoint.go; it owns no protocol logic.
type AppServer struct{}

// Initialize records the relay set on first run, brings persisted accounts
// online, and restores their sessions.
func (s *AppServer) Initialize(ctx context.Context, req *pb.InitializeRequest) (*pb.InitializeResponse, error) {
	accounts, active, settings, err := state.initialize(ctx, req.Relays)
	if err != nil {
		return nil, err
	}
	return &pb.InitializeResponse{
		Accounts:            accounts,
		ActiveAccount:       active,
		Settings:            settingsProto(settings),
		ReadMarkers:         readMarkersProto(state.readMarkersSnapshot()),
		LastView:            lastViewProto(state.getLastView()),
		ThreadSubscriptions: threadSubsProto(state.threadSubsSnapshot()),
	}, nil
}

// SetReadMarker advances the persisted last-read timestamp for one channel.
func (s *AppServer) SetReadMarker(ctx context.Context, req *pb.SetReadMarkerRequest) (*pb.SetReadMarkerResponse, error) {
	if err := state.setReadMarker(ctx, req.Community, req.Channel, req.At); err != nil {
		return nil, err
	}
	return &pb.SetReadMarkerResponse{}, nil
}

// SubscribeThread follows a thread and persists its breadcrumb.
func (s *AppServer) SubscribeThread(ctx context.Context, req *pb.SubscribeThreadRequest) (*pb.SubscribeThreadResponse, error) {
	sub := req.GetSubscription()
	err := state.subscribeThread(ctx, threadSubscription{
		Community:  sub.GetCommunity(),
		Channel:    sub.GetChannel(),
		Root:       sub.GetRoot(),
		RootAuthor: sub.GetRootAuthor(),
		Title:      sub.GetTitle(),
		RootAt:     sub.GetRootAt(),
		ReadAt:     sub.GetReadAt(),
	})
	if err != nil {
		return nil, err
	}
	return &pb.SubscribeThreadResponse{Subscription: sub}, nil
}

// UnsubscribeThread stops following a thread and forgets its read marker.
func (s *AppServer) UnsubscribeThread(ctx context.Context, req *pb.UnsubscribeThreadRequest) (*pb.UnsubscribeThreadResponse, error) {
	if err := state.unsubscribeThread(ctx, req.Community, req.Channel, req.Root); err != nil {
		return nil, err
	}
	return &pb.UnsubscribeThreadResponse{}, nil
}

// SetThreadReadMarker advances the persisted last-read timestamp for one
// followed thread.
func (s *AppServer) SetThreadReadMarker(ctx context.Context, req *pb.SetThreadReadMarkerRequest) (*pb.SetThreadReadMarkerResponse, error) {
	if err := state.setThreadReadMarker(ctx, req.Community, req.Channel, req.Root, req.At); err != nil {
		return nil, err
	}
	return &pb.SetThreadReadMarkerResponse{}, nil
}

// GetSettings returns the persisted settings. It waits for any in-flight
// relay-list reconciliation first, so the Settings screen shows the account's
// adopted NIP-65/NIP-17 sets instead of the bootstrap defaults (a save on those
// defaults would publish them over the real lists).
func (s *AppServer) GetSettings(ctx context.Context, _ *pb.GetSettingsRequest) (*pb.GetSettingsResponse, error) {
	state.waitRelayListSync(ctx)
	return &pb.GetSettingsResponse{Settings: settingsProto(state.getSettings())}, nil
}

// GetLastView returns the persisted last-opened community/channel.
func (s *AppServer) GetLastView(_ context.Context, _ *pb.GetLastViewRequest) (*pb.GetLastViewResponse, error) {
	return &pb.GetLastViewResponse{LastView: lastViewProto(state.getLastView())}, nil
}

// SetLastView records the community/channel the user now has open.
func (s *AppServer) SetLastView(ctx context.Context, req *pb.SetLastViewRequest) (*pb.SetLastViewResponse, error) {
	if err := state.setLastView(ctx, req.GetLastView().GetCommunity(), req.GetLastView().GetChannel()); err != nil {
		return nil, err
	}
	return &pb.SetLastViewResponse{}, nil
}

// SetSettings persists settings and rebuilds the engine when relays change.
func (s *AppServer) SetSettings(ctx context.Context, req *pb.SetSettingsRequest) (*pb.SetSettingsResponse, error) {
	settings, err := state.setSettings(ctx, settingsData{
		Relays:         req.GetSettings().GetRelays(),
		InboxRelays:    req.GetSettings().GetInboxRelays(),
		DmRelays:       req.GetSettings().GetDmRelays(),
		Theme:          req.GetSettings().GetTheme(),
		Locale:         req.GetSettings().GetLocale(),
		Broker:         req.GetSettings().GetBroker(),
		BlossomServers: req.GetSettings().GetBlossomServers(),
		InviteLinkBase: req.GetSettings().GetInviteLinkBase(),
	})
	if err != nil {
		return nil, err
	}
	return &pb.SetSettingsResponse{Settings: settingsProto(settings)}, nil
}

func settingsProto(settings settingsData) *pb.Settings {
	return &pb.Settings{
		Relays:         append([]string(nil), settings.Relays...),
		InboxRelays:    append([]string(nil), settings.InboxRelays...),
		DmRelays:       append([]string(nil), settings.DmRelays...),
		Theme:          settings.Theme,
		Locale:         settings.Locale,
		Broker:         settings.Broker,
		BlossomServers: append([]string(nil), settings.BlossomServers...),
		InviteLinkBase: settings.InviteLinkBase,
	}
}

func lastViewProto(view lastViewData) *pb.LastView {
	return &pb.LastView{Community: view.Community, Channel: view.Channel}
}

// readMarkersProto splits the "community/channel" keyed map back into the
// proto list form.
func readMarkersProto(markers map[string]uint64) []*pb.ReadMarker {
	out := make([]*pb.ReadMarker, 0, len(markers))
	for key, at := range markers {
		community, channel, ok := strings.Cut(key, "/")
		if !ok {
			continue
		}
		out = append(out, &pb.ReadMarker{Community: community, Channel: channel, At: at})
	}
	return out
}

// threadSubsProto renders the followed-thread set (keyed by
// community/channel/root) as the proto list form.
func threadSubsProto(subs map[string]threadSubscription) []*pb.ThreadSubscription {
	out := make([]*pb.ThreadSubscription, 0, len(subs))
	for _, sub := range subs {
		out = append(out, &pb.ThreadSubscription{
			Community:  sub.Community,
			Channel:    sub.Channel,
			Root:       sub.Root,
			RootAuthor: sub.RootAuthor,
			Title:      sub.Title,
			RootAt:     sub.RootAt,
			ReadAt:     sub.ReadAt,
		})
	}
	return out
}
