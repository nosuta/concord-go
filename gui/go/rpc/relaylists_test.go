package rpc

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/client"
	"github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/nostr"
)

// TestRelayCooldownsRoundTrip covers the persisted relay cooldown that stops a
// dead relay in the account's set from being re-dialled on every start.
func TestRelayCooldownsRoundTrip(t *testing.T) {
	st := resetState(t)
	r := relayCooldowns{store: st}
	if len(r.LoadCooldowns()) != 0 {
		t.Fatalf("fresh store cooldowns = %v, want empty", r.LoadCooldowns())
	}
	r.SaveCooldowns(map[string]int64{"wss://dead.example": 123})
	got := r.LoadCooldowns()
	if got["wss://dead.example"] != 123 {
		t.Fatalf("cooldowns = %v, want the saved entry", got)
	}
}

// TestBootstrapSeedDoesNotOutrankRemoteRelayList covers the login bootstrap:
// onboarding seeds the curated defaults before an account exists. That seed must
// not claim a user-edit timestamp, or an imported account's older, real
// NIP-65/NIP-17 lists would lose the newest-wins comparison, leaving the
// defaults in place (and a later save would publish them over the real lists).
func TestBootstrapSeedDoesNotOutrankRemoteRelayList(t *testing.T) {
	resetState(t)
	ctx := context.Background()

	if _, err := state.setSettings(ctx, settingsData{
		Relays:      []string{"wss://default-out.example"},
		InboxRelays: []string{"wss://default-in.example"},
		DmRelays:    []string{"wss://default-dm.example"},
	}); err != nil {
		t.Fatalf("bootstrap setSettings: %v", err)
	}
	state.mu.Lock()
	if state.settings.RelaysUpdatedAt != 0 || state.settings.DmRelaysUpdatedAt != 0 {
		t.Fatalf("bootstrap seed stamped edit times %d/%d, want 0/0",
			state.settings.RelaysUpdatedAt, state.settings.DmRelaysUpdatedAt)
	}
	state.mu.Unlock()

	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}
	state.mu.Lock()
	engine := state.engine
	account := state.active
	state.mu.Unlock()

	// An older remote list (authored before this device ever saw the account)
	// must still win over the bootstrap defaults.
	state.applyRelayLists(engine, account, client.RelayLists{
		Write:  []string{"wss://real-out.example"},
		Read:   []string{"wss://real-in.example"},
		ReadAt: 500,
		Dm:     []string{"wss://real-dm.example"},
		DmAt:   500,
	})

	got := state.getSettings()
	if !equalStrings(got.Relays, []string{"wss://real-out.example"}) ||
		!equalStrings(got.InboxRelays, []string{"wss://real-in.example"}) ||
		!equalStrings(got.DmRelays, []string{"wss://real-dm.example"}) {
		t.Fatalf("bootstrap defaults were not replaced by the remote list: %+v", got)
	}
}

// TestApplyRelayListsNewestWins covers the newest-wins rule: a remote NIP-65
// (kind 10002) or NIP-17 (kind 10050) list newer than the local edit time is
// adopted into settings; an older one is ignored.
func TestApplyRelayListsNewestWins(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	sk := nostr.Generate()
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: sk.Hex()}); err != nil {
		t.Fatalf("ImportSecret: %v", err)
	}

	state.mu.Lock()
	engine := state.engine
	account := state.active
	state.settings.RelaysUpdatedAt = 1_000
	state.settings.DmRelaysUpdatedAt = 1_000
	state.mu.Unlock()

	state.applyRelayLists(engine, account, client.RelayLists{
		Write:  []string{"wss://remote-write.example"},
		Read:   []string{"wss://remote-read.example"},
		ReadAt: 2_000,
		Dm:     []string{"wss://remote-dm.example"},
		DmAt:   2_000,
	})

	got := state.getSettings()
	if !equalStrings(got.Relays, []string{"wss://remote-write.example"}) {
		t.Fatalf("Outbox = %v, want the remote write relay", got.Relays)
	}
	if !equalStrings(got.InboxRelays, []string{"wss://remote-read.example"}) {
		t.Fatalf("Inbox = %v, want the remote read relay", got.InboxRelays)
	}
	if !equalStrings(got.DmRelays, []string{"wss://remote-dm.example"}) {
		t.Fatalf("DM = %v, want the remote DM relay", got.DmRelays)
	}
	if got.RelaysUpdatedAt != 2_000 || got.DmRelaysUpdatedAt != 2_000 {
		t.Fatalf("timestamps = %d/%d, want 2000/2000", got.RelaysUpdatedAt, got.DmRelaysUpdatedAt)
	}

	// An older remote list must not overwrite the adopted one.
	state.mu.Lock()
	engine = state.engine
	state.mu.Unlock()
	state.applyRelayLists(engine, account, client.RelayLists{
		Write:  []string{"wss://stale.example"},
		ReadAt: 1_500,
		Dm:     []string{"wss://stale-dm.example"},
		DmAt:   1_500,
	})
	got = state.getSettings()
	if !equalStrings(got.Relays, []string{"wss://remote-write.example"}) ||
		!equalStrings(got.DmRelays, []string{"wss://remote-dm.example"}) {
		t.Fatalf("stale remote list overwrote settings: %+v", got)
	}
}
