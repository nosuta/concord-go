package ckdf

import (
	"bytes"
	"encoding/hex"
	"errors"
	"testing"
)

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("bad hex fixture: %v", err)
	}
	return b
}

func TestGroupKeyDeterministic(t *testing.T) {
	secret := bytes.Repeat([]byte{0x11}, 32)
	id := bytes.Repeat([]byte{0x22}, 32)
	epoch := uint64(3)

	g1, err := NewGroupKey("concord/channel", secret, id, &epoch)
	if err != nil {
		t.Fatal(err)
	}
	g2, err := NewGroupKey("concord/channel", secret, id, &epoch)
	if err != nil {
		t.Fatal(err)
	}
	if g1.PublicKey != g2.PublicKey {
		t.Fatalf("derivation not deterministic: %s vs %s", g1.PublicKey, g2.PublicKey)
	}
	if g1.ConvKey != g2.ConvKey {
		t.Fatal("conversation key not deterministic")
	}

	want := g1.SecretKey.Public()
	if want != g1.PublicKey {
		t.Fatalf("pk/sk mismatch: %s vs %s", g1.PublicKey, want)
	}
}

func TestGroupKeyEpochRotation(t *testing.T) {
	secret := bytes.Repeat([]byte{0x33}, 32)
	id := bytes.Repeat([]byte{0x44}, 32)

	e1, e2 := uint64(0), uint64(1)
	g1, _ := NewGroupKey("concord/guestbook", secret, id, &e1)
	g2, _ := NewGroupKey("concord/guestbook", secret, id, &e2)
	if g1.PublicKey == g2.PublicKey {
		t.Fatal("different epochs must derive different addresses")
	}
}

func TestGroupKeyLabelSeparation(t *testing.T) {
	secret := bytes.Repeat([]byte{0x55}, 32)
	id := bytes.Repeat([]byte{0x66}, 32)
	epoch := uint64(0)

	gc, _ := NewGroupKey("concord/control", secret, id, &epoch)
	gg, _ := NewGroupKey("concord/guestbook", secret, id, &epoch)
	if gc.PublicKey == gg.PublicKey {
		t.Fatal("different labels must derive different addresses")
	}
}

func TestScalarNormalizeCounter(t *testing.T) {
	secret := bytes.Repeat([]byte{0x77}, 32)
	id := make([]byte, 32)
	epoch := uint64(9)

	counter := byte(0)
	want := hkdf32(secret, hkdfInfo("concord/channel", id, &epoch, &counter))
	for _, seed := range [][]byte{make([]byte, 32), secpOrder[:], bytes.Repeat([]byte{255}, 32)} {
		sk, err := ScalarNormalize(seed, secret, "concord/channel", id, &epoch)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(sk[:], want) {
			t.Fatal("invalid scalar did not use counter-zero derivation")
		}
	}
	calls := 0
	_, err := scalarNormalize(make([]byte, 32), secret, "concord/channel", id, &epoch, func(_ []byte, info []byte) []byte {
		if int(info[len(info)-1]) != calls {
			t.Fatalf("retry counter = %d, want %d", info[len(info)-1], calls)
		}
		calls++
		return make([]byte, 32)
	})
	if !errors.Is(err, ErrExhausted) || calls != 256 {
		t.Fatalf("normalization did not stop: calls=%d, err=%v", calls, err)
	}
}

func TestHexLength(t *testing.T) {
	secret := bytes.Repeat([]byte{0x01}, 32)
	id := make([]byte, 32)
	epoch := uint64(1)
	g, err := NewGroupKey("concord/control-signer", secret, id, &epoch)
	if err != nil {
		t.Fatal(err)
	}
	if len(hex.EncodeToString(g.PublicKey[:])) != 64 {
		t.Fatal("pubkey hex must be 64 chars")
	}
}

func TestHKDFFixedVectors(t *testing.T) {
	secret := bytes.Repeat([]byte{0x11}, 32)
	id := bytes.Repeat([]byte{0x22}, 32)
	zero, three, big, max := uint64(0), uint64(3), uint64(0x0102030405060708), ^uint64(0)
	c0, c255 := byte(0), byte(255)
	for _, tt := range []struct {
		name    string
		epoch   *uint64
		counter *byte
		want    string
	}{
		{"no_epoch", nil, nil, "cdd2130d6325b0d3742fae5cf4d729cdfb3bc99f62c69ccde562eb0831a1c50a"},
		{"epoch_zero", &zero, nil, "418151975252181ea9023086b23d81794b3a2a6667fc79e2e69dbb063039757f"},
		{"epoch_three", &three, nil, "7b110aa43a5f3d0c7e6b40f23ba69c31ab1f953284ff1460fbd2e6ec800f4930"},
		{"epoch_big_endian", &big, nil, "b8224e6be525476bca6af8964fc71bf29cd41270cc95971c39f0606454559291"},
		{"epoch_max", &max, nil, "2ca8507ae761c790faead48f6406166b09aa860c44b4e705a436b90397b69475"},
		{"retry_zero", &three, &c0, "576b6079961369392832e9bbf66baa261eeb13c193e5fdd43422d804e8bdc077"},
		{"retry_255", &three, &c255, "04566dbb77c53256177c2ff3945f3d0cddd0ef3769e9646f20086cb8905cd707"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			want := mustHex(t, tt.want)
			got := hkdf32(secret, hkdfInfo("concord/channel", id, tt.epoch, tt.counter))
			if !bytes.Equal(got, want) {
				t.Fatalf("got %x, want %x", got, want)
			}
			if tt.counter == nil {
				g, err := NewGroupKey("concord/channel", secret, id, tt.epoch)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(g.SecretKey[:], want) {
					t.Fatalf("secret key = %x, want %x", g.SecretKey, want)
				}
			}
		})
	}
}

func TestValidation(t *testing.T) {
	secret := bytes.Repeat([]byte{0x11}, 32)
	id := bytes.Repeat([]byte{0x22}, 32)
	epoch := uint64(0)
	for _, tt := range []struct {
		name string
		f    func() error
		want error
	}{
		{"seed_short", func() error {
			_, err := ScalarNormalize(make([]byte, 31), secret, "concord/channel", id, &epoch)
			return err
		}, ErrInvalidSeed},
		{"seed_long", func() error {
			_, err := ScalarNormalize(make([]byte, 33), secret, "concord/channel", id, &epoch)
			return err
		}, ErrInvalidSeed},
		{"secret_empty", func() error { _, err := NewGroupKey("concord/channel", nil, id, &epoch); return err }, ErrInvalidSecret},
		{"label_empty", func() error { _, err := NewGroupKey("", secret, id, &epoch); return err }, ErrInvalidLabel},
		{"label_nul", func() error { _, err := NewGroupKey("concord\x00channel", secret, id, &epoch); return err }, ErrInvalidLabel},
		{"id_short", func() error { _, err := NewGroupKey("concord/channel", secret, make([]byte, 31), &epoch); return err }, ErrInvalidID},
		{"id_long", func() error { _, err := NewGroupKey("concord/channel", secret, make([]byte, 33), &epoch); return err }, ErrInvalidID},
		{"nil_id", func() error { _, err := NewGroupKey("concord/channel", secret, nil, &epoch); return err }, ErrInvalidID},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.f(); !errors.Is(err, tt.want) {
				t.Fatalf("got %v, want %v", err, tt.want)
			}
		})
	}
}

func validScalar(b []byte) bool {
	if isZero(b) {
		return false
	}
	return lessThanOrder(b)
}
