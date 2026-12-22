package client

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/join"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// DefaultJoinInboxLimit bounds one Inbox fetch per relay when the caller asks
// for no limit (CORD-09 §8).
const DefaultJoinInboxLimit = 500

// joinInboxMaxEvents bounds decryption work from a flooded Inbox regardless of
// how many wraps relays return (CORD-09 §8).
const joinInboxMaxEvents = 2000

// Join-lane facade errors.
var (
	// ErrPublicCardNotFound reports no valid owner-signed Public Card at the
	// queried community_id.
	ErrPublicCardNotFound = errors.New("client: public card not found")
	// ErrJoinLaneUnavailable reports a Public Card without a usable join.mode
	// "request" descriptor, or a session that cannot derive the Inbox.
	ErrJoinLaneUnavailable = errors.New("client: join request lane is unavailable")
	// ErrJoinRequestNotFound reports a Decision/Invite action for a request the
	// Inbox does not hold.
	ErrJoinRequestNotFound = errors.New("client: join request not found")
	// ErrJoinRequestBanned reports an action refused because the applicant or
	// Direct Invite recipient is on the Community's folded Banlist.
	ErrJoinRequestBanned = errors.New("client: join request applicant is banned")
	// ErrJoinRequestClosed reports an action refused for a withdrawn or expired
	// request.
	ErrJoinRequestClosed = errors.New("client: join request is withdrawn or expired")
	// ErrJoinRequestNotApproved reports a re-send attempt for a request that has
	// no live approved Decision yet.
	ErrJoinRequestNotApproved = errors.New("client: join request is not approved")
	// ErrJoinInviteSuppressed reports that an approved Decision was published
	// but the Direct Invite send was suppressed by a ban or request expiry that
	// landed before delivery (CORD-09 §6).
	ErrJoinInviteSuppressed = errors.New("client: join invite delivery suppressed")
)

// PublicCardOptions tunes an owner-published CORD-09 Public Card. Empty Name
// and Description fall back to the folded Community metadata.
type PublicCardOptions struct {
	Name        string
	Description string
	// RequestJoin advertises join.mode "request" with the current-epoch Join
	// Inbox derived from control_root.
	RequestJoin bool
	// InboxRelays advertises where applicants send requests; empty uses the
	// session's and client's configured relays, sanitized to the first five
	// valid wss:// URLs.
	InboxRelays []string
	// Extra carries unknown top-level fields to round-trip (CORD-02 §6).
	Extra map[string]json.RawMessage
}

// JoinRequestOptions tunes an applicant's CORD-09 Join Request. Zero
// RequestID mints 32 random bytes; zero ExpiresAt uses the recommended 7 days
// after at.
type JoinRequestOptions struct {
	RequestID      [32]byte
	ExpiresAt      wire.Millis
	DisplayName    string
	Note           string
	RelayHints     []string
	WrapExpiration nostr.Timestamp
}

// JoinDecisionOptions tunes a reviewer's Join Decision and the Direct Invite
// delivered after approval.
type JoinDecisionOptions struct {
	Reason         string
	WrapExpiration nostr.Timestamp
	// Invite tunes the CORD-05 §6 Direct Invite sent after an approved
	// Decision. Its RelayHints are merged with the request's bootstrap hints.
	Invite InviteOptions
}

// JoinInboxOptions tunes a staff Inbox read. Card is optional: when zero the
// owner-signed Public Card is fetched from relays first.
type JoinInboxOptions struct {
	Card                join.PublicCard
	CardRelays          []string
	Limit               int
	SubscriptionOptions nostr.SubscriptionOptions
}

// JoinInboxResult is one folded Inbox read plus the card and epoch it used.
type JoinInboxResult struct {
	Card  join.PublicCard
	Inbox nostr.PubKey
	Epoch uint64
	View  join.InboxView
}

