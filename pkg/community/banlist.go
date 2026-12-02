package community

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nosuta/nostr"
)

// Banlist is the vsk 4 entity content: one Community-wide replaced-entire
// list of lowercase-hex pubkeys (CORD-04 §4).
type Banlist struct {
	Members []nostr.PubKey
}

// MaxBanlistNpubs is the practical ceiling derived from the NIP-44 envelope;
// a larger edit must be refused by the writer (CORD-04 §4).
const MaxBanlistNpubs = 500

var ErrBanlistTooLarge = errors.New("community: banlist exceeds practical envelope ceiling")

// DecodeBanlist parses the replaced-entire npub list.
func DecodeBanlist(content []byte) (Banlist, error) {
	var raw []string
	if err := json.Unmarshal(content, &raw); err != nil {
		return Banlist{}, fmt.Errorf("community: banlist is not a list: %w", err)
	}
	if len(raw) > MaxBanlistNpubs {
		return Banlist{}, ErrBanlistTooLarge
	}
	out := Banlist{Members: make([]nostr.PubKey, 0, len(raw))}
	seen := make(map[[32]byte]struct{}, len(raw))
	for _, s := range raw {
		id, err := parseHex32(s)
		if err != nil {
			return Banlist{}, fmt.Errorf("community: banlist entry invalid: %w", err)
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out.Members = append(out.Members, id)
	}
	return out, nil
}

// EncodeBanlist renders the list for an edition content.
func (b Banlist) Encode() ([]byte, error) {
	if len(b.Members) > MaxBanlistNpubs {
		return nil, ErrBanlistTooLarge
	}
	parts := make([]string, len(b.Members))
	for i, m := range b.Members {
		parts[i] = hex32(m)
	}
	return json.Marshal(parts)
}

// Banned reports whether a npub is banned by the given list.
func (b Banlist) Banned(pk nostr.PubKey) bool {
	for _, m := range b.Members {
		if m == pk {
			return true
		}
	}
	return false
}
