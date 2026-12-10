package daemoncontract_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	publicproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/cli"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

func TestDaemonProgressRefusalProducer(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	id := h.SeedTask(json.RawMessage(`{}`), executor.TaskContract{}, "engine", nil)
	servertest.MustResultBytes(t, h.Call("worker_lease", publicproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion}))
	seedLegacyEmptyClaim(t, h, id)
	resp := h.Call("worker_progress", hostProgressParams{LeaseToken: id, Percentage: 20, Message: `{"workflow_state":"working"}`})
	if resp.Error == nil || resp.Error.Code != "REPORT_REFUSED" {
		t.Fatalf("storage refusal must cross stdio as REPORT_REFUSED, got %+v", resp.Error)
	}
	if !strings.Contains(resp.Error.Message, "stale (empty) claim") {
		t.Errorf("refusal cause lost: %s", resp.Error.Message)
	}
	rows, err := h.Store.ListTaskProgress(context.Background(), storage.TaskProgressFilter{TaskID: id})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || !strings.Contains(rows[0].Notes, `"kind":"progress_report_failure"`) || !strings.Contains(rows[0].Notes, `"outcome":"refused"`) {
		t.Fatalf("missing durable progress refusal receipt: %+v", rows)
	}
}

func TestDaemonLifecycleProgressRefusalProducer(t *testing.T) {
	t.Parallel()
	h := newLifecycleTestHarness(t)
	id := h.seedReleaseTask("refusal", "high")
	acquisition := h.schedulerGrant(id)
	// Keep the actual acquisition/claim while presenting a non-work status to
	// the progress policy, so refusal is diagnosed under valid authority.
	if _, err := h.store.DB().Exec(`UPDATE tasks SET status='todo' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	resp := h.schedulerResponse(acquisition, publicproto.SchedulerLifecycleCommand{Kind: "progress", Percentage: schedulerWirePtr(10), Notes: schedulerWirePtr("attempt")})
	if resp.Error == nil || resp.Error.Code != "REPORT_REFUSED" {
		t.Fatalf("lifecycle refusal class lost: %v", resp.Error)
	}
	rows, err := h.store.ListTaskProgress(context.Background(), storage.TaskProgressFilter{TaskID: id})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || !strings.Contains(rows[0].Notes, `"outcome":"refused"`) {
		t.Fatalf("missing refusal receipt: %+v", rows)
	}
}
func TestDaemonProgressUnavailableProducer(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	id := h.SeedTask(json.RawMessage(`{}`), executor.TaskContract{}, "engine", nil)
	servertest.MustResultBytes(t, h.Call("worker_lease", publicproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion}))
	// A real storage read failure must not be labeled a lifecycle refusal.
	if _, err := h.Store.DB().ExecContext(context.Background(), "ALTER TABLE tasks RENAME TO unavailable_tasks"); err != nil {
		t.Fatal(err)
	}
	resp := h.Call("worker_progress", hostProgressParams{LeaseToken: id, Percentage: 20, Message: "attempt"})
	if resp.Error == nil || resp.Error.Code != "REPORT_UNAVAILABLE" {
		t.Fatalf("store outage class lost: %v", resp.Error)
	}
}

func seedLegacyEmptyClaim(t *testing.T, h *servertest.WorkerHarness, id string) {
	t.Helper()
	// Simulate a legacy row whose lifecycle and owner disagree.
	conn, err := h.Store.DB().Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(context.Background(), "PRAGMA ignore_check_constraints = ON"); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = conn.ExecContext(context.Background(), "PRAGMA ignore_check_constraints = OFF") }()
	if _, err := conn.ExecContext(context.Background(), "UPDATE tasks SET status = 'claimed', claimed_by = '' WHERE id = ?", id); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(context.Background(), "PRAGMA ignore_check_constraints = OFF"); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
}

// progressStdioSource uses the production wire decoder at the runner boundary.
type progressStdioSource struct {
	h                *servertest.WorkerHarness
	fails, completes int
}

func (s *progressStdioSource) AckTask(context.Context, string) error { return nil }
func responseError(resp transport.Response) error {
	if resp.Error != nil {
		return resp.Error
	}
	return nil
}
func (s *progressStdioSource) Progress(ctx context.Context, token string, pct int, message string) error {
	return daemonproto.DecodeProgressReportError(ctx, responseError(s.h.Call("worker_progress", hostProgressParams{LeaseToken: token, Percentage: pct, Message: message})))
}
func (s *progressStdioSource) Fail(_ context.Context, token, reason string) error {
	s.fails++
	return responseError(s.h.Call("worker_fail", hostFailParams{LeaseToken: token, Reason: reason}))
}
func (s *progressStdioSource) Complete(context.Context, string, executor.RunResult) error {
	s.completes++
	return nil
}
func (*progressStdioSource) Escalate(context.Context, string, executor.EscalationEvent) error {
	return errors.New("unexpected escalation")
}

type progressTestWorkspace struct{ root string }

func (p progressTestWorkspace) Provision(context.Context, executor.ProvisionOpts) (*executor.Workspace, error) {
	return &executor.Workspace{RootDir: p.root}, nil
}
func (progressTestWorkspace) Cleanup(context.Context, *executor.Workspace) error { return nil }

type progressTestEngine struct{ calls int }

func (e *progressTestEngine) Execute(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
	e.calls++
	return gate.StageOutput{}, nil
}

type progressTestGates struct{}

func (progressTestGates) RunGates(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
	result := &gate.RunResult{Accepted: true}
	for _, name := range names {
		result.Merge(gate.GateResult{GateName: name, Passed: true})
	}
	return result, nil
}

func TestDaemonProgressRefusalDurableRunnerFailure(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	id := h.SeedTask(json.RawMessage(`{}`), executor.TaskContract{}, "engine", nil)
	var lease hostPluginWorkerLease
	if err := json.Unmarshal(servertest.MustResultBytes(t, h.Call("worker_lease", publicproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})), &lease); err != nil {
		t.Fatal(err)
	}
	if lease.TaskID != id {
		t.Fatalf("wrong lease %s", lease.TaskID)
	}
	seedLegacyEmptyClaim(t, h, id)
	source := &progressStdioSource{h: h}
	engine := &progressTestEngine{}
	runner := worker.NewWorkflowRunner(source, func(string) (executor.RuntimeEngine, error) { return engine, nil }, progressTestWorkspace{h.Root}, progressTestGates{})
	err := runner.RunWorkflow(context.Background(), &executor.TaskLease{TaskID: id, LeaseToken: lease.LeaseToken, RequiredEngine: "engine", Workflow: &executor.WorkflowSpec{ProcessYAML: `
process: {name: pipeline}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [done]}
`}})
	var handled *executor.HandledRunError
	var progress *executor.ProgressReportError
	if !errors.As(err, &handled) || !errors.As(err, &progress) || progress.Outcome != "refused" || source.fails != 1 || source.completes != 0 || engine.calls != 0 {
		t.Fatalf("real producer failed to stop runner: %v fail=%d complete=%d executions=%d", err, source.fails, source.completes, engine.calls)
	}
	current, err := h.TaskSvc.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if current.Status != model.TaskStatusBlocked || current.ClaimedBy != "" {
		t.Fatalf("ordinary Fail did not block/clear claim: %+v", current)
	}
	var queueState string
	if err := h.Store.DB().QueryRowContext(context.Background(), "SELECT status FROM task_queue WHERE task_id = ?", id).Scan(&queueState); err != nil {
		t.Fatal(err)
	}
	if queueState != "failed" {
		t.Fatalf("ordinary Fail queue disposition: %s", queueState)
	}
	if err := h.Store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := sqlite.New(h.Root+"/test.db", h.Root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	rows, err := reopened.ListTaskProgress(context.Background(), storage.TaskProgressFilter{TaskID: id})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("persisted receipts=%d want 1", len(rows))
	}
	var receipt struct {
		Kind       string `json:"kind"`
		Version    int    `json:"schema_version"`
		Outcome    string `json:"outcome"`
		Message    string `json:"attempted_message"`
		Percentage int    `json:"attempted_percentage"`
		Cause      string `json:"cause"`
	}
	if err := json.Unmarshal([]byte(rows[0].Notes), &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.Kind != "progress_report_failure" || receipt.Version != 1 || receipt.Outcome != "refused" || receipt.Percentage != 10 || !strings.Contains(receipt.Message, `"workflow_state":"working"`) || !strings.Contains(receipt.Cause, "stale (empty) claim") {
		t.Fatalf("reopened store lost refusal evidence: %+v", receipt)
	}
}

func TestDaemonProgressOwnerMismatchProducer(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	id := h.SeedTask(json.RawMessage(`{}`), executor.TaskContract{}, "engine", nil)
	var lease publicproto.WorkerLeaseResult
	if err := json.Unmarshal(servertest.MustResultBytes(t, h.Call("worker_lease", publicproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})), &lease); err != nil {
		t.Fatal(err)
	}
	if lease.TaskID != id {
		t.Fatal("test did not acquire target lease")
	}
	if _, err := h.TaskSvc.Claim(context.Background(), id, "other-owner"); err != nil {
		t.Fatal(err)
	}
	resp := h.Call("worker_progress", hostProgressParams{LeaseToken: lease.LeaseToken, Percentage: 20, Message: "attempt"})
	if resp.Error == nil || resp.Error.Code != "LEASE_LOST" {
		t.Fatalf("ownership refusal lost: %v", resp.Error)
	}
	var lost *executor.LeaseLostError
	captured := h.Bindings[lease.LeaseToken]
	if captured.Lease == nil {
		t.Fatal("lease acquisition did not capture execution binding")
	}
	binding := executor.LeaseBinding{TaskID: id, ExecutionID: captured.ExecutionID, Lease: *captured.Lease}
	mapped := cli.MapPluginWorkerError(executor.WithLeaseBinding(context.Background(), binding), resp.Error)
	if !errors.As(mapped, &lost) || lost.Loss.Reason != executor.LeaseLossOwnerMismatch {
		t.Fatalf("progress did not reach real owner-mismatch path: %v", mapped)
	}
	current, err := h.TaskSvc.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if current.Status != model.TaskStatusClaimed || current.ClaimedBy != "other-owner" {
		t.Fatal("refused write changed lifecycle")
	}
}
