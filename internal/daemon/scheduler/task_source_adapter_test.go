package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/taskevents"
)

// --- Mock TaskUpdater ---

type mockTaskUpdater struct {
	logProgressCalls []logProgressCall
	completeCalls    []completeCall
	failCalls        []failCall
	pauseCalls       []string

	logProgressErr error
	completeErr    error
	failErr        error
	pauseErr       error
}

type logProgressCall struct {
	taskID     string
	percentage int
	notes      string
}

type completeCall struct {
	taskID  string
	summary string
}

type failCall struct {
	taskID string
	reason string
}

func (m *mockTaskUpdater) LogProgress(_ context.Context, taskID string, percentage int, notes string) error {
	m.logProgressCalls = append(m.logProgressCalls, logProgressCall{taskID, percentage, notes})
	return m.logProgressErr
}

func (m *mockTaskUpdater) CompleteTask(_ context.Context, taskID, summary string) error {
	m.completeCalls = append(m.completeCalls, completeCall{taskID, summary})
	return m.completeErr
}

func (m *mockTaskUpdater) FailTask(_ context.Context, taskID, reason string) error {
	m.failCalls = append(m.failCalls, failCall{taskID, reason})
	return m.failErr
}

func (m *mockTaskUpdater) PauseTask(_ context.Context, taskID string) error {
	m.pauseCalls = append(m.pauseCalls, taskID)
	return m.pauseErr
}

// --- Mock EscalationCreator ---

type mockEscalationCreator struct {
	calls []escalationCall
	err   error
}

type escalationCall struct {
	taskID         string
	question       string
	options        []string
	executorName   string
	metadata       map[string]string
	contextSummary string
	worktreePath   string
}

func (m *mockEscalationCreator) CreateEscalation(_ context.Context, taskID, question string, options []string, executorName string, metadata map[string]string, contextSummary string, worktreePath string) error {
	m.calls = append(m.calls, escalationCall{taskID, question, options, executorName, metadata, contextSummary, worktreePath})
	return m.err
}

type mockPublisher struct {
	events []taskevents.Event
	err    error
}

func (m *mockPublisher) Publish(_ context.Context, evt taskevents.Event) error {
	m.events = append(m.events, evt)
	return m.err
}

// --- Tests ---

func TestLocalTaskSource_AckTask(t *testing.T) {
	src := NewLocalTaskSource(&mockClaimer{}, &mockTaskUpdater{}, &mockEscalationCreator{})

	err := src.AckTask(context.Background(), "task-1")
	if err != nil {
		t.Fatalf("AckTask should be a no-op, got error: %v", err)
	}
}

func TestLocalTaskSource_Progress(t *testing.T) {
	updater := &mockTaskUpdater{}
	src := NewLocalTaskSource(&mockClaimer{}, updater, &mockEscalationCreator{})

	err := src.Progress(context.Background(), "task-1", 50, "halfway done")
	if err != nil {
		t.Fatalf("Progress returned error: %v", err)
	}

	if len(updater.logProgressCalls) != 1 {
		t.Fatalf("expected 1 LogProgress call, got %d", len(updater.logProgressCalls))
	}

	call := updater.logProgressCalls[0]
	if call.taskID != "task-1" {
		t.Errorf("expected taskID=task-1, got %s", call.taskID)
	}
	if call.percentage != 50 {
		t.Errorf("expected percentage=50, got %d", call.percentage)
	}
	if call.notes != "halfway done" {
		t.Errorf("expected notes='halfway done', got %s", call.notes)
	}
}

func TestLocalTaskSource_Progress_Error(t *testing.T) {
	updater := &mockTaskUpdater{logProgressErr: errors.New("progress failed")}
	src := NewLocalTaskSource(&mockClaimer{}, updater, &mockEscalationCreator{})

	err := src.Progress(context.Background(), "task-1", 50, "halfway done")
	if err == nil {
		t.Fatal("expected error from Progress when updater fails")
	}
}

