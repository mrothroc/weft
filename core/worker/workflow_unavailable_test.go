package worker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
)

const unavailableProcess = `
process: {name: availability}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: checked, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [checked]}
gate_bindings:
 - transition: {from: working, to: checked}
   gate: remote_check
`

type auditBackend struct {
	wfMockBackend
	records   []executor.GateEvaluationRecord
	recordErr error
}

func (b *auditBackend) RecordGateEvaluation(_ context.Context, r executor.GateEvaluationRecord) error {
	if b.recordErr != nil {
		return b.recordErr
	}
	b.records = append(b.records, r)
	return nil
}

func TestUnavailableDefaultEscalation(t *testing.T) {
	for _, auditFailure := range []bool{false, true} {
		t.Run(map[bool]string{false: "acknowledged", true: "audit_failure"}[auditFailure], func(t *testing.T) {
			b := &auditBackend{}
			if auditFailure {
				b.recordErr = errors.New("disk unavailable")
			}
			p := &wfMockProvisioner{rootDir: t.TempDir()}
			e := &wfMockEngine{}
			g := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
				return nil, &gate.EvaluationError{Reason: "transport_failure", Err: errors.New("connection refused")}
			}}
			w := NewWorkflowRunner(b, func(string) (executor.RuntimeEngine, error) { return e, nil }, p, g)
			lease := &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute,
				TaskID:         "task",
				LeaseToken:     "task",
				TaskSpec:       []byte("{}"),
				RequiredEngine: "codex",
				Contract:       executor.TaskContract{Model: "openrouter/deepseek/deepseek-v4.1-flash:nitro"},
				Workflow:       &executor.WorkflowSpec{ProcessYAML: unavailableProcess},
			}
			err := w.RunWorkflow(context.Background(), lease)
			if auditFailure {
				if err == nil || !strings.Contains(err.Error(), "audit") {
					t.Fatalf("want audit error, got %v", err)
				}
				if len(b.escalateCalls) != 0 {
					t.Fatal("escalated without audit")
				}
			} else {
				if !isHandledOutcome(err) {
					t.Fatal(err)
				}
				if len(b.records) != 1 || b.records[0].Outcome != "unavailable" || b.records[0].PolicyAction != "escalate" {
					t.Fatalf("records %+v", b.records)
				}
				if len(b.escalateCalls) != 1 {
					t.Fatalf("escalations %+v", b.escalateCalls)
				}
				event := b.escalateCalls[0].event
				if event.Reason != "GATE_UNAVAILABLE" || event.Metadata["resume_start_state"] != "" || !strings.Contains(event.Question, "transport_failure") {
					t.Fatalf("event %+v", event)
				}
				// The gate-unavailable escalation records the engine and model
				// of the escalated run, so a redispatch can put them back on the lease.
				if got := event.Metadata["engine"]; got != lease.RequiredEngine {
					t.Fatalf("metadata engine = %q, want %q (metadata %v)", got, lease.RequiredEngine, event.Metadata)
				}
				if got := event.Metadata["model"]; got != lease.Contract.Model {
					t.Fatalf("metadata model = %q, want %q (metadata %v)", got, lease.Contract.Model, event.Metadata)
				}
			}
			if p.cleanedUp != 0 || len(b.completeCalls) != 0 || len(b.failCalls) != 0 || e.executeCalls != 1 {
				t.Fatalf("cleanup=%d completed=%v failed=%v execute=%d", p.cleanedUp, b.completeCalls, b.failCalls, e.executeCalls)
			}
		})
	}
}

func TestVerdictAuditSchema(t *testing.T) {
	for _, passed := range []bool{false, true} {
		b := &auditBackend{}
		w := NewWorkflowRunner(b, nil, nil, nil)
		if err := w.recordWorkflowGateEvaluation(context.Background(), &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task"}, "from", "to", "check", 0, &gate.RunResult{Accepted: passed, Reason: "fixture verdict"}, nil); err != nil {
			t.Fatal(err)
		}
		if len(b.records) != 1 {
			t.Fatal("missing record")
		}
		r := b.records[0]
		want := "rejected"
		if passed {
			want = "passed"
		}
		if r.SchemaVersion != 1 || r.EvaluationID == "" || r.Outcome != want || r.PolicyAction != "none" || r.GateReason != "fixture verdict" {
			t.Fatalf("unexpected verdict record: %+v", r)
		}
	}
}