// PublishPublicCard signs and publishes the owner's CORD-09 Public Card on the
// community relays (and the client's configured relays). Only the owner may
// publish it; advertising the request lane requires a split Community holding
// control_root so the current-epoch Join Inbox can be derived.
func (s *Session) PublishPublicCard(ctx context.Context, opts PublicCardOptions, at wire.Millis) (join.PublicCard, nostr.Event, error) {
	if s.account != s.access.Identity.Owner {
		return join.PublicCard{}, nostr.Event{}, ErrNotStaff
	}
	if at == 0 {
		at = s.client.Now()
	}
	ts, err := timestamp(at)
	if err != nil {
		return join.PublicCard{}, nostr.Event{}, err
	}
	name, description := opts.Name, opts.Description
	s.mu.Lock()
	if name == "" && s.state.Meta != nil {
		name = s.state.Meta.Name
	}
	if description == "" && s.state.Meta != nil {
		description = s.state.Meta.Description
	}
	s.mu.Unlock()
	card := join.PublicCard{
		CommunityID: s.access.Identity.ID,
		OwnerSalt:   s.access.Identity.OwnerSalt,
		Name:        name,
		Description: description,
		Extra:       opts.Extra,
		Owner:       s.access.Identity.Owner,
		CreatedAt:   ts,
	}
	if opts.RequestJoin {
		keys, err := community.JoinInboxKeys(s.access)
		if err != nil {
			return join.PublicCard{}, nostr.Event{}, err
		}
		relays := opts.InboxRelays
		if len(relays) == 0 {
			relays = mergeRelays(s.relays, s.client.cfg.Relays)
		}
		relays = join.SanitizeInboxRelays(relays)
		if len(relays) == 0 {
			return join.PublicCard{}, nostr.Event{}, fmt.Errorf("%w: no valid wss inbox relays", ErrJoinLaneUnavailable)
		}
		card.Join = &join.JoinDescriptor{
			Mode:        join.OpRequest,
			Inbox:       keys.Address,
			InboxRelays: relays,
		}
	}
	signer, ok := s.client.accountSigner(s.account)
	if !ok {
		return join.PublicCard{}, nostr.Event{}, ErrNoAccount
	}
	ev, err := join.PublicCardEvent(ctx, card, signer, ts)
	if err != nil {
		return join.PublicCard{}, nostr.Event{}, err
	}
	relays := mergeRelays(s.relays, s.client.cfg.Relays)
	if len(relays) == 0 {
		return join.PublicCard{}, ev, fmt.Errorf("%w: no relays to publish the public card to", ErrJoinLaneUnavailable)
	}
	if err := s.client.publishEventToAll(ctx, relays, ev); err != nil {
		return card, ev, err
	}
	return card, ev, nil
}

// FetchPublicCard fetches and validates the newest owner-signed Public Card
// for communityID from relays (falling back to Config.Relays). The caller may
// pass nil relays to use only the configured set; the card's owner proof and
// d-tag binding are verified before it is returned.
func (c *Client) FetchPublicCard(ctx context.Context, communityID [32]byte, relays []string, opts nostr.SubscriptionOptions) (join.PublicCard, nostr.Event, error) {
	if c.cfg.Pool == nil {
		return join.PublicCard{}, nostr.Event{}, ErrNoPool
	}
	targets := mergeRelays(relays, c.cfg.Relays)
	if len(targets) == 0 {
		return join.PublicCard{}, nostr.Event{}, fmt.Errorf("%w: no relays to fetch the public card from", ErrPublicCardNotFound)
	}
	filter := nostr.Filter{
		Kinds: []nostr.Kind{join.KindPublicCard},
		Tags:  nostr.TagMap{"d": {hex.EncodeToString(communityID[:])}},
	}
	var chosen join.PublicCard
	var chosenEvent nostr.Event
	found := false
	seen := 0
	for relayEvent := range c.cfg.Pool.FetchMany(ctx, targets, filter, opts) {
		if ctx.Err() != nil {
			break
		}
		seen++
		ev := relayEvent.Event
		if ev.Kind != join.KindPublicCard {
			continue
		}
		card, err := join.OpenPublicCard(ev)
		if err != nil || card.CommunityID != communityID {
			continue
		}
		// NIP-01 replaceable resolution: newest created_at, then the lowest
		// event id on a tie.
		if !found || ev.CreatedAt > chosenEvent.CreatedAt ||
			(ev.CreatedAt == chosenEvent.CreatedAt && ev.ID.Hex() < chosenEvent.ID.Hex()) {
			chosen, chosenEvent, found = card, ev, true
		}
	}
	if !found {
		if err := ctx.Err(); err != nil {
			return join.PublicCard{}, nostr.Event{}, err
		}
		return join.PublicCard{}, nostr.Event{}, fmt.Errorf("%w: seen=%d relays=%v", ErrPublicCardNotFound, seen, targets)
	}
	return chosen, chosenEvent, nil
}

