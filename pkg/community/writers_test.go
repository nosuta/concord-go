package community

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/nosuta/nostr"
)

func TestWritersLedgerContent(t *testing.T) {
	channelID := [32]byte{0x02}
	writer, certifier, minter := [32]byte{0x0a}, [32]byte{0x0c}, [32]byte{0x0b}
	l := WritersLedger{Channel: channelID, Ledger: []LedgerEntry{
		{Kind: "writer", At: 1722500000000, Epoch: 1, Writer: writer, By: minter, Certifier: &certifier},
		{Kind: "stop", At: 1722600000000, Stop: [32]byte{0x55}, From: 1722550000000},
		{Kind: "open", At: 1722700000000},
	}}
	content, err := EncodeWritersLedger(l)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeWritersLedger(content, channelID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Ledger) != 3 || got.Ledger[0].Epoch != 1 || got.Ledger[0].Certifier == nil ||
		*got.Ledger[0].Certifier != certifier || got.Ledger[1].From != 1722550000000 {
		t.Fatalf("decoded = %+v", got)
	}
	if w := got.ActiveWriter(1722550000001); w == nil || w.Epoch != 1 {
		t.Errorf("active writer inside window = %+v", w)
	}
	if w := got.ActiveWriter(1722700000001); w != nil {
		t.Errorf("writer still active after open: %+v", w)
	}

	// A ledger at another coordinate, with decreasing dates or an open
	// before a stop, is malformed.
	if _, err := DecodeWritersLedger(content, [32]byte{0x03}); err == nil {
		t.Error("foreign channel accepted")
	}
	bad := []byte(`{"channel":"0202020202020202020202020202020202020202020202020202020202020202","ledger":[{"at":2,"open":true},{"at":1,"stop":"0505050505050505050505050505050505050505050505050505050505050505"}]}`)
	if _, err := DecodeWritersLedger(bad, channelID); err == nil {
		t.Error("decreasing dates accepted")
	}
}

// A retired row's hex fields are bare JSON strings; decoding must unquote
// them before parsing (feeding the quoted RawMessage to the hex parser
// rejected every ledger carrying a retired row).
func TestWritersLedgerRetiredRows(t *testing.T) {
	channelID := [32]byte{0x02}
	live, retired, certifier, minter := [32]byte{0x0a}, [32]byte{0x09}, [32]byte{0x0c}, [32]byte{0x0b}
	l := WritersLedger{
		Channel: channelID,
		Ledger: []LedgerEntry{
			{Kind: "writer", At: 1722500000000, Epoch: 1, Writer: live, By: minter, Certifier: certPtr(certifier)},
		},
		Retired: []RetiredWriter{
			{Epoch: 2, Writer: retired, From: 1722400000000, To: 1722450000000, Certifier: certPtr(certifier)},
		},
	}
	content, err := EncodeWritersLedger(l)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeWritersLedger(content, channelID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Retired) != 1 {
		t.Fatalf("retired = %+v", got.Retired)
	}
	r := got.Retired[0]
	if r.Epoch != 2 || r.Writer != retired || r.From != 1722400000000 || r.To != 1722450000000 ||
		r.Certifier == nil || *r.Certifier != certifier {
		t.Fatalf("retired row = %+v", r)
	}
	if w := got.ActiveWriter(1722425000000); w == nil || w.Epoch != 2 || w.Writer != retired {
		t.Errorf("active writer inside retired window = %+v", w)
	}
	// A retired row whose writer is not valid hex is malformed.
	bad := bytes.Replace(content, []byte(hex.EncodeToString(retired[:])), []byte("zz"), 1)
	if _, err := DecodeWritersLedger(bad, channelID); err == nil {
		t.Error("retired row with invalid hex writer accepted")
	}
}

func TestWriterCertificate(t *testing.T) {
	cid, chID := [32]byte{0x99}, [32]byte{0x02}
	certifier := nostr.SecretKey{0x0c}
	writer := nostr.SecretKey{0x0a}.Public()
	epoch := uint64(3)
	digest := WriterCertDigest(cid, chID, epoch, writer)
	preimage := WriterCertPreimage(digest, certifier.Public(), nil)
	if err := preimage.Sign(certifier); err != nil {
		t.Fatal(err)
	}
	if !VerifyWriterCert(cid, chID, epoch, certifier.Public(), writer, preimage.Sig[:]) {
		t.Error("valid writer certificate rejected")
	}
	if VerifyWriterCert(cid, chID, epoch, certifier.Public(), nostr.SecretKey{7}.Public(), preimage.Sig[:]) {
		t.Error("certificate verified for the wrong recipient")
	}
	if VerifyWriterCert(cid, chID, epoch+1, certifier.Public(), writer, preimage.Sig[:]) {
		t.Error("certificate verified for the wrong epoch")
	}
}

