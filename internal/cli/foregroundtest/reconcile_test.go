//go:build darwin || linux

package foregroundtest

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"wefthq.dev/weft/core/entity"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/reconciliation"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/clifixture"
	"wefthq.dev/weft/internal/testutil/reconcilefixture"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// Keep the observed revision fixed across calls. A real completion normally
// removes the subject from the next roster, which would not exercise replay.
func TestReconcileReleaseUsesDurableAdhocAdmission(t *testing.T) {
	f := newIngressFixture(t, "off")
	ctx := t.Context()
	resolver, err := process.NewProcessResolver(ctx, f.root, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := reconcile.Identity{Entity: entity.Ref{Kind: "release", ID: "release-a"}, Revision: "original", DefinitionSHA256: reconcilefixture.Digest}
	edge := reconcile.Edge{From: "cold", To: "ready"}
	q := reconciliation.Inquiry{Owner: "fixture", Resolver: resolver, RuntimeSupported: true, Source: reconciliation.Source{Root: f.root, Inputs: runtimepath.Capture()}}
	q.Route = func(_ context.Context, req *transport.Request) (*transport.Response, error) {
		var data any
		switch req.Method {
		case wire.MethodReconcileSnapshot:
			s := reconcile.Snapshot{Identity: id, Current: edge.From, ProcessName: "flow", ProcessYAML: reconcilefixture.Flow}
			for i, name := range []string{"shape", "survey", "seal"} {
				s.Bindings = append(s.Bindings, reconcile.Declaration{Binding: reconcile.Binding{Edge: edge, Gate: name, BindingIndex: i}, Mode: reconcile.ObserveOnly})
			}
			data = s
		case wire.MethodReconcileRuntime:
			data = wire.ReconcileRuntimeResult{Identity: id, ProcessOrigin: "fixed", Applicability: "none", RuntimeRevision: id.Revision, Runs: []wire.RunExpectation{}}
		case wire.MethodReconcileObserveGate:
			p, e := wire.DecodeReconcileObserveParams(req.Params)
			if e != nil {
				return nil, e
			}
			r := result.Result{GateName: p.Gate, Passed: p.Gate != "shape"}
			if !r.Passed {
				r.Violations = []result.Violation{{Type: "incomplete", Description: "unfinished"}}
			}
			data = wire.ReconcileObserveResult{Observation: p.Observation, Result: r}
		case wire.MethodReconcileActions:
			p, e := wire.DecodeReconcileActionsParams(req.Params)
			if e != nil {
				return nil, e
			}
			d := wire.SubjectDecision{Subject: entity.Ref{Kind: "task", ID: "task"}, Kind: reconcile.Dispatch, Authority: result.AuthorityAgent, Evidence: id.DefinitionSHA256, ProcessName: "cli-fixture", Workflow: fmt.Sprintf("%x", sha256.Sum256([]byte(clifixture.Workflow)))}
			data = wire.ReconcileActionsResult{ReconcileActionsParams: p, Origin: &wire.ActionOrigin{Gate: "shape", Binding: new(int), Violation: new(int)}, Actor: "fixture", Shared: id.DefinitionSHA256, Scope: id.DefinitionSHA256, Members: []wire.SubjectDecision{d}}
		default:
			t.Fatal(req.Method)
		}
		raw, e := json.Marshal(data)
		return &transport.Response{Type: transport.TypeResponse, RequestID: req.RequestID, Result: raw}, e
	}
	var key string
	for i, want := range []string{"dispatched", "already_performed"} {
		r, e := q.Observe(ctx, reconcile.Request{Entity: id.Entity, Target: edge.To})
		if e != nil {
			t.Fatal(e)
		}
		got, e := q.Apply(ctx, r, func(ctx context.Context, in dispatch.DispatchInput) (dispatch.DispatchOutcome, error) {
			in.Executor = "fixture"
			out, err := f.service.Dispatch(ctx, in)
			if i == 1 && out.Observation != nil {
				t.Fatal("replay executed again")
			}
			return out, err
		})
		if e != nil {
			if got != nil {
				t.Log(*got.Actions)
			}
			t.Fatal(e)
		}
		rows := *got.Actions
		if len(rows) != 1 || rows[0].Reason != want || rows[0].RunID != f.id || !strings.HasPrefix(rows[0].AdmissionKey, "reconcile:v1:") || i == 1 && rows[0].AdmissionKey != key {
			t.Fatal(rows)
		}
		key = rows[0].AdmissionKey
	}
}
