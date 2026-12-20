package reconcile

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/result"
)

const flow = `process: {name: flow}
initial: root
states:
  - {name: root}
  - {name: cold}
  - {name: blue}
  - {name: amber}
  - {name: ready, terminal: true, terminal_kind: success}
  - {name: other}
transitions:
  - {from: root, to: [cold, other]}
  - {from: cold, to: [cold, blue, amber]}
  - {from: amber, to: [cold, ready]}
  - {from: blue, to: [ready]}
gates: {shape: {}, survey: {}, seal: {}}
gate_bindings:
  - {transition: {from: cold, to: amber}, gate: shape}
  - {transition: {from: cold, to: amber}, gate: survey}
  - {transition: {from: cold, to: blue}, gate: seal}
  - {transition: {from: amber, to: ready}, gate: seal}
`

type owner struct {
	record   entity.Record
	history  []entity.Transition
	snapshot Snapshot
	calls    []string
	check    func(context.Context, string) (result.Result, error)
}

func fixture() *owner {
	ref := entity.Ref{Kind: "sample", ID: "7"}
	f := &owner{
		record: entity.Record{Ref: ref, Lifecycle: "cold", Version: "1"},
		snapshot: Snapshot{
			Identity:    Identity{Entity: ref, Revision: "1", DefinitionSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(flow)))},
			ProcessName: "flow", ProcessYAML: flow,
		},
	}
	for i, name := range []string{"shape", "survey"} {
		f.snapshot.Bindings = append(f.snapshot.Bindings, Declaration{Binding: Binding{Edge: Edge{"cold", "amber"}, BindingIndex: i, Gate: name}, Mode: ObserveOnly})
	}
	return f
}

func (f *owner) Snapshot(_ context.Context, ref entity.Ref) (Snapshot, error) {
	if ref != f.record.Ref {
		return Snapshot{}, entity.ErrNotFound
	}
	s := f.snapshot
	s.Current = string(f.record.Lifecycle)
	s.Revision = f.record.Version
	return s, nil
}

func (f *owner) ObserveGate(ctx context.Context, o Observation) (result.Result, error) {
	f.calls = append(f.calls, o.Gate)
	if f.check != nil {
		return f.check(ctx, o.Gate)
	}
	return result.Result{Passed: true, GateName: o.Gate}, nil
}

func (f *owner) report(t *testing.T) *Report {
	t.Helper()
	before := f.record
	r, err := Run(t.Context(), Request{Entity: before.Ref, Target: "ready"}, f)
	if err != nil {
		t.Fatal(err)
	}
	after, err := f.Snapshot(t.Context(), before.Ref)
	if err != nil || after.Current != string(before.Lifecycle) || after.Revision != before.Version || !reflect.DeepEqual(f.record, before) || len(f.history) != 0 {
		t.Fatal("observation changed the entity")
	}
	if r.Next == nil || *r.Next != (Edge{"cold", "amber"}) || r.Status != "next_transition" {
		t.Fatalf("route %+v", r)
	}
	return r
}

func TestReconcileDoesNotEvaluateExpensiveGate(t *testing.T) {
	for i := range 2 {
		f := fixture()
		d := &f.snapshot.Bindings[i]
		remedy := result.Remedy{Command: "sample inspect 7", RequiredAuthority: result.AuthorityOperator}
		d.Mode, d.Remedy = Expensive, &remedy
		r := f.report(t)
		if slices.Contains(f.calls, d.Gate) || !slices.Equal(f.calls, []string{f.snapshot.Bindings[1-i].Gate}) {
			t.Fatalf("calls %v, expensive %q must have zero invocations", f.calls, d.Gate)
		}
		if len(r.Items) != 1 || r.Items[0].Gate != d.Gate || r.Items[0].Kind != "not_evaluated" || r.Items[0].Reason != "expensive" || !reflect.DeepEqual(r.Items[0].Remedy, &remedy) {
			t.Fatalf("items %+v", r.Items)
		}
	}
}

