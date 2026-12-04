package communitylist

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nosuta/nostr"
)

func id32(b byte) [32]byte {
	var out [32]byte
	for i := range out {
		out[i] = b
	}
	return out
}

func ptr(v [32]byte) *[32]byte { return &v }

func snap(epoch uint64, name string) Snapshot {
	return Snapshot{
		Owner:         id32(1),
		OwnerSalt:     id32(2),
		CommunityRoot: id32(3),
		RootEpoch:     epoch,
		ControlPK:     ptr(id32(4)),
		Relays:        []string{"wss://relay.example"},
		Name:          name,
	}
}

func TestFragmentRoundTripPreservesUnknowns(t *testing.T) {
	fragment := Fragment{
		Frags: 2,
		Entries: []Entry{{
			CommunityID: id32(9),
			Current:     snap(3, "General"),
			AddedAt:     100,
			Custom:      map[string]json.RawMessage{"future": rawJSON("value")},
		}},
		Tombstones: []Tombstone{{
			CommunityID: id32(8),
			RemovedAt:   50,
			Custom:      map[string]json.RawMessage{"why": rawJSON(true)},
		}},
		Custom: map[string]json.RawMessage{"listnote": rawJSON(7)},
	}
	data, err := fragment.Marshal()
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(data), "=") {
		t.Fatalf("base64url was padded: %s", data)
	}
	if !strings.Contains(string(data), `"community_id":"`) {
		t.Fatalf("missing community_id: %s", data)
	}

	parsed, err := ParseFragment(data)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if parsed.Frags != 2 || len(parsed.Entries) != 1 || len(parsed.Tombstones) != 1 {
		t.Fatalf("parsed = %#v", parsed)
	}
	if string(parsed.Entries[0].Custom["future"]) != `"value"` {
		t.Fatalf("entry unknown field lost: %#v", parsed.Entries[0].Custom)
	}
	if string(parsed.Tombstones[0].Custom["why"]) != "true" {
		t.Fatalf("tombstone unknown field lost: %#v", parsed.Tombstones[0].Custom)
	}
	if string(parsed.Custom["listnote"]) != "7" {
		t.Fatalf("fragment unknown field lost: %#v", parsed.Custom)
	}
	// Encoding is canonical: a second round-trip is byte-identical.
	again, err := parsed.Marshal()
	if err != nil {
		t.Fatalf("re-marshal: %v", err)
	}
	if string(again) != string(data) {
		t.Fatalf("non-deterministic encoding:\n%s\n%s", data, again)
	}
}

func TestMergeSeedCurrentAndTombstone(t *testing.T) {
	cid := id32(9)
	low := Entry{CommunityID: cid, Current: snap(2, "Old"), AddedAt: 10}
	high := Entry{CommunityID: cid, Current: snap(5, "New"), AddedAt: 20}
	merged := Merge([]Fragment{
		{Frags: 1, Index: 0, CreatedAt: 100, Entries: []Entry{low}},
		{Frags: 1, Index: 1, CreatedAt: 101, Entries: []Entry{high}},
	})
	if len(merged.Entries) != 1 {
		t.Fatalf("entries = %#v", merged.Entries)
	}
	got := merged.Entries[0]
	if got.Current.RootEpoch != 5 {
		t.Fatalf("current epoch = %d, want 5", got.Current.RootEpoch)
	}
	if got.Seed == nil || got.Seed.RootEpoch != 2 {
		t.Fatalf("seed = %#v, want epoch 2", got.Seed)
	}
	if got.Seed.Name != "New" {
		t.Fatalf("seed cosmetic name not rewritten: %q", got.Seed.Name)
	}
}

func TestMergeTombstoneRetiresEntry(t *testing.T) {
	cid := id32(9)
	merged := Merge([]Fragment{{
		Frags:      1,
		Entries:    []Entry{{CommunityID: cid, Current: snap(1, "A"), AddedAt: 20}},
		Tombstones: []Tombstone{{CommunityID: cid, RemovedAt: 30}, {CommunityID: cid, RemovedAt: 40, Custom: map[string]json.RawMessage{"n": rawJSON(1)}}},
	}})
	if len(merged.Entries) != 0 {
		t.Fatalf("retired entry survived: %#v", merged.Entries)
	}
	if len(merged.Tombstones) != 1 || merged.Tombstones[0].RemovedAt != 40 {
		t.Fatalf("tombstones = %#v, want the newest only", merged.Tombstones)
	}
}

