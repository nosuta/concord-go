// Package pins implements CORD-04 §7, a Channel's Pin List: an explicit,
// authorized disclosure of selected messages, carried verbatim so any reader
// can verify author, words, and time from the pin alone.
//
// Each entry carries the original message seal (a kind 20013 event) together
// with its one-shot NIP-44 message keys (cc20_key[32] || cc20_nonce[12] ||
// hmac_key[32], 76 bytes). A keyless reader decrypts the seal's payload with
// those keys instead of a conversation key. A Public Channel's list is
// plaintext (the plane's wrap is the gate); a Private Channel's is sealed
// under the Channel's group key at a named epoch.
//
// The package is wire-level and I/O-free: the caller supplies the pinner's
// channel conversation key and the epoch.
package pins

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip44"
	"golang.org/x/crypto/chacha20"
	"golang.org/x/crypto/hkdf"
)

const (
	// MaxEntries is the Pin List ceiling (CORD-04 §7).
	MaxEntries = 25
	// MaxContentBytes bounds the carried content, judged on the bytes.
	MaxContentBytes = 32768
	// KeysLen is the fixed width of the one-shot key bundle.
	KeysLen = 76
)

var (
	// ErrPins reports a malformed Pin List.
	ErrPins = errors.New("pins: invalid pin list")
	// ErrPinVerification reports an entry that fails verification.
	ErrPinVerification = errors.New("pins: pin entry failed verification")
)

// Edit is the author's own Edit (kind 3302) bundled with a pin so a keyless
// reader never renders superseded words as current.
type Edit struct {
	Seal nostr.Event
	Keys []byte
}

// Entry is one carried message: its original seal, the one-shot keys that
// open it, an optional wrap locator, and an optional Edit.
type Entry struct {
	Seal nostr.Event
	Keys []byte
	// Wrap is an optional jump-to-context event id (hex).
	Wrap string
	Edit *Edit
}

// List is the set of pinned entries.
type List struct {
	Entries []Entry
}

type entryJSON struct {
	Seal nostr.Event `json:"seal"`
	Keys string      `json:"keys"`
	Wrap string      `json:"wrap,omitempty"`
	Edit *editJSON   `json:"edit,omitempty"`
}

type editJSON struct {
	Seal nostr.Event `json:"seal"`
	Keys string      `json:"keys"`
}

type listJSON struct {
	Entries []entryJSON `json:"entries"`
}

// EntriesPlaintext renders the public form: the plaintext {entries:[...]}.
func (l List) EntriesPlaintext() ([]byte, error) {
	if err := l.validate(); err != nil {
		return nil, err
	}
	raw := listJSON{Entries: make([]entryJSON, 0, len(l.Entries))}
	for _, e := range l.Entries {
		item := entryJSON{Seal: e.Seal, Keys: hex.EncodeToString(e.Keys), Wrap: e.Wrap}
		if e.Edit != nil {
			item.Edit = &editJSON{Seal: e.Edit.Seal, Keys: hex.EncodeToString(e.Edit.Keys)}
		}
		raw.Entries = append(raw.Entries, item)
	}
	return json.Marshal(raw)
}

// ParseEntries decodes an entries document (public plaintext or the decrypted
// private payload).
func ParseEntries(data []byte) (List, error) {
	var raw listJSON
	if err := json.Unmarshal(data, &raw); err != nil {
		return List{}, fmt.Errorf("%w: %v", ErrPins, err)
	}
	if len(raw.Entries) > MaxEntries {
		return List{}, fmt.Errorf("%w: %d entries exceeds %d", ErrPins, len(raw.Entries), MaxEntries)
	}
	out := List{Entries: make([]Entry, 0, len(raw.Entries))}
	for _, item := range raw.Entries {
		keys, err := hex.DecodeString(item.Keys)
		if err != nil || len(keys) != KeysLen {
			return List{}, fmt.Errorf("%w: keys must be %d hex bytes", ErrPins, KeysLen)
		}
		entry := Entry{Seal: item.Seal, Keys: keys, Wrap: item.Wrap}
		if item.Edit != nil {
			editKeys, err := hex.DecodeString(item.Edit.Keys)
			if err != nil || len(editKeys) != KeysLen {
				return List{}, fmt.Errorf("%w: edit keys must be %d hex bytes", ErrPins, KeysLen)
			}
			entry.Edit = &Edit{Seal: item.Edit.Seal, Keys: editKeys}
		}
		out.Entries = append(out.Entries, entry)
	}
	return out, nil
}

