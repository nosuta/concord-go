package rpc

import (
	"context"
	"time"

	"github.com/nosuta/concord-go/client"
	"github.com/nosuta/concord-go/gui/pb"
)

// emojiFavoritesTimeout bounds a NIP-51 emoji list resolution. It matches the
// profile lookup budget: the engine may make two relay hops (the list, then the
// referenced sets), so a shorter wait would leave a slow relay looking like an
// empty favorites list.
const emojiFavoritesTimeout = 12 * time.Second

// EmojiServer implements EmojiRPCHandler. Favorites are read from the account's
// own NIP-51 list; no protocol logic lives here.
type EmojiServer struct{}

// ListEmojiFavorites returns the account's NIP-51 emoji list and the kind-30030
// sets it references, flattened for a composer suggestion popup.
func (s *EmojiServer) ListEmojiFavorites(ctx context.Context, req *pb.ListEmojiFavoritesRequest) (*pb.ListEmojiFavoritesResponse, error) {
	engine, account, _, err := state.engineSnapshot(ctx, req.Account)
	if err != nil {
		return nil, err
	}
	fetchCtx, cancel := context.WithTimeout(ctx, emojiFavoritesTimeout)
	defer cancel()
	favorites, err := engine.EmojiFavorites(fetchCtx, account)
	if err != nil {
		return nil, err
	}
	out := &pb.ListEmojiFavoritesResponse{
		Emojis:    emojisToProto(favorites.Emojis),
		Addresses: favorites.Addresses,
	}
	for _, set := range favorites.Sets {
		out.Sets = append(out.Sets, &pb.EmojiSet{
			Author:     set.Author.Hex(),
			Identifier: set.Identifier,
			Title:      set.Title,
			Emojis:     emojisToProto(set.Emojis),
		})
	}
	return out, nil
}

// SetPackFavorite adds or removes a kind-30030 pack pointer from the account's
// NIP-51 emoji list (kind 10030), so a pack preview's star persists across
// clients.
func (s *EmojiServer) SetPackFavorite(ctx context.Context, req *pb.SetEmojiPackFavoriteRequest) (*pb.SetEmojiPackFavoriteResponse, error) {
	engine, account, _, err := state.engineSnapshot(ctx, req.Account)
	if err != nil {
		return nil, err
	}
	fetchCtx, cancel := context.WithTimeout(ctx, emojiFavoritesTimeout)
	defer cancel()
	if err := engine.SetEmojiPackFavorite(fetchCtx, account, req.Naddr, req.Favorite, engine.Now()); err != nil {
		return nil, err
	}
	address, err := client.EmojiSetAddressFromNaddr(req.Naddr)
	if err != nil {
		return nil, err
	}
	return &pb.SetEmojiPackFavoriteResponse{
		Favorite: req.Favorite,
		Address:  address,
	}, nil
}

// emojisFromProto maps the wire definitions a send request carries to the
// engine's NIP-30 type. The engine validates and filters them again, so a
// malformed frontend value cannot smuggle a tag through.
func emojisFromProto(emojis []*pb.Emoji) []client.CustomEmoji {
	if len(emojis) == 0 {
		return nil
	}
	out := make([]client.CustomEmoji, 0, len(emojis))
	for _, emoji := range emojis {
		out = append(out, client.CustomEmoji{
			Shortcode: emoji.GetShortcode(),
			URL:       emoji.GetUrl(),
		})
	}
	return out
}
