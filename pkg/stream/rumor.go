package stream

import (
	"encoding/json"

	"github.com/nosuta/nostr"
)

// unmarshalRumor parses a rumor JSON. Rumors are unsigned events; the sig
// field may be absent.
func unmarshalRumor(b []byte, evt *nostr.Event) error {
	return json.Unmarshal(b, evt)
}