// FetchPublicCard fetches this session community's Public Card using relays
// plus the session's community relays.
func (s *Session) FetchPublicCard(ctx context.Context, relays []string, opts nostr.SubscriptionOptions) (join.PublicCard, nostr.Event, error) {
	return s.client.FetchPublicCard(ctx, s.communityID, mergeRelays(relays, s.relays), opts)
}

// DefaultPublicCardListLimit bounds one directory read of owner-signed Public
// Cards (CORD-09 discovery) per relay when the caller asks for no limit.
const DefaultPublicCardListLimit = 100

// PublicCardListOptions tunes a directory read of CORD-09 Public Cards.
type PublicCardListOptions struct {
	// Limit bounds how many kind-33303 cards are requested per relay; zero
	// uses DefaultPublicCardListLimit.
	Limit int
	// Until bounds cards to created_at <= this unix-second timestamp, for
	// keyset paging; zero means no upper bound.
	Until int64
}

// PublicCardListing is one validated, newest Public Card event for a
// coordinate (33303, owner, community_id).
type PublicCardListing struct {
	Card  join.PublicCard
	Event nostr.Event
}

// ListPublicCards fetches the newest valid owner-signed Public Card per
// coordinate from the client's configured relays, newest first. It is the
// CORD-09 directory read: cards without a request join lane are included so a
// caller can inspect them; use Card.RequestLane to filter.
func (c *Client) ListPublicCards(ctx context.Context, opts PublicCardListOptions) ([]PublicCardListing, error) {
	if c.cfg.Pool == nil {
		return nil, ErrNoPool
	}
	if len(c.cfg.Relays) == 0 {
		return nil, errors.New("client: no relays to list public cards from")
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = DefaultPublicCardListLimit
	}
	filter := nostr.Filter{
		Kinds: []nostr.Kind{join.KindPublicCard},
		Limit: limit,
	}
	if opts.Until > 0 {
		filter.Until = nostr.Timestamp(opts.Until)
	}
	type coordinate struct {
		owner     nostr.PubKey
		community [32]byte
	}
	newest := map[coordinate]PublicCardListing{}
	for relayEvent := range c.cfg.Pool.FetchMany(ctx, c.cfg.Relays, filter, nostr.SubscriptionOptions{}) {
		if ctx.Err() != nil {
			break
		}
		ev := relayEvent.Event
		if ev.Kind != join.KindPublicCard {
			continue
		}
		card, err := join.OpenPublicCard(ev)
		if err != nil {
			continue
		}
		key := coordinate{owner: ev.PubKey, community: card.CommunityID}
		prev, ok := newest[key]
		if !ok || ev.CreatedAt > prev.Event.CreatedAt ||
			(ev.CreatedAt == prev.Event.CreatedAt && ev.ID.Hex() < prev.Event.ID.Hex()) {
			newest[key] = PublicCardListing{Card: card, Event: ev}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([]PublicCardListing, 0, len(newest))
	for _, listing := range newest {
		out = append(out, listing)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Event.CreatedAt != out[j].Event.CreatedAt {
			return out[i].Event.CreatedAt > out[j].Event.CreatedAt
		}
		return out[i].Event.ID.Hex() < out[j].Event.ID.Hex()
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// VerifyPublicCard validates a Public Card against this session's Community.
// A staff session holding control_root (the owner or any staff bit holder)
// verifies that join.inbox equals the current-epoch derivation; an ordinary
// member without control_root can only check the owner proof and trusts the
// owner-signed card, as CORD-09 §2 requires.
func (s *Session) VerifyPublicCard(card join.PublicCard) error {
	if err := card.Validate(); err != nil {
		return err
	}
	if card.CommunityID != s.communityID || card.Owner != s.access.Identity.Owner {
		return fmt.Errorf("%w: card is for another community or owner", join.ErrPublicCard)
	}
	lane, ok := card.RequestLane()
	if !ok {
		return nil
	}
	if s.access.Legacy || s.access.ControlRoot == nil {
		return nil
	}
	keys, err := community.JoinInboxKeys(s.access)
	if err != nil {
		return err
	}
	if keys.Address != lane.Inbox {
		return join.ErrStaleInbox
	}
	return nil
}

// JoinInbox fetches and folds the current-epoch Join Inbox for the session's
// staff reviewer: it validates/fetches the owner Public Card, refuses a stale
// Inbox, opens every request/withdrawal/decision wrap, and evaluates outcomes
// in the current Roster authority and Banlist (CORD-09 §5-§6).
func (s *Session) JoinInbox(ctx context.Context, opts JoinInboxOptions) (JoinInboxResult, error) {
	if !s.canReviewJoinRequests() {
		return JoinInboxResult{}, ErrNotStaff
	}
	card, err := s.loadJoinCard(ctx, opts)
	if err != nil {
		return JoinInboxResult{}, err
	}
	keys, lane, err := s.staffJoinLane(card)
	if err != nil {
		return JoinInboxResult{}, err
	}
	now := s.client.Now()
	view, err := s.fetchJoinInbox(ctx, card, keys, lane, opts.Limit, opts.SubscriptionOptions, now)
	if err != nil {
		return JoinInboxResult{}, err
	}
	return JoinInboxResult{
		Card:  card,
		Inbox: keys.Address,
		Epoch: s.currentRootEpoch(),
		View:  view,
	}, nil
}

// RunJoinInbox subscribes to the Community's current-epoch Join Inbox and
// publishes JoinInboxEvent on the bus whenever the folded review queue changes
// (CORD-09 §6). It requires the same staff review authority and control_root as
// JoinInbox, refuses a stale Public Card, opens requests/withdrawals/decisions
// with the derived Inbox secret, and deduplicates/conflict-resolves them in a
// bounded join.Inbox until ctx is cancelled.
func (s *Session) RunJoinInbox(ctx context.Context, opts JoinInboxOptions) error {
	if !s.canReviewJoinRequests() {
		return ErrNotStaff
	}
	if s.client.cfg.Pool == nil {
		return ErrNoPool
	}
	card, err := s.loadJoinCard(ctx, opts)
	if err != nil {
		return err
	}
	keys, lane, err := s.staffJoinLane(card)
	if err != nil {
		return err
	}
	if keys.WriteKey == nil {
		return community.ErrNoControlRoot
	}
	inboxSecret := *keys.WriteKey
	limit := opts.Limit
	if limit <= 0 {
		limit = DefaultJoinInboxLimit
	}
	filter := nostr.Filter{
		Kinds: []nostr.Kind{nostr.KindGiftWrap},
		Tags: nostr.TagMap{
			"p": {lane.Inbox.Hex()},
			"k": {strconv.FormatUint(uint64(join.KindJoinRequest), 10), strconv.FormatUint(uint64(join.KindJoinDecision), 10)},
		},
		Limit: limit,
	}
	subOpts := opts.SubscriptionOptions
	if subOpts.Label == "" {
		subOpts.Label = "concord-join-inbox"
	}
	events := s.client.cfg.Pool.SubscribeMany(ctx, lane.InboxRelays, filter, subOpts)
	inbox := join.NewInbox()
	now := s.client.Now()
	s.readJoinInboxInto(ctx, inbox, keys, lane, limit, opts.SubscriptionOptions, now)
	s.publishJoinInboxEvent(s.buildJoinInboxView(inbox, now), keys.Address)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case relayEvent, ok := <-events:
			if !ok {
				return nil
			}
			now = s.client.Now()
			if s.applyJoinWrap(inbox, relayEvent.Event, inboxSecret, now) {
				s.publishJoinInboxEvent(s.buildJoinInboxView(inbox, now), keys.Address)
			}
		}
	}
}

func (s *Session) publishJoinInboxEvent(view join.InboxView, inbox nostr.PubKey) {
	s.mu.Lock()
	epoch := s.access.RootEpoch
	s.mu.Unlock()
	s.client.bus.Publish(JoinInboxEvent{
		Account:   s.account,
		Community: s.communityID,
		Epoch:     epoch,
		Inbox:     inbox,
		View:      view,
	})
}

func (s *Session) buildJoinInboxView(inbox *join.Inbox, now wire.Millis) join.InboxView {
	s.mu.Lock()
	defer s.mu.Unlock()
	return inbox.View(now, s.access.RootEpoch,
		func(pk nostr.PubKey) bool { return s.state.Bans.Banned(pk) },
		func(pk nostr.PubKey) bool { return s.state.CanReviewJoinRequests(pk) },
	)
}

func (s *Session) readJoinInboxInto(ctx context.Context, inbox *join.Inbox, keys community.PlaneKeys, lane *join.JoinDescriptor, limit int, subOpts nostr.SubscriptionOptions, now wire.Millis) {
	if keys.WriteKey == nil {
		return
	}
	if limit <= 0 {
		limit = DefaultJoinInboxLimit
	}
	inboxSecret := *keys.WriteKey
	filter := nostr.Filter{
		Kinds: []nostr.Kind{nostr.KindGiftWrap},
		Tags: nostr.TagMap{
			"p": {lane.Inbox.Hex()},
			"k": {strconv.FormatUint(uint64(join.KindJoinRequest), 10), strconv.FormatUint(uint64(join.KindJoinDecision), 10)},
		},
		Limit: limit,
	}
	processed := 0
	for relayEvent := range s.client.cfg.Pool.FetchMany(ctx, lane.InboxRelays, filter, subOpts) {
		if ctx.Err() != nil {
			break
		}
		if processed >= joinInboxMaxEvents {
			// Keep draining so a relay producer cannot block, but stop the
			// expensive decryption work (CORD-09 §8).
			continue
		}
		processed++
		s.applyJoinWrap(inbox, relayEvent.Event, inboxSecret, now)
	}
}

func (s *Session) applyJoinWrap(inbox *join.Inbox, ev nostr.Event, inboxSecret nostr.SecretKey, now wire.Millis) bool {
	kind := joinWrapKind(ev)
	switch kind {
	case strconv.FormatUint(uint64(join.KindJoinRequest), 10):
		req, err := join.OpenRequest(ev, inboxSecret, s.communityID, now)
		if err == nil {
			return inbox.ApplyRequest(req)
		}
	case strconv.FormatUint(uint64(join.KindJoinDecision), 10):
		dec, err := join.OpenDecision(ev, inboxSecret, s.communityID, now)
		if err == nil {
			return inbox.ApplyDecision(dec)
		}
	}
	return false
}

// SendJoinRequest sends an applicant's kind-3316 Join Request wrap to the Join
// Inbox advertised by card on join.inbox_relays. The request is passive: it
// carries no keys and grants no membership until a reviewer approves it.
func (c *Client) SendJoinRequest(ctx context.Context, account nostr.PubKey, card join.PublicCard, opts JoinRequestOptions, at wire.Millis) (join.Request, nostr.Event, error) {
	if err := card.Validate(); err != nil {
		return join.Request{}, nostr.Event{}, err
	}
	lane, ok := card.RequestLane()
	if !ok {
		return join.Request{}, nostr.Event{}, join.ErrNoJoinLane
	}
	if c.cfg.Pool == nil {
		return join.Request{}, nostr.Event{}, ErrNoPool
	}
	signer, ok := c.accountSigner(account)
	if !ok {
		return join.Request{}, nostr.Event{}, ErrNoAccount
	}
	if at == 0 {
		at = c.Now()
	}
	if at < 0 {
		return join.Request{}, nostr.Event{}, fmt.Errorf("%w: negative timestamp", join.ErrRequest)
	}
	requestID := opts.RequestID
	if requestID == ([32]byte{}) {
		var err error
		requestID, err = join.NewRequestID()
		if err != nil {
			return join.Request{}, nostr.Event{}, err
		}
	}
	expires := opts.ExpiresAt
	if expires == 0 {
		expires = at + join.RecommendedRequestLifetime
	}
	req := join.Request{
		CommunityID: card.CommunityID,
		Applicant:   account,
		RequestID:   requestID,
		Op:          join.OpRequest,
		ExpiresAt:   expires,
		DisplayName: opts.DisplayName,
		Note:        opts.Note,
		RelayHints:  append([]string(nil), opts.RelayHints...),
		At:          at,
	}
	rumor, err := join.RequestRumor(req, at)
	if err != nil {
		return join.Request{}, nostr.Event{}, err
	}
	req.RumorID = rumor.ID
	wrap, err := join.WrapRequest(ctx, req, signer, lane.Inbox, opts.WrapExpiration, at)
	if err != nil {
		return join.Request{}, nostr.Event{}, err
	}
	if err := c.publishEventToAll(ctx, lane.InboxRelays, wrap); err != nil {
		return req, wrap, err
	}
	return req, wrap, nil
}

// WithdrawJoinRequest sends the applicant's terminal withdrawal tombstone for
// (account, requestID) to the Join Inbox advertised by card.
func (c *Client) WithdrawJoinRequest(ctx context.Context, account nostr.PubKey, card join.PublicCard, requestID [32]byte, expiration nostr.Timestamp, at wire.Millis) (join.Request, nostr.Event, error) {
	if err := card.Validate(); err != nil {
		return join.Request{}, nostr.Event{}, err
	}
	lane, ok := card.RequestLane()
	if !ok {
		return join.Request{}, nostr.Event{}, join.ErrNoJoinLane
	}
	if c.cfg.Pool == nil {
		return join.Request{}, nostr.Event{}, ErrNoPool
	}
	signer, ok := c.accountSigner(account)
	if !ok {
		return join.Request{}, nostr.Event{}, ErrNoAccount
	}
	if at == 0 {
		at = c.Now()
	}
	if at < 0 {
		return join.Request{}, nostr.Event{}, fmt.Errorf("%w: negative timestamp", join.ErrRequest)
	}
	req := join.Request{
		CommunityID: card.CommunityID,
		Applicant:   account,
		RequestID:   requestID,
		Op:          join.OpWithdraw,
		At:          at,
	}
	rumor, err := join.RequestRumor(req, at)
	if err != nil {
		return join.Request{}, nostr.Event{}, err
	}
	req.RumorID = rumor.ID
	wrap, err := join.WrapRequest(ctx, req, signer, lane.Inbox, expiration, at)
	if err != nil {
		return join.Request{}, nostr.Event{}, err
	}
	if err := c.publishEventToAll(ctx, lane.InboxRelays, wrap); err != nil {
		return req, wrap, err
	}
	return req, wrap, nil
}

// ApproveJoinRequest publishes an approved Join Decision and, after it lands,
// delivers a CORD-05 §6 Direct Invite to the applicant. It refuses banned,
// withdrawn, or expired requests and re-checks the Banlist before publishing
// and again before delivery (CORD-09 §6).
func (s *Session) ApproveJoinRequest(ctx context.Context, card join.PublicCard, req join.Request, opts JoinDecisionOptions, at wire.Millis) (join.Decision, nostr.Event, error) {
	return s.decideJoinRequest(ctx, card, req, join.DecisionApproved, opts, at)
}

// DeclineJoinRequest publishes a declined Join Decision. A decline is a
// recorded review opinion; an approved Decision still dominates it.
func (s *Session) DeclineJoinRequest(ctx context.Context, card join.PublicCard, req join.Request, opts JoinDecisionOptions, at wire.Millis) (join.Decision, nostr.Event, error) {
	return s.decideJoinRequest(ctx, card, req, join.DecisionDeclined, opts, at)
}

func (s *Session) decideJoinRequest(ctx context.Context, card join.PublicCard, req join.Request, decision string, opts JoinDecisionOptions, at wire.Millis) (join.Decision, nostr.Event, error) {
	if decision != join.DecisionApproved && decision != join.DecisionDeclined {
		return join.Decision{}, nostr.Event{}, fmt.Errorf("%w: invalid decision", join.ErrDecision)
	}
	if !s.canReviewJoinRequests() {
		return join.Decision{}, nostr.Event{}, ErrNotStaff
	}
	if s.client.cfg.Pool == nil {
		return join.Decision{}, nostr.Event{}, ErrNoPool
	}
	keys, lane, err := s.staffJoinLane(card)
	if err != nil {
		return join.Decision{}, nostr.Event{}, err
	}
	if req.CommunityID != s.communityID {
		return join.Decision{}, nostr.Event{}, fmt.Errorf("%w: request is for another community", join.ErrRequest)
	}
	now := s.client.Now()
	view, err := s.fetchJoinInbox(ctx, card, keys, lane, 0, nostr.SubscriptionOptions{}, now)
	if err != nil {
		return join.Decision{}, nostr.Event{}, err
	}
	key := join.RequestKey{Applicant: req.Applicant, RequestID: req.RequestID}
	var current *join.RequestView
	for i := range view.Requests {
		if join.RequestKeyOf(view.Requests[i].Request) == key {
			current = &view.Requests[i]
			break
		}
	}
	if current == nil {
		return join.Decision{}, nostr.Event{}, ErrJoinRequestNotFound
	}
	switch current.Outcome {
	case join.OutcomeBanned:
		return join.Decision{}, nostr.Event{}, ErrJoinRequestBanned
	case join.OutcomeWithdrawn, join.OutcomeExpired:
		return join.Decision{}, nostr.Event{}, ErrJoinRequestClosed
	}
	if at == 0 {
		at = now
	}
	if at < 0 {
		return join.Decision{}, nostr.Event{}, fmt.Errorf("%w: negative timestamp", join.ErrDecision)
	}
	canonical := current.Request
	dec := join.Decision{
		CommunityID:      s.communityID,
		RequestID:        canonical.RequestID,
		Applicant:        canonical.Applicant,
		Actor:            s.account,
		Decision:         decision,
		Reason:           opts.Reason,
		RootEpoch:        s.currentRootEpoch(),
		RequestExpiresAt: canonical.ExpiresAt,
		At:               at,
	}
	signer, err := s.authorKeyer()
	if err != nil {
		return join.Decision{}, nostr.Event{}, err
	}
	rumor, err := join.DecisionRumor(dec, at)
	if err != nil {
		return join.Decision{}, nostr.Event{}, err
	}
	dec.RumorID = rumor.ID
	wrap, err := join.WrapDecision(ctx, dec, signer, lane.Inbox, opts.WrapExpiration, at)
	if err != nil {
		return join.Decision{}, nostr.Event{}, err
	}
	// Re-check the Banlist immediately before publishing; approval for a
	// banned applicant is void.
	if s.isBanned(canonical.Applicant) {
		return join.Decision{}, nostr.Event{}, ErrJoinRequestBanned
	}
	if err := s.client.publishEventToAll(ctx, lane.InboxRelays, wrap); err != nil {
		return dec, wrap, err
	}
	if decision != join.DecisionApproved {
		return dec, wrap, nil
	}
	// A ban or expiry racing the approval suppresses the Direct Invite send
	// (CORD-09 §6). The Decision remains published audit data.
	now = s.client.Now()
	if s.isBanned(canonical.Applicant) || now > canonical.ExpiresAt {
		return dec, wrap, ErrJoinInviteSuppressed
	}
	inviteOpts := opts.Invite
	inviteOpts.RelayHints = mergeRelays(inviteOpts.RelayHints, canonical.RelayHints)
	if err := s.SendDirectInvite(ctx, canonical.Applicant, inviteOpts, at); err != nil {
		return dec, wrap, err
	}
	return dec, wrap, nil
}

// ResendJoinInvite re-sends the CORD-05 Direct Invite for an approved,
// still-live, unbanned request after a fresh Inbox read (CORD-09 §6). Duplicate
// Direct Invites are harmless and the applicant deduplicates by community_id.
func (s *Session) ResendJoinInvite(ctx context.Context, card join.PublicCard, applicant nostr.PubKey, requestID [32]byte, opts InviteOptions, at wire.Millis) error {
	if !s.canReviewJoinRequests() {
		return ErrNotStaff
	}
	if s.client.cfg.Pool == nil {
		return ErrNoPool
	}
	keys, lane, err := s.staffJoinLane(card)
	if err != nil {
		return err
	}
	now := s.client.Now()
	view, err := s.fetchJoinInbox(ctx, card, keys, lane, 0, nostr.SubscriptionOptions{}, now)
	if err != nil {
		return err
	}
	key := join.RequestKey{Applicant: applicant, RequestID: requestID}
	var current *join.RequestView
	for i := range view.Requests {
		if join.RequestKeyOf(view.Requests[i].Request) == key {
			current = &view.Requests[i]
			break
		}
	}
	if current == nil {
		return ErrJoinRequestNotFound
	}
	switch current.Outcome {
	case join.OutcomeBanned:
		return ErrJoinRequestBanned
	case join.OutcomeWithdrawn, join.OutcomeExpired:
		return ErrJoinRequestClosed
	case join.OutcomeApproved:
	default:
		return ErrJoinRequestNotApproved
	}
	if at == 0 {
		at = s.client.Now()
	}
	now = s.client.Now()
	if s.isBanned(applicant) || now > current.Request.ExpiresAt {
		return ErrJoinInviteSuppressed
	}
	opts.RelayHints = mergeRelays(opts.RelayHints, current.Request.RelayHints)
	return s.SendDirectInvite(ctx, applicant, opts, at)
}

// --- internal helpers ---------------------------------------------------

func (s *Session) currentRootEpoch() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.access.RootEpoch
}

func (s *Session) canReviewJoinRequests() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state == nil {
		return false
	}
	return s.state.CanReviewJoinRequests(s.account)
}

