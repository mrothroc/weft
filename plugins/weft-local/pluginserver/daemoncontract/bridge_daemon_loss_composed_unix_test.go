//go:build unix

package daemoncontract_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/cli"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	hostexecutor "wefthq.dev/weft/internal/executor"
	hostmcp "wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/roster"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayload"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

// This adapter uses real plugin handlers, their JSON wire shapes, and the host's
// production error mapping. It does not multiplex the single-reader stdio test
// client, which is intentionally not a concurrent transport implementation.
type composedBridge struct {
	h                    *servertest.WorkerHarness
	polled               chan struct{}
	once                 sync.Once
	healthyTask          string
	healthyRenewals      atomic.Int32
	healthyRenewEntered  chan struct{}
	healthyRenewRelease  chan struct{}
	healthyRenewReturned chan struct{}
	healthyCommitted     chan struct{}
	healthyAckRelease    chan struct{}
	healthyMu            sync.Mutex
	healthyBinding       executor.LeaseBinding
	healthyAccepted      atomic.Bool
}

func (b *composedBridge) call(ctx context.Context, method string, params any, out any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	result, err := b.h.Registry.HandleRequest(ctx, "composed", daemonproto.ComponentDaemon, method, raw)
	if err != nil {
		return cli.MapPluginWorkerError(ctx, err)
	}
	if out != nil {
		return json.Unmarshal(result, out)
	}
	return nil
}
func (b *composedBridge) LeaseTask(ctx context.Context) (*executor.TaskLease, error) {
	var result coreproto.WorkerLeaseResult
	err := b.call(ctx, "worker_lease", coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(b.h.T), RunContractVersion: daemonproto.RunContractVersion}, &result)
	if errors.Is(err, executor.ErrNoTasks) {
		b.once.Do(func() { close(b.polled) })
	}
	if err != nil {
		return nil, err
	}
	lease := result.ToTaskLease()
	return &lease, nil
}
func (b *composedBridge) Register(ctx context.Context, id coreworker.WorkerIdentity) (coreworker.RegisterResponse, error) {
	var out coreworker.RegisterResponse
	err := b.call(ctx, "worker_register", daemonproto.WorkerRegisterParams{Identity: id}, &out)
	out.HeartbeatInterval = 500 * time.Millisecond
	return out, err
}
func (b *composedBridge) Heartbeat(ctx context.Context) (coreworker.HeartbeatResponse, error) {
	var out coreworker.HeartbeatResponse
	err := b.call(ctx, "worker_heartbeat", nil, &out)
	return out, err
}
func (b *composedBridge) RenewLease(ctx context.Context, ref executor.LeaseRef) (coreworker.LeaseRenewal, error) {
	binding, _ := executor.LeaseBindingFromContext(ctx)
	held := binding.TaskID == b.healthyTask && b.healthyRenewals.Add(1) == 2
	if held {
		close(b.healthyRenewEntered)
		<-b.healthyRenewRelease
		defer close(b.healthyRenewReturned)
	}
	var out coreworker.LeaseRenewal
	err := b.call(ctx, coreproto.MethodWorkerRenew, coreproto.BindingFromContext(ctx), &out)
	return out, err
}
func (b *composedBridge) DeclineLease(ctx context.Context, ref executor.LeaseRef) error {
	return b.call(ctx, coreproto.MethodWorkerDecline, coreproto.BindingFromContext(ctx), nil)
}
func (b *composedBridge) Close() error { return nil }
func (b *composedBridge) AckTask(ctx context.Context, token string) error {
	binding, _ := executor.LeaseBindingFromContext(ctx)
	if binding.TaskID == b.healthyTask {
		b.healthyMu.Lock()
		b.healthyBinding = binding
		b.healthyMu.Unlock()
	}
	return b.call(ctx, "worker_ack", daemonproto.LeaseTokenParams{WorkerExecutionBinding: coreproto.BindingFromContext(ctx), LeaseToken: token}, nil)
}
func (b *composedBridge) Progress(ctx context.Context, token string, pct int, msg string) error {
	return b.call(ctx, "worker_progress", daemonproto.WorkerProgressParams{WorkerExecutionBinding: coreproto.BindingFromContext(ctx), LeaseToken: token, Percentage: pct, Message: msg}, nil)
}
func (b *composedBridge) Complete(ctx context.Context, token string, result executor.RunResult) error {
	err := b.call(ctx, "worker_complete", coreproto.WorkerCompleteParams{WorkerExecutionBinding: coreproto.BindingFromContext(ctx), LeaseToken: token, Result: result}, nil)
	binding, _ := executor.LeaseBindingFromContext(ctx)
	if binding.TaskID == b.healthyTask {
		close(b.healthyCommitted)
		<-b.healthyAckRelease
		if err == nil {
			b.healthyAccepted.Store(true)
		}
	}
	return err
}
func (b *composedBridge) Fail(ctx context.Context, token, reason string) error {
	return b.call(ctx, "worker_fail", coreproto.WorkerFailParams{WorkerExecutionBinding: coreproto.BindingFromContext(ctx), LeaseToken: token, Reason: reason}, nil)
}
func (b *composedBridge) Escalate(ctx context.Context, token string, event executor.EscalationEvent) error {
	return b.call(ctx, "worker_escalate", coreproto.WorkerEscalateParams{WorkerExecutionBinding: coreproto.BindingFromContext(ctx), LeaseToken: token, Event: event}, nil)
}
func (b *composedBridge) RecordGateEvaluation(ctx context.Context, record executor.GateEvaluationRecord) error {
	return b.call(ctx, "worker_gate_evaluation", daemonproto.WorkerGateEvaluationParams{WorkerExecutionBinding: coreproto.BindingFromContext(ctx), Record: record}, nil)
}
func (b *composedBridge) ReportLeaseLoss(ctx context.Context, loss executor.LeaseLoss) error {
	return b.call(ctx, coreproto.MethodWorkerLeaseLost, coreproto.WorkerLeaseLostParams{Loss: loss}, nil)
}

