package executor

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

// MockTaskSource is a configurable mock implementation of TaskSource for
// testing. All methods delegate to function fields when set, or return
// zero values.
type MockTaskSource struct {
	mu sync.Mutex

	LeaseTaskFn func(ctx context.Context) (*TaskLease, error)
	AckTaskFn   func(ctx context.Context, leaseToken string) error
	ProgressFn  func(ctx context.Context, leaseToken string, percentage int, message string) error
	CompleteFn  func(ctx context.Context, leaseToken string, result RunResult) error
	FailFn      func(ctx context.Context, leaseToken string, reason string) error
	EscalateFn  func(ctx context.Context, leaseToken string, event EscalationEvent) error

	// Call counts for verification.
	LeaseTaskCalls int
	AckTaskCalls   int
	ProgressCalls  int
	CompleteCalls  int
	FailCalls      int
	EscalateCalls  int
}

type taskLeaserSurface interface {
	LeaseTask(ctx context.Context) (*TaskLease, error)
}

// Verify MockTaskSource satisfies the split task source surfaces at compile time.
var _ TaskSource = (*MockTaskSource)(nil)
var _ taskLeaserSurface = (*MockTaskSource)(nil)

func (m *MockTaskSource) LeaseTask(ctx context.Context) (*TaskLease, error) {
	m.mu.Lock()
	m.LeaseTaskCalls++
	m.mu.Unlock()
	if m.LeaseTaskFn != nil {
		return m.LeaseTaskFn(ctx)
	}
	return nil, ErrNoTasks
}

func (m *MockTaskSource) AckTask(ctx context.Context, leaseToken string) error {
	m.mu.Lock()
	m.AckTaskCalls++
	m.mu.Unlock()
	if m.AckTaskFn != nil {
		return m.AckTaskFn(ctx, leaseToken)
	}
	return nil
}

func (m *MockTaskSource) Progress(ctx context.Context, leaseToken string, percentage int, message string) error {
	m.mu.Lock()
	m.ProgressCalls++
	m.mu.Unlock()
	if m.ProgressFn != nil {
		return m.ProgressFn(ctx, leaseToken, percentage, message)
	}
	return nil
}

func (m *MockTaskSource) Complete(ctx context.Context, leaseToken string, result RunResult) error {
	m.mu.Lock()
	m.CompleteCalls++
	m.mu.Unlock()
	if m.CompleteFn != nil {
		return m.CompleteFn(ctx, leaseToken, result)
	}
	return nil
}

func (m *MockTaskSource) Fail(ctx context.Context, leaseToken string, reason string) error {
	m.mu.Lock()
	m.FailCalls++
	m.mu.Unlock()
	if m.FailFn != nil {
		return m.FailFn(ctx, leaseToken, reason)
	}
	return nil
}

func (m *MockTaskSource) Escalate(ctx context.Context, leaseToken string, event EscalationEvent) error {
	m.mu.Lock()
	m.EscalateCalls++
	m.mu.Unlock()
	if m.EscalateFn != nil {
		return m.EscalateFn(ctx, leaseToken, event)
	}
	return nil
}

