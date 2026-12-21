package worker

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

func TestUnavailableCompletionAcknowledgmentAndSnapshot(t *testing.T) {
	state := &workflowCompletion{budget: executor.NewRevisionBudget(2)}
	backend := &observingCompletionBackend{observe: func() {}}
	w := NewWorkflowRunner(backend, nil, nil, nil)
	w.completion = state
	for _, row := range []executor.GateEvaluationRecord{
		{GateName: "first", FromState: "working", ToState: "checking", Attempt: 1, Outcome: "unavailable", UnavailabilityClass: gate.UnavailabilityUnresolved, UnavailableReason: "provider_unavailable", PolicyAction: "pass"},
		{GateName: "first", FromState: "working", ToState: "checking", Attempt: 2, Outcome: "unavailable", UnavailabilityClass: gate.UnavailabilityUnavailable, UnavailableReason: "transport_failure", PolicyAction: "pass"},
		{GateName: "second", FromState: "checking", ToState: "done", Attempt: 1, Outcome: "unavailable", UnavailabilityClass: gate.UnavailabilityUnresolved, UnavailableReason: "provider_unavailable", PolicyAction: "pass"},
	} {
		if err := w.recordEvaluation(context.Background(), row, nil); err != nil {
			t.Fatal(err)
		}
	}
	snapshot := state.summary()
	if len(snapshot.UnavailableGates) != 3 || snapshot.UnavailableGates[1].Attempt != 2 || snapshot.UnavailableGates[2].FromState != "checking" {
		t.Fatalf("lost stage/attempt facts: %+v", snapshot)
	}
	before := append([]executor.UnavailableGateSummary(nil), snapshot.UnavailableGates...)
	state.unavailableGates[0].GateName = "mutated"
	if !reflect.DeepEqual(snapshot.UnavailableGates, before) {
		t.Fatal("summary aliases invocation state")
	}
	snapshot.UnavailableGates[1].PolicyAction = "mutated"
	if state.unavailableGates[1].PolicyAction != "pass" {
		t.Fatal("reporter can mutate invocation state")
	}
	backend.writeErr = errors.New("audit refused")
	if err := w.recordEvaluation(context.Background(), executor.GateEvaluationRecord{Outcome: "unavailable", GateName: "unacknowledged"}, nil); err == nil {
		t.Fatal("audit refusal ignored")
	}
	if len(state.unavailableGates) != 3 || state.gateEvaluations != 3 {
		t.Fatalf("collected unacknowledged audit: %+v", state)
	}
}

type disclosureBackend struct {
	completionBackend
	auditFailure error
}

func (b *disclosureBackend) RecordGateEvaluation(ctx context.Context, r executor.GateEvaluationRecord) error {
	if b.auditFailure != nil {
		return b.auditFailure
	}
	return b.wfMockBackend.RecordGateEvaluation(ctx, r)
}

