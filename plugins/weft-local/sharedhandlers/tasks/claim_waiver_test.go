package tasks

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type recordingClaimAuthorshipPolicy struct {
	result   ClaimAuthorshipResult
	err      error
	calls    int
	claimant string
	waiver   ClaimWaiver
}

func (p *recordingClaimAuthorshipPolicy) CheckClaimAuthorship(_ context.Context, _ *Task, claimant string, waiver ClaimWaiver) (ClaimAuthorshipResult, error) {
	p.calls++
	p.claimant = claimant
	p.waiver = waiver
	return p.result, p.err
}

type failingStatusAudit struct {
	recordingAudit
	err error
}

func (a *failingStatusAudit) RecordStatus(ctx context.Context, taskID string, from Status, to Status, by string, reason string) error {
	_ = a.recordingAudit.RecordStatus(ctx, taskID, from, to, by, reason)
	return a.err
}

func allowedAuthorship(outcome, reason string) ClaimAuthorshipResult {
	return ClaimAuthorshipResult{Allow: true, Outcome: outcome, Reason: reason}
}

func assertTaskUnchangedAfterClaimRefusal(t *testing.T, store *fakeStore, before Task) {
	t.Helper()
	after, err := store.GetTask(context.Background(), before.ID)
	if err != nil {
		t.Fatalf("GetTask after refusal: %v", err)
	}
	if after.Status != before.Status || after.ClaimedBy != before.ClaimedBy || after.AssignedTo != before.AssignedTo || after.ClaimedAt != before.ClaimedAt {
		t.Fatalf("refused claim mutated task: before=%+v after=%+v", before, *after)
	}
}

func TestClaim_WaiverReachesAuthorshipPolicyVerbatim(t *testing.T) {
	store := newFakeStore()
	seedTodo(store, "t1")
	policy := &recordingClaimAuthorshipPolicy{result: allowedAuthorship(ClaimAuthorshipOutcomeMatch, "matched")}
	h := buildHandler(store, nullAuthorizer{}, &recordingAudit{})
	h.ClaimAuthorship = policy
	want := ClaimWaiver{Actor: "  release-manager  ", Reason: "  author unavailable  "}

	if _, err := h.Claim(context.Background(), "t1", Actor{AgentID: "agentA"}, WithClaimWaiver(want)); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if policy.calls != 1 || policy.waiver != want {
		t.Fatalf("authorship policy got calls=%d waiver=%+v, want calls=1 waiver=%+v", policy.calls, policy.waiver, want)
	}
}

func TestClaim_WaiverActorWithoutReasonRefused(t *testing.T) {
	testHalfWaiverRefusal(t, ClaimWaiver{Actor: "release-manager"})
}

func TestClaim_WaiverReasonWithoutActorRefused(t *testing.T) {
	testHalfWaiverRefusal(t, ClaimWaiver{Reason: "author unavailable"})
}

func testHalfWaiverRefusal(t *testing.T, waiver ClaimWaiver) {
	t.Helper()
	store := newFakeStore()
	before := seedTodo(store, "t1")
	policy := &recordingClaimAuthorshipPolicy{result: allowedAuthorship(ClaimAuthorshipOutcomeMatch, "matched")}
	h := buildHandler(store, nullAuthorizer{}, &recordingAudit{})
	h.ClaimAuthorship = policy

	_, err := h.Claim(context.Background(), "t1", Actor{AgentID: "design-author"}, WithClaimWaiver(waiver))
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
	for _, field := range []string{"design_cleared_by", "design_cleared_reason"} {
		if !strings.Contains(err.Error(), field) {
			t.Errorf("error %q does not name %s", err, field)
		}
	}
	if policy.calls != 0 {
		t.Fatalf("authorship hook called %d times; half-waiver must be refused before the MATCH short-circuit", policy.calls)
	}
	assertTaskUnchangedAfterClaimRefusal(t, store, before)
}

func TestClaim_HalfWaiverRefusedEvenWhenClaimantIsDesignAuthor(t *testing.T) {
	// The policy would return MATCH for this claimant. The handler must reject
	// the incomplete action intent before that contract branch can admit it.
	testHalfWaiverRefusal(t, ClaimWaiver{Actor: "design-author"})
}

