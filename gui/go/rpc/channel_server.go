package rpc

import (
	"context"
	"encoding/hex"
	"encoding/json"

	"github.com/nosuta/concord-go/client"
	"github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// ChannelServer implements ChannelRPCHandler. Each method maps one session
// operation; no protocol logic lives here.
type ChannelServer struct{}

// Open returns everything a channel timeline needs for its first paint in one
// round-trip (RPC_TODO R3): the newest message page plus the channel's thread
// rows, reaction tallies, pins and roles. It replicates History's open side
// effects (start the live run and kick the channel catch-up) so the caller gets
// the same freshness as the granular calls, which remain for incremental
// refresh.
func (s *ChannelServer) Open(ctx context.Context, req *pb.OpenChannelRequest) (*pb.OpenChannelResponse, error) {
	_, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	state.startSessionRun(session)
	session.SyncChannelAsync(ctx, channelID, channelHistorySyncTimeout)

	messages, more, err := session.HistoryBefore(ctx, channelID, client.HistoryCursor{}, int(req.Limit))
	if err != nil {
		return nil, err
	}
	out := &pb.OpenChannelResponse{
		Messages:     make([]*pb.ChatMessage, 0, len(messages)),
		More:         more,
		KeyRotatedAt: uint64(session.EpochStartedAt()),
	}
	targets := make([]nostr.ID, 0, len(messages))
	for _, message := range messages {
		out.Messages = append(out.Messages, chatMessageToProto(message))
		targets = append(targets, message.ID)
	}

	// The ancillary parts are advisory, matching their granular handlers: a
	// failure leaves the corresponding list empty rather than failing the open.
	// Thread rows use the engine default (the granular ThreadReplies call also
	// requested every root, not the message page size).
	if replies, err := session.RecentThreadReplies(ctx, channelID, 0); err == nil {
		out.ThreadReplies = make([]*pb.ThreadReply, 0, len(replies))
		for _, reply := range replies {
			out.ThreadReplies = append(out.ThreadReplies, threadReplyToProto(reply))
		}
	}
	if tallies, err := session.Reactions(ctx, channelID, targets); err == nil {
		out.Reactions = reactionsToProto(tallies)
	}
	if pinned, err := session.Pins(ctx, channelID); err == nil {
		out.Pins = pinsToProto(pinned)
	}
	roles := session.Roles()
	out.Roles = make([]*pb.RoleInfo, 0, len(roles))
	for _, role := range roles {
		out.Roles = append(out.Roles, roleInfo(role))
	}
	return out, nil
}

// List returns the channels the session holds keys for, with folded names. A
// persisted channel snapshot is served immediately when present, so a reload
// paints the sidebar without folding the community's control plane; the full
// fold then runs in the background and announces a Ready event when the list
// changed. Mutations (create/update/delete/move, sends) drop the snapshot.
func (s *ChannelServer) List(ctx context.Context, req *pb.ListChannelsRequest) (*pb.ListChannelsResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	communityID, err := parseHex32(req.Community)
	if err != nil {
		return nil, err
	}
	account := session.Account()

	// Opening a community marks it read at the community level so the rail
	// clears its dot; a community never opened here stays unread (a fresh
	// install, or one restored from the Community List). A failed write is
	// non-fatal: the community simply stays unread until the next open.
	_ = state.markCommunityRead(ctx, req.Community)

	// Opening a community starts its live subscription. Runs are not started
	// eagerly for every restored session (GUI-27 (A)): doing so made several
	// communities backfill at once and starved the single Web worker. The
	// start is idempotent, so re-opening is free.
	state.startSessionRun(session)
	// Always kick off one differential sync (bounded by the auto-sync cooldown
	// in syncSessionAsync). The live subscription makes a single unpaginated
	// relay request, so a community whose Control history is older than that
	// window would fold only some channels; Sync paginates and is the complete
	// fetch, so the next reload shows the full list (GUI-27).
	state.syncSessionAsync(engine, session)

	// Fast path: a snapshot from the previous session is served as-is so the
	// sidebar renders at once; the fold that recomputes it runs in the
	// background. The unread input is the exception: the badge compares the
	// store's newest message per channel against the read marker, and a value
	// from the previous session would hide a message that arrived while the
	// community was not live-subscribed until the background reconcile landed.
	if cached, cachedCategories, ok := loadChannelSnapshot(ctx, account, communityID); ok {
		decorateChannelPermissions(session, cached)
		decorateChannelMessageTimes(ctx, session, cached)
		state.reconcileChannelAsync(engine, session, communityID)
		return &pb.ListChannelsResponse{
			Channels:   filterVisibleChannels(cached),
			Categories: cachedCategories,
		}, nil
	}

	loadCtx, cancel := context.WithTimeout(ctx, sessionLoadTimeout)
	_ = session.Load(loadCtx)
	cancel()

	out := buildChannels(ctx, engine, session)
	categories := buildCategories(session)
	// Persist the unfiltered list: visibility depends on the active account's
	// live standing and must be re-applied on every List, never baked into the
	// cache (channel_cache.go).
	persistChannelSnapshot(ctx, account, communityID, out, categories)
	return &pb.ListChannelsResponse{
		Channels:   filterVisibleChannels(out),
		Categories: categories,
	}, nil
}

// Create mints a channel definition and publishes the Control Plane edition.
func (s *ChannelServer) Create(ctx context.Context, req *pb.CreateChannelRequest) (*pb.CreateChannelResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{
		Name:    req.Name,
		Private: req.Private,
		Extra:   channelViewExtra(req.View),
	}, engine.Now())
	if err != nil {
		return nil, err
	}
	if req.Category != "" {
		categoryID, err := parseHex32(req.Category)
		if err != nil {
			return nil, err
		}
		if err := session.SetChannelCategory(ctx, ch.ID, categoryID, engine.Now()); err != nil {
			return nil, err
		}
	}
	state.invalidateChannelSnapshot(ctx, session.Account(), session.CommunityID())
	return &pb.CreateChannelResponse{Channel: channelInfo(session, ch)}, nil
}

