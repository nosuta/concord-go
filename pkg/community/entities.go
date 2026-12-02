package community

import (
	"encoding/json"
	"errors"
	"fmt"
)

// Metadata is the vsk 0 entity content (CORD-02 §6, CORD-08 §1).
type Metadata struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Relays      []string `json:"relays,omitempty"`
	// Icon/Banner are encrypted-blob pointers, carried verbatim.
	Icon   *MediaPointer `json:"icon,omitempty"`
	Banner *MediaPointer `json:"banner,omitempty"`
	// MessageExpiration is the CORD-08 disappearing-messages timer in
	// seconds; 0 means off. It is Community state, folded like any edition.
	MessageExpiration uint64 `json:"message_expiration,omitempty"`
	// Custom rides through verbatim: unknown fields MUST be round-tripped
	// (CORD-02 §6), so the raw object is kept for re-serialization.
	Custom map[string]json.RawMessage `json:"custom,omitempty"`
}

// MediaPointer is the {url, key, nonce, hash} encrypted-blob pointer.
type MediaPointer struct {
	URL   string `json:"url"`
	Key   string `json:"key"`
	Nonce string `json:"nonce"`
	Hash  string `json:"hash"`
}

const (
	MaxMetadataName  = 64
	MaxMetadataDesc  = 10000
	MaxMetadataTopic = 1024
)

// Encode validates and renders the vsk 0 content.
func (m Metadata) Encode() ([]byte, error) {
	if len(m.Name) == 0 || len(m.Name) > MaxMetadataName {
		return nil, errors.New("community: metadata name missing or exceeds 64 bytes")
	}
	if len(m.Description) > MaxMetadataDesc {
		return nil, errors.New("community: description exceeds 10000 bytes")
	}
	return json.Marshal(m)
}

// DecodeMetadata parses and validates the vsk 0 content.
func DecodeMetadata(content []byte) (Metadata, error) {
	var raw struct {
		Name              string                     `json:"name"`
		Description       string                     `json:"description"`
		Relays            []string                   `json:"relays"`
		Icon              *MediaPointer              `json:"icon"`
		Banner            *MediaPointer              `json:"banner"`
		MessageExpiration uint64                     `json:"message_expiration"`
		Custom            map[string]json.RawMessage `json:"custom"`
	}
	if err := json.Unmarshal(content, &raw); err != nil {
		return Metadata{}, fmt.Errorf("community: metadata is not valid json: %w", err)
	}
	if len(raw.Name) == 0 || len(raw.Name) > MaxMetadataName {
		return Metadata{}, errors.New("community: metadata name missing or exceeds 64 bytes")
	}
	if len(raw.Description) > MaxMetadataDesc {
		return Metadata{}, errors.New("community: description exceeds 10000 bytes")
	}
	return Metadata{
		Name:              raw.Name,
		Description:       raw.Description,
		Relays:            raw.Relays,
		Icon:              raw.Icon,
		Banner:            raw.Banner,
		MessageExpiration: raw.MessageExpiration,
		Custom:            raw.Custom,
	}, nil
}

// ChannelMetadata is the vsk 2 entity content (CORD-03 §2). The channel_id
// is the edition's eid, not a content field; callers bind it after decode.
type ChannelMetadata struct {
	ChannelID [32]byte
	Name      string
	Private   bool
	Deleted   bool
	Custom    map[string]json.RawMessage
	// Extra carries every top-level field this revision does not interpret
	// (for example CORD-03's "view", plus "topic", "position" or anything a
	// later revision adds), verbatim. Editors MUST round-trip fields they do
	// not act on (CORD-02 §6), so a rename from a client that does not know
	// them cannot strip them. Known fields are never part of Extra.
	Extra map[string]json.RawMessage
	// Sealed form (CORD-03 §2): a v2 Private Channel's metadata is carried
	// encrypted under the Channel key; the fields above keep the last
	// readable value until a key holder opens the seal again.
	Sealed      string
	SealedEpoch uint64
	SealedPrev  *[32]byte
	Creator     *[32]byte
	PublicUntil int64
}

