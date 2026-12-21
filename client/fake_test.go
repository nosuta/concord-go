package client

import (
	"context"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/nosuta/nostr"
)

// fakePool is an in-memory relay set implementing both halves of Pool.
// Subscribers receive every published or emitted event; filters are ignored
// on delivery (the stream layer rejects mismatches when opening).
type fakePool struct {
	mu         sync.Mutex
	subs       map[chan nostr.RelayEvent]struct{}
	stored     []nostr.Event
	published  []nostr.Event
	publishErr error
	// publishErrByURL fails only the named relay URLs, leaving the rest of a
	// multi-relay publish (and the community/DM fallback paths) working.
	publishErrByURL map[string]error
	// publishURLs, fetchURLs, and subscribeURLs record the relay sets each call
	// was given, so tests can assert outbox/inbox/DM relay routing (GUI-11).
	publishURLs   [][]string
	fetchURLs     [][]string
	subscribeURLs [][]string
	// subscribeFilters records each SubscribeMany filter, so a test can assert
	// what one subscription actually asks for (live coalescing).
	subscribeFilters []nostr.Filter

	// honorLimit makes FetchMany return at most filter.Limit matching events
	// (newest first), like a real relay. Off by default: most tests use the fake
	// as a simple store.
	honorLimit bool
}

func newFakePool() *fakePool {
	return &fakePool{subs: map[chan nostr.RelayEvent]struct{}{}}
}

func (p *fakePool) SubscribeMany(ctx context.Context, urls []string, filter nostr.Filter, _ nostr.SubscriptionOptions) chan nostr.RelayEvent {
	ch := make(chan nostr.RelayEvent, 64)
	p.mu.Lock()
	p.subs[ch] = struct{}{}
	p.subscribeURLs = append(p.subscribeURLs, append([]string(nil), urls...))
	p.subscribeFilters = append(p.subscribeFilters, filter)
	p.mu.Unlock()
	go func() {
		<-ctx.Done()
		p.mu.Lock()
		delete(p.subs, ch)
		p.mu.Unlock()
	}()
	return ch
}

func (p *fakePool) PublishMany(_ context.Context, urls []string, evt nostr.Event) chan nostr.PublishResult {
	p.mu.Lock()
	p.published = append(p.published, evt)
	p.publishURLs = append(p.publishURLs, append([]string(nil), urls...))
	globalErr := p.publishErr
	out := make(chan nostr.PublishResult, len(urls)+1)
	if len(p.publishErrByURL) > 0 {
		accepted := 0
		for _, url := range urls {
			relayErr := p.publishErrByURL[url]
			if relayErr == nil {
				relayErr = globalErr
			}
			if relayErr == nil {
				accepted++
			}
			out <- nostr.PublishResult{Error: relayErr, RelayURL: url}
		}
		if accepted > 0 {
			p.stored = append(p.stored, evt)
		}
		p.mu.Unlock()
		if accepted > 0 {
			p.emit(evt)
		}
		close(out)
		return out
	}
	if globalErr == nil {
		p.stored = append(p.stored, evt)
	}
	p.mu.Unlock()
	if globalErr == nil {
		p.emit(evt)
	}
	out <- nostr.PublishResult{Error: globalErr, RelayURL: "ws://fake"}
	close(out)
	return out
}

// failPublishes makes every subsequent publish fail, to exercise the
// best-effort presence path.
func (p *fakePool) failPublishes(err error) {
	p.mu.Lock()
	p.publishErr = err
	p.mu.Unlock()
}

// failPublishesTo makes only publish calls targeting url fail.
func (p *fakePool) failPublishesTo(url string, err error) {
	p.mu.Lock()
	if p.publishErrByURL == nil {
		p.publishErrByURL = map[string]error{}
	}
	p.publishErrByURL[url] = err
	p.mu.Unlock()
}

func (p *fakePool) FetchMany(ctx context.Context, urls []string, filter nostr.Filter, _ nostr.SubscriptionOptions) chan nostr.RelayEvent {
	p.mu.Lock()
	stored := append([]nostr.Event(nil), p.stored...)
	p.fetchURLs = append(p.fetchURLs, append([]string(nil), urls...))
	p.mu.Unlock()

	sort.SliceStable(stored, func(i, j int) bool { return stored[i].CreatedAt > stored[j].CreatedAt })
	out := make(chan nostr.RelayEvent)
	go func() {
		defer close(out)
		matched := 0
		for _, evt := range stored {
			if !filter.Matches(evt) {
				continue
			}
			// Most tests ignore the limit (the fake is a simple store); a test
			// that exercises keyset paging opts in.
			if p.honorLimit && filter.Limit > 0 && matched >= filter.Limit {
				return
			}
			select {
			case out <- nostr.RelayEvent{Event: evt}:
				matched++
			case <-ctx.Done():
				return
			}
		}
	}()
	return out
}

