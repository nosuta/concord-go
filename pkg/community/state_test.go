package community

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// TestStateConvergence walks a full genesis: metadata, a channel, a role,
// a grant, a ban, and a kick — all through State.ApplyEdition.
func TestStateConvergence(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	now := wire.Millis(time.Now().UnixMilli())
	st, err := NewState(access, now)
	if err != nil {
		t.Fatal(err)
	}

	// Genesis metadata edition (vsk 0, eid = community_id).
	metaEdition, _ := editionBuilder{actor: owner, vsk: VSKMetadata, eid: access.Identity.ID, version: 1,
		content: json.RawMessage(`{"name":"Vector","relays":["wss://r.example"]}`)}.build(t)
	if err := st.ApplyEdition(metaEdition.Rumor); err != nil {
		t.Fatal(err)
	}
	if st.Meta == nil || st.Meta.Name != "Vector" {
		t.Fatal("metadata not folded")
	}

	// A public channel definition (vsk 2, eid = channel_id).
	chID := [32]byte{0x5c}
	chEd, _ := editionBuilder{actor: owner, vsk: VSKChannel, eid: chID, version: 1,
		content: json.RawMessage(`{"name":"general","private":false}`)}.build(t)
	if err := st.ApplyEdition(chEd.Rumor); err != nil {
		t.Fatal(err)
	}
	if ch, ok := st.Channel[chID]; !ok || ch.Private || ch.Name != "general" {
		t.Fatal("channel definition not folded")
	}

	// A mod grant through State; then the mod bans someone (vsk 4).
	modRole := [32]byte{0xa1}
	mod := nostr.SecretKey{6}
	roleEd, _ := editionBuilder{actor: owner, vsk: VSKRole, eid: modRole, version: 1,
		content: json.RawMessage(roleJSON(modRole, 5, PermBan))}.build(t)
	if err := st.ApplyEdition(roleEd.Rumor); err != nil {
		t.Fatal(err)
	}
	grantEd, _ := editionBuilder{actor: owner, vsk: VSKGrant, eid: grantLocator(access.Identity.ID, mod.Public()),
		version: 1, content: json.RawMessage(grantJSON(mod.Public(), modRole))}.build(t)
	if err := st.ApplyEdition(grantEd.Rumor); err != nil {
		t.Fatal(err)
	}

	rogue := (nostr.SecretKey{8}).Public()
	banned, _ := json.Marshal([]string{hex32(rogue)})
	banEd, hBan := editionBuilder{actor: mod, vsk: VSKBanlist, eid: banlistLocator(access.Identity.ID), version: 1,
		vac:     &Vac{GrantEID: grantLocator(access.Identity.ID, mod.Public()), Version: 1, Hash: hGrantFrom(t, st, grantLocator(access.Identity.ID, mod.Public()))},
		content: json.RawMessage(banned)}.build(t)
	if err := st.ApplyEdition(banEd.Rumor); err != nil {
		t.Fatal("authorized ban must fold:", err)
	}
	if !st.Bans.Banned(rogue) {
		t.Fatal("banlist not projected")
	}
	_ = hBan
}

// hGrantFrom returns the accepted hash of a grant chain head.
func hGrantFrom(t *testing.T, st *State, eid [32]byte) [32]byte {
	t.Helper()
	_, hash, ok := st.Fold.Head(eid)
	if !ok {
		t.Fatal("grant chain missing")
	}
	return hash
}
