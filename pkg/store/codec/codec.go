// Package codec is the stored-event encoding for the local store. Events are
// written in a compact, versioned binary form so a read does not pay a JSON
// parse per row (STORE_TODO S3); legacy rows in canonical JSON still decode, so
// an existing database keeps working. The format is local to the store and is
// not a relay/wire form.
package codec

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/nosuta/nostr"
)

// Version bytes prefix every stored blob. VersionJSON is the legacy canonical
// JSON form (also the first byte of any JSON object, '{', for rows written
// before the prefix existed); VersionBinary is the compact form below.
const (
	VersionJSON   byte = 1
	VersionBinary byte = 2
)

// ErrCorrupt is returned when a stored blob cannot be parsed.
var ErrCorrupt = errors.New("store/codec: corrupt event blob")

// Encode serializes an event in the compact binary form (version 2). The layout
// is: version byte, ID, PubKey, CreatedAt (int64 BE), Kind (uint16 BE), Sig,
// then a uvarint-prefixed content and a uvarint tag count followed by each tag
// (uvarint element count, then each element as a uvarint length and bytes). Tag
// order and duplicate elements are preserved exactly.
func Encode(evt nostr.Event) []byte {
	buf := make([]byte, 0, 1+32+32+8+2+64+len(evt.Content)+8+len(evt.Tags)*8)
	buf = append(buf, VersionBinary)
	buf = append(buf, evt.ID[:]...)
	buf = append(buf, evt.PubKey[:]...)
	buf = binary.BigEndian.AppendUint64(buf, uint64(evt.CreatedAt))
	buf = binary.BigEndian.AppendUint16(buf, uint16(evt.Kind))
	buf = append(buf, evt.Sig[:]...)
	buf = binary.AppendUvarint(buf, uint64(len(evt.Content)))
	buf = append(buf, evt.Content...)
	buf = binary.AppendUvarint(buf, uint64(len(evt.Tags)))
	for _, tag := range evt.Tags {
		buf = binary.AppendUvarint(buf, uint64(len(tag)))
		for _, elem := range tag {
			buf = binary.AppendUvarint(buf, uint64(len(elem)))
			buf = append(buf, elem...)
		}
	}
	return buf
}

// Decode reconstructs an event from a stored blob. It accepts the binary form
// and legacy canonical JSON; any other leading byte is rejected so a corrupt or
// newer blob is not silently misparsed.
func Decode(raw []byte) (nostr.Event, error) {
	if len(raw) == 0 {
		return nostr.Event{}, ErrCorrupt
	}
	switch raw[0] {
	case VersionBinary:
		return decodeBinary(raw[1:])
	case '{', VersionJSON:
		var evt nostr.Event
		if err := evt.UnmarshalJSON(raw); err != nil {
			return nostr.Event{}, fmt.Errorf("store/codec: decode json: %w", err)
		}
		return evt, nil
	default:
		return nostr.Event{}, fmt.Errorf("store/codec: unsupported version byte %d", raw[0])
	}
}

// binaryFixed is the byte length of the fixed-width fields after the version
// byte: ID(32) + PubKey(32) + CreatedAt(8) + Kind(2) + Sig(64).
const binaryFixed = 32 + 32 + 8 + 2 + 64

func decodeBinary(b []byte) (nostr.Event, error) {
	if len(b) < binaryFixed {
		return nostr.Event{}, ErrCorrupt
	}
	var evt nostr.Event
	copy(evt.ID[:], b[0:32])
	copy(evt.PubKey[:], b[32:64])
	evt.CreatedAt = nostr.Timestamp(int64(binary.BigEndian.Uint64(b[64:72])))
	evt.Kind = nostr.Kind(binary.BigEndian.Uint16(b[72:74]))
	copy(evt.Sig[:], b[74:138])
	rest := b[binaryFixed:]

	content, rest, err := readBytes(rest)
	if err != nil {
		return nostr.Event{}, err
	}
	evt.Content = string(content)

	tagCount, rest, err := readUvarint(rest)
	if err != nil {
		return nostr.Event{}, err
	}
	// Each tag costs at least one byte (its element count), so a count larger
	// than the remaining bytes is corrupt and must not drive an allocation.
	if tagCount > uint64(len(rest)) {
		return nostr.Event{}, ErrCorrupt
	}
	tags := make(nostr.Tags, 0, int(tagCount))
	for i := uint64(0); i < tagCount; i++ {
		elemCount, r, err := readUvarint(rest)
		if err != nil {
			return nostr.Event{}, err
		}
		rest = r
		if elemCount > uint64(len(rest)) {
			return nostr.Event{}, ErrCorrupt
		}
		tag := make(nostr.Tag, 0, int(elemCount))
		for j := uint64(0); j < elemCount; j++ {
			elem, r, err := readBytes(rest)
			if err != nil {
				return nostr.Event{}, err
			}
			rest = r
			tag = append(tag, string(elem))
		}
		tags = append(tags, tag)
	}
	if len(rest) != 0 {
		return nostr.Event{}, ErrCorrupt
	}
	evt.Tags = tags
	return evt, nil
}

// readBytes reads a uvarint length followed by that many bytes.
func readBytes(b []byte) (value, rest []byte, err error) {
	n, rest, err := readUvarint(b)
	if err != nil {
		return nil, nil, err
	}
	if uint64(len(rest)) < n {
		return nil, nil, ErrCorrupt
	}
	return rest[:n], rest[n:], nil
}

// readUvarint reads one uvarint, reporting ErrCorrupt on a short buffer.
func readUvarint(b []byte) (uint64, []byte, error) {
	v, n := binary.Uvarint(b)
	if n <= 0 {
		return 0, nil, ErrCorrupt
	}
	return v, b[n:], nil
}
