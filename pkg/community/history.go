package community

import (
	"encoding/hex"
	"encoding/json"
	"math"

	"github.com/nosuta/concord-go/pkg/ckdf"
	"github.com/nosuta/nostr"
)

// HistoryField is the CORD-03 §2 ChannelMetadata field that publishes a
// Channel's earlier Chat Planes, each as [epoch, "<64-hex group secret>"].
const HistoryField = "history"

// MaxPublishedHistory is the most earlier planes a Channel edition publishes.
const MaxPublishedHistory = 128

// maxSafeEpoch is JavaScript's maximum safe integer, the ceiling CORD-03 §2
// puts on a published plane's epoch.
const maxSafeEpoch = 1<<53 - 1

// HistoryPlane is one earlier Chat Plane published in a Channel's metadata.
// The secret in the metadata IS the group secret (CORD-03 §2), not a seed to
// derive one from, so the caller reads it directly as Address + ConvKey.
type HistoryPlane struct {
	Epoch   uint64
	Address nostr.PubKey
	ConvKey [32]byte
}

// PublishedHistory decodes a Channel's CORD-03 §2 `history` field. Malformed
// entries name nothing and are skipped; at most MaxPublishedHistory valid
// entries are returned, matching Armada and Vector.
func PublishedHistory(meta ChannelMetadata) []HistoryPlane {
	raw, ok := meta.Extra[HistoryField]
	if !ok || len(raw) == 0 {
		return nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil
	}
	out := make([]HistoryPlane, 0, len(entries))
	for _, rawEntry := range entries {
		if len(out) >= MaxPublishedHistory {
			break
		}
		var entry []json.RawMessage
		if err := json.Unmarshal(rawEntry, &entry); err != nil || len(entry) != 2 {
			continue
		}
		epoch, ok := decodeHistoryEpoch(entry[0])
		if !ok {
			continue
		}
		var secretHex string
		if err := json.Unmarshal(entry[1], &secretHex); err != nil || len(secretHex) != 64 {
			continue
		}
		secret, err := hex.DecodeString(secretHex)
		if err != nil {
			continue
		}
		key, err := ckdf.GroupKeyFromSecret(secret)
		if err != nil {
			continue
		}
		out = append(out, HistoryPlane{
			Epoch:   epoch,
			Address: key.PublicKey,
			ConvKey: key.ConvKey,
		})
	}
	return out
}

func decodeHistoryEpoch(raw json.RawMessage) (uint64, bool) {
	// Reject JSON null explicitly: unmarshalling it into float64 succeeds as 0.
	if string(raw) == "null" {
		return 0, false
	}
	var number float64
	if err := json.Unmarshal(raw, &number); err != nil {
		return 0, false
	}
	if math.IsNaN(number) || math.IsInf(number, 0) || number < 0 || number > maxSafeEpoch || math.Trunc(number) != number {
		return 0, false
	}
	return uint64(number), true
}
