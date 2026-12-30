package community

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

var ErrWritersLedger = errors.New("community: malformed writers ledger")

// MaxWriterEntries and MaxRetiredWriters are CORD-03 §1's caps so one ledger
// fits a 64 KB relay event.
const (
	MaxWriterEntries   = 64
	MaxRetiredWriters  = 64
	WriterEpochCeiling = 1<<53 - 1
)

// LedgerEntry is one moving entry: a writer window, a stop inside it, or a
// reopen. Unknown kinds are carried verbatim so a newer client's entry is
// not dropped (§1).
type LedgerEntry struct {
	Kind      string // "writer", "stop", "open", or an unknown kind
	At        int64  // unix ms
	Epoch     uint64
	Writer    [32]byte
	By        [32]byte
	Certifier *[32]byte
	Stop      [32]byte
	From      int64 // optional on stop, ≤ At
	Raw       json.RawMessage
}

// RetiredWriter is a writer window pushed out of the live ledger by the cap.
type RetiredWriter struct {
	Epoch     uint64
	Writer    [32]byte
	From, To  int64
	Certifier *[32]byte
}

// WritersLedger is the vsk 18 Control entity: which address serves posts in
// a restricted Channel, and when (CORD-03 §1).
type WritersLedger struct {
	Channel [32]byte
	Ledger  []LedgerEntry
	Retired []RetiredWriter
}

// DecodeWritersLedger parses and validates a ledger at its coordinate.
// Malformed ledgers are dropped by the reader (they never become a head).
func DecodeWritersLedger(content []byte, channelID [32]byte) (WritersLedger, error) {
	var raw struct {
		Channel string            `json:"channel"`
		Ledger  []json.RawMessage `json:"ledger"`
		Retired []json.RawMessage `json:"retired"`
	}
	if err := json.Unmarshal(content, &raw); err != nil {
		return WritersLedger{}, ErrWritersLedger
	}
	ch, err := parseHex32EitherCase(raw.Channel)
	if err != nil || ch != channelID {
		return WritersLedger{}, ErrWritersLedger
	}
	if len(raw.Ledger) == 0 || len(raw.Ledger) > MaxWriterEntries || len(raw.Retired) > MaxRetiredWriters {
		return WritersLedger{}, ErrWritersLedger
	}
	out := WritersLedger{Channel: ch}
	var lastAt int64 = -1
	lastEpoch := uint64(0)
	lastMoving := ""
	for _, item := range raw.Ledger {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(item, &fields); err != nil {
			return WritersLedger{}, ErrWritersLedger
		}
		at, ok := jsonInt64(fields["at"])
		if !ok || at < lastAt {
			return WritersLedger{}, ErrWritersLedger
		}
		lastAt = at
		entry := LedgerEntry{At: at, Raw: item}
		switch {
		case fields["writer"] != nil:
			if lastMoving == "stop" {
				return WritersLedger{}, ErrWritersLedger // stop after open
			}
			epoch, ok1 := jsonUint64(fields["epoch"])
			root, ok2 := jsonUint64(fields["root"])
			writer, e1 := hex32Field(fields, "writer")
			by, e2 := hex32Field(fields, "by")
			cert, hasCert, e3 := optionalHex32Field(fields, "certifier")
			if !ok1 || !ok2 || epoch == 0 || epoch > WriterEpochCeiling || epoch <= lastEpoch ||
				e1 != nil || e2 != nil || e3 != nil || !hasCert {
				return WritersLedger{}, ErrWritersLedger
			}
			lastEpoch = epoch
			entry.Kind, entry.Epoch, entry.Writer, entry.By, entry.Certifier = "writer", epoch, writer, by, cert
			_ = root
			lastMoving = "writer"
		case fields["stop"] != nil:
			stop, err := hex32Field(fields, "stop")
			if err != nil {
				return WritersLedger{}, ErrWritersLedger
			}
			from, ok := jsonInt64(fields["from"])
			if !ok {
				from = at
			}
			if from > at {
				from = at
			}
			entry.Kind, entry.Stop, entry.From = "stop", stop, from
		case fields["open"] != nil:
			var yes bool
			if json.Unmarshal(fields["open"], &yes) != nil || !yes {
				return WritersLedger{}, ErrWritersLedger
			}
			entry.Kind = "open"
			lastMoving = "open"
		default:
			entry.Kind = "unknown"
		}
		out.Ledger = append(out.Ledger, entry)
	}
	for _, item := range raw.Retired {
		var row []json.RawMessage
		if json.Unmarshal(item, &row) != nil || (len(row) != 4 && len(row) != 5) {
			return WritersLedger{}, ErrWritersLedger
		}
		epoch, ok := jsonUint64(row[0])
		if !ok || epoch == 0 || epoch > WriterEpochCeiling || epoch <= lastEpoch {
			return WritersLedger{}, ErrWritersLedger
		}
		lastEpoch = epoch
		writer, err := hex32Raw(row[1])
		if err != nil {
			return WritersLedger{}, ErrWritersLedger
		}
		from, ok1 := jsonInt64(row[2])
		to, ok2 := jsonInt64(row[3])
		if !ok1 || !ok2 || from > to {
			return WritersLedger{}, ErrWritersLedger
		}
		w := RetiredWriter{Epoch: epoch, Writer: writer, From: from, To: to}
		if len(row) == 5 {
			cert, err := hex32Raw(row[4])
			if err != nil {
				return WritersLedger{}, ErrWritersLedger
			}
			w.Certifier = &cert
		}
		out.Retired = append(out.Retired, w)
	}
	return out, nil
}