func TestTaskSourceMock(t *testing.T) {
	t.Run("compile-time interface check", func(t *testing.T) {
		// The var assertions above guarantee this at compile time. This test
		// documents the guarantee explicitly.
		// Compile-time interface checks.
		var _ TaskSource = &MockTaskSource{}
		var _ taskLeaserSurface = &MockTaskSource{}
	})

	t.Run("lease task returns no tasks by default", func(t *testing.T) {
		mock := &MockTaskSource{}

		lease, err := mock.LeaseTask(context.Background())
		if err != ErrNoTasks {
			t.Errorf("expected ErrNoTasks, got %v", err)
		}
		if lease != nil {
			t.Error("expected nil lease when no tasks available")
		}
	})

	t.Run("lease task returns task", func(t *testing.T) {
		taskSpec := json.RawMessage(`{"title":"implement feature X"}`)
		mock := &MockTaskSource{
			LeaseTaskFn: func(_ context.Context) (*TaskLease, error) {
				return &TaskLease{
					LeaseToken: "token-abc",
					TaskID:     "task-42",
					TaskSpec:   taskSpec,
					Contract: TaskContract{
						ExecutionTimeout: 15 * time.Minute,
						RevisionBudget:   2,
						GateNames:        []string{"design", "code"},
						WorkspaceMode:    "worktree",
						RepoURL:          "https://github.com/example/repo",
						Branch:           "main",
					},
					LeaseTimeout: 30 * time.Minute,
				}, nil
			},
		}

		lease, err := mock.LeaseTask(context.Background())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if lease.LeaseToken != "token-abc" {
			t.Errorf("expected lease token %q, got %q", "token-abc", lease.LeaseToken)
		}
		if lease.TaskID != "task-42" {
			t.Errorf("expected task ID %q, got %q", "task-42", lease.TaskID)
		}
		if lease.Contract.RevisionBudget != 2 {
			t.Errorf("expected revision budget 2, got %d", lease.Contract.RevisionBudget)
		}
		if lease.Contract.WorkspaceMode != "worktree" {
			t.Errorf("expected workspace mode %q, got %q", "worktree", lease.Contract.WorkspaceMode)
		}
		if len(lease.Contract.GateNames) != 2 {
			t.Errorf("expected 2 gate names, got %d", len(lease.Contract.GateNames))
		}
	})

	t.Run("ack task", func(t *testing.T) {
		var capturedToken string
		mock := &MockTaskSource{
			AckTaskFn: func(_ context.Context, token string) error {
				capturedToken = token
				return nil
			},
		}

		err := mock.AckTask(context.Background(), "token-abc")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if capturedToken != "token-abc" {
			t.Errorf("expected token %q, got %q", "token-abc", capturedToken)
		}
		if mock.AckTaskCalls != 1 {
			t.Errorf("expected 1 ack call, got %d", mock.AckTaskCalls)
		}
	})

	t.Run("ack task with expired lease", func(t *testing.T) {
		mock := &MockTaskSource{
			AckTaskFn: func(_ context.Context, _ string) error {
				return ErrLeaseExpired
			},
		}

		err := mock.AckTask(context.Background(), "expired-token")
		if err != ErrLeaseExpired {
			t.Errorf("expected ErrLeaseExpired, got %v", err)
		}
	})

	t.Run("progress", func(t *testing.T) {
		var capturedPct int
		var capturedMsg string
		mock := &MockTaskSource{
			ProgressFn: func(_ context.Context, _ string, pct int, msg string) error {
				capturedPct = pct
				capturedMsg = msg
				return nil
			},
		}

		err := mock.Progress(context.Background(), "token-abc", 50, "halfway done")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if capturedPct != 50 {
			t.Errorf("expected percentage 50, got %d", capturedPct)
		}
		if capturedMsg != "halfway done" {
			t.Errorf("expected message %q, got %q", "halfway done", capturedMsg)
		}
		if mock.ProgressCalls != 1 {
			t.Errorf("expected 1 progress call, got %d", mock.ProgressCalls)
		}
	})

	t.Run("complete", func(t *testing.T) {
		var capturedResult RunResult
		mock := &MockTaskSource{
			CompleteFn: func(_ context.Context, _ string, result RunResult) error {
				capturedResult = result
				return nil
			},
		}

		result := RunResult{
			Success: true,
			GateResults: []gate.GateResult{
				{Passed: true, GateName: "design"},
				{Passed: true, GateName: "code"},
			},
			Artifacts:     []string{"output.txt"},
			Duration:      5 * time.Minute,
			RevisionCount: 1,
			Metrics: ExecutionMetrics{
				GateEvaluations: 3,
				FindingsCount:   2,
				FinalScore:      0.95,
				Disposition:     "APPROVED",
			},
		}

		err := mock.Complete(context.Background(), "token-abc", result)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !capturedResult.Success {
			t.Error("expected success=true")
		}
		if len(capturedResult.GateResults) != 2 {
			t.Errorf("expected 2 gate results, got %d", len(capturedResult.GateResults))
		}
		if capturedResult.Metrics.Disposition != "APPROVED" {
			t.Errorf("expected disposition APPROVED, got %q", capturedResult.Metrics.Disposition)
		}
		if capturedResult.Metrics.FinalScore != 0.95 {
			t.Errorf("expected final score 0.95, got %f", capturedResult.Metrics.FinalScore)
		}
		if mock.CompleteCalls != 1 {
			t.Errorf("expected 1 complete call, got %d", mock.CompleteCalls)
		}
	})

	t.Run("fail", func(t *testing.T) {
		var capturedReason string
		mock := &MockTaskSource{
			FailFn: func(_ context.Context, _ string, reason string) error {
				capturedReason = reason
				return nil
			},
		}

		err := mock.Fail(context.Background(), "token-abc", "ENGINE_CRASH: engine timeout")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if capturedReason != "ENGINE_CRASH: engine timeout" {
			t.Errorf("expected captured reason %q, got %q", "ENGINE_CRASH: engine timeout", capturedReason)
		}
		if mock.FailCalls != 1 {
			t.Errorf("expected 1 fail call, got %d", mock.FailCalls)
		}
	})

	t.Run("error sentinel values", func(t *testing.T) {
		// Verify error codes are distinct.
		errs := []error{ErrNoTasks, ErrNotRegistered, ErrUnhealthy, ErrLeaseExpired, ErrLeaseNotFound}
		for i := 0; i < len(errs); i++ {
			for j := i + 1; j < len(errs); j++ {
				if errs[i] == errs[j] {
					t.Errorf("error codes %d and %d should be distinct", i, j)
				}
			}
		}
	})

	t.Run("call counting", func(t *testing.T) {
		mock := &MockTaskSource{}
		ctx := context.Background()

		_, _ = mock.LeaseTask(ctx)
		_ = mock.AckTask(ctx, "t")
		_ = mock.Progress(ctx, "t", 10, "msg")
		_ = mock.Complete(ctx, "t", RunResult{})
		_ = mock.Fail(ctx, "t", "test")

		if mock.LeaseTaskCalls != 1 {
			t.Errorf("expected 1 lease task call, got %d", mock.LeaseTaskCalls)
		}
		if mock.AckTaskCalls != 1 {
			t.Errorf("expected 1 ack call, got %d", mock.AckTaskCalls)
		}
		if mock.ProgressCalls != 1 {
			t.Errorf("expected 1 progress call, got %d", mock.ProgressCalls)
		}
		if mock.CompleteCalls != 1 {
			t.Errorf("expected 1 complete call, got %d", mock.CompleteCalls)
		}
		if mock.FailCalls != 1 {
			t.Errorf("expected 1 fail call, got %d", mock.FailCalls)
		}
	})
}
