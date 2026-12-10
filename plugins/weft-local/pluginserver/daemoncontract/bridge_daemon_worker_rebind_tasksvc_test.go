package daemoncontract_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	coreworker "wefthq.dev/weft/core/worker"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

// Regression fixture for the worker-rebind defect: the worker's project root is
// rebound at register time, but the task service's root-derived parts — the
// process-definition lookup and BOTH precondition evaluators — were built once,
// from the CONSTRUCTION root, and never rebuilt. After worker_register the
// backend therefore served the boot root's definitions to a worker registered
// against another root.
//
// The fix keeps the SINGLE STORE: the SQLite handle is shared and outlives every
// TaskService, so a rebind rebuilds only the root-derived parts (a fresh
// WorkflowProcessDefinitionLookup — its cache is keyed by process NAME only, so a
// root change needs a fresh cache — plus both precondition evaluators) and swaps
// the backend's task service. Nothing is closed, so an in-flight call holding the
// previous service finishes against the same store.
//
// The fixture is deliberately hostile to the cache: the shared store lives
// OUTSIDE both roots, and BOTH roots' on-disk definitions are served for the
// SAME process name (the project's process_name is empty, so the lookup asks
// for model.TaskProcessName). Warming the boot root's definition first means a
// rebind that keeps the old lookup — or the old name-keyed cache — keeps serving
// the boot root's definition after the other root's worker registers.

// newRebindHarness mirrors servertest.NewWorkerHarness but places the SQLite store in
// its own directory, NOT under the plugin's project root, so a rebind cannot be
// confounded by "the root already contains the store". rootA is the plugin's
// boot root and h.root.
func newRebindHarness(t *testing.T, rootA string) *servertest.WorkerHarness {
	t.Helper()

	dbDir := t.TempDir()
	if dbDir == rootA {
		t.Fatal("fixture error: store directory equals the boot root")
	}
	dbPath := filepath.Join(dbDir, "test.db")
	store, err := sqlite.New(dbPath, rootA, false)
	if err != nil {
		t.Fatalf("sqlite.New: %v", err)
	}
	plugin, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(rootA))
	if err != nil {
		t.Fatalf("weftlocal.New: %v", err)
	}
	t.Cleanup(func() { _ = plugin.Close() })

	registry := pluginserver.NewRegistry()
	components := pluginserver.RegisterPluginHandlers(registry, plugin)
	components = pluginserver.MergeComponents(components, pluginserver.RegisterDaemonWorkerHandlers(registry, plugin))
	lockComps, err := pluginserver.RegisterDaemonLockHandlers(registry, plugin)
	if err != nil {
		t.Fatalf("RegisterDaemonLockHandlers: %v", err)
	}
	components = pluginserver.MergeComponents(components, lockComps)
	server := pluginserver.NewServer("weft-local", "0.1.0", components, registry)

	hostIn, pluginOut := io.Pipe()
	pluginIn, hostOut := io.Pipe()
	t.Cleanup(func() {
		_ = hostIn.Close()
		_ = pluginOut.Close()
		_ = pluginIn.Close()
		_ = hostOut.Close()
	})

	errCh := make(chan error, 1)
	go func() { errCh <- server.Serve(context.Background(), pluginIn, pluginOut) }()

	hostWriter := transport.NewWriter(hostOut)
	hostReader := transport.NewReader(hostIn)
	if err := hostWriter.WriteFrame(transport.InitMessage{
		Type:            transport.TypeInit,
		ProtocolVersion: transport.ProtocolVersion,
		Capabilities:    transport.DefaultHostCapabilities(),
	}); err != nil {
		t.Fatalf("WriteFrame init: %v", err)
	}
	if _, err := hostReader.ReadFrame(); err != nil {
		t.Fatalf("ReadFrame init response: %v", err)
	}
	t.Cleanup(func() {
		_ = hostWriter.WriteFrame(transport.ShutdownMessage{Type: transport.TypeShutdown})
		select {
		case <-errCh:
		case <-time.After(2 * time.Second):
		}
	})

	return &servertest.WorkerHarness{
		StdioClient: servertest.NewStdioClient(t, hostWriter, hostReader),
		Root:        rootA,
		Store:       store,
		Leaser:      sqlite.NewSQLiteTaskLeaser(store.DB(), servertest.WorkerID, servertest.WorkerIdentity().Engines),
		TaskSvc:     service.NewTaskService(service.DepsFromFullStore(store), service.WithCompletionDefinitions(service.NewWorkflowProcessDefinitionLookup(store, ""))),
		Registry:    registry,
	}
}

