package client

import (
	"context"
	"sync"

	"github.com/nosuta/nostr"
)

// Defaults for Client.WarmupCommunities.
const (
	// DefaultWarmupConcurrency caps how many memberships' state planes, and how
	// many channel newest pages, the warm-up works on at once. The engine runs
	// on a single Web worker, so the cap mostly overlaps relay round-trips
	// rather than CPU.
	DefaultWarmupConcurrency = 4
	// DefaultWarmupChannels caps the channel newest-page pulls per membership,
	// so a pathologically large membership cannot spend the whole warm-up on
	// decryption. Channels past the cap heal through the normal on-open
	// backfill.
	DefaultWarmupChannels = 200
)

// WarmupOptions bounds Client.WarmupCommunities.
type WarmupOptions struct {
	// Concurrency caps simultaneous state sweeps and channel pulls. Zero uses
	// DefaultWarmupConcurrency.
	Concurrency int
	// MaxChannels caps the channel newest-page pulls per membership. Zero uses
	// DefaultWarmupChannels.
	MaxChannels int
	// SkipList skips the Community List refresh. The warm-up syncs the list
	// first by default, so it reaches memberships this device has not restored;
	// a caller that just synced it can set this to avoid a second fetch.
	SkipList bool
	// SkipChannels skips the per-channel newest-page pull, leaving only the
	// state sweep. A channel's chat tail is already persisted from previous
	// sessions and is refreshed on open (SyncChannel), so on a single-worker
	// client the eager per-channel pass mostly duplicates that work and delays
	// the UI.
	SkipChannels bool
	// Only limits the warm-up to one community; the zero id warms every
	// restored membership.
	//
	// Folding a membership's state planes is the largest allocation burst at
	// startup, and WebAssembly memory never shrinks, so warming every community
	// at once becomes a permanent floor on a Web client. A frontend that is
	// about to open one community can warm just that one: the rail already
	// paints from its persisted snapshot, the unread probe covers closed
	// communities, and selecting another membership folds it on demand.
	Only [32]byte
}

// WarmupResult reports what a login warm-up accomplished. Every field is
// best-effort: a dead relay or an undecryptable channel is skipped, never
// fatal, and the normal runtime paths re-cover anything missed.
type WarmupResult struct {
	// Communities counts memberships whose state planes were swept.
	Communities int
	// Channels counts channels whose newest page was pulled.
	Channels int
	// Messages counts decryptable chat wraps stored across those channels.
	Messages int
}

// WarmupCommunities eagerly catches up every membership of account so the
// first time a community is opened it paints from the local store instead of
// waiting on relays (the Signal pattern: never drop the user into a wall of
// empty rooms).
//
// It fans out in two phases: every membership's state planes (Control,
// Guestbook, dissolution) are synced and folded in parallel, which persists the
// opened-rumor cache that makes a later Load instant (P0-B); then the newest
// page of every channel is pulled so the timeline is warm. It is best-effort
// throughout and stops early when ctx is done.
//
// It requires a store and a pool, and account must be in the keyring.
func (c *Client) WarmupCommunities(ctx context.Context, account nostr.PubKey, opts WarmupOptions) (WarmupResult, error) {
	if c.cfg.Store == nil {
		return WarmupResult{}, ErrNoStore
	}
	if c.cfg.Pool == nil {
		return WarmupResult{}, ErrNoPool
	}
	if _, ok := c.accountSigner(account); !ok {
		return WarmupResult{}, ErrNoAccount
	}
	concurrency := opts.Concurrency
	if concurrency <= 0 {
		concurrency = DefaultWarmupConcurrency
	}
	maxChannels := opts.MaxChannels
	if maxChannels <= 0 {
		maxChannels = DefaultWarmupChannels
	}

	if !opts.SkipList {
		// A list failure is not fatal: restored memberships still get warmed.
		_, _ = c.SyncCommunityList(ctx, account)
	}
	sessions := c.accountOrderedSessions(account)
	if only := opts.Only; only != ([32]byte{}) {
		filtered := make([]*Session, 0, 1)
		for _, session := range sessions {
			if session.CommunityID() == only {
				filtered = append(filtered, session)
			}
		}
		sessions = filtered
	}
	if len(sessions) == 0 {
		return WarmupResult{}, nil
	}

	// Phase 1: sweep and fold every membership's state planes. This persists
	// each scope's opened-rumor cache and adopts the public channels, so phase 2
	// (which needs the folded channel list) can run.
	runBounded(ctx, concurrency, len(sessions), func(ctx context.Context, i int) {
		_, _ = sessions[i].SyncState(ctx)
	})

	// Phase 2: pull the newest page of every channel. Channels are known only
	// after phase 1's fold. Skipped when the caller only wants the state to be
	// warm (the chat tail is persisted and refreshed on open).
	if opts.SkipChannels {
		return WarmupResult{Communities: len(sessions)}, nil
	}
	type channelJob struct {
		session *Session
		id      [32]byte
	}
	var jobs []channelJob
	for _, session := range sessions {
		channels := session.Channels()
		for i, ch := range channels {
			if i >= maxChannels {
				break
			}
			jobs = append(jobs, channelJob{session: session, id: ch.ID})
		}
	}

	var mu sync.Mutex
	result := WarmupResult{Communities: len(sessions)}
	runBounded(ctx, concurrency, len(jobs), func(ctx context.Context, i int) {
		res, err := jobs[i].session.SyncChannel(ctx, jobs[i].id)
		if err != nil {
			return
		}
		mu.Lock()
		result.Channels++
		result.Messages += res.Stored
		mu.Unlock()
	})
	return result, nil
}

// runBounded runs work(ctx, i) for i in [0, n) with at most concurrency
// goroutines in flight, stopping early once ctx is done. It waits for every
// started worker before returning.
func runBounded(ctx context.Context, concurrency, n int, work func(context.Context, int)) {
	if n <= 0 {
		return
	}
	if concurrency < 1 {
		concurrency = 1
	}
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		if ctx.Err() != nil {
			break
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			work(ctx, i)
		}(i)
	}
	wg.Wait()
}
