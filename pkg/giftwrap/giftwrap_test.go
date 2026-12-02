package giftwrap

import (
	"strings"
	"testing"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip44"
)

// testGroup builds a deterministic group-like keyset from a secret.
func testGroup(t *testing.T, seedByte byte) (nostr.SecretKey, nostr.PubKey, [32]byte) {
	t.Helper()
	var sk nostr.SecretKey
	for i := range sk {
		sk[i] = seedByte
	}
	pk := sk.Public()
	conv, err := nip44.GenerateConversationKey(pk, sk)
	if err != nil {
		t.Fatal(err)
	}
	return sk, pk, conv
}

// TestOpenWrapAcceptsCompactionTimestamp covers CORD-06: a compaction re-wraps
// a signed seal into a new epoch, so the wrap's created_at legitimately differs
// from the seal's (which keeps its original, signature-bound time).
func TestOpenWrapAcceptsCompactionTimestamp(t *testing.T) {
	sk, pk, conv := testGroup(t, 0x42)
	author := nostr.SecretKey{0x11}
	rumor := nostr.Event{
		Kind:      9,
		PubKey:    author.Public(),
		Content:   "compacted",
		CreatedAt: 1686840217,
		Tags:      nostr.Tags{},
	}
	seal, err := BuildSeal(KindSealEncrypted, rumor, author, conv)
	if err != nil {
		t.Fatal(err)
	}
	wrap, err := WrapSeal(seal, GroupAdapter(pk, sk, conv), nil)
	if err != nil {
		t.Fatal(err)
	}
	// Re-wrap at a later time, as a compaction would.
	wrap.CreatedAt = seal.CreatedAt + 3600
	wrap.ID = wrap.GetID()
	if err := wrap.Sign(sk); err != nil {
		t.Fatal(err)
	}
	view := ReadView{Address: pk, ConvKey: conv}
	opened, err := OpenWrap(wrap, view)
	if err != nil {
		t.Fatalf("compaction re-wrap must open: %v", err)
	}
	if opened.CreatedAt != seal.CreatedAt {
		t.Fatalf("seal timestamp changed: %d", opened.CreatedAt)
	}
}

func TestStreamWrapRoundTrip(t *testing.T) {
	sk, pk, conv := testGroup(t, 0x42)

	author := nostr.SecretKey{0x11}
	rumor := nostr.Event{
		Kind:      9,
		PubKey:    author.Public(),
		Content:   "Hey chat!",
		CreatedAt: 1686840217,
		Tags:      nostr.Tags{},
	}

	seal, err := BuildSeal(KindSealEncrypted, rumor, author, conv)
	if err != nil {
		t.Fatal(err)
	}

	group := GroupAdapter(pk, sk, conv)
	wrap, err := WrapSeal(seal, group, nil)
	if err != nil {
		t.Fatal(err)
	}

	// CORD-01 shape: fixed author = stream pubkey, one ephemeral p tag.
	if wrap.PubKey != pk {
		t.Fatalf("wrap author must be the stream pubkey, got %s", wrap.PubKey)
	}
	if wrap.Kind != 1059 {
		t.Fatalf("wrap kind must be 1059, got %d", wrap.Kind)
	}
	ps := wrap.Tags.Find("p")
	if len(ps) < 2 || ps[1] == "" {
		t.Fatal("wrap must carry an ephemeral p tag")
	}
	if len(wrap.Tags) != 1 {
		t.Fatalf("stream wrap carries exactly one tag, got %d", len(wrap.Tags))
	}

	view := ReadView{Address: pk, ConvKey: conv}
	opened, err := OpenWrap(wrap, view)
	if err != nil {
		t.Fatal(err)
	}
	if opened.Kind != KindSealEncrypted {
		t.Fatalf("seal kind = %d", opened.Kind)
	}
	if !opened.VerifySignature() {
		t.Fatal("seal signature must verify")
	}

	// Encrypted seal: opening the rumor needs the same conversation key.
	var inner nostr.Event
	plain, err := nip44.Decrypt(opened.Content, conv)
	if err != nil {
		t.Fatal(err)
	}
	if err := unmarshalEvent([]byte(plain), &inner); err != nil {
		t.Fatal(err)
	}
	if inner.Content != "Hey chat!" || inner.Kind != 9 {
		t.Fatalf("rumor mismatch: %+v", inner)
	}
	if inner.PubKey != author.Public() {
		t.Fatal("rumor author mismatch")
	}
}

