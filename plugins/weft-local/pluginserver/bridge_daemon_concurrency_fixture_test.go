//go:build unix

package pluginserver

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/cli"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/embeddedstorage"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

const concurrencyLeaseDuration = 30 * time.Second
const concurrencyFixtureEngine = "engine"

const concurrencyProcess = `process: {name: concurrency}
initial: claimed
states:
 - {name: claimed}
 - {name: in_progress, executor_action: execute}
 - {name: completed, terminal: true, terminal_kind: success}
transitions:
 - {from: claimed, to: [in_progress]}
 - {from: in_progress, to: [completed]}
gate_bindings:
 - transition: {from: in_progress, to: completed}
   gate: inspection
gates:
  inspection: {}
`

type concurrencyLog struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *concurrencyLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}
func (l *concurrencyLog) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.text.String() }

type concurrencyWire struct {
	At      time.Time
	Method  string
	Binding executor.LeaseBinding
	Params  json.RawMessage
	Result  json.RawMessage
	Error   string
}
type concurrencyRenewal struct {
	Binding executor.LeaseBinding
	Reply   worker.LeaseRenewal
}
type concurrencyCommit struct {
	Binding executor.LeaseBinding
	Kind    string
	Release chan struct{}
}

type concurrencyFixture struct {
	*workspacePruneFixture
	t        *testing.T
	registry *Registry
	bridge   *concurrencyBridge
	logs     *concurrencyLog
	project  string
	timers   *concurrencyTimers
}

type concurrencyTimers struct {
	task           string
	ticks          chan struct{}
	heartbeatArmed chan struct{}
	oldExecution   string
	watchdog       chan struct{}
	watchdogArms   int
	mu             sync.Mutex
}

// The selected managed grant confirms at bootstrap and again before entry.
const composedManagedWatchdogArms = 2

func newConcurrencyTimers(task string) *concurrencyTimers {
	return &concurrencyTimers{
		task: task, ticks: make(chan struct{}), heartbeatArmed: make(chan struct{}),
	}
}

func (timers *concurrencyTimers) currentWatchdog(t *testing.T, executionID string) chan struct{} {
	t.Helper()
	timers.mu.Lock()
	defer timers.mu.Unlock()
	if timers.oldExecution != executionID || timers.watchdogArms != composedManagedWatchdogArms || timers.watchdog == nil {
		t.Fatalf("watchdog instance=%q arms=%d, want instance=%q and %d confirmed arms",
			timers.oldExecution, timers.watchdogArms, executionID, composedManagedWatchdogArms)
	}
	return timers.watchdog
}

func TestComposedWatchdogUsesFreshArmForManagedEntry(t *testing.T) {
	old := executor.LeaseBinding{
		TaskID: "selected", ExecutionID: "old",
		Lease: executor.LeaseRef{Token: "grant", Generation: "1"},
	}
	other := executor.LeaseBinding{TaskID: "other", ExecutionID: "healthy"}
	now := time.Now()
	confirmed := worker.LeaseRenewal{Lease: old.Lease, ServerTime: now, ExpiresAt: now.Add(4 * time.Second)}
	bridge := &concurrencyBridge{renewals: []concurrencyRenewal{{Binding: old, Reply: confirmed}, {Binding: other}}}
	f := concurrencyFixture{t: t, bridge: bridge, timers: newConcurrencyTimers(old.TaskID)}
	ctx := f.timerContext(t.Context())
	bootstrap := execproc.TimeoutSourceFromContext(ctx, "worker-watchdog", old.ExecutionID)(3955 * time.Millisecond)
	if bootstrap == nil {
		t.Fatal("selected acquisition did not receive its bootstrap arm")
	}
	bridge.renewals = append(bridge.renewals, concurrencyRenewal{Binding: old, Reply: confirmed})
	entry := execproc.TimeoutSourceFromContext(ctx, "worker-watchdog", old.ExecutionID)(3960 * time.Millisecond)
	if entry == nil || entry == bootstrap {
		t.Fatal("managed entry did not receive a fresh controlled arm")
	}
	if healthy := execproc.TimeoutSourceFromContext(ctx, "worker-watchdog", other.ExecutionID)(3960 * time.Millisecond); healthy != nil {
		t.Fatal("healthy acquisition received a controlled arm")
	}
	close(f.timers.currentWatchdog(t, old.ExecutionID))
	select {
	case <-entry:
	default:
		t.Fatal("expiry did not fire the current arm")
	}
	select {
	case <-bootstrap:
		t.Fatal("expiry fired the superseded bootstrap arm")
	default:
	}
}