func TestLocalTaskSource_Complete(t *testing.T) {
	claimer := &mockClaimer{}
	updater := &mockTaskUpdater{}
	publisher := &mockPublisher{}
	src := NewLocalTaskSource(claimer, updater, &mockEscalationCreator{})
	src.SetEventPublisher(publisher)

	result := executor.RunResult{
		Success:       true,
		RevisionCount: 2,
		Duration:      45,
		Output:        "final output",
		Metrics: executor.ExecutionMetrics{
			GateEvaluations: 3,
			Disposition:     "APPROVED",
		},
	}

	err := src.Complete(context.Background(), "task-1", result)
	if err != nil {
		t.Fatalf("Complete returned error: %v", err)
	}

	// Verify updater.CompleteTask was called
	if len(updater.completeCalls) != 1 {
		t.Fatalf("expected 1 CompleteTask call, got %d", len(updater.completeCalls))
	}
	if updater.completeCalls[0].taskID != "task-1" {
		t.Errorf("expected taskID=task-1, got %s", updater.completeCalls[0].taskID)
	}

	// Verify claimer.Release was called
	if claimer.releasedID != "task-1" {
		t.Errorf("expected claimer.Release called with task-1, got %s", claimer.releasedID)
	}

	assertPublishedTaskEvent(t, publisher, "task-1", "task.completed", map[string]any{
		"status":   "completed",
		"summary":  "completed: 3 gate evaluations, 2 revisions, disposition=APPROVED",
		"duration": "45ns",
		"output":   "final output",
	})
}

func TestLocalTaskSource_Complete_UpdaterError(t *testing.T) {
	updater := &mockTaskUpdater{completeErr: errors.New("complete failed")}
	src := NewLocalTaskSource(&mockClaimer{}, updater, &mockEscalationCreator{})

	err := src.Complete(context.Background(), "task-1", executor.RunResult{})
	if err == nil {
		t.Fatal("expected error when updater.CompleteTask fails")
	}
}

func TestLocalTaskSource_Complete_ReleaseError(t *testing.T) {
	claimer := &mockClaimer{releaseErr: errors.New("release failed")}
	updater := &mockTaskUpdater{}
	src := NewLocalTaskSource(claimer, updater, &mockEscalationCreator{})

	err := src.Complete(context.Background(), "task-1", executor.RunResult{})
	if err == nil {
		t.Fatal("expected error when claimer.Release fails")
	}
}

func TestLocalTaskSource_Fail(t *testing.T) {
	claimer := &mockClaimer{}
	updater := &mockTaskUpdater{}
	publisher := &mockPublisher{}
	src := NewLocalTaskSource(claimer, updater, &mockEscalationCreator{})
	src.SetEventPublisher(publisher)

	err := src.Fail(context.Background(), "task-1", "ENGINE_CRASH: something broke")
	if err != nil {
		t.Fatalf("Fail returned error: %v", err)
	}

	// Failure marking now routes through the task-id-keyed lifecycle updater
	// (FailTask), not the release-only claimer.
	if len(updater.failCalls) != 1 {
		t.Fatalf("expected 1 FailTask call, got %d", len(updater.failCalls))
	}
	if updater.failCalls[0].taskID != "task-1" {
		t.Errorf("expected FailTask called with task-1, got %s", updater.failCalls[0].taskID)
	}
	if updater.failCalls[0].reason != "ENGINE_CRASH: something broke" {
		t.Errorf("expected reason 'ENGINE_CRASH: something broke', got %s", updater.failCalls[0].reason)
	}
	if claimer.failedID != "" {
		t.Errorf("claimer.MarkFailed must NOT be called; got %s", claimer.failedID)
	}

	assertPublishedTaskEvent(t, publisher, "task-1", "task.failed", map[string]any{
		"status":  "failed",
		"summary": "ENGINE_CRASH: something broke",
		"reason":  "ENGINE_CRASH: something broke",
	})
}

func TestLocalTaskSource_Fail_Error(t *testing.T) {
	updater := &mockTaskUpdater{failErr: errors.New("fail task error")}
	src := NewLocalTaskSource(&mockClaimer{}, updater, &mockEscalationCreator{})

	err := src.Fail(context.Background(), "task-1", "reason")
	if err == nil {
		t.Fatal("expected error when updater.FailTask fails")
	}
}

