package worker

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

const evidenceWorkflow = `
process: {name: evidence}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: checked}
 - {name: inspected}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [checked]}
 - {from: checked, to: [inspected]}
 - {from: inspected, to: [done]}
`

const evidenceBinding = `gate_bindings:
 - {transition: {from: working, to: checked}, gate: first, on_unavailable: pass}
 - {transition: {from: checked, to: inspected}, gate: second, auto: true, on_unavailable: pass}
`

func TestWorkflowEvaluatedPassCompletion(t *testing.T) {
	for _, tc := range []struct {
		name, first, second, start string
		ungated, complete          bool
	}{
		{name: "early_pass", first: "pass", second: "inapplicable", complete: true},
		{name: "auto_pass", first: "inapplicable", second: "pass", complete: true},
		{name: "skips_only", first: "inapplicable", second: "skip"},
		{name: "waivers_only", first: "waiver", second: "waiver"},
		{name: "vacuous", first: "empty", second: "inapplicable"},
		{name: "gate_free", ungated: true, complete: true},
		{name: "terminal_start", start: "done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := &wfMockBackend{}
			engine := &wfMockEngine{}
			gates := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
				answer := tc.first
				if names[0] == "second" {
					answer = tc.second
				}
				return workflowEvidenceVerdict(t, names[0], answer)
			}}
			yaml := evidenceWorkflow
			if !tc.ungated {
				yaml += evidenceBinding
			}
			runner := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, gates)
			lease := &executor.TaskLease{TaskID: "fixture", LeaseToken: "lease", LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskSpec: json.RawMessage(`{}`), Workflow: &executor.WorkflowSpec{ProcessYAML: yaml, StartState: tc.start}}
			err := runner.RunWorkflow(t.Context(), lease)
			if tc.complete {
				if err != nil || len(backend.completeCalls) != 1 || len(backend.escalateCalls) != 0 || len(backend.failCalls) != 0 {
					t.Fatalf("wanted one completion, got completions=%d escalations=%d failures=%d err=%v", len(backend.completeCalls), len(backend.escalateCalls), len(backend.failCalls), err)
				}
				return
			}
			var handled *executor.HandledRunError
			if !errors.As(err, &handled) || len(backend.completeCalls) != 0 || len(backend.escalateCalls) != 1 || len(backend.failCalls) != 0 {
				t.Fatalf("wanted one escalation, got completions=%d escalations=%d failures=%d err=%v", len(backend.completeCalls), len(backend.escalateCalls), len(backend.failCalls), err)
			}
			if event := backend.escalateCalls[0].event; event.Reason != "NO_EVALUATED_GATE_PASS" || event.Metadata["reason"] != event.Reason || event.Question == "" {
				t.Fatalf("missing structured evidence escalation: %+v", event)
			}
		})
	}
}

func workflowEvidenceVerdict(t *testing.T, name, answer string) (*gate.RunResult, error) {
	t.Helper()
	result := &gate.RunResult{Accepted: true}
	switch answer {
	case "empty":
	case "waiver":
		return nil, &gate.EvaluationError{Reason: "provider_unavailable"}
	case "inapplicable":
		result.Merge(gate.GateResult{GateName: name, NotApplicable: true, Reason: "fixture inapplicability"})
	case "pass":
		return approveResult(name), nil
	case "skip":
		gr := gate.GateResult{GateName: name, Passed: true}
		if err := json.Unmarshal([]byte(`{"evaluation_skipped":true}`), &gr); err != nil {
			t.Fatal(err)
		}
		result.Merge(gr)
	default:
		t.Fatalf("unexpected gate answer %q", answer)
	}
	return result, nil
}

type resumeEvidenceBackend struct {
	resumeMockBackend
	audits   []executor.GateEvaluationRecord
	auditErr error
}

func (b *resumeEvidenceBackend) RecordGateEvaluation(_ context.Context, r executor.GateEvaluationRecord) error {
	b.audits = append(b.audits, r)
	return b.auditErr
}

func TestWorkflowCheckpointEvaluatedPassCompletion(t *testing.T) {
	for _, tc := range []struct {
		name, answer                    string
		prior, legacy, refuse, complete bool
	}{
		{name: "settled_zero"},
		{name: "previous_stage_pass", prior: true, complete: true},
		{name: "fresh_skip", answer: "inapplicable"},
		{name: "fresh_pass", answer: "pass", complete: true},
		{name: "unacknowledged_pass", answer: "pass", refuse: true},
		{name: "legacy_workflow", legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cp := validCheckpoint(t)
			payload := map[string]any{"root": cp.WorkspacePath, "task_id": cp.TaskID}
			if !tc.legacy {
				evidence := map[string]any{"version": 1, "evaluated_pass": tc.prior}
				if tc.answer == "pass" {
					evidence["effort"] = "high"
				}
				payload["completion_evidence"] = evidence
			}
			var err error
			cp.StageOutput, err = json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			cp.GateNames = []string{"first"}
			verdict, _ := workflowEvidenceVerdict(t, "first", "inapplicable")
			cp.PassedGates = verdict.Results
			if tc.answer != "" {
				cp.GateNames = append(cp.GateNames, "second")
			}
			store := newResumeMockCheckpointStore()
			store.add(cp)
			backend := &resumeEvidenceBackend{}
			if tc.refuse {
				backend.auditErr = errors.New("fixture audit refused")
			}
			gates := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
				verdict, err := workflowEvidenceVerdict(t, names[0], tc.answer)
				if tc.answer == "pass" {
					verdict.Results[0].Evidence = json.RawMessage(`{"fixture":true}`)
				}
				return verdict, err
			}}
			loop := newWorkerLoopForResume(backend, gates, store)
			err = loop.processCheckpoint(t.Context(), &cp)
			if tc.answer != "" {
				want := ""
				if tc.answer == "pass" {
					want = "high"
				}
				if len(backend.audits) != 1 || backend.audits[0].Effort != want {
					t.Fatalf("resumed audits %+v", backend.audits)
				}
			}
			complete, escalate := len(backend.completeCalls), len(backend.escalateCalls)
			switch {
			case tc.complete:
				if err != nil || complete != 1 || escalate != 0 {
					t.Fatalf("wanted one completion, got complete=%d escalate=%d err=%v", complete, escalate, err)
				}
				for _, result := range backend.lastCompleteResult.GateResults {
					if len(result.Evidence) != 0 {
						t.Fatalf("checkpoint-only completion issued gate evidence: %+v", result)
					}
				}
			case tc.legacy || tc.refuse:
				if err == nil || complete != 0 || escalate != 0 || store.count() != 1 {
					t.Fatalf("wanted retained recovery, got complete=%d escalate=%d checkpoints=%d err=%v", complete, escalate, store.count(), err)
				}
			default:
				if complete != 0 || escalate != 1 || backend.escalateCalls[0].event.Reason != "NO_EVALUATED_GATE_PASS" || store.count() != 0 {
					t.Fatalf("wanted evidence escalation, got complete=%d escalate=%d checkpoints=%d err=%v", complete, escalate, store.count(), err)
				}
			}
		})
	}
}