func (f *concurrencyFixture) timerContext(ctx context.Context) context.Context {
	timers := f.timers
	if timers == nil {
		return ctx
	}
	return restrictFixtureTimers(ctx, func(arm execproc.TimeoutArm) <-chan struct{} {
		timers.mu.Lock()
		defer timers.mu.Unlock()
		switch arm.Owner {
		case "worker-heartbeat":
			if arm.Duration != 250*time.Millisecond {
				f.t.Errorf("unexpected heartbeat duration: %+v", arm)
			}
			select {
			case <-timers.heartbeatArmed:
				f.t.Error("duplicate heartbeat arm")
			default:
				close(timers.heartbeatArmed)
			}
			f.t.Logf("heartbeat armed duration=%s", arm.Duration)
			return timers.ticks
		case "worker-watchdog":
			if timers.task == "" {
				return nil
			}
			f.bridge.mu.Lock()
			defer f.bridge.mu.Unlock()
			var latest concurrencyRenewal
			confirmations := 0
			for _, ack := range f.bridge.renewals {
				if ack.Binding.ExecutionID == arm.Instance {
					latest = ack
					confirmations++
				}
			}
			if confirmations == 0 || arm.Instance == "" {
				f.t.Errorf("watchdog armed without a confirmed acquisition: %+v", arm)
				return nil
			}
			if latest.Binding.TaskID != timers.task {
				// The healthy acquisition keeps its real watchdog.
				return nil
			}
			validity := latest.Reply.ExpiresAt.Sub(latest.Reply.ServerTime)
			if (timers.oldExecution != "" && timers.oldExecution != arm.Instance) ||
				confirmations != timers.watchdogArms+1 || confirmations > composedManagedWatchdogArms ||
				latest.Reply.Lease != latest.Binding.Lease || arm.Duration <= 0 || arm.Duration >= validity {
				f.t.Errorf("unexpected controlled watchdog arm %d after %d confirmations for instance %q: %+v",
					timers.watchdogArms+1, confirmations, timers.oldExecution, arm)
				return nil
			}
			timers.oldExecution = arm.Instance
			timers.watchdogArms++
			timers.watchdog = make(chan struct{})
			f.t.Logf("watchdog armed acquisition=%s confirmation=%d duration=%s", arm.Instance, confirmations, arm.Duration)
			return timers.watchdog
		default:
			f.t.Errorf("unexpected composed timer: %+v", arm)
			return nil
		}
	}, "worker-heartbeat", "worker-watchdog")
}

func (f *concurrencyFixture) pulse() {
	concurrencyWait(f.t, f.timers.heartbeatArmed, "composed heartbeat was not armed")
	select {
	case f.timers.ticks <- struct{}{}:
		f.t.Log("delivered one composed heartbeat pulse")
	case <-time.After(8 * time.Second):
		f.t.Fatal("worker did not receive heartbeat pulse")
	}
}

