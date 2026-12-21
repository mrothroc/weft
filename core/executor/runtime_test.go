package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
	coreplugin "wefthq.dev/weft/core/plugin"
)

// --- Test doubles ---

type stubProvisioner struct {
	provisionErr error
	cleanupErr   error
	provisioned  bool
	cleanedUp    bool
}

func (s *stubProvisioner) Provision(_ context.Context, opts ProvisionOpts) (*Workspace, error) {
	if s.provisionErr != nil {
		return nil, s.provisionErr
	}
	s.provisioned = true
	return &Workspace{ID: "ws-1", RootDir: "/tmp/workspace", Mode: opts.Mode, TaskID: opts.TaskID}, nil
}

func (s *stubProvisioner) Cleanup(_ context.Context, ws *Workspace) error {
	s.cleanedUp = true
	return s.cleanupErr
}

type stubEngine struct {
	executeErr error
	output     gate.StageOutput
	callCount  int
}

func (s *stubEngine) Execute(_ context.Context, _ TaskLease, _ *Workspace) (gate.StageOutput, error) {
	s.callCount++
	if s.executeErr != nil {
		return gate.StageOutput{}, s.executeErr
	}
	return s.output, nil
}

type blockingEngine struct{}

func (b *blockingEngine) Execute(ctx context.Context, _ TaskLease, _ *Workspace) (gate.StageOutput, error) {
	<-ctx.Done()
	return gate.StageOutput{}, ctx.Err()
}

// slowEngine succeeds after a fixed delay. It is used to prove which limit
// bound an attempt: it ignores the context, so the only way it can be
// interrupted is for the caller's context to be cancelled while it sleeps.
type slowEngine struct{ delay time.Duration }

func (s *slowEngine) Execute(ctx context.Context, _ TaskLease, _ *Workspace) (gate.StageOutput, error) {
	select {
	case <-time.After(s.delay):
		return gate.StageOutput{Stage: "execute", Data: "output"}, nil
	case <-ctx.Done():
		return gate.StageOutput{}, ctx.Err()
	}
}

// captureLogs redirects the default slog logger to a buffer for the duration of
// the test and returns that buffer. Restoring the previous default in cleanup
// keeps parallel tests from observing each other's logs.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

type stubGateRunner struct {
	results []gate.RunResult
	err     error
	callIdx int
}

func (s *stubGateRunner) RunGates(ctx context.Context, gateNames []string, output gate.StageOutput) (*gate.RunResult, error) {
	if s.err != nil {
		return nil, s.err
	}
	if s.callIdx >= len(s.results) {
		return &gate.RunResult{Accepted: true}, nil
	}
	r := s.results[s.callIdx]
	s.callIdx++
	return &r, nil
}

type stubTaskSource struct {
	ackErr         error
	progressErr    error
	completeErr    error
	failErr        error
	escalateErr    error
	acked          bool
	completed      bool
	failed         bool
	escalated      bool
	failReason     string
	lastResult     *RunResult
	lastEscalation *EscalationEvent
}

func (s *stubTaskSource) AckTask(ctx context.Context, leaseToken string) error {
	s.acked = true
	return s.ackErr
}

func (s *stubTaskSource) Progress(ctx context.Context, leaseToken string, percentage int, message string) error {
	return s.progressErr
}

func (s *stubTaskSource) Complete(ctx context.Context, leaseToken string, result RunResult) error {
	s.completed = true
	s.lastResult = &result
	return s.completeErr
}

func (s *stubTaskSource) Fail(ctx context.Context, leaseToken string, reason string) error {
	s.failed = true
	s.failReason = reason
	return s.failErr
}

func (s *stubTaskSource) Escalate(ctx context.Context, leaseToken string, event EscalationEvent) error {
	s.escalated = true
	s.lastEscalation = &event
	return s.escalateErr
}

// --- TaskContract tests ---

func TestTaskContract_JSONRoundTrip_NewFields(t *testing.T) {
	contract := TaskContract{
		ExecutionTimeout: 10 * time.Minute,
		RevisionBudget:   3,
		GateNames:        []string{"structural"},
		WorkspaceMode:    "tmpdir",
		RepoURL:          "https://github.com/example/repo",
		Branch:           "main",
		ResumeFrom:       "suspended-checkpoint-abc",
		WorktreePath:     "/tmp/worktrees/task-42",
	}

	data, err := json.Marshal(contract)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var decoded TaskContract
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if decoded.ResumeFrom != "suspended-checkpoint-abc" {
		t.Errorf("ResumeFrom: got %q, want %q", decoded.ResumeFrom, "suspended-checkpoint-abc")
	}
	if decoded.WorktreePath != "/tmp/worktrees/task-42" {
		t.Errorf("WorktreePath: got %q, want %q", decoded.WorktreePath, "/tmp/worktrees/task-42")
	}
}