type bridgeProcessReady struct {
	mu     sync.Mutex
	buffer string
	once   sync.Once
	ready  chan [2]int
}

func (w *bridgeProcessReady) Write(raw []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buffer += string(raw)
	if strings.Contains(w.buffer, "\n") {
		parts := strings.Fields(w.buffer)
		if len(parts) >= 2 {
			a, _ := strconv.Atoi(parts[0])
			b, _ := strconv.Atoi(parts[1])
			w.once.Do(func() { w.ready <- [2]int{a, b} })
		}
	}
	return len(raw), nil
}

type bridgeLossEngine struct {
	revokedTask      string
	writer           *bridgeProcessReady
	revoked, healthy *atomic.Int32
	gone             chan struct{}
	healthyReady     <-chan struct{}
}

func (e bridgeLossEngine) Execute(ctx context.Context, lease executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	if lease.TaskID != e.revokedTask {
		e.healthy.Add(1)
		<-e.healthyReady
		return gate.StageOutput{Data: "healthy"}, nil
	}
	e.revoked.Add(1)
	// AC 1/9: collect real identity/census evidence for this actual child.
	ctx = execproc.WithProcessIdentityProbe(ctx, procidentity.ExecutionProbe{})
	result := execproc.Run(ctx, execproc.Spec{Binary: "/bin/sh", Args: []string{"-c", "sleep 30 & echo $$ $!; wait"}, StdoutTee: e.writer, WaitDelay: time.Second})
	close(e.gone)
	return gate.StageOutput{}, result.Err
}

type bridgeLossGates struct{ calls *atomic.Int32 }

func (g bridgeLossGates) RunGates(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
	g.calls.Add(1)
	result := &gate.RunResult{Accepted: true}
	for _, name := range names {
		result.Results = append(result.Results, gate.GateResult{GateName: name, Passed: true})
	}
	return result, nil
}
func TestWorkerLossComposesProcessSessionSlotAndPublicRecord(t *testing.T) {
	testWorkerLossComposesProcessSessionSlotAndPublicRecord(t, false)
}

func TestRenewalFailureComposesProcessSessionSlotAndPublicRecord(t *testing.T) {
	testWorkerLossComposesProcessSessionSlotAndPublicRecord(t, true)
}

func testWorkerLossComposesProcessSessionSlotAndPublicRecord(t *testing.T, renewalFailure bool) {
	for _, scoped := range []bool{false, true} {
		name := "unscoped-row"
		if scoped {
			name = "scoped-row"
		}
		t.Run(name, func(t *testing.T) { runWorkerLossComposesProcessSessionSlotAndPublicRecord(t, renewalFailure, scoped) })
	}
}

