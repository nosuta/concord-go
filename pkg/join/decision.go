package join

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// Decision is one CORD-09 §5 Join Decision: a reviewer-authored coordination
// record delivered to the Join Inbox, not a Control Plane edition.
type Decision struct {
	CommunityID      [32]byte
	RequestID        [32]byte
	Applicant        nostr.PubKey
	Actor            nostr.PubKey
	Decision         string
	Reason           string
	RootEpoch        uint64
	RequestExpiresAt wire.Millis

	// Metadata from the opened rumor, not part of the content JSON.
	At      wire.Millis `json:"-"`
	RumorID nostr.ID    `json:"-"`
}

type decisionJSON struct {
	CommunityID      string `json:"community_id"`
	RequestID        string `json:"request_id"`
	Applicant        string `json:"applicant"`
	Actor            string `json:"actor"`
	Decision         string `json:"decision"`
	Reason           string `json:"reason,omitempty"`
	RootEpoch        uint64 `json:"root_epoch"`
	RequestExpiresAt int64  `json:"request_expires_at"`
}

// Encode validates the structural fields and renders the decision JSON.
func (d Decision) Encode() ([]byte, error) {
	if err := d.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(decisionJSON{
		CommunityID:      hexOf(d.CommunityID),
		RequestID:        hexOf(d.RequestID),
		Applicant:        d.Applicant.Hex(),
		Actor:            d.Actor.Hex(),
		Decision:         d.Decision,
		Reason:           d.Reason,
		RootEpoch:        d.RootEpoch,
		RequestExpiresAt: int64(d.RequestExpiresAt),
	})
}

// Validate checks the structural fields and bounds (excluding the
// rumor-time request_expires_at window, which ValidateAt enforces).
func (d Decision) Validate() error {
	if _, err := parsePubKeyLower(d.Applicant.Hex()); err != nil {
		return fmt.Errorf("%w: applicant: %v", ErrDecision, err)
	}
	if _, err := parsePubKeyLower(d.Actor.Hex()); err != nil {
		return fmt.Errorf("%w: actor: %v", ErrDecision, err)
	}
	if d.Decision != DecisionApproved && d.Decision != DecisionDeclined {
		return fmt.Errorf("%w: decision must be %q or %q", ErrDecision, DecisionApproved, DecisionDeclined)
	}
	if len(d.Reason) > MaxDecisionReason {
		return fmt.Errorf("%w: reason exceeds %d bytes", ErrDecision, MaxDecisionReason)
	}
	if d.RequestExpiresAt <= 0 {
		return fmt.Errorf("%w: request_expires_at is required", ErrDecision)
	}
	return nil
}

// ValidateAt enforces the CORD-09 §5 window: request_expires_at MUST be later
// than the Decision rumor's millisecond time and no more than 30 days after it.
func (d Decision) ValidateAt(at wire.Millis) error {
	if err := d.Validate(); err != nil {
		return err
	}
	if at < 0 {
		return fmt.Errorf("%w: negative rumor time", ErrDecision)
	}
	if d.RequestExpiresAt <= at {
		return fmt.Errorf("%w: request_expires_at must be later than the rumor time", ErrDecision)
	}
	if d.RequestExpiresAt > at+MaxRequestLifetime {
		return fmt.Errorf("%w: request_expires_at exceeds 30 days after the rumor", ErrDecision)
	}
	return nil
}