// rootDefinition is one on-disk process definition used by these tests. The two
// roots define the SAME process name but disjoint state sets, so which
// definition a workflow-state call resolves is observable from whether the
// state is known at all.
type rootDefinition struct {
	processName string
	// state is a real state in this definition whose ABSENCE from the other
	// definition makes the resolution observable.
	state string
	// absentState is a state this definition does NOT declare.
	absentState string
}

// writeRootProcessFile writes <root>/.weft/process.yaml (tier 1 of
// core/process.LoadProjectWorkflowFile). Tier 1 forbids non-empty gate bodies,
// so gates are declared empty.
func writeRootProcessFile(t *testing.T, root string, def rootDefinition) {
	t.Helper()
	dir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("create %s: %v", dir, err)
	}
	// A minimal, valid definition: initial reachable to one terminal, and the
	// claim target reachable so Claim(todo -> claimed) stays legal. The warmup
	// task remains persisted as claimed during the state-resolution probe; give
	// its cleanup Complete a declared direct success edge.
	yaml := `process:
  name: ` + def.processName + `
  version: "1.0"
  description: "rebind fixture"
states:
  - name: todo
    claimable: true
    claim_target: claimed
  - name: claimed
  - name: ` + def.state + `
    executor_action: execute
  - name: ` + def.absentState + `
    terminal: true
    terminal_kind: success
    terminal_order: 0
initial: todo
transitions:
  - from: todo
    to: [claimed]
  - from: claimed
    to: [` + def.state + `, ` + def.absentState + `]
  - from: ` + def.state + `
    to: [` + def.absentState + `]
universal_transitions: []
gate_bindings: []
preconditions: []
gates: {}
`
	path := filepath.Join(dir, "process.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil { //nolint:gosec // test fixture
		t.Fatalf("write %s: %v", path, err)
	}
}

// testRootDefA declares in_progress; testRootDefB declares processing.
var (
	testRootDefA = rootDefinition{processName: "rebind-root-a", state: "in_progress", absentState: "finished_a"}
	testRootDefB = rootDefinition{processName: "rebind-root-b", state: "processing", absentState: "finished_b"}
)

// rootWeftSnapshot records the name, size and mtime of every file under
// <root>/.weft so "rootA/.weft is untouched" is a comparison, not an absence
// check. A missing directory yields an empty snapshot (and the caller asserts
// the expected entries separately).
func rootWeftSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	base := filepath.Join(root, ".weft")
	snap := make(map[string]string)
	err := filepath.WalkDir(base, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, statErr := d.Info()
		if statErr != nil {
			return statErr
		}
		rel, relErr := filepath.Rel(base, path)
		if relErr != nil {
			return relErr
		}
		snap[rel] = strconv.FormatInt(info.Size(), 10) + "@" + info.ModTime().UTC().Format(time.RFC3339Nano)
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", base, err)
	}
	return snap
}

func diffSnapshots(before, after map[string]string) []string {
	var diffs []string
	for name, sig := range after {
		if prev, ok := before[name]; !ok {
			diffs = append(diffs, "created "+name)
		} else if prev != sig {
			diffs = append(diffs, "modified "+name)
		}
	}
	for name := range before {
		if _, ok := after[name]; !ok {
			diffs = append(diffs, "removed "+name)
		}
	}
	return diffs
}

// workflowState calls worker_workflow_state and returns the raw response.
func workflowState(h *servertest.WorkerHarness, leaseToken, from, state string) transport.Response {
	return h.Call("worker_workflow_state", hostproto.BoundWorkerWorkflowStateParams{WorkerWorkflowStateParams: daemonproto.WorkerWorkflowStateParams{LeaseToken: leaseToken,
		From:  from,
		State: state},
	})
}

