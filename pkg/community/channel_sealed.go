package community

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr/nip44"
)

var ErrSealedChannel = errors.New("community: unreadable sealed channel metadata")

// SealedChannel is the outer form of a Private Channel's metadata on Roles
// v2 (CORD-03 §2): only `private`, the epoch and the ciphertext are plain;
// the name, topic, place and creator are sealed under the Channel's key.
type SealedChannel struct {
	Epoch   uint64
	Sealed  string
	Deleted bool
}

// SealedPlain is the decrypted payload. Every plain-form field except
// private/deleted is carried, plus `prev` (the edition's ep) so a seal
// cannot be replayed as a newer edition.
type SealedPlain struct {
	Name     string
	Topic    string
	Position string
	Category *[32]byte
	View     string
	Custom   map[string]json.RawMessage
	// Extra carries the top-level fields the plain form had beyond the ones
	// above (legacy `voice`, and whatever a later revision adds). They ride
	// through a seal verbatim (CORD-03 §2).
	Extra       map[string]json.RawMessage
	Creator     *[32]byte
	Prev        *[32]byte
	PublicUntil int64 // unix ms, set on a public→private conversion
}

// SealedPlainFromMetadata returns the sealed form of m: every field of the
// plain form except private/deleted, unknown fields included (CORD-03 §2). A
// caller adds creator/prev/public_until for the edition it publishes, so a
// conversion cannot drop the view, topic, place or client-specific data.
func SealedPlainFromMetadata(m ChannelMetadata) SealedPlain {
	out := SealedPlain{
		Name:     m.Name,
		Topic:    m.Topic(),
		Position: m.Position(),
		Custom:   m.Custom,
		Extra:    make(map[string]json.RawMessage, len(m.Extra)),
	}
	if raw, ok := m.Extra["view"]; ok {
		// Keep the stored value verbatim when it is a non-empty string; an
		// invalid or empty field reads as absent, so the seal omits it.
		var view string
		if json.Unmarshal(raw, &view) == nil && view != "" {
			out.View = view
		}
	}
	if category := m.CategoryID(); category != ([32]byte{}) {
		out.Category = &category
	}
	for name, raw := range m.Extra {
		switch name {
		case "topic", "position", "category", "view":
			continue // carried as typed fields above
		}
		out.Extra[name] = raw
	}
	if len(out.Extra) == 0 {
		out.Extra = nil
	}
	return out
}

// ParseSealedChannel detects the sealed form. A plain ChannelMetadata has a
// `name` and `private` but no `sealed`; the sealed form has no name at all.
func ParseSealedChannel(content []byte) (SealedChannel, bool) {
	var outer struct {
		Private bool            `json:"private"`
		Epoch   json.RawMessage `json:"epoch"`
		Sealed  string          `json:"sealed"`
		Deleted bool            `json:"deleted"`
	}
	if err := json.Unmarshal(content, &outer); err != nil || !outer.Private || outer.Sealed == "" {
		return SealedChannel{}, false
	}
	var epoch string
	if err := json.Unmarshal(outer.Epoch, &epoch); err != nil {
		return SealedChannel{}, false
	}
	n, err := wire.ParseTagNumber(epoch)
	if err != nil {
		return SealedChannel{}, false
	}
	return SealedChannel{Epoch: n, Sealed: outer.Sealed, Deleted: outer.Deleted}, true
}

// OpenSealedChannel decrypts a seal with the Channel's conversation key at
// that epoch. `ep` is the edition's own prev hash; a seal naming a different
// prev is unreadable (the deletion form is exempt and passes ep=nil).
func OpenSealedChannel(sealed SealedChannel, convKey [32]byte, ep *[32]byte) (SealedPlain, error) {
	plain, err := nip44.Decrypt(sealed.Sealed, convKey)
	if err != nil {
		return SealedPlain{}, ErrSealedChannel
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(plain), &raw); err != nil {
		return SealedPlain{}, ErrSealedChannel
	}
	var out SealedPlain
	name, ok := stringField(raw, "name")
	if !ok || name == "" {
		return SealedPlain{}, ErrSealedChannel // a seal without a name is unreadable
	}
	out.Name = truncateUTF8(name, 64)
	out.Topic, _ = stringField(raw, "topic")
	if pos, ok := stringField(raw, "position"); ok && ValidRankKey(pos) {
		out.Position = pos
	}
	if view, ok := stringField(raw, "view"); ok {
		out.View = view
	}
	if cat, ok := stringField(raw, "category"); ok {
		id, err := parseHex32EitherCase(cat)
		if err == nil {
			out.Category = &id
		}
	}
	if creator, ok := stringField(raw, "creator"); ok {
		id, err := parseHex32EitherCase(creator)
		if err == nil {
			out.Creator = &id
		}
	}
	if pubUntil, ok := raw["public_until"]; ok {
		var n int64
		if json.Unmarshal(pubUntil, &n) == nil {
			out.PublicUntil = n
		}
	}
	if prevRaw, ok := stringField(raw, "prev"); ok {
		id, err := parseHex32EitherCase(prevRaw)
		if err != nil {
			return SealedPlain{}, ErrSealedChannel
		}
		out.Prev = &id
	}
	if ep != nil {
		if out.Prev == nil || *out.Prev != *ep {
			return SealedPlain{}, ErrSealedChannel // replayed under another prev
		}
	}
	if rawCustom, ok := raw["custom"]; ok {
		// The custom object rides the seal as itself (CORD-02 §6).
		_ = json.Unmarshal(rawCustom, &out.Custom)
	}
	out.Extra = unknownFields(raw, "name", "topic", "position", "category", "view", "custom", "creator", "prev", "public_until")
	return out, nil
}