func runWorkerLossComposesProcessSessionSlotAndPublicRecord(t *testing.T, renewalFailure, scoped bool) {
	h := servertest.NewWorkerHarness(t)
	registerLegacyTestWorker(h, t)
	a := h.SeedTask(json.RawMessage(`{}`), executor.TaskContract{GateNames: []string{"inspect"}}, "engine", nil)
	session, err := h.Store.BeginWorkSession(context.Background(), model.BeginWorkSession{AgentID: "dispatcher", TaskID: a, RepoRoot: h.Root, ExecutionSource: "daemon", BaselineGitSHA: "baseline"})
	if err != nil {
		t.Fatal(err)
	}
	payload := servertest.MustEncodeQueuePayload(t, queuepayload.Spec{TaskSpec: json.RawMessage(fmt.Sprintf(`{"context":{"extra":{"work_session_id":%q}}}`, session.ID)), RequiredEngine: "engine", Contract: executor.TaskContract{GateNames: []string{"inspect"}}})
	if _, err = h.Store.DB().Exec(`UPDATE task_queue SET task_spec=?,priority=100 WHERE task_id=?`, []byte(payload), a); err != nil {
		t.Fatal(err)
	}
	healthyTask := h.SeedTask(json.RawMessage(`{}`), executor.TaskContract{GateNames: []string{"inspect"}}, "engine", nil)
	rowRoot := ""
	if scoped {
		rowRoot = h.Root
		if _, err := h.Store.DB().Exec(`UPDATE task_queue SET project_root=?`, h.Root); err != nil {
			t.Fatal(err)
		}
	}
	var matchingRows int
	if err := h.Store.DB().QueryRow(`SELECT COUNT(*) FROM task_queue WHERE project_root=?`, rowRoot).Scan(&matchingRows); err != nil || matchingRows != 2 {
		t.Fatalf("composed stored root=%q matches %d rows, want both grants: %v", rowRoot, matchingRows, err)
	}
	backend := &composedBridge{h: h, polled: make(chan struct{}), healthyTask: healthyTask, healthyRenewEntered: make(chan struct{}), healthyRenewRelease: make(chan struct{}), healthyRenewReturned: make(chan struct{}), healthyCommitted: make(chan struct{}), healthyAckRelease: make(chan struct{})}
	writer := &bridgeProcessReady{ready: make(chan [2]int, 1)}
	gone := make(chan struct{})
	var revoked, healthy, gates atomic.Int32
	loop := coreworker.NewWorkerLoop(backend, backend, backend, func(string) (executor.RuntimeEngine, error) {
		return bridgeLossEngine{a, writer, &revoked, &healthy, gone, backend.healthyRenewEntered}, nil
	}, progressTestWorkspace{h.Root}, bridgeLossGates{&gates}, coreworker.WorkerIdentity{WorkerID: servertest.WorkerID, Engines: []string{"engine"}, MaxParallel: 1, Labels: map[string]string{coreworker.ProjectRootLabel: h.Root}}, 1, time.Millisecond, time.Millisecond)
	registry, _ := runtimeregistry.NewAt(t.TempDir())
	identity := runtimeregistry.Entry{WorkerID: servertest.WorkerID, PID: 1, StartedAt: time.Now().UTC(), Exe: "test", Mode: runtimeregistry.ModeForeground, ProjectRoot: h.Root}
	if err = registry.Write(identity); err != nil {
		t.Fatal(err)
	}
	confirmed := make(chan executor.LeaseLoss, 1)
	var lossesMu sync.Mutex
	var losses []executor.LeaseLoss
	loop.SetLeaseLossObserver(func(loss executor.LeaseLoss, state string) {
		lossesMu.Lock()
		losses = append(losses, loss)
		lossesMu.Unlock()
		if err := registry.RecordLeaseLoss(identity, loss, state); err != nil {
			t.Error(err)
		}
		if state == "confirmed" {
			select {
			case confirmed <- loss:
			default:
			}
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() { defer close(finished); done <- loop.Run(ctx) }()
	defer func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(6 * time.Second):
			t.Error("composed cleanup did not drain")
		}
	}()
	healthyScheduleDone := make(chan struct{})
	go func() {
		defer close(healthyScheduleDone)
		select {
		case <-backend.healthyRenewEntered:
		case <-ctx.Done():
			return
		}
		// The healthy execution finishes while its admitted renewal is held.
		// Reservation must join that attempt before provider-side completion.
		select {
		case <-backend.healthyCommitted:
		case <-time.After(100 * time.Millisecond):
		}
		close(backend.healthyRenewRelease)
		<-backend.healthyRenewReturned
		time.Sleep(100 * time.Millisecond)
		close(backend.healthyAckRelease)
	}()
	var pids [2]int
	select {
	case pids = <-writer.ready:
	case <-time.After(3 * time.Second):
		t.Fatal("composed bridge engine did not start")
	}
	for _, pid := range pids {
		if pid <= 0 {
			t.Fatalf("invalid pids: %v", pids)
		}
	}
	defer func() {
		for _, pid := range pids {
			if pid > 0 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	}()
	expectedReason := executor.LeaseLossOwnerMismatch
	if renewalFailure {
		expectedReason = executor.LeaseLossRenewalUnavailable
		// Only worker_renew writes lease_expires_at. Heartbeat remains a healthy
		// read, so the real renewal refusal must drive the exact handle's loss.
		if _, err = h.Store.DB().Exec(`CREATE TRIGGER refuse_live_renewal BEFORE UPDATE OF lease_expires_at ON task_queue WHEN OLD.task_id=` + "'" + a + "'" + ` AND NEW.lease_expires_at != OLD.lease_expires_at BEGIN SELECT RAISE(ABORT,'renewal unavailable'); END`); err != nil {
			t.Fatal(err)
		}
	} else if _, err = h.Store.DB().Exec(`UPDATE tasks SET claimed_by='foreign-owner' WHERE id=?`, a); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gone:
	case <-time.After(3 * time.Second):
		t.Fatal("composed bridge engine process group exceeded bound")
	}
	deadline := time.Now().Add(3 * time.Second)
	for _, pid := range pids {
		for syscall.Kill(pid, 0) != syscall.ESRCH {
			if time.Now().After(deadline) {
				t.Fatalf("composed bridge process group still alive: %d", pid)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	select {
	case <-backend.polled:
	case <-time.After(3 * time.Second):
		t.Fatal("composed bridge slot did not return to polling")
	}
	var loss executor.LeaseLoss
	select {
	case loss = <-confirmed:
	case <-time.After(3 * time.Second):
		t.Fatal("composed bridge session cleanup not confirmed")
	}
	if revoked.Load() != 1 || healthy.Load() != 1 || gates.Load() != 1 || loss.TaskID != a || loss.Reason != expectedReason {
		t.Fatalf("composed bridge admitted another run/gate: revoked=%d healthy=%d gates=%d loss=%+v", revoked.Load(), healthy.Load(), gates.Load(), loss)
	}
	closed, err := h.Store.GetWorkSession(context.Background(), session.ID)
	if err != nil || closed.Status != model.WorkSessionStatusRevoked {
		t.Fatalf("exact session not revoked: %+v %v", closed, err)
	}
	reporter := service.NewSDLCProvenanceReporter(h.Store, service.NewSDLCPrerequisitePolicy(), h.Store)
	tool := hostmcp.NewWorkerToolWithDeps(hostexecutor.NewExecutorRegistry(), hostmcp.DaemonToolDeps{ProjectRoot: h.Root, ProvenanceReporter: reporter}, nil)
	if activeSessionCount(t, tool) != 0 {
		t.Fatal("closed session still active in worker registry view")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("composed bridge shutdown did not drain")
	}
	<-healthyScheduleDone
	lossesMu.Lock()
	for _, observed := range losses {
		if observed.TaskID == healthyTask {
			t.Errorf("healthy task recorded lease loss: %+v", observed)
		}
	}
	lossesMu.Unlock()
	entry, err := registry.Read(servertest.WorkerID)
	if err != nil {
		t.Fatal(err)
	}
	rows := roster.Build([]runtimeregistry.Entry{entry})
	if len(rows) != 1 || rows[0].LastLeaseLoss == nil || rows[0].LastLeaseLoss.TaskID != a || rows[0].LastLeaseLoss.LeaseID != coreworker.LeaseID(loss.Lease) || rows[0].LastLeaseLoss.Reason != string(expectedReason) {
		t.Fatalf("composed loss missing on public roster: last=%+v expected=%+v", entry.LastLeaseLoss, loss)
	}
	<-healthyScheduleDone
	if !backend.healthyAccepted.Load() {
		t.Error("healthy acquisition lacks positive Complete acknowledgment")
	}
	backend.healthyMu.Lock()
	healthyBinding := backend.healthyBinding
	backend.healthyMu.Unlock()
	if healthyBinding.TaskID != healthyTask || healthyBinding.ExecutionID == "" || healthyBinding.Lease.Token == "" {
		t.Fatal("healthy acquisition identity was not captured")
	}
	lossesMu.Lock()
	defer lossesMu.Unlock()
	for _, loss := range losses {
		if loss.TaskID == healthyTask {
			t.Errorf("healthy task recorded lease loss: %+v", loss)
		}
		if loss.ExecutionID == healthyBinding.ExecutionID && loss.Lease == healthyBinding.Lease {
			t.Errorf("healthy acquisition recorded lease loss: %+v", loss)
		}
	}
}
