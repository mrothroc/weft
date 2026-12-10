package daemoncontract_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/cli"
	"wefthq.dev/weft/internal/daemon"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"
	"wefthq.dev/weft/internal/workspacebinding"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
	"wefthq.dev/weft/plugins/weft-local/runtimeexecutor"
	"wefthq.dev/weft/plugins/weft-local/sqlitestore"
)

func producerPrivateHome(t *testing.T) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{"HOME": home, "USERPROFILE": home, "WEFT_HOME": filepath.Join(home, ".weft"), "WEFT_RUNTIME_DIR": filepath.Join(home, "runtime"), "WEFT_BUNDLED_PLUGIN_CACHE": filepath.Join(home, "cache")} {
		t.Setenv(key, value)
	}
	actual, err := workspacebinding.FilePath()
	if err != nil || actual != filepath.Join(home, ".weft", "workspace-bindings.json") {
		t.Fatalf("private HOME resolver: %s %v", actual, err)
	}
}

func testNativeEffectExpiryVariants(t *testing.T, run func(*testing.T, bool)) {
	t.Helper()
	t.Run("unclassified", func(t *testing.T) { run(t, false) })
	t.Run("non_managed", func(t *testing.T) { run(t, true) })
}

type nativeProducerFixture struct {
	workspaceKind          string
	engines                []string
	terminals              chan string
	t                      *testing.T
	root, project, release string
	plugin                 *weftlocal.Plugin
	registry               *pluginserver.Registry
	deps                   dispatch.Deps
	wire                   func(context.Context, string, json.RawMessage, mcp.DaemonInvoke) (json.RawMessage, error)
}

func newNativeProducerFixture(t *testing.T) *nativeProducerFixture {
	t.Helper()
	producerPrivateHome(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := nativeProducerAtRoot(t, root)
	f.project = f.create("projects", map[string]any{"name": "native producer carrying"})
	f.release = f.create("releases", map[string]any{"project_id": f.project, "name": "active frontier", "status": "in_progress"})
	return f
}

func nativeProducerAtRoot(t *testing.T, root string) *nativeProducerFixture {
	t.Helper()
	resolver := fixtureresolver.ActiveAtRoot(t, root)
	p, err := weftlocal.New(filepath.Join(root, ".weft", "sdlc.db"), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	f := &nativeProducerFixture{t: t, root: root, plugin: p, registry: pluginserver.NewRegistry(), terminals: make(chan string, 128), engines: []string{"engine"}}
	pluginserver.RegisterPluginHandlers(f.registry, p)
	if _, err = pluginserver.RegisterDaemonSchedulerHandlers(f.registry, p); err != nil {
		t.Fatal(err)
	}
	pluginserver.RegisterDaemonWorkerHandlers(f.registry, p)
	q := mcp.NewProtocolEnqueuer(f.invoke, func() []string { return append([]string(nil), f.engines...) })
	f.deps = dispatch.Deps{ProcessResolver: resolver, ProjectRoot: root, Enqueuer: q, AdmissionJournal: admissionstore.New(filepath.Join(root, ".weft", "daemon.db")), Hydration: &dispatch.DispatchDeps{Hydrator: runtimeexecutor.NewHydrator(p.Store())}, BootConfig: dispatch.ConfigSnapshot{DefaultExecutor: "engine", ExecutionTimeout: 30 * time.Second}}

	return f
}
func (f *nativeProducerFixture) create(component string, params map[string]any) string {
	f.t.Helper()
	params["action"] = "create"
	raw, err := json.Marshal(params)
	if err != nil {
		f.t.Fatal(err)
	}
	data, err := f.plugin.HandleRequest(f.t.Context(), component, raw)
	if err != nil {
		f.t.Fatalf("%s create: %v", component, err)
	}
	var row struct {
		ID string `json:"id"`
	}
	if err = json.Unmarshal(data, &row); err != nil || row.ID == "" {
		f.t.Fatalf("%s result %s: %v", component, data, err)
	}
	return row.ID
}
func (f *nativeProducerFixture) task(title string) string {
	return f.create("tasks", map[string]any{"project_id": f.project, "release_id": f.release, "name": title, "release_addition_approved_by": "fixture operator", "release_addition_reason": "seed task for active scheduler frontier"})
}
func (f *nativeProducerFixture) invoke(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
	next := func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		data, err := f.registry.HandleRequest(ctx, "native-carrying", "daemon", method, raw)
		var pe *transport.ProtocolError
		if errors.As(err, &pe) && !pe.HasValidatedErrorEvidence() {
			encoded, e := json.Marshal(transport.Response{Type: transport.TypeResponse, RequestID: "native-carrying", Error: pe})
			if e != nil {
				return nil, e
			}
			pe.CaptureResponseErrorWire(encoded, "native-carrying")
			safe := &transport.ProtocolError{Code: pe.Code, Message: pe.Message, Details: pe.Details}
			pe.CopyValidatedErrorEvidence(safe, func(original []byte, id string) bool {
				var response transport.Response
				return jsonstrict.Decode(original, &response) == nil && response.Type == transport.TypeResponse && response.RequestID == id
			})
			err = safe

		}
		return data, err
	}
	if f.wire != nil {
		return f.wire(ctx, method, raw, next)
	}
	return next(ctx, method, raw)
}
func (f *nativeProducerFixture) producer(n int) *daemon.Producer {
	f.t.Helper()
	deps := f.deps
	deps.AdmissionJournal = admissionstore.New(filepath.Join(f.root, ".weft", "daemon.db"))
	p, err := daemon.NewProducer(daemon.Config{MaxConcurrent: n, DispatchInterval: time.Second, DrainTimeout: time.Second}, daemon.ProducerDeps{Service: dispatch.NewService(deps), Backend: deps.Enqueuer.(dispatch.SchedulerBackend), Scope: weftlocal.NewSDLCScopeProvider(f.plugin.Store())})
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}
func (f *nativeProducerFixture) count(query string, args ...any) int {
	f.t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(f.root, ".weft", "sdlc.db"))
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			f.t.Error(err)
		}
	}()
	var n int
	if err = db.QueryRow(query, args...).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}