func TestTaskContract_JSONRoundTrip_OmitEmpty(t *testing.T) {
	contract := TaskContract{
		ExecutionTimeout: 5 * time.Minute,
		RevisionBudget:   1,
		WorkspaceMode:    "shared",
	}

	data, err := json.Marshal(contract)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	raw := string(data)
	if strings.Contains(raw, "resume_from") {
		t.Error("empty ResumeFrom should be omitted from JSON")
	}
	if strings.Contains(raw, "worktree_path") {
		t.Error("empty WorktreePath should be omitted from JSON")
	}
	if strings.Contains(raw, "patch_uri") {
		t.Error("empty PatchURI should be omitted from JSON")
	}
	if strings.Contains(raw, "patch_sha256") {
		t.Error("empty PatchSHA256 should be omitted from JSON")
	}
}

func TestTaskContract_JSONRoundTrip_PatchFields(t *testing.T) {
	contract := TaskContract{
		ExecutionTimeout: 10 * time.Minute,
		RevisionBudget:   3,
		WorkspaceMode:    "tarball",
		PatchURI:         "https://storage.googleapis.com/bucket/patches/task-42.diff",
		PatchSHA256:      "abc123def456",
	}

	data, err := json.Marshal(contract)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var decoded TaskContract
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if decoded.PatchURI != contract.PatchURI {
		t.Errorf("PatchURI: got %q, want %q", decoded.PatchURI, contract.PatchURI)
	}
	if decoded.PatchSHA256 != contract.PatchSHA256 {
		t.Errorf("PatchSHA256: got %q, want %q", decoded.PatchSHA256, contract.PatchSHA256)
	}
}

func TestResumeDecision_JSONRoundTrip(t *testing.T) {
	decisions := []ResumeDecision{
		{
			ID:           "escalation-123",
			Question:     "Should we use REST or gRPC?",
			Answer:       "Use gRPC for internal services",
			DecisionType: "escalation_answer",
		},
	}

	lease := TaskLease{
		LeaseToken:      "token-1",
		TaskID:          "task-1",
		TaskSpec:        json.RawMessage(`{}`),
		ResumeDecisions: decisions,
	}

	data, err := json.Marshal(lease)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var decoded TaskLease
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if len(decoded.ResumeDecisions) != 1 {
		t.Fatalf("ResumeDecisions: got %d items, want 1", len(decoded.ResumeDecisions))
	}
	d := decoded.ResumeDecisions[0]
	if d.ID != "escalation-123" {
		t.Errorf("ID: got %q, want %q", d.ID, "escalation-123")
	}
	if d.Question != "Should we use REST or gRPC?" {
		t.Errorf("Question: got %q", d.Question)
	}
	if d.Answer != "Use gRPC for internal services" {
		t.Errorf("Answer: got %q", d.Answer)
	}
	if d.DecisionType != "escalation_answer" {
		t.Errorf("DecisionType: got %q", d.DecisionType)
	}
}

func TestTaskLease_ResumeDecisions_OmitEmpty(t *testing.T) {
	lease := TaskLease{
		LeaseToken: "token-1",
		TaskID:     "task-1",
		TaskSpec:   json.RawMessage(`{}`),
	}

	data, err := json.Marshal(lease)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	raw := string(data)
	if strings.Contains(raw, "decision_context") {
		t.Error("empty ResumeDecisions should be omitted from JSON")
	}
}

// --- Helper ---

func newTestLease() TaskLease {
	return TaskLease{
		LeaseToken: "test-token-123",
		TaskID:     "task-42",
		TaskSpec:   json.RawMessage(`{"title":"test task"}`),
		Contract: TaskContract{
			ExecutionTimeout: 15 * time.Minute,
			RevisionBudget:   2,
			GateNames:        []string{"structural", "behavioral"},
			WorkspaceMode:    "tmpdir",
			RepoURL:          "https://github.com/example/repo",
			Branch:           "main",
		},
		LeaseTimeout: 30 * time.Minute,
	}
}

func newRuntime(p Provisioner, e RuntimeEngine, g GateRunnerIface, t TaskSource) *RunnerRuntime {
	return NewRunnerRuntime(newTestLease(), p, e, g, t)
}

// --- Tests ---

