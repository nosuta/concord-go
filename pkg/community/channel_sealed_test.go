package community

import (
	"encoding/json"
	"testing"

	"github.com/nosuta/concord-go/pkg/ckdf"
	"github.com/nosuta/nostr/nip44"
)

func sealedConvKey(t *testing.T, channelKey, channelID [32]byte, epoch uint64) [32]byte {
	t.Helper()
	key, err := ckdf.NewGroupKey(LabelChannel, channelKey[:], channelID[:], &epoch)
	if err != nil {
		t.Fatal(err)
	}
	return key.ConvKey
}

func TestSealedChannelRoundTrip(t *testing.T) {
	channelKey, channelID := [32]byte{0x31}, [32]byte{0x77}
	epoch := uint64(4)
	conv := sealedConvKey(t, channelKey, channelID, epoch)
	prev, creator, category := [32]byte{0x55}, [32]byte{0x66}, [32]byte{0x44}
	plain := SealedPlain{
		Name: "discussions", Topic: "Mods only", Position: "B", View: "forum",
		Category: &category,
		Creator:  &creator, Prev: &prev,
		Custom: map[string]json.RawMessage{"armada.git": json.RawMessage(`{"repositories":[]}`)},
		Extra:  map[string]json.RawMessage{"voice": json.RawMessage(`true`)},
	}
	content, err := EncodeSealedChannel(plain, conv, epoch, false)
	if err != nil {
		t.Fatal(err)
	}
	sealed, ok := ParseSealedChannel(content)
	if !ok || sealed.Epoch != epoch || sealed.Sealed == "" {
		t.Fatalf("parse = %+v/%v", sealed, ok)
	}
	opened, err := OpenSealedChannel(sealed, conv, &prev)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if opened.Name != "discussions" || opened.Topic != "Mods only" || opened.Position != "B" ||
		opened.View != "forum" || opened.Category == nil || *opened.Category != category ||
		opened.Creator == nil || *opened.Creator != creator {
		t.Fatalf("opened = %+v", opened)
	}
	if got := string(opened.Custom["armada.git"]); got != `{"repositories":[]}` {
		t.Errorf("custom object = %s, want preserved", got)
	}
	if got := string(opened.Extra["voice"]); got != `true` {
		t.Errorf("extra field = %s, want preserved", got)
	}

	// The plaintext keeps the custom object under "custom" and unknown
	// top-level fields beside it, as CORD-03 §2 requires.
	raw, err := nip44.Decrypt(sealed.Sealed, conv)
	if err != nil {
		t.Fatalf("decrypt plaintext: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		t.Fatalf("plaintext is not json: %v", err)
	}
	if _, ok := fields["custom"]; !ok {
		t.Errorf("plaintext has no custom object: %s", raw)
	}
	if _, ok := fields["voice"]; !ok {
		t.Errorf("plaintext dropped an unknown top-level field: %s", raw)
	}
	if string(fields["view"]) != `"forum"` {
		t.Errorf("plaintext view = %s, want forum", fields["view"])
	}

	// A seal naming another prev, or opened with another key, is unreadable.
	wrongPrev := [32]byte{0x99}
	if _, err := OpenSealedChannel(sealed, conv, &wrongPrev); err == nil {
		t.Error("seal with a wrong prev opened")
	}
	if _, err := OpenSealedChannel(sealed, sealedConvKey(t, [32]byte{0x32}, channelID, epoch), &prev); err == nil {
		t.Error("seal opened with a wrong key")
	}
	// A plain channel is not mistaken for the sealed form.
	if _, ok := ParseSealedChannel([]byte(`{"name":"general","private":false}`)); ok {
		t.Error("plain channel detected as sealed")
	}
}

// TestSealedPlainFromMetadata covers the public→private conversion input
// (CORD-03 §2): the seal must carry every field of the plain form, unknown
// fields included, not just the name.
func TestSealedPlainFromMetadata(t *testing.T) {
	category := [32]byte{0xab}
	meta := ChannelMetadata{
		Name:   "discussions",
		Custom: map[string]json.RawMessage{"armada.git": json.RawMessage(`{"repositories":[]}`)},
		Extra: map[string]json.RawMessage{
			"view":     json.RawMessage(`"forum"`),
			"topic":    json.RawMessage(`"Release notes"`),
			"position": json.RawMessage(`"M"`),
			"category": json.RawMessage(`"` + hex32(category) + `"`),
			"voice":    json.RawMessage(`true`),
			"future":   json.RawMessage(`{"x":1}`),
		},
	}
	plain := SealedPlainFromMetadata(meta)
	if plain.Name != "discussions" || plain.View != "forum" ||
		plain.Topic != "Release notes" || plain.Position != "M" {
		t.Fatalf("plain = %+v", plain)
	}
	if plain.Category == nil || *plain.Category != category {
		t.Errorf("category = %v, want %x", plain.Category, category)
	}
	if got := string(plain.Custom["armada.git"]); got != `{"repositories":[]}` {
		t.Errorf("custom = %s, want preserved", got)
	}
	if got := string(plain.Extra["voice"]); got != `true` {
		t.Errorf("voice = %s, want preserved", got)
	}
	if got := string(plain.Extra["future"]); got != `{"x":1}` {
		t.Errorf("unknown field = %s, want preserved", got)
	}
	for _, name := range []string{"view", "topic", "position", "category"} {
		if _, ok := plain.Extra[name]; ok {
			t.Errorf("%s duplicated in Extra", name)
		}
	}

	// A plain chat channel has no view field; the seal must not invent one.
	plain = SealedPlainFromMetadata(ChannelMetadata{Name: "general"})
	if plain.View != "" || plain.Category != nil || plain.Extra != nil {
		t.Errorf("default plain = %+v, want empty optional fields", plain)
	}
}

func TestSealedChannelStateAndSnapshot(t *testing.T) {
	st, a, owner := v2TestState(t)
	cid := a.Identity.ID
	every, _ := EncodeEveryone(Everyone{Permissions: EveryoneDefaultPerms})
	ed, _ := v2TestEdition(t, a, owner, VSKRoleV2, EveryoneLocator(cid), 1, nil, every, nil)
	if err := st.ApplyEdition(ed); err != nil {
		t.Fatal(err)
	}
	channelKey, channelID := [32]byte{0x31}, [32]byte{0x77}
	// Before rotation, the key is delivered by an invite/access plane (R4b);
	// the test supplies it directly to the reader.
	epoch := uint64(1)
	conv := sealedConvKey(t, channelKey, channelID, epoch)
	content, err := EncodeSealedChannel(SealedPlain{Name: "staff", Prev: nil}, conv, epoch, false)
	if err != nil {
		t.Fatal(err)
	}
	rumor, err := EditionRumorMarked(owner.Public(), VSKChannel, channelID, 1, nil, content, nil, EditionBinding(cid), 1700000000)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyEdition(rumor); err != nil {
		t.Fatal(err)
	}
	ch := st.Channel[channelID]
	if ch.Sealed == "" || !ch.Private || ch.Name != "" {
		t.Fatalf("sealed channel projection = %+v", ch)
	}
	if err := st.OpenSealedChannel(channelID, channelKey); err != nil {
		t.Fatalf("open: %v", err)
	}
	if got := st.Channel[channelID].Name; got != "staff" {
		t.Errorf("opened name = %q, want staff", got)
	}
	data, err := st.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	resumed, err := RestoreState(data)
	if err != nil {
		t.Fatal(err)
	}
	if resumed.Channel[channelID].Sealed != ch.Sealed || resumed.Channel[channelID].SealedEpoch != epoch {
		t.Error("sealed metadata lost across snapshot")
	}
	if err := resumed.OpenSealedChannel(channelID, channelKey); err != nil {
		t.Fatal(err)
	}
	if got := resumed.Channel[channelID].Name; got != "staff" {
		t.Errorf("name after restore = %q", got)
	}
}

func TestResealChannel(t *testing.T) {
	channelKey1, channelKey2, channelID := [32]byte{1}, [32]byte{2}, [32]byte{0x77}
	epoch1, epoch2 := uint64(1), uint64(2)
	oldConv := sealedConvKey(t, channelKey1, channelID, epoch1)
	newConv := sealedConvKey(t, channelKey2, channelID, epoch2)
	prev1, prev2 := [32]byte{0x33}, [32]byte{0x44}
	content, err := EncodeSealedChannel(SealedPlain{Name: "staff", Prev: &prev1}, oldConv, epoch1, false)
	if err != nil {
		t.Fatal(err)
	}
	resealed, err := ResealChannel(content, oldConv, newConv, epoch2, &prev2)
	if err != nil {
		t.Fatal(err)
	}
	outer, ok := ParseSealedChannel(resealed)
	if !ok || outer.Epoch != epoch2 {
		t.Fatalf("resealed outer = %+v/%v", outer, ok)
	}
	plain, err := OpenSealedChannel(outer, newConv, &prev2)
	if err != nil || plain.Name != "staff" || plain.Prev == nil || *plain.Prev != prev2 {
		t.Fatalf("opened reseal = %+v, err %v", plain, err)
	}
	// The old key can no longer open it.
	if _, err := OpenSealedChannel(outer, oldConv, &prev2); err == nil {
		t.Error("old key opened the resealed metadata")
	}
}
