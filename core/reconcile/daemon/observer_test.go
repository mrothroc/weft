package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/core/result"
)

const definition = `process: {name: sample}
initial: cold
states:
  - {name: cold}
  - {name: ready, terminal: true, terminal_kind: success}
transitions:
  - {from: cold, to: [ready]}
gates: {shape: {}, survey: {}}
gate_bindings:
  - {transition: {from: cold, to: ready}, gate: shape}
  - {transition: {from: cold, to: ready}, gate: survey}
`

func snapshot() reconcile.Snapshot {
	e := reconcile.Edge{From: "cold", To: "ready"}
	return reconcile.Snapshot{
		Identity: reconcile.Identity{Entity: entity.Ref{Kind: "sample", ID: "7"}, Revision: "1", DefinitionSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(definition)))},
		Current:  e.From, ProcessName: "sample", ProcessYAML: definition,
		Bindings: []reconcile.Declaration{
			{Binding: reconcile.Binding{Edge: e, Gate: "shape"}, Mode: reconcile.ObserveOnly},
			{Binding: reconcile.Binding{Edge: e, Gate: "survey", BindingIndex: 1}, Mode: reconcile.Expensive, Remedy: &result.Remedy{Command: "sample survey 7", RequiredAuthority: "operator"}},
		}}
}

func TestReadOnlyRoute(t *testing.T) {
	s := snapshot()
	calls, checks := 0, 0
	route := Route(func(ctx context.Context, r *transport.Request) (*transport.Response, error) {
		calls++
		if r.Type != "request" || r.Component != "daemon" || r.RequestID == "" {
			t.Fatalf("invalid request %+v", r)
		}
		resp := &transport.Response{RequestID: r.RequestID, Type: transport.TypeResponse}
		switch r.Method {
		case "reconcile_snapshot_v1":
			p, err := daemonproto.DecodeReconcileSnapshotParams(r.Params)
			if err != nil || p.Entity != s.Entity {
				t.Fatalf("%+v %v", p, err)
			}
			resp.Result, err = json.Marshal(s)
			return resp, err
		case "reconcile_observe_gate_v1":
			if _, ok := ctx.Deadline(); !ok || r.Deadline == "" {
				t.Fatal("no gate deadline")
			}
			p, err := daemonproto.DecodeReconcileObserveParams(r.Params)
			if err != nil {
				return nil, err
			}
			if err = s.CheckObservation(p.Observation); err != nil {
				return nil, err
			}
			checks++
			v := result.Violation{Type: "gap", Description: "missing", Severity: "HIGH", Remedy: &result.Remedy{Command: "inspect", RequiredAuthority: "agent"}}
			verdict := result.Result{GateName: p.Gate, Violations: []result.Violation{v}}
			resp.Result, err = json.Marshal(daemonproto.ReconcileObserveResult{Observation: p.Observation, Result: verdict})
			return resp, err
		default:
			t.Fatalf("unexpected operation %s", r.Method)
			return nil, nil
		}
	})
	out, err := reconcile.Run(t.Context(), reconcile.Request{Entity: s.Entity, Target: "ready"}, route)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || checks != 1 || len(out.Items) != 2 || out.Items[0].Remedy.RequiredAuthority != "agent" || out.Items[1].Remedy.RequiredAuthority != "operator" {
		t.Fatalf("%+v calls=%d checks=%d", out, calls, checks)
	}
}

func TestRejectUnsafeObservation(t *testing.T) {
	s := snapshot()
	o := reconcile.Observation{Identity: s.Identity, Binding: s.Bindings[0].Binding}
	p := daemonproto.ReconcileObserveParams{Observation: o, ObserveOnly: true}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, mutant := range []string{
		strings.Replace(string(raw), `"observe_only":true`, `"observe_only":false`, 1),
		strings.Replace(string(raw), `,"observe_only":true`, "", 1),
		strings.Replace(string(raw), `"binding_index":0,`, "", 1),
		strings.Replace(string(raw), `"binding_index":0`, `"binding_index":null`, 1),
	} {
		if _, err := daemonproto.DecodeReconcileObserveParams([]byte(mutant)); err == nil {
			t.Errorf("accepted %s", mutant)
		}
	}
	for _, change := range []func(*reconcile.Observation){
		func(x *reconcile.Observation) { x.Binding = s.Bindings[1].Binding },
		func(x *reconcile.Observation) { x.BindingIndex++ },
		func(x *reconcile.Observation) { x.Revision = "stale" },
		func(x *reconcile.Observation) { x.Entity.ID = "other" },
	} {
		forged := o
		change(&forged)
		if err := s.CheckObservation(forged); err == nil {
			t.Fatalf("allowed %+v", forged)
		}
	}
}

func TestObservationResponseIdentityAndDisposition(t *testing.T) {
	s := snapshot()
	o := reconcile.Observation{Identity: s.Identity, Binding: s.Bindings[0].Binding}
	p := daemonproto.ReconcileObserveParams{Observation: o, ObserveOnly: true}
	raw, err := json.Marshal(daemonproto.ReconcileObserveResult{Observation: o, Result: result.Result{GateName: o.Gate, Passed: true}})
	if err != nil {
		t.Fatal(err)
	}
	for _, mutant := range []string{
		strings.Replace(string(raw), `"passed":true,`, "", 1),
		strings.Replace(string(raw), `"passed":true`, `"passed":null`, 1),
		strings.Replace(string(raw), `"passed":true`, `"passed":true,"passed":false`, 1),
		strings.Replace(string(raw), `"revision":"1"`, `"revision":"2"`, 1),
	} {
		if _, err := daemonproto.DecodeReconcileObserveResult([]byte(mutant), p); err == nil {
			t.Errorf("accepted %s", mutant)
		}
	}
	cause := daemonproto.Error(transport.ProtocolCodeForbidden, "private")
	refusal, ok := errors.AsType[*reconcile.Refusal](routeError(cause))
	if !ok || refusal.Reason != "access_denied" || !errors.Is(refusal, cause) {
		t.Fatalf("lost refusal: %v", refusal)
	}
}