// FetchManyFilters models a coalesced multi-filter fetch: one relay request
// whose events match any of filters. It is what lets session sync exercise the
// batched Syncer path.
func (p *fakePool) FetchManyFilters(ctx context.Context, urls []string, filters []nostr.Filter, _ nostr.SubscriptionOptions) chan nostr.RelayEvent {
	p.mu.Lock()
	stored := append([]nostr.Event(nil), p.stored...)
	p.fetchURLs = append(p.fetchURLs, append([]string(nil), urls...))
	p.mu.Unlock()

	sort.SliceStable(stored, func(i, j int) bool { return stored[i].CreatedAt > stored[j].CreatedAt })
	out := make(chan nostr.RelayEvent)
	go func() {
		defer close(out)
		for _, evt := range stored {
			if !matchesAny(filters, evt) {
				continue
			}
			select {
			case out <- nostr.RelayEvent{Event: evt}:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out
}

func matchesAny(filters []nostr.Filter, evt nostr.Event) bool {
	for _, filter := range filters {
		if filter.Matches(evt) {
			return true
		}
	}
	return false
}

// emit delivers an event to every live subscriber.
func (p *fakePool) emit(evt nostr.Event) {
	p.mu.Lock()
	subs := make([]chan nostr.RelayEvent, 0, len(p.subs))
	for ch := range p.subs {
		subs = append(subs, ch)
	}
	p.mu.Unlock()
	for _, ch := range subs {
		select {
		case ch <- nostr.RelayEvent{Event: evt}:
		default:
		}
	}
}

func (p *fakePool) store(events ...nostr.Event) {
	p.mu.Lock()
	p.stored = append(p.stored, events...)
	p.mu.Unlock()
}

func (p *fakePool) subscriberCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.subs)
}

// dropSubscribers closes every live subscription channel, as a relay set that
// answers CLOSED on every plane would. Run must rebuild its subscriptions
// instead of ending live delivery.
func (p *fakePool) dropSubscribers() {
	p.dropSubscribersN(-1)
}

// dropOneSubscriber closes a single live subscription channel, as one group
// whose relays answered CLOSED would.
func (p *fakePool) dropOneSubscriber() {
	p.dropSubscribersN(1)
}

func (p *fakePool) dropSubscribersN(limit int) {
	p.mu.Lock()
	dropped := make([]chan nostr.RelayEvent, 0, len(p.subs))
	for ch := range p.subs {
		dropped = append(dropped, ch)
		delete(p.subs, ch)
		if limit > 0 && len(dropped) == limit {
			break
		}
	}
	p.mu.Unlock()
	for _, ch := range dropped {
		close(ch)
	}
}

func (p *fakePool) waitForSubscribers(t *testing.T, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if p.subscriberCount() >= want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d subscribers, have %d", want, p.subscriberCount())
}

func (p *fakePool) publishedCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.published)
}

// publishedTo reports whether any publish call targeted the given relay URL.
func (p *fakePool) publishedTo(relay string) bool {
	return p.publishedCallCountTo(relay) > 0
}

// publishedCallCountTo reports how many publish calls targeted relay.
func (p *fakePool) publishedCallCountTo(relay string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	count := 0
	for _, urls := range p.publishURLs {
		for _, url := range urls {
			if url == relay {
				count++
			}
		}
	}
	return count
}

// fetchedFrom reports whether any fetch call queried the given relay URL.
func (p *fakePool) fetchedFrom(relay string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, urls := range p.fetchURLs {
		for _, url := range urls {
			if url == relay {
				return true
			}
		}
	}
	return false
}

// subscribeFilterSnapshot returns the filters handed to SubscribeMany so far.
func (p *fakePool) subscribeFilterSnapshot() []nostr.Filter {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]nostr.Filter(nil), p.subscribeFilters...)
}

// subscribedTo reports whether any subscribe call targeted the given relay URL.
func (p *fakePool) subscribedTo(relay string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, urls := range p.subscribeURLs {
		for _, url := range urls {
			if url == relay {
				return true
			}
		}
	}
	return false
}

func receiveEvent(t *testing.T, events <-chan Event) Event {
	t.Helper()
	select {
	case ev, ok := <-events:
		if !ok {
			t.Fatalf("event channel closed")
		}
		return ev
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for event")
		return nil
	}
}
