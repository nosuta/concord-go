package invite

import (
	"fmt"
	"slices"
)

// Fragment format (CORD-05 §3): [version][flags][relays?][token:16].
const (
	fragmentVersion   = 4
	fragmentStockFlag = 0x01
)

// StockRelays is the trusted relay dictionary's stock set, selected by the
// stock flag so the common invite carries zero relay bytes.
var StockRelays = []string{
	"wss://jskitty.com/nostr",
	"wss://asia.vectorapp.io/nostr",
	"wss://relay.ditto.pub",
	"wss://relay.dreamith.to",
}

// relayDictionary maps the one-byte dictionary ids to their relay URLs.
var relayDictionary = map[byte]string{
	1: "wss://jskitty.com/nostr",
	2: "wss://asia.vectorapp.io/nostr",
	3: "wss://relay.ditto.pub",
	4: "wss://relay.dreamith.to",
}

// relayIDs is the reverse dictionary for encoding.
var relayIDs = map[string]byte{
	"wss://jskitty.com/nostr":       1,
	"wss://asia.vectorapp.io/nostr": 2,
	"wss://relay.ditto.pub":         3,
	"wss://relay.dreamith.to":       4,
}

func sameRelays(a, b []string) bool { return slices.Equal(a, b) }

// BootstrapRelays selects the relay hints a link fragment carries. The stock
// set is kept whole (it encodes as a single flag); any other set is cut to the
// first MaxBootstrapRelays because CORD-05 §3 bounds the fragment. A community
// may configure more relays than that: the bundle and the locator still name
// the full set, so dropping the tail only loses a redundant fetch hint.
func BootstrapRelays(relays []string) []string {
	if sameRelays(relays, StockRelays) || len(relays) <= MaxBootstrapRelays {
		return relays
	}
	return relays[:MaxBootstrapRelays]
}

// encodeRelay renders one relay entry: a dictionary id when known, a
// wss-implied literal (leading 0x00), or a verbatim literal (leading 0xFF).
func encodeRelay(url string) ([]byte, error) {
	if id, ok := relayIDs[url]; ok {
		return []byte{id}, nil
	}
	if host, ok := stripWSS(url); ok && len(host) <= 254 {
		return append([]byte{0x00, byte(len(host))}, host...), nil
	}
	if len(url) > 254 {
		return nil, fmt.Errorf("%w: relay url too long", ErrFragment)
	}
	return append([]byte{0xFF, byte(len(url))}, url...), nil
}

// decodeRelay parses one relay entry, returning the URL and bytes consumed.
func decodeRelay(data []byte) (string, int, error) {
	if len(data) == 0 {
		return "", 0, fmt.Errorf("%w: truncated relay entry", ErrFragment)
	}
	switch head := data[0]; {
	case head >= 1 && head <= 254:
		url, ok := relayDictionary[head]
		if !ok {
			return "", 0, fmt.Errorf("%w: unknown relay id %d", ErrFragment, head)
		}
		return url, 1, nil
	case head == 0x00:
		if len(data) < 2 {
			return "", 0, fmt.Errorf("%w: truncated implied literal", ErrFragment)
		}
		length := int(data[1])
		if len(data) < 2+length {
			return "", 0, fmt.Errorf("%w: truncated implied literal host", ErrFragment)
		}
		return "wss://" + string(data[2:2+length]), 2 + length, nil
	default: // 0xFF
		if len(data) < 2 {
			return "", 0, fmt.Errorf("%w: truncated literal", ErrFragment)
		}
		length := int(data[1])
		if len(data) < 2+length {
			return "", 0, fmt.Errorf("%w: truncated literal url", ErrFragment)
		}
		return string(data[2 : 2+length]), 2 + length, nil
	}
}

// stripWSS returns the host portion of a wss:// URL.
func stripWSS(url string) (string, bool) {
	const prefix = "wss://"
	if len(url) <= len(prefix) || url[:len(prefix)] != prefix {
		return "", false
	}
	return url[len(prefix):], true
}
