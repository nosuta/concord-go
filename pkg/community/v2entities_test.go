package community

import (
	"encoding/json"
	"testing"
)

// TestV2ContentByteVectors pins examples.md §4.1: these are the exact
// content bytes Vector writes, pinned by its test
// contents_match_the_spec_vectors. A reader of another client may order
// keys differently, but a writer that wants byte parity with the reference
// implementation must produce these.
func TestV2ContentByteVectors(t *testing.T) {
	five := "0505050505050505050505050505050505050505050505050505050505050505"
	two := "0202020202020202020202020202020202020202020202020202020202020202"
	six := "0606060606060606060606060606060606060606060606060606060606060606"
	seven := "0707070707070707070707070707070707070707070707070707070707070707"
	eight := "0808080808080808080808080808080808080808080808080808080808080808"
	member := "531fe6068134503d2723133227c867ac8fa6c83c537e9a44c3c5bdbdcb1fe337"

	t.Run("role", func(t *testing.T) {
		want := `{"role_id":"` + five + `","name":"Moderators","rank":"M","permissions":"67108904","color":15158332,"display":true,"mentionable":true}`
		r, err := DecodeRoleV2([]byte(want))
		if err != nil {
			t.Fatal(err)
		}
		if r.Rank != "M" || r.Name != "Moderators" || r.Permissions != 67108904 || r.Color != 15158332 || !r.Display || !r.Mentionable {
			t.Fatalf("decoded role = %+v", r)
		}
		got, err := EncodeRoleV2(r)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	})

	t.Run("role deletion", func(t *testing.T) {
		want := `{"deleted":true,"role_id":"` + five + `"}`
		r, err := DecodeRoleV2([]byte(want))
		if err != nil || !r.Deleted {
			t.Fatalf("decode: %v, %+v", err, r)
		}
		got, err := EncodeRoleV2(r)
		if err != nil || string(got) != want {
			t.Errorf("got %s (%v), want %s", got, err, want)
		}
	})

	t.Run("everyone", func(t *testing.T) {
		want := `{"permissions":"4186112","legacy":["` + two + `"]}`
		e, err := DecodeEveryone([]byte(want))
		if err != nil {
			t.Fatal(err)
		}
		if e.Permissions != 4186112 || len(e.Legacy) != 1 {
			t.Fatalf("decoded everyone = %+v", e)
		}
		got, err := EncodeEveryone(e)
		if err != nil || string(got) != want {
			t.Errorf("got %s (%v), want %s", got, err, want)
		}
	})

	t.Run("acl everyone", func(t *testing.T) {
		want := `{"scope":"` + two + `","target":{"kind":"everyone"},"allow":"0","deny":"16384"}`
		a, err := DecodeACL([]byte(want))
		if err != nil {
			t.Fatal(err)
		}
		if a.Kind != ACLEveryone || a.Deny != 1<<14 {
			t.Fatalf("decoded acl = %+v", a)
		}
		got, err := EncodeACL(a)
		if err != nil || string(got) != want {
			t.Errorf("got %s (%v), want %s", got, err, want)
		}
	})

	t.Run("acl role", func(t *testing.T) {
		want := `{"scope":"` + two + `","target":{"kind":"role","id":"` + five + `"},"allow":"16384","deny":"0"}`
		a, err := DecodeACL([]byte(want))
		if err != nil || a.Kind != ACLRole || a.Allow != 1<<14 {
			t.Fatalf("decode: %v, %+v", err, a)
		}
		got, err := EncodeACL(a)
		if err != nil || string(got) != want {
			t.Errorf("got %s (%v), want %s", got, err, want)
		}
	})

	t.Run("acl member", func(t *testing.T) {
		want := `{"scope":"` + two + `","target":{"kind":"member","id":"` + member + `"},"allow":"0","deny":"131072"}`
		a, err := DecodeACL([]byte(want))
		if err != nil || a.Kind != ACLMember || a.Deny != 1<<17 {
			t.Fatalf("decode: %v, %+v", err, a)
		}
		got, err := EncodeACL(a)
		if err != nil || string(got) != want {
			t.Errorf("got %s (%v), want %s", got, err, want)
		}
	})

	t.Run("sync and unsync", func(t *testing.T) {
		want := `{"channel":"` + two + `","sync":"` + six + `"}`
		s, err := DecodeSync([]byte(want))
		if err != nil || s.SyncTo == nil {
			t.Fatalf("decode: %v, %+v", err, s)
		}
		got, err := EncodeSync(s)
		if err != nil || string(got) != want {
			t.Errorf("got %s (%v), want %s", got, err, want)
		}
		unsync := `{"channel":"` + two + `"}`
		s, err = DecodeSync([]byte(unsync))
		if err != nil || s.SyncTo != nil {
			t.Fatalf("unsync decode: %v, %+v", err, s)
		}
		got, err = EncodeSync(s)
		if err != nil || string(got) != unsync {
			t.Errorf("got %s (%v), want %s", got, err, unsync)
		}
	})

	t.Run("tenure", func(t *testing.T) {
		want := `{"member":"` + member + `","sealed":[{"rank":"D","permissions":"2066","heads":["` + seven + `","` + eight + `"]}]}`
		tr, err := DecodeTenure([]byte(want))
		if err != nil {
			t.Fatal(err)
		}
		if len(tr.Sealed) != 1 || tr.Sealed[0].Rank != "D" || tr.Sealed[0].Permissions != 2066 || len(tr.Sealed[0].Heads) != 2 {
			t.Fatalf("decoded tenure = %+v", tr)
		}
		got, err := EncodeTenure(tr)
		if err != nil || string(got) != want {
			t.Errorf("got %s (%v), want %s", got, err, want)
		}
	})

	t.Run("category and deletion", func(t *testing.T) {
		want := `{"name":"Staff","position":"B"}`
		c, err := DecodeCategory([]byte(want))
		if err != nil {
			t.Fatal(err)
		}
		got, err := EncodeCategory(c)
		if err != nil || string(got) != want {
			t.Errorf("got %s (%v), want %s", got, err, want)
		}
		del := `{"deleted":true}`
		c, err = DecodeCategory([]byte(del))
		if err != nil || !c.Deleted {
			t.Fatalf("delete decode: %v, %+v", err, c)
		}
		got, err = EncodeCategory(c)
		if err != nil || string(got) != del {
			t.Errorf("got %s (%v), want %s", got, err, del)
		}
	})

	t.Run("grant and banlist", func(t *testing.T) {
		want := `{"member":"` + member + `","role_ids":["` + five + `"]}`
		g, err := decodeGrant([]byte(want))
		if err != nil {
			t.Fatal(err)
		}
		got, err := g.Encode()
		if err != nil || string(got) != want {
			t.Errorf("got %s (%v), want %s", got, err, want)
		}
		ban := `["` + member + `"]`
		list, err := DecodeBanlist([]byte(ban))
		if err != nil {
			t.Fatal(err)
		}
		got, err = list.Encode()
		if err != nil || string(got) != ban {
			t.Errorf("got %s (%v), want %s", got, err, ban)
		}
	})

	t.Run("channels", func(t *testing.T) {
		for _, want := range []string{
			`{"name":"general","private":false}`,
			`{"name":"lounge","private":false,"position":"N","view":"voice"}`,
			`{"name":"general","private":false,"deleted":true}`,
		} {
			def, err := DecodeChannelMetadata([]byte(want))
			if err != nil {
				t.Fatal(err)
			}
			got, err := (ChannelDefinition{
				Name: def.Name, Private: def.Private, Deleted: def.Deleted,
				Custom: def.Custom, Extra: def.Extra,
			}).Encode()
			if err != nil || string(got) != want {
				t.Errorf("got %s (%v), want %s", got, err, want)
			}
		}
	})
}