// channelDefinitionFields are the top-level names this revision interprets.
// An Extra map can never shadow one of them.
var channelDefinitionFields = map[string]struct{}{
	"name":    {},
	"private": {},
	"deleted": {},
	"custom":  {},
}

// unknownChannelFields extracts the top-level fields CORD-03 §2 does not
// define, so they can ride through a re-serialization unchanged.
func unknownChannelFields(fields map[string]json.RawMessage) map[string]json.RawMessage {
	var extra map[string]json.RawMessage
	for name, value := range fields {
		if _, known := channelDefinitionFields[name]; known {
			continue
		}
		if extra == nil {
			extra = make(map[string]json.RawMessage)
		}
		extra[name] = value
	}
	return extra
}

// View returns the CORD-03 §2 presentation hint the metadata carries ("chat"
// when absent, or when the stored value is not a non-empty string). Unknown
// values are returned as-is; a frontend that does not implement one renders it
// as chat.
func (m ChannelMetadata) View() string {
	raw, ok := m.Extra["view"]
	if !ok {
		return "chat"
	}
	var view string
	if err := json.Unmarshal(raw, &view); err != nil || view == "" {
		return "chat"
	}
	return view
}

// DecodeChannelMetadata parses the vsk 2 content.
func DecodeChannelMetadata(content []byte) (ChannelMetadata, error) {
	var raw struct {
		Name    string                     `json:"name"`
		Private *bool                      `json:"private"`
		Deleted *bool                      `json:"deleted"`
		Custom  map[string]json.RawMessage `json:"custom"`
	}
	if err := json.Unmarshal(content, &raw); err != nil {
		return ChannelMetadata{}, fmt.Errorf("community: channel metadata is not valid json: %w", err)
	}
	if len(raw.Name) == 0 || len(raw.Name) > MaxMetadataName {
		return ChannelMetadata{}, errors.New("community: channel name missing or exceeds 64 bytes")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(content, &fields); err != nil {
		return ChannelMetadata{}, fmt.Errorf("community: channel metadata is not valid json: %w", err)
	}
	out := ChannelMetadata{Name: raw.Name, Custom: raw.Custom, Extra: unknownChannelFields(fields)}
	if raw.Private != nil {
		out.Private = *raw.Private
	}
	if raw.Deleted != nil {
		out.Deleted = *raw.Deleted
	}
	return out, nil
}

// CategoryID reads the protocol `category` field from the round-tripped
// top-level fields (CORD-03 §2). A malformed id reads as uncategorized.
func (m ChannelMetadata) CategoryID() [32]byte {
	var out [32]byte
	raw, ok := m.Extra["category"]
	if !ok {
		return out
	}
	var str string
	if err := json.Unmarshal(raw, &str); err != nil {
		return out
	}
	id, err := parseHex32EitherCase(str)
	if err != nil {
		return out
	}
	return id
}

// Position reads the rank-key `position` field (CORD-03 §2). A value that
// is not a rank key reads as absent (empty).
func (m ChannelMetadata) Position() string {
	raw, ok := m.Extra["position"]
	if !ok {
		return ""
	}
	var str string
	if err := json.Unmarshal(raw, &str); err != nil || !ValidRankKey(str) {
		return ""
	}
	return str
}

// Topic reads the `topic` field (CORD-03 §2). A value of another type, empty,
// or past MaxMetadataTopic reads as absent.
func (m ChannelMetadata) Topic() string {
	raw, ok := m.Extra["topic"]
	if !ok {
		return ""
	}
	var str string
	if err := json.Unmarshal(raw, &str); err != nil || str == "" || len(str) > MaxMetadataTopic {
		return ""
	}
	return str
}

// ViewKind reads `view`, mapping the legacy `"voice": true` form to
// "voice" as CORD-03 §2 requires while an editor round-trips both.
func (m ChannelMetadata) ViewKind() string {
	if v := m.View(); v == "forum" || v == "voice" {
		return v
	}
	if raw, ok := m.Extra["voice"]; ok {
		var legacy bool
		if json.Unmarshal(raw, &legacy) == nil && legacy {
			return "voice"
		}
	}
	return "chat"
}
