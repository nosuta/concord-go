package join

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/nosuta/concord-go/pkg/community"
	"github.com/nosuta/concord-go/pkg/wire"
	"github.com/nosuta/nostr"
	"github.com/nosuta/nostr/keyer"
)

const testAt wire.Millis = 1_700_000_000_000

func signer(sk nostr.SecretKey) nostr.Keyer {
	return keyer.NewPlainKeySigner(sk)
}

func makeCard(t *testing.T, ownerSk nostr.SecretKey, inbox nostr.PubKey) PublicCard {
	t.Helper()
	var salt [32]byte
	salt[0] = 0x42
	owner := ownerSk.Public()
	card := PublicCard{
		CommunityID: community.CommunityID(owner, salt),
		OwnerSalt:   salt,
		Name:        "Example",
		Description: "A public card",
		Owner:       owner,
		Join: &JoinDescriptor{
			Mode:        OpRequest,
			Inbox:       inbox,
			InboxRelays: []string{"wss://inbox.example"},
		},
	}
	return card
}

func TestPublicCardRoundTripAndValidation(t *testing.T) {
	ctx := context.Background()
	ownerSk := nostr.Generate()
	inboxSk := nostr.Generate()
	card := makeCard(t, ownerSk, inboxSk.Public())
	card.Extra = map[string]json.RawMessage{"future_top": json.RawMessage(`{"x":1}`)}
	card.Join.Extra = map[string]json.RawMessage{"future_join": json.RawMessage(`true`)}

	ev, err := PublicCardEvent(ctx, card, signer(ownerSk), 1234)
	if err != nil {
		t.Fatalf("PublicCardEvent: %v", err)
	}
	if ev.Kind != KindPublicCard || ev.CreatedAt != 1234 {
		t.Fatalf("event kind/time = %d/%d", ev.Kind, ev.CreatedAt)
	}
	if len(ev.Tags) != 1 || ev.Tags[0][0] != "d" || ev.Tags[0][1] != hex.EncodeToString(card.CommunityID[:]) {
		t.Fatalf("event tags = %v", ev.Tags)
	}
	opened, err := OpenPublicCard(ev)
	if err != nil {
		t.Fatalf("OpenPublicCard: %v", err)
	}
	if opened.Owner != ownerSk.Public() || opened.CommunityID != card.CommunityID ||
		opened.Name != card.Name || opened.Description != card.Description {
		t.Fatalf("opened card = %+v", opened)
	}
	if opened.Join == nil || opened.Join.Inbox != inboxSk.Public() ||
		len(opened.Join.InboxRelays) != 1 || opened.Join.InboxRelays[0] != "wss://inbox.example" {
		t.Fatalf("opened join = %+v", opened.Join)
	}
	if string(opened.Extra["future_top"]) != `{"x":1}` {
		t.Fatalf("future top field lost: %s", opened.Extra["future_top"])
	}
	if string(opened.Join.Extra["future_join"]) != `true` {
		t.Fatalf("future join field lost: %s", opened.Join.Extra["future_join"])
	}

	// A card without join is valid and advertises no request lane.
	noJoin := makeCard(t, ownerSk, inboxSk.Public())
	noJoin.Join = nil
	ev2, err := PublicCardEvent(ctx, noJoin, signer(ownerSk), 1234)
	if err != nil {
		t.Fatal(err)
	}
	opened2, err := OpenPublicCard(ev2)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := opened2.RequestLane(); ok {
		t.Fatal("no-join card must not advertise a request lane")
	}

	// Owner proof failure: a different owner cannot certify community_id.
	forged := card
	forged.Owner = nostr.Generate().Public()
	if _, err := forged.Encode(); !errors.Is(err, ErrPublicCard) {
		t.Fatalf("forged owner proof = %v, want ErrPublicCard", err)
	}
	// Tampering with the d tag is rejected.
	bad := ev
	bad.Tags = []nostr.Tag{{"d", hex.EncodeToString(make([]byte, 32))}}
	if err := bad.Sign(ownerSk); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenPublicCard(bad); !errors.Is(err, ErrPublicCard) {
		t.Fatalf("mismatched d = %v, want ErrPublicCard", err)
	}
	// Tampering with the signature is rejected.
	tampered := ev
	tampered.Content += " "
	if _, err := OpenPublicCard(tampered); !errors.Is(err, ErrPublicCard) {
		t.Fatalf("tampered card = %v, want ErrPublicCard", err)
	}
}