// TestV2RoleRoundTripsUnknownFields enforces CORD-02 §6: a rename must not
// strip another client's fields from a Role (e.g. Vector's reserved `key`).
func TestV2RoleRoundTripsUnknownFields(t *testing.T) {
	raw := `{"role_id":"0505050505050505050505050505050505050505050505050505050505050505","name":"Old","rank":"M","permissions":"1","color":0,"display":false,"mentionable":false,"vector/key":"abc"}`
	r, err := DecodeRoleV2([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	r.Name = "New"
	got, err := EncodeRoleV2(r)
	if err != nil {
		t.Fatal(err)
	}
	var check map[string]json.RawMessage
	if err := json.Unmarshal(got, &check); err != nil {
		t.Fatal(err)
	}
	if string(check["vector/key"]) != `"abc"` {
		t.Errorf("unknown field lost: %s", got)
	}
}

func TestValidRankKey(t *testing.T) {
	for _, s := range []string{"V", "M", "ZZ", "a9", "0123456789abcdefghijklmnopqrstuv"} {
		if !ValidRankKey(s) {
			t.Errorf("ValidRankKey(%q) = false, want true", s)
		}
	}
	for _, s := range []string{"", "A0", "A-", "A_", "a b", "0123456789abcdefghijklmnopqrstuvwxyz"} {
		if ValidRankKey(s) {
			t.Errorf("ValidRankKey(%q) = true, want false", s)
		}
	}
}
