package rpc

import (
	"context"
	"encoding/hex"
	"sync"
	"time"

	"github.com/nosuta/concord-go/client"
	"github.com/nosuta/concord-go/gui/pb"
	godashpb "github.com/nosuta/godash/v2/pb"
	"github.com/nosuta/nostr"
)

// discoverFetchTimeout bounds a Discover stream: the announcement read plus
// every listing's bundle resolution. The engine bounds concurrency, and a
// generous deadline covers cold relay connects.
const discoverFetchTimeout = 60 * time.Second

// discoverResolveWorkers bounds concurrent bundle resolutions in the stream.
const discoverResolveWorkers = 6

// DiscoverServer implements DiscoverRPCHandler: it streams Armada's Discover
// public-community directory, resolving each listing's bundle. All fetching and
// decryption happens in client.Client; this is a thin translation.
type DiscoverServer struct{}

// StreamCommunities streams the directory, newest first. On the first page
// (until = 0) it emits the cached snapshot immediately so the grid paints
// without a relay round-trip, then revalidates with fresh listings. Each
// resolved listing is emitted as it completes, followed by the page's
// next_cursor. A listing whose bundle is revoked, unreachable, or names no
// community relays is emitted with removed set (which also clears a stale
// cached row).
func (s *DiscoverServer) StreamCommunities(ctx context.Context, req *pb.StreamDiscoverCommunitiesRequest, ch chan<- *godashpb.Response) error {
	engine, account, _, err := state.engineSnapshot(ctx, "")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, discoverFetchTimeout)
	defer cancel()

	until := req.GetUntil()
	if until == 0 {
		if snap, ok := loadDiscoverSnapshot(ctx, account); ok {
			for _, entry := range snap.Entries {
				if err := sendDiscoverListing(ctx, ch, entry.toProto()); err != nil {
					return err
				}
			}
		}
	}

	// No pool (offline) or no relays configured: the cached snapshot above (if
	// any) is all we can serve, and the page ends.
	if cfg := engine.Config(); cfg.Pool == nil || len(cfg.Relays) == 0 {
		return sendDiscoverCursor(ctx, ch, 0)
	}

	page, err := engine.DiscoverPage(ctx, client.DiscoverOptions{
		Limit: int(req.GetLimit()),
		Until: until,
	})
	if err != nil {
		return err
	}
	if err := streamResolvedPage(ctx, engine, account, page, ch); err != nil {
		return err
	}
	return sendDiscoverCursor(ctx, ch, page.NextCursor)
}

// streamResolvedPage resolves each listing's bundle with bounded concurrency,
// emits the card as it completes, and merges the page into the persisted
// snapshot.
func streamResolvedPage(ctx context.Context, engine *client.Client, account nostr.PubKey, page client.DiscoverPage, ch chan<- *godashpb.Response) error {
	snap, ok := loadDiscoverSnapshot(ctx, account)
	if !ok || snap == nil {
		snap = &discoverSnapshot{}
	}
	bySigner := make(map[string]discoverEntry, len(snap.Entries))
	for _, entry := range snap.Entries {
		bySigner[entry.LinkSigner] = entry
	}

	sem := make(chan struct{}, discoverResolveWorkers)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	for i := range page.Invites {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			listing := page.Invites[i]
			bundle, err := engine.ResolveLink(ctx, listing.Link, nostr.SubscriptionOptions{})
			var event *pb.DiscoverEvent
			if err != nil || len(bundle.Relays) == 0 {
				event = discoverCommunityEvent(discoverRemoved(listing))
				mu.Lock()
				delete(bySigner, listing.LinkSigner.Hex())
				mu.Unlock()
			} else {
				listing.Bundle = &bundle
				card := discoverCommunity(listing)
				event = discoverCommunityEvent(card)
				mu.Lock()
				bySigner[listing.LinkSigner.Hex()] = discoverEntryFromProto(card)
				mu.Unlock()
			}
			if sendErr := sendDiscoverEvent(ctx, ch, event); sendErr != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = sendErr
				}
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()

	snap.Entries = snap.Entries[:0]
	for _, entry := range bySigner {
		snap.Entries = append(snap.Entries, entry)
	}
	snap.NextCursor = page.NextCursor
	saveDiscoverSnapshot(ctx, account, snap)
	return firstErr
}

// sendDiscoverListing emits one listing on the stream.
func sendDiscoverListing(ctx context.Context, ch chan<- *godashpb.Response, card *pb.DiscoverCommunity) error {
	return sendDiscoverEvent(ctx, ch, discoverCommunityEvent(card))
}

// sendDiscoverCursor emits the page terminator: the cursor for the next, older
// page (0 = no more).
func sendDiscoverCursor(ctx context.Context, ch chan<- *godashpb.Response, cursor int64) error {
	return sendDiscoverEvent(ctx, ch, &pb.DiscoverEvent{
		Event: &pb.DiscoverEvent_NextCursor{NextCursor: cursor},
	})
}

// sendDiscoverEvent writes one item on the stream.
func sendDiscoverEvent(ctx context.Context, ch chan<- *godashpb.Response, event *pb.DiscoverEvent) error {
	select {
	case ch <- &godashpb.Response{
		Responses: &godashpb.Response_RpcResponse{
			RpcResponse: &godashpb.RpcResponse{Payload: godashpb.MarshalHelper(event)},
		},
	}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// discoverCommunityEvent wraps a listing in a stream item.
func discoverCommunityEvent(card *pb.DiscoverCommunity) *pb.DiscoverEvent {
	return &pb.DiscoverEvent{Event: &pb.DiscoverEvent_Community{Community: card}}
}

// discoverCommunity maps one resolved engine listing to its wire shape.
func discoverCommunity(invite client.DiscoveredInvite) *pb.DiscoverCommunity {
	card := &pb.DiscoverCommunity{
		Link:       invite.Link,
		LinkSigner: invite.LinkSigner.Hex(),
		Inviter:    invite.Announcement.PubKey.Hex(),
		EventId:    invite.Announcement.ID.Hex(),
		CreatedAt:  int64(invite.Announcement.CreatedAt),
	}
	bundle := invite.Bundle
	if bundle == nil {
		return card
	}
	card.Resolved = true
	card.Community = hex.EncodeToString(bundle.CommunityID[:])
	card.Name = bundle.Name
	card.Description = bundle.Description
	card.Relays = bundle.Relays
	card.Owner = bundle.Owner.Hex()
	card.ChannelCount = uint32(len(bundle.Channels))
	card.ExpiresAt = bundle.ExpiresAt
	if bundle.Icon != nil {
		card.IconUrl = bundle.Icon.URL
		card.IconKey = bundle.Icon.Key
		card.IconNonce = bundle.Icon.Nonce
		card.IconHash = bundle.Icon.Hash
	}
	if bundle.Banner != nil {
		card.BannerUrl = bundle.Banner.URL
		card.BannerKey = bundle.Banner.Key
		card.BannerNonce = bundle.Banner.Nonce
		card.BannerHash = bundle.Banner.Hash
	}
	return card
}

// discoverRemoved marks a listing the client must drop (revoked, unreachable,
// or relay-less), so a stale cached row is cleared too.
func discoverRemoved(invite client.DiscoveredInvite) *pb.DiscoverCommunity {
	return &pb.DiscoverCommunity{
		Link:       invite.Link,
		LinkSigner: invite.LinkSigner.Hex(),
		Inviter:    invite.Announcement.PubKey.Hex(),
		EventId:    invite.Announcement.ID.Hex(),
		CreatedAt:  int64(invite.Announcement.CreatedAt),
		Removed:    true,
	}
}
