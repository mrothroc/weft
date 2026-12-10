//go:build unix

package pluginserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/escalation"
	hostexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime"
	"wefthq.dev/weft/internal/testutil/pooltest"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"
	"wefthq.dev/weft/internal/worker/consumerliveness"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

const poolFixtureEngine = "codex"

// Keep the single-stage fixture gate-free. Match the shipped
// software-engineering workflow's nonterminal escalated handler and its
// continuation into in_progress so redispatch can enter at escalated.
const poolFixtureWorkflow = `process: {name: fixture-workflow}
initial: in_progress
states:
 - {name: todo, claimable: true, claim_target: claimed}
 - {name: claimed}
 - {name: in_progress, executor_action: execute}
 - {name: completed, terminal: true, terminal_kind: success}
 - {name: blocked}
 - {name: escalated, escalation_handler: escalated}
transitions:
 - {from: todo, to: [claimed]}
 - {from: claimed, to: [in_progress, todo, blocked]}
 - {from: in_progress, to: [completed, blocked, escalated]}
 - {from: completed, to: [todo]}
 - {from: blocked, to: [todo]}
 - {from: escalated, to: [in_progress]}
`

func TestPoolCharacterization(t *testing.T) {
	pooltest.Run(t, newPoolCharacterization)
}

type poolCharacterization struct {
	t        *testing.T
	root     string
	taskID   string
	clock    *renewalClock
	provider *weftlocal.Plugin
	control  *Registry
	dispatch *dispatch.Service
	consumer consumerliveness.Client
}

func newPoolCharacterization(t *testing.T) pooltest.Harness {
	return newPoolFixture(t, nil, poolFixtureWorkflow, nil)
}

func newPoolFixture(t *testing.T, adhoc *coordFixture, workflow string, wrap func(*poolCharacterization, *mcp.ProtocolEnqueuer) dispatch.TaskEnqueuer) *poolCharacterization {
	t.Helper()
	var store *sqlite.SQLiteStore
	var root string
	if adhoc == nil {
		store, root = newEscalateCrashStore(t)
	} else {
		store, root = adhoc.store, adhoc.root
	}
	// One physical spelling for every party: the core pool store requires the
	// canonical root, and macOS temp directories sit behind /var -> /private/var.
	root, err := filepath.EvalSymlinks(root)
	poolFixtureOK(t, "resolve fixture root", err)
	workflowDir := filepath.Join(root, ".weft")
	poolFixtureOK(t, "create workflow directory", os.MkdirAll(workflowDir, 0700))
	poolFixtureOK(t, "write fixture workflow", os.WriteFile(filepath.Join(workflowDir, "process.yaml"), []byte(workflow), 0600))
	resolver := fixtureresolver.ActiveAtRoot(t, root)
	journal := filepath.Join(root, ".weft", "daemon.db")
	inbox, err := escalation.NewStore(journal)
	poolFixtureOK(t, "open escalation inbox", err)
	t.Cleanup(func() { poolFixtureOK(t, "close escalation inbox", inbox.Close()) })
	provider, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root), weftlocal.WithEscalationStore(inbox))
	poolFixtureOK(t, "construct provider", err)

	var taskID string
	if adhoc != nil {
		taskID = adhoc.task
	} else {
		project, err := service.NewProjectService(store).Create(t.Context(), model.CreateProject{Name: "pool characterization"})
		poolFixtureOK(t, "create fixture project", err)
		task, err := service.NewTaskService(service.DepsFromFullStore(store)).Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "pool characterization", Status: string(model.TaskStatusTodo)})
		poolFixtureOK(t, "create fixture task", err)
		taskID = task.ID
	}

	h := &poolCharacterization{t: t, root: root, taskID: taskID, provider: provider,
		control: NewRegistry(), clock: &renewalClock{now: time.Now().UTC().Truncate(time.Second)}}
	RegisterPluginHandlers(h.control, provider)
	_, err = RegisterDaemonDispatchMCPHandlers(h.control, provider)
	poolFixtureOK(t, "register dispatch handlers", err)
	RegisterDaemonWorkerHandlers(h.control, provider)
	_, err = RegisterDaemonLifecycleHandlers(h.control, provider)
	poolFixtureOK(t, "register session handlers", err)
	router := h.framedRouter(h.control)
	invoke := func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		response, err := router.RouteDaemon(ctx, &plugin.Request{Type: plugin.TypeRequest, Method: method, Params: raw, RequestID: uuid.NewString()})
		if err != nil {
			return nil, err
		}
		return host.DecodeDaemonResponse(method, response)
	}
	h.consumer = consumerliveness.NewProtocolClient(invoke, router.DaemonProviderName)
	providerQueue := mcp.NewProtocolEnqueuer(invoke, func() []string { return []string{poolFixtureEngine} })
	var queue dispatch.TaskEnqueuer = providerQueue
	if wrap != nil {
		queue = wrap(h, providerQueue)
	}
	registry := hostexecutor.NewExecutorRegistry()
	registry.RegisterAdapter("pool-fixture", func(hostexecutor.ExecutorConfig) (hostexecutor.Executor, error) {
		return hostexecutor.NewMockExecutor(), nil
	})
	poolFixtureOK(t, "configure fixture engine", registry.LoadFromConfig([]hostexecutor.ExecutorConfig{{Name: poolFixtureEngine, Adapter: "pool-fixture"}}))
	h.dispatch = dispatch.NewService(dispatch.Deps{
		ProjectRoot: root, Registry: registry, ProcessResolver: resolver, Enqueuer: queue,
		AdmissionJournal: admissionstore.New(journal), EscalationProvider: inbox,
		Hydration: &dispatch.DispatchDeps{
			Lifecycle: pluginruntime.NewProtocolDispatchLifecycle(router),
			Hydrator:  pluginruntime.NewProtocolHydrator(router),
		},
		PrerequisitePolicy:         pluginruntime.NewProtocolPrerequisitePolicy(router),
		WorkflowStartStateResolver: pluginruntime.NewProtocolWorkflowStartStateResolver(router),
		WorkSessionBeginner:        pluginruntime.NewProtocolWorkSessionBeginner(router),
		ConsumerLiveness:           h.consumer,
	})
	return h
}

