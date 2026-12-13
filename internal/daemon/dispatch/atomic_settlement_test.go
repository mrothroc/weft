package dispatch

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/sqliteguard/sqliteguardtest"
)

func atomicServiceFixture(t *testing.T) (*Service, admissionstore.Record, *escalation.Store, *escalation.Escalation) {
	t.Helper()
	// A loaded runner can spend the production 5s bound on the fixture's cold
	// WAL switch; the test already granted a budget, so use it.
	sqliteguardtest.SetStoreBudgetFromDeadline(t)
	root := t.TempDir()
	path := filepath.Join(root, "daemon.db")
	es, err := escalation.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if e := es.Close(); e != nil {
			t.Error(e)
		}
	})
	esc, err := es.CreateEscalation(t.Context(), &escalation.Escalation{TaskID: "task", Question: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	j := admissionstore.New(path)
	sum := sha256.Sum256([]byte("atomic-input"))
	input := hex.EncodeToString(sum[:])
	params := daemonproto.WorkSessionReserveParams{Version: 1, PreparationID: "atomic-prep", ExpectedProviderNamespace: "ns", Begin: daemonproto.DispatchSessionBegin{TaskID: "task", RepoRoot: root, AgentID: "daemon:redispatch", ExecutionSource: "redispatch", Metadata: map[string]string{"escalation_id": esc.ID}}}
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	if err = j.PrepareSession(t.Context(), "scope", "redispatch", "key", input, raw, time.Now()); err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(daemonproto.WorkSessionReserveResult{Version: 1, PreparationID: params.PreparationID, ProviderNamespace: "ns", SessionID: "session", OwnershipToken: "owner-private", State: "reserved"})
	if err != nil {
		t.Fatal(err)
	}
	if err = j.RecordReservation(t.Context(), params.PreparationID, raw, time.Now()); err != nil {
		t.Fatal(err)
	}
	frozen, err := json.Marshal(redispatchAdmissionSnapshot{Request: EnqueueRequest{TaskID: "task"}, Outcome: RedispatchOutcome{Model: "model"}, Esc: esc})
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := j.PublishPreparation(t.Context(), admissionstore.Candidate{Scope: "scope", Key: "key", Kind: "redispatch", Digest: input, FrozenRequest: frozen, SessionRef: "session"}, params.PreparationID, esc.ID, func() string { return "atomic-run" })
	if err != nil {
		t.Fatal(err)
	}
	open, err := j.BeginProviderEpoch(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(daemonproto.DispatchLifecycleOpenResult{Version: 1, Binding: open.Binding, ProviderNamespace: "ns", Handle: daemonproto.DispatchLifecycleHandle{Generation: open.Generation, ClaimID: open.ClaimID, Token: "handle-private"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = j.RecordProviderHandle(t.Context(), r, open, raw); err != nil {
		t.Fatal(err)
	}
	// Isolate the local post-acceptance path; receipt ingestion establishes
	// this aggregate in the complete dispatch driver.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	var state []byte
	if err = db.QueryRow("SELECT state FROM dispatch_enqueue_submissions WHERE run_id=?", r.Run.RunID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(state, &fields); err != nil {
		t.Fatal(err)
	}
	fields["Outcome"] = json.RawMessage(`"accepted"`)
	state, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("UPDATE dispatch_enqueue_submissions SET state=? WHERE run_id=?", state, r.Run.RunID); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	return NewService(Deps{ProjectRoot: root, AdmissionJournal: j, EscalationProvider: es}), r, es, esc
}

func TestAtomicServiceResolutionUsesFrozenCommandAndNoLegacyClosure(t *testing.T) {
	s, r, es, esc := atomicServiceFixture(t)
	legacy := func(context.Context) error {
		t.Error("receipt-managed settlement reached separate-write closure")
		return nil
	}
	if err := s.journalEffect(t.Context(), r, "resolve", legacy); err != nil {
		t.Fatal("atomic service settlement refused", err)
	}
	first, err := es.GetEscalation(t.Context(), esc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if first.ResolvedAt == nil || first.Answer != "redispatched with model model" || first.ResolvedBy != "daemon:redispatch" {
		t.Fatal("frozen resolution attribution lost")
	}
	// A durable acknowledgement is a read-only result even when the current
	// resolver no longer exposes a mutation capability.
	s.deps.EscalationProvider = legacyOnlyEscalationProvider{es}
	if err = s.journalEffect(t.Context(), r, "resolve", legacy); err != nil {
		t.Fatal("settled replay failed", err)
	}
	again, err := es.GetEscalation(t.Context(), esc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !first.ResolvedAt.Equal(*again.ResolvedAt) {
		t.Fatal("settled service replay repeated resolution")
	}
	v, err := s.journal().ReadSubmission(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	if v.Effects["resolve"].State != "ack" {
		t.Fatal("service did not acknowledge atomic settlement")
	}
}

type legacyOnlyEscalationProvider struct{ escalation.EscalationProvider }

// failingAtomicResolver journals the intent normally, then fails the escalation
// write: the resolve effect is uncertain, which is what operator recovery is for.
type failingAtomicResolver struct{ *escalation.Store }

func (f failingAtomicResolver) ResolveEscalationAndAcknowledge(context.Context, string, string, string, func(context.Context, *sql.Tx) error) (*escalation.Escalation, error) {
	return nil, errors.New("escalation write failed after intent")
}

// assertRecoveryRefusalIsActionable enforces the recovery contract
// (docs/architecture/dispatch-submission-journal.md, "Recovery command"): a
// refusal that sends the operator to weft dispatch-recovery must be one whose
// begin step accepts, because recovery adjudicates an uncertain effect.
func assertRecoveryRefusalIsActionable(t *testing.T, s *Service, r admissionstore.Record, err error) {
	t.Helper()
	if !errors.Is(err, ErrOccurrenceNeedsRecovery) {
		return
	}
	store := s.journal()
	sel := admissionstore.RecoverySelector{Key: r.Key, RunID: r.Run.RunID, Scope: r.Scope}
	view, e := store.InspectRecovery(t.Context(), sel, "operator")
	if e != nil {
		t.Fatalf("refusal names dispatch-recovery, but inspect refuses: %v (refusal: %v)", e, err)
	}
	if _, e = store.BeginRecovery(t.Context(), sel, "operator", view.Plan); e != nil {
		t.Fatalf("refusal names dispatch-recovery, but begin refuses: %v (refusal: %v)", e, err)
	}
}

// TestAtomicPreIntentRefusalsNameTheRemedyThatSettlesThem covers the refusals
// raised before the resolve intent is journaled. Nothing is uncertain, so they
// must not send the operator to dispatch-recovery (whose begin would refuse);
// they name the precondition, and correcting it and repeating with the same
// admission key settles the resolution. An inconsistent frozen request has no
// such remedy and says so.
func TestAtomicPreIntentRefusalsNameTheRemedyThatSettlesThem(t *testing.T) {
	for _, tc := range []struct{ mode, reason, remedy string }{
		{"legacy", "atomic_resolution_unavailable", "atomic escalation settlement"},
		{"other_database", "escalation_database_mismatch", "same daemon.db"},
		{"frozen_request_mismatch", "frozen_request_inconsistent", "repeating cannot settle it"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			s, r, es, esc := atomicServiceFixture(t)
			attempt := r
			switch tc.mode {
			case "legacy":
				s.deps.EscalationProvider = legacyOnlyEscalationProvider{es}
			case "other_database":
				other, err := escalation.NewStore(filepath.Join(t.TempDir(), "daemon.db"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := other.Close(); err != nil {
						t.Error(err)
					}
				})
				s.deps.EscalationProvider = other
			case "frozen_request_mismatch":
				frozen, err := json.Marshal(redispatchAdmissionSnapshot{Request: EnqueueRequest{TaskID: "other-task"}, Outcome: RedispatchOutcome{Model: "model"}, Esc: esc})
				if err != nil {
					t.Fatal(err)
				}
				attempt.FrozenRequest = frozen
			}
			err := s.journalEffect(t.Context(), attempt, "resolve", func(context.Context) error { t.Error("unsafe resolution fallback reached"); return nil })
			if err == nil {
				t.Fatal("pre-intent precondition failure settled")
			}
			assertRecoveryRefusalIsActionable(t, s, r, err)
			if errors.Is(err, ErrOccurrenceNeedsRecovery) {
				t.Fatalf("pre-intent refusal sends the operator to dispatch-recovery: %v", err)
			}
			var refusal interface {
				ResolutionReason() string
				ResolutionRemedy() string
			}
			if !errors.As(err, &refusal) || refusal.ResolutionReason() != tc.reason || !strings.Contains(refusal.ResolutionRemedy(), tc.remedy) {
				t.Fatalf("refusal %v does not name reason %q with a remedy containing %q", err, tc.reason, tc.remedy)
			}
			v, e := s.journal().ReadSubmission(t.Context(), r)
			if e != nil {
				t.Fatal(e)
			}
			if _, exists := v.Effects["resolve"]; exists {
				t.Fatal("invalid collaborator was journaled before validation")
			}
			got, e := es.GetEscalation(t.Context(), esc.ID)
			if e != nil {
				t.Fatal(e)
			}
			if got.ResolvedAt != nil {
				t.Fatal("invalid collaborator resolved escalation")
			}
			// Follow the remedy: correct the precondition and repeat with the
			// same admission key.
			s.deps.EscalationProvider = es
			err = s.journalEffect(t.Context(), attempt, "resolve", nil)
			if tc.mode == "frozen_request_mismatch" {
				if !errors.As(err, &refusal) || refusal.ResolutionReason() != tc.reason {
					t.Fatalf("inconsistent frozen request settled on repeat: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("repeating after correcting the precondition did not settle: %v", err)
			}
			if got, e = es.GetEscalation(t.Context(), esc.ID); e != nil || got.ResolvedAt == nil {
				t.Fatalf("escalation not resolved after following the remedy: %+v %v", got, e)
			}
		})
	}
}

// TestAtomicPostIntentFailureNeedsRecoveryThatBeginAccepts is the positive
// control: once the resolve intent is journaled, a failed escalation write is
// uncertain, the refusal names recovery, and recovery can act on it.
func TestAtomicPostIntentFailureNeedsRecoveryThatBeginAccepts(t *testing.T) {
	s, r, es, _ := atomicServiceFixture(t)
	s.deps.EscalationProvider = failingAtomicResolver{es}
	err := s.journalEffect(t.Context(), r, "resolve", nil)
	if !errors.Is(err, ErrOccurrenceNeedsRecovery) {
		t.Fatalf("post-intent failure = %v, want operator recovery", err)
	}
	assertRecoveryRefusalIsActionable(t, s, r, err)
}

// TestResolutionPendingHintNamesThePreconditionRemedy pins what the redispatch
// outcome tells the operator: a precondition refusal carries its own remedy and
// never names dispatch-recovery; an uncertain effect still does.
func TestResolutionPendingHintNamesThePreconditionRemedy(t *testing.T) {
	pre := &ResolutionPreconditionError{Reason: ResolutionDatabaseMismatch, cause: admissionstore.ErrConflict}
	status, hint := resolutionPendingDetails(SubmissionAccepted, pre)
	if status != "redispatched_resolution_pending" || !strings.Contains(hint, pre.ResolutionRemedy()) || strings.Contains(hint, "dispatch-recovery") {
		t.Fatalf("precondition refusal: status %q hint %q", status, hint)
	}
	status, hint = resolutionPendingDetails(SubmissionAccepted, errors.Join(ErrOccurrenceNeedsRecovery, errors.New("uncertain")))
	if status != "occurrence_needs_operator_recovery" || !strings.Contains(hint, "dispatch-recovery") {
		t.Fatalf("uncertain effect: status %q hint %q", status, hint)
	}
	status, hint = resolutionPendingDetails(SubmissionAccepted, admissionstore.ErrEffectBusy)
	if status != "redispatched_resolution_pending" || !strings.Contains(hint, "same admission_key") {
		t.Fatalf("contention: status %q hint %q", status, hint)
	}
}

// TestAtomicEarlierIntentStaysRecoveryWhenAPreconditionLaterFails: once an
// attempt journaled the resolve intent, the effect is uncertain whatever a later
// attempt's precondition check finds, so the refusal still names recovery.
func TestAtomicEarlierIntentStaysRecoveryWhenAPreconditionLaterFails(t *testing.T) {
	s, r, es, _ := atomicServiceFixture(t)
	s.deps.EscalationProvider = failingAtomicResolver{es}
	if err := s.journalEffect(t.Context(), r, "resolve", nil); !errors.Is(err, ErrOccurrenceNeedsRecovery) {
		t.Fatalf("post-intent failure = %v, want operator recovery", err)
	}
	s.deps.EscalationProvider = legacyOnlyEscalationProvider{es}
	err := s.journalEffect(t.Context(), r, "resolve", nil)
	if !errors.Is(err, ErrOccurrenceNeedsRecovery) {
		t.Fatalf("precondition failure over an uncertain intent = %v, want operator recovery", err)
	}
	assertRecoveryRefusalIsActionable(t, s, r, err)
}
