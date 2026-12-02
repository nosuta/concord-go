package giftwrap

import (
	"encoding/json"

	"github.com/nosuta/nostr"
)

// unmarshalEvent parses JSON into an event. The rumor inside a seal is
// unsigned, so signature fields may be absent; encoding/json must not
// reject missing sig.
func unmarshalEvent(b []byte, evt *nostr.Event) error {
	return json.Unmarshal(b, evt)
}

// ReadView is a stream READ view (CORD-01): the address to verify by and
// the conversation key that opens the wraps — no signing secret needed.
type ReadView = struct {
	Address nostr.PubKey
	ConvKey [32]byte
}