type concurrencyBridge struct {
	*renewalLoopBridge
	f             *concurrencyFixture
	mu            sync.Mutex
	journal       []concurrencyWire
	grants        []*executor.TaskLease
	renewals      []concurrencyRenewal
	losses        []executor.LeaseLoss
	audits        []executor.GateEvaluationRecord
	fault         string
	leaseDuration time.Duration
	hangRenewal   bool
	suppressOnce  sync.Once
	suppressed    chan executor.LeaseBinding
	lossAck       chan executor.LeaseLoss
	committed     chan concurrencyCommit
	oldDrain      chan struct{}
	drainOnce     sync.Once
}

func newConcurrencyFixture(t *testing.T) *concurrencyFixture {
	t.Helper()
	t.Setenv("WEFT_LOG_LEVEL", "INFO")
	f := &concurrencyFixture{workspacePruneFixture: newWorkspacePruneFixture(t), t: t, logs: &concurrencyLog{}}
	logger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(f.logs, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(logger) })
	f.registry = NewRegistry()
	RegisterPluginHandlers(f.registry, f.plugin)
	if err := embeddedstorage.RegisterBuiltinStorageOnRegistrar(&registryStorageAdapter{f.registry}, f.store); err != nil {
		t.Fatal(err)
	}
	backend, err := newTestDaemonWorkerBackend(f.plugin)
	if err != nil {
		t.Fatal(err)
	}
	// AC 9: this original expiry/regrant matrix is the undeclared-provider
	// control; declared expiry conservatively holds instead of restoring.
	backend.processDrainDeclared = false
	f.bridge = &concurrencyBridge{renewalLoopBridge: &renewalLoopBridge{b: backend, clock: &renewalClock{now: time.Now().UTC()}}, f: f, leaseDuration: concurrencyLeaseDuration, suppressed: make(chan executor.LeaseBinding, 1), lossAck: make(chan executor.LeaseLoss, 16), committed: make(chan concurrencyCommit, 16), oldDrain: make(chan struct{})}
	methods := map[string]MethodHandler{
		hostproto.MethodWorkerRegister: backend.handleRegister, hostproto.MethodWorkerHeartbeat: backend.handleHeartbeat,
		daemonproto.MethodWorkerLease: backend.handleLease, daemonproto.MethodWorkerRenew: backend.handleRenew,
		daemonproto.MethodWorkerDecline: backend.handleDecline, hostproto.MethodWorkerAck: backend.handleAck,
		hostproto.MethodWorkerProgress: backend.handleProgress, daemonproto.MethodWorkerComplete: backend.handleComplete,
		daemonproto.MethodWorkerFail: backend.handleFail, daemonproto.MethodWorkerEscalate: backend.handleEscalate,
		hostproto.MethodWorkerGateEvaluation: backend.handleGateEvaluation, daemonproto.MethodWorkerWorkflowState: backend.handleWorkflowState,
		daemonproto.MethodWorkerLeaseLost: backend.handleLeaseLost,
		hostproto.MethodWorkerLiveness:    backend.handleLiveness, hostproto.MethodDaemonLock: backend.handleExecutionLock,
		hostproto.MethodDaemonUnlock: backend.handleExecutionUnlock,
	}
	for name, fn := range methods {
		f.registry.Register(hostproto.ComponentDaemon, name, fn)
	}
	if _, err = RegisterDaemonLifecycleHandlers(f.registry, f.plugin); err != nil {
		t.Fatal(err)
	}
	if _, err = RegisterDaemonDispatchMCPHandlers(f.registry, f.plugin); err != nil {
		t.Fatal(err)
	}
	var project struct {
		ID string `json:"id"`
	}
	f.read("projects", "create", map[string]any{"name": "concurrency proof"}, &project)
	f.project = project.ID
	if f.project == "" {
		t.Fatal("public project creation omitted identity")
	}
	t.Cleanup(func() {
		if t.Failed() {
			f.dump()
		}
	})
	return f
}
func (f *concurrencyFixture) dump() {
	f.t.Logf("worker output:\n%s", f.logs.String())
	f.bridge.mu.Lock()
	defer f.bridge.mu.Unlock()
	data, _ := json.MarshalIndent(f.bridge.journal, "", "  ")
	f.t.Logf("full worker wire journal:\n%s", data)
}
func (f *concurrencyFixture) read(component, method string, params, out any) {
	f.t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		f.t.Fatal(err)
	}
	result, err := f.registry.HandleRequest(f.t.Context(), "concurrency-read", component, method, raw)
	event := concurrencyWire{Method: "read:" + component + "." + method, Params: raw, Result: result}
	private := component == hostproto.ComponentDaemon && (strings.HasPrefix(method, "dispatch_lifecycle_") || method == daemonproto.MethodWorkSessionReserve || method == daemonproto.MethodWorkSessionRelease || method == hostproto.MethodEnqueue)
	if private {
		event.Params = json.RawMessage(`{"private_dispatch":true}`)
		event.Result = json.RawMessage(`{"private_dispatch":true}`)
	}
	if err != nil {
		event.Error = err.Error()
	}
	f.bridge.mu.Lock()
	f.bridge.journal = append(f.bridge.journal, event)
	f.bridge.mu.Unlock()
	if err != nil {
		f.t.Fatalf("public %s.%s params=%s error=%v", component, method, event.Params, err)
	}
	if out != nil {
		if err = json.Unmarshal(result, out); err != nil {
			f.t.Fatalf("public %s.%s decode=%v full=%s", component, method, err, event.Result)
		}
	}
}
func (f *concurrencyFixture) task(id string) model.Task {
	var out model.Task
	f.read("tasks", "get", map[string]any{"task_id": id}, &out)
	if out.ID != id {
		f.t.Fatalf("task reader identity: %+v", out)
	}
	return out
}
func (f *concurrencyFixture) create(title string) string {
	var task model.Task
	f.read("tasks", "create", map[string]any{"project_id": f.project, "name": title, "description": "scripted concurrency proof"}, &task)
	if task.ID == "" {
		f.t.Fatal("public task creation omitted identity")
	}
	return task.ID
}
func (f *concurrencyFixture) enqueue(id string) {
	f.enqueueWithWorkspace(id, executor.ModeWorktree)
}

