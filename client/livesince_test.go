package client

import (
	"context"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/store"
	"github.com/nosuta/nostr"
)

// TestLiveSinceForScope covers the live-subscription start point that keeps a
// community open from re-downloading and re-decrypting its whole Control and
// Guestbook planes: a synced plane (state or Chat) resumes from the persisted
// sync cursor, while a plane with no completed sync stays live-only.
func TestLiveSinceForScope(t *testing.T) {
	pool := newFakePool()
	mem := store.NewMemStore()
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	c, err := New(Config{Pool: pool, Store: mem})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	owner, _ := c.AddAccount(nostr.SecretKey{7})
	session, err := c.CreateCommunity(owner, CommunityOptions{})
	if err != nil {
		t.Fatalf("create community: %v", err)
	}

	scopes, err := session.scopes()
	if err != nil {
		t.Fatalf("scopes: %v", err)
	}
	var control, guestbook planeScope
	for _, sc := range scopes {
		// The dissolution and rekey scopes default to PlaneControl (plane 0);
		// pick the real Control scope only.
		switch {
		case sc.plane == community.PlaneControl && !sc.dissolved && !sc.rekey:
			control = sc
		case sc.plane == community.PlaneGuestbook:
			guestbook = sc
		}
	}
	if control.address == nostr.ZeroPK {
		t.Fatal("no control scope")
	}
	if guestbook.address == nostr.ZeroPK {
		t.Fatal("no guestbook scope")
	}

	// No cursor yet: a state plane falls back to the live-only floor so it does
	// not duplicate the initial SyncState backfill.
	wantLiveOnly := liveOnlySince(session.liveSince)
	if got := session.liveSinceForScope(ctx, control); got != wantLiveOnly {
		t.Fatalf("control with no cursor = %d, want live-only %d", got, wantLiveOnly)
	}
	if got := session.liveSinceForScope(ctx, guestbook); got != wantLiveOnly {
		t.Fatalf("guestbook with no cursor = %d, want live-only %d", got, wantLiveOnly)
	}

	// With a completed sync cursor, a state plane resumes just below it (minus
	// the sync overlap), so the live stream catches up without a full backfill.
	const cursor = nostr.Timestamp(1_800_000_000)
	overlap := nostr.Timestamp(store.DefaultOverlap / time.Second)
	for _, sc := range []planeScope{control, guestbook} {
		if err := mem.SetCursor(ctx, session.scope(sc.address), cursor); err != nil {
			t.Fatalf("set cursor: %v", err)
		}
		if got, want := session.liveSinceForScope(ctx, sc), cursor-overlap; got != want {
			t.Fatalf("plane %v since = %d, want cursor-overlap %d", sc.plane, got, want)
		}
	}

	// Chat resumes from its cursor when one exists (a channel sync stored
	// the newest page and advanced it), so resubscribes do not replay the
	// session's whole chat traffic; without a cursor it stays live-only.
	chat := planeScope{plane: community.PlaneChat, channel: [32]byte{1}, hasChannel: true, address: nostr.PubKey{9}}
	if got := session.liveSinceForScope(ctx, chat); got != wantLiveOnly {
		t.Fatalf("chat with no cursor = %d, want live-only %d", got, wantLiveOnly)
	}
	if err := mem.SetCursor(ctx, session.scope(chat.address), cursor); err != nil {
		t.Fatalf("set chat cursor: %v", err)
	}
	if got := session.liveSinceForScope(ctx, chat); got != cursor-overlap {
		t.Fatalf("chat since = %d, want cursor-overlap %d", got, cursor-overlap)
	}
}
