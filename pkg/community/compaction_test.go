package community

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/nosuta/concord-go/pkg/giftwrap"
	"github.com/nosuta/concord-go/pkg/stream"
	"github.com/nosuta/nostr"
)

func publicationWraps(t *testing.T) []nostr.Event {
	t.Helper()
	key, err := derive(LabelGuestbook, [32]byte{1}, [32]byte{2}, 0)
	if err != nil {
		t.Fatal(err)
	}
	s := stream.New(nil, nil, key)
	author := nostr.SecretKey{3}
	wraps := make([]nostr.Event, 5)
	for i := range wraps {
		rumor := nostr.Event{Kind: 3303, PubKey: author.Public(), CreatedAt: nostr.Timestamp(i + 1), Content: "[]"}
		rumor.ID = rumor.GetID()
		wraps[i], err = s.Publish(giftwrap.KindSealEncrypted, rumor, author, nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	return wraps
}

func TestRefoundingPublicationResumesAfterBaseFailure(t *testing.T) {
	wraps := publicationWraps(t)
	publication, err := NewRefoundingPublication(wraps[:2], wraps[2:3], wraps[3:4], wraps[4:])
	if err != nil {
		t.Fatal(err)
	}
	failure := errors.New("relay did not confirm")
	var seen []nostr.ID
	result, err := publication.Publish(context.Background(), func(_ context.Context, event nostr.Event) error {
		seen = append(seen, event.ID)
		if event.ID == wraps[1].ID {
			return failure
		}
		return nil
	})
	if !errors.Is(err, failure) || result.Complete {
		t.Fatalf("failed root publication: result=%+v err=%v", result, err)
	}
	if !reflect.DeepEqual(seen, []nostr.ID{wraps[0].ID, wraps[1].ID}) {
		t.Fatal("publication advanced past an unconfirmed base wrap")
	}
	seen = nil
	result, err = publication.Publish(context.Background(), func(_ context.Context, event nostr.Event) error {
		seen = append(seen, event.ID)
		return nil
	})
	if err != nil || !result.Complete {
		t.Fatalf("resume: result=%+v err=%v", result, err)
	}
	want := []nostr.ID{wraps[1].ID, wraps[2].ID, wraps[3].ID, wraps[4].ID}
	if !reflect.DeepEqual(seen, want) {
		t.Fatalf("resume order: got %v, want %v", seen, want)
	}
	_, err = publication.Publish(context.Background(), func(context.Context, nostr.Event) error {
		t.Fatal("completed publication sent an event again")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRefoundingPublicationFailureStages(t *testing.T) {
	wraps := publicationWraps(t)
	for failed := range wraps {
		t.Run(string(rune('0'+failed)), func(t *testing.T) {
			p, err := NewRefoundingPublication(wraps[:2], wraps[2:3], wraps[3:4], wraps[4:])
			if err != nil {
				t.Fatal(err)
			}
			failure := errors.New("unconfirmed")
			calls := 0
			result, err := p.Publish(context.Background(), func(_ context.Context, event nostr.Event) error {
				calls++
				if event.ID == wraps[failed].ID {
					return failure
				}
				return nil
			})
			if calls != failed+1 {
				t.Fatalf("advanced beyond failure: %d calls", calls)
			}
			if failed == 4 {
				if err != nil || !result.Complete || !errors.Is(result.SnapshotError, failure) {
					t.Fatalf("snapshot must be non-gating: %+v, %v", result, err)
				}
			} else if !errors.Is(err, failure) || result.Complete {
				t.Fatalf("required stage succeeded: %+v, %v", result, err)
			}
			calls = failed
			result, err = p.Publish(context.Background(), func(_ context.Context, event nostr.Event) error {
				if event.ID != wraps[calls].ID {
					t.Fatal("resume did not reuse the pending event")
				}
				calls++
				return nil
			})
			if err != nil || !result.Complete || calls != len(wraps) {
				t.Fatalf("resume failed: %+v, %v", result, err)
			}
		})
	}
}

func TestRefoundingPublicationCancellationAndIsolation(t *testing.T) {
	wraps := publicationWraps(t)
	p, err := NewRefoundingPublication(wraps[:2], wraps[2:3], nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	original := wraps[0].Tags[0][1]
	wraps[0].Tags[0][1] = "mutated by caller"
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Publish(ctx, func(context.Context, nostr.Event) error {
		t.Fatal("cancelled publisher was called")
		return nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	failure := errors.New("retry")
	_, err = p.Publish(context.Background(), func(_ context.Context, event nostr.Event) error {
		if event.Tags[0][1] != original {
			t.Fatal("input mutation changed the retained wrap")
		}
		event.Tags[0][1] = "mutated by publisher"
		_, busy := p.Publish(context.Background(), func(context.Context, nostr.Event) error { return nil })
		if !errors.Is(busy, ErrRefoundingBusy) {
			t.Fatalf("reentrant publish: %v", busy)
		}
		return failure
	})
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
	calls := 0
	result, err := p.Publish(context.Background(), func(_ context.Context, event nostr.Event) error {
		if calls == 0 && event.Tags[0][1] != original {
			t.Fatal("publisher mutation changed the retained wrap")
		}
		calls++
		return nil
	})
	if err != nil || !result.Complete || calls != 3 {
		t.Fatalf("resume after cancellation: %+v, %v, %d", result, err, calls)
	}
}

func TestRefoundingPublicationInvalidInput(t *testing.T) {
	wraps := publicationWraps(t)
	if _, err := NewRefoundingPublication(nil, wraps, nil, nil); err == nil {
		t.Fatal("accepted missing base")
	}
	if _, err := NewRefoundingPublication(wraps, nil, nil, nil); err == nil {
		t.Fatal("accepted missing compaction")
	}
	bad := copyPublicationEvent(wraps[0])
	bad.Content = "tampered"
	if _, err := NewRefoundingPublication(wraps, []nostr.Event{bad}, nil, nil); err == nil {
		t.Fatal("accepted tampered wrap")
	}
	for _, p := range []*RefoundingPublication{nil, {}} {
		if _, err := p.Publish(context.Background(), func(context.Context, nostr.Event) error { return nil }); err == nil {
			t.Fatal("accepted uninitialized publication")
		}
	}
}

func TestCompactionPreservesSignatures(t *testing.T) {
	// Genesis at epoch 0, refounding to epoch 1.
	owner := nostr.SecretKey{1}
	access, err := NewAccess(owner.Public())
	if err != nil {
		t.Fatal(err)
	}
	fromView, err := NewControlPlaneView(access, 0)
	if err != nil {
		t.Fatal(err)
	}
	toView, err := NewControlPlaneView(access, 1)
	if err != nil {
		t.Fatal(err)
	}
	if fromView.Address == toView.Address {
		t.Fatal("epochs must derive distinct control addresses")
	}

	// Publish an edition at epoch 0 through the plane stream.
	fromSet := stream.KeySet{PublicKey: fromView.Address, SecretKey: fromView.WriteKey, ConvKey: fromView.ConvKey}
	s := NewPlaneStream(fromSet, PlaneControl, nil)
	meta := access.Identity.ID
	ed, _ := editionBuilder{actor: owner, vsk: VSKMetadata, eid: meta, version: 1,
		content: json.RawMessage(`{"name":"Vector"}`)}.build(t)
	wrap, err := s.Publish(giftwrap.KindSealPlaintext, ed.Rumor, owner, nil)
	if err != nil {
		t.Fatal(err)
	}

	// A member opens it at the from-epoch (read key only).
	readSet := stream.KeySet{PublicKey: fromView.Address, ConvKey: fromView.ConvKey}
	opened, err := stream.OpenEvent(wrap, readSet)
	if err != nil {
		t.Fatal(err)
	}

	// The refounder compacts the head into epoch 1.
	c := Compaction{From: fromView, To: toView}
	wraps, err := c.Compact([]stream.Opened{opened})
	if err != nil {
		t.Fatal(err)
	}
	if len(wraps) != 1 || wraps[0].PubKey != toView.Address {
		t.Fatal("re-wrap must carry the new epoch address")
	}

	// A fresh joiner holding only the NEW root verifies the carried
	// signature: id and author signature survive the re-encryption.
	toRead := stream.KeySet{PublicKey: toView.Address, ConvKey: toView.ConvKey}
	reopened, err := stream.OpenEvent(wraps[0], toRead)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.Rumor.ID != ed.Rumor.ID || reopened.Rumor.Content != ed.Rumor.Content {
		t.Fatal("edition must survive compaction byte-intact")
	}
	// The edition still verifies against its own hash.
	re, hash, err := VerifyEdition(reopened.Rumor)
	if err != nil {
		t.Fatal(err)
	}
	if hash != EditionHash(re.EID, re.Version, re.Prev, re.Content) {
		t.Fatal("edition hash must be stable across compaction")
	}
}
