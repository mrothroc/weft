package worker

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

func TestReasonScopedUnavailableActions(t *testing.T) {
	for _, class := range []gate.UnavailabilityClass{gate.UnavailabilityUnresolved, gate.UnavailabilityUnavailable, "", "unknown"} {
		t.Run(string(class), func(t *testing.T) {
			b := &auditBackend{}
			g := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
				return nil, &gate.EvaluationError{Reason: "provider_unavailable", Class: class}
			}}
			w := NewWorkflowRunner(b, func(string) (executor.RuntimeEngine, error) { return &wfMockEngine{}, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, g)
			err := w.RunWorkflow(context.Background(), &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task", TaskSpec: []byte("{}"), Workflow: &executor.WorkflowSpec{ProcessYAML: unavailableProcess + "   on_unavailable: allow_if_unresolved\n"}})
			if !isHandledOutcome(err) || len(b.records) != 1 {
				t.Fatalf("err=%v records=%+v", err, b.records)
			}
			wantClass := gate.UnavailabilityUnavailable
			wantAction := "escalate"
			if class == gate.UnavailabilityUnresolved {
				wantClass = class
				wantAction = "pass"
			}
			r := b.records[0]
			if r.UnavailabilityClass != wantClass || r.PolicyAction != wantAction || r.Passed || r.Outcome != "unavailable" {
				t.Fatalf("record=%+v", r)
			}
			if len(b.escalateCalls) != 1 || len(b.completeCalls) != 0 {
				t.Fatalf("backend=%+v", b)
			}
			if wantAction == "pass" {
				if b.escalateCalls[0].event.Reason != executor.EscalationReasonNoEvaluatedGatePass {
					t.Fatal(b.escalateCalls)
				}
			} else {
				if b.escalateCalls[0].event.Metadata["unavailability_class"] != string(wantClass) {
					t.Fatal(b.escalateCalls)
				}
			}
		})
	}
}

func TestReasonScopedPassAuditsBeforeContinuing(t *testing.T) {
	for _, auditFailure := range []bool{false, true} {
		t.Run(fmt.Sprint(auditFailure), func(t *testing.T) {
			b := &auditBackend{}
			if auditFailure {
				b.recordErr = errors.New("audit unavailable")
			}
			calls := 0
			g := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
				calls++
				if names[0] == "remote_check" {
					return nil, &gate.EvaluationError{Reason: "provider_unavailable", Class: gate.UnavailabilityUnresolved}
				}
				if len(b.records) != 1 || b.records[0].PolicyAction != "pass" {
					t.Fatal("advanced before audit")
				}
				return approveResult(names[0]), nil
			}}
			p := &wfMockProvisioner{rootDir: t.TempDir()}
			w := NewWorkflowRunner(b, func(string) (executor.RuntimeEngine, error) { return &wfMockEngine{}, nil }, p, g)
			yaml := unavailableProcess + "   on_unavailable: allow_if_unresolved\n - transition: {from: working, to: checked}\n   gate: second\n"
			err := w.RunWorkflow(context.Background(), &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task", TaskSpec: []byte("{}"), Workflow: &executor.WorkflowSpec{ProcessYAML: yaml}})
			if auditFailure {
				if err == nil || calls != 1 || len(b.completeCalls) != 0 || p.cleanedUp != 0 {
					t.Fatalf("err=%v calls=%d backend=%+v", err, calls, b)
				}
			} else if err != nil || calls != 2 || len(b.records) != 2 || len(b.completeCalls) != 1 {
				t.Fatalf("err=%v calls=%d backend=%+v", err, calls, b)
			}
		})
	}
}