func (h *poolCharacterization) Dispatch() pooltest.Dispatch {
	h.t.Helper()
	ctx := h.t.Context()
	prepared, err := h.dispatch.PrepareEnqueue(ctx, dispatch.EnqueueInput{
		TaskID: h.taskID, Prompt: "exercise the pool", Executor: poolFixtureEngine,
	}, dispatch.ConfigSnapshot{})
	poolFixtureOK(h.t, "prepare dispatch", err)
	defer prepared.FinalizeSession(ctx)
	result, err := prepared.Submit(ctx)
	poolFixtureOK(h.t, "submit dispatch", err)
	return pooltest.Dispatch{TaskID: result.TaskID, RunID: result.RunID, SessionID: result.SessionID}
}

func (h *poolCharacterization) Redispatch(taskID string) pooltest.Dispatch {
	h.t.Helper()
	ctx := h.t.Context()
	prepared, err := h.dispatch.PrepareRedispatch(ctx, dispatch.RedispatchInput{
		TaskID: taskID, Executor: poolFixtureEngine, Model: "fixture-model",
	}, dispatch.ConfigSnapshot{})
	poolFixtureOK(h.t, "prepare redispatch", err)
	defer prepared.FinalizeSession(ctx)
	result, err := prepared.Submit(ctx)
	poolFixtureOK(h.t, "submit redispatch", err)
	return pooltest.Dispatch{TaskID: result.TaskID, RunID: result.RunID, SessionID: result.SessionID, EscalationID: result.EscalationID}
}

func (h *poolCharacterization) Advance(delta time.Duration) { h.clock.advance(delta) }

func (h *poolCharacterization) ProveDrain(w pooltest.Worker, binding executor.LeaseBinding) {
	h.t.Helper()
	// The fixture never launches a process on the acquisition being retired.
	ctx := executor.WithProcessDrainEvidence(executor.WithLeaseBinding(h.t.Context(), binding), executor.DrainEvidence{
		State: "proven_drained", Evidence: []execproc.ProcessEvidence{{Nonce: "pool-fixture-drain", NotStarted: true, DrainKnown: true}},
	})
	poolFixtureOK(h.t, "settle drained acquisition", w.TaskSource.(worker.LeaseLossReporter).ReportLeaseLoss(ctx, executor.LeaseLoss{
		ExecutionID: binding.ExecutionID, TaskID: binding.TaskID, Lease: binding.Lease,
		Reason: executor.LeaseLossExpired, ObservedAt: h.clock.read(),
	}))
}

func (h *poolCharacterization) Inspect(taskID, queueKey string) pooltest.Snapshot {
	h.t.Helper()
	var task model.Task
	h.read("get", map[string]any{"task_id": taskID}, &task)
	var rows struct {
		Items []struct {
			ID      string    `json:"queue_id"`
			State   string    `json:"state"`
			Kind    string    `json:"terminal_kind"`
			Holder  string    `json:"lease_holder"`
			Expires time.Time `json:"lease_expires_at"`
		} `json:"items"`
	}
	h.read("list_queue", map[string]any{"task_id": taskID, "all_projects": true}, &rows)
	var inbox struct {
		Data []struct{ ID string } `json:"data"`
	}
	h.read("list_escalations", map[string]any{"task_id": taskID}, &inbox)
	if queueKey == "" && len(rows.Items) != 1 {
		h.t.Fatalf("expected one queue row, got %d", len(rows.Items))
	}
	state := pooltest.Snapshot{TaskStatus: string(task.Status), LockHolder: task.LockedBy, ClaimHolder: task.ClaimedBy}
	for _, e := range inbox.Data {
		state.PendingEscalationIDs = append(state.PendingEscalationIDs, e.ID)
	}
	for _, row := range rows.Items {
		if queueKey == "" || row.ID == queueKey {
			state.QueueState, state.QueueHolder, state.ExpiresAt = row.State, row.Holder, row.Expires
			if row.State == "terminal" {
				state.QueueState = row.Kind
			}
			return state
		}
	}
	h.t.Fatal("queue row missing")
	return state
}

func (h *poolCharacterization) read(method string, params map[string]any, out any) {
	h.t.Helper()
	raw, err := json.Marshal(params)
	poolFixtureOK(h.t, "encode "+method, err)
	raw, err = h.control.HandleRequest(h.t.Context(), method, "tasks", method, raw)
	poolFixtureOK(h.t, "read "+method, err)
	poolFixtureOK(h.t, "decode "+method, json.Unmarshal(raw, out))
}

func poolFixtureOK(t *testing.T, op string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", op, err)
	}
}
