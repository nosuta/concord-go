package stream

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/giftwrap"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/nip44"
)

type testPool struct {
	events  chan nostr.RelayEvent
	results chan nostr.PublishResult
	filter  nostr.Filter
}

func (p *testPool) SubscribeMany(_ context.Context, _ []string, filter nostr.Filter, _ nostr.SubscriptionOptions) chan nostr.RelayEvent {
	p.filter = filter
	return p.events
}

func (p *testPool) PublishMany(_ context.Context, _ []string, _ nostr.Event) chan nostr.PublishResult {
	return p.results
}

func testStream(t *testing.T, pool Pool) (*Stream, nostr.Event) {
	t.Helper()
	key := nostr.SecretKey{1}
	conv, err := nip44.GenerateConversationKey(key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	s := New(pool, nil, KeySet{PublicKey: key.Public(), SecretKey: key, ConvKey: conv})
	author := nostr.SecretKey{2}
	rumor := nostr.Event{Kind: 9, PubKey: author.Public(), CreatedAt: 1, Content: "hello"}
	wrap, err := s.Publish(giftwrap.KindSealEncrypted, rumor, author, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s, wrap
}

func TestOpenRoundTrip(t *testing.T) {
	s, wrap := testStream(t, nil)
	opened, err := OpenEvent(wrap, s.Key)
	if err != nil {
		t.Fatal(err)
	}
	if opened.Rumor.Content != "hello" || !opened.Rumor.CheckID() {
		t.Fatal("rumor did not roundtrip")
	}
	s.Key.SecretKey = nostr.SecretKey{}
	if _, err := OpenEvent(wrap, s.Key); err != nil {
		t.Fatal("read-only key cannot read:", err)
	}
	if _, err := s.Publish(giftwrap.KindSealEncrypted, opened.Rumor, nostr.SecretKey{2}, nil); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("read-only publish error = %v", err)
	}
}

func TestSubscribeRawKindsDeliversWithoutOpening(t *testing.T) {
	p := &testPool{events: make(chan nostr.RelayEvent, 1)}
	s, wrap := testStream(t, p)
	// Corrupt the wrap so OpenEvent would fail; the raw path must still deliver
	// it, proving it does not pay the NIP-44 open before the caller's dedupe.
	broken := wrap
	broken.Content = "not a valid wrapper"
	broken.Sig = [64]byte{}
	p.events <- nostr.RelayEvent{Event: broken}
	close(p.events)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := make(chan nostr.Event, 1)
	if err := s.SubscribeRawKinds(ctx, []nostr.Kind{nostr.KindGiftWrap}, out); err != nil {
		t.Fatalf("SubscribeRawKinds: %v", err)
	}
	close(out)
	select {
	case got := <-out:
		if got.Content != broken.Content {
			t.Fatalf("delivered content = %q, want %q", got.Content, broken.Content)
		}
	default:
		t.Fatal("raw subscription did not deliver the wrap")
	}
	if len(p.filter.Authors) != 1 || p.filter.Authors[0] != s.Key.PublicKey {
		t.Fatal("raw subscription used the wrong filter")
	}
}

func TestSubscribeAddressesRawKindsMergesAuthors(t *testing.T) {
	p := &testPool{events: make(chan nostr.RelayEvent, 1)}
	a := nostr.SecretKey{1}.Public()
	b := nostr.SecretKey{2}.Public()
	wrap := nostr.Event{
		ID:        nostr.ID{1},
		PubKey:    b,
		Kind:      giftwrap.KindStreamWrap,
		CreatedAt: 5,
	}
	p.events <- nostr.RelayEvent{Event: wrap}
	close(p.events)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := make(chan nostr.Event, 1)
	kinds := []nostr.Kind{nostr.KindGiftWrap, giftwrap.KindEphemeralWrap}
	if err := SubscribeAddressesRawKinds(ctx, p, []string{"ws://relay"}, kinds, []nostr.PubKey{a, b}, 42, out); err != nil {
		t.Fatalf("SubscribeAddressesRawKinds: %v", err)
	}
	select {
	case got := <-out:
		if got.ID != wrap.ID {
			t.Fatalf("delivered %v, want %v", got.ID, wrap.ID)
		}
	default:
		t.Fatal("merged subscription did not deliver the wrap")
	}
	if len(p.filter.Authors) != 2 || p.filter.Authors[0] != a || p.filter.Authors[1] != b {
		t.Fatalf("authors = %v, want [%v %v]", p.filter.Authors, a, b)
	}
	if len(p.filter.Kinds) != 2 || p.filter.Kinds[1] != giftwrap.KindEphemeralWrap {
		t.Fatalf("kinds = %v", p.filter.Kinds)
	}
	if p.filter.Since != 42 {
		t.Fatalf("since = %d, want 42", p.filter.Since)
	}
}

func TestSubscribeCancellationWithBlockedConsumer(t *testing.T) {
	p := &testPool{events: make(chan nostr.RelayEvent)}
	s, wrap := testStream(t, p)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	out := make(chan Opened)
	go func() { done <- s.Subscribe(ctx, out) }()
	select {
	case p.events <- nostr.RelayEvent{Event: wrap}:
	case <-time.After(time.Second):
		t.Fatal("subscription never started")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("subscription blocked after cancellation")
	}
	if len(p.filter.Authors) != 1 || p.filter.Authors[0] != s.Key.PublicKey || len(p.filter.Kinds) != 1 || p.filter.Kinds[0] != 1059 {
		t.Fatal("incorrect stream subscription filter")
	}
}

func TestSendAggregatesErrors(t *testing.T) {
	failure := errors.New("relay rejected publish")
	p := &testPool{results: make(chan nostr.PublishResult, 2)}
	p.results <- nostr.PublishResult{}
	p.results <- nostr.PublishResult{Error: failure, RelayURL: "ws://localhost"}
	close(p.results)
	s, wrap := testStream(t, p)
	if err := s.Send(context.Background(), wrap); !errors.Is(err, failure) {
		t.Fatalf("missing relay failure: %v", err)
	}
}

func TestSendCancellation(t *testing.T) {
	p := &testPool{results: make(chan nostr.PublishResult)}
	s, wrap := testStream(t, p)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Send(ctx, wrap); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

// TestSendBestEffortSucceedsIfOneRelayAccepts covers the leave/join path: one
// relay rejecting the wrap (for example a community authority demanding NIP-42)
// must not fail a send another relay accepted.
func TestSendBestEffortSucceedsIfOneRelayAccepts(t *testing.T) {
	failure := errors.New("auth-required: authenticate to publish events")
	p := &testPool{results: make(chan nostr.PublishResult, 2)}
	p.results <- nostr.PublishResult{Error: failure, RelayURL: "ws://bad"}
	p.results <- nostr.PublishResult{RelayURL: "ws://good"}
	close(p.results)
	s, wrap := testStream(t, p)
	if err := s.SendBestEffort(context.Background(), wrap); err != nil {
		t.Fatalf("SendBestEffort = %v, want nil when one relay accepted", err)
	}
}

// TestSendBestEffortFailsWhenAllRelaysReject keeps the strict behavior when no
// relay accepted the wrap.
func TestSendBestEffortFailsWhenAllRelaysReject(t *testing.T) {
	failure := errors.New("relay rejected publish")
	p := &testPool{results: make(chan nostr.PublishResult, 1)}
	p.results <- nostr.PublishResult{Error: failure, RelayURL: "ws://bad"}
	close(p.results)
	s, wrap := testStream(t, p)
	if err := s.SendBestEffort(context.Background(), wrap); !errors.Is(err, failure) {
		t.Fatalf("SendBestEffort = %v, want the relay failure", err)
	}
}

func TestSendBestEffortCancellation(t *testing.T) {
	p := &testPool{results: make(chan nostr.PublishResult)}
	s, wrap := testStream(t, p)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.SendBestEffort(ctx, wrap); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}