func (f *nativeProducerFixture) capacity() int {
	f.t.Helper()
	n, err := admissionstore.New(filepath.Join(f.root, ".weft", "daemon.db")).CountSchedulerCapacity(f.t.Context(), f.root)
	if err != nil {
		f.t.Fatal(err)
	}
	return n
}
func (f *nativeProducerFixture) pass(n int) {
	f.t.Helper()
	if err := f.producer(n).Pass(f.t.Context()); err != nil {
		f.t.Fatal(err)
	}
}

// Test transport only. Every effect reaches the actual registered native
// handler; lease and binding records are the public worker protocol records.
type nativeProducerWorker struct{ f *nativeProducerFixture }

func (b *nativeProducerWorker) route(ctx context.Context, method string, p, out any) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	data, err := b.f.invoke(ctx, method, raw)
	if err != nil {
		return cli.MapPluginWorkerError(ctx, err)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}
func (b *nativeProducerWorker) Register(ctx context.Context, id worker.WorkerIdentity) (out worker.RegisterResponse, err error) {
	err = b.route(ctx, hostproto.MethodWorkerRegister, hostproto.WorkerRegisterParams{Identity: id}, &out)
	return
}
func (b *nativeProducerWorker) Heartbeat(ctx context.Context) (out worker.HeartbeatResponse, err error) {
	err = b.route(ctx, hostproto.MethodWorkerHeartbeat, nil, &out)
	return
}
func (b *nativeProducerWorker) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	return b.route(ctx, hostproto.MethodWorkerDeregister, nil, nil)
}
func (b *nativeProducerWorker) LeaseTask(ctx context.Context) (*executor.TaskLease, error) {
	raw, err := json.Marshal(daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(b.f.t), RunContractVersion: hostproto.WorkerRunContractVersion})
	if err != nil {
		return nil, err
	}
	data, err := b.f.invoke(ctx, daemonproto.MethodWorkerLease, raw)
	if err != nil {
		return nil, cli.MapPluginWorkerError(ctx, err)
	}
	out, err := daemonproto.DecodeWorkerLease(data)
	if err != nil {
		return nil, err
	}
	if out.LeaseToken == "" {
		return nil, executor.ErrNoTasks
	}
	lease := out.ToTaskLease()
	return &lease, nil
}
func (b *nativeProducerWorker) RenewLease(ctx context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || binding.Lease != ref {
		return worker.LeaseRenewal{}, errors.New("renewal lacks captured acquisition")
	}
	var out worker.LeaseRenewal
	err := b.route(ctx, daemonproto.MethodWorkerRenew, daemonproto.BindingFromContext(ctx), &out)
	if err == nil && (out.Lease != ref || !out.ExpiresAt.After(out.ServerTime)) {
		return out, errors.New("renewal lacks finite matching authority")
	}
	return out, daemonproto.DecodeRenewalError(ctx, err)
}
func (b *nativeProducerWorker) DeclineLease(ctx context.Context, ref executor.LeaseRef) error {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || binding.Lease != ref {
		return errors.New("decline lacks captured acquisition")
	}
	return b.route(ctx, daemonproto.MethodWorkerDecline, daemonproto.BindingFromContext(ctx), nil)
}
func (b *nativeProducerWorker) AckTask(ctx context.Context, token string) error {
	return b.route(ctx, hostproto.MethodWorkerAck, hostproto.LeaseTokenParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), LeaseToken: token}, nil)
}
func (b *nativeProducerWorker) Progress(ctx context.Context, token string, pct int, message string) error {
	return hostproto.DecodeProgressReportError(ctx, b.route(ctx, hostproto.MethodWorkerProgress, hostproto.WorkerProgressParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), LeaseToken: token, Percentage: pct, Message: message}, nil))
}
func (b *nativeProducerWorker) Complete(ctx context.Context, token string, result executor.RunResult) error {
	binding, _ := executor.LeaseBindingFromContext(ctx)
	row, err := b.f.plugin.Store().GetTask(ctx, binding.TaskID)
	if err != nil {
		return err
	}
	if row.Status == model.TaskStatusClaimed {
		if err := b.EnterWorkflowState(ctx, token, "claimed", "in_progress"); err != nil {
			return err
		}
	}
	err = b.route(ctx, daemonproto.MethodWorkerComplete, daemonproto.WorkerCompleteParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), LeaseToken: token, Result: result}, nil)
	if err == nil {
		b.f.terminals <- token
	}
	return err
}

