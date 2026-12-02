package community

import (
	"testing"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

func TestGuestbookTimeoutAndNickname(t *testing.T) {
	ownerSk := nostr.SecretKey{1}
	a := testAccess(t)
	roster := NewRoster(a.Identity.ID, ownerSk.Public())
	now := wire.Millis(1700000000000)
	g := NewGuestbookFold(now, roster, ownerSk.Public())
	target := nostr.SecretKey{7}.Public()

	// The owner needs no citation and can time out or name anyone.
	until := uint64(1700000000 + 3600)
	if err := g.Apply(gbRumor(t, ownerSk, KindTimeout, "", 1700000000, 0,
		nostr.Tag{"p", target.Hex()}, nostr.Tag{"until", decimalString(until)})); err != nil {
		t.Fatalf("timeout: %v", err)
	}
	gotUntil, active := g.TimeoutOf(target)
	if !active || gotUntil != until {
		t.Errorf("timeout = %d/%v, want %d/true", gotUntil, active, until)
	}

	// A lift (until=0) dated later wins the coalesce.
	if err := g.Apply(gbRumor(t, ownerSk, KindTimeout, "", 1700000010, 0,
		nostr.Tag{"p", target.Hex()}, nostr.Tag{"until", "0"})); err != nil {
		t.Fatalf("lift: %v", err)
	}
	if _, active := g.TimeoutOf(target); active {
		t.Error("lift did not end the timeout")
	}

	// Nickname: the owner sets one for the target; control characters are
	// refused and 32 Unicode scalars is the cap.
	if err := g.Apply(gbRumor(t, ownerSk, KindNickname, "Nick", 1700000020, 0,
		nostr.Tag{"p", target.Hex()})); err != nil {
		t.Fatalf("nickname: %v", err)
	}
	if got := g.Nickname(target); got != "Nick" {
		t.Errorf("nickname = %q, want Nick", got)
	}
	if err := g.Apply(gbRumor(t, ownerSk, KindNickname, "bad\nname", 1700000030, 0,
		nostr.Tag{"p", target.Hex()})); err == nil {
		t.Error("control character in nickname accepted")
	}
	long := ""
	for i := 0; i < 40; i++ {
		long += "あ"
	}
	if err := g.Apply(gbRumor(t, ownerSk, KindNickname, long, 1700000040, 0,
		nostr.Tag{"p", target.Hex()})); err != nil {
		t.Fatalf("long nickname: %v", err)
	}
	if got := []rune(g.Nickname(target)); len(got) != MaxNicknameScalars {
		t.Errorf("nickname length = %d, want %d", len(got), MaxNicknameScalars)
	}

	// A stranger cannot name someone or time them out.
	stranger := nostr.SecretKey{9}
	if err := g.Apply(gbRumor(t, stranger, KindNickname, "hijack", 1700000050, 0,
		nostr.Tag{"p", target.Hex()})); err == nil {
		t.Error("unauthorized nickname accepted")
	}
	if err := g.Apply(gbRumor(t, stranger, KindTimeout, "", 1700000050, 0,
		nostr.Tag{"p", target.Hex()}, nostr.Tag{"until", decimalString(until)})); err == nil {
		t.Error("unauthorized timeout accepted")
	}
}

func TestGuestbookModerationSnapshot(t *testing.T) {
	ownerSk := nostr.SecretKey{1}
	a := testAccess(t)
	st, err := NewState(a, wire.Millis(1700000000000))
	if err != nil {
		t.Fatal(err)
	}
	target := nostr.SecretKey{7}.Public()
	if err := st.Guest.Apply(gbRumor(t, ownerSk, KindTimeout, "", 1700000000, 0,
		nostr.Tag{"p", target.Hex()}, nostr.Tag{"until", "1700003600"})); err != nil {
		t.Fatal(err)
	}
	if err := st.Guest.Apply(gbRumor(t, ownerSk, KindNickname, "Nick", 1700000010, 0,
		nostr.Tag{"p", target.Hex()})); err != nil {
		t.Fatal(err)
	}
	data, err := st.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	resumed, err := RestoreState(data)
	if err != nil {
		t.Fatal(err)
	}
	if _, active := resumed.Guest.TimeoutOf(target); !active {
		t.Error("timeout lost across snapshot")
	}
	if got := resumed.Guest.Nickname(target); got != "Nick" {
		t.Errorf("nickname lost across snapshot: %q", got)
	}
}
