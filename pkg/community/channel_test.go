package community

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/nosuta/nostr"
)

func TestChannelDefinitionEncode(t *testing.T) {
	if _, err := (ChannelDefinition{}).Encode(); !errors.Is(err, ErrChannelDefinition) {
		t.Fatal("empty name must be refused")
	}
	if _, err := (ChannelDefinition{Name: string(make([]byte, MaxMetadataName+1))}).Encode(); !errors.Is(err, ErrChannelDefinition) {
		t.Fatal("oversized name must be refused")
	}
	data, err := (ChannelDefinition{Name: "general"}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"name":"general","private":false}` {
		t.Fatalf("public content = %s", data)
	}
	data, err = (ChannelDefinition{Name: "secret", Private: true, Deleted: true}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"name":"secret","private":true,"deleted":true}` {
		t.Fatalf("deleted content = %s", data)
	}
	if _, err := NewChannelID(); err != nil {
		t.Fatal(err)
	}
	if key, err := NewChannelKey(); err != nil || key == ([32]byte{}) {
		t.Fatalf("channel key = %x, %v", key, err)
	}
	if NextChannelEpoch(0) != 1 || NextChannelEpoch(1) != 2 {
		t.Fatal("channel epochs must climb from 1 and never reset")
	}
}

// TestChannelDefinitionRoundTripsUnknownFields guards CORD-02 §6: a field this
// revision does not interpret must survive a re-encode, so a rename from a
// client without forum support cannot revert a Channel's "view" to chat.
func TestChannelDefinitionRoundTripsUnknownFields(t *testing.T) {
	content := []byte(`{"name":"discussions","private":false,"view":"forum","topic":"Release notes","cursor":42,"custom":{"armada.order":{"position":3}}}`)
	meta, err := DecodeChannelMetadata(content)
	if err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string]string{
		"view":   `"forum"`,
		"topic":  `"Release notes"`,
		"cursor": `42`,
	} {
		if got := string(meta.Extra[field]); got != want {
			t.Fatalf("%s = %s, want %s", field, got, want)
		}
	}
	if _, ok := meta.Extra["name"]; ok {
		t.Fatal("a known field must not be carried in Extra")
	}
	if got := string(meta.Custom["armada.order"]); got != `{"position":3}` {
		t.Fatalf("custom = %s, want preserved", got)
	}

	// The engine's merge path restates only the fields its caller owns
	// (name/private) and carries the folded Extra and Custom across.
	def := ChannelDefinition{Name: "renamed", Private: meta.Private, Custom: meta.Custom, Extra: meta.Extra}
	data, err := def.Encode()
	if err != nil {
		t.Fatal(err)
	}
	renamed, err := DecodeChannelMetadata(data)
	if err != nil {
		t.Fatalf("re-decode %s: %v", data, err)
	}
	if renamed.Name != "renamed" {
		t.Fatalf("name = %q, want renamed", renamed.Name)
	}
	for _, field := range []string{"view", "topic", "cursor"} {
		if got, want := string(renamed.Extra[field]), string(meta.Extra[field]); got != want {
			t.Fatalf("%s = %s, want %s", field, got, want)
		}
	}
	if got := string(renamed.Custom["armada.order"]); got != `{"position":3}` {
		t.Fatalf("custom = %s, want preserved", got)
	}
}