// ActiveWriter returns the writer window covering at (unix ms), or nil when
// the read address serves posts. Retired windows are included so an old
// post's certificate still verifies after the live epoch moved on.
func (l WritersLedger) ActiveWriter(at int64) *LedgerEntry {
	var live *LedgerEntry
	for i := range l.Ledger {
		e := &l.Ledger[i]
		if e.At > at {
			break // only entries already in force at `at`
		}
		switch e.Kind {
		case "writer":
			live = e
		case "open":
			live = nil
		}
	}
	if live != nil {
		return live
	}
	for i := range l.Retired {
		w := &l.Retired[i]
		if at >= w.From && at <= w.To {
			cert := &LedgerEntry{Kind: "writer", At: w.From, Epoch: w.Epoch, Writer: w.Writer, Certifier: w.Certifier}
			return cert
		}
	}
	return nil
}

// WriterCertPreimage is the never-published kind-3320 event whose id a
// certificate signs (CORD-03 §1).
func WriterCertPreimage(digest [32]byte, certifier nostr.PubKey, signature []byte) nostr.Event {
	ev := nostr.Event{
		Kind: 3320, PubKey: certifier, CreatedAt: 0,
		Tags: nostr.Tags{{"digest", hex32(digest)}}, Content: "",
	}
	if len(signature) == 64 {
		copy(ev.Sig[:], signature)
	}
	ev.ID = ev.GetID()
	return ev
}

// VerifyWriterCert checks a BIP-340 certificate for recipient at epoch.
func VerifyWriterCert(communityID, channelID [32]byte, epoch uint64, certifier, recipient nostr.PubKey, signature []byte) bool {
	if len(signature) != 64 {
		return false
	}
	// The certificate signs the recipient's identity as a writer at this
	// epoch; the shared writer address is only where the post lands.
	digest := WriterCertDigest(communityID, channelID, epoch, recipient)
	return WriterCertPreimage(digest, certifier, signature).VerifySignature()
}

