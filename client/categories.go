package client

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// Categories returns the folded vsk 15 Categories in sidebar display order:
// position rank key, then name, then category id. A frontend uses it with
// ChannelCategory to group the channel list; the Category itself carries no
// membership list (CORD-03 §4).
func (s *Session) Categories() []community.Category {
	s.mu.Lock()
	out := make([]community.Category, 0, len(s.state.Categories))
	for _, cat := range s.state.Categories {
		if !cat.Deleted {
			out = append(out, cat)
		}
	}
	s.mu.Unlock()
	sort.SliceStable(out, func(i, j int) bool { return categoryLess(out[i], out[j]) })
	return out
}

func categoryLess(a, b community.Category) bool {
	if a.Position != b.Position {
		return a.Position < b.Position
	}
	if a.Name != b.Name {
		return a.Name < b.Name
	}
	return bytes.Compare(a.CategoryID[:], b.CategoryID[:]) < 0
}

// Category returns one folded Category by id.
func (s *Session) Category(id [32]byte) (community.Category, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cat, ok := s.state.Categories[id]
	return cat, ok && !cat.Deleted
}

// ChannelCategory returns the id of the Category a channel belongs to, or the
// zero id when the channel is uncategorized.
func (s *Session) ChannelCategory(id [32]byte) [32]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Channel[id].CategoryID()
}

var errCategoryLimit = errors.New("client: community has reached the 100-category limit")

// CreateCategory publishes a genesis vsk 15 edition and returns the created
// Category. A caller that leaves Position empty gets a rank key below every
// existing Category, matching CreateRole's placement rule.
func (s *Session) CreateCategory(ctx context.Context, cat community.Category, at wire.Millis) (community.Category, error) {
	ts, err := timestamp(at)
	if err != nil {
		return community.Category{}, err
	}
	id, err := community.NewCategoryID()
	if err != nil {
		return community.Category{}, err
	}
	cat.CategoryID = id
	cat.Deleted = false
	s.mu.Lock()
	if len(s.state.Categories) >= community.MaxCategories {
		s.mu.Unlock()
		return community.Category{}, errCategoryLimit
	}
	if cat.Position == "" {
		lowest := ""
		for _, existing := range s.state.Categories {
			if existing.Position != "" && (lowest == "" || existing.Position < lowest) {
				lowest = existing.Position
			}
		}
		cat.Position, err = community.BetweenRank("", lowest)
	}
	cid := s.communityID
	s.mu.Unlock()
	if err != nil {
		return community.Category{}, err
	}
	rumor, err := s.buildControl(func(vac *community.Vac) (nostr.Event, error) {
		return community.CategoryRumor(s.account, cat, 1, nil, vac, community.EditionBinding(cid), ts)
	})
	if err != nil {
		return community.Category{}, err
	}
	if _, err := s.PublishControl(ctx, rumor); err != nil {
		return cat, err
	}
	return cat, nil
}

// UpdateCategory republishes a Category, preserving fields the caller did not
// name from the folded head so a rename cannot drop a position or a foreign
// top-level field (CORD-02 §6).
func (s *Session) UpdateCategory(ctx context.Context, cat community.Category, at wire.Millis) error {
	ts, err := timestamp(at)
	if err != nil {
		return err
	}
	s.mu.Lock()
	head, hash, ok := s.state.Fold.Head(cat.CategoryID)
	s.mu.Unlock()
	if !ok {
		return ErrNoEditionHead
	}
	prior, err := community.DecodeCategory(head.Content)
	if err != nil {
		return err
	}
	if cat.Name == "" {
		cat.Name = prior.Name
	}
	if cat.Position == "" {
		cat.Position = prior.Position
	}
	cat.Extra = mergeRawFields(prior.Extra, cat.Extra)
	cat.CategoryID = head.EID
	cat.Deleted = false
	rumor, err := s.buildControl(func(vac *community.Vac) (nostr.Event, error) {
		return community.CategoryRumor(s.account, cat, head.Version+1, &hash, vac, community.EditionBinding(s.communityID), ts)
	})
	if err != nil {
		return err
	}
	_, err = s.PublishControl(ctx, rumor)
	return err
}

// DeleteCategory publishes the terminal vsk 15 tombstone. ACLs scoped to the
// Category survive the deletion (CORD-03 §4); only the entity disappears from
// the sidebar.
func (s *Session) DeleteCategory(ctx context.Context, catID [32]byte, at wire.Millis) error {
	ts, err := timestamp(at)
	if err != nil {
		return err
	}
	s.mu.Lock()
	head, hash, ok := s.state.Fold.Head(catID)
	s.mu.Unlock()
	if !ok {
		return ErrNoEditionHead
	}
	prior, err := community.DecodeCategory(head.Content)
	if err != nil {
		return err
	}
	prior.CategoryID = catID
	prior.Deleted = true
	rumor, err := s.buildControl(func(vac *community.Vac) (nostr.Event, error) {
		return community.CategoryRumor(s.account, prior, head.Version+1, &hash, vac, community.EditionBinding(s.communityID), ts)
	})
	if err != nil {
		return err
	}
	_, err = s.PublishControl(ctx, rumor)
	return err
}