func TestUnavailableActions(t *testing.T) {
	for _, auto := range []bool{false, true} {
		for _, policy := range []string{"escalate", "fail", "pass"} {
			for _, auditFailure := range []bool{false, true} {
				t.Run(fmt.Sprintf("auto=%v/%s/audit_failure=%v", auto, policy, auditFailure), func(t *testing.T) {
					b := &auditBackend{}
					if auditFailure {
						b.recordErr = errors.New("audit write failed")
					}
					p := &wfMockProvisioner{rootDir: t.TempDir()}
					e := &wfMockEngine{}
					calls := 0
					g := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
						calls++
						return nil, &gate.EvaluationError{Reason: "transport_failure", Err: errors.New("refused")}
					}}
					w := NewWorkflowRunner(b, func(string) (executor.RuntimeEngine, error) { return e, nil }, p, g)
					yaml := unavailableProcess + "   on_unavailable: " + policy + "\n"
					if auto {
						yaml = strings.Replace(yaml, "executor_action: execute", "executor_action: ''", 1) + "   auto: true\n"
					}
					lease := &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task", LeaseToken: "task", TaskSpec: []byte("{}"), Workflow: &executor.WorkflowSpec{ProcessYAML: yaml}}
					err := w.RunWorkflow(context.Background(), lease)
					if auditFailure {
						if err == nil || len(b.escalateCalls) > 0 || len(b.completeCalls) > 0 || p.cleanedUp > 0 {
							t.Fatalf("audit failure err=%v backend=%+v cleanup=%d", err, b, p.cleanedUp)
						}
						return
					}
					if calls != 1 || len(b.records) != 1 || b.records[0].PolicyAction != policy {
						t.Fatalf("calls=%d records=%+v", calls, b.records)
					}
					switch policy {
					case "fail":
						if err == nil || !strings.Contains(err.Error(), "GATE_UNAVAILABLE") {
							t.Fatalf("error=%v", err)
						}
					case "pass":
						if !isHandledOutcome(err) || len(b.completeCalls) != 0 || len(b.escalateCalls) != 1 || b.escalateCalls[0].event.Reason != executor.EscalationReasonNoEvaluatedGatePass {
							t.Fatalf("error=%v backend=%+v", err, b)
						}
					case "escalate":
						if !isHandledOutcome(err) || len(b.escalateCalls) != 1 || len(b.completeCalls) != 0 {
							t.Fatalf("error=%v backend=%+v", err, b)
						}
					}
				})
			}
		}
	}
}

func TestUnavailableDeadlineRetainsCause(t *testing.T) {
	b := &auditBackend{}
	p := &wfMockProvisioner{rootDir: t.TempDir()}
	e := &wfMockEngine{}
	calls := 0
	g := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
		calls++
		return nil, context.DeadlineExceeded
	}}
	w := NewWorkflowRunner(b, func(string) (executor.RuntimeEngine, error) { return e, nil }, p, g)
	w.SetGateRetryConfig(1, time.Millisecond)
	w.SetRetryWaitFunc(func(context.Context, time.Duration) error { return nil })
	err := w.RunWorkflow(context.Background(), &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task", TaskSpec: []byte("{}"), Workflow: &executor.WorkflowSpec{ProcessYAML: unavailableProcess}})
	if !isHandledOutcome(err) || calls != 2 || len(b.records) != 1 || b.records[0].UnavailableReason != "evaluation_deadline" || len(b.escalateCalls) != 1 {
		t.Fatalf("err=%v calls=%d records=%+v escalations=%+v", err, calls, b.records, b.escalateCalls)
	}
}

