package rpc

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/nosuta/concord-go/client"
	"github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/nostr"
)

// channelEntry is the persisted, folded channel-list view of one community. It
// is stored as JSON so the next launch can paint the sidebar without folding the
// control plane. Effective permissions are deliberately absent: they depend on
// the active account's live standing and are re-decorated on every List.
type channelEntry struct {
	Id                string   `json:"id"`
	Name              string   `json:"name,omitempty"`
	Private           bool     `json:"private,omitempty"`
	Epoch             uint64   `json:"epoch,omitempty"`
	LastMessageAt     uint64   `json:"lastMessageAt,omitempty"`
	VoiceParticipants []string `json:"voiceParticipants,omitempty"`
	Order             string   `json:"order,omitempty"`
	View              string   `json:"view,omitempty"`
	Category          string   `json:"category,omitempty"`
	SyncCategory      string   `json:"syncCategory,omitempty"`
}

// categoryEntry is the cached form of a vsk 15 sidebar group.
type categoryEntry struct {
	Id       string `json:"id"`
	Name     string `json:"name,omitempty"`
	Position string `json:"position,omitempty"`
}

// channelSnapshotVersion is bumped when the cached channel shape or its
// filtering semantics change so a stale on-disk snapshot is ignored once and
// recomputed. v2 added sync_category (vsk 17 inheritance); v3 discards
// snapshots persisted from a filtered List (they permanently lost channels a
// transient zero permission mask had hidden).
const channelSnapshotVersion = 3

// channelSnapshot is the on-disk form of the channel list. The version guard
// makes an older cached shape (or the pre-category bare array) miss once.
type channelSnapshot struct {
	Version    int             `json:"version,omitempty"`
	Channels   []channelEntry  `json:"channels"`
	Categories []categoryEntry `json:"categories,omitempty"`
}

func channelSnapshotKey(account nostr.PubKey, community [32]byte) string {
	return "concord/channels/" + account.Hex() + "/" + hex.EncodeToString(community[:])
}

// invalidateChannelSnapshot drops one community's cached channel list so the next
// List recomputes it. It takes a.mu.
func (a *app) invalidateChannelSnapshot(ctx context.Context, account nostr.PubKey, community [32]byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.store == nil || account == (nostr.PubKey{}) {
		return
	}
	_ = a.store.DeleteBlob(ctx, channelSnapshotKey(account, community))
}

func channelEntries(channels []*pb.ChannelInfo) []channelEntry {
	entries := make([]channelEntry, 0, len(channels))
	for _, c := range channels {
		entries = append(entries, channelEntry{
			Id:                c.Id,
			Name:              c.Name,
			Private:           c.Private,
			Epoch:             c.Epoch,
			LastMessageAt:     c.LastMessageAt,
			VoiceParticipants: c.VoiceParticipants,
			Order:             c.Order,
			View:              c.View,
			Category:          c.Category,
			SyncCategory:      c.SyncCategory,
		})
	}
	return entries
}

func categoryEntries(categories []*pb.CategoryInfo) []categoryEntry {
	entries := make([]categoryEntry, 0, len(categories))
	for _, c := range categories {
		entries = append(entries, categoryEntry{Id: c.Id, Name: c.Name, Position: c.Position})
	}
	return entries
}

func loadChannelSnapshot(ctx context.Context, account nostr.PubKey, community [32]byte) ([]*pb.ChannelInfo, []*pb.CategoryInfo, bool) {
	if state.store == nil {
		return nil, nil, false
	}
	raw, ok, err := state.store.Blob(ctx, channelSnapshotKey(account, community))
	if err != nil || !ok || len(raw) == 0 {
		return nil, nil, false
	}
	var snap channelSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil ||
		snap.Version != channelSnapshotVersion || len(snap.Channels) == 0 {
		return nil, nil, false
	}
	out := make([]*pb.ChannelInfo, 0, len(snap.Channels))
	for _, e := range snap.Channels {
		out = append(out, &pb.ChannelInfo{
			Id:                e.Id,
			Name:              e.Name,
			Private:           e.Private,
			Epoch:             e.Epoch,
			LastMessageAt:     e.LastMessageAt,
			VoiceParticipants: e.VoiceParticipants,
			Order:             e.Order,
			View:              e.View,
			Category:          e.Category,
			SyncCategory:      e.SyncCategory,
		})
	}
	cats := make([]*pb.CategoryInfo, 0, len(snap.Categories))
	for _, e := range snap.Categories {
		cats = append(cats, &pb.CategoryInfo{Id: e.Id, Name: e.Name, Position: e.Position})
	}
	return out, cats, true
}

