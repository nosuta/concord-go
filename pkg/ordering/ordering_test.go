package ordering

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBetweenReferenceVectors(t *testing.T) {
	cases := []struct {
		a, b, want string
	}{
		{"", "", "a0"},
		{"a0", "", "a1"},
		{"a1", "", "a2"},
		{"", "a0", "Zz"},
		{"a1", "a2", "a1V"},
	}
	for _, tc := range cases {
		got, err := Between(tc.a, tc.b)
		if err != nil {
			t.Fatalf("Between(%q,%q): %v", tc.a, tc.b, err)
		}
		if got != tc.want {
			t.Errorf("Between(%q,%q) = %q, want %q", tc.a, tc.b, got, tc.want)
		}
	}
	if _, err := Between("a2", "a1"); err == nil {
		t.Fatal("Between with a >= b must fail")
	}
	if _, err := Between("0bad", ""); err == nil {
		t.Fatal("Between with an invalid endpoint must fail")
	}
}

func TestBetweenNOrdersEvenly(t *testing.T) {
	keys, err := BetweenN("a1", "a2", 3)
	if err != nil {
		t.Fatalf("BetweenN: %v", err)
	}
	if len(keys) != 3 {
		t.Fatalf("BetweenN returned %d keys, want 3", len(keys))
	}
	prev := "a1"
	for _, k := range keys {
		if !(prev < k && k < "a2") {
			t.Fatalf("key %q not strictly between %q and \"a2\"", k, prev)
		}
		prev = k
	}
}

func TestValidBounds(t *testing.T) {
	if !Valid("a0") || !Valid("Zz") || !Valid("a1V") {
		t.Fatal("known-good keys rejected")
	}
	for _, bad := range []string{"", "0a", "a!", strings.Repeat("a", MaxKeyLen+1)} {
		if Valid(bad) {
			t.Errorf("Valid(%q) = true, want false", bad)
		}
	}
}

func TestGetSetRoundTrip(t *testing.T) {
	custom, err := Set(nil, "a1")
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	if got, ok := Get(custom); !ok || got != "a1" {
		t.Fatalf("get = %q, %v; want a1", got, ok)
	}
	if _, ok := Get(nil); ok {
		t.Fatal("Get(nil) must not report a key")
	}
	if _, err := Set(nil, "0bad"); err == nil {
		t.Fatal("Set with an invalid key must fail")
	}
}

func TestGetRejectsMalformed(t *testing.T) {
	for _, raw := range []string{`"0bad"`, `42`, `""`, `["a0"]`} {
		custom := map[string]json.RawMessage{Key: json.RawMessage(raw)}
		if _, ok := Get(custom); ok {
			t.Errorf("Get accepted malformed %s", raw)
		}
	}
}

func TestLegacyPosition(t *testing.T) {
	custom := map[string]json.RawMessage{LegacyKey: json.RawMessage(`{"position":3,"other":true}`)}
	if pos, ok := LegacyPosition(custom); !ok || pos != 3 {
		t.Fatalf("LegacyPosition = %d, %v; want 3", pos, ok)
	}
	if _, ok := LegacyPosition(nil); ok {
		t.Fatal("LegacyPosition(nil) must not report a position")
	}
	bad := map[string]json.RawMessage{LegacyKey: json.RawMessage(`{"position":"x"}`)}
	if _, ok := LegacyPosition(bad); ok {
		t.Fatal("LegacyPosition accepted a non-integer position")
	}
}

func TestLess(t *testing.T) {
	keyed := Item{Key: "a1", HasKey: true, ID: "b"}
	keyedEarlier := Item{Key: "a0", HasKey: true, ID: "c"}
	unkeyed := Item{HasPos: true, Pos: 1, ID: "a"}
	unkeyedLater := Item{HasPos: true, Pos: 5, ID: "d"}

	if !Less(keyedEarlier, keyed) {
		t.Error("a0 should sort before a1")
	}
	if !Less(keyed, unkeyed) {
		t.Error("a keyed item should sort before an unkeyed one")
	}
	if !Less(unkeyed, unkeyedLater) {
		t.Error("lower legacy position should sort first")
	}
	// Equal fractional keys fall back to the stable id.
	a := Item{Key: "a1", HasKey: true, ID: "x"}
	b := Item{Key: "a1", HasKey: true, ID: "y"}
	if !Less(a, b) || Less(b, a) {
		t.Error("equal keys must tie-break on id")
	}
}

func TestOrderAtRoundTrip(t *testing.T) {
	custom, err := Set(nil, "a1")
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	custom = SetAt(custom, 1_700_000_000_123)
	if at, ok := GetAt(custom); !ok || at != 1_700_000_000_123 {
		t.Fatalf("GetAt = %d, %v; want the stored value", at, ok)
	}
	if _, ok := GetAt(nil); ok {
		t.Fatal("GetAt(nil) must not report a time")
	}
	bad := map[string]json.RawMessage{AtKey: json.RawMessage(`"x"`)}
	if _, ok := GetAt(bad); ok {
		t.Fatal("GetAt accepted a non-integer timestamp")
	}
}

func TestNewer(t *testing.T) {
	// A strictly higher timestamp wins.
	if !Newer(200, 100, true) {
		t.Error("newer remote must win")
	}
	if Newer(100, 200, true) {
		t.Error("older remote must lose")
	}
	// An equal (or unknown-time) edit never replaces a local order, so a
	// background sync cannot revert a local reorder.
	if Newer(100, 100, true) {
		t.Error("an equal-timestamp remote must not replace the local order")
	}
	if Newer(0, 0, true) {
		t.Error("an unknown-timestamp remote must not replace the local order")
	}
	// An unknown local order always yields to the remote one.
	if !Newer(0, 0, false) {
		t.Error("remote must win when the local has no order")
	}
}