func TestUnavailableWaiverContinuesOrderedGates(t *testing.T) {
	for _, auto := range []bool{false, true} {
		t.Run(fmt.Sprint(auto), func(t *testing.T) {
			b := &auditBackend{}
			p := &wfMockProvisioner{rootDir: t.TempDir()}
			calls := []string{}
			g := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
				calls = append(calls, names[0])
				if names[0] == "remote_check" {
					return nil, &gate.EvaluationError{Reason: "transport_failure", Err: errors.New("refused")}
				}
				return approveResult(names[0]), nil
			}}
			yaml := unavailableProcess + "   on_unavailable: pass\n - transition: {from: working, to: checked}\n   gate: second\n"
			if auto {
				yaml = strings.Replace(yaml, "executor_action: execute", "executor_action: ''", 1)
				yaml = strings.ReplaceAll(yaml, "   gate:", "   auto: true\n   gate:")
			}
			w := NewWorkflowRunner(b, func(string) (executor.RuntimeEngine, error) { return &wfMockEngine{}, nil }, p, g)
			err := w.RunWorkflow(context.Background(), &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task", TaskSpec: []byte("{}"), Workflow: &executor.WorkflowSpec{ProcessYAML: yaml}})
			wantCalls, wantRecords, wantComplete := "remote_check,second", 2, 1
			if err != nil || strings.Join(calls, ",") != wantCalls || len(b.records) != wantRecords || len(b.completeCalls) != wantComplete {
				t.Fatalf("err=%v calls=%v records=%+v", err, calls, b.records)
			}
		})
	}
}

func TestUnavailableResumeReevaluates(t *testing.T) {
	b := &auditBackend{}
	p := &wfMockProvisioner{rootDir: t.TempDir()}
	available := false
	calls := 0
	g := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		calls++
		if !available {
			return nil, &gate.EvaluationError{Reason: "transport_failure", Err: errors.New("refused")}
		}
		return approveResult(names[0]), nil
	}}
	w := NewWorkflowRunner(b, func(string) (executor.RuntimeEngine, error) { return &wfMockEngine{}, nil }, p, g)
	lease := &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task", TaskSpec: []byte("{}"), Workflow: &executor.WorkflowSpec{ProcessYAML: unavailableProcess}}
	if err := w.RunWorkflow(context.Background(), lease); !isHandledOutcome(err) {
		t.Fatal(err)
	}
	// The caller explicitly supplies the resume state; metadata is not a redispatch API.
	lease.Workflow.StartState = "working"
	lease.ResumeDecisions = []executor.ResumeDecision{{Question: "restore?", Answer: "restored"}}
	available = true
	if err := w.RunWorkflow(context.Background(), lease); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || len(b.completeCalls) != 1 || len(b.escalateCalls) != 1 {
		t.Fatalf("calls=%d backend=%+v", calls, b)
	}
}