func persistChannelSnapshot(ctx context.Context, account nostr.PubKey, community [32]byte, channels []*pb.ChannelInfo, categories []*pb.CategoryInfo) {
	if state.store == nil {
		return
	}
	encoded, err := json.Marshal(channelSnapshot{
		Version:    channelSnapshotVersion,
		Channels:   channelEntries(channels),
		Categories: categoryEntries(categories),
	})
	if err != nil {
		return
	}
	_ = state.store.PutBlob(ctx, channelSnapshotKey(account, community), encoded)
}

// buildChannels folds the session's channels into wire entries with the
// store-derived unread input and live call participants. It returns every
// held channel: visibility is applied when serving List, never when persisting
// the snapshot, because a permission mask computed before the fold can be
// transiently zero and must not erase the channel from the cache.
func buildChannels(ctx context.Context, engine *client.Client, session *client.Session) []*pb.ChannelInfo {
	channels := session.OrderedChannels()
	out := make([]*pb.ChannelInfo, 0, len(channels))
	for _, ch := range channels {
		info := channelInfo(session, ch)
		// LatestMessageAt is the store-derived unread input: the UI compares it
		// against its persisted read marker. It is deliberately independent of
		// backfilled MessageEvents, which GUI-26 stopped emitting.
		if at, ok, err := session.LatestMessageAt(ctx, ch.ID); err == nil && ok {
			info.LastMessageAt = uint64(at)
		}
		// Voice participants seed the sidebar's voice indicator; live changes
		// arrive as PresenceEvents (GUI-20).
		for _, p := range session.CallParticipants(ch.ID, engine.Now()) {
			info.VoiceParticipants = append(info.VoiceParticipants, p.Author.Hex())
		}
		out = append(out, info)
	}
	return out
}

// buildCategories projects the folded vsk 15 groups into wire entries, in the
// engine's display order (position, then name, then id).
func buildCategories(session *client.Session) []*pb.CategoryInfo {
	cats := session.Categories()
	out := make([]*pb.CategoryInfo, 0, len(cats))
	for _, cat := range cats {
		out = append(out, &pb.CategoryInfo{
			Id:       hex.EncodeToString(cat.CategoryID[:]),
			Name:     cat.Name,
			Position: cat.Position,
		})
	}
	return out
}

// sameChannels reports whether two channel/category snapshots render the same
// values. Category-only changes must invalidate the cache too, or a rename
// would never reach the sidebar on a warm open.
func sameChannels(a, b []*pb.ChannelInfo, ca, cb []*pb.CategoryInfo) bool {
	ra, _ := json.Marshal(channelEntries(a))
	rb, _ := json.Marshal(channelEntries(b))
	if string(ra) != string(rb) {
		return false
	}
	ja, _ := json.Marshal(categoryEntries(ca))
	jb, _ := json.Marshal(categoryEntries(cb))
	return string(ja) == string(jb)
}

// reconcileChannelAsync recomputes one community's channel snapshot in the
// background after List served a cached one, persists it, and announces a Ready
// event when the list changed so the sidebar reloads. The per-community cooldown
// bounds the reload loop.
func (a *app) reconcileChannelAsync(engine *client.Client, session *client.Session, community [32]byte) {
	account := session.Account()
	key := channelSnapshotKey(account, community)
	a.mu.Lock()
	if !a.ready || engine == nil || a.engine != engine {
		a.mu.Unlock()
		return
	}
	if a.channelSyncing == nil {
		a.channelSyncing = map[string]bool{}
	}
	if a.channelSyncedAt == nil {
		a.channelSyncedAt = map[string]time.Time{}
	}
	if a.channelSyncing[key] {
		a.mu.Unlock()
		return
	}
	if last, ok := a.channelSyncedAt[key]; ok && time.Since(last) < railReconcileInterval {
		a.mu.Unlock()
		return
	}
	a.channelSyncing[key] = true
	a.channelSyncedAt[key] = time.Now()
	a.mu.Unlock()

	go func() {
		defer func() {
			a.mu.Lock()
			delete(a.channelSyncing, key)
			a.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), railReconcileTimeout)
		defer cancel()
		loadCtx, loadCancel := context.WithTimeout(ctx, sessionLoadTimeout)
		_ = session.Load(loadCtx)
		loadCancel()
		previous, previousCategories, _ := loadChannelSnapshot(ctx, account, community)
		out := buildChannels(ctx, engine, session)
		categories := buildCategories(session)
		persistChannelSnapshot(ctx, account, community, out, categories)
		if sameChannels(previous, out, previousCategories, categories) {
			return
		}
		a.mu.Lock()
		current := a.ready && a.engine == engine
		a.mu.Unlock()
		if !current {
			return
		}
		engine.Bus().Publish(client.ReadyEvent{
			Community: community,
			Account:   account,
			Channels:  session.ActiveChannels(),
		})
	}()
}