func TestPublicCardSanitizesInboxRelays(t *testing.T) {
	ownerSk := nostr.Generate()
	card := makeCard(t, ownerSk, nostr.Generate().Public())
	content := `{"community_id":"` + hexOf(card.CommunityID) + `","owner_salt":"` + hexOf(card.OwnerSalt) +
		`","join":{"mode":"request","inbox":"` + card.Join.Inbox.Hex() +
		`","inbox_relays":["not a url","ws://plain.example","wss://a.example","wss://b.example","wss://c.example","wss://d.example","wss://e.example","wss://f.example"]}}`
	parsed, err := ParsePublicCard([]byte(content), ownerSk.Public())
	if err != nil {
		t.Fatalf("ParsePublicCard: %v", err)
	}
	want := []string{"wss://a.example", "wss://b.example", "wss://c.example", "wss://d.example", "wss://e.example"}
	if len(parsed.Join.InboxRelays) != len(want) {
		t.Fatalf("relays = %v, want %v", parsed.Join.InboxRelays, want)
	}
	for i := range want {
		if parsed.Join.InboxRelays[i] != want[i] {
			t.Fatalf("relays = %v, want %v", parsed.Join.InboxRelays, want)
		}
	}

	// All-invalid relay list makes a request-mode descriptor invalid.
	bad := `{"community_id":"` + hexOf(card.CommunityID) + `","owner_salt":"` + hexOf(card.OwnerSalt) +
		`","join":{"mode":"request","inbox":"` + card.Join.Inbox.Hex() + `","inbox_relays":["ws://x"]}}`
	if _, err := ParsePublicCard([]byte(bad), ownerSk.Public()); !errors.Is(err, ErrPublicCard) {
		t.Fatalf("all-invalid relays = %v, want ErrPublicCard", err)
	}

	// Unknown join.mode is reserved and round-trips without a request lane.
	reserved := `{"community_id":"` + hexOf(card.CommunityID) + `","owner_salt":"` + hexOf(card.OwnerSalt) +
		`","join":{"mode":"future","x":1}}`
	parsed, err = ParsePublicCard([]byte(reserved), ownerSk.Public())
	if err != nil {
		t.Fatalf("reserved mode: %v", err)
	}
	if _, ok := parsed.RequestLane(); ok {
		t.Fatal("reserved mode must not activate request lane")
	}
	encoded, err := parsed.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if string(parsed.Join.Extra["x"]) != `1` {
		t.Fatalf("reserved join fields lost: %s", encoded)
	}
}

