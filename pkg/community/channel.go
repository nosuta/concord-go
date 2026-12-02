package community

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/nosuta/nostr"
)

var (
	// ErrChannelDefinition reports a malformed or out-of-bounds definition.
	ErrChannelDefinition = errors.New("community: invalid channel definition")
	// ErrChannelDeleted reports an edit to a terminally deleted channel
	// (CORD-03 §2): the id is never reused.
	ErrChannelDeleted = errors.New("community: channel deletion is terminal")
)

// NewChannelID mints the random 32-byte channel_id a new Channel is created
// with (CORD-03 §2). The id never changes across visibility conversions.
func NewChannelID() ([32]byte, error) { return randomID() }

// NewChannelKey mints the independent secret of a newly privatised Channel
// (CORD-03 §2).
func NewChannelKey() ([32]byte, error) { return randomID() }

func randomID() ([32]byte, error) {
	var out [32]byte
	if _, err := rand.Read(out[:]); err != nil {
		return out, err
	}
	if out == ([32]byte{}) {
		return out, errors.New("community: random id was zero")
	}
	return out, nil
}

// ChannelDefinition is the full content of a vsk 2 edition: every edit
// restates the whole definition, so a rename or visibility flip is a
// convergent versioned edition rather than a new Channel (CORD-03 §2).
type ChannelDefinition struct {
	Name    string
	Private bool
	Deleted bool
	Custom  map[string]json.RawMessage
	// Extra carries top-level fields this revision does not interpret (view,
	// topic, position, category, and whatever a later revision adds),
	// verbatim. Encode appends them so an editor cannot strip another
	// client's metadata (CORD-02 §6). Known fields are ignored here: the
	// typed fields above are the authority.
	Extra map[string]json.RawMessage
}

type channelDefinitionJSON struct {
	Name    string                     `json:"name"`
	Private bool                       `json:"private"`
	Deleted bool                       `json:"deleted,omitempty"`
	Custom  map[string]json.RawMessage `json:"custom,omitempty"`
}

// Encode validates and renders the entity content.
func (d ChannelDefinition) Encode() ([]byte, error) {
	if len(d.Name) == 0 || len(d.Name) > MaxMetadataName {
		return nil, fmt.Errorf("%w: name missing or exceeds %d bytes", ErrChannelDefinition, MaxMetadataName)
	}
	base, err := json.Marshal(channelDefinitionJSON{
		Name:    d.Name,
		Private: d.Private,
		Deleted: d.Deleted,
		Custom:  d.Custom,
	})
	if err != nil {
		return nil, err
	}
	return appendChannelExtra(base, d.Extra)
}

// appendChannelExtra splices unknown top-level fields into an already encoded
// definition object. Keys are sorted so two encodes of one state agree; names
// this revision defines are skipped, since the typed fields already carry
// them.
func appendChannelExtra(base []byte, extra map[string]json.RawMessage) ([]byte, error) {
	names := make([]string, 0, len(extra))
	for name := range extra {
		if _, known := channelDefinitionFields[name]; known {
			continue
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return base, nil
	}
	sort.Strings(names)
	if len(base) < 2 || base[len(base)-1] != '}' {
		return nil, fmt.Errorf("%w: definition did not encode as a json object", ErrChannelDefinition)
	}
	out := make([]byte, 0, len(base)+len(names)*16)
	out = append(out, base[:len(base)-1]...)
	for _, name := range names {
		value := extra[name]
		if !json.Valid(value) {
			return nil, fmt.Errorf("%w: field %q is not valid json", ErrChannelDefinition, name)
		}
		nameJSON, err := json.Marshal(name)
		if err != nil {
			return nil, fmt.Errorf("%w: field name: %v", ErrChannelDefinition, err)
		}
		out = append(out, ',')
		out = append(out, nameJSON...)
		out = append(out, ':')
		out = append(out, value...)
	}
	out = append(out, '}')
	return out, nil
}

// ChannelRumor builds the relay-ready vsk 2 edition rumor for a channel
// definition change. The caller seals it plaintext on the Control Plane;
// the owner needs no vac, a MANAGE_CHANNELS holder cites their Grant.
func ChannelRumor(actor nostr.PubKey, channelID [32]byte, version uint64, prev *[32]byte, def ChannelDefinition, vac *Vac, createdAt nostr.Timestamp) (nostr.Event, error) {
	content, err := def.Encode()
	if err != nil {
		return nostr.Event{}, err
	}
	return EditionRumor(actor, VSKChannel, channelID, version, prev, content, vac, createdAt)
}

// ChannelRumorMarked is the Roles v2 form (CORD-04 §1): every Control
// edition in a switched Community is marked, including Channel metadata.
// An unmarked Channel edition there only counts if the owner's switching
// @everyone listed that id (§2).
func ChannelRumorMarked(actor nostr.PubKey, channelID [32]byte, version uint64, prev *[32]byte, def ChannelDefinition, vac *Vac, eb [32]byte, createdAt nostr.Timestamp) (nostr.Event, error) {
	content, err := def.Encode()
	if err != nil {
		return nostr.Event{}, err
	}
	return EditionRumorMarked(actor, VSKChannel, channelID, version, prev, content, vac, eb, createdAt)
}

// NextChannelEpoch returns the epoch a privatisation mints at. The first
// privatisation is epoch 1 and each later one climbs; the counter never
// resets, so a stale private key always sits at a lower epoch than the
// current one (CORD-03 §2).
func NextChannelEpoch(current uint64) uint64 { return current + 1 }