func enterHarnessCheckedWork(t *testing.T, h *servertest.WorkerHarness, leaseToken string) {
	t.Helper()
	servertest.MustResultBytes(t, workflowState(h, leaseToken, "claimed", "in_progress"))
}

// leaseAckProgress leases (asserting the expected task), acks and reports
// progress — the ordinary worker run preamble.
func leaseAckProgress(t *testing.T, h *servertest.WorkerHarness, wantTaskID string) {
	t.Helper()
	leaseResp := h.Call("worker_lease", daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: hostproto.RunContractVersion})
	var lease hostPluginWorkerLease
	if err := json.Unmarshal(servertest.MustResultBytes(t, leaseResp), &lease); err != nil {
		t.Fatalf("decode lease: %v", err)
	}
	if lease.TaskID != wantTaskID {
		t.Fatalf("leased task = %q, want %q", lease.TaskID, wantTaskID)
	}
	servertest.MustResultBytes(t, h.Call("worker_ack", hostLeaseTokenParams{LeaseToken: lease.LeaseToken}))
	servertest.MustResultBytes(t, h.Call("worker_progress", hostProgressParams{
		LeaseToken: lease.LeaseToken, Percentage: 25, Message: "rebind check",
	}))
}

// TestDaemonWorker_RebindTaskSvcUsesRegisteredRootDefinition drives the defect
// to a failing assertion: the definition cache is warmed under the boot root,
// a registered worker changes to another root, and the task's workflow-state
// resolution must follow the REGISTERED root.
//
// Both halves are asserted unconditionally (t.Errorf, not t.Fatalf) so a
// pre-fix run names the definition mismatch in BOTH directions: the registered
// root's state is refused AND the boot root's state is accepted.
func TestDaemonWorker_RebindTaskSvcUsesRegisteredRootDefinition(t *testing.T) {
	rootA := t.TempDir()
	h := newRebindHarness(t, rootA)
	registerSessionRootWorker(t, h)
	rootB := t.TempDir()
	if rootB == rootA {
		t.Fatal("fixture error: rootA == rootB")
	}

	writeRootProcessFile(t, rootA, testRootDefA)
	writeRootProcessFile(t, rootB, testRootDefB)

	// --- WARM THE CACHE UNDER rootA -------------------------------------------
	// Drive one definition resolution through the backend's taskSvc BEFORE
	// the second registration, so the lookup's name-keyed cache holds rootA's definition. A
	// rebind that keeps the old lookup cannot hide behind "nothing was cached".
	taskA := h.SeedTask(json.RawMessage(`{"prompt":"warm the cache"}`), executor.TaskContract{}, "claude", nil)
	leaseAckProgress(t, h, taskA)
	warm := workflowState(h, taskA, "claimed", testRootDefA.state)
	if warm.Error != nil {
		t.Fatalf("precondition: rootA's definition must resolve %q before register, got %s: %s",
			testRootDefA.state, warm.Error.Code, warm.Error.Message)
	}

	// Drain the issued acquisition before changing registration identity/root.
	servertest.MustResultBytes(t, h.Call("worker_complete", hostCompleteParams{LeaseToken: taskA, Result: executor.RunResult{Success: true}}))
	completed, err := h.Store.GetTask(t.Context(), taskA)
	if err != nil || completed.Status != "finished_a" {
		t.Fatalf("warmup completion must use root A's success terminal: %+v %v", completed, err)
	}

	// --- REGISTER AGAINST rootB ---------------------------------------------
	taskB := seedTaskWithProjectRoot(h, rootB)

	before := rootWeftSnapshot(t, rootA)
	h.Call("worker_register", hostRegisterParams{Identity: coreworker.WorkerIdentity{
		WorkerID:    "worker-rebind-b",
		Engines:     []string{"claude", "codex", "engine"},
		MaxParallel: 1,
		Version:     "1.0",
		Labels:      map[string]string{coreworker.ProjectRootLabel: rootB},
	}})
	leaseAckProgress(t, h, taskB)

	// --- ASSERTION 1: the registered root's definition governs -------------------
	//
	// The registered root's definition declares testRootDefB.state and NOT
	// testRootDefA.state. A task service still bound to the boot root resolves
	// the reverse. The boot-root probe runs FIRST, while the task is still in its
	// post-progress "claimed" state, so a refusal there can only be the unknown
	// state — never a from/state mismatch.
	wantUnknownA := `unknown workflow state "` + testRootDefA.state + `"`
	gotA := workflowState(h, taskB, "claimed", testRootDefA.state)
	if gotA.Error == nil {
		t.Errorf("the boot root's definition state %q was ACCEPTED on a worker registered against %q (result %s): the task service still resolves the boot root %q's definition (%s) instead of the registered root %q's (%s)",
			testRootDefA.state, rootB, string(gotA.Result), rootA, testRootDefA.processName, rootB, testRootDefB.processName)
	} else if !strings.Contains(gotA.Error.Message, wantUnknownA) {
		t.Errorf("the boot-root probe was refused for the wrong reason: want %s, got %s: %s",
			wantUnknownA, gotA.Error.Code, gotA.Error.Message)
	}

	gotB := workflowState(h, taskB, "", testRootDefB.state)
	if gotB.Error != nil {
		t.Errorf("the registered root's definition state %q was refused on a worker registered against %q: %s: %s — the task service is still bound to the boot root %q, whose definition (%s) does not declare that state",
			testRootDefB.state, rootB, gotB.Error.Code, gotB.Error.Message, rootA, testRootDefA.processName)
	}

	// --- ASSERTION 2: rootA/.weft is untouched -----------------------------------
	after := rootWeftSnapshot(t, rootA)
	if diffs := diffSnapshots(before, after); len(diffs) > 0 {
		t.Errorf("rootA/.weft was written during a rootB-registered worker's requests: %v (want %v)", diffs, before)
	}
	for name := range after {
		if name == "daemon.db" || strings.HasSuffix(name, "daemon.db") {
			t.Errorf("a daemon escalation store was created under the boot root %q: %s", rootA, name)
		}
	}
	// The only pre-existing entry must still be the process file we wrote.
	if len(after) != 1 {
		t.Errorf("rootA/.weft contains %d files, want exactly the fixture process.yaml: %v", len(after), after)
	}
}