func TestReconcileReportsNextTransitionViolationsAsItems(t *testing.T) {
	f := fixture()
	f.check = func(_ context.Context, name string) (result.Result, error) {
		if name == "survey" {
			return result.Result{GateName: name, Passed: true}, nil
		}
		return result.Result{GateName: name, Violations: []result.Violation{
			{Type: "gap", Description: "missing", Severity: "HIGH", Remedy: &result.Remedy{Command: "sample inspect 7", RequiredAuthority: "agent"}},
			{Type: "range", Description: "outside", Severity: "LOW"},
		}}, nil
	}
	r := f.report(t)
	want := []Item{
		{Source: "gate", Kind: "violation", Gate: "shape", Type: "gap", Description: "missing", Severity: "HIGH", Remedy: &result.Remedy{Command: "sample inspect 7", RequiredAuthority: "agent"}},
		{Source: "gate", Kind: "violation", Gate: "shape", Type: "range", Description: "outside", Severity: "LOW"},
	}
	if !reflect.DeepEqual(r.Items, want) || !slices.Equal(f.calls, []string{"shape", "survey"}) {
		t.Fatalf("items %+v, calls %v", r.Items, f.calls)
	}
}

func TestReconcileEmptyWhenTransitionWouldPass(t *testing.T) {
	f := fixture()
	r := f.report(t)
	raw, err := json.Marshal(r)
	if err != nil || !strings.Contains(string(raw), `"items":[]`) || !slices.Equal(f.calls, []string{"shape", "survey"}) {
		t.Fatalf("%s calls %v err %v", raw, f.calls, err)
	}
}

func TestReconcileRejectsUnreachableTarget(t *testing.T) {
	for target, reason := range map[string]string{"other": "unreachable_target", "absent": "unknown_target"} {
		f := fixture()
		r, err := Run(t.Context(), Request{f.record.Ref, target}, f)
		var refusal *Refusal
		if r != nil || !errors.As(err, &refusal) || refusal.Reason != reason || len(f.calls) != 0 {
			t.Fatalf("%s: %+v %v", target, r, err)
		}
	}
}

func TestReconcileReportsGateErrorAsItem(t *testing.T) {
	for _, timeout := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			f := fixture()
			f.snapshot.ProcessYAML = flow + "  - {transition: {from: cold, to: amber}, gate: seal}\n"
			f.snapshot.DefinitionSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(f.snapshot.ProcessYAML)))
			f.snapshot.Bindings = append(f.snapshot.Bindings, Declaration{Binding: Binding{Edge{"cold", "amber"}, 2, "seal"}, Mode: ObserveOnly})
			f.check = func(ctx context.Context, name string) (result.Result, error) {
				if name == "survey" {
					if timeout {
						<-ctx.Done()
						return result.Result{}, ctx.Err()
					}
					return result.Result{}, errors.New("read failed")
				}
				return result.Result{GateName: name, Reason: "blocked"}, nil
			}
			r := f.report(t)
			reason, msg := "evaluation_error", "read failed"
			if timeout {
				reason, msg = "evaluation_deadline", context.DeadlineExceeded.Error()
			}
			if !slices.Equal(f.calls, []string{"shape", "survey", "seal"}) || len(r.Items) != 3 || r.Items[0].Kind != "rejected" || r.Items[2].Kind != "rejected" || r.Items[1].Kind != "not_evaluated" || r.Items[1].Reason != reason || r.Items[1].Diagnostic != msg {
				t.Fatalf("items %+v, calls %v", r.Items, f.calls)
			}
		})
	}
}

type countedGraph struct {
	*process.StateMachine
	probes int
	limit  int
	t      *testing.T
}

func (g *countedGraph) IsLegalTransition(a, b string) bool {
	g.probes++
	if g.probes > g.limit {
		g.t.Fatal("search exceeded V² probes")
	}
	return g.StateMachine.IsLegalTransition(a, b)
}
func TestReconcileTerminatesOnCyclicProcessDefinition(t *testing.T) {
	def, err := process.ParseAndValidate([]byte(flow), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"ready", "other"} {
		g := &countedGraph{StateMachine: process.NewStateMachine(def), limit: len(def.States) * len(def.States), t: t}
		edge, err := firstHop(t.Context(), g, "cold", target)
		if target == "ready" {
			if err != nil || edge == nil || edge.To != "amber" {
				t.Fatalf("edge %v: %v", edge, err)
			}
		} else if refusal, ok := errors.AsType[*Refusal](err); !ok || refusal.Reason != "unreachable_target" {
			t.Fatalf("unexpected result %v %v", edge, err)
		}
	}
}