// MoveCategory places catID between two sibling Categories (zero ids mean the
// start/end) by minting a rank key. Categories without a rank key — for
// example ones written by an older client — are backfilled once, in display
// order, before the move.
func (s *Session) MoveCategory(ctx context.Context, catID, before, after [32]byte, at wire.Millis) error {
	if catID == before || catID == after {
		return fmt.Errorf("client: cannot move a category next to itself")
	}
	if err := s.Load(ctx); err != nil && !errors.Is(err, ErrNoStore) {
		return err
	}
	for attempt := 0; attempt < 3; attempt++ {
		keys, ordered, err := s.categoryOrderKeys()
		if err != nil {
			return err
		}
		if !containsID(ordered, catID) {
			return ErrNoEditionHead
		}
		if len(keys) == len(ordered) {
			beforeKey, afterKey := "", ""
			if before != ([32]byte{}) {
				var ok bool
				if beforeKey, ok = keys[before]; !ok {
					return fmt.Errorf("client: unknown before category %x", before)
				}
			}
			if after != ([32]byte{}) {
				var ok bool
				if afterKey, ok = keys[after]; !ok {
					return fmt.Errorf("client: unknown after category %x", after)
				}
			}
			key, err := community.BetweenRank(beforeKey, afterKey)
			if err == nil {
				cat, ok := s.Category(catID)
				if !ok {
					return ErrNoEditionHead
				}
				cat.Position = key
				return s.UpdateCategory(ctx, cat, at)
			}
			if !errors.Is(err, community.ErrRankSpace) || (before != ([32]byte{}) && after != ([32]byte{})) {
				return err
			}
		}
		// Backfill: assign evenly spaced rank keys in display order. This also
		// opens room at either end when the neighbour's key cannot be divided.
		if err := s.backfillCategoryPositions(ctx, ordered, at); err != nil {
			return err
		}
	}
	return fmt.Errorf("client: could not assign category rank keys")
}

// categoryOrderKeys snapshots folded Categories in display order together with
// the rank key each already carries.
func (s *Session) categoryOrderKeys() (map[[32]byte]string, [][32]byte, error) {
	cats := s.Categories()
	keys := make(map[[32]byte]string, len(cats))
	order := make([][32]byte, 0, len(cats))
	for _, cat := range cats {
		order = append(order, cat.CategoryID)
		if cat.Position != "" {
			keys[cat.CategoryID] = cat.Position
		}
	}
	return keys, order, nil
}

func (s *Session) backfillCategoryPositions(ctx context.Context, order [][32]byte, at wire.Millis) error {
	key := ""
	for _, id := range order {
		next, err := community.BetweenRank(key, "")
		if err != nil {
			return err
		}
		key = next
		cat, ok := s.Category(id)
		if !ok {
			continue
		}
		cat.Position = next
		if err := s.UpdateCategory(ctx, cat, at); err != nil {
			return err
		}
	}
	return nil
}

// SetChannelCategory assigns a channel to a Category, or clears the assignment
// when catID is the zero id. Unlike UpdateChannel it restates the exact top-level
// field set, so clearing actually removes `category` from the edition instead
// of merging the old value back in.
func (s *Session) SetChannelCategory(ctx context.Context, chID, catID [32]byte, at wire.Millis) error {
	s.mu.Lock()
	meta, ok := s.state.Channel[chID]
	name := s.channelNameLocked(chID)
	s.mu.Unlock()
	if !ok || meta.Deleted {
		return ErrUnknownChannel
	}
	if catID != ([32]byte{}) {
		if _, ok := s.Category(catID); !ok {
			return fmt.Errorf("client: unknown category %x", catID)
		}
	}
	extra := make(map[string]json.RawMessage, len(meta.Extra)+1)
	for k, v := range meta.Extra {
		extra[k] = v
	}
	if catID == ([32]byte{}) {
		delete(extra, "category")
	} else {
		raw, err := json.Marshal(hex.EncodeToString(catID[:]))
		if err != nil {
			return err
		}
		extra["category"] = raw
	}
	def := community.ChannelDefinition{
		Name:    name,
		Private: meta.Private,
		Custom:  meta.Custom,
		Extra:   extra,
	}
	_, err := s.updateChannel(ctx, chID, def, at, false)
	return err
}
