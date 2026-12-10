//go:build unix

package worker

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

func runPoolEngineTerminal(t *testing.T, workflow bool, engineError error) *poolEffectBackend {
	t.Helper()
	lease := &executor.TaskLease{Run: fixtureRun("pool-token", "1"), TaskID: "pool-task", ExecutionID: "pool-execution", LeaseToken: "pool-token", LeaseGeneration: "1", LeaseTimeout: 5 * time.Minute, RequiredEngine: "fixture", TaskSpec: []byte(`{}`)}
	if workflow {
		lease.Workflow = &executor.WorkflowSpec{ProcessYAML: poolEffectWorkflow}
	}
	if lease.Run.Placement != "pool" {
		t.Fatal("fixture does not use pool placement")
	}
	backend := &poolEffectBackend{lease: lease, polled: make(chan struct{})}
	runPoolEffects(t, backend, poolEffectProvisioner{trace: &backend.trace, root: t.TempDir()}, poolEffectEngine{trace: &backend.trace, err: engineError}, approvingGates())
	return backend
}

func TestWorkerLoopEngineEscalationHumanReview(t *testing.T) {
	for _, workflow := range []bool{false, true} {
		t.Run(map[bool]string{false: "flat", true: "workflow"}[workflow], func(t *testing.T) {
			backend := runPoolEngineTerminal(t, workflow, &executor.EscalationError{Question: "fixture human decision"})
			trace := backend.trace.snapshot()
			terminalCount := 0
			for _, op := range trace {
				if op == "escalate" || op == "fail" || op == "complete" {
					terminalCount++
				}
			}
			if terminalCount != 1 || !slices.Contains(trace, "escalate") || !slices.Contains(trace, "terminal:ack") || backend.escalation == nil {
				t.Fatalf("pool escalation became another terminal: trace=%v fail=%q", trace, backend.failReason)
			}
			if backend.escalation.Question != "fixture human decision" || backend.escalation.Reason != executor.EscalationReasonHumanReviewRequest {
				t.Fatalf("human review context lost: %+v", backend.escalation)
			}
		})
	}
}

func TestWorkerLoopEngineFailureControl(t *testing.T) {
	for _, workflow := range []bool{false, true} {
		t.Run(map[bool]string{false: "flat", true: "workflow"}[workflow], func(t *testing.T) {
			backend := runPoolEngineTerminal(t, workflow, errors.New("fixture engine crash"))
			trace := backend.trace.snapshot()
			terminalCount := 0
			for _, op := range trace {
				if op == "escalate" || op == "fail" || op == "complete" {
					terminalCount++
				}
			}
			if terminalCount != 1 || !slices.Contains(trace, "fail") || !slices.Contains(trace, "terminal:ack") || backend.escalation != nil {
				t.Fatalf("ordinary engine failure changed: %v", trace)
			}
			expected := "ENGINE_CRASH: fixture engine crash"
			if workflow {
				expected = `WORKFLOW_FAILED: engine execute at state "working" attempt 0: fixture engine crash`
			}
			if !strings.Contains(backend.failReason, expected) {
				t.Fatalf("failure classification changed: %q want %q", backend.failReason, expected)
			}
		})
	}
}
