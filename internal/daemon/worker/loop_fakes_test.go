package worker

import (
	"context"
	"sync"
	"sync/atomic"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreworker "wefthq.dev/weft/core/worker"
)

// mockBackend implements the split worker loop dependencies for testing.
// Slice fields (acked, completed, failed) are protected by mu for concurrent access.
type mockBackend struct {
	mu            sync.Mutex
	registerResp  coreworker.RegisterResponse
	registerErr   error
	leases        []*executor.TaskLease
	leaseIdx      atomic.Int32
	acked         []string
	completed     []string
	failed        []string
	heartbeatResp coreworker.HeartbeatResponse
	closed        atomic.Int32
}

func (m *mockBackend) Register(_ context.Context, _ coreworker.WorkerIdentity) (coreworker.RegisterResponse, error) {
	return m.registerResp, m.registerErr
}

func (m *mockBackend) Heartbeat(_ context.Context) (coreworker.HeartbeatResponse, error) {
	return m.heartbeatResp, nil
}

func (m *mockBackend) LeaseTask(_ context.Context) (*executor.TaskLease, error) {
	idx := int(m.leaseIdx.Add(1) - 1)
	if idx >= len(m.leases) {
		return nil, executor.ErrNoTasks
	}
	return m.leases[idx], nil
}

func (m *mockBackend) AckTask(_ context.Context, leaseToken string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.acked = append(m.acked, leaseToken)
	return nil
}

func (m *mockBackend) Progress(_ context.Context, _ string, _ int, _ string) error {
	return nil
}

func (m *mockBackend) Complete(_ context.Context, leaseToken string, _ executor.RunResult) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.completed = append(m.completed, leaseToken)
	return nil
}

func (m *mockBackend) Fail(_ context.Context, leaseToken string, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failed = append(m.failed, leaseToken)
	return nil
}

func (m *mockBackend) Escalate(_ context.Context, _ string, _ executor.EscalationEvent) error {
	return nil
}

func (m *mockBackend) Close() error {
	m.closed.Add(1)
	return nil
}

// getAcked returns a copy of the acked slice (thread-safe).
func (m *mockBackend) getAcked() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, len(m.acked))
	copy(out, m.acked)
	return out
}

// getCompleted returns a copy of the completed slice (thread-safe).
func (m *mockBackend) getCompleted() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, len(m.completed))
	copy(out, m.completed)
	return out
}

type mockLeaser struct {
	leases   []*executor.TaskLease
	leaseIdx atomic.Int32
	closed   atomic.Int32
}

func (m *mockLeaser) LeaseTask(_ context.Context) (*executor.TaskLease, error) {
	idx := int(m.leaseIdx.Add(1) - 1)
	if idx >= len(m.leases) {
		return nil, executor.ErrNoTasks
	}
	return m.leases[idx], nil
}

func (m *mockLeaser) Close() error {
	m.closed.Add(1)
	return nil
}

type mockReporter struct {
	mu        sync.Mutex
	acked     []string
	completed []string
	failed    []string
	closed    atomic.Int32
}

func (m *mockReporter) AckTask(_ context.Context, leaseToken string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.acked = append(m.acked, leaseToken)
	return nil
}

func (m *mockReporter) Progress(_ context.Context, _ string, _ int, _ string) error {
	return nil
}

func (m *mockReporter) Complete(_ context.Context, leaseToken string, _ executor.RunResult) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.completed = append(m.completed, leaseToken)
	return nil
}

func (m *mockReporter) Fail(_ context.Context, leaseToken string, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failed = append(m.failed, leaseToken)
	return nil
}

func (m *mockReporter) Escalate(_ context.Context, _ string, _ executor.EscalationEvent) error {
	return nil
}

func (m *mockReporter) Close() error {
	m.closed.Add(1)
	return nil
}

func (m *mockReporter) getAcked() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, len(m.acked))
	copy(out, m.acked)
	return out
}

func (m *mockReporter) getCompleted() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, len(m.completed))
	copy(out, m.completed)
	return out
}

type mockLifecycle struct {
	registerResp  coreworker.RegisterResponse
	heartbeatResp coreworker.HeartbeatResponse
	registers     atomic.Int32
	heartbeats    atomic.Int32
	closed        atomic.Int32
}

func (m *mockLifecycle) Register(_ context.Context, _ coreworker.WorkerIdentity) (coreworker.RegisterResponse, error) {
	m.registers.Add(1)
	return m.registerResp, nil
}

func (m *mockLifecycle) Heartbeat(_ context.Context) (coreworker.HeartbeatResponse, error) {
	m.heartbeats.Add(1)
	return m.heartbeatResp, nil
}

func (m *mockLifecycle) Close() error {
	m.closed.Add(1)
	return nil
}

// Verify mockBackend satisfies the split worker interfaces at compile time.
var _ TaskLeaser = (*mockBackend)(nil)
var _ executor.TaskSource = (*mockBackend)(nil)
var _ WorkerLifecycle = (*mockBackend)(nil)

// simpleEngine is a test RuntimeEngine that returns a fixed StageOutput.
type simpleEngine struct {
	runFunc func(ctx context.Context, lease executor.TaskLease, ws *executor.Workspace) (string, error)
}

func (e *simpleEngine) Execute(ctx context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	output, err := e.runFunc(ctx, lease, ws)
	if err != nil {
		return gate.StageOutput{}, err
	}
	return gate.StageOutput{
		Stage: "execute",
		Data:  output,
	}, nil
}

// noOpGateRunner passes all gates.
type noOpGateRunner struct{}

func (n *noOpGateRunner) RunGates(_ context.Context, _ []string, _ gate.StageOutput) (*gate.RunResult, error) {
	return &gate.RunResult{Accepted: true}, nil
}