func (f *concurrencyFixture) enqueueWithWorkspace(id string, mode executor.WorkspaceMode) {
	f.enqueueWithWorkspaceAndEngine(id, mode, concurrencyFixtureEngine)
}

func (f *concurrencyFixture) enqueueWithWorkspaceAndEngine(id string, mode executor.WorkspaceMode, engine string) {
	var contract daemonproto.DispatchLifecycleContractResult
	f.read(hostproto.ComponentDaemon, daemonproto.MethodDispatchLifecycleContract, daemonproto.DispatchLifecycleContractParams{Version: 1}, &contract)
	var grant daemonproto.WorkSessionReserveResult
	source, escalation := "enqueue", ""
	if f.task(id).Status == model.TaskStatusEscalated {
		source, escalation = "redispatch", poolidentity.Key()
	}
	f.read(hostproto.ComponentDaemon, daemonproto.MethodWorkSessionReserve, daemonproto.WorkSessionReserveParams{Version: 1, PreparationID: poolidentity.Key(), ExpectedProviderNamespace: contract.ProviderNamespace, Begin: daemonproto.DispatchSessionBegin{TaskID: id, AgentID: "daemon:" + source, ExecutionSource: source, RepoRoot: f.source, Metadata: map[string]string{}}}, &grant)
	spec, err := json.Marshal(map[string]any{"context": map[string]any{"extra": map[string]string{"work_session_id": grant.SessionID}}})
	if err != nil {
		f.t.Fatal(err)
	}
	request := mcp.EnqueueRequest{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: id, TaskSpec: spec, RequiredEngine: engine, Labels: map[string]string{"project_root": f.source}, Contract: daemonproto.EnqueueContract{ExecutionTimeout: "1m", WorkspaceMode: string(mode), GateNames: []string{"inspection"}}, Workflow: &mcp.WorkflowEnqueueSpec{ProcessName: "concurrency", ProcessYAML: concurrencyProcess, StartState: "in_progress", TargetState: "completed"}}
	binding := daemonproto.DispatchLifecycleBinding{AuthorityID: "concurrency-authority", Scope: f.source, AdmissionKey: request.AdmissionKey, ProviderAdmissionKey: request.AdmissionKey, RunID: request.Run.RunID, InputDigest: strings.Repeat("d", 64), TaskID: id, EscalationID: escalation, SessionID: grant.SessionID, PreparationID: grant.PreparationID, RepoRoot: f.source}
	var opened daemonproto.DispatchLifecycleOpenResult
	f.read(hostproto.ComponentDaemon, daemonproto.MethodDispatchLifecycleOpen, daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: binding, Generation: "1", ClaimID: poolidentity.Key(), OwnershipToken: grant.OwnershipToken, ExpectedProviderNamespace: contract.ProviderNamespace}, &opened)
	if source == "redispatch" {
		actor, reason := hostproto.RedispatchClaimant, "controlled unavailable recovery"
		command := daemonproto.DispatchLifecycleCommand{Kind: "reopen", Actor: &actor, Reason: &reason}
		digest, e := daemonproto.DispatchLifecycleCommandDigest(binding, command)
		if e != nil {
			f.t.Fatal(e)
		}
		var reopened daemonproto.DispatchLifecycleApplyResult
		f.read(hostproto.ComponentDaemon, daemonproto.MethodDispatchLifecycleApply, daemonproto.DispatchLifecycleApplyParams{Version: 1, Binding: binding, Handle: opened.Handle, EffectID: poolidentity.Key(), CommandDigest: digest, Command: command, ExpectedProviderNamespace: contract.ProviderNamespace}, &reopened)
		if f.task(id).ClaimedBy != hostproto.RedispatchClaimant {
			f.t.Fatal("receipt-managed redispatch owner absent")
		}
	}
	raw, err := json.Marshal(request)
	if err != nil {
		f.t.Fatal(err)
	}
	digest, err := daemonproto.DispatchRequestDigest(raw)
	if err != nil {
		f.t.Fatal(err)
	}
	params := hostproto.EnqueueParams{RunContractVersion: 1, Request: raw, AvailableExecutors: []string{engine}, ExpectedDedupNamespaceID: contract.ProviderNamespace, LifecycleBinding: &binding, LifecycleHandle: &opened.Handle, AcceptanceEffectID: poolidentity.Key(), RequestDigest: digest, SessionOwnershipToken: grant.OwnershipToken}
	var out hostproto.EnqueueResult
	f.read(hostproto.ComponentDaemon, hostproto.MethodEnqueue, params, &out)
	encoded, err := json.Marshal(out)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err = hostproto.DecodeGuardedEnqueueResult(encoded, params); err != nil {
		f.t.Fatal(err)
	}
}

