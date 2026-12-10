package runstate

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/core/executor"
)

func TestRunStateImportRequiresConfirmedHandoff(t *testing.T) {
	w := testWriter(t, New(filepath.Join(t.TempDir(), "daemon.db")), testContext())
	_, err := w.Import(t.Context(), executor.ImportRequest{})
	if !errors.Is(err, executor.ErrContinuityHandoffUnavailable) {
		t.Fatal(err)
	}
}
func TestRunStateExplicitImportBinding(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	source := testWriter(t, s, testContext())
	apply(t, source, 0, executor.RunStateMutation{Kind: "init"})
	apply(t, source, 1, executor.RunStateMutation{Kind: "begin_visit", Stage: "alpha", Anchor: "alpha"})
	apply(t, source, 2, executor.RunStateMutation{Kind: "observe_session", Visit: 1, Session: executor.AffinitySession{Engine: "engine", SessionID: "native-source"}})
	apply(t, source, 3, executor.RunStateMutation{Kind: "complete_visit", Visit: 1})
	target := testContext()
	target.Run.RunID = "run-b"
	req := executor.ImportRequest{SourceRunID: "run-a", SourceRevision: 4, TargetRunID: "run-b", Scope: executor.ScopeTask{ScopeID: target.ScopeID, Subject: target.Subject}, AuthorRef: target.AuthorRef, Workflow: target.Workflow, Result: executor.RunStateArtifact{Digest: "result", Reference: "head"}, HandoffReceipt: "opaque"}
	verifier := executor.HandoffVerifierFunc(func(context.Context, executor.ImportRequest) (executor.VerifiedHandoff, error) {
		return executor.VerifiedHandoff{SourceRunID: req.SourceRunID, SourceRevision: req.SourceRevision, RangeCompleted: true, Target: req.Scope, AuthorRef: req.AuthorRef, Workflow: req.Workflow, Result: req.Result}, nil
	})
	w, err := NewWriter(s, target, executor.MutationAuthorityFunc(testAuthority), verifier)
	if err != nil {
		t.Fatal(err)
	}
	ctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: target.Run, Lease: target.Run.Lease, TaskID: target.Subject.TaskRef, ExecutionID: target.ExecutionID})
	r, err := w.Import(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if r.Revision != 1 {
		t.Fatal(r)
	}
	if _, err = w.Import(ctx, req); err != nil {
		t.Fatal("idempotent import", err)
	}
	state, err := w.Load(ctx, "run-b")
	if err != nil || state.AffinitySessions["alpha"].SessionID != "native-source" || len(state.StageVisits) != 0 {
		t.Fatal(state, err)
	}
	req.Scope.Subject.TaskRef = "foreign"
	if _, err = w.Import(ctx, req); !errors.Is(err, executor.ErrContinuityBindingMismatch) {
		t.Fatal(err)
	}
}

func TestRunStateImportCASReservation(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	source := testWriter(t, s, testContext())
	apply(t, source, 0, executor.RunStateMutation{Kind: "init"})
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, id := range []string{"run-b", "run-c"} {
		go func() {
			c := testContext()
			c.Run.RunID = id
			r := executor.ImportRequest{SourceRunID: "run-a", SourceRevision: 1, TargetRunID: id, Scope: executor.ScopeTask{ScopeID: c.ScopeID, Subject: c.Subject}, AuthorRef: c.AuthorRef, Workflow: c.Workflow, HandoffReceipt: "confirmed", Result: executor.RunStateArtifact{Reference: "head", Digest: "result"}}
			v := executor.HandoffVerifierFunc(func(context.Context, executor.ImportRequest) (executor.VerifiedHandoff, error) {
				return executor.VerifiedHandoff{SourceRunID: r.SourceRunID, SourceRevision: r.SourceRevision, RangeCompleted: true, Target: r.Scope, AuthorRef: r.AuthorRef, Workflow: r.Workflow, Result: r.Result}, nil
			})
			w, e := NewWriter(s, c, executor.MutationAuthorityFunc(testAuthority), v)
			if e != nil {
				results <- e
				return
			}
			<-start
			_, e = w.Import(executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: c.Run, Lease: c.Run.Lease, TaskID: c.Subject.TaskRef, ExecutionID: c.ExecutionID}), r)
			results <- e
		}()
	}
	close(start)
	success, conflict := 0, 0
	for range 2 {
		err := <-results
		if err == nil {
			success++
		} else if errors.Is(err, ErrConflict) {
			conflict++
		} else {
			t.Fatal(err)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatal(success, conflict)
	}
}