func TestWritersLedgerStateAndSnapshot(t *testing.T) {
	st, a, owner := v2TestState(t)
	cid := a.Identity.ID
	chID := [32]byte{0x02}
	content, err := EncodeWritersLedger(WritersLedger{Channel: chID, Ledger: []LedgerEntry{
		{Kind: "writer", At: 1722500000000, Epoch: 1, Writer: [32]byte{0x0a}, By: [32]byte(owner.Public()), Certifier: certPtr([32]byte{0x0c})},
	}})
	if err != nil {
		t.Fatal(err)
	}
	rumor, err := EditionRumorMarked(owner.Public(), VSKWriters, WritersLocator(cid, chID), 1, nil, content, nil, EditionBinding(cid), 1700000000)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(rumor); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.Writers[chID]; !ok {
		t.Fatal("ledger not projected")
	}
	data, err := st.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	resumed, err := RestoreState(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(resumed.Writers[chID].Ledger) != 1 {
		t.Error("writers ledger lost across snapshot")
	}
}

func certPtr(id [32]byte) *[32]byte { return &id }

var _ = json.RawMessage(nil)

func TestWriterPostStands(t *testing.T) {
	st, a, owner := v2TestState(t)
	cid := a.Identity.ID
	chID := [32]byte{0x02}
	writerSk := nostr.SecretKey{0x0a} // the writer's identity
	channelPK := nostr.SecretKey{0x77}.Public()
	epoch := uint64(1)
	secret, certifierSk, writerAddress, err := MintWriter(cid, chID, epoch)
	if err != nil {
		t.Fatal(err)
	}
	certSig, err := WriterCertSignature(certifierSk, cid, chID, epoch, writerSk.Public())
	if err != nil {
		t.Fatal(err)
	}
	certHex := hex.EncodeToString(certSig)
	content, err := EncodeWritersLedger(WritersLedger{Channel: chID, Ledger: []LedgerEntry{
		{Kind: "writer", At: 1000, Epoch: epoch, Writer: [32]byte(writerAddress),
			By: [32]byte(owner.Public()), Certifier: certPtr([32]byte(certifierSk.Public()))},
	}})
	if err != nil {
		t.Fatal(err)
	}
	rumor, err := EditionRumorMarked(owner.Public(), VSKWriters, WritersLocator(cid, chID), 1, nil, content, nil, EditionBinding(cid), 1700000000)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(rumor); err != nil {
		t.Fatal(err)
	}
	msg := nostr.Event{Kind: 9, PubKey: writerSk.Public(), Tags: nostr.Tags{
		{"wepoch", "1"}, {"wcert", certHex},
	}}
	if !st.WriterPostStands(chID, channelPK, writerAddress, msg, 2000) {
		t.Error("certified writer post did not stand")
	}
	if st.WriterPostStands(chID, channelPK, channelPK, msg, 2000) {
		t.Error("read-address post with wepoch stood in a writer window")
	}
	bad := nostr.Event{Kind: 9, PubKey: writerSk.Public(), Tags: nostr.Tags{{"wepoch", "1"}, {"wcert", "00"}}}
	if st.WriterPostStands(chID, channelPK, writerAddress, bad, 2000) {
		t.Error("post with malformed certificate stood")
	}
	_ = secret // the secret is needed only to publish at the writer address
	// A stop naming the writer's identity from 1500ms invalidates later posts.
	stopped, err := EncodeWritersLedger(WritersLedger{Channel: chID, Ledger: []LedgerEntry{
		{Kind: "writer", At: 1000, Epoch: epoch, Writer: [32]byte(writerAddress),
			By: [32]byte(owner.Public()), Certifier: certPtr([32]byte(certifierSk.Public()))},
		{Kind: "stop", At: 1500, Stop: [32]byte(writerSk.Public())},
	}})
	if err != nil {
		t.Fatal(err)
	}
	_, prev, _ := st.Fold.Head(WritersLocator(cid, chID))
	rumor2, _ := EditionRumorMarked(owner.Public(), VSKWriters, WritersLocator(cid, chID), 2, &prev, stopped, nil, EditionBinding(cid), 1700000001)
	if err := st.ApplyEdition(rumor2); err != nil {
		t.Fatal(err)
	}
	if st.WriterPostStands(chID, channelPK, writerAddress, msg, 2000) {
		t.Error("post after a stop stood")
	}
}

func TestWriterDeliveryWithCertificate(t *testing.T) {
	ctx := context.Background()
	cid, chID := [32]byte{0x99}, [32]byte{0x02}
	epoch := uint64(1)
	recipient := nostr.SecretKey{7}.Public()
	rotator := keyOf(nostr.SecretKey{1})
	secret, certifier, writerAddress, err := MintWriter(cid, chID, epoch)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := WriterCertSignature(certifier, cid, chID, epoch, recipient)
	if err != nil {
		t.Fatal(err)
	}
	rumor, err := WriterDeliveryRumor(ctx, rotator, chID, epoch, secret, recipient, sig, 1700000000)
	if err != nil {
		t.Fatal(err)
	}
	gotEpoch, gotSecret, gotSig, err := OpenWriterDelivery(ctx, rumor, keyOf(nostr.SecretKey{7}), chID, cid)
	if err != nil || gotEpoch != epoch || gotSecret != secret || !bytes.Equal(gotSig, sig) {
		t.Fatalf("open writer delivery = %d/%x/%x, err %v", gotEpoch, gotSecret, gotSig, err)
	}
	if !VerifyWriterCert(cid, chID, epoch, certifier.Public(), recipient, gotSig) {
		t.Error("delivered certificate did not verify")
	}
	// The writer address is derived from the secret, not the identity.
	derived, err := ChannelWriterKeys(gotSecret, Channel{ID: chID}, epoch)
	if err != nil || derived.Address != writerAddress {
		t.Errorf("writer address = %x, want %x (err %v)", derived.Address, writerAddress, err)
	}
}

func TestWriterForkSwitchRejudgesPost(t *testing.T) {
	st, a, owner := v2TestState(t)
	cid := a.Identity.ID
	every, _ := EncodeEveryone(Everyone{Permissions: EveryoneDefaultPerms})
	ed, _ := v2TestEdition(t, a, owner, VSKRoleV2, EveryoneLocator(cid), 1, nil, every, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	chID, channelPK := [32]byte{0x02}, nostr.SecretKey{0x77}.Public()
	_, certifier, writerAddr, err := MintWriter(cid, chID, 1)
	if err != nil {
		t.Fatal(err)
	}
	base, err := EncodeWritersLedger(WritersLedger{Channel: chID, Ledger: []LedgerEntry{
		WriterEntryAt(1000, 1, writerAddr, owner.Public(), certifier),
	}})
	if err != nil {
		t.Fatal(err)
	}
	eid := WritersLocator(cid, chID)
	rumor, err := EditionRumorMarked(owner.Public(), VSKWriters, eid, 1, nil, base, nil, EditionBinding(cid), 1700000000)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(rumor); err != nil {
		t.Fatal(err)
	}
	_, prev, _ := st.Fold.Head(eid)
	post := nostr.Event{Kind: 9, PubKey: nostr.SecretKey{7}.Public()}

	makeFork := func(extra LedgerEntry) nostr.Event {
		l := st.Writers[chID]
		l.Ledger = append(append([]LedgerEntry(nil), l.Ledger...), extra)
		content, err := EncodeWritersLedger(l)
		if err != nil {
			t.Fatal(err)
		}
		r, err := EditionRumorMarked(owner.Public(), VSKWriters, eid, 2, &prev, content, nil, EditionBinding(cid), 1700000001)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	opened := makeFork(LedgerEntry{Kind: "open", At: 1100})
	stopped := makeFork(LedgerEntry{Kind: "stop", At: 1500, Stop: [32]byte{0x55}})
	if st.WriterPostStands(chID, channelPK, channelPK, post, 1200) {
		t.Fatal("read-address post stood inside the writer window")
	}
	loser, winner := stopped, opened
	if bytes.Compare(loser.ID[:], winner.ID[:]) < 0 {
		loser, winner = opened, stopped
	}
	if err := st.ApplyEdition(loser); err != nil {
		t.Fatal(err)
	}
	if st.WriterPostStands(chID, channelPK, channelPK, post, 1200) != (bytes.Compare(loser.ID[:], opened.ID[:]) == 0) {
		t.Fatal("unexpected standing after the losing fork")
	}
	if err := st.ApplyEdition(winner); err != nil {
		t.Fatal(err)
	}
	wantStand := bytes.Compare(winner.ID[:], opened.ID[:]) == 0
	if got := st.WriterPostStands(chID, channelPK, channelPK, post, 1200); got != wantStand {
		t.Errorf("standing after fork switch = %v, want %v", got, wantStand)
	}
}
