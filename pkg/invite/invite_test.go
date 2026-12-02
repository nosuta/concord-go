package invite

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/nostr"
)

// TestInviteKeyReferenceVector pins the bundle key to the frozen CORD-02 A.6
// derivation: hkdf(token, "concord/invite-key" || 0x00 || zeros(32)). The
// expected value was computed independently; omitting the zero id fails to
// open a reference-client (Armada) bundle.
func TestInviteKeyReferenceVector(t *testing.T) {
	token := make([]byte, 16)
	for i := range token {
		token[i] = byte(i)
	}
	key, err := InviteKey(token)
	if err != nil {
		t.Fatalf("invite key: %v", err)
	}
	const want = "5bf6803990de4e32bd1ee51dfd122381aa3c4d818fccb6e892a7f7fbcc3a8196"
	if got := hex.EncodeToString(key[:]); got != want {
		t.Fatalf("invite key = %s, want %s", got, want)
	}

	// Cross-check against vector-core's golden vector (token = 0x07 * 16).
	seven := make([]byte, 16)
	for i := range seven {
		seven[i] = 0x07
	}
	sevenKey, err := InviteKey(seven)
	if err != nil {
		t.Fatalf("invite key: %v", err)
	}
	const wantSeven = "94bf8b0d89e579ddaeccf8d9db3f5de5c86a1259c597f2560ff0120173bc5e1f"
	if got := hex.EncodeToString(sevenKey[:]); got != wantSeven {
		t.Fatalf("invite key (0x07) = %s, want %s", got, wantSeven)
	}
}

// TestBundleIconIsMediaPointer decodes the icon object shape Armada sends
// (CORD-05 §1); a bare string must not be accepted.
func TestBundleIconIsMediaPointer(t *testing.T) {
	owner := nostr.SecretKey{7}.Public()
	var salt [32]byte
	salt[0] = 0x33
	communityID := community.CommunityID(owner, salt)
	raw := `{"community_id":"` + hex.EncodeToString(communityID[:]) +
		`","owner":"` + owner.Hex() +
		`","owner_salt":"` + hex.EncodeToString(salt[:]) +
		`","community_root":"` + strings.Repeat("44", 32) +
		`","root_epoch":0,"name":"Vector",` +
		`"icon":{"url":"https://blossom.example/x","key":"aa","nonce":"bb","hash":"cc"}}`
	var b Bundle
	if err := b.UnmarshalJSON([]byte(raw)); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if b.Icon == nil || b.Icon.URL != "https://blossom.example/x" {
		t.Fatalf("icon = %#v", b.Icon)
	}
	if err := b.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if err := (&Bundle{}).UnmarshalJSON([]byte(strings.Replace(raw, `"icon":{"url":"https://blossom.example/x","key":"aa","nonce":"bb","hash":"cc"}`, `"icon":"https://blossom.example/x"`, 1))); err == nil {
		t.Fatal("a string icon should not decode as a media pointer")
	}
}

func testBundle(t *testing.T) Bundle {
	t.Helper()
	owner := nostr.SecretKey{7}.Public()
	var salt [32]byte
	salt[0] = 0x33
	controlPK := nostr.SecretKey{8}.Public()
	creator := nostr.SecretKey{9}.Public()
	return Bundle{
		CommunityID:   community.CommunityID(owner, salt),
		Owner:         owner,
		OwnerSalt:     salt,
		CommunityRoot: [32]byte{0x44},
		RootEpoch:     2,
		ControlPK:     &controlPK,
		Channels: []Channel{
			{ID: [32]byte{0x55}, Key: [32]byte{0x66}, Epoch: 1, Name: "general"},
		},
		Relays:  []string{"wss://jskitty.com/nostr"},
		Name:    "Vector",
		Icon:    &community.MediaPointer{URL: "https://example.com/icon.png", Key: "aa", Nonce: "bb", Hash: "cc"},
		Creator: &creator,
		Label:   "Reddit",
	}
}