// Seal renders the private form: the entries NIP-44-sealed under the
// Channel's conversation key at the named epoch (CORD-04 §7).
func (l List) Seal(epoch uint64, convKey [32]byte) ([]byte, error) {
	plaintext, err := l.EntriesPlaintext()
	if err != nil {
		return nil, err
	}
	sealed, err := nip44.Encrypt(string(plaintext), convKey)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]string{
		"epoch":  fmt.Sprint(epoch),
		"sealed": sealed,
	})
}

// Open recovers a Pin List from either form. For a private list, convKey must
// be the Channel's conversation key at the list's epoch.
func Open(content []byte, convKey [32]byte) (List, error) {
	if len(content) > MaxContentBytes {
		return List{}, fmt.Errorf("%w: content exceeds %d bytes", ErrPins, MaxContentBytes)
	}
	var raw struct {
		Epoch  string          `json:"epoch"`
		Sealed string          `json:"sealed"`
		Items  json.RawMessage `json:"entries"`
	}
	if err := json.Unmarshal(content, &raw); err != nil {
		return List{}, fmt.Errorf("%w: %v", ErrPins, err)
	}
	if raw.Sealed != "" {
		plaintext, err := nip44.Decrypt(raw.Sealed, convKey)
		if err != nil {
			return List{}, fmt.Errorf("%w: cannot open sealed list", ErrPins)
		}
		return ParseEntries([]byte(plaintext))
	}
	if raw.Items == nil {
		return List{}, fmt.Errorf("%w: neither entries nor sealed", ErrPins)
	}
	return ParseEntries(content)
}

// Rumor builds the vsk 11 edition rumor for a Pin List content.
func Rumor(actor nostr.PubKey, communityID, channelID [32]byte, version uint64, prev *[32]byte, content []byte, vac *community.Vac, createdAt nostr.Timestamp) (nostr.Event, error) {
	if len(content) > MaxContentBytes {
		return nostr.Event{}, fmt.Errorf("%w: content exceeds %d bytes", ErrPins, MaxContentBytes)
	}
	return community.EditionRumor(actor, community.VSKPinList, community.PinsLocator(communityID, channelID), version, prev, content, vac, createdAt)
}

func (l List) validate() error {
	if len(l.Entries) > MaxEntries {
		return fmt.Errorf("%w: %d entries exceeds %d", ErrPins, len(l.Entries), MaxEntries)
	}
	for _, e := range l.Entries {
		if len(e.Keys) != KeysLen {
			return fmt.Errorf("%w: keys must be %d bytes", ErrPins, KeysLen)
		}
		if e.Edit != nil && len(e.Edit.Keys) != KeysLen {
			return fmt.Errorf("%w: edit keys must be %d bytes", ErrPins, KeysLen)
		}
	}
	return nil
}

// OneShotKeys derives the 76-byte key bundle from a message seal's
// conversation key and the nonce embedded in its NIP-44 payload.
func OneShotKeys(convKey [32]byte, seal nostr.Event) ([]byte, error) {
	nonce, _, err := parsePayload(seal.Content)
	if err != nil {
		return nil, err
	}
	cc20key, cc20nonce, hmacKey, err := messageKeys(convKey, nonce)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, KeysLen)
	out = append(out, cc20key...)
	out = append(out, cc20nonce...)
	out = append(out, hmacKey...)
	return out, nil
}

// OpenSeal verifies one pin entry and returns its rumor. The seal's kind,
// id, signature, MAC and padding are checked, and the rumor must be a kind 9
// message authored by the seal's signer and bound to channelID.
func OpenSeal(entry Entry, channelID [32]byte) (nostr.Event, error) {
	if len(entry.Keys) != KeysLen {
		return nostr.Event{}, ErrPinVerification
	}
	rumor, err := openSealWithKeys(entry.Seal, entry.Keys)
	if err != nil {
		return nostr.Event{}, err
	}
	if rumor.Kind != nostr.KindSimpleGroupChatMessage {
		return nostr.Event{}, ErrPinVerification
	}
	if !channelBound(rumor, channelID) {
		return nostr.Event{}, ErrPinVerification
	}
	return rumor, nil
}

// OpenEdit verifies a pin's bundled Edit and that it names the original.
func OpenEdit(entry Entry, channelID [32]byte) (nostr.Event, error) {
	if entry.Edit == nil {
		return nostr.Event{}, ErrPinVerification
	}
	rumor, err := openSealWithKeys(entry.Edit.Seal, entry.Edit.Keys)
	if err != nil {
		return nostr.Event{}, err
	}
	if rumor.Kind != 3302 || !channelBound(rumor, channelID) {
		return nostr.Event{}, ErrPinVerification
	}
	original, err := OpenSeal(entry, channelID)
	if err != nil {
		return nostr.Event{}, err
	}
	if rumor.PubKey != original.PubKey || !hasTagValue(rumor, "e", original.ID.Hex()) {
		return nostr.Event{}, ErrPinVerification
	}
	return rumor, nil
}

