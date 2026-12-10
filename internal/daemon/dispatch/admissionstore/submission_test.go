package admissionstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatcherrors"
)

func journalFixture(t *testing.T) (*Store, Record) {
	t.Helper()
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	r, _, err := s.Resolve(t.Context(), candidate(), func() string { return "journal-run" })
	if err != nil {
		t.Fatal(err)
	}
	return s, r
}
func journalBegin(t *testing.T, s *Store, r Record, namespace string) Invocation {
	t.Helper()
	a, err := s.BeginSubmission(t.Context(), r, "same-key-same-digest-retained-v1", namespace, time.Now(), func(run executor.RunAdmission) ([]byte, error) { return json.Marshal(run) })
	if err != nil {
		t.Fatal(err)
	}
	return a
}
func TestAcceptedSiblingWinsOverUnknownAndLateFinalizer(t *testing.T) {
	s, r := journalFixture(t)
	a := journalBegin(t, s, r, "namespace-a")
	b := journalBegin(t, s, r, "namespace-a")
	if _, err := s.FinishSubmission(t.Context(), r, a.Token, "unknown"); err != nil {
		t.Fatal(err)
	}
	state, err := s.FinishSubmission(t.Context(), r, b.Token, "accepted")
	if err != nil || state.Outcome != "accepted" {
		t.Fatalf("acceptance lost: %+v %v", state, err)
	}
	if sealed, err := s.SealUnused(t.Context(), r); err != nil || sealed {
		t.Fatalf("accepted sealed: %v %v", sealed, err)
	}
}
func TestNamespacePersistedBeforeExposureAndComparedOnRetry(t *testing.T) {
	s, r := journalFixture(t)
	a := journalBegin(t, s, r, "namespace-a")
	state, err := s.ReadSubmission(t.Context(), r)
	if err != nil || state.Namespace != "namespace-a" || len(state.Request) == 0 {
		t.Fatalf("not durable: %+v %v", state, err)
	}
	_, err = New(s.path).BeginSubmission(t.Context(), r, "same-key-same-digest-retained-v1", "namespace-b", time.Now(), func(executor.RunAdmission) ([]byte, error) { t.Fatal("rebuilt frozen payload"); return nil, nil })
	if !errors.Is(err, dispatcherrors.ErrNamespace) {
		t.Fatalf("replacement not held: %v", err)
	}
	if _, err = s.FinishSubmission(t.Context(), r, a.Token, "unknown"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.BeginSubmission(t.Context(), r, "", "", time.Now(), nil); !errors.Is(err, ErrDedupRequired) {
		t.Fatalf("unattested retry: %v", err)
	}
}
func TestUnknownThenRejectedCannotSeal(t *testing.T) {
	s, r := journalFixture(t)
	a := journalBegin(t, s, r, "namespace-a")
	b := journalBegin(t, s, r, "namespace-a")
	if _, err := s.FinishSubmission(t.Context(), r, a.Token, "unknown"); err != nil {
		t.Fatal(err)
	}
	v, err := s.FinishSubmission(t.Context(), r, b.Token, "rejected")
	if err != nil || v.Outcome != "unknown" || v.Sealed {
		t.Fatalf("uncertainty erased: %+v %v", v, err)
	}
}
func TestUnusedSealedRedispatchBlocksStaleReopen(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	candidate := candidate()
	candidate.Kind = "redispatch"
	r, _, err := s.Resolve(t.Context(), candidate, func() string { return "sealed-redispatch" })
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := s.SealUnused(t.Context(), r)
	if err != nil || !sealed {
		t.Fatal(sealed, err)
	}
	_, _, err = s.GrantEffect(t.Context(), r, 0, "reopen", json.RawMessage(`{}`))
	if !errors.Is(err, ErrRejected) {
		t.Fatalf("stale reopen permitted: %v", err)
	}
}
func TestDurableAcknowledgementsRecoverWithoutOwner(t *testing.T) {
	s, r := journalFixture(t)
	if _, err := s.SealUnused(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	e, own, err := s.GrantEffect(t.Context(), r, 0, "abandon", json.RawMessage(`{}`))
	if err != nil || !own {
		t.Fatal(own, err)
	}
	if err = s.AckEffect(t.Context(), r, 0, "abandon", e.ID); err != nil {
		t.Fatal(err)
	}
	v, err := New(s.path).ReadSubmission(t.Context(), r)
	if err != nil || !v.Compensated() {
		t.Fatalf("acknowledged cleanup blocked: %+v %v", v, err)
	}
}
func TestInspectAuditCannotMutateRecoveryState(t *testing.T) {
	s, r := journalFixture(t)
	before, err := s.ReadSubmission(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	sel := RecoverySelector{Key: r.Key, RunID: r.Run.RunID}
	baseline, err := s.recoveryTransaction(t.Context(), sel, func(*sql.Conn, Record, *RecoveryView) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	inspected, err := s.InspectRecovery(t.Context(), sel, "operator")
	if err != nil {
		t.Fatal(err)
	}
	after, err := s.ReadSubmission(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(before)
	a, _ := json.Marshal(after)
	if string(a) != string(b) {
		t.Fatal("inspect mutated recovery/admission/effect state")
	}

	current, err := s.recoveryTransaction(t.Context(), sel, func(*sql.Conn, Record, *RecoveryView) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if string(current.Displayed) != string(baseline.Displayed) || current.Plan != baseline.Plan {
		t.Fatal("inspect mutated admission, effect, recovery generation or plan")
	}
	if string(inspected.Audit[0].Displayed) != string(inspected.Displayed) {
		t.Fatal("inspect audit differs from displayed facts")
	}
	if len(inspected.Audit) != 1 || inspected.Audit[0].Actor != "operator" || inspected.Audit[0].Action != "inspect" || len(inspected.Audit[0].Displayed) == 0 {
		t.Fatalf("missing displayed audit: %+v", inspected)
	}
	if _, err = s.CompleteRecovery(context.Background(), sel, "operator", RecoveryEvidence{}); err == nil {
		t.Fatal("complete without begin")
	}
}

func TestRecoveryRequiresBeginAndCurrentGeneration(t *testing.T) {
	s, r := journalFixture(t)
	if _, err := s.SealUnused(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	effect, _, err := s.GrantEffect(t.Context(), r, 0, "abandon", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	sel := RecoverySelector{Key: r.Key, RunID: r.Run.RunID}
	view, err := s.InspectRecovery(t.Context(), sel, "inspector")
	if err != nil {
		t.Fatal(err)
	}
	started, err := s.BeginRecovery(t.Context(), sel, "recoverer", view.Plan)
	if err != nil {
		t.Fatal(err)
	}
	evidence := RecoveryEvidence{Version: 1, RecoveryID: started.Submission.RecoveryID, Generation: started.Submission.Generation, Plan: started.Plan, Reason: "verified abandoned session", ClientsStopped: true, RequestsDrained: true, Reference: "provider inspection", Effects: map[string]RecoveryFact{"abandon": {ID: effect.ID, Digest: effect.Digest, Result: "applied"}}}
	newer, err := s.BeginRecovery(t.Context(), sel, "replacement", started.Plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.CompleteRecovery(t.Context(), sel, "old-operator", evidence); err == nil {
		t.Fatal("stale generation accepted")
	}
	evidence.RecoveryID = newer.Submission.RecoveryID
	evidence.Generation = newer.Submission.Generation
	evidence.RequestsDrained = false
	if _, err = s.CompleteRecovery(t.Context(), sel, "replacement", evidence); err == nil {
		t.Fatal("unverified remote drain accepted")
	}
	evidence.RequestsDrained = true
	done, err := s.CompleteRecovery(t.Context(), sel, "replacement", evidence)
	if err != nil || !done.Submission.Compensated() {
		t.Fatalf("recovery cannot progress: %+v %v", done, err)
	}
	if len(done.Audit) < 4 {
		t.Fatalf("actor/evidence audit missing: %+v", done.Audit)
	}
}

func TestUnusedSealedEnqueueBlocksStaleSubmit(t *testing.T) {
	s, r := journalFixture(t)
	if _, err := s.SealUnused(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BeginSubmission(t.Context(), r, "same-key-same-digest-retained-v1", "namespace", time.Now(), nil); !errors.Is(err, ErrRejected) {
		t.Fatalf("seal bypass: %v", err)
	}
}

func TestRejectedReplacementRequiresExactOldRun(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	c := candidate()
	c.Kind = "redispatch"
	c.SessionRef = ""
	r, _, e := s.Resolve(t.Context(), c, func() string { return "old-run" })
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.SealUnused(t.Context(), r); e != nil {
		t.Fatal(e)
	}
	effect, _, e := s.GrantEffect(t.Context(), r, 0, "abandon", json.RawMessage(`{}`))
	if e != nil {
		t.Fatal(e)
	}
	if e = s.AckEffect(t.Context(), r, 0, "abandon", effect.ID); e != nil {
		t.Fatal(e)
	}
	stale := r
	stale.Run.RunID = "different-old-run"
	entries := 0
	if _, _, e = s.ReplaceRejected(t.Context(), stale, c, func() string { entries++; return "replacement" }); !errors.Is(e, ErrConflict) || entries != 0 {
		t.Fatalf("wrong retiring run replaced: %v entries=%d", e, entries)
	}
}

func TestJournalComparedTimestamps(t *testing.T) {
	s, r := journalFixture(t)
	first := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	a, e := s.BeginSubmission(t.Context(), r, DedupContract, "ledger", first, func(run executor.RunAdmission) ([]byte, error) { return json.Marshal(run) })
	if e != nil {
		t.Fatal(e)
	}
	second, e := s.BeginSubmission(t.Context(), r, DedupContract, "ledger", first.Add(time.Nanosecond), nil)
	if e != nil {
		t.Fatal(e)
	}
	if !second.Run.DispatchedAt.Equal(first) || string(a.Request) != string(second.Request) || a.Token == second.Token {
		t.Fatal("replay restamped or reused intent")
	}
	db, e := s.open(t.Context(), false)
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = db.Close() }()
	var stamp string
	if e = db.QueryRow("SELECT dispatched_at FROM dispatch_admissions WHERE run_id=?", r.Run.RunID).Scan(&stamp); e != nil {
		t.Fatal(e)
	}
	if stamp != "2026-10-01T00:00:00.000000000Z" || stamp >= "2026-10-01T00:00:00.000000001Z" {
		t.Fatalf("timestamp lexical order differs: %q", stamp)
	}
}

func TestSubmissionResendUsesRecordedProviderOptions(t *testing.T) {
	s, r := journalFixture(t)
	ctx := t.Context()
	const initial = `{"contract":{"workspace_sha256":"initial","provider_options":{"key":"original"}}}`
	first, err := s.BeginSubmission(ctx, r, DedupContract, "namespace-a", time.Now(), func(executor.RunAdmission) ([]byte, error) {
		return []byte(initial), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishSubmission(ctx, r, first.Token, "unknown"); err != nil {
		t.Fatal(err)
	}
	retried, err := New(s.path).BeginSubmission(ctx, r, DedupContract, "namespace-a", time.Now(), func(executor.RunAdmission) ([]byte, error) {
		return []byte(`{"contract":{"workspace_sha256":"other","provider_options":{"key":"changed"}}}`), nil
	})
	if err != nil || string(retried.Request) != initial {
		t.Fatalf("resend rebuilt the recorded provider options: %v", err)
	}
}

func TestNamedAdmissionEnrollsSubmissionAtMint(t *testing.T) {
	store := New(filepath.Join(t.TempDir(), "daemon.db"))
	c := candidate()
	c.Placement = "edge-1"
	record, created, err := store.Resolve(t.Context(), c, func() string { return "named-run" })
	if err != nil || !created {
		t.Fatalf("mint named admission: created=%v err=%v", created, err)
	}
	state, err := store.ReadSubmission(t.Context(), record)
	if err != nil || state.Outcome != "" || len(state.Request) != 0 || state.Provider != nil {
		t.Fatalf("want an empty submission without a pool preparation: outcome=%q err=%v", state.Outcome, err)
	}
}
