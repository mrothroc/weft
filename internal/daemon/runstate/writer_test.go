package runstate

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"modernc.org/sqlite"
	"path/filepath"
	"sync/atomic"
	"testing"
	"wefthq.dev/weft/core/executor"
)

func TestRunStateWriterRequiresAuthority(t *testing.T) {
	if _, err := NewWriter(New(filepath.Join(t.TempDir(), "daemon.db")), testContext(), nil, nil); err == nil {
		t.Fatal("unbound writer")
	}
}
func TestRunStateMutationAuthoritySpansCommit(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	c := testContext()
	held := false
	checks := 0
	authority := executor.MutationAuthorityFunc(func(ctx context.Context, op executor.RunStateOperation, commit executor.RunStateCommit) error {
		if !op.Binding.Equal(c.Run) || op.Digest == "" {
			t.Fatal("unbound operation")
		}
		held = true
		defer func() { held = false }()
		err := commit(ctx, func(context.Context) error {
			if !held {
				t.Fatal("fence released")
			}
			checks++
			return nil
		})
		if err == nil {
			state, e := testWriter(t, s, c).Load(ctx, c.Run.RunID)
			if e != nil || state.Revision != 1 {
				t.Fatal("commit outside authority", state, e)
			}
		}
		return err
	})
	w, err := NewWriter(s, c, authority, nil)
	if err != nil {
		t.Fatal(err)
	}
	apply(t, w, 0, executor.RunStateMutation{Kind: "init"})
	if checks != 1 || held {
		t.Fatal(checks, held)
	}
}
func TestRunStateAuthorityBarrierAndSubject(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	w := testWriter(t, s, testContext())
	apply(t, w, 0, executor.RunStateMutation{Kind: "init"})
	denied := errors.New("fresh authority denied")
	w.authority = executor.MutationAuthorityFunc(func(ctx context.Context, _ executor.RunStateOperation, commit executor.RunStateCommit) error {
		return commit(ctx, func(context.Context) error { return denied })
	})
	c, _ := w.ExecutionContext(t.Context())
	ctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: c.Run, Lease: c.Run.Lease, TaskID: c.Subject.TaskRef, ExecutionID: c.ExecutionID})
	if _, err := w.Apply(ctx, 1, executor.RunStateMutation{Kind: "begin_visit", Stage: "alpha"}); !errors.Is(err, denied) {
		t.Fatal(err)
	}
	state, err := w.Load(t.Context(), c.Run.RunID)
	if err != nil || state.Revision != 1 {
		t.Fatal("denied write changed row", state, err)
	}
	ctx = executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: c.Run, Lease: c.Run.Lease, TaskID: "foreign", ExecutionID: c.ExecutionID})
	if _, err = w.Apply(ctx, 1, executor.RunStateMutation{Kind: "begin_visit", Stage: "alpha"}); !errors.Is(err, executor.ErrContinuityBindingMismatch) {
		t.Fatal(err)
	}
}
func TestRunStateInputReceipt(t *testing.T) {
	c := testContext()
	w := testWriter(t, New(filepath.Join(t.TempDir(), "daemon.db")), c)
	apply(t, w, 0, executor.RunStateMutation{Kind: "init"})
	apply(t, w, 1, executor.RunStateMutation{Kind: "begin_visit", Stage: "alpha"})
	ctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: c.Run, Lease: c.Run.Lease, TaskID: c.Subject.TaskRef, ExecutionID: c.ExecutionID})
	m := executor.RunStateMutation{Kind: "observe_input", Visit: 1, Stage: "alpha", Input: &executor.VisitInput{Receipt: executor.StageInputAbsent}}
	bad := m
	bad.Stage = "beta"
	if _, err := w.Apply(ctx, 2, bad); !errors.Is(err, ErrConflict) {
		t.Fatal("wrong stage", err)
	}
	apply(t, w, 2, m)
	if _, err := w.Apply(ctx, 3, m); !errors.Is(err, ErrConflict) {
		t.Fatal("duplicate input", err)
	}
}

func TestRunStateCASAndClosedVisit(t *testing.T) {
	w := testWriter(t, New(filepath.Join(t.TempDir(), "daemon.db")), testContext())
	apply(t, w, 0, executor.RunStateMutation{Kind: "init"})
	apply(t, w, 1, executor.RunStateMutation{Kind: "begin_visit", Stage: "alpha"})
	apply(t, w, 2, executor.RunStateMutation{Kind: "complete_visit", Visit: 1})
	c, _ := w.ExecutionContext(t.Context())
	ctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: c.Run, Lease: c.Run.Lease, TaskID: c.Subject.TaskRef, ExecutionID: c.ExecutionID})
	for _, rev := range []uint64{1, 3} {
		if _, err := w.Apply(ctx, rev, executor.RunStateMutation{Kind: "observe_session", Visit: 1, Session: executor.AffinitySession{Engine: "engine", SessionID: "late"}}); err == nil {
			t.Fatal("stale revision/closed visit rewritten")
		}
	}
}

