package community

import (
	"context"
	"errors"
	"testing"

	"github.com/nosuta/nostr"
)

func TestRefoundingProgressRoundTripAndResume(t *testing.T) {
	wraps := publicationWraps(t)
	pub, err := NewRefoundingPublication(wraps[:2], wraps[2:3], wraps[3:4], wraps[4:])
	if err != nil {
		t.Fatal(err)
	}
	failure := errors.New("relay did not confirm")
	_, err = pub.Publish(context.Background(), func(_ context.Context, event nostr.Event) error {
		if event.ID == wraps[3].ID {
			return failure
		}
		return nil
	})
	if !errors.Is(err, failure) {
		t.Fatalf("expected channel-stage failure, got %v", err)
	}

	progress, err := pub.Progress()
	if err != nil {
		t.Fatal(err)
	}
	if progress.Confirmed != [4]int{2, 1, 0, 0} {
		t.Fatalf("checkpoint confirmed = %v, want [2 1 0 0]", progress.Confirmed)
	}
	if len(progress.Base) != 2 || len(progress.Compaction) != 1 || len(progress.Channels) != 1 || len(progress.Snapshots) != 1 {
		t.Fatal("checkpoint must retain every batch")
	}

	// Persist and reload across a simulated restart.
	data, err := EncodeRefoundingProgress(progress)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeRefoundingProgress(data)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := NewRefoundingPublicationFromProgress(decoded)
	if err != nil {
		t.Fatal(err)
	}

	var sent []nostr.ID
	result, err := restored.Publish(context.Background(), func(_ context.Context, event nostr.Event) error {
		sent = append(sent, event.ID)
		return nil
	})
	if err != nil || !result.Complete {
		t.Fatalf("resume: %+v, %v", result, err)
	}
	if len(sent) != 2 || sent[0] != wraps[3].ID || sent[1] != wraps[4].ID {
		t.Fatalf("resume must send only the pending stages: %v", sent)
	}
	// The restored wraps are byte-identical to the originals.
	resumed, err := restored.Progress()
	if err != nil {
		t.Fatal(err)
	}
	if resumed.Base[0].Content != wraps[0].Content || resumed.Compaction[0].Content != wraps[2].Content ||
		resumed.Channels[0].Content != wraps[3].Content || resumed.Snapshots[0].Content != wraps[4].Content {
		t.Fatal("checkpoint round-trip must preserve wrap bytes")
	}
	if resumed.Confirmed != [4]int{2, 1, 1, 1} {
		t.Fatalf("resumed confirmed = %v, want all complete", resumed.Confirmed)
	}
}

func TestRefoundingProgressIsolation(t *testing.T) {
	wraps := publicationWraps(t)
	pub, err := NewRefoundingPublication(wraps[:2], wraps[2:3], wraps[3:4], wraps[4:])
	if err != nil {
		t.Fatal(err)
	}
	progress, err := pub.Progress()
	if err != nil {
		t.Fatal(err)
	}
	if &progress.Base[0] == &pub.batches[stageBase][0] {
		t.Fatal("checkpoint must not alias the publication's batches")
	}
	progress.Base = nil
	again, err := pub.Progress()
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Base) != 2 {
		t.Fatal("mutating a checkpoint must not shrink the publication")
	}
}

func TestRefoundingProgressRejectsCorruptCheckpoints(t *testing.T) {
	wraps := publicationWraps(t)
	valid, err := NewRefoundingPublication(wraps[:2], wraps[2:3], wraps[3:4], wraps[4:])
	if err != nil {
		t.Fatal(err)
	}

	cases := map[string]func(*RefoundingProgress){
		"bad version":      func(p *RefoundingProgress) { p.Version = 99 },
		"base overrun":     func(p *RefoundingProgress) { p.Confirmed[stageBase] = 3 },
		"non-monotone":     func(p *RefoundingProgress) { p.Confirmed[stageCompaction] = 1 },
		"empty base":       func(p *RefoundingProgress) { p.Base = nil },
		"empty compaction": func(p *RefoundingProgress) { p.Compaction = nil },
		"tampered wrap":    func(p *RefoundingProgress) { p.Base[0].Content = "tampered" },
	}
	for name, corrupt := range cases {
		t.Run(name, func(t *testing.T) {
			progress, err := valid.Progress()
			if err != nil {
				t.Fatal(err)
			}
			corrupt(&progress)
			if _, err := NewRefoundingPublicationFromProgress(progress); !errors.Is(err, ErrRefoundingProgress) {
				t.Fatalf("corrupt checkpoint accepted: %v", err)
			}
		})
	}

	// A malformed JSON payload is refused at decode.
	if _, err := DecodeRefoundingProgress([]byte("not json")); !errors.Is(err, ErrRefoundingProgress) {
		t.Fatal("malformed checkpoint accepted")
	}
}