func certifiedImportFixture(t *testing.T) (*Store, *Writer, executor.RunStateContext, executor.ImportRequest) {
	t.Helper()
	store := New(filepath.Join(t.TempDir(), "daemon.db"))
	source := testWriter(t, store, testContext())
	apply(t, source, 0, executor.RunStateMutation{Kind: "init"})
	apply(t, source, 1, executor.RunStateMutation{Kind: "begin_visit", Stage: "alpha", Anchor: "alpha"})
	apply(t, source, 2, executor.RunStateMutation{Kind: "observe_session", Visit: 1, Session: executor.AffinitySession{Engine: "native", SessionID: "original-session", Principal: "author"}})
	apply(t, source, 3, executor.RunStateMutation{Kind: "complete_visit", Visit: 1})
	target := testContext()
	target.Run.RunID = "run-b"
	target.Run.Lease = executor.LeaseRef{Token: "new-private-token", Generation: "new-generation"}
	target.ExecutionID = "new-acquisition-owner"
	request := executor.ImportRequest{SourceRunID: "run-a", SourceRevision: 4, TargetRunID: "run-b", Scope: executor.ScopeTask{ScopeID: target.ScopeID, Subject: target.Subject}, AuthorRef: target.AuthorRef, Workflow: target.Workflow, Result: executor.RunStateArtifact{Reference: "retained-result", Digest: "result-digest"}, HandoffReceipt: "certified-handoff"}
	return store, source, target, request
}
func verifiedImport(r executor.ImportRequest) executor.VerifiedHandoff {
	return executor.VerifiedHandoff{SourceRunID: r.SourceRunID, SourceRevision: r.SourceRevision, RangeCompleted: true, Target: r.Scope, AuthorRef: r.AuthorRef, Workflow: r.Workflow, Result: r.Result}
}
func importContext(t *testing.T, c executor.RunStateContext) context.Context {
	t.Helper()
	return executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: c.Run, Lease: c.Run.Lease, ExecutionID: c.ExecutionID, TaskID: c.Subject.TaskRef})
}
func TestRunStateScopedLookupDoesNotSelectOrImport(t *testing.T) {
	store, source, target, request := certifiedImportFixture(t)
	verified, writes := 0, 0
	w, err := NewWriter(store, target, executor.MutationAuthorityFunc(func(ctx context.Context, op executor.RunStateOperation, commit executor.RunStateCommit) error {
		writes++
		return testAuthority(ctx, op, commit)
	}), executor.HandoffVerifierFunc(func(context.Context, executor.ImportRequest) (executor.VerifiedHandoff, error) {
		verified++
		return verifiedImport(request), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	records, err := w.Lookup(t.Context(), request.Scope)
	if err != nil || len(records) != 1 || records[0].RunID != "run-a" {
		t.Fatal(records, err)
	}
	if _, err = w.Load(t.Context(), "run-b"); !errors.Is(err, ErrNotFound) {
		t.Fatal("lookup implicitly created successor", err)
	}
	current, err := source.Load(t.Context(), "run-a")
	if err != nil || current.Revision != 4 || current.ReservedFor != "" || verified != 0 || writes != 0 {
		t.Fatal("lookup selected/reserved a predecessor", current, verified, writes, err)
	}
	for _, change := range []func(*executor.ScopeTask){func(s *executor.ScopeTask) { s.ScopeID = "foreign" }, func(s *executor.ScopeTask) { s.Subject.Owner = "foreign" }, func(s *executor.ScopeTask) { s.Subject.Store = "foreign" }, func(s *executor.ScopeTask) { s.Subject.TaskRef = "foreign" }} {
		foreign := request.Scope
		change(&foreign)
		if _, err = w.Lookup(t.Context(), foreign); !errors.Is(err, executor.ErrContinuityBindingMismatch) {
			t.Fatal("lookup escaped subject", err)
		}
	}
}
func TestRunStateImportPreservesAuthorAcrossAcquisitionOwners(t *testing.T) {
	store, _, target, request := certifiedImportFixture(t)
	w, err := NewWriter(store, target, executor.MutationAuthorityFunc(testAuthority), executor.HandoffVerifierFunc(func(context.Context, executor.ImportRequest) (executor.VerifiedHandoff, error) {
		return verifiedImport(request), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.Import(importContext(t, target), request); err != nil {
		t.Fatal(err)
	}
	reopened := testWriter(t, New(store.path), target)
	state, err := reopened.Load(t.Context(), target.Run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if state.Context.AuthorRef != "author" || state.Context.ExecutionID != "new-acquisition-owner" || state.AffinitySessions["alpha"].Principal != "author" || state.AffinitySessions["alpha"].SessionID != "original-session" || len(state.StageVisits) != 0 {
		t.Fatalf("import confused authorship with acquisition or inherited execution: %+v", state)
	}
	if state.ImportedFrom != "run-a" || state.ImportedRevision != 4 || state.Result != request.Result {
		t.Fatal("certified provenance lost", state)
	}
}
func TestRunStateImportRejectsMismatchedCertificates(t *testing.T) {
	changes := map[string]func(*executor.VerifiedHandoff){
		"unfinished": func(v *executor.VerifiedHandoff) { v.RangeCompleted = false },
		"run":        func(v *executor.VerifiedHandoff) { v.SourceRunID = "foreign" },
		"revision":   func(v *executor.VerifiedHandoff) { v.SourceRevision++ },
		"scope":      func(v *executor.VerifiedHandoff) { v.Target.ScopeID = "foreign" },
		"owner":      func(v *executor.VerifiedHandoff) { v.Target.Subject.Owner = "foreign" },
		"store":      func(v *executor.VerifiedHandoff) { v.Target.Subject.Store = "foreign" },
		"task":       func(v *executor.VerifiedHandoff) { v.Target.Subject.TaskRef = "foreign" },
		"author":     func(v *executor.VerifiedHandoff) { v.AuthorRef = "foreign" },
		"workflow":   func(v *executor.VerifiedHandoff) { v.Workflow.SHA256 = "foreign" },
		"result":     func(v *executor.VerifiedHandoff) { v.Result.Digest = "foreign" },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			store, source, target, request := certifiedImportFixture(t)
			w, err := NewWriter(store, target, executor.MutationAuthorityFunc(testAuthority), executor.HandoffVerifierFunc(func(context.Context, executor.ImportRequest) (executor.VerifiedHandoff, error) {
				v := verifiedImport(request)
				change(&v)
				return v, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			if _, err = w.Import(importContext(t, target), request); !errors.Is(err, executor.ErrContinuityBindingMismatch) {
				t.Fatal("unmatched certificate authorized import", err)
			}
			current, err := source.Load(t.Context(), "run-a")
			if err != nil || current.Revision != 4 || current.ReservedFor != "" {
				t.Fatal("rejected certificate reserved source", current, err)
			}
			if _, err = w.Load(t.Context(), "run-b"); !errors.Is(err, ErrNotFound) {
				t.Fatal("rejected certificate created target", err)
			}
		})
	}
}