// Update renames a channel, flips its visibility, or both (CORD-03 §2).
func (s *ChannelServer) Update(ctx context.Context, req *pb.UpdateChannelRequest) (*pb.UpdateChannelResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	name := req.Name
	if name == "" {
		name = session.ChannelName(channelID)
	}
	ch, err := session.UpdateChannel(ctx, channelID, community.ChannelDefinition{
		Name:    name,
		Private: req.Private,
		Extra:   channelViewExtra(req.View),
	}, engine.Now())
	if err != nil {
		return nil, err
	}
	if req.CategorySet {
		var categoryID [32]byte
		if req.Category != "" {
			if categoryID, err = parseHex32(req.Category); err != nil {
				return nil, err
			}
		}
		if err := session.SetChannelCategory(ctx, channelID, categoryID, engine.Now()); err != nil {
			return nil, err
		}
	}
	state.invalidateChannelSnapshot(ctx, session.Account(), session.CommunityID())
	return &pb.UpdateChannelResponse{Channel: channelInfo(session, ch)}, nil
}

// Delete tombstones a channel (CORD-03 §2).
func (s *ChannelServer) Delete(ctx context.Context, req *pb.DeleteChannelRequest) (*pb.DeleteChannelResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	if err := session.DeleteChannel(ctx, channelID, engine.Now()); err != nil {
		return nil, err
	}
	state.invalidateChannelSnapshot(ctx, session.Account(), session.CommunityID())
	return &pb.DeleteChannelResponse{}, nil
}

// Move reorders a channel by minting a fractional index between its new
// neighbours, publishing a single channel edition (CORD-03 §2). Empty
// before/after mean the start/end of the list.
func (s *ChannelServer) Move(ctx context.Context, req *pb.MoveChannelRequest) (*pb.MoveChannelResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	var before, after [32]byte
	if req.Before != "" {
		if before, err = parseHex32(req.Before); err != nil {
			return nil, err
		}
	}
	if req.After != "" {
		if after, err = parseHex32(req.After); err != nil {
			return nil, err
		}
	}
	if err := session.MoveChannel(ctx, channelID, before, after, engine.Now()); err != nil {
		return nil, err
	}
	state.invalidateChannelSnapshot(ctx, session.Account(), session.CommunityID())
	return &pb.MoveChannelResponse{}, nil
}