func TestClaim_WaivedWithoutAuditRefusedBeforeMutation(t *testing.T) {
	store := newFakeStore()
	before := seedTodo(store, "t1")
	policy := &recordingClaimAuthorshipPolicy{result: allowedAuthorship(ClaimAuthorshipOutcomeWaived, "audited handoff")}
	h := buildHandler(store, nullAuthorizer{}, nil)
	h.ClaimAuthorship = policy

	_, err := h.Claim(context.Background(), "t1", Actor{AgentID: "agentB"}, WithClaimWaiver(ClaimWaiver{
		Actor: "release-manager", Reason: "author unavailable",
	}))
	if err == nil || !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "audit sink") {
		t.Fatalf("expected ErrInvalid naming missing audit sink, got %v", err)
	}
	assertTaskUnchangedAfterClaimRefusal(t, store, before)
}

func TestClaim_WaivedStatusAuditFailureReportsAppliedClaim(t *testing.T) {
	store := newFakeStore()
	seedTodo(store, "t1")
	policy := &recordingClaimAuthorshipPolicy{result: allowedAuthorship(ClaimAuthorshipOutcomeWaived, "audited handoff")}
	audit := &failingStatusAudit{err: errors.New("audit unavailable")}
	h := buildHandler(store, nullAuthorizer{}, audit)
	h.ClaimAuthorship = policy

	_, err := h.Claim(context.Background(), "t1", Actor{AgentID: "agentB"}, WithClaimWaiver(ClaimWaiver{
		Actor: "release-manager", Reason: "author unavailable",
	}))
	if err == nil || !strings.Contains(err.Error(), "claim was applied") || !strings.Contains(err.Error(), "audit row was not") {
		t.Fatalf("expected hard partial-application error, got %v", err)
	}
	after, getErr := store.GetTask(context.Background(), "t1")
	if getErr != nil {
		t.Fatalf("GetTask: %v", getErr)
	}
	if after.Status != StatusClaimed || after.ClaimedBy != "agentB" {
		t.Fatalf("claim should have been applied before audit failure: %+v", *after)
	}
}

func TestClaim_NonWaivedStatusAuditFailureRemainsBestEffort(t *testing.T) {
	store := newFakeStore()
	seedTodo(store, "t1")
	policy := &recordingClaimAuthorshipPolicy{result: allowedAuthorship(ClaimAuthorshipOutcomeMatch, "matched")}
	audit := &failingStatusAudit{err: errors.New("audit unavailable")}
	h := buildHandler(store, nullAuthorizer{}, audit)
	h.ClaimAuthorship = policy

	res, err := h.Claim(context.Background(), "t1", Actor{AgentID: "agentA"})
	if err != nil {
		t.Fatalf("ordinary claim must retain best-effort audit behavior: %v", err)
	}
	if res.Task.Status != StatusClaimed {
		t.Fatalf("status=%q, want claimed", res.Task.Status)
	}
}

func TestClaim_WaivedAuditReasonNamesHandoffActorAndReason(t *testing.T) {
	store := newFakeStore()
	seedTodo(store, "t1")
	policy := &recordingClaimAuthorshipPolicy{result: allowedAuthorship(ClaimAuthorshipOutcomeWaived, "audited handoff")}
	audit := &recordingAudit{}
	h := buildHandler(store, nullAuthorizer{}, audit)
	h.ClaimAuthorship = policy

	res, err := h.Claim(context.Background(), "t1", Actor{AgentID: "agentB"}, WithClaimWaiver(ClaimWaiver{
		Actor: "release-manager", Reason: "author unavailable",
	}))
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if res.Authorship == nil || res.Authorship.Outcome != ClaimAuthorshipOutcomeWaived {
		t.Fatalf("authorship summary=%+v, want WAIVED", res.Authorship)
	}
	if len(audit.statusReasons) != 1 || !strings.Contains(audit.statusReasons[0], "release-manager") || !strings.Contains(audit.statusReasons[0], "author unavailable") {
		t.Fatalf("waived audit reason does not name handoff actor and reason: %v", audit.statusReasons)
	}
}

