package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/core/entity"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/reconciliation"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/reconcilefixture"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type reconcileTransport struct {
	plugin.Transport
	digest                string
	actions, runtimeReads int
	deny, stale           bool
}

func (f *reconcileTransport) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	id := reconcile.Identity{Entity: entity.Ref{Kind: "release", ID: "release-a"}, Revision: "original", DefinitionSHA256: reconcilefixture.Digest}
	edge := reconcile.Edge{From: "cold", To: "ready"}

	var data any
	switch req.Method {
	case wire.MethodReconcileSnapshot:
		s := reconcile.Snapshot{Identity: id, Current: edge.From, ProcessName: "flow", ProcessYAML: reconcilefixture.Flow}
		for i, name := range []string{"shape", "survey", "seal"} {
			s.Bindings = append(s.Bindings, reconcile.Declaration{Binding: reconcile.Binding{Edge: edge, Gate: name, BindingIndex: i}, Mode: reconcile.ObserveOnly})
		}
		data = s
	case wire.MethodReconcileRuntime:
		f.runtimeReads++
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
		f.actions++
		if f.deny {
			return &transport.Response{Type: transport.TypeResponse, RequestID: req.RequestID, Error: &transport.ProtocolError{Code: transport.ProtocolCodeForbidden, Message: "denied"}}, nil
		}
		p, e := wire.DecodeReconcileActionsParams(req.Params)
		if e != nil {
			return nil, e
		}
		d := wire.SubjectDecision{Subject: entity.Ref{Kind: "task", ID: "task"}, Kind: reconcile.Dispatch, Authority: result.AuthorityAgent, Evidence: id.DefinitionSHA256, ProcessName: process.FallbackProcessName, Workflow: f.digest}
		second := d
		second.Subject.ID = "other"
		scope := id.DefinitionSHA256
		if f.stale && f.actions > 1 {
			scope = strings.Repeat("b", 64)
		}
		data = wire.ReconcileActionsResult{ReconcileActionsParams: p, Origin: &wire.ActionOrigin{Gate: "shape", Binding: new(int), Violation: new(int)}, Actor: "fixture", Shared: id.DefinitionSHA256, Scope: scope, Members: []wire.SubjectDecision{d, second}}
	default:
		return nil, fmt.Errorf("unexpected method %s", req.Method)
	}
	raw, e := json.Marshal(data)
	return &transport.Response{Type: transport.TypeResponse, RequestID: req.RequestID, Result: raw}, e
}