func TestRunnerRuntimeStateMachine(t *testing.T) {
	t.Run("initial state is init", func(t *testing.T) {
		rt := newRuntime(&stubProvisioner{}, &stubEngine{}, &stubGateRunner{}, &optionRecordingTaskSource{})
		if rt.State() != StateInit {
			t.Fatalf("expected state %q, got %q", StateInit, rt.State())
		}
	})

	t.Run("happy path runs to completion", func(t *testing.T) {
		prov := &stubProvisioner{}
		eng := &stubEngine{output: gate.StageOutput{Stage: "execute", Data: "code output"}}
		gr := &stubGateRunner{results: []gate.RunResult{{Accepted: true}}}
		ts := &optionRecordingTaskSource{}

		rt := newRuntime(prov, eng, gr, ts)
		err := rt.Run(context.Background())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if rt.State() != StateCleanup {
			t.Fatalf("expected state %q, got %q", StateCleanup, rt.State())
		}
		if !ts.acked {
			t.Fatal("expected task to be acknowledged")
		}
		if !ts.completed {
			t.Fatal("expected task to be completed")
		}
		if !prov.provisioned {
			t.Fatal("expected workspace to be provisioned")
		}
		if !prov.cleanedUp {
			t.Fatal("expected workspace to be cleaned up")
		}
		if !ts.lastResult.Success {
			t.Fatal("expected successful result")
		}
		if ts.lastResult.Output != "code output" {
			t.Fatalf("expected output %q, got %q", "code output", ts.lastResult.Output)
		}
	})

	t.Run("provision failure transitions to failed and reports", func(t *testing.T) {
		prov := &stubProvisioner{provisionErr: errors.New("disk full")}
		ts := &optionRecordingTaskSource{}

		rt := newRuntime(prov, &stubEngine{}, &stubGateRunner{}, ts)
		err := rt.Run(context.Background())
		if !isHandledOutcome(err) {
			t.Fatalf("unexpected error: %v", err)
		}

		if rt.State() != StateCleanup {
			t.Fatalf("expected state %q, got %q", StateCleanup, rt.State())
		}
		if !ts.failed {
			t.Fatal("expected task failure to be reported")
		}
		if ts.failReason != "WORKSPACE_FAILURE: disk full" {
			t.Fatalf("unexpected fail reason: %s", ts.failReason)
		}
	})

	t.Run("engine failure transitions to failed and reports", func(t *testing.T) {
		eng := &stubEngine{executeErr: errors.New("engine crashed")}
		ts := &optionRecordingTaskSource{}

		rt := newRuntime(&stubProvisioner{}, eng, &stubGateRunner{}, ts)
		err := rt.Run(context.Background())
		if !isHandledOutcome(err) {
			t.Fatalf("unexpected error: %v", err)
		}

		if rt.State() != StateCleanup {
			t.Fatalf("expected state %q, got %q", StateCleanup, rt.State())
		}
		if !ts.failed {
			t.Fatal("expected task failure to be reported")
		}
		if ts.failReason != "ENGINE_CRASH: engine crashed" {
			t.Fatalf("unexpected fail reason: %s", ts.failReason)
		}
	})

	t.Run("gate rejection triggers revision up to budget", func(t *testing.T) {
		eng := &stubEngine{output: gate.StageOutput{Stage: "execute", Data: "output"}}
		gr := &stubGateRunner{results: []gate.RunResult{
			{Accepted: false, Violations: []gate.Violation{{Type: "correctness", Description: "wrong"}}},
			{Accepted: false, Violations: []gate.Violation{{Type: "correctness", Description: "still wrong"}}},
			{Accepted: true},
		}}
		ts := &optionRecordingTaskSource{}

		rt := newRuntime(&stubProvisioner{}, eng, gr, ts)
		err := rt.Run(context.Background())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if rt.State() != StateCleanup {
			t.Fatalf("expected state %q, got %q", StateCleanup, rt.State())
		}
		if !ts.completed {
			t.Fatal("expected task to be completed")
		}
		if ts.lastResult.RevisionCount != 2 {
			t.Fatalf("expected 2 revisions, got %d", ts.lastResult.RevisionCount)
		}
	})

	t.Run("budget exhausted transitions to reject and reports failure", func(t *testing.T) {
		eng := &stubEngine{output: gate.StageOutput{Stage: "execute", Data: "output"}}
		// 3 rejections: initial + 2 revisions = budget exhausted
		gr := &stubGateRunner{results: []gate.RunResult{
			{Accepted: false},
			{Accepted: false},
			{Accepted: false},
		}}
		ts := &optionRecordingTaskSource{}

		rt := newRuntime(&stubProvisioner{}, eng, gr, ts)
		err := rt.Run(context.Background())
		if !isHandledOutcome(err) {
			t.Fatalf("unexpected error: %v", err)
		}

		if rt.State() != StateReport {
			t.Fatalf("expected state %q, got %q", StateReport, rt.State())
		}
		if ts.failed || !ts.escalated || ts.lastEscalation.Reason != EscalationReasonBudgetExhausted {
			t.Fatal("budget exhaustion must escalate without Fail")
		}

	})

	t.Run("gate infrastructure error transitions to failed", func(t *testing.T) {
		eng := &stubEngine{output: gate.StageOutput{Stage: "execute", Data: "output"}}
		gr := &stubGateRunner{err: errors.New("gate service unreachable")}
		ts := &unavailableTaskSource{}

		rt := newRuntime(&stubProvisioner{}, eng, gr, ts)
		err := rt.Run(context.Background())
		if !isHandledOutcome(err) {
			t.Fatalf("unexpected error: %v", err)
		}

		if rt.State() != StateCleanup {
			t.Fatalf("expected state %q, got %q", StateCleanup, rt.State())
		}
		if !ts.failed {
			t.Fatal("expected task failure to be reported")
		}
		if ts.escalated {
			t.Fatal("ineligible gate error must not escalate")
		}
		if ts.failReason != "GATE_ERROR: gate service unreachable" {
			t.Fatalf("unexpected fail reason: %s", ts.failReason)
		}
	})

	t.Run("context cancellation stops execution", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel() // cancel immediately

		ts := &optionRecordingTaskSource{}
		rt := newRuntime(&stubProvisioner{}, &stubEngine{}, &stubGateRunner{}, ts)
		err := rt.Run(ctx)
		if err == nil {
			t.Fatal("expected error from cancelled context")
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got: %v", err)
		}
	})

	// A handled contract timeout must produce an outcome distinguishable from
	// success. Before this test, the timeout branch marked the task failed and
	// then returned nil, so a caller that only inspects the error —
	// core/worker's runTask — logged the run as "task completed".
	t.Run("execution timeout is distinguishable from success", func(t *testing.T) {
		lease := newTestLease()
		lease.Contract.ExecutionTimeout = 20 * time.Millisecond

		prov := &stubProvisioner{}
		ts := &optionRecordingTaskSource{}
		rt := NewRunnerRuntime(lease, prov, &blockingEngine{}, &stubGateRunner{}, ts)

		logs := captureLogs(t)

		err := rt.Run(context.Background())
		if err == nil {
			t.Fatal("expected a non-nil error for a handled contract timeout; got nil, which a caller cannot distinguish from success")
		}
		if !errors.Is(err, ErrExecutionTimeout) {
			t.Fatalf("expected errors.Is(err, ErrExecutionTimeout), got %v", err)
		}
		// The contract cap is not a caller cancellation: the parent context is
		// still live, so the error must not masquerade as a deadline of the
		// caller's context.
		if errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("contract timeout must not unwrap to context.DeadlineExceeded, got %v", err)
		}
		if !ts.failed {
			t.Fatal("expected task failure to be reported")
		}
		if ts.failReason != "EXECUTION_TIMEOUT" {
			t.Fatalf("unexpected fail reason: %s", ts.failReason)
		}
		if ts.completed {
			t.Fatal("a timed-out attempt must never reach Complete")
		}
		if ts.escalated {
			t.Fatal("did not expect timeout to escalate")
		}
		// State alone cannot carry the outcome: doCleanup transitions to
		// StateCleanup after an accepted timeout failure. Pin that so a future change that
		// assumes final_state == success has to confront it.
		if rt.State() != StateCleanup {
			t.Fatalf("expected state %q, got %q", StateCleanup, rt.State())
		}

		// AC6: partial work is surfaced as a diagnostic, never as a recovery
		// claim. The log names the workspace and states that nothing was
		// captured. The stub provisioner's Cleanup is a no-op, so the workspace
		// path it reports is also the path that survives.
		out := logs.String()
		if !strings.Contains(out, "partial work not captured") {
			t.Fatalf("expected the timeout path to surface the uncaptured partial work; logs:\n%s", out)
		}
		if !strings.Contains(out, "workspace_path=/tmp/workspace") {
			t.Fatalf("expected the partial-work diagnostic to name the workspace root; logs:\n%s", out)
		}
		if !prov.cleanedUp {
			t.Fatal("expected provisioner cleanup to run after a timeout")
		}
	})

	// AC4: the contract's ExecutionTimeout is the binding constraint on a
	// single attempt. The same lease flips outcome purely on that field, so no
	// session-level limit can be credited for it.
	t.Run("contract execution_timeout is the binding cap on one attempt", func(t *testing.T) {
		capped := newTestLease()
		capped.Contract.ExecutionTimeout = 20 * time.Millisecond
		cappedTS := &optionRecordingTaskSource{}
		cappedRT := NewRunnerRuntime(capped, &stubProvisioner{}, &slowEngine{delay: 200 * time.Millisecond}, &stubGateRunner{}, cappedTS)

		captureLogs(t)
		err := cappedRT.Run(context.Background())
		if !errors.Is(err, ErrExecutionTimeout) {
			t.Fatalf("expected the contract cap to bind, got %v", err)
		}
		if cappedTS.failReason != "EXECUTION_TIMEOUT" {
			t.Fatalf("unexpected fail reason: %s", cappedTS.failReason)
		}

		// Same lease and IDENTICAL engine work — only the contract cap differs —
		// so the outcome is attributable to that field alone. An uncapped
		// attempt must succeed even though the engine takes just as long.
		uncapped := newTestLease()
		uncapped.Contract.ExecutionTimeout = 0
		uncappedTS := &optionRecordingTaskSource{}
		uncappedRT := NewRunnerRuntime(uncapped, &stubProvisioner{}, &slowEngine{delay: 200 * time.Millisecond}, &stubGateRunner{}, uncappedTS)

		if err := uncappedRT.Run(context.Background()); err != nil {
			t.Fatalf("expected an uncapped attempt to succeed, got %v", err)
		}
		if !uncappedTS.completed {
			t.Fatal("expected the uncapped attempt to reach Complete")
		}
	})

	t.Run("ack failure stops execution and reports failure", func(t *testing.T) {
		ts := &stubTaskSource{ackErr: errors.New("LEASE_EXPIRED")}
		rt := newRuntime(&stubProvisioner{}, &stubEngine{}, &stubGateRunner{}, ts)
		err := rt.Run(context.Background())
		if !isHandledOutcome(err) {
			t.Fatalf("unexpected error: %v", err)
		}
		if !ts.failed {
			t.Fatal("expected failure to be reported")
		}
	})

	t.Run("gate results history is preserved", func(t *testing.T) {
		eng := &stubEngine{output: gate.StageOutput{Stage: "execute", Data: "output"}}
		gr := &stubGateRunner{results: []gate.RunResult{
			{Accepted: false, Violations: []gate.Violation{{Type: "a"}}},
			{Accepted: true},
		}}
		ts := &optionRecordingTaskSource{}

		rt := newRuntime(&stubProvisioner{}, eng, gr, ts)
		_ = rt.Run(context.Background())

		history := rt.GateHistory()
		if len(history) != 2 {
			t.Fatalf("expected 2 gate history entries, got %d", len(history))
		}
		if history[0].Accepted {
			t.Fatal("first gate run should have been rejected")
		}
		if !history[1].Accepted {
			t.Fatal("second gate run should have been accepted")
		}
	})

	t.Run("state transitions follow expected sequence", func(t *testing.T) {
		prov := &stubProvisioner{}
		eng := &stubEngine{output: gate.StageOutput{Stage: "execute", Data: "output"}}
		gr := &stubGateRunner{results: []gate.RunResult{{Accepted: true}}}
		ts := &optionRecordingTaskSource{}

		rt := newRuntime(prov, eng, gr, ts)

		var transitions []RunnerState
		rt.OnTransition(func(from, to RunnerState) {
			transitions = append(transitions, to)
		})

		_ = rt.Run(context.Background())

		expected := []RunnerState{
			StateProvision,
			StateExecute,
			StateGate,
			StateAccept,
			StateReport,
			StateCleanup,
		}
		if len(transitions) != len(expected) {
			t.Fatalf("expected %d transitions, got %d: %v", len(expected), len(transitions), transitions)
		}
		for i, want := range expected {
			if transitions[i] != want {
				t.Fatalf("transition[%d]: expected %q, got %q", i, want, transitions[i])
			}
		}
	})

	t.Run("reject path transitions", func(t *testing.T) {
		eng := &stubEngine{output: gate.StageOutput{Stage: "execute", Data: "output"}}
		gr := &stubGateRunner{results: []gate.RunResult{
			{Accepted: false},
			{Accepted: false},
			{Accepted: false},
		}}
		ts := &optionRecordingTaskSource{}

		rt := newRuntime(&stubProvisioner{}, eng, gr, ts)

		var transitions []RunnerState
		rt.OnTransition(func(from, to RunnerState) {
			transitions = append(transitions, to)
		})

		_ = rt.Run(context.Background())

		// Should see: provision, execute, gate, execute (retry), gate, execute (retry), gate, reject, report
		hasReject := false
		for _, s := range transitions {
			if s == StateReject {
				hasReject = true
			}
		}
		if !hasReject {
			t.Fatalf("expected reject state in transitions: %v", transitions)
		}
	})

	t.Run("zero revision budget means no retries", func(t *testing.T) {
		eng := &stubEngine{output: gate.StageOutput{Stage: "execute", Data: "output"}}
		gr := &stubGateRunner{results: []gate.RunResult{{Accepted: false}}}
		ts := &optionRecordingTaskSource{}

		lease := newTestLease()
		lease.Contract.RevisionBudget = 0
		rt := NewRunnerRuntime(lease, &stubProvisioner{}, eng, gr, ts)

		_ = rt.Run(context.Background())

		if ts.failed || !ts.escalated || ts.lastEscalation.Reason != EscalationReasonBudgetExhausted {
			t.Fatal("budget exhaustion must escalate without Fail")
		}

	})

	t.Run("plugin crash during gate evaluation records unavailable", func(t *testing.T) {
		prov := &stubProvisioner{}
		source := &unavailableTaskSource{}
		gr := &stubGateRunner{err: &coreplugin.ProtocolError{Code: "PLUGIN_CRASHED", Message: "plugin process exited unexpectedly"}}
		if err := newRuntime(prov, &stubEngine{}, gr, source).Run(context.Background()); !isHandledOutcome(err) {
			t.Fatal(err)
		}
		if source.failed || !source.escalated || source.completed || prov.cleanedUp || len(source.records) != 1 || source.records[0].UnavailableReason != "plugin_disconnected" {
			t.Fatalf("source=%+v cleanup=%v", source, prov.cleanedUp)
		}
	})
}