func (s *Session) isBanned(pk nostr.PubKey) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state != nil && s.state.Bans.Banned(pk)
}

// staffJoinLane validates card for this Community and verifies its advertised
// inbox is the current-epoch derivation. It returns the derived Inbox keys and
// descriptor needed to open/publish wraps.
func (s *Session) staffJoinLane(card join.PublicCard) (community.PlaneKeys, *join.JoinDescriptor, error) {
	if err := s.VerifyPublicCard(card); err != nil {
		return community.PlaneKeys{}, nil, err
	}
	lane, ok := card.RequestLane()
	if !ok {
		return community.PlaneKeys{}, nil, ErrJoinLaneUnavailable
	}
	keys, err := community.JoinInboxKeys(s.access)
	if err != nil {
		return community.PlaneKeys{}, nil, err
	}
	if keys.Address != lane.Inbox {
		return community.PlaneKeys{}, nil, join.ErrStaleInbox
	}
	return keys, lane, nil
}

func (s *Session) loadJoinCard(ctx context.Context, opts JoinInboxOptions) (join.PublicCard, error) {
	card := opts.Card
	if card.Owner != nostr.ZeroPK || card.CommunityID != ([32]byte{}) {
		if err := s.VerifyPublicCard(card); err != nil {
			return join.PublicCard{}, err
		}
		return card, nil
	}
	relays := mergeRelays(opts.CardRelays, s.relays, s.client.cfg.Relays)
	fetched, _, err := s.client.FetchPublicCard(ctx, s.communityID, relays, opts.SubscriptionOptions)
	if err != nil {
		return join.PublicCard{}, err
	}
	if err := s.VerifyPublicCard(fetched); err != nil {
		return join.PublicCard{}, err
	}
	return fetched, nil
}

func (s *Session) fetchJoinInbox(
	ctx context.Context,
	card join.PublicCard,
	keys community.PlaneKeys,
	lane *join.JoinDescriptor,
	limit int,
	subOpts nostr.SubscriptionOptions,
	now wire.Millis,
) (join.InboxView, error) {
	_ = card
	if s.client.cfg.Pool == nil {
		return join.InboxView{}, ErrNoPool
	}
	if keys.WriteKey == nil {
		return join.InboxView{}, community.ErrNoControlRoot
	}
	inbox := join.NewInbox()
	s.readJoinInboxInto(ctx, inbox, keys, lane, limit, subOpts, now)
	return s.buildJoinInboxView(inbox, now), nil
}

// joinWrapKind returns the outer k tag value of a wrap, if exactly one valid
// CORD-09 kind tag is present.
func joinWrapKind(ev nostr.Event) string {
	value := ""
	for _, tag := range ev.Tags {
		if len(tag) == 2 && tag[0] == "k" {
			if value != "" {
				return ""
			}
			value = tag[1]
		}
	}
	return value
}
