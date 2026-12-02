package communitylist

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestSnapshotRev orders same-epoch writes by revision before the canonical
// byte tie-break (CORD-02 §8). Without it a stale copy left on a relay could
// out-sort a member's later write and their first private Channel key would
// never stick.
func TestSnapshotRev(t *testing.T) {
	base := Snapshot{Name: "community"}
	low, high := base, base
	low.Rev, high.Rev = 1, 2
	// Force the higher-rev snapshot to sort worse on canonical bytes.
	high.Name = "zzz"

	if got := higher(low, high); got.Rev != 2 {
		t.Errorf("higher() picked rev %d, want 2", got.Rev)
	}
	if got := lower(low, high); got.Rev != 1 {
		t.Errorf("lower() picked rev %d, want 1", got.Rev)
	}
	if !base.SameContent(low) {
		t.Error("SameContent should ignore revisions")
	}
	other := base
	other.Name = "different"
	other.Rev = 7
	if base.SameContent(other) {
		t.Error("SameContent must compare the state, not just the epoch")
	}
}

func TestSnapshotRevWire(t *testing.T) {
	var s Snapshot
	if err := json.Unmarshal([]byte(`{"owner":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA","owner_salt":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA","community_root":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA","root_epoch":0,"relays":[],"rev":9007199254740992}`), &s); err != nil {
		t.Fatal(err)
	}
	if s.Rev != 0 {
		t.Errorf("rev above 2^53−1 read as %d, want 0", s.Rev)
	}
	raw, err := json.Marshal(Snapshot{Rev: 3, Name: "n"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"rev":3`) {
		t.Errorf("rev missing from encoding: %s", raw)
	}
	raw, err = json.Marshal(Snapshot{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"rev"`) {
		t.Errorf("zero revision must be omitted: %s", raw)
	}
}
