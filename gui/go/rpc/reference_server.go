package rpc

import (
	"context"
	"encoding/hex"
	"strings"
	"time"

	"github.com/nosuta/concord-go/client"
	"github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/concord-go/pkg/invite"
	"github.com/nosuta/nostr"
)

// referenceFetchTimeout bounds a message-reference lookup so a slow relay
// cannot stall the timeline. The engine may make one relay hop (the reference's
// own hints); the generous bound covers relay cold-connect.
const referenceFetchTimeout = 12 * time.Second

// maxReferenceFetchTimeout bounds the optional user-initiated lookup used by the
// URL-route dialog. It stays below the frontend's 30s read timeout.
const maxReferenceFetchTimeout = 25 * time.Second

// ReferenceServer implements ReferenceRPCHandler: it turns a Nostr reference
// found in a message (an invite link or a bare naddr) into a link-preview card.
// All fetching happens in client.Client; this is a thin translation (GUI-58).
type ReferenceServer struct{}

// Resolve returns a preview card for a message reference. References without
// relay hints, unknown coordinates, and fetch failures all resolve to an empty
// card; only internal errors are surfaced. A valid invite link whose bundle
// cannot be opened carries the reason in Error (see inviteReferenceCard).
func (s *ReferenceServer) Resolve(ctx context.Context, req *pb.ResolveReferenceRequest) (*pb.ReferenceCard, error) {
	ref := strings.TrimSpace(req.Reference)
	if ref == "" {
		return &pb.ReferenceCard{}, nil
	}
	route := req.GetTimeoutMs() > 0
	// A URL-route preview is user-initiated: retry a few times. The first retry
	// waits for the relay-list reconciliation, and the short backoff lets a
	// just-published bundle propagate to the relays.
	attempts := 1
	if route {
		attempts = 5
	}
	fetchTimeout := referenceFetchTimeout
	if route {
		fetchTimeout = time.Duration(req.GetTimeoutMs()) * time.Millisecond
		if fetchTimeout > maxReferenceFetchTimeout {
			fetchTimeout = maxReferenceFetchTimeout
		}
	}
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		engine, _, _, err := state.engineSnapshot(ctx, "")
		if err != nil {
			return nil, err
		}
		if engine.Config().Pool == nil {
			return &pb.ReferenceCard{}, nil
		}
		fetchCtx, cancel := context.WithTimeout(ctx, fetchTimeout)
		card, err := resolveReferenceCard(fetchCtx, engine, ref, route)
		cancel()
		if err == nil {
			return card, nil
		}
		lastErr = err
		if attempt+1 < attempts {
			if attempt == 0 {
				state.waitRelayListSync(ctx)
			}
			// 1s, 2s, 4s, 8s: a freshly published bundle may need a moment to
			// propagate to the relays the app queries.
			delay := time.Duration(1<<attempt) * time.Second
			if !sleepContext(ctx, delay) {
				break
			}
			continue
		}
		// The link was a valid invite but its bundle could not be opened. Return
		// the reason so the URL-route dialog can explain it and still offer a
		// join (which resolves with a longer deadline). Chat treats an error
		// card as empty and keeps the plain link.
		return &pb.ReferenceCard{
			Kind:  pb.ReferenceCard_INVITE,
			Error: lastErr.Error(),
		}, nil
	}
	return &pb.ReferenceCard{}, nil
}

// sleepContext waits for d, or returns false when ctx is done first.
func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// resolveReferenceCard tries an invite link first, then a bare naddr. A non-nil
// error means the reference was a valid invite link whose bundle could not be
// opened; nil with an empty card means "nothing to show".
func resolveReferenceCard(ctx context.Context, engine *client.Client, ref string, allowConfigured bool) (*pb.ReferenceCard, error) {
	if card, err := inviteReferenceCard(ctx, engine, ref, allowConfigured); err != nil {
		return nil, err
	} else if card != nil {
		return card, nil
	}
	if card := naddrReferenceCard(ctx, engine, ref); card != nil {
		return card, nil
	}
	return &pb.ReferenceCard{}, nil
}