func TestUnavailableBindingUsesExactEdge(t *testing.T) {
	def, err := process.ParseProcessYAML([]byte(unavailableProcess + "   on_unavailable: pass\n - transition: {from: other, to: checked}\n   gate: remote_check\n   on_unavailable: fail\n"))
	if err != nil {
		t.Fatal(err)
	}
	b := &auditBackend{}
	w := NewWorkflowRunner(b, nil, nil, nil)
	_, err = w.handleUnavailable(context.Background(), &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task"}, &executor.Workspace{RootDir: t.TempDir()}, def, "other", "other", "checked", "remote_check", 0, &gate.EvaluationError{Reason: "transport_failure", Err: errors.New("refused")})
	if err == nil || len(b.records) != 1 || b.records[0].PolicyAction != "fail" {
		t.Fatalf("err=%v records=%+v", err, b.records)
	}
}

func TestUnavailablePassCannotWaiveOtherErrors(t *testing.T) {
	for _, cause := range []error{errors.New("timeout"), errors.New("invalid result"), context.Canceled} {
		b := &auditBackend{}
		w := NewWorkflowRunner(b, func(string) (executor.RuntimeEngine, error) { return &wfMockEngine{}, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) { return nil, cause }})
		err := w.RunWorkflow(context.Background(), &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task", TaskSpec: []byte("{}"), Workflow: &executor.WorkflowSpec{ProcessYAML: unavailableProcess + "   on_unavailable: pass\n"}})
		wantRecords := 1
		if errors.Is(cause, context.Canceled) {
			wantRecords = 0
		}
		if err == nil || len(b.records) != wantRecords || len(b.completeCalls) != 0 || len(b.escalateCalls) != 0 {
			t.Fatalf("cause=%v err=%v backend=%+v", cause, err, b)
		}
	}
}

func TestTerminalGateRejectionPreservesWorkspace(t *testing.T) {
	for _, remote := range []bool{false, true} {
		for _, reason := range []string{"human_decision", "omega", "budget", "mixed_budget"} {
			t.Run(fmt.Sprintf("%s/remote=%v", reason, remote), func(t *testing.T) {
				b := &auditBackend{}
				p := &wfMockProvisioner{rootDir: t.TempDir()}
				e := &wfMockEngine{}
				result := &gate.RunResult{Accepted: false, Violations: []gate.Violation{{Type: "quality"}}}
				budget, attempts := 0, 1
				switch reason {
				case "human_decision":
					result.Annotations = []any{"HUMAN_DECISION"}
				case "mixed_budget":
					result.Violations = append(result.Violations, gate.Violation{Type: "quality"})
					result.Annotations = []any{"HUMAN_DECISION", "AUTO_FIX"}
				case "budget":
					budget, attempts = 2, 3
				}
				w := NewWorkflowRunner(b, func(string) (executor.RuntimeEngine, error) { return e, nil }, p, &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) { return result, nil }})
				w.SetRetryPolicyProvider(NewFakeActionClassProvider())
				if reason == "omega" {
					w.SetOmegaQuerier(runWorkStageOmegaQuerier{omega: DefaultOmegaEscalationThreshold + 0.25, stable: true})
				}
				if remote {
					w.SetDehydrator(&mockDehydrator{})
				}
				lease := &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task", TaskSpec: []byte("{}"), Workflow: &executor.WorkflowSpec{ProcessYAML: unavailableProcess}}
				lease.Contract.RevisionBudget = budget
				if err := w.RunWorkflow(context.Background(), lease); !isHandledOutcome(err) {
					t.Fatal(err)
				}
				if p.cleanedUp != 0 || len(b.escalateCalls) != 1 {
					t.Fatalf("cleanup=%d escalations=%d, want cleanup=0 escalations=1", p.cleanedUp, len(b.escalateCalls))
				}
				event := b.escalateCalls[0].event
				if event.Metadata["worktree_path"] != p.rootDir || e.executeCalls != attempts {
					t.Fatalf("event=%+v executions=%d, want path=%s executions=%d", event, e.executeCalls, p.rootDir, attempts)
				}
				if reason == "budget" && event.Reason != executor.EscalationReasonBudgetExhausted {
					t.Fatalf("reason=%s", event.Reason)
				}
				if remote && event.Dehydration == nil {
					t.Fatal("remote escalation missing dehydration")
				}
			})
		}
	}
}

func TestSuccessfulWorkflowCleansWorkspace(t *testing.T) {
	b := &auditBackend{}
	p := &wfMockProvisioner{rootDir: t.TempDir()}
	w := NewWorkflowRunner(b, func(string) (executor.RuntimeEngine, error) { return &wfMockEngine{}, nil }, p, &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		return approveResult(names[0]), nil
	}})
	err := w.RunWorkflow(context.Background(), &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task", TaskSpec: []byte("{}"), Workflow: &executor.WorkflowSpec{ProcessYAML: unavailableProcess}})
	if err != nil || p.cleanedUp != 1 || len(b.completeCalls) != 1 || len(b.escalateCalls) != 0 {
		t.Fatalf("err=%v cleanup=%d completions=%d escalations=%d", err, p.cleanedUp, len(b.completeCalls), len(b.escalateCalls))
	}
}