func (f *concurrencyFixture) sessions(id string) []model.WorkSession {
	var all []model.WorkSession
	for offset := 0; ; offset += 2 {
		var page []model.WorkSession
		f.read("storage", "list", map[string]any{"entity": "work_sessions", "filter": storage.WorkSessionFilter{TaskID: id, RepoRoot: f.source, Limit: 2, Offset: offset}}, &page)
		all = append(all, page...)
		if len(page) < 2 {
			return all
		}
	}
}
func (f *concurrencyFixture) lock(id string) *sqlite.CompletionLock {
	var lock *sqlite.CompletionLock
	err := f.store.WithTx(f.t.Context(), func(tx storage.Store) error {
		var err error
		lock, err = sqlite.ReadCompletionLock(f.t.Context(), tx, id)
		return err
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return lock
}
func (b *concurrencyBridge) call(ctx context.Context, method string, params, out any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	binding, _ := executor.LeaseBindingFromContext(ctx)
	b.mu.Lock()
	b.journal = append(b.journal, concurrencyWire{Method: method + "-entry", Binding: binding, Params: raw})
	b.mu.Unlock()
	result, err := b.f.registry.HandleRequest(ctx, "concurrency-worker", hostproto.ComponentDaemon, method, raw)
	event := concurrencyWire{At: b.clock.read(), Method: method, Binding: binding, Params: raw, Result: result}
	if err != nil {
		event.Error = err.Error()
	}
	b.mu.Lock()
	b.journal = append(b.journal, event)
	b.mu.Unlock()
	err = cli.MapPluginWorkerError(ctx, err)
	if err == nil && out != nil {
		err = json.Unmarshal(result, out)
	}
	return err
}
func (b *concurrencyBridge) Register(ctx context.Context, id worker.WorkerIdentity) (worker.RegisterResponse, error) {
	var out worker.RegisterResponse
	err := b.call(ctx, hostproto.MethodWorkerRegister, hostproto.WorkerRegisterParams{Identity: id}, &out)
	if err == nil {
		err = b.b.ownerLeaser().ConfigureLeaseClock(b.leaseDuration, b.clock.read)
	}
	out.HeartbeatInterval = 250 * time.Millisecond
	return out, err
}
func (b *concurrencyBridge) Heartbeat(ctx context.Context) (worker.HeartbeatResponse, error) {
	var out worker.HeartbeatResponse
	err := b.call(ctx, hostproto.MethodWorkerHeartbeat, nil, &out)
	return out, err
}
func (b *concurrencyBridge) LeaseTask(ctx context.Context) (*executor.TaskLease, error) {
	var out daemonproto.WorkerLeaseResult
	err := b.call(ctx, daemonproto.MethodWorkerLease, daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(b.f.t), RunContractVersion: hostproto.RunContractVersion}, &out)
	if err != nil {
		return nil, err
	}
	lease := out.ToTaskLease()
	b.mu.Lock()
	b.grants = append(b.grants, &lease)
	b.mu.Unlock()
	return &lease, nil
}
func (b *concurrencyBridge) RenewLease(ctx context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	binding, _ := executor.LeaseBindingFromContext(ctx)
	b.mu.Lock()
	fault, hang := b.fault, b.hangRenewal
	b.mu.Unlock()
	if fault != "" && binding.ExecutionID == fault {
		b.mu.Lock()
		b.journal = append(b.journal, concurrencyWire{Method: "renewal-suppressed-entry", Binding: binding})
		b.mu.Unlock()
		b.suppressOnce.Do(func() { b.suppressed <- binding })
		if hang {
			<-ctx.Done()
			return worker.LeaseRenewal{}, ctx.Err()
		}
		loss := executor.LeaseLoss{ExecutionID: binding.ExecutionID, TaskID: binding.TaskID, Lease: binding.Lease, Reason: executor.LeaseLossRenewalUnavailable}
		raw, err := json.Marshal(daemonproto.LeaseLossError(loss))
		if err != nil {
			return worker.LeaseRenewal{}, err
		}
		var wire transport.ProtocolError
		if err := json.Unmarshal(raw, &wire); err != nil {
			return worker.LeaseRenewal{}, err
		}
		return worker.LeaseRenewal{}, daemonproto.DecodeRenewalError(ctx, &wire)
	}
	var out worker.LeaseRenewal
	err := b.call(ctx, daemonproto.MethodWorkerRenew, daemonproto.BindingFromContext(ctx), &out)
	err = daemonproto.DecodeRenewalError(ctx, err)
	if err == nil {
		b.mu.Lock()
		b.renewals = append(b.renewals, concurrencyRenewal{binding, out})
		b.mu.Unlock()
	}
	return out, err
}
func (b *concurrencyBridge) ReportLeaseLoss(ctx context.Context, loss executor.LeaseLoss) error {
	err := b.call(ctx, daemonproto.MethodWorkerLeaseLost, daemonproto.WorkerLeaseLostParams{Loss: loss}, nil)
	if err == nil {
		b.mu.Lock()
		b.losses = append(b.losses, loss)
		b.mu.Unlock()
		b.lossAck <- loss
	}
	return err
}
func (b *concurrencyBridge) DeclineLease(ctx context.Context, ref executor.LeaseRef) error {
	return b.call(ctx, daemonproto.MethodWorkerDecline, daemonproto.BindingFromContext(ctx), nil)
}
func (b *concurrencyBridge) AckTask(ctx context.Context, token string) error {
	return b.call(ctx, hostproto.MethodWorkerAck, hostproto.LeaseTokenParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), LeaseToken: token}, nil)
}
func (b *concurrencyBridge) Progress(ctx context.Context, token string, pct int, msg string) error {
	return b.call(ctx, hostproto.MethodWorkerProgress, hostproto.WorkerProgressParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), LeaseToken: token, Percentage: pct, Message: msg}, nil)
}
func (b *concurrencyBridge) EnterWorkflowState(ctx context.Context, token, from, state string) error {
	var out struct {
		State string `json:"state"`
	}
	err := b.call(ctx, daemonproto.MethodWorkerWorkflowState, hostproto.BoundWorkerWorkflowStateParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), WorkerWorkflowStateParams: daemonproto.WorkerWorkflowStateParams{LeaseToken: token, From: from, State: state}}, &out)
	if err == nil && out.State != state {
		return fmt.Errorf("workflow state acknowledgement mismatch: %+v", out)
	}
	return err
}
func (b *concurrencyBridge) RecordGateEvaluation(ctx context.Context, r executor.GateEvaluationRecord) error {
	binding, _ := executor.LeaseBindingFromContext(ctx)
	b.mu.Lock()
	b.journal = append(b.journal, concurrencyWire{Method: "audit-entry", Binding: binding})
	b.mu.Unlock()
	err := b.call(ctx, hostproto.MethodWorkerGateEvaluation, hostproto.WorkerGateEvaluationParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), Record: r}, nil)
	if err == nil {
		b.mu.Lock()
		b.audits = append(b.audits, r)
		b.mu.Unlock()
	}
	return err
}
func (b *concurrencyBridge) terminal(ctx context.Context, method string, p any) error {
	err := b.call(ctx, method, p, nil)
	if err != nil {
		return err
	}
	binding, _ := executor.LeaseBindingFromContext(ctx)
	ack := concurrencyCommit{binding, method, make(chan struct{})}
	b.committed <- ack
	select {
	case <-ack.Release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (b *concurrencyBridge) Complete(ctx context.Context, token string, r executor.RunResult) error {
	return b.terminal(ctx, daemonproto.MethodWorkerComplete, daemonproto.WorkerCompleteParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), LeaseToken: token, Result: r})
}
func (b *concurrencyBridge) Fail(ctx context.Context, token, reason string) error {
	return b.terminal(ctx, daemonproto.MethodWorkerFail, daemonproto.WorkerFailParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), LeaseToken: token, Reason: reason})
}
func (b *concurrencyBridge) Escalate(ctx context.Context, token string, e executor.EscalationEvent) error {
	return b.terminal(ctx, daemonproto.MethodWorkerEscalate, daemonproto.WorkerEscalateParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), LeaseToken: token, Event: e})
}
func (b *concurrencyBridge) LockTask(ctx context.Context, id, locker string) error {
	return b.call(ctx, hostproto.MethodDaemonLock, hostproto.LockParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), TaskID: id, LockerID: locker}, nil)
}
func (b *concurrencyBridge) UnlockTask(ctx context.Context, id, locker string) error {
	binding, _ := executor.LeaseBindingFromContext(ctx)
	b.mu.Lock()
	b.journal = append(b.journal, concurrencyWire{Method: "unlock-entry", Binding: binding})
	b.mu.Unlock()
	return b.call(ctx, hostproto.MethodDaemonUnlock, hostproto.LockParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), TaskID: id, LockerID: locker}, nil)
}
func (b *concurrencyBridge) drainOld() { b.drainOnce.Do(func() { close(b.oldDrain) }) }
func concurrencyWait[T any](t *testing.T, ch <-chan T, label string) T {
	t.Helper()
	select {
	case event := <-ch:
		return event
	case <-time.After(8 * time.Second):
		t.Fatal(label)
	}
	var zero T
	return zero
}
func concurrencyEventually(t *testing.T, label string, fn func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if fn() {
			return
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal(label)
		}
	}
}

