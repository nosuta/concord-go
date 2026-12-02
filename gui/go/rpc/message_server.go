package rpc

import (
	"context"
	"encoding/hex"
	"sort"
	"time"

	"github.com/nosuta/concord-go/client"
	"github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// channelHistorySyncTimeout bounds the on-demand catch-up History does before
// reading the store, so the RPC still returns (with whatever is stored) before
// the frontend's own timeout.
const channelHistorySyncTimeout = 10 * time.Second

// MessageServer implements MessageRPCHandler. Sending and reading history are
// both thin calls into client.Session.
type MessageServer struct{}

// Send seals and publishes a chat message, then returns its local view.
func (s *MessageServer) Send(ctx context.Context, req *pb.SendMessageRequest) (*pb.SendMessageResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	at := engine.Now()
	media := mediaFromProto(req.Media)
	opts := client.SendMessageOptions{Media: media, Subject: req.Subject}
	opts.Emojis = emojisFromProto(req.Emojis)
	for _, id := range req.RoleMentions {
		parsed, err := parseHex32(id)
		if err != nil {
			return nil, err
		}
		opts.RoleMentions = append(opts.RoleMentions, parsed)
	}
	if req.QuoteId != "" {
		quoteID, err := parseHex32(req.QuoteId)
		if err != nil {
			return nil, err
		}
		ref := client.QuoteRef{ID: nostr.ID(quoteID)}
		if req.QuoteAuthor != "" {
			author, err := nostr.PubKeyFromHex(req.QuoteAuthor)
			if err != nil {
				return nil, err
			}
			ref.Author = author
		}
		opts.Quote = &ref
	}
	_, rumor, err := session.SendMessageWithOptions(ctx, channelID, req.Text, at, opts)
	if err != nil {
		return nil, err
	}
	expiresAt := uint64(0)
	if timer := session.MessageExpiration(); timer > 0 {
		expiresAt = uint64(at/1000) + timer
	}
	// A new message changes the community's unread flag and the channel's
	// last-message time, so drop the cached rail and channel list.
	state.invalidateRailSnapshot(ctx)
	state.invalidateChannelSnapshot(ctx, session.Account(), session.CommunityID())
	return &pb.SendMessageResponse{Message: &pb.ChatMessage{
		Community:    req.Community,
		Channel:      req.Channel,
		Author:       session.Account().Hex(),
		Content:      req.Text,
		At:           uint64(at),
		ExpiresAt:    expiresAt,
		Id:           rumor.ID.Hex(),
		QuoteId:      req.QuoteId,
		QuoteAuthor:  req.QuoteAuthor,
		Subject:      req.Subject,
		Media:        mediaToProto(media),
		Emojis:       emojisToProto(client.EmojiTagsOf(rumor.Tags)),
		RoleMentions: roleMentionsToProto(session.RoleMentions(rumor, session.Account())),
	}}, nil
}

// SendTyping publishes a best-effort typing indicator on a channel's Chat
// Plane. The frontend calls it (throttled) while the composer has input; a
// relay/publish failure is returned but the frontend ignores it, since the
// indicator is transient realtime traffic.
func (s *MessageServer) SendTyping(ctx context.Context, req *pb.SendTypingRequest) (*pb.SendTypingResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	if _, err := session.SendTyping(ctx, channelID, engine.Now()); err != nil {
		return nil, err
	}
	return &pb.SendTypingResponse{}, nil
}

// History returns stored chat messages for one channel, newest last. A
// non-zero before cursor pages backward through older messages.
func (s *MessageServer) History(ctx context.Context, req *pb.HistoryRequest) (*pb.HistoryResponse, error) {
	_, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	// On the first page, read the stored tail immediately and catch the channel
	// up in the background. Blocking here for up to channelHistorySyncTimeout
	// left the timeline on a spinner on a cold store; the background pass
	// announces a Sync event when it stores anything, so the timeline reloads
	// the tail without the frontend waiting on the network.
	if req.BeforeId == "" && req.BeforeAt == 0 {
		session.SyncChannelAsync(ctx, channelID, channelHistorySyncTimeout)
	}
	cursor := client.HistoryCursor{At: wire.Millis(req.BeforeAt)}
	if req.BeforeId != "" {
		id, err := parseHex32(req.BeforeId)
		if err != nil {
			return nil, err
		}
		cursor.ID = nostr.ID(id)
	}
	// An older page reads the store, which may not hold history that was never
	// synced (SyncChannel only pulls the newest page). Pull one bounded page of
	// older wraps first so "load older messages" can actually page backward.
	if cursor.At != 0 || cursor.ID != (nostr.ID{}) {
		backCtx, cancel := context.WithTimeout(ctx, channelHistorySyncTimeout)
		_ = session.BackfillChannelBefore(backCtx, channelID, cursor, int(req.Limit))
		cancel()
	}
	messages, more, err := session.HistoryBefore(ctx, channelID, cursor, int(req.Limit))
	if err != nil {
		return nil, err
	}
	out := make([]*pb.ChatMessage, 0, len(messages))
	for _, message := range messages {
		out = append(out, chatMessageToProto(message))
	}
	return &pb.HistoryResponse{
		Messages:     out,
		More:         more,
		KeyRotatedAt: uint64(session.EpochStartedAt()),
	}, nil
}

// HistoryFrom opens a timeline at a specific message: the anchor plus the newer
// messages after it, oldest first. It reads the store only (the anchor came
// from stored history, e.g. a mention).
func (s *MessageServer) HistoryFrom(ctx context.Context, req *pb.HistoryFromRequest) (*pb.HistoryResponse, error) {
	_, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	id, err := parseHex32(req.Id)
	if err != nil {
		return nil, err
	}
	cursor := client.HistoryCursor{At: wire.Millis(req.At), ID: nostr.ID(id)}
	messages, more, err := session.HistoryFrom(ctx, channelID, cursor, int(req.Limit))
	if err != nil {
		return nil, err
	}
	out := make([]*pb.ChatMessage, 0, len(messages))
	for _, message := range messages {
		out = append(out, chatMessageToProto(message))
	}
	return &pb.HistoryResponse{
		Messages:     out,
		More:         more,
		KeyRotatedAt: uint64(session.EpochStartedAt()),
	}, nil
}

// AllHistory merges the newest messages of every channel for the sidebar's
// "All messages" view. It makes no on-demand relay fetch: the merged feed is
// a convenience over what is already stored, and pulling every channel would
// saturate the single Web worker (GUI-27).
func (s *MessageServer) AllHistory(ctx context.Context, req *pb.AllHistoryRequest) (*pb.HistoryResponse, error) {
	_, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	messages, err := session.RecentMessages(ctx, int(req.Limit))
	if err != nil {
		return nil, err
	}
	out := make([]*pb.ChatMessage, 0, len(messages))
	for _, message := range messages {
		out = append(out, chatMessageToProto(message))
	}
	return &pb.HistoryResponse{Messages: out}, nil
}

// SendThreadReply publishes a kind-1111 reply in a thread and returns its local
// view. root/parent are rumor ids; their authors build the NIP-22 P/p tags.
func (s *MessageServer) SendThreadReply(ctx context.Context, req *pb.SendThreadReplyRequest) (*pb.SendThreadReplyResponse, error) {
	engine, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	rootID, err := parseHex32(req.Root)
	if err != nil {
		return nil, err
	}
	parentID, err := parseHex32(req.Parent)
	if err != nil {
		return nil, err
	}
	rootAuthor, err := nostr.PubKeyFromHex(req.RootAuthor)
	if err != nil {
		return nil, err
	}
	parentAuthor, err := nostr.PubKeyFromHex(req.ParentAuthor)
	if err != nil {
		return nil, err
	}
	rootRef := client.ThreadRef{ID: rootID, Author: rootAuthor, Kind: session.ChatKind()}
	parentRef := client.ThreadRef{ID: parentID, Author: parentAuthor, Kind: client.DefaultThreadKind}
	if rootID == parentID {
		parentRef.Kind = session.ChatKind()
	}
	var rumor nostr.Event
	opts := client.ThreadReplyOptions{Media: mediaFromProto(req.Media)}
	opts.Emojis = emojisFromProto(req.Emojis)
	if req.QuoteId != "" {
		quoteID, err := parseHex32(req.QuoteId)
		if err != nil {
			return nil, err
		}
		ref := client.QuoteRef{ID: nostr.ID(quoteID)}
		if req.QuoteAuthor != "" {
			author, err := nostr.PubKeyFromHex(req.QuoteAuthor)
			if err != nil {
				return nil, err
			}
			ref.Author = author
		}
		opts.Quote = &ref
	}
	if _, rumor, err = session.SendThreadReplyWithOptions(ctx, channelID, rootRef, parentRef, req.Text, engine.Now(), opts); err != nil {
		return nil, err
	}
	reply := session.ThreadReplyFromRumor(channelID, rumor)
	state.invalidateRailSnapshot(ctx)
	state.invalidateChannelSnapshot(ctx, session.Account(), session.CommunityID())
	return &pb.SendThreadReplyResponse{Reply: threadReplyToProto(reply)}, nil
}

// ThreadReplies reads a thread's stored replies, oldest first. A non-zero
// before cursor pages backward through older replies.
func (s *MessageServer) ThreadReplies(ctx context.Context, req *pb.ThreadRepliesRequest) (*pb.ThreadRepliesResponse, error) {
	_, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	// An empty root requests the channel's newest replies across every thread,
	// which the timeline's grouped rows need.
	if req.Root == "" {
		replies, err := session.RecentThreadReplies(ctx, channelID, int(req.Limit))
		if err != nil {
			return nil, err
		}
		out := make([]*pb.ThreadReply, 0, len(replies))
		for _, reply := range replies {
			out = append(out, threadReplyToProto(reply))
		}
		return &pb.ThreadRepliesResponse{Replies: out}, nil
	}
	rootID, err := parseHex32(req.Root)
	if err != nil {
		return nil, err
	}
	// The first page reads the stored replies immediately and catches the
	// channel up in the background, mirroring History: blocking here for up to
	// channelHistorySyncTimeout left a thread with no comments (and no OP
	// profile) until a relay round-trip finished. The background pass announces
	// a Sync event when it stores anything, so the frontend reloads the page
	// without waiting on the network.
	if req.BeforeId == "" && req.BeforeAt == 0 {
		session.SyncChannelAsync(ctx, channelID, channelHistorySyncTimeout)
	}
	cursor := client.HistoryCursor{At: wire.Millis(req.BeforeAt)}
	if req.BeforeId != "" {
		id, err := parseHex32(req.BeforeId)
		if err != nil {
			return nil, err
		}
		cursor.ID = nostr.ID(id)
	}
	replies, more, err := session.ThreadRepliesBefore(ctx, channelID, rootID, cursor, int(req.Limit))
	if err != nil {
		return nil, err
	}
	out := make([]*pb.ThreadReply, 0, len(replies))
	for _, reply := range replies {
		out = append(out, threadReplyToProto(reply))
	}
	return &pb.ThreadRepliesResponse{Replies: out, More: more}, nil
}

// ThreadSummaries returns per-root reply counts for the timeline's grouped
// rows. An empty roots list means every root in the channel.
func (s *MessageServer) ThreadSummaries(ctx context.Context, req *pb.ThreadSummariesRequest) (*pb.ThreadSummariesResponse, error) {
	_, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	roots := make([]nostr.ID, 0, len(req.Roots))
	for _, raw := range req.Roots {
		id, err := parseHex32(raw)
		if err != nil {
			return nil, err
		}
		roots = append(roots, nostr.ID(id))
	}
	summaries, err := session.ThreadSummaries(ctx, channelID, roots)
	if err != nil {
		return nil, err
	}
	out := make([]*pb.ThreadSummary, 0, len(summaries))
	for _, summary := range summaries {
		out = append(out, &pb.ThreadSummary{
			Root:       summary.Root.Hex(),
			Count:      int32(summary.Count),
			LastAt:     uint64(summary.LastAt),
			LastAuthor: summary.LastAuthor.Hex(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Root < out[j].Root })
	return &pb.ThreadSummariesResponse{Summaries: out}, nil
}

// MessageById resolves one stored message by its rumor id, for NIP-C7
// inline-quote lookups whose target is outside the frontend's loaded window.
func (s *MessageServer) MessageById(ctx context.Context, req *pb.MessageByIdRequest) (*pb.MessageByIdResponse, error) {
	_, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	id, err := parseHex32(req.Id)
	if err != nil {
		return nil, err
	}
	message, found, err := session.MessageByID(ctx, channelID, nostr.ID(id))
	if err != nil {
		return nil, err
	}
	if !found {
		return &pb.MessageByIdResponse{}, nil
	}
	return &pb.MessageByIdResponse{Message: chatMessageToProto(message), Found: true}, nil
}

// SendReaction publishes a NIP-25 reaction to a message and returns its rumor
// id, used to retract it.
func (s *MessageServer) SendReaction(ctx context.Context, req *pb.SendReactionRequest) (*pb.SendReactionResponse, error) {
	_, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	targetID, err := parseHex32(req.Target)
	if err != nil {
		return nil, err
	}
	var author nostr.PubKey
	if req.TargetAuthor != "" {
		if author, err = nostr.PubKeyFromHex(req.TargetAuthor); err != nil {
			return nil, err
		}
	}
	_, rumor, err := session.SendReaction(ctx, channelID, nostr.ID(targetID), author, req.Content, req.EmojiUrl)
	if err != nil {
		return nil, err
	}
	return &pb.SendReactionResponse{Id: rumor.ID.Hex()}, nil
}

// RetractReaction removes the account's reaction by publishing a NIP-09 delete.
func (s *MessageServer) RetractReaction(ctx context.Context, req *pb.RetractReactionRequest) (*pb.RetractReactionResponse, error) {
	_, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	id, err := parseHex32(req.Id)
	if err != nil {
		return nil, err
	}
	if _, err := session.RetractReaction(ctx, channelID, nostr.ID(id)); err != nil {
		return nil, err
	}
	return &pb.RetractReactionResponse{}, nil
}

// ReactionSummaries returns per-target reaction tallies for the timeline's
// pills.
func (s *MessageServer) ReactionSummaries(ctx context.Context, req *pb.ReactionSummariesRequest) (*pb.ReactionSummariesResponse, error) {
	_, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	targets := make([]nostr.ID, 0, len(req.Targets))
	for _, raw := range req.Targets {
		id, err := parseHex32(raw)
		if err != nil {
			return nil, err
		}
		targets = append(targets, nostr.ID(id))
	}
	results, err := session.Reactions(ctx, channelID, targets)
	if err != nil {
		return nil, err
	}
	return &pb.ReactionSummariesResponse{Messages: reactionsToProto(results)}, nil
}

// reactionsToProto maps per-target reaction tallies to their wire view, shared
// by ReactionSummaries and the composite ChannelService.Open (RPC_TODO R3).
func reactionsToProto(results map[nostr.ID][]client.Reaction) []*pb.MessageReactions {
	out := make([]*pb.MessageReactions, 0, len(results))
	for target, list := range results {
		group := &pb.MessageReactions{Target: target.Hex()}
		for _, reaction := range list {
			reactors := make([]string, 0, len(reaction.Reactors))
			for _, pk := range reaction.Reactors {
				reactors = append(reactors, pk.Hex())
			}
			group.Reactions = append(group.Reactions, &pb.Reaction{
				Key:      reaction.Key,
				Url:      reaction.URL,
				Count:    int32(reaction.Count),
				Mine:     reaction.Mine,
				Reactors: reactors,
				MineId:   quoteIDHex(reaction.MineID),
			})
		}
		out = append(out, group)
	}
	return out
}

// RawEvent returns the decrypted rumor JSON for one stored message, for the
// GUI's "Copy Event JSON" action.
func (s *MessageServer) RawEvent(ctx context.Context, req *pb.RawEventRequest) (*pb.RawEventResponse, error) {
	_, session, err := state.session(ctx, req.Community)
	if err != nil {
		return nil, err
	}
	channelID, err := parseHex32(req.Channel)
	if err != nil {
		return nil, err
	}
	id, err := parseHex32(req.Id)
	if err != nil {
		return nil, err
	}
	raw, found, err := session.RawEvent(ctx, channelID, nostr.ID(id))
	if err != nil {
		return nil, err
	}
	return &pb.RawEventResponse{Json: raw, Found: found}, nil
}

// chatMessageToProto maps one engine history message to its wire view,
// including a NIP-C7 inline quote target when present.
func chatMessageToProto(message client.HistoryMessage) *pb.ChatMessage {
	out := &pb.ChatMessage{
		Community: hex.EncodeToString(message.Community[:]),
		Channel:   hex.EncodeToString(message.Channel[:]),
		Author:    message.Author.Hex(),
		Content:   message.Content,
		At:        uint64(message.At),
		ExpiresAt: uint64(message.ExpiresAt),
		Id:        message.ID.Hex(),
		Subject:   message.Subject,
	}
	if message.QuoteID != (nostr.ID{}) {
		out.QuoteId = message.QuoteID.Hex()
	}
	if message.QuoteAuthor != (nostr.PubKey{}) {
		out.QuoteAuthor = message.QuoteAuthor.Hex()
	}
	out.Emojis = emojisToProto(message.Emojis)
	out.Media = mediaToProto(message.Media)
	out.RoleMentions = roleMentionsToProto(message.RoleMentions)
	return out
}

// roleMentionsToProto maps resolved role pings to their wire view. Both the
// history and the live-event path use the same engine type.
func roleMentionsToProto(mentions []community.RoleMention) []*pb.RoleMentionInfo {
	if len(mentions) == 0 {
		return nil
	}
	out := make([]*pb.RoleMentionInfo, 0, len(mentions))
	for _, mention := range mentions {
		out = append(out, &pb.RoleMentionInfo{
			RoleId: hex.EncodeToString(mention.RoleID[:]),
			Name:   mention.Name,
			Color:  mention.Color,
		})
	}
	return out
}

// eventRoleMentionsToProto maps the live-event view of resolved role pings.
func eventRoleMentionsToProto(mentions []community.RoleMention) []*pb.EventRoleMentionInfo {
	if len(mentions) == 0 {
		return nil
	}
	out := make([]*pb.EventRoleMentionInfo, 0, len(mentions))
	for _, mention := range mentions {
		out = append(out, &pb.EventRoleMentionInfo{
			RoleId: hex.EncodeToString(mention.RoleID[:]),
			Name:   mention.Name,
			Color:  mention.Color,
		})
	}
	return out
}

// mediaFromProto maps incoming NIP-92 attachments to the engine's view. It
// returns nil for none.
func mediaFromProto(media []*pb.Media) []client.MediaAttachment {
	if len(media) == 0 {
		return nil
	}
	out := make([]client.MediaAttachment, 0, len(media))
	for _, m := range media {
		out = append(out, client.MediaAttachment{
			URL:       m.GetUrl(),
			Mime:      m.GetMime(),
			Name:      m.GetName(),
			Size:      m.GetSize(),
			Dim:       m.GetDim(),
			Blurhash:  m.GetBlurhash(),
			Algorithm: m.GetAlgorithm(),
			Key:       m.GetKey(),
			Nonce:     m.GetNonce(),
			Hash:      m.GetHash(),
			Fallbacks: m.GetFallbacks(),
		})
	}
	return out
}

// mediaToProto maps the engine's NIP-92 attachments to their wire view. It
// returns nil for none. Key/nonce/hash are carried so the GUI can ask the Go
// worker to fetch and decrypt the blob; the ciphertext never reaches Dart.
func mediaToProto(media []client.MediaAttachment) []*pb.Media {
	if len(media) == 0 {
		return nil
	}
	out := make([]*pb.Media, 0, len(media))
	for _, m := range media {
		out = append(out, &pb.Media{
			Url:       m.URL,
			Mime:      m.Mime,
			Name:      m.Name,
			Size:      m.Size,
			Dim:       m.Dim,
			Blurhash:  m.Blurhash,
			Algorithm: m.Algorithm,
			Key:       m.Key,
			Nonce:     m.Nonce,
			Hash:      m.Hash,
			Fallbacks: m.Fallbacks,
		})
	}
	return out
}

// emojisToProto maps the engine's NIP-30 custom emoji definitions to their wire
// view. It returns nil for none.
func emojisToProto(emojis []client.CustomEmoji) []*pb.Emoji {
	if len(emojis) == 0 {
		return nil
	}
	out := make([]*pb.Emoji, 0, len(emojis))
	for _, emoji := range emojis {
		out = append(out, &pb.Emoji{Shortcode: emoji.Shortcode, Url: emoji.URL})
	}
	return out
}

// quoteIDHex renders a NIP-C7 quote target id as hex, or "" for a plain
// message. quoteAuthorHex does the same for the target's author.
func quoteIDHex(id nostr.ID) string {
	if id == (nostr.ID{}) {
		return ""
	}
	return id.Hex()
}

func quoteAuthorHex(pk nostr.PubKey) string {
	if pk == (nostr.PubKey{}) {
		return ""
	}
	return pk.Hex()
}

// threadReplyToProto maps one engine thread reply to its wire view.
func threadReplyToProto(reply client.ThreadReply) *pb.ThreadReply {
	return &pb.ThreadReply{
		Community:    hex.EncodeToString(reply.Community[:]),
		Channel:      hex.EncodeToString(reply.Channel[:]),
		Author:       reply.Author.Hex(),
		Content:      reply.Content,
		At:           uint64(reply.At),
		ExpiresAt:    uint64(reply.ExpiresAt),
		Id:           reply.ID.Hex(),
		Root:         reply.Root.Hex(),
		Parent:       reply.Parent.Hex(),
		RootAuthor:   reply.RootAuthor.Hex(),
		ParentAuthor: reply.ParentAuthor.Hex(),
		QuoteId:      quoteIDHex(reply.QuoteID),
		QuoteAuthor:  quoteAuthorHex(reply.QuoteAuthor),
		Emojis:       emojisToProto(reply.Emojis),
		Media:        mediaToProto(reply.Media),
	}
}