// TestDaemonWorker_RebindTaskSvcPlaceholderBindKeepsBootRoot pins the other side
// of the design: a bind with an EMPTY project_root must NOT rebuild the
// root-derived parts, so the boot root's definition still governs. No worker in
// this test registers a root, which is exactly the placeholder/unscoped shape.
func TestDaemonWorker_RebindTaskSvcPlaceholderBindKeepsBootRoot(t *testing.T) {
	rootA := t.TempDir()
	h := newRebindHarness(t, rootA)
	rootB := t.TempDir()

	writeRootProcessFile(t, rootA, testRootDefA)
	writeRootProcessFile(t, rootB, testRootDefB)

	task := h.SeedTask(json.RawMessage(`{"prompt":"stay on the boot root"}`), executor.TaskContract{}, "claude", nil)

	before := rootWeftSnapshot(t, rootA)
	// Register with NO project_root label: the empty root must keep the boot
	// root's definition, not fall back to a zero/empty root.
	h.Call("worker_register", hostRegisterParams{Identity: coreworker.WorkerIdentity{
		WorkerID:    "worker-rebind-unscoped",
		Engines:     []string{"claude", "codex", "engine"},
		MaxParallel: 1,
		Version:     "1.0",
	}})
	leaseAckProgress(t, h, task)

	gotA := workflowState(h, task, "claimed", testRootDefA.state)
	if gotA.Error != nil {
		t.Errorf("an unscoped (empty-root) register dropped the boot root's definition: %q was refused with %s: %s",
			testRootDefA.state, gotA.Error.Code, gotA.Error.Message)
	}
	gotB := workflowState(h, task, "", testRootDefB.state)
	if gotB.Error == nil {
		t.Errorf("an unscoped (empty-root) register resolved the other root's definition state %q (result %s): the register must keep the boot root %q",
			testRootDefB.state, string(gotB.Result), rootA)
	} else if want := `unknown workflow state "` + testRootDefB.state + `"`; !strings.Contains(gotB.Error.Message, want) {
		t.Errorf("the unscoped-register probe was refused for the wrong reason: want %s, got %s: %s",
			want, gotB.Error.Code, gotB.Error.Message)
	}

	after := rootWeftSnapshot(t, rootA)
	if diffs := diffSnapshots(before, after); len(diffs) > 0 {
		t.Errorf("rootA/.weft was written by an unscoped register: %v", diffs)
	}
}

