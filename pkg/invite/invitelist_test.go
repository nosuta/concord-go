package invite

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

func testEntry(token byte, communityID [32]byte) InviteEntry {
	return InviteEntry{
		Token:       [16]byte{token},
		SignerSK:    nostr.SecretKey{token + 10},
		CommunityID: communityID,
		URL:         "https://vectorapp.io/invite/abc#frag",
		Label:       "Reddit",
		CreatedAt:   1719800000,
		ExpiresAt:   1722400000,
	}
}

func TestInviteEntryRoundTrip(t *testing.T) {
	cid := [32]byte{0x42}
	e := testEntry(1, cid)
	e.Extra = map[string]json.RawMessage{"future": json.RawMessage(`{"x":1}`)}
	data, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"token":"01`) {
		t.Fatalf("token must be hex: %s", data)
	}
	var got InviteEntry
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, e) {
		t.Fatalf("round-trip mismatch: %+v != %+v", got, e)
	}
	if _, ok := got.Extra["future"]; !ok {
		t.Fatal("unknown fields must be preserved")
	}
}

func TestInviteListMerge(t *testing.T) {
	cid := [32]byte{0x42}
	e1, e2 := testEntry(1, cid), testEntry(2, cid)

	a := InviteList{}
	a.Add(e1)
	a.Revoke(e2.Token, cid)

	b := InviteList{}
	b.Add(e2)
	b.Add(e1)
	b.Add(e1) // immutable duplicate is ignored

	a.Merge(b)
	b.Merge(a)
	ea, err := a.Encode()
	if err != nil {
		t.Fatal(err)
	}
	eb, err := b.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(ea, eb) {
		t.Fatalf("merge must be order independent:\n%s\n%s", ea, eb)
	}
	if _, ok := a.Find(e1.Token); !ok {
		t.Fatal("a live entry must survive the merge")
	}
	// A tombstone always beats an entry, terminally.
	if _, ok := a.Find(e2.Token); ok {
		t.Fatal("a tombstoned token must never resolve")
	}
	if live := a.Live(0); len(live) != 1 || live[0].Token != e1.Token {
		t.Fatalf("live set = %v", live)
	}
}

func TestInviteListEventRoundTrip(t *testing.T) {
	self := nostr.SecretKey{77}
	cid := [32]byte{0x42}
	list := InviteList{}
	list.Add(testEntry(1, cid))

	ev, err := InviteListEvent(list, self, nostr.Timestamp(1000))
	if err != nil {
		t.Fatal(err)
	}
	if ev.Kind != KindInviteList || ev.PubKey != self.Public() {
		t.Fatal("invite list event shape wrong")
	}
	if strings.Contains(ev.Content, "token") {
		t.Fatal("invite list must not leak plaintext")
	}
	got, err := OpenInviteListEvent(ev, self)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, list) {
		t.Fatal("opened list differs")
	}
	if _, err := OpenInviteListEvent(ev, nostr.SecretKey{78}); err == nil {
		t.Fatal("a non-holder must not open the list")
	}
	tampered := ev
	tampered.Content = "AAAA"
	if _, err := OpenInviteListEvent(tampered, self); err == nil {
		t.Fatal("tampered list accepted")
	}
}

func TestInviteListRejectsMalformed(t *testing.T) {
	cid := [32]byte{0x42}
	bad := InviteList{}
	bad.Add(InviteEntry{Token: [16]byte{1}, SignerSK: nostr.SecretKey{5}, CommunityID: cid,
		URL: strings.Repeat("x", MaxInviteURL+1)})
	if err := bad.Validate(); !errors.Is(err, ErrInviteList) {
		t.Fatal("oversized url must be refused")
	}
	upper := `{"entries":[{"token":"11","signer_sk":"ab","community_id":"00"}]}`
	if _, err := DecodeInviteList([]byte(upper)); !errors.Is(err, ErrInviteList) {
		t.Fatal("short/uppercase token must be refused")
	}
}

func TestBundleCanJoinExpiry(t *testing.T) {
	b := testBundle(t)
	b.ExpiresAt = 1000
	if err := b.CanJoin(999); err != nil {
		t.Fatal(err)
	}
	if err := b.CanJoin(1000); !errors.Is(err, ErrExpired) {
		t.Fatal("a past expires_at must refuse the join")
	}
	b.ExpiresAt = 0
	if err := b.CanJoin(1 << 62); err != nil {
		t.Fatal("zero expires_at never expires")
	}
}

func TestJoinRumorAttribution(t *testing.T) {
	b := testBundle(t)
	member := nostr.SecretKey{88}
	at := wire.Millis(1_700_000_123_456)
	rumor, err := JoinRumor(b, member, at)
	if err != nil {
		t.Fatal(err)
	}
	if rumor.Kind != 3306 || rumor.Content != "join" || rumor.PubKey != member.Public() {
		t.Fatal("join rumor shape wrong")
	}
	attributed := false
	for _, tag := range rumor.Tags {
		if len(tag) == 3 && tag[0] == "invite" && tag[1] == b.Creator.Hex() && tag[2] == b.Label {
			attributed = true
		}
	}
	if !attributed {
		t.Fatal("join must echo the invite creator and label")
	}
	if got, err := wire.ParseMS(rumor); err != nil || got != at {
		t.Fatalf("join ms basis = %d, %v", got, err)
	}

	b.Creator = nil
	plain, err := JoinRumor(b, member, at)
	if err != nil {
		t.Fatal(err)
	}
	for _, tag := range plain.Tags {
		if len(tag) > 0 && tag[0] == "invite" {
			t.Fatal("no creator means no attribution tag")
		}
	}
}

func TestInviteEntryEpochAndSever(t *testing.T) {
	cid := [32]byte{0x42}
	old := testEntry(1, cid) // no epoch field: reads as 0
	old.Epoch = 0
	fresh := testEntry(2, cid)
	fresh.Epoch = 4
	other := testEntry(3, [32]byte{0x43})
	other.Epoch = 1
	list := InviteList{Entries: []InviteEntry{old, fresh, other}}

	data, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	zero, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(zero), `"epoch"`) {
		t.Fatalf("zero epoch must be omitted: %s", zero)
	}
	var decoded InviteList
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Entries[0].Epoch != 0 || decoded.Entries[1].Epoch != 4 {
		t.Errorf("epochs after round trip = %d, %d; want 0, 4", decoded.Entries[0].Epoch, decoded.Entries[1].Epoch)
	}

	retired := LinksToRetireOnSever(decoded, cid, 4)
	if len(retired) != 1 || retired[0].Token != old.Token {
		t.Errorf("retired = %+v, want only the pre-sever link", retired)
	}
	if got := LinksToRetireOnSever(decoded, cid, 1); len(got) != 1 {
		t.Errorf("retired at epoch 1 = %d, want 1", len(got))
	}
}