func TestRunStateAuthorityCannotAcknowledgeWithoutCommit(t *testing.T) {
	w, err := NewWriter(New(filepath.Join(t.TempDir(), "daemon.db")), testContext(), executor.MutationAuthorityFunc(func(context.Context, executor.RunStateOperation, executor.RunStateCommit) error { return nil }), nil)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := w.ExecutionContext(t.Context())
	ctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: c.Run, Lease: c.Run.Lease, TaskID: c.Subject.TaskRef, ExecutionID: c.ExecutionID})
	if _, err = w.Apply(ctx, 0, executor.RunStateMutation{Kind: "init"}); err == nil {
		t.Fatal("authority acknowledged without physical commit")
	}
}
func TestRunStateUncertainConfirmation(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	uncertain := errors.New("confirmation response lost")
	w, err := NewWriter(s, testContext(), executor.MutationAuthorityFunc(func(ctx context.Context, _ executor.RunStateOperation, commit executor.RunStateCommit) error {
		if err := commit(ctx, func(context.Context) error { return nil }); err != nil {
			return err
		}
		return uncertain
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := w.ExecutionContext(t.Context())
	ctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: c.Run, Lease: c.Run.Lease, TaskID: c.Subject.TaskRef, ExecutionID: c.ExecutionID})
	_, err = w.Apply(ctx, 0, executor.RunStateMutation{Kind: "init"})
	var recovery *executor.RunStateRecoveryError
	if !errors.As(err, &recovery) || !errors.Is(err, uncertain) {
		t.Fatal("uncertainty lost", err)
	}
	if state, err := w.Load(ctx, c.Run.RunID); err != nil || state.Revision != 1 {
		t.Fatal("committed evidence lost", state, err)
	}
}

var lookupProbeSequence atomic.Uint64

func TestRunStateLookupUsesSingleScanAndPreservesBinding(t *testing.T) {
	store := New(filepath.Join(t.TempDir(), "daemon.db"))
	c := testContext()
	w := testWriter(t, store, c)
	for _, id := range []string{"run-a", "run-b", "run-c", "run-d"} {
		subject := c
		subject.Run.RunID = id
		apply(t, testWriter(t, store, subject), 0, executor.RunStateMutation{Kind: "init"})
	}
	// Count row evaluations through a transparent view, without a driver hook in production.
	var probes atomic.Uint64
	function := fmt.Sprintf("lookup_probe_%d", lookupProbeSequence.Add(1))
	if err := sqlite.RegisterScalarFunction(function, 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		probes.Add(1)
		return args[0], nil
	}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", store.path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err = db.ExecContext(t.Context(), `ALTER TABLE run_states RENAME TO retained_states`); err != nil {
		t.Fatal(err)
	}
	query := `CREATE VIEW run_states AS SELECT ` + function + `(run_id) AS run_id,schema_version,revision,scope_id,subject_owner,subject_store,task_ref,author_ref,workflow_name,workflow_version,workflow_sha256,state_json,updated_at FROM retained_states`
	if _, err = db.ExecContext(t.Context(), query); err != nil {
		t.Fatal(err)
	}
	states, err := w.Lookup(t.Context(), executor.ScopeTask{ScopeID: c.ScopeID, Subject: c.Subject})
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != 4 {
		t.Fatalf("lookup rows=%d", len(states))
	}
	for i, state := range states {
		if state.RunID != []string{"run-a", "run-b", "run-c", "run-d"}[i] || !sameSubject(state.Context, c) {
			t.Fatalf("wrong ordered subject: %+v", state)
		}
	}
	if got := probes.Load(); got > 8 {
		t.Errorf("lookup re-scanned records: %d row evaluations for four records", got)
	}
	// SQL scope matches, but an incompatible author must still be excluded.
	if _, err = db.ExecContext(t.Context(), `UPDATE retained_states SET author_ref='foreign',state_json=json_set(state_json,'$.context.AuthorRef','foreign') WHERE run_id='run-d'`); err != nil {
		t.Fatal(err)
	}
	states, err = w.Lookup(t.Context(), executor.ScopeTask{ScopeID: c.ScopeID, Subject: c.Subject})
	if err != nil || len(states) != 3 {
		t.Fatalf("foreign author leaked: rows=%d err=%v", len(states), err)
	}
	// JSON must agree with the independently stored identity columns.
	if _, err = db.ExecContext(t.Context(), `UPDATE retained_states SET state_json=json_set(state_json,'$.run_id','foreign') WHERE run_id='run-a'`); err != nil {
		t.Fatal(err)
	}
	if _, err = w.Lookup(t.Context(), executor.ScopeTask{ScopeID: c.ScopeID, Subject: c.Subject}); err == nil {
		t.Fatal("corrupt row accepted")
	}
}