func TestLocalTaskSource_Escalate(t *testing.T) {
	esc := &mockEscalationCreator{}
	claimer := &mockClaimer{}
	updater := &mockTaskUpdater{}
	publisher := &mockPublisher{}
	src := NewLocalTaskSource(claimer, updater, esc)
	src.SetEventPublisher(publisher)

	evt := executor.EscalationEvent{
		TaskID:         "task-1",
		Reason:         "BUDGET_EXHAUSTED",
		RevisionCount:  3,
		RevisionBudget: 3,
		TargetEngine:   "claude",
		Metadata:       map[string]string{"worktree_path": "/tmp/ws"},
	}

	err := src.Escalate(context.Background(), "task-1", evt)
	if err != nil {
		t.Fatalf("Escalate returned error: %v", err)
	}

	if len(esc.calls) != 1 {
		t.Fatalf("expected 1 CreateEscalation call, got %d", len(esc.calls))
	}

	call := esc.calls[0]
	if call.taskID != "task-1" {
		t.Errorf("expected taskID=task-1, got %s", call.taskID)
	}
	if len(call.options) != 2 {
		t.Fatalf("expected 2 options (reassign + investigate), got %d", len(call.options))
	}
	if call.options[0] != "reassign to claude" {
		t.Errorf("expected first option 'reassign to claude', got %s", call.options[0])
	}
	if len(updater.pauseCalls) != 1 || updater.pauseCalls[0] != "task-1" {
		t.Fatalf("expected PauseTask for task-1, got %v", updater.pauseCalls)
	}
	if claimer.releasedID != "task-1" {
		t.Fatalf("expected claimer.Release called with task-1, got %q", claimer.releasedID)
	}
	if got := call.metadata["worktree_path"]; got != "/tmp/ws" {
		t.Fatalf("expected metadata worktree_path=/tmp/ws, got %q", got)
	}
	if call.worktreePath != "/tmp/ws" {
		t.Errorf("expected worktreePath=/tmp/ws forwarded to CreateEscalation, got %q", call.worktreePath)
	}

	assertPublishedTaskEvent(t, publisher, "task-1", "task.escalated", map[string]any{
		"status":  "escalated",
		"summary": "Escalation: BUDGET_EXHAUSTED (revisions 3/3)",
		"reason":  "BUDGET_EXHAUSTED",
	})
}

func TestLocalTaskSource_Escalate_NoTargetEngine(t *testing.T) {
	esc := &mockEscalationCreator{}
	src := NewLocalTaskSource(&mockClaimer{}, &mockTaskUpdater{}, esc)

	evt := executor.EscalationEvent{
		TaskID:         "task-1",
		Reason:         "ENGINE_CRASH",
		RevisionCount:  0,
		RevisionBudget: 3,
	}

	err := src.Escalate(context.Background(), "task-1", evt)
	if err != nil {
		t.Fatalf("Escalate returned error: %v", err)
	}

	if len(esc.calls) != 1 {
		t.Fatalf("expected 1 call, got %d", len(esc.calls))
	}

	// Without TargetEngine, only "investigate manually" should appear
	if len(esc.calls[0].options) != 1 {
		t.Fatalf("expected 1 option without TargetEngine, got %d", len(esc.calls[0].options))
	}
	if esc.calls[0].options[0] != "investigate manually" {
		t.Errorf("expected 'investigate manually', got %s", esc.calls[0].options[0])
	}
}

func TestLocalTaskSource_Escalate_Error(t *testing.T) {
	esc := &mockEscalationCreator{err: errors.New("escalation failed")}
	src := NewLocalTaskSource(&mockClaimer{}, &mockTaskUpdater{}, esc)

	err := src.Escalate(context.Background(), "task-1", executor.EscalationEvent{Reason: "TEST"})
	if err == nil {
		t.Fatal("expected error when escalation creator fails")
	}
}

// TestLocalTaskSource_ImplementsInterface verifies compile-time interface compliance.
func TestLocalTaskSource_ImplementsInterface(t *testing.T) {
	var _ executor.TaskSource = (*LocalTaskSource)(nil)
}

func assertPublishedTaskEvent(t *testing.T, publisher *mockPublisher, taskID, eventType string, wantPayload map[string]any) {
	t.Helper()

	if len(publisher.events) != 1 {
		t.Fatalf("expected 1 published event, got %d", len(publisher.events))
	}

	evt := publisher.events[0]
	if evt.TaskID != taskID {
		t.Fatalf("TaskID = %q, want %q", evt.TaskID, taskID)
	}
	if evt.Type != eventType {
		t.Fatalf("Type = %q, want %q", evt.Type, eventType)
	}
	if evt.Timestamp == nil {
		t.Fatal("Timestamp = nil, want non-nil")
	}

	var gotPayload map[string]any
	if err := json.Unmarshal(evt.Payload, &gotPayload); err != nil {
		t.Fatalf("Unmarshal payload: %v", err)
	}
	for key, want := range wantPayload {
		if got := gotPayload[key]; got != want {
			t.Fatalf("payload[%q] = %v, want %v", key, got, want)
		}
	}
}