// TestRevisionBudgetExhaustion verifies that the state machine performs exactly
// budget+1 execute/gate cycles when every gate evaluation rejects, then
// transitions to Reject with a BUDGET_EXHAUSTED failure whose gate history
// contains results from all attempts.
func TestRevisionBudgetExhaustion(t *testing.T) {
	const budget = 2

	// Each gate rejection carries a distinct violation so we can verify
	// all attempts are captured in the escalation history.
	violations := []gate.Violation{
		{Type: "correctness", Description: "attempt 1: missing return"},
		{Type: "correctness", Description: "attempt 2: wrong type"},
		{Type: "correctness", Description: "attempt 3: still broken"},
	}

	eng := &stubEngine{output: gate.StageOutput{Stage: "execute", Data: "code output"}}
	gr := &stubGateRunner{results: []gate.RunResult{
		{Accepted: false, Violations: []gate.Violation{violations[0]}},
		{Accepted: false, Violations: []gate.Violation{violations[1]}},
		{Accepted: false, Violations: []gate.Violation{violations[2]}},
	}}
	ts := &optionRecordingTaskSource{}

	lease := newTestLease()
	lease.Contract.RevisionBudget = budget
	rt := NewRunnerRuntime(lease, &stubProvisioner{}, eng, gr, ts)

	// Track state transitions to verify the reject path.
	var transitions []RunnerState
	rt.OnTransition(func(from, to RunnerState) {
		transitions = append(transitions, to)
	})

	err := rt.Run(WithDiagnosticSanitizer(t.Context(), func(s string) string { return s }))
	if !isHandledOutcome(err) {
		t.Fatalf("unexpected error: %v", err)
	}

	// 1. Verify exactly budget+1 executions (initial + budget retries).
	expectedExecutions := budget + 1
	if eng.callCount != expectedExecutions {
		t.Fatalf("expected %d engine executions, got %d", expectedExecutions, eng.callCount)
	}

	// 2. Verify the single BUDGET_EXHAUSTED escalation.
	if ts.failed || !ts.escalated || ts.lastEscalation.Reason != EscalationReasonBudgetExhausted {
		t.Fatal("budget exhaustion must escalate without Fail")
	}

	// 3. Verify task was NOT marked completed.
	if ts.completed {
		t.Fatal("task should not be completed after budget exhaustion")
	}

	// 4. Verify gate history contains results from ALL attempts.
	history := rt.GateHistory()
	if len(history) != expectedExecutions {
		t.Fatalf("expected %d gate history entries, got %d", expectedExecutions, len(history))
	}
	for i, entry := range history {
		if entry.Accepted {
			t.Fatalf("gate history[%d] should be rejected", i)
		}
		if len(entry.Violations) != 1 {
			t.Fatalf("gate history[%d]: expected 1 violation, got %d", i, len(entry.Violations))
		}
		if entry.Violations[0].Description != violations[i].Description {
			t.Fatalf("gate history[%d]: expected violation %q, got %q",
				i, violations[i].Description, entry.Violations[0].Description)
		}
	}

	// 5. Verify escalation event was sent with full gate history.
	if !ts.escalated {
		t.Fatal("expected escalation event to be sent")
	}
	esc := ts.lastEscalation
	if esc.Reason != "BUDGET_EXHAUSTED" {
		t.Fatalf("expected escalation reason %q, got %q", "BUDGET_EXHAUSTED", esc.Reason)
	}
	if esc.TaskID != lease.TaskID {
		t.Fatalf("expected escalation task ID %q, got %q", lease.TaskID, esc.TaskID)
	}
	if esc.RevisionCount != budget {
		t.Fatalf("expected escalation revision count %d, got %d", budget, esc.RevisionCount)
	}
	if esc.RevisionBudget != budget {
		t.Fatalf("expected escalation revision budget %d, got %d", budget, esc.RevisionBudget)
	}
	// Gate history in the escalation event should cover all attempts.
	if len(esc.GateHistory) != expectedExecutions {
		t.Fatalf("expected %d gate attempts in escalation, got %d", expectedExecutions, len(esc.GateHistory))
	}
	for i, attempt := range esc.GateHistory {
		if attempt.AttemptNumber != i+1 {
			t.Fatalf("escalation attempt[%d]: expected AttemptNumber %d, got %d", i, i+1, attempt.AttemptNumber)
		}
		if attempt.Disposition != "FAILED" {
			t.Fatalf("escalation attempt[%d]: expected disposition FAILED, got %q", i, attempt.Disposition)
		}
		if len(attempt.Findings) != 1 {
			t.Fatalf("escalation attempt[%d]: expected 1 finding, got %d", i, len(attempt.Findings))
		}
		if attempt.Findings[0] != violations[i].Description {
			t.Fatalf("escalation attempt[%d]: expected finding %q, got %q",
				i, violations[i].Description, attempt.Findings[0])
		}
	}

	// 6. Verify the transition sequence includes Reject (not Failed).
	hasReject := false
	for _, s := range transitions {
		if s == StateReject {
			hasReject = true
		}
	}
	if !hasReject {
		t.Fatalf("expected StateReject in transitions, got: %v", transitions)
	}

	// 7. Accepted escalation preserves the workspace and ends at Report.
	if rt.State() != StateReport {
		t.Fatalf("expected final state %q, got %q", StateReport, rt.State())
	}
}

