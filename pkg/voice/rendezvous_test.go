package voice

import (
	"encoding/hex"
	"testing"
)

func room() [32]byte {
	var r [32]byte
	for i := range r {
		r[i] = 0x22
	}
	return r
}

func TestOriginCanonicalization(t *testing.T) {
	cases := []struct {
		in   string
		want string
		bad  bool
	}{
		{"https://Broker.Example", "https://broker.example", false},
		{"https://broker.example/", "https://broker.example", false},
		{"https://broker.example/some/path", "https://broker.example", false},
		{"https://broker.example:443", "https://broker.example", false},
		{"http://broker.example:80", "http://broker.example", false},
		{"https://broker.example:8443", "https://broker.example:8443", false},
		{"HTTPS://BROKER.EXAMPLE", "https://broker.example", false},
		{"https://[2001:db8::1]:443", "https://[2001:db8::1]", false},
		{"  https://broker.example  ", "https://broker.example", false},
		{"ftp://broker.example", "", true},
		{"", "", true},
		{"https://", "", true},
	}
	for _, tc := range cases {
		got, err := Origin(tc.in)
		if tc.bad {
			if err == nil {
				t.Errorf("Origin(%q) = %q, want error", tc.in, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("Origin(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
}

func TestTieBreakGolden(t *testing.T) {
	// sha256(room || origin): a.example=1966…, b.example=334f…, c.example=2f3b…
	got, err := TieBreak(room(), []string{
		"https://c.example",
		"https://b.example",
		"https://a.example:443",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != "https://a.example" {
		t.Fatalf("tie-break = %s, want https://a.example", got)
	}
}

func TestTieBreakOrderIndependent(t *testing.T) {
	first, err := TieBreak(room(), []string{"https://c.example", "https://b.example"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := TieBreak(room(), []string{"https://b.example", "https://c.example"})
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("tie-break order dependent: %s vs %s", first, second)
	}
}

func TestDecide(t *testing.T) {
	r := room()
	empty, err := Decide(r, "https://mine.example", nil)
	if err != nil {
		t.Fatal(err)
	}
	if empty.Target != "https://mine.example" || empty.Migrate {
		t.Fatalf("empty room should keep own broker, got %+v", empty)
	}

	// A single other participant wins over my own origin regardless of my
	// preference: join their broker.
	joined, err := Decide(r, "https://zzz.example", []string{"https://a.example"})
	if err != nil {
		t.Fatal(err)
	}
	if joined.Target != "https://a.example" || !joined.Migrate {
		t.Fatalf("should migrate to the only other broker, got %+v", joined)
	}

	// Tie-break over the present origins: an occupied room wins, own preference
	// never overrides it.
	tie, err := Decide(r, "https://c.example", []string{"https://b.example", "https://a.example"})
	if err != nil {
		t.Fatal(err)
	}
	if tie.Target != "https://a.example" || !tie.Migrate {
		t.Fatalf("tie-break target = %+v, want migrate to a.example", tie)
	}

	// No migration when my own origin is the present winner.
	keep, err := Decide(r, "https://a.example", []string{"https://a.example", "https://c.example"})
	if err != nil {
		t.Fatal(err)
	}
	if keep.Target != "https://a.example" || keep.Migrate {
		t.Fatalf("should keep a.example, got %+v", keep)
	}

	// Own preference is ignored while the room is occupied: the present
	// origins decide, even when own would hash smaller.
	occupied, err := Decide(r, "https://a.example", []string{"https://b.example", "https://c.example"})
	if err != nil {
		t.Fatal(err)
	}
	if occupied.Target != "https://c.example" || !occupied.Migrate {
		t.Fatalf("occupied room should join the present winner c.example, got %+v", occupied)
	}

	if _, err := Decide(r, "https://a.example", []string{"not a url"}); err != nil {
		t.Fatalf("invalid hint should be ignored, got %v", err)
	}
}

func TestTieBreakStableHex(t *testing.T) {
	// Guard against accidentally hashing the hex string instead of raw bytes.
	want := "19660e0ad1dec7f3fbc507eca16fdc4dc13d7f3ef63d8a81ed68e011e456ef56"
	if got := hex.EncodeToString(func() []byte { h := roomHash(room(), "https://a.example"); return h[:] }()); got != want {
		t.Fatalf("roomHash = %s, want %s", got, want)
	}
}