// EncodeWritersLedger emits the frozen content shape (CORD-03 §1).
func EncodeWritersLedger(l WritersLedger) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString(`{"channel":`)
	b, _ := json.Marshal(hex32(l.Channel))
	buf.Write(b)
	buf.WriteString(`,"ledger":[`)
	for i, e := range l.Ledger {
		if i > 0 {
			buf.WriteByte(',')
		}
		if len(e.Raw) > 0 && e.Kind == "unknown" {
			buf.Write(e.Raw)
			continue
		}
		buf.WriteString(`{"at":`)
		appendDecimal(&buf, e.At)
		switch e.Kind {
		case "writer":
			buf.WriteString(`,"epoch":`)
			appendDecimal(&buf, int64(e.Epoch))
			buf.WriteString(`,"writer":`)
			b, _ = json.Marshal(hex32(e.Writer))
			buf.Write(b)
			buf.WriteString(`,"root":0,"by":`)
			b, _ = json.Marshal(hex32(e.By))
			buf.Write(b)
			if e.Certifier != nil {
				buf.WriteString(`,"certifier":`)
				b, _ = json.Marshal(hex32(*e.Certifier))
				buf.Write(b)
			}
		case "stop":
			buf.WriteString(`,"stop":`)
			b, _ = json.Marshal(hex32(e.Stop))
			buf.Write(b)
			if e.From != e.At {
				buf.WriteString(`,"from":`)
				appendDecimal(&buf, e.From)
			}
		case "open":
			buf.WriteString(`,"open":true`)
		}
		buf.WriteByte('}')
	}
	buf.WriteString(`],"retired":[`)
	for i, w := range l.Retired {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.WriteString(`[`)
		appendDecimal(&buf, int64(w.Epoch))
		buf.WriteString(`,"`)
		buf.WriteString(hex32(w.Writer))
		buf.WriteString(`",`)
		appendDecimal(&buf, w.From)
		buf.WriteByte(',')
		appendDecimal(&buf, w.To)
		if w.Certifier != nil {
			buf.WriteString(`,"`)
			buf.WriteString(hex32(*w.Certifier))
			buf.WriteByte('"')
		}
		buf.WriteByte(']')
	}
	buf.WriteString(`]}`)
	return buf.Bytes(), nil
}

func appendDecimal(buf *bytes.Buffer, n int64) {
	if n < 0 {
		buf.WriteByte('-')
		n = -n
	}
	var tmp [20]byte
	i := len(tmp)
	for {
		i--
		tmp[i] = byte('0' + n%10)
		n /= 10
		if n == 0 {
			break
		}
	}
	buf.Write(tmp[i:])
}

func jsonInt64(raw json.RawMessage) (int64, bool) {
	var n int64
	if len(raw) == 0 || json.Unmarshal(raw, &n) != nil {
		return 0, false
	}
	return n, true
}

func jsonUint64(raw json.RawMessage) (uint64, bool) {
	var n uint64
	if len(raw) == 0 || json.Unmarshal(raw, &n) != nil {
		return 0, false
	}
	return n, true
}

func hex32Field(fields map[string]json.RawMessage, key string) ([32]byte, error) {
	s, ok := stringField(fields, key)
	if !ok {
		return [32]byte{}, ErrWritersLedger
	}
	return parseHex32EitherCase(s)
}

// hex32Raw parses a hex value carried as a bare JSON value (a retired-row
// field), as opposed to a named object field read through stringField. The
// RawMessage still carries its JSON quotes, so it must be unmarshalled to a
// string first; feeding the quoted text to the hex parser rejected every
// retired row.
func hex32Raw(raw json.RawMessage) ([32]byte, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return [32]byte{}, ErrWritersLedger
	}
	return parseHex32EitherCase(s)
}

func optionalHex32Field(fields map[string]json.RawMessage, key string) (*[32]byte, bool, error) {
	s, ok := stringField(fields, key)
	if !ok {
		return nil, false, nil
	}
	id, err := parseHex32EitherCase(s)
	return &id, true, err
}