func openSealWithKeys(seal nostr.Event, keys []byte) (nostr.Event, error) {
	if seal.Kind != 20013 || !seal.CheckID() || !seal.VerifySignature() {
		return nostr.Event{}, ErrPinVerification
	}
	plaintext, err := decryptWithKeys(seal.Content, keys)
	if err != nil {
		return nostr.Event{}, ErrPinVerification
	}
	var rumor nostr.Event
	if err := json.Unmarshal(plaintext, &rumor); err != nil {
		return nostr.Event{}, ErrPinVerification
	}
	if rumor.PubKey != seal.PubKey || !rumor.CheckID() {
		return nostr.Event{}, ErrPinVerification
	}
	return rumor, nil
}

// --- NIP-44 payload handling -------------------------------------------

// parsePayload splits a NIP-44 payload, returning its 32-byte nonce and the
// ciphertext (including the trailing MAC).
func parsePayload(content string) (nonce [32]byte, ciphertext []byte, err error) {
	decoded, err := base64.StdEncoding.DecodeString(content)
	if err != nil || len(decoded) < 99 || decoded[0] != 2 {
		return nonce, nil, errors.New("pins: not a nip44 v2 payload")
	}
	copy(nonce[:], decoded[1:33])
	return nonce, decoded[33:], nil
}

func messageKeys(convKey [32]byte, nonce [32]byte) ([]byte, []byte, []byte, error) {
	reader := hkdf.Expand(sha256.New, convKey[:], nonce[:])
	cc20key := make([]byte, 32)
	if _, err := reader.Read(cc20key); err != nil {
		return nil, nil, nil, err
	}
	cc20nonce := make([]byte, 12)
	if _, err := reader.Read(cc20nonce); err != nil {
		return nil, nil, nil, err
	}
	hmacKey := make([]byte, 32)
	if _, err := reader.Read(hmacKey); err != nil {
		return nil, nil, nil, err
	}
	return cc20key, cc20nonce, hmacKey, nil
}

func decryptWithKeys(content string, keys []byte) ([]byte, error) {
	if len(keys) != KeysLen {
		return nil, ErrPinVerification
	}
	cc20key := keys[:32]
	cc20nonce := keys[32:44]
	hmacKey := keys[44:76]

	nonce, withMAC, err := parsePayload(content)
	if err != nil {
		return nil, err
	}
	if len(withMAC) < 32 {
		return nil, ErrPinVerification
	}
	ciphertext := withMAC[:len(withMAC)-32]
	givenMAC := withMAC[len(withMAC)-32:]

	mac := hmac.New(sha256.New, hmacKey)
	mac.Write(nonce[:])
	mac.Write(ciphertext)
	if !hmac.Equal(mac.Sum(nil), givenMAC) {
		return nil, ErrPinVerification
	}

	cipher, err := chacha20.NewUnauthenticatedCipher(cc20key, cc20nonce)
	if err != nil {
		return nil, err
	}
	padded := make([]byte, len(ciphertext))
	cipher.XORKeyStream(padded, ciphertext)

	if len(padded) < 2 {
		return nil, ErrPinVerification
	}
	length := int(binary.BigEndian.Uint16(padded[:2]))
	offset := 2
	if length == 0 {
		if len(padded) < 6 {
			return nil, ErrPinVerification
		}
		length = int(binary.BigEndian.Uint32(padded[2:6]))
		offset = 6
	}
	if length < 1 || len(padded) != offset+calcPadding(length) {
		return nil, ErrPinVerification
	}
	return padded[offset : offset+length], nil
}

func calcPadding(sLen int) int {
	if sLen <= 32 {
		return 32
	}
	nextPower := 1 << int(math.Floor(math.Log2(float64(sLen-1)))+1)
	chunk := int(math.Max(32, float64(nextPower/8)))
	return chunk * int(math.Floor(float64((sLen-1)/chunk))+1)
}

func channelBound(rumor nostr.Event, channelID [32]byte) bool {
	return hasTagValue(rumor, "channel", hex.EncodeToString(channelID[:]))
}

func hasTagValue(evt nostr.Event, name, value string) bool {
	for _, tag := range evt.Tags {
		if len(tag) >= 2 && tag[0] == name && tag[1] == value {
			return true
		}
	}
	return false
}