func TestRequestWrapRoundTripAndValidation(t *testing.T) {
	ctx := context.Background()
	applicantSk := nostr.Generate()
	inboxSk := nostr.Generate()
	communityID := [32]byte{0x11}
	req := Request{
		CommunityID: communityID,
		Applicant:   applicantSk.Public(),
		RequestID:   [32]byte{0x22},
		Op:          OpRequest,
		ExpiresAt:   testAt + RecommendedRequestLifetime,
		DisplayName: "alice",
		Note:        "Hello!",
		RelayHints:  []string{"wss://hint.example"},
	}
	wrap, err := WrapRequest(ctx, req, signer(applicantSk), inboxSk.Public(), 2_000_000_000, testAt)
	if err != nil {
		t.Fatalf("WrapRequest: %v", err)
	}
	if wrap.Kind != nostr.KindGiftWrap {
		t.Fatalf("wrap kind = %d", wrap.Kind)
	}
	hasK, hasP, hasExp := false, false, false
	for _, tag := range wrap.Tags {
		switch tag[0] {
		case "k":
			hasK = tag[1] == "3316"
		case "p":
			hasP = tag[1] == inboxSk.Public().Hex()
		case "expiration":
			hasExp = tag[1] == "2000000000"
		}
	}
	if !hasK || !hasP || !hasExp {
		t.Fatalf("outer tags = %v", wrap.Tags)
	}
	got, err := OpenRequest(wrap, inboxSk, communityID, testAt)
	if err != nil {
		t.Fatalf("OpenRequest: %v", err)
	}
	if got.Applicant != req.Applicant || got.RequestID != req.RequestID || got.Op != OpRequest ||
		got.ExpiresAt != req.ExpiresAt || got.DisplayName != req.DisplayName ||
		got.Note != req.Note || len(got.RelayHints) != 1 || got.RelayHints[0] != "wss://hint.example" {
		t.Fatalf("opened request = %+v", got)
	}
	if got.At != testAt || got.RumorID == (nostr.ID{}) {
		t.Fatalf("request metadata = %+v", got)
	}
	if _, err := OpenRequest(wrap, nostr.Generate(), communityID, testAt); !errors.Is(err, ErrWrap) {
		t.Fatalf("wrong inbox = %v, want ErrWrap", err)
	}
	if _, err := OpenRequest(wrap, inboxSk, [32]byte{0x99}, testAt); !errors.Is(err, ErrRequest) {
		t.Fatalf("wrong community = %v, want ErrRequest", err)
	}
	// Future-dated rumor is ignored beyond one hour of skew.
	if _, err := OpenRequest(wrap, inboxSk, communityID, testAt-2*60*60*1000); !errors.Is(err, ErrFutureRumor) {
		t.Fatalf("future rumor = %v, want ErrFutureRumor", err)
	}
	// An expired outer wrap is dropped.
	expiredWrap, err := WrapRequest(ctx, req, signer(applicantSk), inboxSk.Public(), nostr.Timestamp(testAt/1000), testAt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenRequest(expiredWrap, inboxSk, communityID, testAt); !errors.Is(err, ErrExpiredWrap) {
		t.Fatalf("expired wrap = %v, want ErrExpiredWrap", err)
	}

	// Withdrawal carries only the identity fields.
	withdraw := Request{
		CommunityID: communityID,
		Applicant:   applicantSk.Public(),
		RequestID:   req.RequestID,
		Op:          OpWithdraw,
	}
	wWrap, err := WrapRequest(ctx, withdraw, signer(applicantSk), inboxSk.Public(), 0, testAt+1000)
	if err != nil {
		t.Fatalf("wrap withdrawal: %v", err)
	}
	gotWithdraw, err := OpenRequest(wWrap, inboxSk, communityID, testAt+1000)
	if err != nil || gotWithdraw.Op != OpWithdraw || gotWithdraw.ExpiresAt != 0 || len(gotWithdraw.RelayHints) != 0 {
		t.Fatalf("opened withdrawal = %+v, err=%v", gotWithdraw, err)
	}

	// Window and field validations.
	if err := (Request{Op: OpRequest, Applicant: req.Applicant, ExpiresAt: testAt}).ValidateAt(testAt); !errors.Is(err, ErrRequest) {
		t.Fatal("expires_at equal to rumor time must fail")
	}
	if err := (Request{Op: OpRequest, Applicant: req.Applicant, ExpiresAt: testAt + MaxRequestLifetime + 1}).ValidateAt(testAt); !errors.Is(err, ErrRequest) {
		t.Fatal("expires_at beyond 30 days must fail")
	}
	if err := (Request{Op: OpRequest, Applicant: req.Applicant, ExpiresAt: testAt + 1000, DisplayName: string(make([]byte, 65))}).Validate(); !errors.Is(err, ErrRequest) {
		t.Fatal("overlong display name must fail")
	}
	if err := (Request{Op: OpRequest, Applicant: req.Applicant, RequestID: [32]byte{1}, ExpiresAt: testAt + 1000, RelayHints: []string{"ws://bad"}}).ValidateAt(testAt); !errors.Is(err, ErrRequest) {
		t.Fatal("malformed relay hint must fail")
	}
	if _, err := ParseRequest([]byte(`{"op":"other"}`), testAt); !errors.Is(err, ErrRequest) {
		t.Fatal("unknown op must fail")
	}
	oversized := make([]byte, MaxRequestBytes+1)
	if _, err := ParseRequest(oversized, testAt); !errors.Is(err, ErrRequest) {
		t.Fatal("oversized request must fail")
	}
	if _, err := OpenRequest(wrap, inboxSk, communityID, testAt); err != nil {
		t.Fatalf("repeat open: %v", err)
	}
}

func TestDecisionWrapRoundTripAndValidation(t *testing.T) {
	ctx := context.Background()
	actorSk := nostr.Generate()
	inboxSk := nostr.Generate()
	communityID := [32]byte{0x33}
	dec := Decision{
		CommunityID:      communityID,
		RequestID:        [32]byte{0x44},
		Applicant:        nostr.Generate().Public(),
		Actor:            actorSk.Public(),
		Decision:         DecisionApproved,
		Reason:           "Welcome!",
		RootEpoch:        2,
		RequestExpiresAt: testAt + RecommendedRequestLifetime,
	}
	wrap, err := WrapDecision(ctx, dec, signer(actorSk), inboxSk.Public(), 0, testAt)
	if err != nil {
		t.Fatalf("WrapDecision: %v", err)
	}
	hasK := false
	for _, tag := range wrap.Tags {
		if tag[0] == "k" && tag[1] == "3317" {
			hasK = true
		}
		if tag[0] == "expiration" {
			t.Fatal("zero expiration must be omitted")
		}
	}
	if !hasK {
		t.Fatalf("decision wrap missing k=3317: %v", wrap.Tags)
	}
	got, err := OpenDecision(wrap, inboxSk, communityID, testAt)
	if err != nil {
		t.Fatalf("OpenDecision: %v", err)
	}
	if got.Actor != dec.Actor || got.Applicant != dec.Applicant || got.RequestID != dec.RequestID ||
		got.Decision != DecisionApproved || got.Reason != dec.Reason || got.RootEpoch != 2 ||
		got.RequestExpiresAt != dec.RequestExpiresAt || got.RumorID == (nostr.ID{}) {
		t.Fatalf("opened decision = %+v", got)
	}
	if _, err := OpenDecision(wrap, inboxSk, [32]byte{0x55}, testAt); !errors.Is(err, ErrDecision) {
		t.Fatalf("wrong community = %v, want ErrDecision", err)
	}
	if err := dec.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (Decision{
		CommunityID: communityID, RequestID: dec.RequestID, Applicant: dec.Applicant,
		Actor: dec.Actor, Decision: DecisionDeclined, RequestExpiresAt: testAt,
	}).ValidateAt(testAt); !errors.Is(err, ErrDecision) {
		t.Fatal("request_expires_at equal to rumor time must fail")
	}
	if err := (Decision{
		CommunityID: communityID, RequestID: dec.RequestID, Applicant: dec.Applicant,
		Actor: dec.Actor, Decision: DecisionDeclined, RequestExpiresAt: testAt + MaxRequestLifetime + 1,
	}).ValidateAt(testAt); !errors.Is(err, ErrDecision) {
		t.Fatal("request_expires_at beyond 30 days must fail")
	}
	if err := (Decision{
		CommunityID: communityID, RequestID: dec.RequestID, Applicant: dec.Applicant,
		Actor: dec.Actor, Decision: "maybe", RequestExpiresAt: testAt + 1000,
	}).ValidateAt(testAt); !errors.Is(err, ErrDecision) {
		t.Fatal("invalid decision word must fail")
	}
	if err := (Decision{
		CommunityID: communityID, RequestID: dec.RequestID, Applicant: dec.Applicant,
		Actor: dec.Actor, Decision: DecisionDeclined, Reason: string(make([]byte, 257)),
		RequestExpiresAt: testAt + 1000,
	}).Validate(); !errors.Is(err, ErrDecision) {
		t.Fatal("overlong reason must fail")
	}
	oversized := make([]byte, MaxDecisionBytes+1)
	if _, err := ParseDecision(oversized, testAt); !errors.Is(err, ErrDecision) {
		t.Fatal("oversized decision must fail")
	}
	noEpoch := `{"community_id":"` + hexOf(communityID) + `","request_id":"` + hexOf(dec.RequestID) +
		`","applicant":"` + dec.Applicant.Hex() + `","actor":"` + dec.Actor.Hex() +
		`","decision":"approved","request_expires_at":` + fmt.Sprint(int64(dec.RequestExpiresAt)) + `}`
	if _, err := ParseDecision([]byte(noEpoch), testAt); !errors.Is(err, ErrDecision) {
		t.Fatal("missing root_epoch must fail")
	}
}

func requestWithID(t *testing.T, applicant nostr.PubKey, requestID [32]byte, note string, at wire.Millis) Request {
	t.Helper()
	req := Request{
		CommunityID: [32]byte{0x01},
		Applicant:   applicant,
		RequestID:   requestID,
		Op:          OpRequest,
		ExpiresAt:   at + RecommendedRequestLifetime,
		Note:        note,
		At:          at,
	}
	rumor, err := RequestRumor(req, at)
	if err != nil {
		t.Fatal(err)
	}
	req.RumorID = rumor.ID
	return req
}

func decisionWithID(t *testing.T, actor nostr.PubKey, req Request, decision string, at wire.Millis) Decision {
	t.Helper()
	dec := Decision{
		CommunityID:      req.CommunityID,
		RequestID:        req.RequestID,
		Applicant:        req.Applicant,
		Actor:            actor,
		Decision:         decision,
		RootEpoch:        3,
		RequestExpiresAt: req.ExpiresAt,
		At:               at,
	}
	rumor, err := DecisionRumor(dec, at)
	if err != nil {
		t.Fatal(err)
	}
	dec.RumorID = rumor.ID
	return dec
}

func TestInboxOutcomePrecedence(t *testing.T) {
	applicant := nostr.Generate().Public()
	bannedApplicant := nostr.Generate().Public()
	reviewer := nostr.Generate().Public()
	allowAll := func(nostr.PubKey) bool { return true }
	now := testAt + 1000

	// pending
	pending := requestWithID(t, applicant, [32]byte{1}, "pending", testAt)
	// withdrawn, added in reverse order (withdrawal before request)
	withdrawn := requestWithID(t, applicant, [32]byte{2}, "withdrawn", testAt)
	withdrawRumor, err := RequestRumor(Request{
		CommunityID: withdrawn.CommunityID, Applicant: applicant, RequestID: withdrawn.RequestID,
		Op: OpWithdraw, At: testAt + 500,
	}, testAt+500)
	if err != nil {
		t.Fatal(err)
	}
	withdraw := Request{
		CommunityID: withdrawn.CommunityID, Applicant: applicant, RequestID: withdrawn.RequestID,
		Op: OpWithdraw, At: testAt + 500, RumorID: withdrawRumor.ID,
	}
	// expired
	expired := requestWithID(t, applicant, [32]byte{3}, "expired", testAt-RecommendedRequestLifetime-10)
	expired.ExpiresAt = testAt - 10
	// approved dominates declined
	approved := requestWithID(t, applicant, [32]byte{4}, "approved", testAt)
	declined := requestWithID(t, applicant, [32]byte{5}, "declined", testAt)
	// banned dominates approved and withdrawn
	banned := requestWithID(t, bannedApplicant, [32]byte{6}, "banned", testAt)
	// decision for unknown request is audit only
	auditReq := requestWithID(t, applicant, [32]byte{7}, "audit", testAt)
	auditDec := decisionWithID(t, reviewer, auditReq, DecisionApproved, testAt+100)

	inbox := NewInbox()
	inbox.AddRequest(pending)
	inbox.AddRequest(withdraw)
	inbox.AddRequest(withdrawn)
	inbox.AddRequest(expired)
	inbox.AddRequest(approved)
	inbox.AddDecision(decisionWithID(t, reviewer, approved, DecisionDeclined, testAt+100))
	inbox.AddDecision(decisionWithID(t, reviewer, approved, DecisionApproved, testAt+200))
	inbox.AddRequest(declined)
	inbox.AddDecision(decisionWithID(t, reviewer, declined, DecisionDeclined, testAt+100))
	inbox.AddRequest(banned)
	inbox.AddDecision(decisionWithID(t, reviewer, banned, DecisionApproved, testAt+100))
	// Withdraw the banned request too; banned still dominates.
	bWRumor, _ := RequestRumor(Request{
		CommunityID: banned.CommunityID, Applicant: applicant, RequestID: banned.RequestID,
		Op: OpWithdraw, At: testAt + 50,
	}, testAt+50)
	inbox.AddRequest(Request{
		CommunityID: banned.CommunityID, Applicant: applicant, RequestID: banned.RequestID,
		Op: OpWithdraw, At: testAt + 50, RumorID: bWRumor.ID,
	})
	inbox.AddDecision(auditDec)

	view := inbox.View(now, 3, func(pk nostr.PubKey) bool { return pk == bannedApplicant }, allowAll)
	got := map[[32]byte]Outcome{}
	for _, rv := range view.Requests {
		got[rv.Request.RequestID] = rv.Outcome
	}
	want := map[[32]byte]Outcome{
		{1}: OutcomePending,
		{2}: OutcomeWithdrawn,
		{3}: OutcomeExpired,
		{4}: OutcomeApproved,
		{5}: OutcomeDeclined,
		{6}: OutcomeBanned,
	}
	for id, outcome := range want {
		if got[id] != outcome {
			t.Errorf("request %x outcome = %q, want %q", id, got[id], outcome)
		}
	}
	if len(view.Audit) != 1 || view.Audit[0].RumorID != auditDec.RumorID {
		t.Fatalf("audit decisions = %+v", view.Audit)
	}

	// Authorization is evaluated at view time: rejecting the reviewer drops
	// all decisions, leaving the live requests pending/declined-free.
	view = inbox.View(now, 3, func(pk nostr.PubKey) bool { return pk == bannedApplicant }, func(nostr.PubKey) bool { return false })
	for _, rv := range view.Requests {
		if rv.Request.RequestID == [32]byte{4} && rv.Outcome != OutcomePending {
			t.Fatalf("unauthorized decision counted: %+v", rv)
		}
		if len(rv.Decisions) != 0 {
			t.Fatalf("unauthorized decision displayed: %+v", rv)
		}
	}
}

func TestInboxConflictResolution(t *testing.T) {
	applicant := nostr.Generate().Public()
	reviewer := nostr.Generate().Public()
	requestID := [32]byte{9}
	now := testAt + 1000

	// Two conflicting opens for the same (applicant, request_id): lower rumor
	// id is canonical and fields are never mixed.
	a := requestWithID(t, applicant, requestID, "from-a", testAt)
	b := requestWithID(t, applicant, requestID, "from-b", testAt+1)
	low, high := a, b
	if b.RumorID.Hex() < a.RumorID.Hex() {
		low, high = b, a
	}
	inbox := NewInbox()
	inbox.AddRequest(high)
	inbox.AddRequest(low)
	// Duplicate same rumor id is dropped.
	if inbox.AddRequest(low) {
		t.Fatal("duplicate request must be ignored")
	}

	// Conflicting decisions for one actor tuple: lower id is canonical for
	// display, but a valid approved decision still dominates the outcome.
	declined := decisionWithID(t, reviewer, low, DecisionDeclined, testAt+100)
	approved := decisionWithID(t, reviewer, low, DecisionApproved, testAt+200)
	canonical := declined
	if approved.RumorID.Hex() < declined.RumorID.Hex() {
		canonical = approved
	}
	inbox.AddDecision(declined)
	inbox.AddDecision(approved)

	view := inbox.View(now, 3, nil, nil)
	if len(view.Requests) != 1 {
		t.Fatalf("requests = %d", len(view.Requests))
	}
	rv := view.Requests[0]
	if rv.Request.Note != low.Note || rv.Request.RumorID != low.RumorID {
		t.Fatalf("canonical request = %+v, want note %q", rv.Request, low.Note)
	}
	if rv.Outcome != OutcomeApproved {
		t.Fatalf("outcome = %q, want approved", rv.Outcome)
	}
	if len(rv.Decisions) != 1 || rv.Decisions[0].RumorID != canonical.RumorID {
		t.Fatalf("canonical decision = %+v, want %s", rv.Decisions, canonical.RumorID.Hex())
	}

	// A decision with mismatched request_expires_at is rejected when the
	// matching request is held.
	mismatch := decisionWithID(t, reviewer, low, DecisionApproved, testAt+300)
	mismatch.RequestExpiresAt += 1000
	mismatchRumor, err := DecisionRumor(mismatch, mismatch.At)
	if err != nil {
		t.Fatal(err)
	}
	mismatch.RumorID = mismatchRumor.ID
	inbox2 := NewInbox()
	inbox2.AddRequest(low)
	inbox2.AddDecision(mismatch)
	view = inbox2.View(now, 3, nil, nil)
	if view.Requests[0].Outcome != OutcomePending || len(view.Requests[0].Decisions) != 0 {
		t.Fatalf("mismatched decision counted: %+v", view.Requests[0])
	}

	// Old epoch decisions are inert.
	oldEpoch := decisionWithID(t, reviewer, low, DecisionApproved, testAt+100)
	oldEpoch.RootEpoch = 2
	oldRumor, _ := DecisionRumor(oldEpoch, oldEpoch.At)
	oldEpoch.RumorID = oldRumor.ID
	inbox3 := NewInbox()
	inbox3.AddRequest(low)
	inbox3.AddDecision(oldEpoch)
	view = inbox3.View(now, 3, nil, nil)
	if view.Requests[0].Outcome != OutcomePending || len(view.Audit) != 0 {
		t.Fatalf("old epoch decision counted: %+v", view)
	}
	// Decision past request_expires_at is dropped.
	inbox4 := NewInbox()
	inbox4.AddRequest(low)
	inbox4.AddDecision(decisionWithID(t, reviewer, low, DecisionApproved, testAt+100))
	view = inbox4.View(low.ExpiresAt+1, 3, nil, nil)
	if view.Requests[0].Outcome != OutcomeExpired || len(view.Requests[0].Decisions) != 0 {
		t.Fatalf("expired request/decision = %+v", view.Requests[0])
	}
}