func TestMergeFragmentCustomLowestIndexWins(t *testing.T) {
	merged := Merge([]Fragment{
		{Frags: 1, Index: 1, CreatedAt: 100, Custom: map[string]json.RawMessage{"k": rawJSON("one"), "j": rawJSON("x")}},
		{Frags: 1, Index: 0, CreatedAt: 99, Custom: map[string]json.RawMessage{"k": rawJSON("zero")}},
	})
	if string(merged.Custom["k"]) != `"zero"` {
		t.Fatalf("k = %s, want lowest index", merged.Custom["k"])
	}
	if string(merged.Custom["j"]) != `"x"` {
		t.Fatalf("j = %s", merged.Custom["j"])
	}
}

func TestMergeEntryCustomNewerFragmentWins(t *testing.T) {
	cid := id32(9)
	older := Entry{
		CommunityID: cid,
		Current:     snap(1, "A"),
		AddedAt:     10,
		Custom:      map[string]json.RawMessage{"order": rawJSON("a0")},
	}
	newer := Entry{
		CommunityID: cid,
		Current:     snap(1, "A"),
		AddedAt:     10,
		Custom: map[string]json.RawMessage{
			"order":    rawJSON("a1"),
			"order_at": rawJSON(200),
		},
	}
	merged := Merge([]Fragment{
		{Frags: 1, Index: 0, CreatedAt: 100, Entries: []Entry{older}},
		{Frags: 1, Index: 0, CreatedAt: 200, Entries: []Entry{newer}},
	})
	if len(merged.Entries) != 1 {
		t.Fatalf("entries = %#v", merged.Entries)
	}
	// The newer fragment must win wholesale, so the order key and its
	// timestamp stay together (no mixing across fragments).
	if got := string(merged.Entries[0].Custom["order"]); got != `"a1"` {
		t.Fatalf("order = %s, want the newer a1", got)
	}
	if got := string(merged.Entries[0].Custom["order_at"]); got != "200" {
		t.Fatalf("order_at = %s, want the newer 200", got)
	}
}

func TestMergeFragsNewestGoverns(t *testing.T) {
	merged := Merge([]Fragment{
		{Frags: 3, Index: 2, CreatedAt: 100},
		{Frags: 1, Index: 0, CreatedAt: 200},
	})
	if merged.Frags != 1 {
		t.Fatalf("frags = %d, want the newest (1)", merged.Frags)
	}
	// The next replaceable write uses this to move past every fragment read.
	if merged.CreatedAt != 200 {
		t.Fatalf("created_at = %d, want 200", merged.CreatedAt)
	}
}

func TestEncodeOpenEvent(t *testing.T) {
	sk := nostr.Generate()
	fragment := Fragment{Frags: 2, Entries: []Entry{{CommunityID: id32(9), Current: snap(1, "A"), AddedAt: 1}}}
	ev, err := EncodeEvent(fragment, 1, sk, 100)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if ev.Kind != KindCommunityList || !ev.VerifySignature() {
		t.Fatalf("event = %#v", ev)
	}
	opened, index, err := OpenEvent(ev, sk)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if index != 1 || opened.Frags != 2 || len(opened.Entries) != 1 {
		t.Fatalf("opened = %#v, index %d", opened, index)
	}
	if _, _, err := OpenEvent(ev, nostr.Generate()); err == nil {
		t.Fatalf("wrong key opened the list")
	}

	if !Complete([]Fragment{{Index: 0, Frags: 2}, {Index: 1, Frags: 2}}) {
		t.Fatalf("complete list reported incomplete")
	}
	if Complete([]Fragment{{Index: 0, Frags: 2}}) {
		t.Fatalf("incomplete list reported complete")
	}
}

func TestEncodeEventRefusesOversize(t *testing.T) {
	sk := nostr.Generate()
	huge := Fragment{Frags: 1, Entries: []Entry{{
		CommunityID: id32(9),
		Current:     Snapshot{Owner: id32(1), OwnerSalt: id32(2), CommunityRoot: id32(3), Name: strings.Repeat("x", 70000)},
	}}}
	if _, err := EncodeEvent(huge, 0, sk, 100); err == nil {
		t.Fatalf("oversize fragment was encoded")
	}
}