func TestCompletionSummaryFormatting(t *testing.T) {
	for _, tc := range []struct{ name, raw, want string }{
		{"absent", `{}`, "completed"},
		{"workflow", `{"completion":{"gate_evaluations":3,"revisions":1,"scope":"current_run"}}`, "completed: 3 gate evaluations, 1 revisions (this run)"},
		{"zero", `{"completion":{"gate_evaluations":0,"revisions":0,"scope":"current_run"}}`, "completed: 0 gate evaluations, 0 revisions (this run)"},
		{"partial", `{"completion":{"revisions":0,"scope":"current_run"}}`, "completed: 0 revisions (this run)"},
		{"resume", `{"completion":{"scope":"checkpoint_resume"}}`, "completed (this run; counts unavailable)"},
		{"unknown_run", `{"completion":{"scope":"current_run"}}`, "completed (this run; counts unavailable)"},
		{"precedence", `{"metrics":{"gate_evaluations":42,"disposition":"APPROVED"},"revision_count":42,"completion":{"gate_evaluations":0}}`, "completed: 0 gate evaluations"},
		{"runtime_unchanged", `{"metrics":{"gate_evaluations":3,"disposition":"APPROVED"},"revision_count":2}`, "completed: 3 gate evaluations, 2 revisions, disposition=APPROVED"},
		{"runtime_zero", `{"metrics":{"disposition":"APPROVED"}}`, "completed: 0 gate evaluations, 0 revisions, disposition=APPROVED"},
		{"legacy_partial", `{"revision_count":2}`, "completed: 2 revisions"},
		{"legacy_gate", `{"metrics":{"gate_evaluations":2}}`, "completed: 2 gate evaluations"},
		{"blank", `{"completion":{"disposition":"  "}}`, "completed"},
		{"explicit_runtime", `{"completion":{"gate_evaluations":3,"revisions":2,"disposition":"APPROVED"}}`, "completed: 3 gate evaluations, 2 revisions, disposition=APPROVED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var result executor.RunResult
			if err := json.Unmarshal([]byte(tc.raw), &result); err != nil {
				t.Fatal(err)
			}
			updater := &mockTaskUpdater{}
			publisher := &mockPublisher{}
			src := NewLocalTaskSource(&mockClaimer{}, updater, &mockEscalationCreator{})
			src.SetEventPublisher(publisher)
			if err := src.Complete(context.Background(), "task", result); err != nil {
				t.Fatal(err)
			}
			if got := updater.completeCalls[0].summary; got != tc.want {
				t.Fatalf("summary=%q, want %q", got, tc.want)
			}
			assertPublishedTaskEvent(t, publisher, "task", "task.completed", map[string]any{"status": "completed", "summary": tc.want, "duration": "", "output": ""})
		})
	}
}

// TestPoolCompletionSummaryBytesUnchanged pins the exact pool-path completion
// prose byte for byte. The formatter now lives in core so both placements share
// it; this test is the contract that the move did not change the pool output.
func TestPoolCompletionSummaryBytesUnchanged(t *testing.T) {
	gates, revisions := 3, 2
	result := executor.RunResult{
		Success: true,
		Completion: &executor.CompletionSummary{
			GateEvaluations: &gates,
			Revisions:       &revisions,
			Disposition:     "APPROVED",
			Scope:           executor.CompletionScopeCurrentRun,
			UnavailableGates: []executor.UnavailableGateSummary{{
				GateName:            "code_review",
				FromState:           "in_progress",
				ToState:             "verified",
				Attempt:             2,
				UnavailabilityClass: gate.UnavailabilityUnavailable,
				UnavailableReason:   "no runner",
				PolicyAction:        "fail",
			}},
		},
		WorkspaceResultRef: &executor.WorkspaceResultRef{
			RepositoryCommonDir: "/repo",
			Branch:              "refs/heads/weft/lease/run",
			BaseCommit:          "base-commit",
			HeadCommit:          "head-commit",
		},
	}
	const want = `completed: 3 gate evaluations, 2 revisions, disposition=APPROVED (this run); workspace_result_ref repository_common_dir="/repo" branch=refs/heads/weft/lease/run base_commit=base-commit head_commit=head-commit; unavailable_gate gate_name="code_review" from_state="in_progress" to_state="verified" attempt=2 unavailability_class=unavailable unavailable_reason="no runner" policy_action=fail`
	updater := &mockTaskUpdater{}
	src := NewLocalTaskSource(&mockClaimer{}, updater, &mockEscalationCreator{})
	if err := src.Complete(context.Background(), "task", result); err != nil {
		t.Fatal(err)
	}
	if got := updater.completeCalls[0].summary; got != want {
		t.Fatalf("pool summary changed:\n got=%q\nwant=%q", got, want)
	}
}

// --- Mock Claimer ---

type mockClaimer struct {
	claimErr    error
	releaseErr  error
	markFailErr error

	claimedID    string
	releasedID   string
	failedID     string
	failedReason string
}

func (m *mockClaimer) Claim(_ context.Context, taskID, _ string) error {
	m.claimedID = taskID
	return m.claimErr
}

func (m *mockClaimer) Release(_ context.Context, taskID string) error {
	m.releasedID = taskID
	return m.releaseErr
}

func (m *mockClaimer) MarkFailed(_ context.Context, taskID, reason string) error {
	m.failedID = taskID
	m.failedReason = reason
	return m.markFailErr
}