var _ worker.LeaseLossReporter = (*concurrencyBridge)(nil)
var _ executor.GateEvaluationRecorder = (*concurrencyBridge)(nil)

func (f *concurrencyFixture) auditBijection(plan map[string][]string) {
	f.t.Helper()
	f.bridge.mu.Lock()
	expected := append([]executor.GateEvaluationRecord(nil), f.bridge.audits...)
	f.bridge.mu.Unlock()
	wanted := map[string]executor.GateEvaluationRecord{}
	for _, r := range expected {
		if _, exists := wanted[r.EvaluationID]; exists {
			f.t.Fatal("audit instrument: duplicate acknowledged identity")
		}
		wanted[r.EvaluationID] = r
	}

	expectedCount := 0
	semanticPlan := map[string]int{}
	for task, outcomes := range plan {
		for _, outcome := range outcomes {
			expectedCount++
			semanticPlan[task+"/"+outcome]++
		}
	}
	if len(wanted) != expectedCount {
		f.t.Fatal("audit bijection: missing acknowledged evaluation")
	}
	for _, record := range wanted {
		key := record.TaskID + "/" + record.Outcome
		semanticPlan[key]--
		if semanticPlan[key] < 0 || record.Engine != concurrencyFixtureEngine || record.GateName != "inspection" || record.FromState != "in_progress" || record.ToState != "completed" || record.Attempt != 1 {
			f.t.Fatal("audit bijection: unexpected acknowledged semantics")
		}
	}

	seen := map[string]bool{}
	semantics := map[string]bool{}
	for id := range plan {
		for offset := 0; ; offset++ {
			var page struct {
				Status string                          `json:"status"`
				Rows   []executor.GateEvaluationRecord `json:"gate_evaluations"`
				Total  int                             `json:"total_count"`
			}
			f.read("tasks", "list_gate_evaluations", map[string]any{"task_id": id, "limit": 1, "offset": offset}, &page)
			if page.Status != "ok" && page.Status != "empty" {
				f.t.Fatalf("audit instrument: read unavailable: %+v", page)
			}
			for _, r := range page.Rows {
				key := fmt.Sprintf("%s/%s/%s/%s/%s/%d/%s", r.TaskID, r.Engine, r.GateName, r.FromState, r.ToState, r.Attempt, r.Outcome)
				if seen[r.EvaluationID] || semantics[key] {
					f.t.Fatal("audit bijection: extra semantic evaluation")
				}
				seen[r.EvaluationID] = true
				semantics[key] = true
				want, ok := wanted[r.EvaluationID]
				if !ok || want.TaskID != r.TaskID || want.Outcome != r.Outcome {
					f.t.Fatal("audit bijection: extra semantic evaluation")
				}
			}
			if len(page.Rows) == 0 && offset < page.Total {
				f.t.Fatalf("audit pagination: empty page before total: offset=%d total=%d", offset, page.Total)
			}
			if offset+len(page.Rows) >= page.Total {
				break
			}
		}
	}
	for id := range wanted {
		if !seen[id] {
			f.t.Fatal("audit bijection: missing acknowledged evaluation")
		}
	}
}
