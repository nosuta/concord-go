package join

import (
	"sort"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// Practical ceilings for the relay-local review queue (CORD-09 §8: only a
// bounded recent set needs to be kept by a client).
const (
	MaxTrackedRequests    = 1024
	MaxTrackedDecisions   = 4096
	MaxTrackedWithdrawals = 1024
)

// Outcome is the folded status of one Join Request (CORD-09 §5). The string
// values match the wire decision words where they overlap.
type Outcome string

const (
	OutcomePending   Outcome = "pending"
	OutcomeApproved  Outcome = "approved"
	OutcomeDeclined  Outcome = "declined"
	OutcomeExpired   Outcome = "expired"
	OutcomeWithdrawn Outcome = "withdrawn"
	OutcomeBanned    Outcome = "banned"
)

// RequestKey identifies one request independently of conflicting rumors: the
// applicant plus the request's random id.
type RequestKey struct {
	Applicant nostr.PubKey
	RequestID [32]byte
}

// DecisionKey identifies the conflict group for Join Decisions (CORD-09 §5).
type DecisionKey struct {
	Actor     nostr.PubKey
	RequestID [32]byte
	Applicant nostr.PubKey
	RootEpoch uint64
}

// RequestView is one folded Join Request with its outcome and canonical live
// Decisions for display/audit.
type RequestView struct {
	Request   Request
	Outcome   Outcome
	Decisions []Decision
}

// InboxView is the result of folding an Inbox for one reader at one instant.
type InboxView struct {
	Requests []RequestView
	// Audit holds valid Decisions without a matching request: they are audit
	// history only and must never trigger a Direct Invite (CORD-09 §5).
	Audit []Decision
}

type requestRecord struct {
	request Request
}

type withdrawRecord struct {
	at      wire.Millis
	rumorID nostr.ID
}

// Inbox accumulates valid Join Requests, withdrawals, and Decisions opened
// from one Community's Join Inbox. It performs the deterministic dedupe and
// conflict resolution rules of CORD-09 §3 and §5; Roster authority and the
// current Banlist are evaluated at View time so a role change or ban applies
// without grandfathering.
type Inbox struct {
	requests    map[RequestKey]requestRecord
	withdrawals map[RequestKey]withdrawRecord
	decisions   []Decision
	decisionIDs map[nostr.ID]struct{}
}

// NewInbox returns an empty Inbox accumulator.
func NewInbox() *Inbox {
	return &Inbox{
		requests:    map[RequestKey]requestRecord{},
		withdrawals: map[RequestKey]withdrawRecord{},
		decisionIDs: map[nostr.ID]struct{}{},
	}
}

// RequestKeyOf returns the dedupe key for a request or withdrawal.
func RequestKeyOf(req Request) RequestKey {
	return RequestKey{Applicant: req.Applicant, RequestID: req.RequestID}
}

// AddRequest folds one parsed request or withdrawal. It returns true when the
// inbox state changed. A lower rumor id wins among conflicting op "request"
// opens for the same (applicant, request_id); a withdrawal is a terminal
// tombstone regardless of arrival order.
func (i *Inbox) AddRequest(req Request) bool {
	if err := req.Validate(); err != nil {
		return false
	}
	key := RequestKeyOf(req)
	if req.Op == OpWithdraw {
		existing, ok := i.withdrawals[key]
		if ok && !betterID(req.RumorID, existing.rumorID) {
			return false
		}
		i.withdrawals[key] = withdrawRecord{at: req.At, rumorID: req.RumorID}
		i.pruneWithdrawals()
		return true
	}
	existing, ok := i.requests[key]
	if ok && !betterID(req.RumorID, existing.request.RumorID) {
		return false
	}
	i.requests[key] = requestRecord{request: req}
	i.pruneRequests()
	return true
}

// AddDecision folds one parsed Join Decision. Duplicate rumor ids are dropped;
// conflicting rumors for the same DecisionKey are all retained until View so
// the lower id can win display while any valid approved decision still
// dominates the outcome.
func (i *Inbox) AddDecision(dec Decision) bool {
	if err := dec.Validate(); err != nil {
		return false
	}
	if dec.RumorID != (nostr.ID{}) {
		if _, dup := i.decisionIDs[dec.RumorID]; dup {
			return false
		}
		i.decisionIDs[dec.RumorID] = struct{}{}
	}
	i.decisions = append(i.decisions, dec)
	i.pruneDecisions()
	return true
}

// ApplyRequest adds a request or withdrawal and reports whether it changed.
func (i *Inbox) ApplyRequest(req Request) bool { return i.AddRequest(req) }

// ApplyDecision adds a decision and reports whether it changed.
func (i *Inbox) ApplyDecision(dec Decision) bool { return i.AddDecision(dec) }

// View folds the inbox for now and epoch. banned and authorized are evaluated
// at call time; nil callbacks treat nobody as banned and everybody as
// authorized. authorised must return whether an actor may publish Decisions
// (owner or CREATE_INVITE holder on the Roster as it stands).
func (i *Inbox) View(
	now wire.Millis,
	epoch uint64,
	banned func(nostr.PubKey) bool,
	authorized func(nostr.PubKey) bool,
) InboxView {
	var out InboxView
	if i == nil {
		return out
	}
	valid := make([]Decision, 0, len(i.decisions))
	for _, dec := range i.decisions {
		if dec.RootEpoch != epoch {
			continue
		}
		if now > dec.RequestExpiresAt {
			continue
		}
		if authorized != nil && !authorized(dec.Actor) {
			continue
		}
		valid = append(valid, dec)
	}

	byRequest := make(map[RequestKey][]Decision)
	var audit []Decision
	for _, dec := range valid {
		key := RequestKey{Applicant: dec.Applicant, RequestID: dec.RequestID}
		rec, ok := i.requests[key]
		if !ok {
			audit = append(audit, dec)
			continue
		}
		// A client holding the matching request MUST reject a Decision whose
		// request_expires_at differs from the request's expires_at.
		if dec.RequestExpiresAt != rec.request.ExpiresAt {
			continue
		}
		byRequest[key] = append(byRequest[key], dec)
	}

	out.Requests = make([]RequestView, 0, len(i.requests))
	for key, rec := range i.requests {
		req := rec.request
		decisions := byRequest[key]
		outcome := OutcomePending
		switch {
		case banned != nil && banned(req.Applicant):
			outcome = OutcomeBanned
		case i.isWithdrawn(key):
			outcome = OutcomeWithdrawn
		case now > req.ExpiresAt:
			outcome = OutcomeExpired
		default:
			hasDeclined := false
			for _, dec := range decisions {
				switch dec.Decision {
				case DecisionApproved:
					outcome = OutcomeApproved
				case DecisionDeclined:
					hasDeclined = true
				}
				if outcome == OutcomeApproved {
					break
				}
			}
			if outcome != OutcomeApproved && hasDeclined {
				outcome = OutcomeDeclined
			}
		}
		out.Requests = append(out.Requests, RequestView{
			Request:   req,
			Outcome:   outcome,
			Decisions: canonicalDecisions(decisions),
		})
	}
	sort.Slice(out.Requests, func(a, b int) bool {
		ra, rb := out.Requests[a], out.Requests[b]
		if ra.Request.At != rb.Request.At {
			return ra.Request.At > rb.Request.At
		}
		if ra.Request.RumorID != rb.Request.RumorID {
			return idLess(ra.Request.RumorID, rb.Request.RumorID)
		}
		if ra.Request.RequestID != rb.Request.RequestID {
			return hexOf(ra.Request.RequestID) < hexOf(rb.Request.RequestID)
		}
		return ra.Request.Applicant.Hex() < rb.Request.Applicant.Hex()
	})
	out.Audit = canonicalDecisions(audit)
	return out
}

func (i *Inbox) isWithdrawn(key RequestKey) bool {
	_, ok := i.withdrawals[key]
	return ok
}

// canonicalDecisions resolves conflicting Decisions sharing a DecisionKey to
// the lower rumor id (CORD-09 §5), without mixing fields from two rumors.
func canonicalDecisions(decisions []Decision) []Decision {
	if len(decisions) == 0 {
		return nil
	}
	chosen := make(map[DecisionKey]Decision, len(decisions))
	for _, dec := range decisions {
		key := DecisionKey{
			Actor:     dec.Actor,
			RequestID: dec.RequestID,
			Applicant: dec.Applicant,
			RootEpoch: dec.RootEpoch,
		}
		prev, ok := chosen[key]
		if !ok || betterID(dec.RumorID, prev.RumorID) {
			chosen[key] = dec
		}
	}
	out := make([]Decision, 0, len(chosen))
	for _, dec := range chosen {
		out = append(out, dec)
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].Actor != out[b].Actor {
			return out[a].Actor.Hex() < out[b].Actor.Hex()
		}
		if out[a].At != out[b].At {
			return out[a].At > out[b].At
		}
		return idLess(out[a].RumorID, out[b].RumorID)
	})
	return out
}

