package client

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
)

func TestCategoryLifecycle(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()

	first, err := session.CreateCategory(ctx, community.Category{Name: "APPS"}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create first category: %v", err)
	}
	second, err := session.CreateCategory(ctx, community.Category{Name: "LOUNGE"}, 1_700_000_001_000)
	if err != nil {
		t.Fatalf("create second category: %v", err)
	}
	if first.Position == "" || second.Position == "" || first.Position == second.Position {
		t.Fatalf("positions = %q, %q", first.Position, second.Position)
	}
	// A new category is minted with a key below the current lowest, so the
	// second one sorts first.
	listed := session.Categories()
	if len(listed) != 2 || listed[0].CategoryID != second.CategoryID || listed[1].CategoryID != first.CategoryID {
		t.Fatalf("category order = %#v", listed)
	}

	head, hash, ok := session.state.Fold.Head(first.CategoryID)
	if !ok || head.VSK != community.VSKCategory || !head.Marked || head.Version != 1 ||
		hash == ([32]byte{}) {
		t.Fatalf("category head = %#v %x (ok=%v)", head, hash, ok)
	}

	// A rename that does not name a position must keep it (CORD-03 §4).
	if err := session.UpdateCategory(ctx, community.Category{CategoryID: first.CategoryID, Name: "Apps"}, 1_700_000_002_000); err != nil {
		t.Fatalf("rename category: %v", err)
	}
	got, ok := session.Category(first.CategoryID)
	if !ok || got.Name != "Apps" || got.Position != first.Position {
		t.Fatalf("renamed category = %#v", got)
	}

	// Moving below the other category mints a new rank key.
	if err := session.MoveCategory(ctx, first.CategoryID, second.CategoryID, ([32]byte{}), 1_700_000_003_000); err != nil {
		t.Fatalf("move category: %v", err)
	}
	listed = session.Categories()
	if len(listed) != 2 || listed[0].CategoryID != second.CategoryID || listed[1].CategoryID != first.CategoryID {
		t.Fatalf("category order after move = %#v", listed)
	}

	// Moving back to the top must backfill when the leading key cannot be
	// subdivided (e.g. "1").
	if err := session.MoveCategory(ctx, first.CategoryID, ([32]byte{}), second.CategoryID, 1_700_000_003_500); err != nil {
		t.Fatalf("move category to top: %v", err)
	}
	listed = session.Categories()
	if listed[0].CategoryID != first.CategoryID {
		t.Fatalf("category order after move to top = %#v", listed)
	}

	// Deletion is terminal: the id cannot be revived by another edition.
	if err := session.DeleteCategory(ctx, first.CategoryID, 1_700_000_004_000); err != nil {
		t.Fatalf("delete category: %v", err)
	}
	if _, ok := session.Category(first.CategoryID); ok {
		t.Fatalf("deleted category is still listed")
	}
	if err := session.UpdateCategory(ctx, community.Category{CategoryID: first.CategoryID, Name: "revived"}, 1_700_000_005_000); !errors.Is(err, community.ErrCategoryDeleted) {
		t.Fatalf("reviving a category: got %v, want ErrCategoryDeleted", err)
	}
}

func TestSetChannelCategory(t *testing.T) {
	_, session := newOwnerSession(t)
	ctx := context.Background()

	cat, err := session.CreateCategory(ctx, community.Category{Name: "APPS"}, 1_700_000_000_000)
	if err != nil {
		t.Fatalf("create category: %v", err)
	}
	ch, err := session.CreateChannel(ctx, community.ChannelDefinition{
		Name: "general",
		Extra: map[string]json.RawMessage{
			"view": json.RawMessage(`"forum"`),
		},
	}, 1_700_000_001_000)
	if err != nil {
		t.Fatalf("create channel: %v", err)
	}
	if err := session.SetChannelCategory(ctx, ch.ID, cat.CategoryID, 1_700_000_002_000); err != nil {
		t.Fatalf("set channel category: %v", err)
	}
	if got := session.ChannelCategory(ch.ID); got != cat.CategoryID {
		t.Fatalf("channel category = %x, want %x", got, cat.CategoryID)
	}
	if view := session.ChannelView(ch.ID); view != "forum" {
		t.Fatalf("view after assignment = %q, want forum", view)
	}

	// Clearing removes the field from the new edition instead of merging the
	// old value back in (CORD-03 §2).
	if err := session.SetChannelCategory(ctx, ch.ID, ([32]byte{}), 1_700_000_003_000); err != nil {
		t.Fatalf("clear channel category: %v", err)
	}
	if got := session.ChannelCategory(ch.ID); got != ([32]byte{}) {
		t.Fatalf("channel category after clear = %x, want zero", got)
	}
	meta, ok := session.ChannelMetadata(ch.ID)
	if !ok {
		t.Fatalf("channel metadata missing")
	}
	if _, present := meta.Extra["category"]; present {
		t.Fatalf("category field survived clear: %#v", meta.Extra)
	}
}