func TestClaim_MatchWithSuppliedWaiverRecordsOrdinaryReason(t *testing.T) {
	store := newFakeStore()
	seedTodo(store, "t1")
	policy := &recordingClaimAuthorshipPolicy{result: allowedAuthorship(ClaimAuthorshipOutcomeMatch, "matched")}
	audit := &recordingAudit{}
	h := buildHandler(store, nullAuthorizer{}, audit)
	h.ClaimAuthorship = policy

	res, err := h.Claim(context.Background(), "t1", Actor{AgentID: "design-author"}, WithClaimWaiver(ClaimWaiver{
		Actor: "release-manager", Reason: "unused handoff",
	}))
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if res.Authorship == nil || res.Authorship.Outcome != "MATCH" || res.Authorship.Reason != "matched" {
		t.Fatalf("MATCH summary=%+v, want evaluated outcome and reason", res.Authorship)
	}
	if len(audit.statusReasons) != 1 || audit.statusReasons[0] != "task claimed" {
		t.Fatalf("MATCH audit reasons=%v, want ordinary task claimed", audit.statusReasons)
	}
}

// TestClaim_WaiverDoesNotLaunderAnUnrecordedAuthor is the pipeline half of
// conformance case waiver-does-not-launder-an-unrecorded-author.
//
// The contract already refuses to consume a waiver when the approved design
// records no author — UNDETERMINED is evaluated BEFORE the waiver branch, because
// a waiver cannot meaningfully excuse a handoff from an author nobody recorded.
// This asserts the new CLAIM SURFACE cannot route around that ordering: supplying
// a waiver on such a task must leave the outcome UNDETERMINED and, critically,
// must NOT write a status row claiming an audited handoff took place.
//
// That second half is the one worth having. A fabricated handoff record is worse
// than a missing one: it would put an operator's name against an authorisation
// they never gave, on a claim the system actually admitted for an entirely
// different reason.
func TestClaim_WaiverDoesNotLaunderAnUnrecordedAuthor(t *testing.T) {
	store := newFakeStore()
	seedTodo(store, "t1")
	// The policy reports what the contract reports for this evidence shape:
	// an approved design with no recorded author, claimed by someone else,
	// WITH a well-formed waiver supplied. UNDETERMINED, allowed — not WAIVED.
	policy := &recordingClaimAuthorshipPolicy{result: allowedAuthorship(
		"UNDETERMINED",
		"task t1: the approved design records NO author, so authorship continuity could not be evaluated",
	)}
	audit := &recordingAudit{}
	h := buildHandler(store, nullAuthorizer{}, audit)
	h.ClaimAuthorship = policy

	res, err := h.Claim(context.Background(), "t1", Actor{AgentID: "agentB"}, WithClaimWaiver(ClaimWaiver{
		Actor: "release-manager", Reason: "taking over",
	}))
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}

	// The waiver must still have reached the policy verbatim — the handler does
	// not get to decide the waiver is irrelevant; the contract does.
	if policy.waiver.Actor != "release-manager" || policy.waiver.Reason != "taking over" {
		t.Fatalf("waiver did not reach the policy verbatim: %+v", policy.waiver)
	}

	if res.Authorship == nil || res.Authorship.Outcome != "UNDETERMINED" {
		t.Fatalf("authorship summary=%+v, want the UNDETERMINED admission to stay visible", res.Authorship)
	}
	if res.Authorship.Outcome == ClaimAuthorshipOutcomeWaived {
		t.Fatal("a waiver laundered an unrecorded author into an audited handoff")
	}
	if len(audit.statusReasons) != 1 {
		t.Fatalf("status reasons=%v, want exactly one", audit.statusReasons)
	}
	if audit.statusReasons[0] != "task claimed" {
		t.Fatalf("audit reason %q fabricates a handoff record for a claim admitted as UNDETERMINED",
			audit.statusReasons[0])
	}
	if strings.Contains(audit.statusReasons[0], "release-manager") {
		t.Fatalf("audit row names an actor who authorised nothing: %q", audit.statusReasons[0])
	}
}