func idLess(a, b nostr.ID) bool { return a.Hex() < b.Hex() }

// betterID reports whether candidate should replace current under CORD-09's
// lower-rumor-id canonical tiebreak. A zero id is treated as absent.
func betterID(candidate, current nostr.ID) bool {
	if candidate == (nostr.ID{}) {
		return false
	}
	if current == (nostr.ID{}) {
		return true
	}
	return idLess(candidate, current)
}

func (i *Inbox) pruneRequests() {
	for len(i.requests) > MaxTrackedRequests {
		var drop RequestKey
		found := false
		for key, rec := range i.requests {
			if !found {
				drop, found = key, true
				continue
			}
			cur := i.requests[drop]
			if rec.request.At < cur.request.At ||
				(rec.request.At == cur.request.At && idLess(cur.request.RumorID, rec.request.RumorID)) {
				drop = key
			}
		}
		if !found {
			return
		}
		delete(i.requests, drop)
	}
}

func (i *Inbox) pruneWithdrawals() {
	for len(i.withdrawals) > MaxTrackedWithdrawals {
		var drop RequestKey
		found := false
		for key, rec := range i.withdrawals {
			if !found {
				drop, found = key, true
				continue
			}
			cur := i.withdrawals[drop]
			if rec.at < cur.at || (rec.at == cur.at && idLess(cur.rumorID, rec.rumorID)) {
				drop = key
			}
		}
		if !found {
			return
		}
		delete(i.withdrawals, drop)
	}
}

func (i *Inbox) pruneDecisions() {
	for len(i.decisions) > MaxTrackedDecisions {
		oldest := 0
		for j := 1; j < len(i.decisions); j++ {
			a, b := i.decisions[oldest], i.decisions[j]
			if b.At < a.At || (b.At == a.At && idLess(a.RumorID, b.RumorID)) {
				oldest = j
			}
		}
		removed := i.decisions[oldest]
		if removed.RumorID != (nostr.ID{}) {
			delete(i.decisionIDs, removed.RumorID)
		}
		copy(i.decisions[oldest:], i.decisions[oldest+1:])
		i.decisions = i.decisions[:len(i.decisions)-1]
	}
}