func TestUnavailablePolicyDisclosureLogsAndDiagnostics(t *testing.T) {
	for _, policy := range []string{"allow_if_unresolved", "fail", "escalate"} {
		for _, refused := range []bool{false, true} {
			t.Run(policy+map[bool]string{false: "/ack", true: "/refused"}[refused], func(t *testing.T) {
				var logs bytes.Buffer
				old := slog.Default()
				slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
				t.Cleanup(func() { slog.SetDefault(old) })
				backend := &disclosureBackend{}
				if refused {
					backend.auditFailure = errors.New("audit refused")
				}
				engine := &wfMockEngine{}
				gates := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
					if names[0] == "confirm" {
						return approveResult(names[0]), nil
					}
					return nil, &gate.EvaluationError{Reason: "provider_unavailable", Class: gate.UnavailabilityUnresolved}
				}}
				w := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, gates)
				yaml := unavailableProcess + "   on_unavailable: " + policy + "\n"
				if policy == "allow_if_unresolved" {
					yaml += " - transition: {from: working, to: checked}\n   gate: confirm\n"
				}
				lease := &executor.TaskLease{LeaseToken: "fixture", LeaseGeneration: "1", TaskID: "fixture", LeaseTimeout: time.Minute, TaskSpec: []byte(`{}`), Workflow: &executor.WorkflowSpec{ProcessYAML: yaml}}
				err := w.RunWorkflow(context.Background(), lease)
				text := logs.String()
				if refused {
					if err == nil || strings.Contains(text, "no gate verdict was obtained") {
						t.Fatalf("policy logged before acknowledgment: err=%v logs=%s", err, text)
					}
					return
				}
				action := policy
				if policy == "allow_if_unresolved" {
					action = "pass"
				}
				for _, field := range []string{`"level":"WARN"`, `"gate_name":"remote_check"`, `"unavailability_class":"unresolved"`, `"policy_action":"` + action + `"`, "no gate verdict was obtained"} {
					if !strings.Contains(text, field) {
						t.Errorf("missing %s: %s", field, text)
					}
				}
				if action == "pass" {
					if err != nil {
						t.Fatal(err)
					}
					for _, field := range []string{`"msg":"workflow completed"`, `"unavailable_gates":[`, `"unavailable_reason":"provider_unavailable"`} {
						if !strings.Contains(text, field) {
							t.Errorf("completion log omitted %s: %s", field, text)
						}
					}
					facts := backend.results["fixture"].Completion.UnavailableGates
					if len(facts) != 1 || facts[0].GateName != "remote_check" {
						t.Fatalf("completion facts=%+v", facts)
					}
				} else {
					diagnostic := ""
					if action == "fail" {
						if err == nil {
							t.Fatal("unavailable fail returned success")
						}
						diagnostic = err.Error()
					} else {
						if len(backend.escalateCalls) != 1 {
							t.Fatalf("escalate calls=%v", backend.escalateCalls)
						}
						event := backend.escalateCalls[0].event
						if event.Question != "Gate unavailable at remote_check. Class unresolved. Cause provider_unavailable. Policy escalate. How should evaluation be restored?" {
							t.Errorf("unavailable question=%q", event.Question)
						}
						diagnostic = event.Question + " unavailability_class=" + event.Metadata["unavailability_class"] + " policy_action=" + event.Metadata["policy_action"]
					}
					for _, field := range []string{"remote_check", "unavailability_class=unresolved", "policy_action=" + action} {
						if !strings.Contains(diagnostic, field) {
							t.Errorf("diagnostic omitted %s: %s", field, diagnostic)
						}
					}
				}
				wantRecords := 1
				if action == "pass" {
					wantRecords++
				}
				if len(backend.auditRecords) != wantRecords || backend.auditRecords[0].Passed || backend.auditRecords[0].Outcome != "unavailable" {
					t.Fatalf("fabricated verdict: %+v", backend.auditRecords)
				}
			})
		}
	}
}

func TestUnavailableCompletionAcrossStagesAndAttempts(t *testing.T) {
	backend := &completionBackend{}
	engine := &wfMockEngine{}
	verdictCalls := 0
	gates := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		if names[0] == "verdict" {
			verdictCalls++
			if verdictCalls > 1 {
				return approveResult(names[0]), nil
			}
			return &gate.RunResult{Violations: []gate.Violation{{Description: "revise"}}}, nil
		}
		return nil, &gate.EvaluationError{Reason: "provider_unavailable", Class: gate.UnavailabilityUnresolved}
	}}
	workflow := `process: {name: disclosure}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: checking, executor_action: execute}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [checking]}
 - {from: checking, to: [done]}
gate_bindings:
 - transition: {from: working, to: checking}
   gate: first_optional
   on_unavailable: allow_if_unresolved
 - transition: {from: working, to: checking}
   gate: verdict
 - transition: {from: checking, to: done}
   gate: second_optional
   on_unavailable: allow_if_unresolved
`
	w := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, gates)
	lease := &executor.TaskLease{LeaseToken: "fixture", LeaseGeneration: "1", TaskID: "fixture", LeaseTimeout: time.Minute, TaskSpec: []byte(`{}`), Contract: executor.TaskContract{RevisionBudget: 2}, Workflow: &executor.WorkflowSpec{ProcessYAML: workflow}}
	if err := w.RunWorkflow(context.Background(), lease); err != nil {
		t.Fatal(err)
	}
	facts := backend.results["fixture"].Completion.UnavailableGates
	if len(facts) != 3 {
		t.Fatalf("lost acknowledged unavailable stages/attempts: %+v", facts)
	}
	for i, want := range []struct {
		name, from, to string
		attempt        int
	}{{"first_optional", "working", "checking", 1}, {"first_optional", "working", "checking", 2}, {"second_optional", "checking", "done", 1}} {
		got := facts[i]
		if got.GateName != want.name || got.FromState != want.from || got.ToState != want.to || got.Attempt != want.attempt || got.PolicyAction != "pass" {
			t.Errorf("fact %d=%+v want %+v", i, got, want)
		}
	}
}
