package rpc

import (
	"context"
	"encoding/hex"
	"time"

	"github.com/nosuta/concord-go/client"
	"github.com/nosuta/concord-go/gui/pb"
	godashpb "github.com/nosuta/godash/v2/pb"
	"github.com/nosuta/godash/v2/rpc"
)

// EventServer implements EventRPCHandler. It forwards the engine's event bus
// to Dart as a server stream; the bus (and the mapping) own all the logic.
type EventServer struct{}

// Subscribe streams every engine event, optionally filtered to one
// community, until the Dart side cancels the stream.
func (s *EventServer) Subscribe(ctx context.Context, req *pb.SubscribeRequest, ch chan<- *godashpb.Response) error {
	state.mu.Lock()
	engine := state.engine
	state.mu.Unlock()
	if engine == nil {
		// No account yet: nothing can happen, so keep the stream open until
		// the caller cancels.
		<-ctx.Done()
		return ctx.Err()
	}

	var community [32]byte
	filtered := false
	if req.Community != "" {
		id, err := parseHex32(req.Community)
		if err != nil {
			return err
		}
		community, filtered = id, true
	}

	sub := engine.Subscribe()
	defer sub.Close()
	gate := rpc.FlowFromContext(ctx)

	// maxEventBatch bounds one drained frame. It matches the engine bus buffer
	// (client DefaultBusBuffer), so a burst that fit in the bus arrives in one
	// frame; a larger burst is split into consecutive frames, preserving order.
	const maxEventBatch = 64

	// eventBatchWindow is how long the server waits for more events after the
	// first one before flushing a frame. It bounds the added latency to a couple
	// of milliseconds while letting a live burst coalesce into one postMessage;
	// under real backpressure the bus backlog is already larger than the window.
	const eventBatchWindow = 2 * time.Millisecond

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev, ok := <-sub.Events():
			if !ok {
				return nil
			}
			batch := make([]*pb.Event, 0, 8)
			appendEvent := func(ev client.Event) {
				if filtered {
					if c, scoped := eventCommunity(ev); scoped && c != community {
						return
					}
				}
				if message := eventToProto(ev); message != nil {
					batch = append(batch, message)
				}
			}
			appendEvent(ev)

			// Coalesce the rest of the burst into this frame (RPC_TODO R4).
			// A filtered-out first event skips the window: the outer select
			// takes the next event immediately, so nothing is lost.
			closed := false
			if len(batch) > 0 {
				timer := time.NewTimer(eventBatchWindow)
			collect:
				for len(batch) < maxEventBatch {
					select {
					case more, ok := <-sub.Events():
						if !ok {
							closed = true
							break collect
						}
						appendEvent(more)
					case <-timer.C:
						break collect
					}
				}
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
			}
			if len(batch) > 0 {
				if gate != nil {
					if err := gate.Acquire(ctx); err != nil {
						return err
					}
				}
				select {
				case ch <- &godashpb.Response{
					Responses: &godashpb.Response_RpcResponse{
						RpcResponse: &godashpb.RpcResponse{
							Payload: godashpb.MarshalHelper(&pb.EventBatch{Events: batch}),
						},
					},
				}:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			if closed {
				return nil
			}
		}
	}
}

// eventCommunity returns the community an event belongs to and whether the
// event is community-scoped. A global event (ProfilesEvent) reports scoped
// false, so a community-filtered subscriber still receives it. Unknown and
// account-global events (DM) report the zero community, matching the previous
// behavior: dropped by a community filter, delivered unfiltered.
func eventCommunity(ev client.Event) (community [32]byte, scoped bool) {
	switch v := ev.(type) {
	case client.MessageEvent:
		return v.Community, true
	case client.MembershipEvent:
		return v.Community, true
	case client.EditionEvent:
		return v.Community, true
	case client.TimerEvent:
		return v.Community, true
	case client.SyncEvent:
		return v.Community, true
	case client.ReadyEvent:
		return v.Community, true
	case client.DissolvedEvent:
		return v.Community, true
	case client.RefoundedEvent:
		return v.Community, true
	case client.PresenceEvent:
		return v.Community, true
	case client.DirectiveEvent:
		return v.Community, true
	case client.TypingEvent:
		return v.Community, true
	case client.ThreadReplyEvent:
		return v.Community, true
	case client.ReactionEvent:
		return v.Community, true
	case client.ErrorEvent:
		return v.Community, true
	case client.ProfilesEvent:
		// Profiles are account-global, so this is never filtered out.
		return [32]byte{}, false
	default:
		return [32]byte{}, true
	}
}

