package community

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/nosuta/concord-go/pkg/ckdf"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip44"
)

func TestWrappedBlobJSON(t *testing.T) {
	const locator = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	const raw = `{"locator":"` + locator + `","wrapped":"AQID+/=="}`
	var want WrappedBlob
	for i := range want.Locator {
		want.Locator[i] = byte(i)
	}
	want.Wrapped = "AQID+/=="
	encoded, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != raw {
		t.Fatalf("wire JSON = %s, want %s", encoded, raw)
	}
	var got WrappedBlob
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("decoded blob = %v, want %v", got, want)
	}
}

func TestWrappedBlobJSONRejectsInvalidLocator(t *testing.T) {
	for name, locator := range map[string]string{
		"empty":     `""`,
		"short":     `"` + strings.Repeat("a", 63) + `"`,
		"long":      `"` + strings.Repeat("a", 65) + `"`,
		"uppercase": `"` + strings.Repeat("A", 64) + `"`,
		"nonhex":    `"` + strings.Repeat("g", 64) + `"`,
		"array":     `[` + strings.Repeat("0,", 31) + `0]`,
		"null":      `null`,
		"number":    `123`,
		"object":    `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			var blob WrappedBlob
			if err := json.Unmarshal([]byte(`{"locator":`+locator+`,"wrapped":"AAAA"}`), &blob); err == nil {
				t.Fatal("invalid locator accepted")
			}
		})
	}
	for _, raw := range []string{`{"wrapped":"AAAA"}`, `null`, `[]`} {
		var blob WrappedBlob
		if err := json.Unmarshal([]byte(raw), &blob); err == nil {
			t.Fatalf("missing locator accepted: %s", raw)
		}
	}
}

func TestChannelBlobRoundTrip(t *testing.T) {
	rotator := nostr.SecretKey{1}
	recipient := nostr.SecretKey{2}
	chID := [32]byte{0x5c}
	var newKey [32]byte
	for i := range newKey {
		newKey[i] = byte(i + 1)
	}
	blob := ChannelBlob{ScopeID: chID, Epoch: 3, NewKey: newKey}
	plain := blob.encode()
	if len(plain) != BlobChannelSize {
		t.Fatalf("channel blob width = %d", len(plain))
	}
	wrapped, err := wrapBlob(context.Background(), plain, keyOf(rotator), recipient.Public())
	if err != nil {
		t.Fatal(err)
	}
	rumor := nostr.Event{Kind: 3303, PubKey: rotator.Public(), CreatedAt: 10, Content: mustJSON(t, []WrappedBlob{wrapped})}
	rumor.ID = rumor.GetID()

	got, err := OpenBlob(context.Background(), rumor, keyOf(recipient), rotator.Public(), chID, 3, [32]byte{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatal("blob plaintext did not roundtrip")
	}
	// A wrong epoch/scope must not accept the blob.
	if _, err := OpenBlob(context.Background(), rumor, keyOf(recipient), rotator.Public(), chID, 4, [32]byte{}); err == nil {
		t.Fatal("epoch mismatch must be refused")
	}
}

// TestRekeyBlobSealedPlaintextIsBase64 pins the CORD-06 §1 wire convention
// reference clients (Armada) implement: the NIP-44 plaintext is the standard
// base64 of the raw blob bytes, not the bytes cast to a string. Getting this
// wrong makes a peer treat the rotation as excluding it.
func TestRekeyBlobSealedPlaintextIsBase64(t *testing.T) {
	rotator := nostr.SecretKey{1}
	recipient := nostr.SecretKey{2}
	chID := [32]byte{0x5c}
	blob := ChannelBlob{ScopeID: chID, Epoch: 3, NewKey: [32]byte{9, 1, 2}}
	plain := blob.encode()

	wrapped, err := wrapBlob(context.Background(), plain, keyOf(rotator), recipient.Public())
	if err != nil {
		t.Fatal(err)
	}
	conv, err := nip44.GenerateConversationKey(rotator.Public(), recipient)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := nip44.Decrypt(wrapped.Wrapped, conv)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil {
		t.Fatalf("sealed plaintext is not standard base64: %v (%q)", err, sealed)
	}
	if !bytes.Equal(decoded, plain) {
		t.Fatal("base64 plaintext does not decode to the blob")
	}

	// The old, non-interoperable form (raw bytes as the plaintext) must be
	// refused rather than silently accepted.
	raw, err := nip44.Encrypt(string(plain), conv)
	if err != nil {
		t.Fatal(err)
	}
	bad := WrappedBlob{Locator: wrapped.Locator, Wrapped: raw}
	rumor := nostr.Event{Kind: 3303, PubKey: rotator.Public(), Content: mustJSON(t, []WrappedBlob{bad})}
	if _, err := OpenBlob(context.Background(), rumor, keyOf(recipient), rotator.Public(), chID, 3, [32]byte{}); err == nil {
		t.Fatal("a raw-bytes blob must be refused")
	}
}

func TestBaseBlobs(t *testing.T) {
	rotator := nostr.SecretKey{1}
	member := nostr.SecretKey{2}
	staff := nostr.SecretKey{3}
	access, err := NewAccess(rotator.Public())
	if err != nil {
		t.Fatal(err)
	}
	var newRoot, newControl [32]byte
	for i := range newRoot {
		newRoot[i] = byte(i + 3)
		newControl[i] = byte(i + 7)
	}
	// The new control signer keypair derives from the minted control_root.
	epoch5 := uint64(5)
	signer, err := ckdf.NewGroupKey(LabelControlSigner, newControl[:], access.Identity.ID[:], &epoch5)
	if err != nil {
		t.Fatal(err)
	}
	newPK := signer.PublicKey

	memberPlain := BaseMemberBlob{Epoch: 5, NewRoot: newRoot, NewControlPK: newPK}.encode()
	if len(memberPlain) != BlobBaseMemberSize {
		t.Fatalf("member blob width = %d", len(memberPlain))
	}
	staffPlain := BaseStaffBlob{Epoch: 5, NewRoot: newRoot, NewControlPK: newPK, NewControlRoot: newControl}.encode()
	if len(staffPlain) != BlobBaseStaffSize {
		t.Fatalf("staff blob width = %d", len(staffPlain))
	}

	wm, err := wrapBlob(context.Background(), memberPlain, keyOf(rotator), member.Public())
	if err != nil {
		t.Fatal(err)
	}
	ws, err := wrapBlob(context.Background(), staffPlain, keyOf(rotator), staff.Public())
	if err != nil {
		t.Fatal(err)
	}
	rumor := nostr.Event{Kind: 3303, PubKey: rotator.Public(), Content: mustJSON(t, []WrappedBlob{wm, ws})}
	rumor.ID = rumor.GetID()

	gotM, err := OpenBlob(context.Background(), rumor, keyOf(member), rotator.Public(), BaseScopeID, 5, access.Identity.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotM) != BlobBaseMemberSize {
		t.Fatalf("member got %d bytes", len(gotM))
	}
	gotS, err := OpenBlob(context.Background(), rumor, keyOf(staff), rotator.Public(), BaseScopeID, 5, access.Identity.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotS[104:136], newControl[:]) {
		t.Fatal("staff blob must carry the new control_root")
	}

	// A 72-byte base blob is the legacy form: readable, no control fields.
	legacy := BaseMemberBlob{Epoch: 4, NewRoot: newRoot}.encode()[:BlobLegacyBaseSize]
	wl, err := wrapBlob(context.Background(), legacy, keyOf(rotator), member.Public())
	if err != nil {
		t.Fatal(err)
	}
	rumorL := nostr.Event{Kind: 3303, PubKey: rotator.Public(), Content: mustJSON(t, []WrappedBlob{wl})}
	rumorL.ID = rumorL.GetID()
	gotL, err := OpenBlob(context.Background(), rumorL, keyOf(member), rotator.Public(), BaseScopeID, 4, access.Identity.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotL) != BlobLegacyBaseSize {
		t.Fatalf("legacy blob width = %d", len(gotL))
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRekeyAddressesAndCommitment(t *testing.T) {
	access, err := NewAccess(nostr.SecretKey{1}.Public())
	if err != nil {
		t.Fatal(err)
	}
	chID := [32]byte{0x9a}
	addr0, err := ChannelRekeyAddress(access.CommunityRoot, chID, 0)
	if err != nil {
		t.Fatal(err)
	}
	addr1, err := ChannelRekeyAddress(access.CommunityRoot, chID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if addr0 == addr1 {
		t.Fatal("rekey addresses must rotate with the epoch")
	}
	base, err := BaseRekeyAddress(access.CommunityRoot, access.Identity.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if base == addr0 {
		t.Fatal("base rekey address must differ from channel rekey")
	}
	// Commitment is deterministic and binds both epoch and key.
	c1 := EpochKeyCommitment(2, [32]byte{1})
	c2 := EpochKeyCommitment(3, [32]byte{2})
	if c1 == c2 {
		t.Fatal("different epochs/keys must derive different commitments")
	}
}

func TestRekeyRumorBuild(t *testing.T) {
	rotator := nostr.SecretKey{1}
	var scope [32]byte
	scope[0] = 0x5c
	var prevKey [32]byte
	for i := range prevKey {
		prevKey[i] = byte(i + 2)
	}
	var blobs []WrappedBlob
	for i := 0; i < 5; i++ {
		blobs = append(blobs, WrappedBlob{Locator: [32]byte{byte(i)}, Wrapped: "AAAA"})
	}
	r := RekeyRumor{Rotator: rotator.Public(), ScopeID: scope, NewEpoch: 3, PrevEpoch: 2,
		PrevKey: prevKey, Blobs: blobs, ChunkSize: 2}
	chunks, err := r.Build(100)
	if err != nil {
		t.Fatal(err)
	}
	if len(chunks) != 3 {
		t.Fatalf("5 blobs / 2 per chunk = 3 chunks, got %d", len(chunks))
	}
	// All chunks share continuity fields; chunk indexes count 1..n.
	for i, c := range chunks {
		if c.Kind != 3303 || c.PubKey != rotator.Public() {
			t.Fatal("wrong rumor shape")
		}
		if c.Tags[1][1] != "3" || c.Tags[2][1] != "2" {
			t.Fatal("continuity tags wrong")
		}
		if c.Tags[4][1] != wire.TagNumber(uint64(i+1)) || c.Tags[4][2] != "3" {
			t.Fatalf("chunk tag wrong: %v", c.Tags[4])
		}
	}
	// Non-contiguous epochs are refused.
	bad := r
	bad.PrevEpoch = 1
	if _, err := bad.Build(100); err == nil {
		t.Fatal("epoch gap must be refused")
	}
	// A negative timestamp is refused.
	if _, err := r.Build(-1); err == nil {
		t.Fatal("negative timestamp must be refused")
	}
	// The all-zero rotator is the only invalid key the build can see now that
	// it holds a public key rather than a secret.
	zero := r
	zero.Rotator = nostr.PubKey{}
	if _, err := zero.Build(100); err == nil {
		t.Fatal("zero rotator must be refused")
	}
	// The per-chunk cap is enforced: the default is the max and explicit
	// sizes above it are refused.
	capped := r
	capped.ChunkSize = MaxRekeyChunk + 1
	if _, err := capped.Build(100); err == nil {
		t.Fatal("chunk size above the cap must be refused")
	}
	full := r
	full.ChunkSize = 0
	full.Blobs = make([]WrappedBlob, MaxRekeyChunk+1)
	for i := range full.Blobs {
		full.Blobs[i] = WrappedBlob{Locator: [32]byte{byte(i)}, Wrapped: "AAAA"}
	}
	events, err := full.Build(100)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("121 blobs at the default cap must yield 2 chunks, got %d", len(events))
	}
	var decoded []WrappedBlob
	if err := json.Unmarshal([]byte(events[0].Content), &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != MaxRekeyChunk {
		t.Fatalf("default chunk holds %d blobs, want %d", len(decoded), MaxRekeyChunk)
	}
	var raw []map[string]string
	if err := json.Unmarshal([]byte(events[0].Content), &raw); err != nil {
		t.Fatal(err)
	}
	for _, entry := range raw {
		if _, ok := entry["locator"]; !ok {
			t.Fatal("blob JSON must carry a locator key")
		}
		if _, ok := entry["wrapped"]; !ok {
			t.Fatal("blob JSON must carry a wrapped key")
		}
		if len(entry) != 2 {
			t.Fatal("blob JSON must have exactly two keys")
		}
		if _, err := hex.DecodeString(entry["locator"]); err != nil {
			t.Fatalf("locator on the wire must be hex: %v", err)
		}
		if entry["locator"] != strings.ToLower(entry["locator"]) {
			t.Fatal("wire locator must be lowercase")
		}
	}
	// A provided Vac is cited by every chunk.
	vac := &Vac{GrantEID: [32]byte{0xaa}, Version: 4, Hash: [32]byte{0xbb}}
	withVac := r
	withVac.Vac = vac
	vacChunks, err := withVac.Build(100)
	if err != nil {
		t.Fatal(err)
	}
	wantTag := vac.Tag()
	for i, c := range vacChunks {
		last := c.Tags[len(c.Tags)-1]
		if !reflect.DeepEqual(last, wantTag) {
			t.Fatalf("chunk %d vac tag = %v, want %v", i, last, wantTag)
		}
	}
	// Authority: BAN for the base, MANAGE_CHANNELS for a channel scope.
	if r.RequiredPermission() != PermManageChannels {
		t.Fatal("channel scope requires MANAGE_CHANNELS")
	}
	base := r
	base.ScopeID = BaseScopeID
	if base.RequiredPermission() != PermBan {
		t.Fatal("base scope requires BAN")
	}
}
