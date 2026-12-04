package client

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"sort"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// SentDirectInvite is one CORD-05 §6 Direct Invite this account sent. A direct
// invite has no addressable coordinate, so it cannot be revoked; the record is
// kept so the sender can see what they sent and re-send it.
type SentDirectInvite struct {
	Community [32]byte
	Recipient nostr.PubKey
	Label     string
	// Channels are the private channels whose keys the invite carried.
	Channels [][32]byte
	At       wire.Millis
}

const sentDirectInvitesKeyPrefix = "concord/sent-direct-invites/"

func sentDirectInvitesKey(account nostr.PubKey) string {
	return sentDirectInvitesKeyPrefix + account.Hex()
}

type sentDirectInviteJSON struct {
	Community string   `json:"community"`
	Recipient string   `json:"recipient"`
	Label     string   `json:"label,omitempty"`
	Channels  []string `json:"channels,omitempty"`
	At        int64    `json:"at"`
}

// SentDirectInvites returns the direct invites this account sent, newest first,
// one row per (community, recipient): a re-send refreshes the row instead of
// accumulating duplicates.
func (c *Client) SentDirectInvites(ctx context.Context, account nostr.PubKey) ([]SentDirectInvite, error) {
	if c.cfg.Store == nil {
		return nil, nil
	}
	raw, ok, err := c.cfg.Store.Blob(ctx, sentDirectInvitesKey(account))
	if err != nil || !ok {
		return nil, err
	}
	var records []sentDirectInviteJSON
	if err := json.Unmarshal(raw, &records); err != nil {
		return nil, err
	}
	out := make([]SentDirectInvite, 0, len(records))
	for _, rec := range records {
		community, err := parseHex32(rec.Community)
		if err != nil {
			continue
		}
		recipient, err := nostr.PubKeyFromHex(rec.Recipient)
		if err != nil {
			continue
		}
		channels := make([][32]byte, 0, len(rec.Channels))
		for _, h := range rec.Channels {
			id, err := parseHex32(h)
			if err != nil {
				continue
			}
			channels = append(channels, id)
		}
		out = append(out, SentDirectInvite{
			Community: community,
			Recipient: recipient,
			Label:     rec.Label,
			Channels:  channels,
			At:        wire.Millis(rec.At),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].At != out[j].At {
			return out[i].At > out[j].At
		}
		return out[i].Recipient.Hex() < out[j].Recipient.Hex()
	})
	return out, nil
}

// recordSentDirectInvite upserts one sent invite, keyed by community and
// recipient. It is bookkeeping: a failure never fails the send itself.
func (c *Client) recordSentDirectInvite(ctx context.Context, account nostr.PubKey, sent SentDirectInvite) error {
	if c.cfg.Store == nil {
		return nil
	}
	var records []sentDirectInviteJSON
	if raw, ok, err := c.cfg.Store.Blob(ctx, sentDirectInvitesKey(account)); err != nil {
		return err
	} else if ok {
		if err := json.Unmarshal(raw, &records); err != nil {
			records = nil
		}
	}
	channels := make([]string, 0, len(sent.Channels))
	for _, id := range sent.Channels {
		channels = append(channels, hex.EncodeToString(id[:]))
	}
	rec := sentDirectInviteJSON{
		Community: hex.EncodeToString(sent.Community[:]),
		Recipient: sent.Recipient.Hex(),
		Label:     sent.Label,
		Channels:  channels,
		At:        int64(sent.At),
	}
	updated := false
	for i := range records {
		if records[i].Community == rec.Community && records[i].Recipient == rec.Recipient {
			records[i] = rec
			updated = true
			break
		}
	}
	if !updated {
		records = append(records, rec)
	}
	encoded, err := json.Marshal(records)
	if err != nil {
		return err
	}
	return c.cfg.Store.PutBlob(ctx, sentDirectInvitesKey(account), encoded)
}