// ParseDecision parses a bounded Join Decision JSON payload and validates it
// against its rumor time.
func ParseDecision(data []byte, at wire.Millis) (Decision, error) {
	if len(data) > MaxDecisionBytes {
		return Decision{}, fmt.Errorf("%w: %d bytes exceeds %d", ErrDecision, len(data), MaxDecisionBytes)
	}
	var raw decisionJSON
	if err := json.Unmarshal(data, &raw); err != nil {
		return Decision{}, fmt.Errorf("%w: %v", ErrDecision, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return Decision{}, fmt.Errorf("%w: %v", ErrDecision, err)
	}
	if _, ok := fields["root_epoch"]; !ok {
		return Decision{}, fmt.Errorf("%w: root_epoch is required", ErrDecision)
	}
	communityID, err := parseHex32Lower(raw.CommunityID)
	if err != nil {
		return Decision{}, fmt.Errorf("%w: community_id: %v", ErrDecision, err)
	}
	requestID, err := parseHex32Lower(raw.RequestID)
	if err != nil {
		return Decision{}, fmt.Errorf("%w: request_id: %v", ErrDecision, err)
	}
	applicant, err := parsePubKeyLower(raw.Applicant)
	if err != nil {
		return Decision{}, fmt.Errorf("%w: applicant: %v", ErrDecision, err)
	}
	actor, err := parsePubKeyLower(raw.Actor)
	if err != nil {
		return Decision{}, fmt.Errorf("%w: actor: %v", ErrDecision, err)
	}
	out := Decision{
		CommunityID:      communityID,
		RequestID:        requestID,
		Applicant:        applicant,
		Actor:            actor,
		Decision:         raw.Decision,
		Reason:           raw.Reason,
		RootEpoch:        raw.RootEpoch,
		RequestExpiresAt: wire.Millis(raw.RequestExpiresAt),
		At:               at,
	}
	if err := out.ValidateAt(at); err != nil {
		return Decision{}, err
	}
	return out, nil
}

// DecisionRumor builds the unsigned kind-3317 rumor for dec at at.
func DecisionRumor(dec Decision, at wire.Millis) (nostr.Event, error) {
	if err := dec.ValidateAt(at); err != nil {
		return nostr.Event{}, err
	}
	content, err := dec.Encode()
	if err != nil {
		return nostr.Event{}, err
	}
	rumor := nostr.Event{
		Kind:      KindJoinDecision,
		PubKey:    dec.Actor,
		CreatedAt: nostr.Timestamp(at / 1000),
		Content:   string(content),
		Tags:      nostr.Tags{wire.MS(at)},
	}
	rumor.ID = rumor.GetID()
	return rumor, nil
}

// WrapDecision builds the kind-3317 Join Decision rumor and giftwraps it to
// inbox with the reviewer's signer. expiration, when non-zero, adds the outer
// NIP-40 expiration tag (unix seconds).
func WrapDecision(ctx context.Context, dec Decision, signer nostr.Keyer, inbox nostr.PubKey, expiration nostr.Timestamp, at wire.Millis) (nostr.Event, error) {
	if signer == nil {
		return nostr.Event{}, fmt.Errorf("%w: no signer", ErrDecision)
	}
	actor, err := signer.GetPublicKey(ctx)
	if err != nil {
		return nostr.Event{}, err
	}
	if dec.Actor == nostr.ZeroPK {
		dec.Actor = actor
	} else if dec.Actor != actor {
		return nostr.Event{}, fmt.Errorf("%w: actor does not match signer", ErrDecision)
	}
	rumor, err := DecisionRumor(dec, at)
	if err != nil {
		return nostr.Event{}, err
	}
	return wrapRumor(ctx, rumor, signer, inbox, KindJoinDecision, expiration)
}

// OpenDecision opens and verifies a Join Decision wrap addressed to the Join
// Inbox of communityID. It validates the Decision's own fields and time window;
// Roster authority, current epoch and request matching are evaluated by the
// inbox fold and the caller.
func OpenDecision(wrap nostr.Event, inboxSecret nostr.SecretKey, communityID [32]byte, now wire.Millis) (Decision, error) {
	rumor, err := openJoinWrap(wrap, inboxSecret, inboxSecret.Public(), KindJoinDecision, now)
	if err != nil {
		return Decision{}, err
	}
	at, err := rumorAt(rumor)
	if err != nil {
		return Decision{}, fmt.Errorf("%w: %v", ErrDecision, err)
	}
	dec, err := ParseDecision([]byte(rumor.Content), at)
	if err != nil {
		return Decision{}, err
	}
	if dec.Actor != rumor.PubKey {
		return Decision{}, fmt.Errorf("%w: actor does not match seal signer", ErrDecision)
	}
	if dec.CommunityID != communityID {
		return Decision{}, fmt.Errorf("%w: community_id does not match the inbox community", ErrDecision)
	}
	dec.RumorID = rumor.ID
	return dec, nil
}