func eventToProto(ev client.Event) *pb.Event {
	switch v := ev.(type) {
	case client.MessageEvent:
		return &pb.Event{Event: &pb.Event_Message{Message: &pb.MessageEvent{
			Community:    hex.EncodeToString(v.Community[:]),
			Channel:      hex.EncodeToString(v.Channel[:]),
			Author:       v.Author.Hex(),
			Content:      v.Content,
			At:           uint64(v.At),
			ExpiresAt:    uint64(v.ExpiresAt),
			Id:           v.Rumor.ID.Hex(),
			QuoteId:      quoteIDHex(v.QuoteID),
			QuoteAuthor:  quoteAuthorHex(v.QuoteAuthor),
			Subject:      v.Subject,
			Emojis:       eventEmojisToProto(v.Emojis),
			Media:        eventMediaToProto(v.Media),
			RoleMentions: eventRoleMentionsToProto(v.RoleMentions),
		}}}
	case client.MembershipEvent:
		return &pb.Event{Event: &pb.Event_Membership{Membership: &pb.MembershipEvent{
			Community: hex.EncodeToString(v.Community[:]),
			Member:    v.Member.Hex(),
			Present:   v.Present,
			Kicked:    v.Kicked,
			At:        uint64(v.At),
		}}}
	case client.EditionEvent:
		return &pb.Event{Event: &pb.Event_Edition{Edition: &pb.EditionEvent{
			Community: hex.EncodeToString(v.Community[:]),
			Entity:    hex.EncodeToString(v.Entry.Entity[:]),
			Version:   v.Entry.Version,
			Actor:     v.Entry.Actor.Hex(),
			CreatedAt: uint64(v.Entry.CreatedAt),
		}}}
	case client.TimerEvent:
		return &pb.Event{Event: &pb.Event_Timer{Timer: &pb.TimerEvent{
			Community:    hex.EncodeToString(v.Community[:]),
			Channel:      hex.EncodeToString(v.Channel[:]),
			Author:       v.Author.Hex(),
			TimerSeconds: v.TimerSeconds,
			At:           uint64(v.At),
		}}}
	case client.SyncEvent:
		return &pb.Event{Event: &pb.Event_Sync{Sync: &pb.SyncEvent{
			Community: hex.EncodeToString(v.Community[:]),
			Stored:    int32(v.Stored),
			Cursor:    uint64(v.Cursor),
			Channel:   hex.EncodeToString(v.Channel[:]),
		}}}
	case client.ReadyEvent:
		members := make([]string, 0, len(v.Members))
		for _, member := range v.Members {
			members = append(members, member.Hex())
		}
		return &pb.Event{Event: &pb.Event_Ready{Ready: &pb.ReadyEvent{
			Community: hex.EncodeToString(v.Community[:]),
			Account:   v.Account.Hex(),
			Members:   members,
		}}}
	case client.ProfilesEvent:
		pubkeys := make([]string, 0, len(v.PubKeys))
		for _, pk := range v.PubKeys {
			pubkeys = append(pubkeys, pk.Hex())
		}
		return &pb.Event{Event: &pb.Event_Profiles{Profiles: &pb.ProfilesEvent{
			Pubkeys: pubkeys,
		}}}
	case client.DissolvedEvent:
		return &pb.Event{Event: &pb.Event_Dissolved{Dissolved: &pb.DissolvedEvent{
			Community: hex.EncodeToString(v.Community[:]),
			Owner:     v.Owner.Hex(),
		}}}
	case client.RefoundedEvent:
		removed := make([]string, 0, len(v.Removed))
		for _, pk := range v.Removed {
			removed = append(removed, pk.Hex())
		}
		return &pb.Event{Event: &pb.Event_Refounded{Refounded: &pb.RefoundedEvent{
			Community: hex.EncodeToString(v.Community[:]),
			Epoch:     v.Epoch,
			Removed:   removed,
		}}}
	case client.ErrorEvent:
		message := ""
		if v.Err != nil {
			message = v.Err.Error()
		}
		return &pb.Event{Event: &pb.Event_Error{Error: &pb.ErrorEvent{
			Community: hex.EncodeToString(v.Community[:]),
			Op:        v.Op,
			Message:   message,
		}}}
	case client.PresenceEvent:
		return &pb.Event{Event: &pb.Event_Presence{Presence: &pb.PresenceEvent{
			Community: hex.EncodeToString(v.Community[:]),
			Channel:   hex.EncodeToString(v.Channel[:]),
			Author:    v.Author.Hex(),
			Joined:    v.Joined,
			Identity:  v.Identity,
			Broker:    v.Broker,
			At:        uint64(v.At),
			Verified:  v.Verified,
			Transport: v.Transport, Endpoint: v.Endpoint, Relay: v.Relay,
			OtherTransport: v.OtherTransport,
		}}}
	case client.DirectiveEvent:
		to := ""
		if v.To != nil {
			to = hex.EncodeToString(v.To[:])
		}
		return &pb.Event{Event: &pb.Event_Directive{Directive: &pb.DirectiveEvent{
			Community: hex.EncodeToString(v.Community[:]),
			Channel:   hex.EncodeToString(v.Channel[:]),
			Author:    v.Author.Hex(),
			Target:    v.Target.Hex(),
			Verb:      v.Verb,
			To:        to,
			At:        uint64(v.At),
		}}}
	case client.TypingEvent:
		return &pb.Event{Event: &pb.Event_Typing{Typing: &pb.TypingEvent{
			Community: hex.EncodeToString(v.Community[:]),
			Channel:   hex.EncodeToString(v.Channel[:]),
			Author:    v.Author.Hex(),
			Until:     uint64(v.Until),
			At:        uint64(v.At),
		}}}
	case client.DmEvent:
		return &pb.Event{Event: &pb.Event_Dm{Dm: &pb.DmEvent{
			Account:  v.Account.Hex(),
			Peer:     v.Peer.Hex(),
			Id:       v.Message.ID.Hex(),
			Author:   v.Message.Author.Hex(),
			Content:  v.Message.Content,
			At:       uint64(v.Message.At),
			Outgoing: v.Message.Outgoing,
		}}}
	case client.ThreadReplyEvent:
		return &pb.Event{Event: &pb.Event_ThreadReply{ThreadReply: &pb.ThreadReplyEvent{
			Community:    hex.EncodeToString(v.Community[:]),
			Channel:      hex.EncodeToString(v.Channel[:]),
			Author:       v.Reply.Author.Hex(),
			Content:      v.Reply.Content,
			At:           uint64(v.Reply.At),
			ExpiresAt:    uint64(v.Reply.ExpiresAt),
			Id:           v.Reply.ID.Hex(),
			Root:         v.Reply.Root.Hex(),
			Parent:       v.Reply.Parent.Hex(),
			RootAuthor:   v.Reply.RootAuthor.Hex(),
			ParentAuthor: v.Reply.ParentAuthor.Hex(),
			QuoteId:      quoteIDHex(v.Reply.QuoteID),
			QuoteAuthor:  quoteAuthorHex(v.Reply.QuoteAuthor),
			Emojis:       eventEmojisToProto(v.Reply.Emojis),
			Media:        eventMediaToProto(v.Reply.Media),
		}}}
	case client.ReactionEvent:
		return &pb.Event{Event: &pb.Event_Reaction{Reaction: &pb.ReactionEvent{
			Community: hex.EncodeToString(v.Community[:]),
			Channel:   hex.EncodeToString(v.Channel[:]),
			Target:    v.Target.Hex(),
			Author:    v.Author.Hex(),
			Id:        v.ID.Hex(),
			Key:       v.Key,
			Url:       v.URL,
			At:        uint64(v.At),
			Removed:   v.Removed,
		}}}
	default:
		return nil
	}
}

// eventEmojisToProto maps the engine's NIP-30 custom emoji definitions to the
// live-event wire view. It returns nil for none.
func eventEmojisToProto(emojis []client.CustomEmoji) []*pb.EventEmoji {
	if len(emojis) == 0 {
		return nil
	}
	out := make([]*pb.EventEmoji, 0, len(emojis))
	for _, emoji := range emojis {
		out = append(out, &pb.EventEmoji{Shortcode: emoji.Shortcode, Url: emoji.URL})
	}
	return out
}

// eventMediaToProto maps the engine's NIP-92 attachments to the live-event wire
// view. It mirrors mediaToProto (message_server.go) but for the standalone
// EventMedia type. It returns nil for none.
func eventMediaToProto(media []client.MediaAttachment) []*pb.EventMedia {
	if len(media) == 0 {
		return nil
	}
	out := make([]*pb.EventMedia, 0, len(media))
	for _, m := range media {
		out = append(out, &pb.EventMedia{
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
