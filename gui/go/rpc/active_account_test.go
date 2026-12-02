package rpc

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/gui/pb"
	"github.com/nosuta/nostr"
)

// TestChooseActiveAccountPrefersPersisted covers the restore rule: the account
// the user last had active wins when it is still registered, even when it is
// not first in the account list; a stale preference falls back to the first
// local, then the first external/bunker account.
func TestChooseActiveAccountPrefersPersisted(t *testing.T) {
	localA := nostr.Generate().Public()
	localB := nostr.Generate().Public()
	extA := nostr.Generate().Public()
	extB := nostr.Generate().Public()
	secrets := map[nostr.PubKey]nostr.SecretKey{localA: {}, localB: {}}
	ordered := []nostr.PubKey{localA, localB}
	externals := map[nostr.PubKey]struct{}{extA: {}, extB: {}}

	if got := chooseActiveAccount(extB, ordered, secrets, externals, nil); got != extB {
		t.Fatalf("persisted external: got %s, want %s", got.Hex(), extB.Hex())
	}
	if got := chooseActiveAccount(localB, ordered, secrets, externals, nil); got != localB {
		t.Fatalf("persisted local: got %s, want %s", got.Hex(), localB.Hex())
	}
	// A stale preference (account removed) falls back to the first local.
	if got := chooseActiveAccount(nostr.Generate().Public(), ordered, secrets, externals, nil); got != localA {
		t.Fatalf("stale pref: got %s, want first local %s", got.Hex(), localA.Hex())
	}
	// With no local accounts, an external is adopted.
	if got := chooseActiveAccount(nostr.PubKey{}, nil, nil, map[nostr.PubKey]struct{}{extA: {}}, nil); got != extA {
		t.Fatalf("external fallback: got %s, want %s", got.Hex(), extA.Hex())
	}
	if got := chooseActiveAccount(nostr.PubKey{}, nil, nil, nil, nil); got != (nostr.PubKey{}) {
		t.Fatalf("empty: got %s, want zero", got.Hex())
	}
}

// TestNip07ActiveAccountPersistsAcrossReload reproduces the reported bug: with
// two NIP-07 accounts the active choice must survive a reload instead of
// snapping back to the first account.
func TestNip07ActiveAccountPersistsAcrossReload(t *testing.T) {
	st := resetState(t)
	ctx := context.Background()
	first := nostr.Generate().Public()
	second := nostr.Generate().Public()

	for _, pk := range []nostr.PubKey{first, second} {
		if _, err := (&AccountServer{}).LoginNip07(ctx, &pb.LoginNip07Request{Pubkey: pk.Hex()}); err != nil {
			t.Fatalf("LoginNip07(%s): %v", pk.Hex(), err)
		}
	}
	// Logging in the second account made it active and persisted it.
	if got := loadActiveAccount(ctx, st); got != second {
		t.Fatalf("active after second login = %s, want %s", got.Hex(), second.Hex())
	}

	// Switching back and forth updates the persisted choice.
	if _, err := (&AccountServer{}).SelectAccount(ctx, &pb.SelectAccountRequest{Pubkey: first.Hex()}); err != nil {
		t.Fatalf("SelectAccount(first): %v", err)
	}
	if got := loadActiveAccount(ctx, st); got != first {
		t.Fatalf("active after selecting first = %s, want %s", got.Hex(), first.Hex())
	}
	if _, err := (&AccountServer{}).SelectAccount(ctx, &pb.SelectAccountRequest{Pubkey: second.Hex()}); err != nil {
		t.Fatalf("SelectAccount(second): %v", err)
	}

	// A reload restores the second account, not the first.
	externals := map[nostr.PubKey]struct{}{first: {}, second: {}}
	restored := chooseActiveAccount(loadActiveAccount(ctx, st), nil, nil, externals, nil)
	if restored != second {
		t.Fatalf("reload restored %s, want the last active %s", restored.Hex(), second.Hex())
	}

	list, err := (&AccountServer{}).ListAccounts(ctx, &pb.ListAccountsRequest{})
	if err != nil {
		t.Fatalf("ListAccounts: %v", err)
	}
	if list.ActiveAccount != second.Hex() {
		t.Fatalf("ListAccounts active = %s, want %s", list.ActiveAccount, second.Hex())
	}
}

// TestLogoutReselectsAndPersistsActive confirms removing the active account
// persists the replacement, so a later reload does not resurrect the gone one.
func TestLogoutReselectsAndPersistsActive(t *testing.T) {
	st := resetState(t)
	ctx := context.Background()
	a := nostr.Generate()
	b := nostr.Generate()

	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: a.Hex()}); err != nil {
		t.Fatalf("ImportSecret(a): %v", err)
	}
	if _, err := (&AccountServer{}).ImportSecret(ctx, &pb.ImportSecretRequest{Secret: b.Hex()}); err != nil {
		t.Fatalf("ImportSecret(b): %v", err)
	}
	// Importing b made it active.
	if got := loadActiveAccount(ctx, st); got != b.Public() {
		t.Fatalf("active after import = %s, want %s", got.Hex(), b.Public().Hex())
	}
	if _, err := (&AccountServer{}).LogoutAccount(ctx, &pb.LogoutAccountRequest{Pubkey: b.Public().Hex()}); err != nil {
		t.Fatalf("LogoutAccount(b): %v", err)
	}
	if got := loadActiveAccount(ctx, st); got != a.Public() {
		t.Fatalf("active after logout = %s, want %s", got.Hex(), a.Public().Hex())
	}
}
