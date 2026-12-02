package community

import (
	"testing"

	"github.com/nosuta/nostr"
)

func TestRollAccessAndRekeyHelpers(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	rolled, err := RollAccess(access)
	if err != nil {
		t.Fatalf("roll: %v", err)
	}
	if rolled.Identity != access.Identity {
		t.Fatalf("identity changed across a roll")
	}
	if rolled.RootEpoch != access.RootEpoch+1 || rolled.CommunityRoot == access.CommunityRoot {
		t.Fatalf("rolled root/epoch wrong: %#v", rolled)
	}
	if rolled.ControlRoot == nil || *rolled.ControlRoot == *access.ControlRoot {
		t.Fatalf("control_root not rolled")
	}
	key, err := derive(LabelControlSigner, *rolled.ControlRoot, rolled.Identity.ID, rolled.RootEpoch)
	if err != nil || key.PublicKey != rolled.ControlPK {
		t.Fatalf("rolled control_pk does not derive: %v", err)
	}
	if _, err := RollAccess(access.MemberView()); err == nil {
		t.Fatalf("member view rolled an epoch")
	}

	baseAddr, err := BaseRekeyAddress(access.CommunityRoot, access.Identity.ID, access.RootEpoch)
	if err != nil {
		t.Fatal(err)
	}
	baseKeys, err := BaseRekeyReadView(access.CommunityRoot, access.Identity.ID, access.RootEpoch+1)
	if err != nil || baseKeys.PublicKey != baseAddr {
		t.Fatalf("base read view does not match its address: %v", err)
	}
	chAddr, err := ChannelRekeyAddress(access.CommunityRoot, [32]byte{7}, 2)
	if err != nil {
		t.Fatal(err)
	}
	chKeys, err := ChannelRekeyReadView(access.CommunityRoot, [32]byte{7}, 3)
	if err != nil || chKeys.PublicKey != chAddr {
		t.Fatalf("channel read view does not match its address: %v", err)
	}

	rumors, err := RekeyRumor{
		Rotator:   owner.Public(),
		ScopeID:   BaseScopeID,
		NewEpoch:  access.RootEpoch + 1,
		PrevEpoch: access.RootEpoch,
		PrevKey:   access.CommunityRoot,
		Blobs:     []WrappedBlob{{Locator: [32]byte{9}, Wrapped: "abc"}},
	}.Build(100)
	if err != nil {
		t.Fatalf("build rekey: %v", err)
	}
	header, blobs, err := ParseRekeyRumor(rumors[0])
	if err != nil {
		t.Fatalf("parse rekey: %v", err)
	}
	if header.ScopeID != BaseScopeID || header.NewEpoch != access.RootEpoch+1 ||
		header.PrevEpoch != access.RootEpoch ||
		header.PrevCommit != EpochKeyCommitment(access.RootEpoch, access.CommunityRoot) {
		t.Fatalf("header = %#v", header)
	}
	if len(blobs) != 1 || blobs[0].Locator != ([32]byte{9}) {
		t.Fatalf("blobs = %#v", blobs)
	}

	channelBlob := ChannelBlob{ScopeID: [32]byte{1}, Epoch: 5, NewKey: [32]byte{2}}
	if got, err := ParseChannelBlob(channelBlob.encode()); err != nil || got != channelBlob {
		t.Fatalf("channel blob round-trip = %#v, %v", got, err)
	}
	memberBlob := BaseMemberBlob{ScopeID: BaseScopeID, Epoch: 6, NewRoot: [32]byte{3}, NewControlPK: (nostr.SecretKey{2}).Public()}
	if got, err := ParseBaseMemberBlob(memberBlob.encode()); err != nil || got != memberBlob {
		t.Fatalf("member blob round-trip = %#v, %v", got, err)
	}
	staffBlob := BaseStaffBlob{ScopeID: BaseScopeID, Epoch: 6, NewRoot: [32]byte{3}, NewControlPK: (nostr.SecretKey{2}).Public(), NewControlRoot: [32]byte{4}}
	if got, err := ParseBaseStaffBlob(staffBlob.encode()); err != nil || got != staffBlob {
		t.Fatalf("staff blob round-trip = %#v, %v", got, err)
	}
}

func TestSeverTag(t *testing.T) {
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	rumors, err := RekeyRumor{
		Rotator: owner.Public(), ScopeID: BaseScopeID,
		NewEpoch: access.RootEpoch + 1, PrevEpoch: access.RootEpoch,
		PrevKey: access.CommunityRoot, Sever: true,
		Blobs: []WrappedBlob{{Locator: [32]byte{9}, Wrapped: "abc"}},
	}.Build(100)
	if err != nil {
		t.Fatal(err)
	}
	header, _, err := ParseRekeyRumor(rumors[0])
	if err != nil || !header.Sever {
		t.Fatalf("sever not parsed: %v, %+v", err, header)
	}
	// Any value other than "1" is malformed and the rotation is refused.
	rumors[0].Tags = append(rumors[0].Tags, nostr.Tag{"sever", "2"})
	rumors[0].ID = rumors[0].GetID()
	if _, _, err := ParseRekeyRumor(rumors[0]); err == nil {
		t.Error("sever tag with value 2 accepted")
	}
}
