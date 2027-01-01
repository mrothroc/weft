package reconciliation

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/core/result"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

func actionFixture(t *testing.T, ids ...string) (*Inquiry, *reconcile.Report, *daemonproto.ReconcileActionsResult) {
	t.Helper()
	digest := strings.Repeat("a", 64)
	id := reconcile.Identity{Entity: entity.Ref{Kind: "release", ID: "R"}, Revision: digest, DefinitionSHA256: digest}
	edge := &reconcile.Edge{From: "in_progress", To: "deployed"}
	report := &reconcile.Report{Version: 1, Request: reconcile.Request{Entity: id.Entity, Target: edge.To}, Current: edge.From, Next: edge, Items: []reconcile.Item{{Source: "gate", Gate: "ship", Kind: "violation", Description: "original"}}}
	plan := &daemonproto.ReconcileActionsResult{ReconcileActionsParams: daemonproto.ReconcileActionsParams{Identity: id, Next: edge, Target: edge.To, ObserveOnly: true}, Origin: &daemonproto.ActionOrigin{Gate: "ship", Binding: new(int), Violation: new(int)}, Actor: "fixture", Shared: digest, Scope: digest}
	for _, key := range ids {
		plan.Members = append(plan.Members, daemonproto.SubjectDecision{Subject: entity.Ref{Kind: "task", ID: key}, Kind: reconcile.Dispatch, Authority: result.AuthorityAgent, ProcessName: "flow", Workflow: digest, Evidence: digest})
	}
	q := &Inquiry{Route: func(_ context.Context, req *transport.Request) (*transport.Response, error) {
		if req.Method != daemonproto.MethodReconcileActions {
			t.Fatalf("unexpected method %s", req.Method)
		}
		raw, err := json.Marshal(plan)
		return &transport.Response{Type: transport.TypeResponse, RequestID: req.RequestID, Result: raw}, err
	}}
	return q, report, plan
}

func completed(in dispatch.DispatchInput) dispatch.DispatchOutcome {
	return dispatch.DispatchOutcome{Placement: in.Placement, TaskID: in.TaskID, AdmissionKey: in.AdmissionKey, RunID: "run-" + in.TaskID, Observation: &worker.RunObservation{Terminal: executor.TerminalReceipt{Confirmed: true, Kind: executor.TerminalReportComplete}}, Result: &dispatch.ResultReference{RepositoryLocator: "repo", RefName: "ref", HeadCommit: "head", BaseCommit: "base"}}
}

func TestReconcileReleaseApplyAdhocOncePerRevision(t *testing.T) {
	q, r, p := actionFixture(t, "A")
	runs := map[string]dispatch.DispatchOutcome{}
	submit := func(ctx context.Context, in dispatch.DispatchInput) (dispatch.DispatchOutcome, error) {
		if in.Placement != "adhoc" || in.TaskID != "A" || in.Force || in.Reconcile == nil || !strings.HasPrefix(in.AdmissionKey, "reconcile:v1:") {
			t.Fatal(in)
		}
		if err := in.CheckReconcile(ctx); err != nil {
			t.Fatal(err)
		}
		if prior, ok := runs[in.AdmissionKey]; ok {
			return prior, dispatch.ErrDispatchReplay
		}
		runs[in.AdmissionKey] = completed(in)
		return runs[in.AdmissionKey], nil
	}
	for _, want := range []reconcile.ActionStatus{reconcile.Performed, reconcile.Skipped} {
		got, err := q.applyPlan(t.Context(), r, *p, submit, func(_ context.Context, out dispatch.DispatchOutcome) error {
			if runs[out.AdmissionKey].RunID != out.RunID {
				t.Fatal("no correlated evidence")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		row := (*got.Actions)[0]
		if row.Status != want || row.RunID != "run-A" || row.AdmissionKey == "" || len(runs) != 1 {
			t.Fatal(row, runs)
		}
	}
}

func TestReconcileReleaseApplyPlacementFailureContinues(t *testing.T) {
	q, r, p := actionFixture(t, "A", "B")
	got, err := q.applyPlan(t.Context(), r, *p, func(ctx context.Context, in dispatch.DispatchInput) (dispatch.DispatchOutcome, error) {
		if in.TaskID == "A" {
			return dispatch.DispatchOutcome{}, &dispatch.PreparationRefusal{Cause: daemonproto.Error(daemonproto.CodeInvalidParams, "fixture refusal")}
		}
		return completed(in), nil
	}, func(context.Context, dispatch.DispatchOutcome) error { return nil })
	if err == nil || got == nil || got.Report != r || r.Items[0].Action != nil || len(r.Items) != 1 || r.Items[0].Description != "original" {
		t.Fatal(got, err)
	}
	rows := *got.Actions
	if len(rows) != 2 || rows[0].Status != reconcile.Failed || !strings.Contains(rows[0].Diagnostic, "fixture refusal") || rows[1].RunID != "run-B" || rows[1].Status != reconcile.Performed {
		t.Fatal(rows)
	}
}

func TestReconcileStaleBatchRefusesBeforeDispatch(t *testing.T) {
	q, r, p := actionFixture(t, "A", "B")
	original := *p
	p.Scope = strings.Repeat("b", 64)
	got, err := q.applyPlan(t.Context(), r, original, func(context.Context, dispatch.DispatchInput) (dispatch.DispatchOutcome, error) {
		t.Fatal("unexpected admission")
		return dispatch.DispatchOutcome{}, nil
	}, nil)
	if got != nil || err == nil {
		t.Fatal(got, err)
	}
}

func TestReconcileUnconfirmedAdmissionStopsBatch(t *testing.T) {
	for _, failure := range []error{dispatch.ErrAdmissionUnconfirmed, dispatch.ErrReconcileChanged, errors.New("missing receipt"), errors.Join(dispatch.ErrDispatchReplay, errors.New("cleanup failed"))} {
		q, r, p := actionFixture(t, "A", "B")
		got, err := q.applyPlan(t.Context(), r, *p, func(ctx context.Context, in dispatch.DispatchInput) (dispatch.DispatchOutcome, error) {
			if in.TaskID != "A" {
				t.Fatal("continued after unconfirmed admission")
			}
			return dispatch.DispatchOutcome{}, failure
		}, nil)
		if err == nil || got == nil || (*got.Actions)[0].Status != reconcile.Failed || (*got.Actions)[1].Status != reconcile.NotAttempted {
			t.Fatal(got, err)
		}
	}
}

func TestActionRequestZeroValueCompatible(t *testing.T) {
	q, r, p := actionFixture(t, "A")
	got, err := q.applyPlan(t.Context(), r, *p, func(_ context.Context, in dispatch.DispatchInput) (dispatch.DispatchOutcome, error) {
		if in.TaskID != "A" || in.Placement != "adhoc" || in.Executor != "" || in.Model != "" || in.RunTimeout != nil || in.Reconcile == nil || in.CheckReconcile == nil {
			t.Fatalf("unexpected action input %+v", in)
		}
		return completed(in), nil
	}, func(context.Context, dispatch.DispatchOutcome) error { return nil })
	if err != nil || got == nil || len(*got.Actions) != 1 || (*got.Actions)[0].Status != reconcile.Performed {
		t.Fatalf("apply: %+v %v", got, err)
	}
}
