package rpc

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/concord-go/pkg/store"
)

// TestLoadSettingsDefaultsBlossomServer covers the default Blossom server: a
// fresh install and one persisted before the feature both fall back to it, while
// an explicit list is preserved (trailing slash trimmed).
func TestLoadSettingsDefaultsBlossomServer(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemStore()
	t.Cleanup(func() { _ = st.Close() })

	got, err := loadSettings(ctx, st)
	if err != nil {
		t.Fatalf("load settings (fresh): %v", err)
	}
	if !equalStrings(got.BlossomServers, defaultBlossomServers()) {
		t.Fatalf("fresh blossom servers = %v, want %v", got.BlossomServers, defaultBlossomServers())
	}

	// A pre-feature settings blob (no blossom_servers) also defaults.
	if err := st.PutBlob(ctx, settingsKey, []byte(`{"relays":[],"theme":"system"}`)); err != nil {
		t.Fatalf("seed legacy settings: %v", err)
	}
	got, err = loadSettings(ctx, st)
	if err != nil {
		t.Fatalf("load settings (legacy): %v", err)
	}
	if !equalStrings(got.BlossomServers, defaultBlossomServers()) {
		t.Fatalf("legacy blossom servers = %v, want the default", got.BlossomServers)
	}

	// An explicit list wins and is normalized.
	if err := st.PutBlob(ctx, settingsKey, []byte(`{"relays":[],"theme":"system","blossom_servers":["https://blossom.example/"]}`)); err != nil {
		t.Fatalf("seed explicit settings: %v", err)
	}
	got, err = loadSettings(ctx, st)
	if err != nil {
		t.Fatalf("load settings (explicit): %v", err)
	}
	if !equalStrings(got.BlossomServers, []string{"https://blossom.example"}) {
		t.Fatalf("explicit blossom servers = %v, want the trimmed URL", got.BlossomServers)
	}
}

// TestNormalizeInviteLinkBase covers the invite-link base validation: an empty
// value is allowed (the frontend derives the Web origin), a valid http(s) URL
// is trimmed of its trailing slash, and malformed or non-http values are
// rejected so a typo cannot mint unusable share links.
func TestNormalizeInviteLinkBase(t *testing.T) {
	for _, test := range []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"", "", false},
		{"  https://app.example/  ", "https://app.example", false},
		{"https://app.example/concord/", "https://app.example/concord", false},
		{"http://localhost:8080", "http://localhost:8080", false},
		{"app.example", "", true},
		{"ftp://app.example", "", true},
		{"https://", "", true},
		{"https://app.example/?a=b", "", true},
		{"https://app.example/#frag", "", true},
	} {
		got, err := normalizeInviteLinkBase(test.in)
		if test.wantErr {
			if err == nil {
				t.Fatalf("normalizeInviteLinkBase(%q) = %q, want an error", test.in, got)
			}
			continue
		}
		if err != nil {
			t.Fatalf("normalizeInviteLinkBase(%q): %v", test.in, err)
		}
		if got != test.want {
			t.Fatalf("normalizeInviteLinkBase(%q) = %q, want %q", test.in, got, test.want)
		}
	}
}

// TestLoadSettingsMigratesBootstrapRelayTimestamps covers the one-time
// migration that clears the relay edit timestamps written before bootstrap
// seeding was restricted to real user edits. Without it, an existing install
// would keep the stale timestamp and never adopt the account's real NIP-65 list.
func TestLoadSettingsMigratesBootstrapRelayTimestamps(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemStore()
	t.Cleanup(func() { _ = st.Close() })

	legacy := `{"relays":["wss://a.example"],"inbox_relays":["wss://b.example"],` +
		`"dm_relays":["wss://c.example"],"relays_updated_at":1700000000000,` +
		`"dm_relays_updated_at":1700000000000}`
	if err := st.PutBlob(ctx, settingsKey, []byte(legacy)); err != nil {
		t.Fatalf("seed legacy settings: %v", err)
	}

	got, err := loadSettings(ctx, st)
	if err != nil {
		t.Fatalf("load settings: %v", err)
	}
	if got.RelaysUpdatedAt != 0 || got.DmRelaysUpdatedAt != 0 {
		t.Fatalf("timestamps = %d/%d, want 0/0", got.RelaysUpdatedAt, got.DmRelaysUpdatedAt)
	}
	if got.Version != settingsSchemaVersion {
		t.Fatalf("version = %d, want %d", got.Version, settingsSchemaVersion)
	}

	// The migration must be persisted: a second load must not clear a timestamp
	// written by a later, genuine user edit.
	raw, ok, err := st.Blob(ctx, settingsKey)
	if err != nil || !ok {
		t.Fatalf("read migrated settings: ok=%v err=%v", ok, err)
	}
	var persisted settingsData
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatalf("decode migrated settings: %v", err)
	}
	if persisted.Version != settingsSchemaVersion {
		t.Fatalf("persisted version = %d, want %d", persisted.Version, settingsSchemaVersion)
	}
}

// TestGetSettingsWaitsForRelayListSync covers the publish-safety guard: a
// settings read must not return the bootstrap defaults while the account's real
// relay list is still being reconciled, or a save could publish them over it.
func TestGetSettingsWaitsForRelayListSync(t *testing.T) {
	resetState(t)
	done := make(chan struct{})
	state.mu.Lock()
	state.relayListSyncDone = done
	state.mu.Unlock()

	go func() {
		time.Sleep(80 * time.Millisecond)
		close(done)
	}()

	start := time.Now()
	if _, err := (&AppServer{}).GetSettings(context.Background(), &pb.GetSettingsRequest{}); err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 60*time.Millisecond {
		t.Fatalf("GetSettings returned in %v, want it to wait for the sync", elapsed)
	}
}

// TestGetSettingsBoundedByContext asserts the wait cannot outlive the caller's
// context, so a stuck relay-list sync cannot hang the Settings screen.
func TestGetSettingsBoundedByContext(t *testing.T) {
	resetState(t)
	done := make(chan struct{})
	state.mu.Lock()
	state.relayListSyncDone = done
	state.mu.Unlock()
	// Close waits on relayListSyncDone; release it before resetState's cleanup.
	t.Cleanup(func() { close(done) })

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := (&AppServer{}).GetSettings(ctx, &pb.GetSettingsRequest{}); err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("GetSettings took %v, want it bounded by the context", elapsed)
	}
}