// UpsertCategory creates a vsk 15 Category when no id is given, otherwise
// renames the named one (CORD-03 §4). Either way the channel snapshot is
// dropped so the sidebar reloads with the new group.
func (s *ChannelServer) UpsertCategory(ctx context.Context, req *pb.UpsertCategoryRequest) (*pb.UpsertCategoryResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	var cat community.Category
	if req.Category == "" {
		cat, err = session.CreateCategory(ctx, community.Category{Name: req.Name}, engine.Now())
	} else {
		var id [32]byte
		if id, err = parseHex32(req.Category); err == nil {
			err = session.UpdateCategory(ctx, community.Category{CategoryID: id, Name: req.Name}, engine.Now())
		}
		if err == nil {
			cat, _ = session.Category(id)
		}
	}
	if err != nil {
		return nil, err
	}
	state.invalidateChannelSnapshot(ctx, session.Account(), session.CommunityID())
	return &pb.UpsertCategoryResponse{Category: categoryInfo(cat)}, nil
}

// DeleteCategory publishes the terminal tombstone of a vsk 15 Category.
func (s *ChannelServer) DeleteCategory(ctx context.Context, req *pb.DeleteCategoryRequest) (*pb.DeleteCategoryResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	id, err := parseHex32(req.Category)
	if err != nil {
		return nil, err
	}
	if err := session.DeleteCategory(ctx, id, engine.Now()); err != nil {
		return nil, err
	}
	state.invalidateChannelSnapshot(ctx, session.Account(), session.CommunityID())
	return &pb.DeleteCategoryResponse{}, nil
}

// MoveCategory reorders Categories by minting a rank key between neighbours.
func (s *ChannelServer) MoveCategory(ctx context.Context, req *pb.MoveCategoryRequest) (*pb.MoveCategoryResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	id, err := parseHex32(req.Category)
	if err != nil {
		return nil, err
	}
	var before, after [32]byte
	if req.Before != "" {
		if before, err = parseHex32(req.Before); err != nil {
			return nil, err
		}
	}
	if req.After != "" {
		if after, err = parseHex32(req.After); err != nil {
			return nil, err
		}
	}
	if err := session.MoveCategory(ctx, id, before, after, engine.Now()); err != nil {
		return nil, err
	}
	state.invalidateChannelSnapshot(ctx, session.Account(), session.CommunityID())
	return &pb.MoveCategoryResponse{}, nil
}

// SetChannelCategory groups or uncategorizes a channel (empty category id).
func (s *ChannelServer) SetChannelCategory(ctx context.Context, req *pb.SetChannelCategoryRequest) (*pb.SetChannelCategoryResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	var categoryID [32]byte
	if req.Category != "" {
		if categoryID, err = parseHex32(req.Category); err != nil {
			return nil, err
		}
	}
	if err := session.SetChannelCategory(ctx, channelID, categoryID, engine.Now()); err != nil {
		return nil, err
	}
	state.invalidateChannelSnapshot(ctx, session.Account(), session.CommunityID())
	return &pb.SetChannelCategoryResponse{}, nil
}

func categoryInfo(cat community.Category) *pb.CategoryInfo {
	return &pb.CategoryInfo{
		Id:       hex.EncodeToString(cat.CategoryID[:]),
		Name:     cat.Name,
		Position: cat.Position,
	}
}

// channelViewExtra renders a non-empty presentation hint as the top-level
// "view" field CORD-03 §2 defines. Empty means leave the field absent (chat).
func channelViewExtra(view string) map[string]json.RawMessage {
	if view == "" {
		return nil
	}
	raw, err := json.Marshal(view)
	if err != nil {
		return nil
	}
	return map[string]json.RawMessage{"view": raw}
}