// inviteReferenceCard resolves an invite link, or returns nil when ref is not
// an invite link. A valid link whose bundle cannot be fetched returns the
// underlying error; non-invite references return (nil, nil).
//
// userInitiated enables a fallback to the client's configured relays when the
// link's own hints are stale or unreachable. A URL the user opened is a
// deliberate action; a link pasted into a chat stays hints-only (GUI-58) so it
// cannot fan a lookup out across every configured relay.
func inviteReferenceCard(ctx context.Context, engine *client.Client, ref string, userInitiated bool) (*pb.ReferenceCard, error) {
	if _, _, err := invite.ParseLink(ref); err != nil {
		return nil, nil
	}
	var (
		bundle invite.Bundle
		err    error
	)
	if userInitiated {
		// A URL the user opened is a deliberate action: resolve it from the
		// link hints plus the client's configured relays, exactly like Join.
		// Chat cards stay hints-only (GUI-58).
		bundle, err = engine.ResolveLink(ctx, ref, nostr.SubscriptionOptions{})
	} else {
		bundle, err = engine.PreviewInvite(ctx, ref, nostr.SubscriptionOptions{})
	}
	if err != nil {
		return nil, err
	}
	card := &pb.ReferenceCard{
		Kind:         pb.ReferenceCard_INVITE,
		Title:        strings.TrimSpace(bundle.Name),
		Subtitle:     strings.TrimSpace(bundle.Label),
		Community:    hex.EncodeToString(bundle.CommunityID[:]),
		ExpiresAt:    bundle.ExpiresAt,
		ChannelCount: int32(len(bundle.Channels)),
	}
	if bundle.Icon != nil {
		card.IconUrl = bundle.Icon.URL
		card.IconKey = bundle.Icon.Key
		card.IconNonce = bundle.Icon.Nonce
		card.IconHash = bundle.Icon.Hash
	}
	return card, nil
}

// naddrReferenceCard resolves a bare naddr into a profile, generic event, or
// NIP-51 emoji-set card, or nil when it is not a fetchable coordinate. An
// invite-bundle coordinate is skipped: without the link fragment there is
// nothing to show, and the encrypted bundle must never render as a generic
// event.
func naddrReferenceCard(ctx context.Context, engine *client.Client, ref string) *pb.ReferenceCard {
	ref = naddrFromReference(ref)
	ev, err := engine.FetchNaddr(ctx, ref, nostr.SubscriptionOptions{})
	if err != nil || ev.Kind == invite.KindInviteBundle {
		return nil
	}
	if ev.Kind == nostr.KindProfileMetadata {
		profile, ok := client.ProfileFromEvent(ev)
		if !ok {
			return nil
		}
		return &pb.ReferenceCard{
			Kind:      pb.ReferenceCard_PROFILE,
			Title:     profile.Label(),
			Subtitle:  profile.About,
			Author:    profile.PubKey.Hex(),
			EventKind: int64(ev.Kind),
		}
	}
	if ev.Kind == client.KindEmojiSet {
		set, ok := client.EmojiSetFromEvent(ev)
		if !ok {
			return nil
		}
		title := set.Title
		if title == "" {
			title = set.Identifier
		}
		return &pb.ReferenceCard{
			Kind:            pb.ReferenceCard_EMOJI_SET,
			Title:           title,
			Author:          set.Author.Hex(),
			EventKind:       int64(ev.Kind),
			Emojis:          emojisToProto(set.Emojis),
			EmojiSetAddress: set.Address,
			Naddr:           ref,
		}
	}
	return &pb.ReferenceCard{
		Kind:      pb.ReferenceCard_EVENT,
		Author:    ev.PubKey.Hex(),
		EventKind: int64(ev.Kind),
	}
}

// naddrFromReference extracts the first bare naddr from a reference string so
// a URL that carries a pack coordinate in its path resolves. A reference that
// is already a bare naddr is returned trimmed.
func naddrFromReference(ref string) string {
	ref = strings.TrimSpace(ref)
	start := strings.Index(ref, "naddr1")
	if start < 0 {
		return ref
	}
	tail := ref[start:]
	end := 0
	for end < len(tail) {
		c := tail[end]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') {
			end++
			continue
		}
		break
	}
	if end == 0 {
		return ref
	}
	return tail[:end]
}