// TestChannelDefinitionExtraCannotShadowKnownFields keeps the typed fields
// authoritative even when an Extra entry carries one of their names, and
// rejects a malformed raw value.
func TestChannelDefinitionExtraCannotShadowKnownFields(t *testing.T) {
	data, err := (ChannelDefinition{
		Name:    "general",
		Private: false,
		Extra: map[string]json.RawMessage{
			"name":    json.RawMessage(`"evil"`),
			"private": json.RawMessage(`true`),
			"custom":  json.RawMessage(`{"x":1}`),
			"view":    json.RawMessage(`"forum"`),
		},
	}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	meta, err := DecodeChannelMetadata(data)
	if err != nil {
		t.Fatalf("decode %s: %v", data, err)
	}
	if meta.Name != "general" || meta.Private {
		t.Fatalf("known fields were overridden: %+v", meta)
	}
	if meta.Custom != nil {
		t.Fatalf("custom was overridden by Extra: %#v", meta.Custom)
	}
	if string(meta.Extra["view"]) != `"forum"` {
		t.Fatalf("view = %s, want preserved", meta.Extra["view"])
	}

	// Unknown fields encode in sorted order, so one state has one spelling.
	extra := map[string]json.RawMessage{"b": json.RawMessage(`1`), "a": json.RawMessage(`2`)}
	first, err := (ChannelDefinition{Name: "x", Extra: extra}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	second, err := (ChannelDefinition{Name: "x", Extra: extra}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Fatalf("encode is not deterministic: %s vs %s", first, second)
	}

	if _, err := (ChannelDefinition{Name: "x", Extra: map[string]json.RawMessage{"view": json.RawMessage(`{`)}}).Encode(); !errors.Is(err, ErrChannelDefinition) {
		t.Fatalf("invalid extra json must be refused, got %v", err)
	}
}

func TestChannelLifecycle(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	st, err := NewState(access, 0)
	if err != nil {
		t.Fatal(err)
	}
	chID := [32]byte{0x5c}

	// Create a Public Channel.
	create, err := ChannelRumor(owner.Public(), chID, 1, nil, ChannelDefinition{Name: "general"}, nil, nostr.Timestamp(1))
	if err != nil {
		t.Fatal(err)
	}
	_, h1, err := VerifyEdition(create)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(create); err != nil {
		t.Fatal(err)
	}

	// Rename it.
	rename, err := ChannelRumor(owner.Public(), chID, 2, &h1, ChannelDefinition{Name: "lounge"}, nil, nostr.Timestamp(2))
	if err != nil {
		t.Fatal(err)
	}
	_, h2, err := VerifyEdition(rename)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(rename); err != nil {
		t.Fatal(err)
	}
	if ch := st.Channel[chID]; ch.Name != "lounge" || ch.Private {
		t.Fatalf("rename not folded: %+v", ch)
	}

	// Privatise: a key rotation at the next independent epoch, then flip the
	// metadata flag as one authorized action (CORD-03 §2).
	key, err := NewChannelKey()
	if err != nil || key == ([32]byte{}) {
		t.Fatal(err)
	}
	epoch := NextChannelEpoch(0)
	privatise, err := ChannelRumor(owner.Public(), chID, 3, &h2, ChannelDefinition{Name: "lounge", Private: true}, nil, nostr.Timestamp(3))
	if err != nil {
		t.Fatal(err)
	}
	_, h3, err := VerifyEdition(privatise)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(privatise); err != nil {
		t.Fatal(err)
	}
	if ch := st.Channel[chID]; !ch.Private {
		t.Fatal("privatisation not folded")
	}
	if epoch != 1 {
		t.Fatalf("first privatisation epoch = %d", epoch)
	}
	// A re-privatisation after flipping back climbs, never resets.
	if NextChannelEpoch(epoch) != 2 {
		t.Fatal("re-privatisation must climb")
	}

	// Flip back to Public; the id is unchanged.
	publish, err := ChannelRumor(owner.Public(), chID, 4, &h3, ChannelDefinition{Name: "lounge"}, nil, nostr.Timestamp(4))
	if err != nil {
		t.Fatal(err)
	}
	_, h4, err := VerifyEdition(publish)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(publish); err != nil {
		t.Fatal(err)
	}
	if ch := st.Channel[chID]; ch.Private {
		t.Fatal("de-privatisation not folded")
	}

	// Delete it; the id leaves the active set.
	del, err := ChannelRumor(owner.Public(), chID, 5, &h4, ChannelDefinition{Name: "lounge", Deleted: true}, nil, nostr.Timestamp(5))
	if err != nil {
		t.Fatal(err)
	}
	_, h5, err := VerifyEdition(del)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(del); err != nil {
		t.Fatal(err)
	}
	if len(st.ActiveChannels()) != 0 {
		t.Fatal("deleted channel must leave the active set")
	}

	// Deletion is terminal: no later edition may revive or edit the id.
	revive, err := ChannelRumor(owner.Public(), chID, 6, &h5, ChannelDefinition{Name: "zombie"}, nil, nostr.Timestamp(6))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(revive); !errors.Is(err, ErrChannelDeleted) {
		t.Fatalf("reviving a deleted channel must fail, got %v", err)
	}
}

func TestChannelCreateDeletedRefused(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	st, err := NewState(access, 0)
	if err != nil {
		t.Fatal(err)
	}
	chID := [32]byte{0x01}
	rumor, err := ChannelRumor(owner.Public(), chID, 1, nil, ChannelDefinition{Name: "ghost", Deleted: true}, nil, nostr.Timestamp(1))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(rumor); !errors.Is(err, ErrChannelDefinition) {
		t.Fatalf("a genesis channel cannot arrive deleted, got %v", err)
	}
}

func TestActiveChannelsOrdered(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	st, err := NewState(access, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range [][32]byte{{0x02}, {0x01}} {
		rumor, err := ChannelRumor(owner.Public(), id, 1, nil, ChannelDefinition{Name: "general"}, nil, nostr.Timestamp(1))
		if err != nil {
			t.Fatal(err)
		}
		if err := st.ApplyEdition(rumor); err != nil {
			t.Fatal(err)
		}
	}
	active := st.ActiveChannels()
	if len(active) != 2 || active[0].ChannelID != ([32]byte{0x01}) || active[1].ChannelID != ([32]byte{0x02}) {
		t.Fatalf("active channels must be ordered by id: %v", active)
	}
}

func TestChannelStaffEditViaVac(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	st, err := NewState(access, 0)
	if err != nil {
		t.Fatal(err)
	}
	member := nostr.SecretKey{2}

	// The owner grants a MANAGE_CHANNELS role.
	role := [32]byte{0xa1}
	roleEdition, roleHash := editionBuilder{actor: owner, vsk: VSKRole, eid: role, version: 1,
		content: json.RawMessage(roleJSON(role, 5, PermManageChannels))}.build(t)
	if err := st.ApplyEdition(roleEdition.Rumor); err != nil {
		t.Fatal(err)
	}
	grantEID := grantLocator(access.Identity.ID, member.Public())
	grantEdition, grantHash := editionBuilder{actor: owner, vsk: VSKGrant, eid: grantEID, version: 1,
		content: json.RawMessage(grantJSON(member.Public(), role))}.build(t)
	if err := st.ApplyEdition(grantEdition.Rumor); err != nil {
		t.Fatal(err)
	}
	_ = roleHash

	// The member creates a channel citing their Grant.
	chID := [32]byte{0x7a}
	vac := &Vac{GrantEID: grantEID, Version: 1, Hash: grantHash}
	rumor, err := ChannelRumor(member.Public(), chID, 1, nil, ChannelDefinition{Name: "staff-made"}, vac, nostr.Timestamp(1))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(rumor); err != nil {
		t.Fatalf("MANAGE_CHANNELS holder must create a channel: %v", err)
	}
	if ch := st.Channel[chID]; ch.Name != "staff-made" {
		t.Fatal("staff channel not folded")
	}
}