func TestObservationEligibility(t *testing.T) {
	for _, mode := range []Mode{"", Expensive, "unknown", ObserveOnly} {
		f := fixture()
		d := f.snapshot.Bindings[0]
		d.Mode = mode
		f.snapshot.Bindings[0] = d
		if mode == ObserveOnly {
			f.snapshot.Bindings = append(f.snapshot.Bindings, d)
		}
		r := f.report(t)
		if len(r.Items) != 1 || r.Items[0].Reason != "invalid_declaration" || !slices.Equal(f.calls, []string{"survey"}) {
			t.Fatalf("%s: %+v %v", mode, r.Items, f.calls)
		}
	}
}

func TestReconcileAtTargetAndNoBindings(t *testing.T) {
	for _, target := range []string{"cold", "other"} {
		f := fixture()
		if target == "other" {
			f.record.Lifecycle = "root"
		}
		r, err := Run(t.Context(), Request{f.record.Ref, target}, f)
		if err != nil || len(r.Items) != 0 || len(f.calls) != 0 || (r.Next == nil) != (target == "cold") {
			t.Fatalf("%+v %v", r, err)
		}
	}
}

func TestReconcileIncompleteEvidence(t *testing.T) {
	for _, tc := range []struct {
		name    string
		verdict result.Result
		reason  string
	}{
		{"not applicable", result.Result{NotApplicable: true, Reason: "no input"}, ""},
		{"skipped", result.Result{Passed: true, EvaluationSkipped: true}, "evaluation_skipped"},
		{"invalid approval", result.Result{Passed: true, Violations: []result.Violation{{Description: "bad"}}}, "invalid_result"},
		{"invalid advice", result.Result{Violations: []result.Violation{{Description: "bad", Remedy: &result.Remedy{Command: "x"}}}}, "invalid_remedy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fixture()
			f.check = func(_ context.Context, name string) (result.Result, error) {
				if name == "survey" {
					return result.Result{Passed: true, GateName: name}, nil
				}
				v := tc.verdict
				v.GateName = name
				return v, nil
			}
			r := f.report(t)
			if tc.reason == "" {
				if len(r.Items) != 0 {
					t.Fatalf("%+v", r.Items)
				}
				return
			}
			if len(r.Items) != 1 || r.Items[0].Reason != tc.reason || r.Items[0].Remedy != nil {
				t.Fatalf("%+v", r.Items)
			}
			if tc.reason == "invalid_remedy" && r.Items[0].Description != "bad" {
				t.Fatal("lost rejection")
			}
		})
	}
}

func TestReconcileDiscardsPartialReport(t *testing.T) {
	f := fixture()
	stale := &Refusal{Reason: "snapshot_mismatch", Diagnostic: "refresh"}
	f.check = func(_ context.Context, name string) (result.Result, error) {
		if name == "survey" {
			return result.Result{}, stale
		}
		return result.Result{GateName: name, Reason: "blocked"}, nil
	}
	r, err := Run(t.Context(), Request{f.record.Ref, "ready"}, f)
	if r != nil || !errors.Is(err, stale) {
		t.Fatalf("mixed snapshot: %+v %v", r, err)
	}
}

func TestReconcileUniversalAndTerminalEdges(t *testing.T) {
	sm := process.NewStateMachineFromConfig(process.StatusConfig{
		States:   []string{"start", "next", "end", "exit"},
		Terminal: []string{"end", "next"}, Universal: []string{"exit"},
		Transitions: map[string][]string{"start": {"next"}, "next": {"exit"}},
	})
	for _, from := range []string{"start", "next", "end"} {
		edge, err := firstHop(t.Context(), sm, from, "exit")
		if from == "end" {
			if edge != nil || err == nil {
				t.Fatal("implicit terminal exit")
			}
		} else if err != nil || edge.To != "exit" {
			t.Fatalf("expected direct edge: %+v %v", edge, err)
		}
	}
}
