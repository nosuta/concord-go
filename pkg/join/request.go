package join

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"

	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
)

// Request is one CORD-09 §3 Join Request or withdrawal rumor payload. Op is
// OpRequest or OpWithdraw; a withdrawal carries only CommunityID,
// Applicant, RequestID, and Op.
type Request struct {
	CommunityID [32]byte
	Applicant   nostr.PubKey
	RequestID   [32]byte
	Op          string
	ExpiresAt   wire.Millis
	DisplayName string
	Note        string
	RelayHints  []string

	// Metadata from the opened rumor, not part of the content JSON.
	At      wire.Millis `json:"-"`
	RumorID nostr.ID    `json:"-"`
}

type requestJSON struct {
	CommunityID string   `json:"community_id"`
	Applicant   string   `json:"applicant"`
	RequestID   string   `json:"request_id"`
	Op          string   `json:"op"`
	ExpiresAt   int64    `json:"expires_at,omitempty"`
	DisplayName string   `json:"display_name,omitempty"`
	Note        string   `json:"note,omitempty"`
	RelayHints  []string `json:"relay_hints,omitempty"`
}

// NewRequestID returns a fresh random 32-byte request identifier.
func NewRequestID() ([32]byte, error) {
	var id [32]byte
	if _, err := rand.Read(id[:]); err != nil {
		return [32]byte{}, err
	}
	return id, nil
}

// Encode validates the structural fields and renders the request JSON.
func (r Request) Encode() ([]byte, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	raw := requestJSON{
		CommunityID: hexOf(r.CommunityID),
		Applicant:   r.Applicant.Hex(),
		RequestID:   hexOf(r.RequestID),
		Op:          r.Op,
	}
	if r.Op == OpRequest {
		raw.ExpiresAt = int64(r.ExpiresAt)
		raw.DisplayName = r.DisplayName
		raw.Note = r.Note
		raw.RelayHints = append([]string(nil), r.RelayHints...)
	}
	return json.Marshal(raw)
}

// Validate checks the structural fields and bounds (excluding the rumor-time
// expiry window, which ValidateAt enforces).
func (r Request) Validate() error {
	if r.Op != OpRequest && r.Op != OpWithdraw {
		return fmt.Errorf("%w: op must be %q or %q", ErrRequest, OpRequest, OpWithdraw)
	}
	if _, err := parsePubKeyLower(r.Applicant.Hex()); err != nil {
		return fmt.Errorf("%w: applicant: %v", ErrRequest, err)
	}
	if r.Op == OpWithdraw {
		if r.ExpiresAt != 0 || r.DisplayName != "" || r.Note != "" || len(r.RelayHints) != 0 {
			return fmt.Errorf("%w: withdrawal must omit request fields", ErrRequest)
		}
		return nil
	}
	if r.ExpiresAt <= 0 {
		return fmt.Errorf("%w: expires_at is required", ErrRequest)
	}
	if len(r.DisplayName) > MaxRequestDisplayName {
		return fmt.Errorf("%w: display_name exceeds %d bytes", ErrRequest, MaxRequestDisplayName)
	}
	if len(r.Note) > MaxRequestNote {
		return fmt.Errorf("%w: note exceeds %d bytes", ErrRequest, MaxRequestNote)
	}
	if len(r.RelayHints) > MaxRequestRelayHints {
		return fmt.Errorf("%w: relay_hints exceeds %d entries", ErrRequest, MaxRequestRelayHints)
	}
	seen := make(map[string]struct{}, len(r.RelayHints))
	for _, hint := range r.RelayHints {
		if !ValidRelayURL(hint) {
			return fmt.Errorf("%w: malformed relay hint", ErrRequest)
		}
		if _, dup := seen[hint]; dup {
			return fmt.Errorf("%w: duplicate relay hint", ErrRequest)
		}
		seen[hint] = struct{}{}
	}
	return nil
}

// ValidateAt enforces the CORD-09 §3 expiry window relative to the rumor time:
// for a request, expires_at MUST be later than at and no more than 30 days
// after it.
func (r Request) ValidateAt(at wire.Millis) error {
	if err := r.Validate(); err != nil {
		return err
	}
	if at < 0 {
		return fmt.Errorf("%w: negative rumor time", ErrRequest)
	}
	if r.Op != OpRequest {
		return nil
	}
	if r.ExpiresAt <= at {
		return fmt.Errorf("%w: expires_at must be later than the rumor time", ErrRequest)
	}
	if r.ExpiresAt > at+MaxRequestLifetime {
		return fmt.Errorf("%w: expires_at exceeds 30 days after the rumor", ErrRequest)
	}
	return nil
}

