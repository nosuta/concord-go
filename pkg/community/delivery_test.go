package community

import (
	"context"
	"testing"

	"github.com/nosuta/concord-go/pkg/ckdf"
	"github.com/nosuta/nostr"
)

func TestChannelAccessDelivery(t *testing.T) {
	ctx := context.Background()
	rotator, recipient := nostr.SecretKey{1}, nostr.SecretKey{2}
	channelID, key := [32]byte{0x77}, [32]byte{0x42}
	epoch := uint64(3)
	cid := [32]byte{0x99}

	rumor, err := ChannelDeliveryRumor(ctx, keyOf(rotator), channelID, epoch, key, recipient.Public(), 1700000000)
	if err != nil {
		t.Fatal(err)
	}
	header, blobs, err := ParseDeliveryRumor(rumor)
	if err != nil || header.Form != DeliveryAccess || header.ScopeID != channelID || header.Epoch != epoch || len(blobs) != 1 {
		t.Fatalf("header = %+v blobs=%d err=%v", header, len(blobs), err)
	}
	got, err := OpenChannelDelivery(ctx, rumor, keyOf(recipient), channelID, epoch, cid)
	if err != nil || got != key {
		t.Fatalf("opened key = %x, err %v; want %x", got, err, key)
	}
	derived, err := ckdf.NewGroupKey(LabelChannel, key[:], channelID[:], &epoch)
	if err != nil {
		t.Fatal(err)
	}
	if !ChannelKeyMatches(got, channelID, epoch, derived.PublicKey) {
		t.Error("delivered key does not match the channel address")
	}
	if _, err := OpenChannelDelivery(ctx, rumor, keyOf(nostr.SecretKey{5}), channelID, epoch, cid); err == nil {
		t.Error("a different recipient opened the blob")
	}
	// A delivery carrying rotation tags is malformed.
	rumor.Tags = append(rumor.Tags, nostr.Tag{"prevepoch", "2"})
	rumor.ID = rumor.GetID()
	if _, _, err := ParseDeliveryRumor(rumor); err == nil {
		t.Error("delivery with prevepoch accepted")
	}
}

func TestChannelCreationDeliveryKeyForm(t *testing.T) {
	// A born-private Channel's key at epoch 1 must derive to its group
	// address; the sealed first edition uses the same key (CORD-03 §2).
	channelID, key := [32]byte{0x77}, [32]byte{0x42}
	epoch := uint64(1)
	derived, err := ckdf.NewGroupKey(LabelChannel, key[:], channelID[:], &epoch)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := EncodeSealedChannel(SealedPlain{Name: "staff", Prev: nil}, derived.ConvKey, epoch, false)
	if err != nil {
		t.Fatal(err)
	}
	outer, ok := ParseSealedChannel(sealed)
	if !ok {
		t.Fatal("sealed form not detected")
	}
	plain, err := OpenSealedChannel(outer, derived.ConvKey, nil)
	if err != nil || plain.Name != "staff" {
		t.Errorf("seal = %+v, err %v", plain, err)
	}
}

func TestHistoryDelivery(t *testing.T) {
	ctx := context.Background()
	rotator, recipient := nostr.SecretKey{1}, nostr.SecretKey{2}
	channelID, pastKey := [32]byte{0x77}, [32]byte{0x24}
	pastEpoch := uint64(2)
	cid := [32]byte{0x99}
	rumor, err := HistoryDeliveryRumor(ctx, keyOf(rotator), channelID, pastEpoch, pastKey, recipient.Public(), 1700000000)
	if err != nil {
		t.Fatal(err)
	}
	epoch, address, conv, err := OpenHistoryDelivery(ctx, rumor, keyOf(recipient), channelID, cid)
	if err != nil || epoch != pastEpoch {
		t.Fatalf("open history = epoch %d, err %v", epoch, err)
	}
	derived, err := ckdf.NewGroupKey(LabelChannel, pastKey[:], channelID[:], &pastEpoch)
	if err != nil {
		t.Fatal(err)
	}
	if address != derived.PublicKey || conv != derived.ConvKey {
		t.Error("history address/conv key mismatch")
	}
	// A different channel's history scope must not open this delivery.
	if _, _, _, err := OpenHistoryDelivery(ctx, rumor, keyOf(recipient), [32]byte{0x78}, cid); err == nil {
		t.Error("history delivery opened for another channel")
	}
}