func (b *nativeProducerWorker) Fail(ctx context.Context, token, reason string) error {
	err := b.route(ctx, daemonproto.MethodWorkerFail, daemonproto.WorkerFailParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), LeaseToken: token, Reason: reason}, nil)
	if err == nil {
		b.f.terminals <- token
	}
	return err
}

func (b *nativeProducerWorker) Escalate(ctx context.Context, token string, event executor.EscalationEvent) error {
	err := b.route(ctx, daemonproto.MethodWorkerEscalate, daemonproto.WorkerEscalateParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), LeaseToken: token, Event: event}, nil)
	if err == nil {
		b.f.terminals <- token
	}
	return err
}

func (b *nativeProducerWorker) LockTask(ctx context.Context, id, owner string) error {
	return b.route(ctx, hostproto.MethodDaemonLock, hostproto.LockParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), TaskID: id, LockerID: owner}, nil)
}
func (b *nativeProducerWorker) UnlockTask(ctx context.Context, id, owner string) error {
	return b.route(ctx, hostproto.MethodDaemonUnlock, hostproto.LockParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), TaskID: id, LockerID: owner}, nil)
}
func (b *nativeProducerWorker) EnterWorkflowState(ctx context.Context, token, from, to string) error {
	var out daemonproto.WorkflowStateResult
	err := b.route(ctx, daemonproto.MethodWorkerWorkflowState, hostproto.BoundWorkerWorkflowStateParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), WorkerWorkflowStateParams: daemonproto.WorkerWorkflowStateParams{LeaseToken: token, From: from, State: to}}, &out)
	if err == nil {
		err = daemonproto.ValidateWorkflowStateEcho(to, out)
	}
	return hostproto.DecodeProgressReportError(ctx, err)
}
func (b *nativeProducerWorker) RecordGateEvaluation(ctx context.Context, r executor.GateEvaluationRecord) error {
	return b.route(ctx, hostproto.MethodWorkerGateEvaluation, hostproto.WorkerGateEvaluationParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), Record: r}, nil)
}
func (b *nativeProducerWorker) ReportLeaseLoss(ctx context.Context, loss executor.LeaseLoss) error {
	return b.route(ctx, daemonproto.MethodWorkerLeaseLost, daemonproto.WorkerLeaseLostParams{Loss: loss}, nil)
}

type nativeProducerWorkspace struct{ root string }