// ParseRequest parses a bounded Join Request/withdrawal JSON payload and
// validates it against its rumor time.
func ParseRequest(data []byte, at wire.Millis) (Request, error) {
	if len(data) > MaxRequestBytes {
		return Request{}, fmt.Errorf("%w: %d bytes exceeds %d", ErrRequest, len(data), MaxRequestBytes)
	}
	var raw requestJSON
	if err := json.Unmarshal(data, &raw); err != nil {
		return Request{}, fmt.Errorf("%w: %v", ErrRequest, err)
	}
	communityID, err := parseHex32Lower(raw.CommunityID)
	if err != nil {
		return Request{}, fmt.Errorf("%w: community_id: %v", ErrRequest, err)
	}
	applicant, err := parsePubKeyLower(raw.Applicant)
	if err != nil {
		return Request{}, fmt.Errorf("%w: applicant: %v", ErrRequest, err)
	}
	requestID, err := parseHex32Lower(raw.RequestID)
	if err != nil {
		return Request{}, fmt.Errorf("%w: request_id: %v", ErrRequest, err)
	}
	out := Request{
		CommunityID: communityID,
		Applicant:   applicant,
		RequestID:   requestID,
		Op:          raw.Op,
		ExpiresAt:   wire.Millis(raw.ExpiresAt),
		DisplayName: raw.DisplayName,
		Note:        raw.Note,
		RelayHints:  raw.RelayHints,
		At:          at,
	}
	if err := out.ValidateAt(at); err != nil {
		return Request{}, err
	}
	return out, nil
}

// RequestRumor builds the unsigned kind-3316 rumor for req at at. The caller
// seals and wraps it with WrapRequest.
func RequestRumor(req Request, at wire.Millis) (nostr.Event, error) {
	if err := req.ValidateAt(at); err != nil {
		return nostr.Event{}, err
	}
	content, err := req.Encode()
	if err != nil {
		return nostr.Event{}, err
	}
	rumor := nostr.Event{
		Kind:      KindJoinRequest,
		PubKey:    req.Applicant,
		CreatedAt: nostr.Timestamp(at / 1000),
		Content:   string(content),
		Tags:      nostr.Tags{wire.MS(at)},
	}
	rumor.ID = rumor.GetID()
	return rumor, nil
}

// WrapRequest builds the kind-3316 Join Request/withdrawal rumor and giftwraps
// it to inbox with the applicant's signer. expiration, when non-zero, adds the
// outer NIP-40 expiration tag (unix seconds).
func WrapRequest(ctx context.Context, req Request, signer nostr.Keyer, inbox nostr.PubKey, expiration nostr.Timestamp, at wire.Millis) (nostr.Event, error) {
	if signer == nil {
		return nostr.Event{}, fmt.Errorf("%w: no signer", ErrRequest)
	}
	applicant, err := signer.GetPublicKey(ctx)
	if err != nil {
		return nostr.Event{}, err
	}
	if req.Applicant == nostr.ZeroPK {
		req.Applicant = applicant
	} else if req.Applicant != applicant {
		return nostr.Event{}, fmt.Errorf("%w: applicant does not match signer", ErrRequest)
	}
	rumor, err := RequestRumor(req, at)
	if err != nil {
		return nostr.Event{}, err
	}
	return wrapRumor(ctx, rumor, signer, inbox, KindJoinRequest, expiration)
}

// OpenRequest opens and verifies a Join Request/withdrawal wrap addressed to
// the Join Inbox of communityID. inboxSecret is the derived Inbox secret;
// now is the reader's clock for the future-date bound and outer expiration.
func OpenRequest(wrap nostr.Event, inboxSecret nostr.SecretKey, communityID [32]byte, now wire.Millis) (Request, error) {
	rumor, err := openJoinWrap(wrap, inboxSecret, inboxSecret.Public(), KindJoinRequest, now)
	if err != nil {
		return Request{}, err
	}
	at, err := rumorAt(rumor)
	if err != nil {
		return Request{}, fmt.Errorf("%w: %v", ErrRequest, err)
	}
	req, err := ParseRequest([]byte(rumor.Content), at)
	if err != nil {
		return Request{}, err
	}
	if req.Applicant != rumor.PubKey {
		return Request{}, fmt.Errorf("%w: applicant does not match seal signer", ErrRequest)
	}
	if req.CommunityID != communityID {
		return Request{}, fmt.Errorf("%w: community_id does not match the inbox community", ErrRequest)
	}
	req.RumorID = rumor.ID
	return req, nil
}