func reconcileApp(t *testing.T, trust, worker string, runtime bool) (*reconcileTransport, func(reconciliation.Submit) (*reconciliation.Result, error)) {
	t.Helper()
	root := t.TempDir()
	resolver, err := process.NewProcessResolver(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	wf, err := resolver.Resolve(process.FallbackProcessName)
	if err != nil {
		t.Fatal(err)
	}
	pm, router, tr := characterizationAppManager(t, "daemon", "storage")
	mp, _ := pm.GetPlugin(tr.tag)
	f := &reconcileTransport{Transport: tr, digest: fmt.Sprintf("%x", sha256.Sum256(wf.RawYAML))}
	mp.Transport = f
	caps := []plugin.CapabilityDecl{{Name: wire.CapabilityReconcile, Trust: "cloud"}}
	if runtime {
		caps = append(caps, plugin.CapabilityDecl{Name: wire.CapabilityReconcileRuntime, Trust: "cloud"})
	}
	if trust != "absent" {
		caps = append(caps, plugin.CapabilityDecl{Name: wire.CapabilityReconcileActions, Trust: trust})
	}
	if worker != "" {
		caps = append(caps, plugin.CapabilityDecl{Name: "daemon:worker-lifecycle", Trust: worker})
	}
	mp.Discovered.Manifest.Components.Get("daemon").Capabilities = caps
	pinned, err := ResolveDaemonRouting(router)
	if err != nil {
		t.Fatal(err)
	}
	mode, err := ResolveDaemonOwner(pinned, root)
	if err != nil || mode.RemoteEnqueue != (worker == "cloud") || mode.LocalLifecycle != (worker == "local") {
		t.Fatalf("mode %+v: %v", mode, err)
	}
	a := App{daemonRouter: pinned, reconcileResolver: resolver}
	req := reconcile.Request{Entity: entity.Ref{Kind: "release", ID: "release-a"}, Target: "ready"}
	return f, func(submit reconciliation.Submit) (*reconciliation.Result, error) {
		return a.Reconcile(t.Context(), req, reconciliation.Source{Root: root, Inputs: runtimepath.Capture()}, submit)
	}
}

func TestReconcileApplyAdmitsCloudTrustedOwner(t *testing.T) {
	for _, tc := range []struct{ trust, worker string }{{"cloud", "cloud"}, {"local", ""}} {
		t.Run(tc.trust, func(t *testing.T) {
			f, run := reconcileApp(t, tc.trust, tc.worker, true)
			var ids []string
			var key string
			got, err := run(func(ctx context.Context, in dispatch.DispatchInput) (dispatch.DispatchOutcome, error) {
				if f.runtimeReads < 2 || f.actions < 3 {
					t.Fatalf("premature submission after %d runtime and %d action reads", f.runtimeReads, f.actions)
				}
				if in.Placement != "adhoc" || in.Force || in.Prompt != "" || in.Root == "" {
					t.Fatalf("unexpected submission for %s, placement %q", in.TaskID, in.Placement)
				}
				if in.Reconcile == nil || in.Reconcile.Actor != "fixture" || in.Reconcile.Workflow != f.digest || in.CheckReconcile == nil {
					t.Fatalf("missing or incorrect reconciliation condition for %s", in.TaskID)
				}
				if !strings.HasPrefix(in.AdmissionKey, "reconcile:v1:") || in.AdmissionKey == key {
					t.Fatalf("invalid or duplicate admission key for %s", in.TaskID)
				}
				if err := in.CheckReconcile(ctx); err != nil {
					t.Fatal(err)
				}
				key = in.AdmissionKey
				ids = append(ids, in.TaskID)
				// A definite individual refusal allows the next subject without fabricating completion evidence.
				return dispatch.DispatchOutcome{}, &dispatch.PreparationRefusal{Cause: errors.New("fixture refusal")}
			})
			var failure *reconcile.IndividualFailure
			if !errors.As(err, &failure) || got == nil || got.Actions == nil || len(*got.Actions) != 2 || !slices.Equal(ids, []string{"task", "other"}) {
				t.Fatalf("submits %v, actions calls %d, error %v", ids, f.actions, err)
			}
			for _, row := range *got.Actions {
				if row.Status != reconcile.Failed {
					t.Fatal(row)
				}
			}
		})
	}
}

func TestReconcileApplyRefusesUntrustedActions(t *testing.T) {
	for _, tc := range []struct {
		trust   string
		runtime bool
	}{{"absent", true}, {"", true}, {"unknown", true}, {"Cloud", true}, {" local ", true}, {"cloud", false}, {"local", false}} {
		t.Run(fmt.Sprintf("%q/runtime=%t", tc.trust, tc.runtime), func(t *testing.T) {
			f, run := reconcileApp(t, tc.trust, "local", tc.runtime)
			if got, err := run(nil); err != nil || got == nil || got.Actions != nil {
				t.Fatalf("report: %v %v", got, err)
			}
			got, err := run(unexpectedReconcileSubmit(t))
			var refusal *reconcile.Refusal
			if got != nil || !errors.As(err, &refusal) || refusal.Reason != "actions_unsupported" || f.actions != 0 {
				t.Fatalf("result %v, error %v, calls %d", got, err, f.actions)
			}
		})
	}
}

func unexpectedReconcileSubmit(t *testing.T) reconciliation.Submit {
	return func(context.Context, dispatch.DispatchInput) (dispatch.DispatchOutcome, error) {
		t.Fatal("unexpected dispatch")
		return dispatch.DispatchOutcome{}, nil
	}
}

func TestReconcileApplyCloudOwnerRechecks(t *testing.T) {
	for _, reason := range []string{"access_denied", "snapshot_mismatch"} {
		t.Run(reason, func(t *testing.T) {
			f, run := reconcileApp(t, "cloud", "cloud", true)
			f.deny = reason == "access_denied"
			f.stale = !f.deny
			got, err := run(unexpectedReconcileSubmit(t))
			var refusal *reconcile.Refusal
			if got != nil || !errors.As(err, &refusal) || refusal.Reason != reason || f.actions == 0 {
				t.Fatalf("result %v, error %v, calls %d", got, err, f.actions)
			}
		})
	}
}
