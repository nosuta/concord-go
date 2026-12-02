package rpc

import (
	"strings"
	"testing"

	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip19"
)

// TestGroupSummariesCountsInDisplayOrder covers the grouped ListMembers
// summary: sections are counted in the order they first appear, which is the
// engine's sorted section order (GUI-64).
func TestGroupSummariesCountsInDisplayOrder(t *testing.T) {
	m := memberFixtures(5)
	groupOf := map[nostr.PubKey]string{
		m[0]: "owner",
		m[1]: "aa",
		m[2]: "aa",
		m[3]: "bb",
		m[4]: "",
	}
	groups := groupSummaries([]nostr.PubKey{m[0], m[1], m[2], m[3], m[4]}, groupOf)
	want := []struct {
		id    string
		count uint32
	}{{"owner", 1}, {"aa", 2}, {"bb", 1}, {"", 1}}
	if len(groups) != len(want) {
		t.Fatalf("groups = %#v, want %d", groups, len(want))
	}
	for i, w := range want {
		if groups[i].Id != w.id || groups[i].Count != w.count {
			t.Fatalf("group %d = (%q,%d), want (%q,%d)",
				i, groups[i].Id, groups[i].Count, w.id, w.count)
		}
	}
}

// memberFixtures returns n distinct pubkeys in a stable order.
func memberFixtures(n int) []nostr.PubKey {
	out := make([]nostr.PubKey, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, nostr.Generate().Public())
	}
	return out
}

func TestPageMembersDefaultsAndWindows(t *testing.T) {
	members := memberFixtures(500)

	// A zero limit pages by memberPageDefault, not the whole list.
	page, total := pageMembers(nil, members, "", 0, 0)
	if total != 500 {
		t.Fatalf("total = %d, want 500", total)
	}
	if len(page) != memberPageDefault {
		t.Fatalf("page len = %d, want default %d", len(page), memberPageDefault)
	}

	// An explicit window slices the sorted list.
	page, _ = pageMembers(nil, members, "", 10, 5)
	if len(page) != 5 {
		t.Fatalf("window len = %d, want 5", len(page))
	}
	if page[0] != members[10] || page[4] != members[14] {
		t.Fatalf("window = %v, want members[10:15]", page)
	}

	// An offset past the end is empty but still reports the total.
	page, total = pageMembers(nil, members, "", 600, 10)
	if len(page) != 0 || total != 500 {
		t.Fatalf("past-end page = %d members, total %d, want 0/500", len(page), total)
	}
}

func TestPageMembersQuery(t *testing.T) {
	members := memberFixtures(50)

	// A hex substring matches only that member.
	target := members[7].Hex()
	page, total := pageMembers(nil, members, target[:10], 0, 0)
	if total != 1 || len(page) != 1 || page[0] != members[7] {
		t.Fatalf("hex query: page %v total %d, want members[7]", page, total)
	}

	// The query is case-insensitive.
	page, total = pageMembers(nil, members, strings.ToUpper(target[:10]), 0, 0)
	if total != 1 || page[0] != members[7] {
		t.Fatalf("uppercase hex query: page %v total %d, want members[7]", page, total)
	}

	// An exact npub matches.
	npub := nip19.EncodeNpub(members[3])
	page, total = pageMembers(nil, members, npub, 0, 0)
	if total != 1 || len(page) != 1 || page[0] != members[3] {
		t.Fatalf("npub query: page %v total %d, want members[3]", page, total)
	}

	// A miss is empty.
	page, total = pageMembers(nil, members, "zzzz-no-such-key", 0, 0)
	if total != 0 || len(page) != 0 {
		t.Fatalf("miss: page %v total %d, want empty", page, total)
	}
}

func TestIsKeyQuery(t *testing.T) {
	for _, query := range []string{"a1b2", "ABC123", "npub1abc", "deadbeef"} {
		if !isKeyQuery(query) {
			t.Fatalf("isKeyQuery(%q) = false, want true", query)
		}
	}
	// A query with any non-hex letter is a display-name search.
	for _, query := range []string{"fiatjaf", "0xlxvlh", "zz", "npubx", "hello"} {
		if isKeyQuery(query) {
			t.Fatalf("isKeyQuery(%q) = true, want false", query)
		}
	}
}

func TestFilterMembersNameQueryUsesEngineIndex(t *testing.T) {
	members := memberFixtures(5)
	// A name-shaped query with no engine (no cached profiles) matches nothing;
	// the engine index (client.MatchProfileNames) supplies name hits.
	page, total := pageMembers(nil, members, "fiatjaf", 0, 0)
	if total != 0 || len(page) != 0 {
		t.Fatalf("name query with nil engine: page %v total %d, want empty", page, total)
	}
}