func TestPlaintextSealVerbatim(t *testing.T) {
	sk, pk, conv := testGroup(t, 0x43)
	author := nostr.SecretKey{0x12}

	rumor := nostr.Event{
		Kind:      3308,
		PubKey:    author.Public(),
		Content:   `{"name":"Vector"}`,
		CreatedAt: 1700000000,
		Tags:      nostr.Tags{{"vsk", "0"}},
	}

	seal, err := BuildSeal(KindSealPlaintext, rumor, author, conv)
	if err != nil {
		t.Fatal(err)
	}

	// plaintext seal content must be the rumor serialized verbatim
	// (easyjson field order: kind, pubkey, created_at, tags, content)
	if !strings.Contains(seal.Content, `"kind":3308`) ||
		!strings.Contains(seal.Content, `"content":"{\"name\":\"Vector\"}"`) {
		t.Fatalf("plaintext seal content must carry rumor JSON verbatim, got %s", seal.Content)
	}

	group := GroupAdapter(pk, sk, conv)
	wrap, err := WrapSeal(seal, group, nil)
	if err != nil {
		t.Fatal(err)
	}

	view := ReadView{Address: pk, ConvKey: conv}
	opened, err := OpenWrap(wrap, view)
	if err != nil {
		t.Fatal(err)
	}
	if opened.Content != seal.Content {
		t.Fatal("plaintext seal content must round-trip byte-verbatim")
	}
}

func TestRewrapPlaintext(t *testing.T) {
	_, pk, conv := testGroup(t, 0x44)
	author := nostr.SecretKey{0x13}

	rumor := nostr.Event{
		Kind:      3308,
		PubKey:    author.Public(),
		Content:   "",
		CreatedAt: 1700000001,
		Tags:      nostr.Tags{{"vsk", "10"}, {"eid", strings.Repeat("ab", 32)}},
	}
	seal, err := BuildSeal(KindSealPlaintext, rumor, author, conv)
	if err != nil {
		t.Fatal(err)
	}

	// re-wrap into a different epoch's stream
	sk2, pk2, conv2 := testGroup(t, 0x45)
	group2 := GroupAdapter(pk2, sk2, conv2)
	rewrapped, err := RewrapPlaintext(seal, group2)
	if err != nil {
		t.Fatal(err)
	}

	view2 := ReadView{Address: pk2, ConvKey: conv2}
	opened, err := OpenWrap(rewrapped, view2)
	if err != nil {
		t.Fatal(err)
	}
	if opened.Content != seal.Content {
		t.Fatal("re-wrap MUST carry the exact content bytes forward")
	}
	if opened.CreatedAt != seal.CreatedAt {
		t.Fatal("re-wrap must preserve created_at")
	}
	_ = pk
}

func TestOpenWrapRejectsForeignAddress(t *testing.T) {
	sk, pk, conv := testGroup(t, 0x46)
	author := nostr.SecretKey{0x14}
	rumor := nostr.Event{Kind: 9, PubKey: author.Public(), Content: "x", CreatedAt: 1}
	seal, err := BuildSeal(KindSealEncrypted, rumor, author, conv)
	if err != nil {
		t.Fatal(err)
	}
	group := GroupAdapter(pk, sk, conv)
	wrap, err := WrapSeal(seal, group, nil)
	if err != nil {
		t.Fatal(err)
	}

	otherSk, otherPk, otherConv := testGroup(t, 0x47)
	_ = otherSk
	view := ReadView{Address: otherPk, ConvKey: otherConv}
	if _, err := OpenWrap(wrap, view); err == nil {
		t.Fatal("opening a wrap against the wrong address must fail")
	}
}

func TestBuildSealRejectsAuthorMismatch(t *testing.T) {
	author, _, conv := testGroup(t, 0x31)
	_, other, _ := testGroup(t, 0x32)
	rumor := nostr.Event{Kind: 9, PubKey: other, Content: "test", CreatedAt: 1}
	if _, err := BuildSeal(KindSealEncrypted, rumor, author, conv); err == nil {
		t.Fatal("accepted mismatched author")
	}
}

