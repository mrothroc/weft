//go:build unix

package worker

import (
	"context"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

func TestTrustWorkflowUnavailableOutcome(t *testing.T) {
	const name = "optional_fixture"
	for _, policy := range []string{"", "fail", "allow_if_unresolved"} {
		label := policy
		if label == "" {
			label = "omitted"
		}
		t.Run(label, func(t *testing.T) {
			f := newTrustWorkspace(t, true)
			b := &trustBackend{}
			e := &trustEngine{}
			f.lease.Workflow.ProcessYAML += "gates:\n  " + name + ": {}\ngate_bindings:\n - transition: {from: working, to: delivered}\n   gate: " + name + "\n   allow_unresolved: fixture has no evaluator\n"
			if policy != "" {
				f.lease.Workflow.ProcessYAML += "   on_unavailable: " + policy + "\n"
			}
			gates := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
				if len(names) != 1 || names[0] != name {
					t.Fatalf("gate call=%v", names)
				}
				return nil, &gate.EvaluationError{Reason: "provider_unavailable", Class: gate.UnavailabilityUnresolved}
			}}
			err := trustRun(t, f, b, e, f.provider, gates)
			action := "escalate"
			if policy == "fail" {
				action = "fail"
			}
			if policy == "allow_if_unresolved" {
				action = "pass"
			}
			if len(b.auditRecords) != 1 {
				t.Fatalf("gate %s missing acknowledged audit: %v", name, b.auditRecords)
			}
			row := b.auditRecords[0]
			if row.GateName != name || row.Outcome != "unavailable" || row.Passed || row.PolicyAction != action || row.UnavailabilityClass != gate.UnavailabilityUnresolved {
				t.Errorf("gate %s audit=%+v", name, row)
			}
			if action == "pass" {
				if !isHandledOutcome(err) || len(b.results) != 0 || trustHasState(b.states, "delivered") ||
					len(b.escalateCalls) != 1 || b.escalateCalls[0].event.Reason != executor.EscalationReasonNoEvaluatedGatePass {
					t.Fatalf("waiver-only run crossed completion boundary: err=%v results=%v states=%v", err, b.results, b.states)
				}
				return
			}
			if len(b.results) != 0 || trustHasState(b.states, "delivered") {
				t.Errorf("gate %s policy=%s did not block Complete/forbidden edge: results=%d states=%v", name, action, len(b.results), b.states)
			}
			if action == "escalate" {
				if len(b.escalateCalls) != 1 || err == nil {
					t.Errorf("gate %s missing default escalation: err=%v events=%v", name, err, b.escalateCalls)
				} else {
					event := b.escalateCalls[0].event
					if event.Metadata["gate_name"] != name || event.Metadata["policy_action"] != action || !strings.Contains(event.Question, name) {
						t.Errorf("gate %s escalation failed to name gate/action: %+v", name, event)
					}
				}
			} else if len(b.reasons) != 1 || !strings.Contains(b.reasons[0], name) {
				t.Errorf("gate %s explicit fail missing named terminal failure: %v", name, b.reasons)
			}
			t.Logf("characterization: gate=%s action=%s blocks and names gate", name, action)
		})
	}
}