// WriterPostStands judges a Chat rumor against the folded Writers ledger
// (CORD-03 §1). A restricted Channel (one with a live ledger window) gates
// posting at the writer address: posts at the read address outside a window
// stand by the Roster; posts at a writer address need a matching wepoch, a
// certificate signed for the author, and no stop covering the post's time.
// A post that does not stand is held, not shown.
func (s *State) WriterPostStands(channelID [32]byte, channelPK, wrapAuthor nostr.PubKey, rumor nostr.Event, at int64) bool {
	ledger, ok := s.Writers[channelID]
	if !ok {
		return true // open Channel: the Roster decides
	}
	weEpoch, hasWriterEpoch := writerEpochTag(rumor)
	if wrapAuthor == channelPK {
		return !hasWriterEpoch && ledger.ActiveWriter(at) == nil
	}
	active := ledger.ActiveWriter(at)
	if active == nil || !hasWriterEpoch || weEpoch != active.Epoch || active.Certifier == nil {
		return false
	}
	if !VerifyWriterCert(s.Access.Identity.ID, channelID, active.Epoch,
		*active.Certifier, rumor.PubKey, writerCertTag(rumor)) {
		return false
	}
	for i := range ledger.Ledger {
		e := &ledger.Ledger[i]
		if e.Kind != "stop" || e.Stop != [32]byte(rumor.PubKey) {
			continue
		}
		// `from` may predate the entry to revoke in-flight posts; a value
		// later than `at` counts as `at` (CORD-03 §1).
		effective := e.At
		if e.From > 0 && e.From < effective {
			effective = e.From
		}
		if effective <= at {
			return false
		}
	}
	return true
}

func writerEpochTag(rumor nostr.Event) (uint64, bool) {
	for _, tag := range rumor.Tags {
		if len(tag) >= 2 && tag[0] == "wepoch" {
			n, err := wire.ParseTagNumber(tag[1])
			return n, err == nil && n != 0
		}
	}
	return 0, false
}

func writerCertTag(rumor nostr.Event) []byte {
	for _, tag := range rumor.Tags {
		if len(tag) >= 2 && tag[0] == "wcert" {
			b, err := hex.DecodeString(tag[1])
			if err == nil && len(b) == 64 {
				return b
			}
			return nil // a malformed first certificate counts as none
		}
	}
	return nil
}

// MintWriter creates the secrets for a new writer epoch (CORD-03 §1): a
// random 32-byte writer secret, a fresh certifier keypair, and the derived
// writer address. A writer epoch is never reused after a rotation.
func MintWriter(communityID, channelID [32]byte, epoch uint64) (writerSecret [32]byte, certifier nostr.SecretKey, writerAddress nostr.PubKey, err error) {
	if _, err = rand.Read(writerSecret[:]); err != nil {
		return
	}
	var certSeed [32]byte
	if _, err = rand.Read(certSeed[:]); err != nil {
		return
	}
	certifier = nostr.SecretKey(certSeed)
	address, err := ChannelWriterKeys(writerSecret, Channel{ID: channelID}, epoch)
	if err != nil {
		return
	}
	writerAddress = address.Address
	return
}

// WriterCertSignature signs a recipient's certificate with the epoch's
// certifier (CORD-03 §1). The certificate proves that the named identity was
// admitted as a writer for that epoch, and travels in an access delivery's
// ["cert", recipient, signature] tag.
func WriterCertSignature(certifier nostr.SecretKey, communityID, channelID [32]byte, epoch uint64, recipient nostr.PubKey) ([]byte, error) {
	digest := WriterCertDigest(communityID, channelID, epoch, recipient)
	preimage := WriterCertPreimage(digest, certifier.Public(), nil)
	if err := preimage.Sign(certifier); err != nil {
		return nil, err
	}
	return append([]byte(nil), preimage.Sig[:]...), nil
}

// WriterEntryAt builds the ledger entry that moves posting to a writer
// address (CORD-03 §1).
func WriterEntryAt(at int64, epoch uint64, writerAddress, minter nostr.PubKey, certifier nostr.SecretKey) LedgerEntry {
	cert := [32]byte(certifier.Public())
	return LedgerEntry{
		Kind: "writer", At: at, Epoch: epoch,
		Writer: [32]byte(writerAddress), By: [32]byte(minter), Certifier: &cert,
	}
}