func TestReadWriteKeySeparation(t *testing.T) {
	writer, address, _ := testGroup(t, 0x51)
	_, _, readConv := testGroup(t, 0x52)
	author, pubkey, _ := testGroup(t, 0x53)
	rumor := nostr.Event{Kind: 3308, PubKey: pubkey, CreatedAt: 1, Content: "{}"}
	seal, err := BuildSeal(KindSealPlaintext, rumor, author, readConv)
	if err != nil {
		t.Fatal(err)
	}
	wrap, err := WrapSeal(seal, GroupAdapter(address, writer, readConv), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenWrap(wrap, ReadView{Address: address, ConvKey: readConv}); err != nil {
		t.Fatal(err)
	}
}

func TestEnvelopeValidation(t *testing.T) {
	key, address, conv := testGroup(t, 0x54)
	author, pubkey, _ := testGroup(t, 0x55)
	rumor := nostr.Event{Kind: 9, PubKey: pubkey, CreatedAt: 1, Content: "hello"}
	seal, err := BuildSeal(KindSealEncrypted, rumor, author, conv)
	if err != nil {
		t.Fatal(err)
	}
	wrap, err := WrapSeal(seal, GroupAdapter(address, key, conv), nil)
	if err != nil {
		t.Fatal(err)
	}
	view := ReadView{Address: address, ConvKey: conv}
	for _, mutate := range []func(*nostr.Event){
		func(e *nostr.Event) { e.ID[0] ^= 1 },
		func(e *nostr.Event) { e.Sig[0] ^= 1 },
		func(e *nostr.Event) { e.Content += "x" },
		func(e *nostr.Event) { e.Kind = 1 },
	} {
		changed := wrap
		mutate(&changed)
		if _, err := OpenWrap(changed, view); err == nil {
			t.Fatal("accepted changed envelope")
		}
	}
	seal.ID[0] ^= 1
	if _, err := WrapSeal(seal, GroupAdapter(address, key, conv), nil); err == nil {
		t.Fatal("accepted invalid seal id")
	}
}

func TestPlaintextSizeUsesEncodedRumor(t *testing.T) {
	author, pubkey, conv := testGroup(t, 0x56)
	rumor := nostr.Event{Kind: 9, PubKey: pubkey, CreatedAt: 1}
	for _, kind := range []nostr.Kind{KindSealEncrypted, KindSealPlaintext} {
		rumor.Content = strings.Repeat("x", wire.MaxPlaintextSize)
		if _, err := BuildSeal(kind, rumor, author, conv); err == nil {
			t.Fatal("accepted oversized rumor")
		}
	}
	rumor.Content = "small"
	if err := rumor.Sign(author); err != nil {
		t.Fatal(err)
	}
	seal, err := BuildSeal(KindSealPlaintext, rumor, author, conv)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := OpenRumor(seal, conv)
	if err != nil || opened.Sig != ([64]byte{}) || !opened.CheckID() {
		t.Fatalf("unsigned rumor not normalized: %v", err)
	}
}

func TestWrapTagValidation(t *testing.T) {
	key, address, conv := testGroup(t, 0x57)
	rumor := nostr.Event{Kind: 9, PubKey: address, CreatedAt: 1, Content: "hello"}
	seal, err := BuildSeal(KindSealEncrypted, rumor, key, conv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := WrapSeal(seal, GroupAdapter(address, key, conv), nostr.Tags{{"p", address.Hex()}}); err == nil {
		t.Fatal("WrapSeal accepted duplicate recipient")
	}
	p := strings.Repeat("ab", 32)
	for _, tags := range []nostr.Tags{nil, {{"p", p}, {"p", p}}, {{"p", strings.ToUpper(p)}}, {{"p", p}, {"version", "1"}}, {{"p", p}, {"expiration", "01"}}} {
		if err := validateWrapTags(tags); err == nil {
			t.Fatalf("accepted invalid tags: %v", tags)
		}
	}
	if err := validateWrapTags(nostr.Tags{{"p", p}, {"expiration", "123"}}); err != nil {
		t.Fatal(err)
	}
}

func TestEphemeralWrapKind(t *testing.T) {
	if KindEphemeralWrap != 21059 || KindSealEncrypted != 20013 || KindSealPlaintext != 20014 {
		t.Fatal("frozen kinds drifted")
	}
	_ = wire.MaxPlaintextSize
}