func channelInfo(session *client.Session, ch community.Channel) *pb.ChannelInfo {
	info := &pb.ChannelInfo{
		Id:          hex.EncodeToString(ch.ID[:]),
		Name:        session.ChannelName(ch.ID),
		Private:     ch.Private,
		Epoch:       ch.Epoch,
		View:        session.ChannelView(ch.ID),
		Permissions: session.ChannelPermissions(session.Account(), ch.ID),
	}
	if key, ok := session.ChannelOrderKey(ch.ID); ok {
		info.Order = key
	}
	if category := session.ChannelCategory(ch.ID); category != ([32]byte{}) {
		info.Category = hex.EncodeToString(category[:])
	}
	if sync, ok := session.ChannelSync(ch.ID); ok {
		info.SyncCategory = hex.EncodeToString(sync[:])
	}
	return info
}

// filterVisibleChannels drops public channels the active account may not view
// (CORD-04 §8). Private channels are kept: their keys are only delivered to
// entitled members, and the sealed-creator exception is not folded yet, so a
// VIEW_CHANNEL test would hide a private channel from its creator.
func filterVisibleChannels(channels []*pb.ChannelInfo) []*pb.ChannelInfo {
	out := make([]*pb.ChannelInfo, 0, len(channels))
	for _, info := range channels {
		if !info.Private && info.Permissions&community.PermViewChannel == 0 {
			continue
		}
		out = append(out, info)
	}
	return out
}

// decorateChannelPermissions fills cached ChannelInfo entries with the active
// account's live effective bits. The persisted snapshot deliberately omits
// them: permissions can change without the channel list changing, and the
// snapshot is served before the control plane is folded.
func decorateChannelPermissions(session *client.Session, channels []*pb.ChannelInfo) {
	account := session.Account()
	for _, info := range channels {
		id, err := parseHex32(info.Id)
		if err != nil {
			continue
		}
		info.Permissions = session.ChannelPermissions(account, id)
	}
}

// decorateChannelMessageTimes fills cached ChannelInfo entries with the store's
// newest chat message time, the input the frontend compares against its
// persisted read marker. Session.LatestMessageAt answers from its cache and
// revalidates against the newest stored wrap, so this stays cheap; the
// snapshot's own value can be from a previous session and would otherwise show
// stale unread until the background reconcile landed.
func decorateChannelMessageTimes(ctx context.Context, session *client.Session, channels []*pb.ChannelInfo) {
	for _, info := range channels {
		id, err := parseHex32(info.Id)
		if err != nil {
			continue
		}
		at, ok, err := session.LatestMessageAt(ctx, id)
		if err != nil {
			// A channel the session no longer holds (or a store miss) keeps the
			// snapshot value rather than reporting "no messages".
			continue
		}
		if ok {
			info.LastMessageAt = uint64(at)
		} else {
			info.LastMessageAt = 0
		}
	}
}

// channelSecuritySession resolves the community session and channel id shared
// by the CORD-03 channel-security RPCs.
func channelSecuritySession(ctx context.Context, communityHex, channelHex string) (*client.Client, *client.Session, [32]byte, error) {
	engine, session, err := state.session(ctx, communityHex)
	if err != nil {
		return nil, nil, [32]byte{}, err
	}
	channelID, err := parseHex32(channelHex)
	if err != nil {
		return nil, nil, [32]byte{}, err
	}
	return engine, session, channelID, nil
}

// MakePrivate seals a public channel's metadata and starts a new epoch.
func (s *ChannelServer) MakePrivate(ctx context.Context, req *pb.ChannelSecurityRequest) (*pb.ChannelSecurityResponse, error) {
	engine, session, channelID, err := channelSecuritySession(ctx, req.Community, req.Channel)
	if err != nil {
		return nil, err
	}
	if err := session.MakeChannelPrivate(ctx, channelID, engine.Now()); err != nil {
		return nil, err
	}
	state.invalidateChannelSnapshot(ctx, session.Account(), session.CommunityID())
	return &pb.ChannelSecurityResponse{}, nil
}

// RestrictWriters converts a channel to the Writers-ledger posting rule.
func (s *ChannelServer) RestrictWriters(ctx context.Context, req *pb.ChannelSecurityRequest) (*pb.ChannelSecurityResponse, error) {
	engine, session, channelID, err := channelSecuritySession(ctx, req.Community, req.Channel)
	if err != nil {
		return nil, err
	}
	if err := session.RestrictChannel(ctx, channelID, engine.Now()); err != nil {
		return nil, err
	}
	return &pb.ChannelSecurityResponse{}, nil
}

