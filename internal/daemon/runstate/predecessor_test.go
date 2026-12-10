package runstate

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"

	"wefthq.dev/weft/core/executor"
)

func TestRangeImportCarriesOutputProvenance(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	c := testContext()
	source := testWriter(t, s, c)
	apply(t, source, 0, executor.RunStateMutation{Kind: "init"})
	apply(t, source, 1, executor.RunStateMutation{Kind: "begin_visit", Stage: "alpha", Anchor: "alpha"})
	apply(t, source, 2, executor.RunStateMutation{Kind: "observe_session", Visit: 1, Session: executor.AffinitySession{Engine: "native", SessionID: "retained-session"}})
	apply(t, source, 3, executor.RunStateMutation{Kind: "complete_visit", Visit: 1, Output: executor.RunStateArtifact{Reference: "inline:output", Digest: "output-digest", Content: "author output"}})
	target := c
	target.Run.RunID = "successor"
	target.ExecutionID = "new-owner"
	req := executor.ImportRequest{SourceRunID: c.Run.RunID, SourceRevision: 4, TargetRunID: target.Run.RunID, Scope: executor.ScopeTask{ScopeID: c.ScopeID, Subject: c.Subject}, AuthorRef: c.AuthorRef, Workflow: c.Workflow, Result: executor.RunStateArtifact{Reference: "retained", Digest: "result"}, HandoffReceipt: "confirmed"}
	w, err := NewWriter(s, target, executor.MutationAuthorityFunc(testAuthority), executor.HandoffVerifierFunc(func(_ context.Context, r executor.ImportRequest) (executor.VerifiedHandoff, error) {
		return verifiedImport(r), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.Import(importContext(t, target), req); err != nil {
		t.Fatal(err)
	}
	state, err := w.Load(t.Context(), target.Run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Outputs []struct {
			SourceRunID, State string
			Visit              uint64
			Artifact           executor.RunStateArtifact
		} `json:"imported_outputs"`
	}
	if err = json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(state.StageVisits) != 0 || len(decoded.Outputs) != 1 {
		t.Fatalf("output provenance missing or relabelled as current visits: %s", raw)
	}
	out := decoded.Outputs[0]
	if out.SourceRunID != c.Run.RunID || out.State != "alpha" || out.Visit != 1 || out.Artifact.Content != "author output" {
		t.Fatalf("provenance=%+v", out)
	}
	third := target
	third.Run.RunID = "third"
	third.ExecutionID = "third-owner"
	req.SourceRunID = target.Run.RunID
	req.SourceRevision = state.Revision
	req.TargetRunID = third.Run.RunID
	next, err := NewWriter(s, third, executor.MutationAuthorityFunc(testAuthority), executor.HandoffVerifierFunc(func(_ context.Context, r executor.ImportRequest) (executor.VerifiedHandoff, error) {
		return verifiedImport(r), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = next.Import(importContext(t, third), req); err != nil {
		t.Fatal(err)
	}
	chained, err := next.Load(t.Context(), third.Run.RunID)
	if err != nil || len(chained.ImportedOutputs) != 1 || chained.ImportedOutputs[0].SourceRunID != c.Run.RunID || chained.ImportedOutputs[0].Artifact.Content != "author output" {
		t.Fatal("chained import lost original provenance", chained.ImportedOutputs, err)
	}
}

type rangeSelector interface {
	SelectRangePredecessor(context.Context, executor.ScopeTask, executor.RunStateWorkflow, string, string, string) (*RangeHandoff, error)
}

func TestRangePredecessorColdLookupCreatesNothing(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	path := filepath.Join(t.TempDir(), "absent", "daemon.db")
	s := New(path)
	selector, ok := any(s).(rangeSelector)
	if !ok {
		t.Fatal("durable range predecessor selection unavailable")
	}
	h, err := selector.SelectRangePredecessor(t.Context(), executor.ScopeTask{ScopeID: "scope", Subject: executor.RunStateSubject{Owner: "owner", Store: "store", TaskRef: "item"}}, executor.RunStateWorkflow{Name: "opaque", SHA256: "digest"}, "checkpoint", "author", "")
	if err != nil || h != nil {
		t.Fatal(h, err)
	}
	if _, err = os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatal("cold lookup created state", err)
	}
}
func sealSource(t *testing.T, f *adhocFixture, id string, ready bool) (*Writer, executor.RunStateContext) {
	t.Helper()
	ctx := t.Context()
	if id != f.g.Run.RunID {
		journal := admissionstore.New(f.s.path)
		record, _, err := journal.Resolve(ctx, admissionstore.Candidate{Scope: "local", Kind: "enqueue", Key: id, Digest: id, Placement: "adhoc", FrozenRequest: []byte(`{}`)}, func() string { return id })
		if err != nil {
			t.Fatal(err)
		}
		admission, err := journal.Stamp(ctx, record, time.Unix(0, f.clock.Load()).UTC())
		if err != nil {
			t.Fatal(err)
		}
		f.g, err = f.a.Acquire(ctx, adhoclease.GrantRequest{Admission: admission, SourceRoot: f.g.SourceRoot, TaskRef: "item", TTL: time.Minute, Cadence: time.Second})
		if err != nil {
			t.Fatal(err)
		}
	}
	g := f.g
	b, err := f.a.RequestTaskBinding(ctx, g, "owner", "store", "author")
	if err != nil {
		t.Fatal(err)
	}
	effect := func(kind string, mode adhoclease.Mode) adhoclease.Operation {
		op, e := adhoclease.NewOperation(kind, struct{}{})
		if e != nil {
			t.Fatal(e)
		}
		if e = f.a.RecordIntent(ctx, g, op, mode); e != nil {
			t.Fatal(e)
		}
		if e = f.a.WithGrantEffect(ctx, g, op, mode, func() error { return nil }); e != nil {
			t.Fatal(e)
		}
		if e = f.a.Confirm(ctx, g, op, f.a.Receipt(g, op)); e != nil {
			t.Fatal(e)
		}
		return op
	}
	reserve := effect("reserve", adhoclease.Acquiring)
	if err = f.a.RememberTaskReservation(ctx, g, b, reserve, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err = f.a.ActivateTaskBinding(ctx, g, b); err != nil {
		t.Fatal(err)
	}
	w, err := NewAdhocWriter(ctx, f.s, f.a, g, &b, executor.RunStateWorkflow{Name: "opaque", Version: "1", SHA256: "digest"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	apply(t, w, 0, executor.RunStateMutation{Kind: "init"})
	apply(t, w, 1, executor.RunStateMutation{Kind: "begin_visit", Stage: "alpha", Anchor: "alpha"})
	apply(t, w, 2, executor.RunStateMutation{Kind: "observe_session", Visit: 1, Session: executor.AffinitySession{Engine: "native", SessionID: "retained-session", Principal: "author"}})
	apply(t, w, 3, executor.RunStateMutation{Kind: "complete_visit", Visit: 1, Output: executor.RunStateArtifact{Reference: "inline", Digest: "output", Content: "author output"}})
	c, err := w.ExecutionContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	op, err := adhoclease.NewOperation("complete", struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	terminal := f.a.Receipt(g, op)
	if err = f.a.SubmitRangeTerminal(ctx, g, op, func(conn *sql.Conn) error {
		return w.SealRange(importContext(t, c), conn, "alpha", "checkpoint", executor.WorkspaceResultRef{RepositoryCommonDir: "/retained.git", Branch: "retained", HeadCommit: "head", BaseCommit: "base"}, terminal)
	}); err != nil {
		t.Fatal(err)
	}
	if !ready {
		return w, c
	}
	if err = f.a.CloseTaskIntent(ctx, g, b); err != nil {
		t.Fatal(err)
	}
	if err = f.a.Fence(ctx, g); err != nil {
		t.Fatal(err)
	}
	release := effect("release", adhoclease.Recovery)
	if err = f.a.FinishTaskBinding(ctx, g, b, release, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err = f.a.SettleRange(ctx, g, b, terminal, release, func(conn *sql.Conn) error { return w.ReadyRange(ctx, conn, terminal) }); err != nil {
		t.Fatal(err)
	}
	return w, c
}
func TestRangePredecessorSelection(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, ready := range []bool{false, true} {
		t.Run(map[bool]string{false: "sealed is ineligible", true: "acknowledged released source"}[ready], func(t *testing.T) {
			f := newAdhocFixture(t, "item")
			_, c := sealSource(t, f, "run-a", ready)
			selector, ok := any(New(f.s.path)).(rangeSelector)
			if !ok {
				t.Fatal("durable range predecessor selection unavailable")
			}
			scope := executor.ScopeTask{ScopeID: c.ScopeID, Subject: c.Subject}
			h, err := selector.SelectRangePredecessor(t.Context(), scope, c.Workflow, "checkpoint", c.AuthorRef, "")
			if err != nil {
				t.Fatal(err)
			}
			if !ready {
				if h != nil {
					t.Fatal("unreleased source selected")
				}
				return
			}
			if h == nil || h.RunID != "run-a" || h.Revision != 4 {
				t.Fatalf("lost reopened handoff: %+v", h)
			}
			for _, field := range []string{"repository", "owner", "store", "task", "workflow"} {
				foreign, workflow := scope, c.Workflow
				switch field {
				case "repository":
					foreign.ScopeID = "foreign"
				case "owner":
					foreign.Subject.Owner = "foreign"
				case "store":
					foreign.Subject.Store = "foreign"
				case "task":
					foreign.Subject.TaskRef = "foreign"
				case "workflow":
					workflow.SHA256 = "foreign"
				}
				if _, err = selector.SelectRangePredecessor(t.Context(), foreign, workflow, "checkpoint", c.AuthorRef, "run-a"); !errors.Is(err, executor.ErrContinuityBindingMismatch) {
					t.Fatal("foreign binding accepted", field, err)
				}
			}
			if _, err = selector.SelectRangePredecessor(t.Context(), scope, c.Workflow, "checkpoint", "foreign-author", "run-a"); !errors.Is(err, executor.ErrContinuityBindingMismatch) {
				t.Fatal("foreign author accepted", err)
			}
			_, _ = sealSource(t, f, "run-b", true)
			if _, err = selector.SelectRangePredecessor(t.Context(), scope, c.Workflow, "checkpoint", c.AuthorRef, ""); err == nil || !strings.Contains(err.Error(), "CONTINUITY_AMBIGUOUS") {
				t.Fatal("ambiguous predecessors selected", err)
			}
		})
	}
}

func TestRangeImportOnlyConfirmedReleasedHandoff(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, ready := range []bool{false, true} {
		t.Run(map[bool]string{false: "sealed only", true: "released and ready"}[ready], func(t *testing.T) {
			f := newAdhocFixture(t, "item")
			source, c := sealSource(t, f, "run-a", ready)
			h, err := source.RangeHandoff(t.Context(), "run-a")
			if err != nil {
				t.Fatal(err)
			}
			target := c
			target.Run.RunID = "target"
			target.Run.PredecessorRunID = "run-a"
			target.ExecutionID = "new-owner"
			if target.SessionDirectory, err = executor.RetainedSessionDirectory(c.ScopeID, target.Run.RunID); err != nil {
				t.Fatal(err)
			}
			request := executor.ImportRequest{SourceRunID: h.RunID, SourceRevision: h.Revision, TargetRunID: target.Run.RunID, Scope: executor.ScopeTask{ScopeID: c.ScopeID, Subject: c.Subject}, AuthorRef: c.AuthorRef, Workflow: c.Workflow, Result: h.ResultArtifact(), HandoffReceipt: h.Terminal.OperationID + ":" + h.Terminal.Digest}
			w, err := NewWriter(New(f.s.path), target, executor.MutationAuthorityFunc(testAuthority), f.s.RangeVerifier(h))
			if err != nil {
				t.Fatal(err)
			}
			receipt, err := w.Import(importContext(t, target), request)
			if !ready {
				if err == nil {
					t.Fatal("unreleased source imported")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			replay, err := w.Import(importContext(t, target), request)
			if err != nil || replay != receipt {
				t.Fatal("exact import receipt not replayable", replay, err)
			}
			loaded, err := w.Load(t.Context(), "target")
			if err != nil {
				t.Fatal(err)
			}
			if loaded.AffinitySessions["alpha"].SessionID != "retained-session" || len(loaded.StageVisits) != 0 || len(loaded.ImportedOutputs) != 1 {
				t.Fatalf("certified import lost context: %+v", loaded)
			}
			// Even when the target never starts an engine, its consumed source remains
			// reserved. A second acquisition cannot silently reuse that history.
			other := target
			other.Run.RunID = "other-target"
			other.ExecutionID = "other-owner"
			if other.SessionDirectory, err = executor.RetainedSessionDirectory(c.ScopeID, other.Run.RunID); err != nil {
				t.Fatal(err)
			}
			otherWriter, err := NewWriter(f.s, other, executor.MutationAuthorityFunc(testAuthority), f.s.RangeVerifier(h))
			if err != nil {
				t.Fatal(err)
			}
			request.TargetRunID = other.Run.RunID
			if _, err = otherWriter.Import(importContext(t, other), request); !errors.Is(err, ErrConflict) {
				t.Fatal("consumed source reused", err)
			}
			sourceState, err := source.Load(t.Context(), "run-a")
			if err != nil || sourceState.ReservedFor != "target" {
				t.Fatal("consumption was not durable", sourceState.ReservedFor, err)
			}
		})
	}
}
func TestRangePredecessorRequiresExactTerminalReceipt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	f := newAdhocFixture(t, "item")
	source, c := sealSource(t, f, "run-a", true)
	h, err := source.RangeHandoff(t.Context(), "run-a")
	if err != nil {
		t.Fatal(err)
	}
	h.Terminal.RunID = "foreign-run"
	db, err := f.s.open(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	raw, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE run_states SET handoff_json=? WHERE run_id='run-a'`, raw); err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.SelectRangePredecessor(t.Context(), executor.ScopeTask{ScopeID: c.ScopeID, Subject: c.Subject}, c.Workflow, "checkpoint", c.AuthorRef, ""); err == nil {
		t.Fatal("foreign terminal receipt certified a predecessor")
	}
}

func TestRangeImportReservationSingleConsumer(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	f := newAdhocFixture(t, "item")
	source, c := sealSource(t, f, "run-a", true)
	h, err := source.RangeHandoff(t.Context(), "run-a")
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, id := range []string{"successor-a", "successor-b"} {
		target := c
		target.Run.RunID = id
		target.Run.PredecessorRunID = h.RunID
		target.ExecutionID = id
		if target.SessionDirectory, err = executor.RetainedSessionDirectory(c.ScopeID, id); err != nil {
			t.Fatal(err)
		}
		writer, err := NewWriter(New(f.s.path), target, executor.MutationAuthorityFunc(testAuthority), f.s.RangeVerifier(h))
		if err != nil {
			t.Fatal(err)
		}
		request := executor.ImportRequest{SourceRunID: h.RunID, SourceRevision: h.Revision, TargetRunID: id, Scope: executor.ScopeTask{ScopeID: c.ScopeID, Subject: c.Subject}, AuthorRef: c.AuthorRef, Workflow: c.Workflow, Result: h.ResultArtifact(), HandoffReceipt: h.Terminal.OperationID + ":" + h.Terminal.Digest}
		ctx := importContext(t, target)
		go func() { <-start; _, err := writer.Import(ctx, request); results <- err }()
	}
	close(start)
	accepted, conflicts := 0, 0
	for range 2 {
		err := <-results
		if err == nil {
			accepted++
		} else if errors.Is(err, ErrConflict) {
			conflicts++
		} else {
			t.Fatal(err)
		}
	}
	if accepted != 1 || conflicts != 1 {
		t.Fatalf("single-consumer reservation: accepted=%d conflicts=%d", accepted, conflicts)
	}
}