// EncodeSealedChannel renders a sealed edition. The plaintext carries the
// fixed fields in a deterministic order; encryption uses the Channel's
// conversation key for the named epoch (CORD-01's self-ECDH).
func EncodeSealedChannel(plain SealedPlain, convKey [32]byte, epoch uint64, deleted bool) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString(`{"name":`)
	b, _ := json.Marshal(plain.Name)
	buf.Write(b)
	buf.WriteString(`,"topic":`)
	b, _ = json.Marshal(plain.Topic)
	buf.Write(b)
	if plain.Position != "" {
		buf.WriteString(`,"position":`)
		b, _ = json.Marshal(plain.Position)
		buf.Write(b)
	}
	if plain.Category != nil {
		buf.WriteString(`,"category":`)
		b, _ = json.Marshal(hex32(*plain.Category))
		buf.Write(b)
	}
	if plain.View != "" {
		buf.WriteString(`,"view":`)
		b, _ = json.Marshal(plain.View)
		buf.Write(b)
	}
	if plain.Creator != nil {
		buf.WriteString(`,"creator":`)
		b, _ = json.Marshal(hex32(*plain.Creator))
		buf.Write(b)
	}
	buf.WriteString(`,"prev":`)
	if plain.Prev != nil {
		b, _ = json.Marshal(hex32(*plain.Prev))
		buf.Write(b)
	} else {
		buf.WriteString(`null`)
	}
	if plain.PublicUntil != 0 {
		buf.WriteString(`,"public_until":`)
		buf.WriteString(decimalString(uint64(plain.PublicUntil)))
	}
	first := true
	if len(plain.Custom) > 0 {
		buf.WriteString(`,"custom":`)
		b, _ = json.Marshal(plain.Custom) // map keys marshal sorted
		buf.Write(b)
		first = false
	}
	writeUnknownFields(&buf, plain.Extra, &first)
	buf.WriteByte('}')
	cipher, err := nip44.Encrypt(buf.String(), convKey)
	if err != nil {
		return nil, err
	}
	var outer bytes.Buffer
	outer.WriteString(`{"private":true,"epoch":"`)
	outer.WriteString(decimalString(epoch))
	outer.WriteString(`","sealed":`)
	b, _ = json.Marshal(cipher)
	outer.Write(b)
	if deleted {
		outer.WriteString(`,"deleted":true`)
	}
	outer.WriteByte('}')
	return outer.Bytes(), nil
}

// ResealChannel re-encrypts a Private Channel's metadata under a new epoch's
// key (CORD-06 §3 rotation duty). The sealed details are carried over
// verbatim; `prev` is rewritten to the new head's predecessor so the seal
// cannot be replayed as a newer edition. A Rotator MUST NOT re-seal what it
// could not read — an unreadable old seal returns an error.
func ResealChannel(content []byte, oldConvKey, newConvKey [32]byte, newEpoch uint64, newPrev *[32]byte) ([]byte, error) {
	sealed, ok := ParseSealedChannel(content)
	if !ok {
		return nil, ErrSealedChannel
	}
	return ResealSealedChannel(sealed, oldConvKey, newConvKey, newEpoch, newPrev)
}

// ResealSealedChannel is ResealChannel for a State-held outer form: the
// sealed string, epoch and deletion flag are all that the fold retains.
func ResealSealedChannel(sealed SealedChannel, oldConvKey, newConvKey [32]byte, newEpoch uint64, newPrev *[32]byte) ([]byte, error) {
	plain, err := OpenSealedChannel(sealed, oldConvKey, nil)
	if err != nil {
		return nil, err
	}
	plain.Prev = newPrev
	plain.PublicUntil = 0 // the conversion marker belongs to the first seal only
	return EncodeSealedChannel(plain, newConvKey, newEpoch, sealed.Deleted)
}