// TestDaemonWorker_RebindTaskSvcConcurrentRegisterAndRequests keeps the
// supported unrooted acquisition shape. Same-binding registration cannot
// change authority or definitions, so every concurrent request has a specific
// successful outcome instead of accepting arbitrary protocol refusals.
func TestDaemonWorker_RebindTaskSvcConcurrentRegisterAndRequests(t *testing.T) {
	rootA := t.TempDir()
	h := newRebindHarness(t, rootA)
	rootB := t.TempDir()
	writeRootProcessFile(t, rootA, testRootDefA)
	writeRootProcessFile(t, rootB, testRootDefB)
	identity := coreworker.WorkerIdentity{WorkerID: servertest.WorkerID, Engines: []string{"claude", "codex", "engine"}, MaxParallel: 1}
	servertest.MustResultBytes(t, h.Call(hostproto.MethodWorkerRegister, hostRegisterParams{Identity: identity}))
	task := seedTaskWithProjectRoot(h, rootB)
	leaseAckProgress(t, h, task)
	h.BindingsMu.Lock()
	binding := h.Bindings[task]
	h.BindingsMu.Unlock()
	if binding.Lease == nil {
		t.Fatal("unrooted fixture missing issued binding")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	call := func(method string, params any) (json.RawMessage, error) {
		raw, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		return h.Registry.HandleRequest(ctx, method, hostproto.ComponentDaemon, method, raw)
	}
	start := make(chan struct{})
	replies := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		raw, err := call(hostproto.MethodWorkerRegister, hostRegisterParams{Identity: identity})
		if err == nil {
			var result coreworker.RegisterResponse
			err = json.Unmarshal(raw, &result)
			if err == nil && (!result.Accepted || result.WorkerID != identity.WorkerID) {
				err = errors.New("same-binding unrooted registration refused")
			}
		}
		replies <- err
	}()
	go func() {
		defer wg.Done()
		<-start
		_, err := call(hostproto.MethodWorkerProgress, hostproto.WorkerProgressParams{WorkerExecutionBinding: binding, LeaseToken: binding.Lease.Token, Percentage: 60, Message: "unrooted concurrent progress"})
		replies <- err
	}()
	close(start)
	wg.Wait()
	close(replies)
	for err := range replies {
		if err != nil {
			t.Fatal("unrooted same-binding concurrent request refused:", err)
		}
	}
	raw, err := call(daemonproto.MethodWorkerWorkflowState, hostproto.BoundWorkerWorkflowStateParams{WorkerExecutionBinding: binding, WorkerWorkflowStateParams: daemonproto.WorkerWorkflowStateParams{LeaseToken: binding.Lease.Token, From: "", State: testRootDefA.state}})
	if err != nil {
		t.Fatal("unrooted worker did not use boot configuration:", err)
	}
	var state daemonproto.WorkflowStateResult
	if err = json.Unmarshal(raw, &state); err != nil || state.State != testRootDefA.state {
		t.Fatalf("unrooted workflow acknowledgment=%+v err=%v", state, err)
	}
	progress, err := h.Store.ListTaskProgress(ctx, storage.TaskProgressFilter{TaskID: task, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, record := range progress {
		if record.Notes == "unrooted concurrent progress" && record.Percentage == 60 {
			found++
		}
	}
	if found != 1 {
		t.Fatalf("unrooted progress durable copies=%d, want 1", found)
	}
}