func TestExhaustedDeadlineWithCanceledParentDoesNotEscalate(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b := &auditBackend{}
	w := NewWorkflowRunner(b, nil, nil, nil)
	_, err := w.handleWorkflowGateError(ctx, &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task"}, nil, nil, "working", "working", "checked", "remote_check", errors.Join(errWorkflowGateRetryExhausted, context.DeadlineExceeded), 0)
	if err == nil || len(b.escalateCalls) != 0 || len(b.records) != 0 {
		t.Fatalf("err=%v escalations=%d records=%d", err, len(b.escalateCalls), len(b.records))
	}
}

type failingEscalationBackend struct {
	auditBackend
	cause error
}

func (b *failingEscalationBackend) Escalate(context.Context, string, executor.EscalationEvent) error {
	return b.cause
}

func TestUnavailableRecoveryErrorPreservesCause(t *testing.T) {
	for _, delivery := range []string{"audit", "escalation"} {
		t.Run(delivery, func(t *testing.T) {
			cause := &gate.EvaluationError{Reason: "transport_failure", Err: errors.New("delivery failed")}
			b := &failingEscalationBackend{cause: cause}
			if delivery == "audit" {
				b.recordErr = cause
			}
			p := &wfMockProvisioner{rootDir: t.TempDir()}
			w := NewWorkflowRunner(b, func(string) (executor.RuntimeEngine, error) { return &wfMockEngine{}, nil }, p,
				&wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
					return nil, &gate.EvaluationError{Reason: "provider_unavailable", Err: errors.New("unavailable")}
				}})
			err := w.RunWorkflow(context.Background(), &executor.TaskLease{LeaseGeneration: "1", LeaseTimeout: time.Minute,
				TaskID: "task", TaskSpec: []byte("{}"), Workflow: &executor.WorkflowSpec{ProcessYAML: unavailableProcess},
			})
			if !errors.Is(err, cause) {
				t.Errorf("errors.Is(%v, cause) = false", err)
			}
			var found *gate.EvaluationError
			if !errors.As(err, &found) || found != cause {
				t.Errorf("errors.As(%v) did not reach cause", err)
			}
			if p.cleanedUp != 0 {
				t.Fatal("recovery workspace was cleaned up")
			}
		})
	}
}

func TestUnavailablePromptLiveAndResumed(t *testing.T) {
	t.Run("resumed automatic", func(t *testing.T) {
		reporter := &rrRecordingBackend{resumeMockBackend: &resumeMockBackend{}}
		loop := newWorkerLoopForResume(reporter, &wfMockGateRunner{}, newResumeMockCheckpointStore())
		cp := terminalCheckpoint("fixture", "lease", t.TempDir())
		cp.StageOutput = []byte(`{"completion_evidence":{}}`)
		saved := restoredCompletion{auto: &automaticProgress{Policies: []string{""}}}
		_, err := loop.recordResumedAutomatic(t.Context(), &cp, saved, "inspect", nil, workflowContractUnavailable(), nil, executor.NewGateInvocationLedger(nil))
		if !isHandledOutcome(err) || len(reporter.escalateCalls) != 1 {
			t.Fatalf("resumed unavailable: %v", err)
		}
		checkUnavailablePrompt(t, reporter.escalateCalls[0].event)
	})

	for _, mode := range []string{"workflow", "flat"} {
		t.Run(mode, func(t *testing.T) {
			f := newWorkflowContractFixture(t)
			f.gates.fn = func(context.Context, []string, int) (*gate.RunResult, error) {
				return nil, workflowContractUnavailable()
			}
			if mode == "flat" {
				assertHandled(t, executor.NewRunnerRuntime(*f.lease, f.prov, f.engine, f.gates, f.backend).Run(t.Context()))
			} else {
				assertHandled(t, f.runner(false, nil).RunWorkflow(t.Context(), f.lease))
			}
			f.trace.wantReports(t, "escalate")
			checkUnavailablePrompt(t, f.backend.events[0])
		})
	}
}
func checkUnavailablePrompt(t *testing.T, e executor.EscalationEvent) {
	t.Helper()
	if e.Metadata["decision_title"] != "Gate unavailable at inspect" || !strings.Contains(e.Question, "Class unavailable. Cause transport_failure. Policy escalate.") || len(e.Options) != 1 || e.Options[0] != "Check evaluator availability" {
		t.Fatalf("unavailable question=%q options=%q", e.Question, e.Options)
	}
}
