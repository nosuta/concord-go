package rpc

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/nostr"
)

// discoverEntry is the persisted, resolved view of one Discover listing. It is
// stored as JSON so the next session can paint the directory without a relay
// round-trip, mirroring the rail/channel snapshots.
type discoverEntry struct {
	Link         string   `json:"link"`
	LinkSigner   string   `json:"link_signer"`
	Inviter      string   `json:"inviter,omitempty"`
	EventID      string   `json:"event_id,omitempty"`
	CreatedAt    int64    `json:"created_at,omitempty"`
	Community    string   `json:"community,omitempty"`
	Name         string   `json:"name,omitempty"`
	Description  string   `json:"description,omitempty"`
	IconURL      string   `json:"icon_url,omitempty"`
	IconKey      string   `json:"icon_key,omitempty"`
	IconNonce    string   `json:"icon_nonce,omitempty"`
	IconHash     string   `json:"icon_hash,omitempty"`
	BannerURL    string   `json:"banner_url,omitempty"`
	BannerKey    string   `json:"banner_key,omitempty"`
	BannerNonce  string   `json:"banner_nonce,omitempty"`
	BannerHash   string   `json:"banner_hash,omitempty"`
	Relays       []string `json:"relays,omitempty"`
	Owner        string   `json:"owner,omitempty"`
	ChannelCount uint32   `json:"channel_count,omitempty"`
	ExpiresAt    int64    `json:"expires_at,omitempty"`
}

// discoverSnapshot is the persisted directory: the resolved listings loaded so
// far plus the cursor for the next, older page.
type discoverSnapshot struct {
	FetchedAt  int64           `json:"fetched_at"`
	NextCursor int64           `json:"next_cursor,omitempty"`
	Entries    []discoverEntry `json:"entries"`
}

func discoverSnapshotKey(account nostr.PubKey) string {
	return "concord/discover/" + account.Hex()
}

// loadDiscoverSnapshot reads the account's cached directory, or ok=false when
// there is none.
func loadDiscoverSnapshot(ctx context.Context, account nostr.PubKey) (*discoverSnapshot, bool) {
	if state.store == nil || account == (nostr.PubKey{}) {
		return nil, false
	}
	raw, ok, err := state.store.Blob(ctx, discoverSnapshotKey(account))
	if err != nil || !ok {
		return nil, false
	}
	var snap discoverSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return nil, false
	}
	return &snap, true
}

// saveDiscoverSnapshot writes the account's cached directory, stamping the
// fetch time. Best-effort: a failed write just means a cold next start.
func saveDiscoverSnapshot(ctx context.Context, account nostr.PubKey, snap *discoverSnapshot) {
	if state.store == nil || account == (nostr.PubKey{}) || snap == nil {
		return
	}
	snap.FetchedAt = time.Now().UnixMilli()
	encoded, err := json.Marshal(snap)
	if err != nil {
		return
	}
	_ = state.store.PutBlob(ctx, discoverSnapshotKey(account), encoded)
}

// discoverEntryFromProto flattens a resolved listing for persistence.
func discoverEntryFromProto(c *pb.DiscoverCommunity) discoverEntry {
	return discoverEntry{
		Link:         c.Link,
		LinkSigner:   c.LinkSigner,
		Inviter:      c.Inviter,
		EventID:      c.EventId,
		CreatedAt:    c.CreatedAt,
		Community:    c.Community,
		Name:         c.Name,
		Description:  c.Description,
		IconURL:      c.IconUrl,
		IconKey:      c.IconKey,
		IconNonce:    c.IconNonce,
		IconHash:     c.IconHash,
		BannerURL:    c.BannerUrl,
		BannerKey:    c.BannerKey,
		BannerNonce:  c.BannerNonce,
		BannerHash:   c.BannerHash,
		Relays:       c.Relays,
		Owner:        c.Owner,
		ChannelCount: c.ChannelCount,
		ExpiresAt:    c.ExpiresAt,
	}
}

// toProto restores a cached listing to its wire shape.
func (e discoverEntry) toProto() *pb.DiscoverCommunity {
	return &pb.DiscoverCommunity{
		Link:         e.Link,
		LinkSigner:   e.LinkSigner,
		Inviter:      e.Inviter,
		EventId:      e.EventID,
		CreatedAt:    e.CreatedAt,
		Resolved:     true,
		Community:    e.Community,
		Name:         e.Name,
		Description:  e.Description,
		IconUrl:      e.IconURL,
		IconKey:      e.IconKey,
		IconNonce:    e.IconNonce,
		IconHash:     e.IconHash,
		BannerUrl:    e.BannerURL,
		BannerKey:    e.BannerKey,
		BannerNonce:  e.BannerNonce,
		BannerHash:   e.BannerHash,
		Relays:       e.Relays,
		Owner:        e.Owner,
		ChannelCount: e.ChannelCount,
		ExpiresAt:    e.ExpiresAt,
	}
}