// OpenWriters retires the Writers ledger so the shared read address posts again.
func (s *ChannelServer) OpenWriters(ctx context.Context, req *pb.ChannelSecurityRequest) (*pb.ChannelSecurityResponse, error) {
	engine, session, channelID, err := channelSecuritySession(ctx, req.Community, req.Channel)
	if err != nil {
		return nil, err
	}
	if err := session.OpenChannelWriters(ctx, channelID, engine.Now()); err != nil {
		return nil, err
	}
	return &pb.ChannelSecurityResponse{}, nil
}

// BackfillAccess publishes the first key deliveries for a converted channel.
func (s *ChannelServer) BackfillAccess(ctx context.Context, req *pb.ChannelSecurityRequest) (*pb.BackfillChannelAccessResponse, error) {
	engine, session, channelID, err := channelSecuritySession(ctx, req.Community, req.Channel)
	if err != nil {
		return nil, err
	}
	delivered, err := session.BackfillChannelAccess(ctx, channelID, engine.Now())
	if err != nil {
		return nil, err
	}
	return &pb.BackfillChannelAccessResponse{Delivered: int32(delivered)}, nil
}

// StopWriter revokes a minted writer's certificate from [from] onward.
func (s *ChannelServer) StopWriter(ctx context.Context, req *pb.StopWriterRequest) (*pb.ChannelSecurityResponse, error) {
	engine, session, channelID, err := channelSecuritySession(ctx, req.Community, req.Channel)
	if err != nil {
		return nil, err
	}
	member, err := nostr.PubKeyFromHex(req.Member)
	if err != nil {
		return nil, err
	}
	if err := session.StopWriter(ctx, channelID, member, wire.Millis(req.From), engine.Now()); err != nil {
		return nil, err
	}
	return &pb.ChannelSecurityResponse{}, nil
}

// HeldPosts returns the chat rumors the Writers gate is holding, so staff can
// see what will be re-judged when a ledger changes.
func (s *ChannelServer) HeldPosts(ctx context.Context, req *pb.HeldPostsRequest) (*pb.HeldPostsResponse, error) {
	_, session, channelID, err := channelSecuritySession(ctx, req.Community, req.Channel)
	if err != nil {
		return nil, err
	}
	rumors := session.HeldPosts(channelID)
	out := &pb.HeldPostsResponse{Posts: make([]*pb.HeldPostInfo, 0, len(rumors))}
	for _, rumor := range rumors {
		out.Posts = append(out.Posts, &pb.HeldPostInfo{
			Author:  rumor.PubKey.Hex(),
			Content: rumor.Content,
			At:      uint64(rumor.CreatedAt) * 1000,
			Id:      rumor.ID.Hex(),
		})
	}
	return out, nil
}

// Writers returns the folded Writers ledger for a channel.
func (s *ChannelServer) Writers(ctx context.Context, req *pb.WritersRequest) (*pb.WritersResponse, error) {
	_, session, channelID, err := channelSecuritySession(ctx, req.Community, req.Channel)
	if err != nil {
		return nil, err
	}
	ledger, ok := session.Writers(channelID)
	if !ok {
		return &pb.WritersResponse{}, nil
	}
	out := &pb.WritersResponse{Writers: make([]*pb.WriterInfo, 0, len(ledger.Ledger))}
	for _, entry := range ledger.Ledger {
		info := &pb.WriterInfo{
			Writer: hex.EncodeToString(entry.Writer[:]),
			By:     hex.EncodeToString(entry.By[:]),
			Epoch:  entry.Epoch,
			At:     entry.At,
			Kind:   entry.Kind,
		}
		if entry.Certifier != nil {
			info.By = hex.EncodeToString(entry.Certifier[:])
		}
		if entry.Kind == "stop" {
			info.Stopped = hex.EncodeToString(entry.Stop[:])
		}
		out.Writers = append(out.Writers, info)
	}
	return out, nil
}