func (p nativeProducerWorkspace) Provision(_ context.Context, o executor.ProvisionOpts) (*executor.Workspace, error) {
	return &executor.Workspace{RootDir: p.root, TaskID: o.TaskID}, nil
}
func (p nativeProducerWorkspace) Cleanup(context.Context, *executor.Workspace) error { return nil }

type nativeProducerEngine func(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error)

func (e nativeProducerEngine) Execute(ctx context.Context, l executor.TaskLease, w *executor.Workspace) (gate.StageOutput, error) {
	return e(ctx, l, w)
}
func nativeAwait[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(30 * time.Second):
		t.Fatal("native carrying barrier did not arrive")
		var zero T
		return zero
	}
}
func (f *nativeProducerFixture) runWorkers(t *testing.T, parallel int, engine executor.RuntimeEngine, gates ...executor.GateRunnerIface) (context.CancelFunc, <-chan error) {
	t.Helper()
	b := &nativeProducerWorker{f: f}
	identity := worker.WorkerIdentity{WorkerID: "carrying-worker", Engines: append([]string(nil), f.engines...), MaxParallel: parallel, Labels: map[string]string{"project_root": f.root}}
	var selectedGates executor.GateRunnerIface
	if len(gates) > 0 {
		selectedGates = gates[0]
	}
	loop := worker.NewWorkerLoop(b, b, b, func(name string) (executor.RuntimeEngine, error) {
		admitted := false
		for _, allowed := range f.engines {
			admitted = admitted || name == allowed
		}
		if !admitted {
			return nil, fmt.Errorf("unexpected engine %q", name)
		}
		return engine, nil
	}, nativeProducerWorkspace{root: f.root}, selectedGates, identity, parallel, time.Millisecond, 10*time.Millisecond)
	loop.SetTaskLocker(b)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	stopped := make(chan struct{})
	go func() { defer close(stopped); done <- loop.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-stopped:
		case <-time.After(30 * time.Second):
			t.Error("native worker did not join")
		}
	})
	return cancel, done
}

// Optional workflow wiring uses the same real provider read handlers as the
// host, rather than manufacturing start state, policy or hydration answers.
type nativeProducerReads struct{ f *nativeProducerFixture }

func (r nativeProducerReads) call(ctx context.Context, method string, p, out any) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	data, err := r.f.invoke(ctx, method, raw)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}
func (r nativeProducerReads) Get(ctx context.Context, id string) (*dispatch.DispatchTask, error) {
	var out daemon.TaskGetResult
	if err := r.call(ctx, daemon.MethodTaskGet, daemon.TaskGetParams{TaskID: id}, &out); err != nil {
		return nil, err
	}
	if !out.Found || out.Task == nil {
		return nil, nil
	}
	v := out.Task
	return &dispatch.DispatchTask{ID: v.ID, Title: v.Title, Status: v.Status, ProjectID: v.ContainerID, ReleaseID: v.ScopeID}, nil
}
func (r nativeProducerReads) ProjectProcessNameForTask(ctx context.Context, id string) (string, error) {
	var out daemon.TaskProjectProcessNameResult
	err := r.call(ctx, daemon.MethodTaskProjectProcessName, daemon.TaskProjectProcessNameParams{TaskID: id}, &out)
	return out.ProcessName, err
}
func (r nativeProducerReads) ResolveWorkflowStartState(ctx context.Context, p dispatch.WorkflowStartStateRequest) (dispatch.WorkflowStartStateAnswer, error) {
	var out daemonproto.WorkflowStartStateResult
	err := r.policy(ctx, p.Scheduler, daemonproto.MethodWorkflowStartState, daemonproto.WorkflowStartStateParams{TaskID: p.TaskID, Status: p.Status, RecordedState: p.RecordedState}, &out)
	return dispatch.WorkflowStartStateAnswer{StartState: out.StartState, Source: out.Source, ProcessName: out.ProcessName}, err
}
func (r nativeProducerReads) ReopenForRedispatch(context.Context, string, string, string) error {
	return errors.New("unexpected redispatch in scheduler fixture")
}
func (r nativeProducerReads) RestoreEscalated(context.Context, string, string) error {
	return errors.New("unexpected restore in scheduler fixture")
}
func (r nativeProducerReads) EscalatedState() string { return "escalated" }
func (f *nativeProducerFixture) workflow() {
	f.t.Helper()
	definition := `process: {name: carrying}
initial: in_progress
states:
 - {name: in_progress, executor_action: execute}
 - {name: completed, terminal: true, terminal_kind: success}
 - {name: escalated, terminal: true, terminal_kind: failure}
transitions:
 - {from: in_progress, to: [completed]}
gate_bindings:
 - {transition: {from: in_progress, to: completed}, gate: inspect, auto: true}
gates: {inspect: {}}
universal_transitions: [escalated]
`
	if err := os.WriteFile(filepath.Join(f.root, ".weft", "process.yaml"), []byte(definition), 0600); err != nil {
		f.t.Fatal(err)
	}
	if _, err := pluginserver.RegisterDaemonDispatchMCPHandlers(f.registry, f.plugin); err != nil {
		f.t.Fatal(err)
	}
	resolver, err := process.NewProcessResolver(f.t.Context(), f.root, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	reads := nativeProducerReads{f: f}
	f.deps.ProcessResolver = resolver
	f.deps.Hydration.Lifecycle = reads
	f.deps.WorkflowStartStateResolver = reads
	f.deps.PrerequisitePolicy = func(ctx context.Context, task dispatch.DispatchTask, force bool) (dispatch.PrerequisiteResult, error) {
		var out daemon.PrerequisiteCheckResult
		err := reads.policy(ctx, dispatch.SchedulerSelectionFromContext(ctx), daemon.MethodPrerequisiteCheck, daemon.PrerequisiteCheckParams{TaskID: task.ID, Force: force}, &out)
		return dispatch.PrerequisiteResult{MayBegin: out.MayBegin, Reason: out.Reason}, err
	}
}

func nativeRunProducer(t *testing.T, p *daemon.Producer) (context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	joined := make(chan struct{})
	go func() { defer close(joined); done <- p.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-joined:
		case <-time.After(30 * time.Second):
			t.Error("producer did not join")
		}
	})
	return cancel, done
}