func TestEscalationIncludesHistory(t *testing.T) {
	t.Run("budget exhausted with per-gate results flattens into GateAttempts", func(t *testing.T) {
		eng := &stubEngine{output: gate.StageOutput{Stage: "execute", Data: "code"}}
		gr := &stubGateRunner{results: []gate.RunResult{
			{
				Accepted: false,
				Results: []gate.GateResult{
					{GateName: "structural", Passed: true},
					{GateName: "behavioral", Passed: false, Violations: []gate.Violation{
						{Type: "correctness", Description: "missing error handling"},
					}},
				},
				Violations: []gate.Violation{{Type: "correctness", Description: "missing error handling"}},
			},
			{
				Accepted: false,
				Results: []gate.GateResult{
					{GateName: "structural", Passed: true},
					{GateName: "behavioral", Passed: false, Violations: []gate.Violation{
						{Type: "correctness", Description: "wrong return type"},
					}},
				},
				Violations: []gate.Violation{{Type: "correctness", Description: "wrong return type"}},
			},
			{
				Accepted: false,
				Results: []gate.GateResult{
					{GateName: "structural", Passed: false, Violations: []gate.Violation{
						{Type: "completeness", Description: "missing test file"},
					}},
					{GateName: "behavioral", Passed: false, Violations: []gate.Violation{
						{Type: "correctness", Description: "nil pointer"},
					}},
				},
				Violations: []gate.Violation{
					{Type: "completeness", Description: "missing test file"},
					{Type: "correctness", Description: "nil pointer"},
				},
			},
		}}
		ts := &optionRecordingTaskSource{}

		lease := newTestLease()
		lease.Contract.RevisionBudget = 2
		lease.TaskSpec = json.RawMessage(`{"title":"test task","acceptance":["handles errors"]}`)
		rt := NewRunnerRuntime(lease, &stubProvisioner{}, eng, gr, ts)

		err := rt.Run(WithDiagnosticSanitizer(t.Context(), func(s string) string { return s }))
		if !isHandledOutcome(err) {
			t.Fatalf("unexpected error: %v", err)
		}

		if !ts.escalated {
			t.Fatal("expected Escalate to be called")
		}

		ev := ts.lastEscalation
		if ev == nil {
			t.Fatal("expected non-nil escalation event")
		}

		// Verify reason
		if ev.Reason != "BUDGET_EXHAUSTED" {
			t.Fatalf("expected reason BUDGET_EXHAUSTED, got %q", ev.Reason)
		}

		// Verify task ID
		if ev.TaskID != "task-42" {
			t.Fatalf("expected task ID task-42, got %q", ev.TaskID)
		}

		// Verify revision count and budget
		if ev.RevisionCount != 2 {
			t.Fatalf("expected revision count 2, got %d", ev.RevisionCount)
		}
		if ev.RevisionBudget != 2 {
			t.Fatalf("expected revision budget 2, got %d", ev.RevisionBudget)
		}

		// Verify escalation preserves the original task and includes latest revision context.
		var spec map[string]any
		if err := json.Unmarshal(ev.TaskSpec, &spec); err == nil {
			if spec["title"] != "test task" {
				t.Fatalf("unexpected task title: %#v", spec["title"])
			}
			revision, ok := spec["revision"].(map[string]any)
			if !ok {
				t.Fatalf("expected revision object in escalated task spec, got %s", string(ev.TaskSpec))
			}
			if attempt, ok := revision["attempt"].(float64); !ok || int(attempt) != 2 {
				t.Fatalf("expected revision attempt 2 in escalated task spec, got %#v", revision["attempt"])
			}
		} else if !strings.Contains(string(ev.TaskSpec), "REVISION") || !strings.Contains(string(ev.TaskSpec), "wrong return type") {
			t.Fatalf("expected revised task spec with revision context, got %s", string(ev.TaskSpec))
		}

		// Verify gate history: 2 gates x 3 attempts = 6 GateAttempt entries
		if len(ev.GateHistory) != 6 {
			t.Fatalf("expected 6 gate attempts (2 gates x 3 attempts), got %d", len(ev.GateHistory))
		}

		// Verify attempt numbers (2 entries per attempt)
		for i, ga := range ev.GateHistory {
			expectedAttempt := (i / 2) + 1
			if ga.AttemptNumber != expectedAttempt {
				t.Fatalf("gate attempt[%d]: expected attempt %d, got %d", i, expectedAttempt, ga.AttemptNumber)
			}
		}

		// Attempt 1: structural PASSED, behavioral FAILED
		if ev.GateHistory[0].GateName != "structural" || ev.GateHistory[0].Disposition != "PASSED" {
			t.Fatalf("attempt 1 structural: expected PASSED, got %s %s",
				ev.GateHistory[0].GateName, ev.GateHistory[0].Disposition)
		}
		if ev.GateHistory[1].GateName != "behavioral" || ev.GateHistory[1].Disposition != "FAILED" {
			t.Fatalf("attempt 1 behavioral: expected FAILED, got %s %s",
				ev.GateHistory[1].GateName, ev.GateHistory[1].Disposition)
		}
		if len(ev.GateHistory[1].Findings) != 1 || ev.GateHistory[1].Findings[0] != "missing error handling" {
			t.Fatalf("attempt 1 behavioral findings: %v", ev.GateHistory[1].Findings)
		}

		// Attempt 3: both FAILED
		if ev.GateHistory[4].Disposition != "FAILED" {
			t.Fatalf("attempt 3 structural: expected FAILED, got %s", ev.GateHistory[4].Disposition)
		}
		if ev.GateHistory[5].Disposition != "FAILED" {
			t.Fatalf("attempt 3 behavioral: expected FAILED, got %s", ev.GateHistory[5].Disposition)
		}
	})

	t.Run("engine crash escalation includes empty gate history", func(t *testing.T) {
		eng := &stubEngine{executeErr: errors.New("segfault")}
		ts := &optionRecordingTaskSource{}

		lease := newTestLease()
		lease.TaskSpec = json.RawMessage(`{"title":"crash test"}`)
		rt := NewRunnerRuntime(lease, &stubProvisioner{}, eng, &stubGateRunner{}, ts)

		err := rt.Run(context.Background())
		if !isHandledOutcome(err) {
			t.Fatalf("unexpected error: %v", err)
		}

		if !ts.failed || ts.escalated || ts.failReason != "ENGINE_CRASH: segfault" {
			t.Fatal("engine crash must Fail without Escalate")
		}
		if len(rt.GateHistory()) != 0 {
			t.Fatal("engine crash evaluated gates")
		}
		if rt.lease.Contract.RevisionBudget != lease.Contract.RevisionBudget || string(rt.lease.TaskSpec) != `{"title":"crash test"}` {
			t.Fatal("engine crash changed original contract/specification")
		}

	})

	t.Run("successful completion does not escalate", func(t *testing.T) {
		eng := &stubEngine{output: gate.StageOutput{Stage: "execute", Data: "code"}}
		gr := &stubGateRunner{results: []gate.RunResult{{Accepted: true}}}
		ts := &optionRecordingTaskSource{}

		rt := newRuntime(&stubProvisioner{}, eng, gr, ts)
		err := rt.Run(context.Background())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if ts.escalated {
			t.Fatal("Escalate should NOT be called on successful completion")
		}
	})
}

func TestRuntimeCompletionCarrier(t *testing.T) {
	source := &optionRecordingTaskSource{}
	rt := newRuntime(&stubProvisioner{}, &stubEngine{}, &stubGateRunner{}, source)
	if err := rt.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(source.lastResult)
	if err != nil {
		t.Fatal(err)
	}
	var got struct{ Completion map[string]any }
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Completion["gate_evaluations"] != float64(source.lastResult.Metrics.GateEvaluations) || got.Completion["revisions"] != float64(source.lastResult.RevisionCount) || got.Completion["disposition"] != "APPROVED" {
		t.Fatalf("runtime completion=%s", raw)
	}
}