func TestBundleJSONRoundTrip(t *testing.T) {
	b := testBundle(t)
	if err := b.Validate(); err != nil {
		t.Fatal(err)
	}
	data, err := b.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"community_id":"`) {
		t.Fatalf("community_id must be a hex string: %s", data)
	}
	if strings.Contains(string(data), "[68,") {
		t.Fatal("ids must not serialize as byte arrays")
	}
	var got Bundle
	if err := got.UnmarshalJSON(data); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, b) {
		t.Fatalf("round-trip mismatch: %+v != %+v", got, b)
	}
}

// TestBundleNameAlwaysPresent guards the interop contract that peers read
// `name` as a string: an absent field crashed Armada's preview, so even an
// unnamed bundle must serialize an empty one.
func TestBundleNameAlwaysPresent(t *testing.T) {
	b := testBundle(t)
	b.Name = ""
	data, err := b.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"name":""`) {
		t.Fatalf("bundle must always carry a name field: %s", data)
	}
}

func TestBundleValidationAndSanitize(t *testing.T) {
	b := testBundle(t)
	bad := b
	bad.OwnerSalt[0] ^= 0xFF
	if err := bad.Validate(); !errors.Is(err, ErrBundle) {
		t.Fatal("owner proof mismatch must be refused")
	}
	tooMany := b
	tooMany.Channels = make([]Channel, MaxInviteChannels+1)
	if err := tooMany.Validate(); !errors.Is(err, ErrBundle) {
		t.Fatal("channel cap must be enforced")
	}
	long := b
	long.Name = strings.Repeat("x", MaxInviteName+1)
	if err := long.Validate(); !errors.Is(err, ErrBundle) {
		t.Fatal("name bound must be enforced")
	}
	wide := b
	wide.Relays = make([]string, MaxInviteRelays+3)
	wide.Sanitize()
	if len(wide.Relays) != MaxInviteRelays {
		t.Fatalf("sanitize must truncate relays to %d, got %d", MaxInviteRelays, len(wide.Relays))
	}
}

func TestBundleEncryption(t *testing.T) {
	b := testBundle(t)
	token := []byte("sixteen-byte-tok")
	content, err := EncryptBundle(b, token)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(content, "community_id") {
		t.Fatal("bundle must not leak plaintext")
	}
	got, err := DecryptBundle(content, token)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, b) {
		t.Fatal("decrypted bundle differs")
	}
	if _, err := DecryptBundle(content, []byte("wrong-token-16b!")); err == nil {
		t.Fatal("wrong token must fail")
	}
}

func TestBundleEventAndRevocation(t *testing.T) {
	b := testBundle(t)
	linkSigner := nostr.SecretKey{21}
	token, err := MintToken()
	if err != nil {
		t.Fatal(err)
	}
	ev, err := BundleEvent(b, linkSigner, token[:], nostr.Timestamp(1000))
	if err != nil {
		t.Fatal(err)
	}
	if ev.Kind != KindInviteBundle || ev.PubKey != linkSigner.Public() {
		t.Fatal("bundle event shape wrong")
	}
	got, err := OpenBundleEvent(ev, token[:])
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, b) {
		t.Fatal("opened bundle differs")
	}

	rev, err := RevocationEvent(linkSigner, nostr.Timestamp(2000))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenBundleEvent(rev, token[:]); !errors.Is(err, ErrRevoked) {
		t.Fatalf("tombstone must report revoked, got %v", err)
	}

	// A tampered bundle event fails signature/decrypt.
	tampered := ev
	tampered.Content = "AAAA"
	if _, err := OpenBundleEvent(tampered, token[:]); err == nil {
		t.Fatal("tampered bundle accepted")
	}
}

func TestFragmentRoundTrip(t *testing.T) {
	var token [16]byte
	for i := range token {
		token[i] = byte(i + 1)
	}
	cases := map[string][]string{
		"stock":      StockRelays,
		"dictionary": {"wss://relay.ditto.pub"},
		"implied":    {"wss://example.com/relay"},
		"verbatim":   {"ws://localhost:8080"},
		"mixed":      {"wss://relay.ditto.pub", "ws://localhost:8080"},
	}
	for name, relays := range cases {
		t.Run(name, func(t *testing.T) {
			fragment, err := EncodeFragment(token, relays)
			if err != nil {
				t.Fatal(err)
			}
			gotToken, gotRelays, err := DecodeFragment(fragment)
			if err != nil {
				t.Fatal(err)
			}
			if gotToken != token {
				t.Fatal("token did not round-trip")
			}
			if !reflect.DeepEqual(gotRelays, relays) {
				t.Fatalf("relays: got %v want %v", gotRelays, relays)
			}
		})
	}
}

func TestBootstrapRelays(t *testing.T) {
	relays := []string{"wss://a.example", "wss://b.example", "wss://c.example", "wss://d.example"}
	if got, want := BootstrapRelays(StockRelays), StockRelays; !reflect.DeepEqual(got, want) {
		t.Fatalf("stock relays = %v, want %v", got, want)
	}
	if got, want := BootstrapRelays(relays), relays[:MaxBootstrapRelays]; !reflect.DeepEqual(got, want) {
		t.Fatalf("bootstrap relays = %v, want %v", got, want)
	}
	if got, want := BootstrapRelays(relays[:2]), relays[:2]; !reflect.DeepEqual(got, want) {
		t.Fatalf("short relay set = %v, want %v", got, want)
	}
}

func TestFragmentRejectsInvalid(t *testing.T) {
	var token [16]byte
	if _, err := EncodeFragment(token, make([]string, MaxBootstrapRelays+1)); !errors.Is(err, ErrFragment) {
		t.Fatal("too many bootstrap relays must be refused")
	}
	// A lower format version is rejected.
	encoded := base64.RawURLEncoding.EncodeToString(append([]byte{3, 0, 0}, token[:]...))
	if _, _, err := DecodeFragment(encoded); !errors.Is(err, ErrFragment) {
		t.Fatal("legacy fragment version must be refused")
	}
	if _, _, err := DecodeFragment("!!!not-base64!!!"); !errors.Is(err, ErrFragment) {
		t.Fatal("malformed fragment must be refused")
	}
}

func TestDirectInviteRoundTrip(t *testing.T) {
	b := testBundle(t)
	inviter := nostr.SecretKey{31}
	recipient := nostr.SecretKey{32}
	wrap, err := DirectInvite(b, inviter, recipient.Public())
	if err != nil {
		t.Fatal(err)
	}
	if wrap.Kind != nostr.KindGiftWrap {
		t.Fatalf("direct invite wrap kind = %d", wrap.Kind)
	}
	if !hasTag(wrap.Tags, "k", "3313") {
		t.Fatal("wrap must carry the indexed k tag")
	}
	if !hasTag(wrap.Tags, "p", recipient.Public().Hex()) {
		t.Fatal("wrap must address the recipient")
	}
	got, from, err := OpenDirectInvite(wrap, recipient)
	if err != nil {
		t.Fatal(err)
	}
	if from != inviter.Public() {
		t.Fatal("inviter identity must come from the seal")
	}
	if !reflect.DeepEqual(got, b) {
		t.Fatal("direct invite bundle differs")
	}
	// A different holder cannot open it.
	if _, _, err := OpenDirectInvite(wrap, nostr.SecretKey{33}); err == nil {
		t.Fatal("a non-recipient must not open the invite")
	}
}

func hasTag(tags nostr.Tags, name, value string) bool {
	for _, tag := range tags {
		if len(tag) == 2 && tag[0] == name && tag[1] == value {
			return true
		}
	}
	return false
}