// The public SQLite leaser's existing clock seam controls renewal authority in
// these tests. It shares the actual provider store/worker/root and acquisition;
// grant, acknowledgment, effects and feedback still use the native wire handlers.
type nativeClockAuthority struct {
	refused chan error
	leases  worker.TaskLeaser
	*sqlitestore.SQLiteTaskLeaser
	now                      atomic.Int64
	acks                     chan worker.LeaseRenewal
	unknown                  *atomic.Bool
	late, declines, inflight atomic.Int32
}

func (a *nativeClockAuthority) LeaseTask(ctx context.Context) (*executor.TaskLease, error) {
	return a.leases.LeaseTask(ctx)
}
func (a *nativeClockAuthority) RenewLease(ctx context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	a.inflight.Add(1)
	defer a.inflight.Add(-1)
	if a.unknown != nil && a.unknown.Load() {
		a.late.Add(1)
	}
	ack, err := a.SQLiteTaskLeaser.RenewLease(ctx, ref)
	if err != nil {
		select {
		case a.refused <- err:
		default:
		}
	}
	if err == nil {
		select {
		case a.acks <- ack:
		default:
		}
	}
	return ack, err
}
func (a *nativeClockAuthority) DeclineLease(ctx context.Context, ref executor.LeaseRef) error {
	a.declines.Add(1)
	return a.SQLiteTaskLeaser.DeclineLease(ctx, ref)
}
func (f *nativeProducerFixture) registerLeaseWorker(t *testing.T) *nativeProducerWorker {
	t.Helper()
	b := &nativeProducerWorker{f: f}
	labels := map[string]string{worker.ProjectRootLabel: f.root}
	if f.workspaceKind != "" {
		labels[daemonproto.ExternalEffectWorkspaceKindLabel] = f.workspaceKind
	}
	if _, err := b.Register(t.Context(), worker.WorkerIdentity{WorkerID: "carrying-worker", Engines: f.engines, Labels: labels}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := b.Close(); err != nil {
			t.Error(err)
		}
	})
	return b
}

func (f *nativeProducerFixture) clockedLease(t *testing.T, unknown *atomic.Bool) (*nativeProducerWorker, *executor.TaskLease, *nativeClockAuthority) {
	t.Helper()
	b := f.registerLeaseWorker(t)
	lease, err := b.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	leaser, err := f.plugin.DaemonCapabilities().NewTaskLeaser("carrying-worker", f.root, f.engines)
	if err != nil {
		t.Fatal(err)
	}
	a := &nativeClockAuthority{SQLiteTaskLeaser: leaser, leases: b, acks: make(chan worker.LeaseRenewal, 128), unknown: unknown, refused: make(chan error, 16)}
	a.now.Store(time.Now().UTC().UnixNano())
	if err = leaser.ConfigureLeaseClock(5*time.Minute, func() time.Time { return time.Unix(0, a.now.Load()).UTC() }); err != nil {
		t.Fatal(err)
	}
	return b, lease, a
}
func (f *nativeProducerFixture) runOnce(t *testing.T, b *nativeProducerWorker, l *executor.TaskLease, a worker.TaskLeaser, engine executor.RuntimeEngine, gates executor.GateRunnerIface, policies ...worker.RetryPolicyProvider) (context.CancelFunc, <-chan nativeOnceResult) {
	t.Helper()
	factory := func(string) (executor.RuntimeEngine, error) { return engine, nil }
	provisioner := nativeProducerWorkspace{root: f.root}
	workflowRunner := worker.NewWorkflowRunner(b, factory, provisioner, gates)
	if len(policies) > 0 {
		workflowRunner.SetRetryPolicyProvider(policies[0])
	}
	run := worker.NewRunOnceExecutor(worker.RunOnceConfig{Reporter: b, Provisioner: provisioner, EngineFactory: factory, Gates: gates, Workflow: workflowRunner, Locker: b, LockerID: "carrying-worker"})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan nativeOnceResult, 1)
	joined := make(chan struct{})
	go func() {
		defer close(joined)
		observation, err := run.RunOnce(ctx, worker.RunInput{Lease: *l, Authority: a, RenewalCadence: 10 * time.Millisecond, NextSequence: 1, ResultExpectation: "observational"})
		done <- nativeOnceResult{observation, err}
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-joined:
		case <-time.After(30 * time.Second):
			t.Error("native RunOnce did not join")
		}
	})
	return cancel, done
}

type nativeOnceResult struct {
	observation worker.RunObservation
	err         error
}

type nativeEventExecutor func(context.Context, string, *iexecutor.Quest) (<-chan iexecutor.Event, error)

func (e nativeEventExecutor) Execute(ctx context.Context, root string, q *iexecutor.Quest) (<-chan iexecutor.Event, error) {
	return e(ctx, root, q)
}
func nativeEventRuntime(t *testing.T, e iexecutor.Executor) executor.RuntimeEngine {
	t.Helper()
	r := iexecutor.NewExecutorRegistry()
	r.RegisterAdapter("fixture", func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) { return e, nil })
	if err := r.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "engine", Adapter: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	out, err := runcomposition.EngineFactoryFromRegistry(r)("engine")
	if err != nil {
		t.Fatal(err)
	}
	return out
}
func (f *nativeProducerFixture) reconcile() {
	f.t.Helper()
	backend := f.deps.Enqueuer.(dispatch.SchedulerBackend)
	s := dispatch.NewService(f.deps)
	contract, err := s.SchedulerContract(f.t.Context(), backend)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err = s.ReconcileScheduler(f.t.Context(), backend, contract); err != nil {
		f.t.Fatal(err)
	}
}

func (r nativeProducerReads) policy(ctx context.Context, selection *daemonproto.SchedulerDispatchSelection, kind string, p, out any) error {
	if selection == nil {
		return r.call(ctx, kind, p, out)
	}
	raw, e := json.Marshal(p)
	if e != nil {
		return e
	}
	request := daemonproto.SchedulerDispatchReconcileParams{Version: 1, ProviderNamespace: selection.Origin.ProviderNamespace, RepoRoot: selection.Origin.RepoRoot, Limit: 1, Policy: &daemonproto.SchedulerDispatchPolicyRequest{Selection: *selection, Kind: kind, Parameters: raw}}
	var result json.RawMessage
	if e = r.call(ctx, daemonproto.MethodSchedulerDispatchReconcile, request, &result); e != nil {
		return e
	}
	decoded, e := daemonproto.DecodeSchedulerLifecycleResponse(daemonproto.MethodSchedulerDispatchReconcile, request, result)
	if e != nil {
		return e
	}
	return daemonproto.DecodeParams(decoded.(daemonproto.SchedulerDispatchReconcileResult).Policy.Result, out, "scheduler policy result")
}
