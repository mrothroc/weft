//go:build unix

package daemoncontract_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayload"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	hostexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/enqueue"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// These neutral-port adapters delegate to the same task/session services used
// by the plugin handlers. The host enqueue handler creates the root and session
// reference; the test never constructs a queue payload or an execution binding.
type unrootedDispatchPorts struct{ h *servertest.WorkerHarness }

func (p unrootedDispatchPorts) CreateTask(ctx context.Context, project, title, description, priority string) (string, error) {
	task, err := p.h.TaskSvc.Create(ctx, model.CreateTask{ProjectID: project, Title: title, Description: description, Priority: priority, Status: "todo"})
	if err != nil {
		return "", err
	}
	return task.ID, nil
}
func (p unrootedDispatchPorts) BeginWorkSession(ctx context.Context, begin mcp.WorkSessionBegin) (*mcp.WorkSessionRecord, error) {
	ws, _, err := service.NewWorkSessionService(p.h.Store).BeginOrResume(ctx, model.BeginWorkSession{TaskID: begin.TaskID, AgentID: begin.AgentID, RepoRoot: begin.RepoRoot, ReleaseID: begin.ReleaseID, ExecutionSource: begin.ExecutionSource, Metadata: begin.Metadata})
	if err != nil {
		return nil, err
	}
	return &mcp.WorkSessionRecord{ID: ws.ID}, nil
}
func (p unrootedDispatchPorts) EndWorkSession(ctx context.Context, id, status string) error {
	_, err := p.h.Store.EndWorkSession(ctx, id, model.EndWorkSession{Status: model.WorkSessionStatus(status)})
	return err
}

type unrootedLeaseAttempt struct {
	lease *executor.TaskLease
	err   error
}
type unrootedSessionBridge struct {
	*composedBridge
	attempted chan unrootedLeaseAttempt
}

func (b *unrootedSessionBridge) LeaseTask(ctx context.Context) (*executor.TaskLease, error) {
	lease, err := b.composedBridge.LeaseTask(ctx)
	select {
	case b.attempted <- unrootedLeaseAttempt{lease, err}:
	default:
	}
	return lease, err
}

type unrootedSessionEngine struct{}

func (unrootedSessionEngine) Execute(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
	return gate.StageOutput{Data: "completed"}, nil
}

func rootThroughSymlink(t *testing.T, root string) string {
	t.Helper()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(filepath.Dir(root), link); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(link, filepath.Base(root))
}

func enqueueScopedAndCheckRoots(t *testing.T, h *servertest.WorkerHarness, root string) (string, *model.WorkSession) {
	t.Helper()
	wantRoot := storage.CanonicalQueueRoot(root)
	if wantRoot == root {
		t.Fatalf("fixture root %q did not resolve through the symlink", root)
	}
	ctx := t.Context()
	project, err := service.NewProjectService(h.Store).Create(ctx, model.CreateProject{Name: "unrooted dispatch"})
	if err != nil {
		t.Fatal(err)
	}
	registry := hostexecutor.NewExecutorRegistry()
	registry.RegisterAdapter("unrooted-probe", func(hostexecutor.ExecutorConfig) (hostexecutor.Executor, error) {
		return hostexecutor.NewMockExecutor(), nil
	})
	if err := registry.LoadFromConfig([]hostexecutor.ExecutorConfig{{Name: "claude", Adapter: "unrooted-probe", MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	queueBackend, err := enqueue.NewGuardedSQLiteEnqueuer(h.Store, h.TaskSvc.NewDispatchLifecycleBackend(h.Store))
	if err != nil {
		t.Fatal(err)
	}
	queue := mcp.NewLocalEnqueuer(registry, queueBackend)
	ports := unrootedDispatchPorts{h}
	tool := mcp.NewDaemonToolWithDeps(registry, mcp.DaemonToolDeps{ProjectRoot: root, TaskCreator: ports, WorkSessionBeginner: ports, LocalEnqueuer: queue})
	request := gomcp.CallToolRequest{}
	request.Params.Name = "daemon"
	request.Params.Arguments = map[string]any{"action": "enqueue", "prompt": "complete the root-binding probe", "project_id": project.ID, "executor": "claude"}
	result, err := tool.Handle(ctx, request)
	if err != nil || result.IsError {
		t.Fatalf("real scoped enqueue failed: err=%v result=%+v", err, result)
	}
	var submitted struct {
		TaskID    string `json:"task_id"`
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(result.Content[0].(gomcp.TextContent).Text), &submitted); err != nil {
		t.Fatal(err)
	}
	if submitted.TaskID == "" || submitted.SessionID == "" {
		t.Fatalf("real enqueue omitted task/session: %+v", submitted)
	}
	session, err := h.Store.GetWorkSession(ctx, submitted.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	var rowRoot, referencedSession string
	if err := h.Store.DB().QueryRow(`SELECT project_root,json_extract(task_spec,'$.task_spec.context.extra.work_session_id') FROM task_queue WHERE task_id=?`, submitted.TaskID).Scan(&rowRoot, &referencedSession); err != nil {
		t.Fatal(err)
	}
	if rowRoot != wantRoot {
		t.Fatalf("queue project_root = %q, want %q", rowRoot, wantRoot)
	}
	if session.RepoRoot != root {
		t.Fatalf("session RepoRoot = %q, want caller spelling %q", session.RepoRoot, root)
	}
	if matchedRoot := storage.QueueSessionRoot(rowRoot, session.RepoRoot); matchedRoot != rowRoot {
		t.Fatalf("session root for queue comparison = %q, want %q", matchedRoot, rowRoot)
	}
	if session.ExecutionSource != mcp.WorkSessionSourceEnqueue || referencedSession != session.ID {
		t.Fatalf("probe did not produce the scoped managed shape: session=%+v row_root=%q reference=%q", session, rowRoot, referencedSession)
	}
	t.Logf("real enqueue shape: worker_root=%q session_root=%q row_root=%q source=%s reference_matches=%t", "", session.RepoRoot, rowRoot, session.ExecutionSource, referencedSession == session.ID)
	return submitted.TaskID, session
}

func TestScopedEnqueueRecordsCanonicalRowAndSessionProvenanceThroughSymlink(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	enqueueScopedAndCheckRoots(t, h, rootThroughSymlink(t, h.Root))
}

func TestDaemonWorkSessionsUnrootedWorkerRealScopedEnqueue(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	registerTestWorker(h, t)
	ctx := context.Background()
	taskID, session := enqueueScopedAndCheckRoots(t, h, rootThroughSymlink(t, h.Root))
	backend := &unrootedSessionBridge{composedBridge: &composedBridge{h: h, polled: make(chan struct{})}, attempted: make(chan unrootedLeaseAttempt, 1)}
	// WorkerLoop constructs the production lease handle and context binding from
	// the actual issued lease; composedBridge serializes BindingFromContext.
	loop := worker.NewWorkerLoop(backend, backend, backend, func(string) (executor.RuntimeEngine, error) { return unrootedSessionEngine{}, nil }, progressTestWorkspace{h.Root}, progressTestGates{}, worker.WorkerIdentity{WorkerID: servertest.WorkerID, Engines: []string{"claude", "codex", "engine"}, MaxParallel: 1}, 1, time.Millisecond, time.Millisecond)
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- loop.Run(runCtx) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(10 * time.Second):
			t.Error("unrooted probe loop did not stop")
		}
	}()
	select {
	case attempt := <-backend.attempted:
		if attempt.err != nil {
			t.Fatalf("unrooted worker refused real scoped enqueue: %v", attempt.err)
		}
		if attempt.lease == nil || attempt.lease.TaskID != taskID || attempt.lease.ExecutionID == "" || attempt.lease.LeaseGeneration == "" {
			t.Fatalf("real lease lacked acquired identity: %+v", attempt.lease)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("real scoped enqueue was not leased")
	}
	select {
	case <-backend.polled:
	case <-time.After(10 * time.Second):
		t.Fatal("unrooted bound completion did not return to polling")
	}
	closed, err := h.Store.GetWorkSession(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	task, err := h.Store.GetTask(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	root, present := closed.Metadata["lease_root"]
	if !present || root != "" {
		t.Fatalf("unrooted acquired authority changed: metadata=%v", closed.Metadata)
	}
	if closed.RepoRoot != session.RepoRoot || closed.Status != model.WorkSessionStatusEnded || closed.EndedAt == nil || task.Status != model.TaskStatusCompleted {
		t.Fatalf("unrooted managed session did not close: session=%+v task=%s", closed, task.Status)
	}
}

// The explicit reference comes from the same context.extra field emitted by
// daemon enqueue. Every binding below is copied from the actual issued grant.
func TestDaemonWorkSessionsRootAdmission(t *testing.T) {
	t.Parallel()
	for _, shape := range []string{"rooted-unscoped-session", "unrooted-unscoped-row", "unrooted-scoped-row", "rooted-foreign-session"} {
		t.Run(shape, func(t *testing.T) {
			h := servertest.NewWorkerHarness(t)
			ctx := t.Context()
			workerRoot, sessionRoot, rowRoot := h.Root, h.Root, h.Root
			switch shape {
			case "rooted-unscoped-session":
				sessionRoot = ""
			case "unrooted-unscoped-row":
				workerRoot, rowRoot = "", ""
			case "unrooted-scoped-row":
				workerRoot = ""
			case "rooted-foreign-session":
				sessionRoot = t.TempDir()
			}
			if workerRoot == "" {
				registerTestWorker(h, t)
			} else {
				registerSessionWorker(t, h)
			}
			id := h.SeedTask(json.RawMessage(`{}`), executor.TaskContract{}, "claude", nil)
			ws, _, err := service.NewWorkSessionService(h.Store).BeginOrResume(ctx, model.BeginWorkSession{TaskID: id, AgentID: "enqueue", RepoRoot: sessionRoot, ExecutionSource: "daemon.enqueue"})
			if err != nil {
				t.Fatal(err)
			}
			payload := servertest.MustEncodeQueuePayload(t, queuepayload.Spec{TaskSpec: json.RawMessage(fmt.Sprintf(`{"context":{"extra":{"work_session_id":%q}}}`, ws.ID)), RequiredEngine: "claude"})
			if _, err = h.Store.DB().Exec(`UPDATE task_queue SET task_spec=?,project_root=? WHERE task_id=?`, []byte(payload), rowRoot, id); err != nil {
				t.Fatal(err)
			}
			response := h.Call("worker_lease", coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})
			if shape == "rooted-foreign-session" {
				if response.Error == nil {
					t.Fatal("rooted worker admitted a foreign session root")
				}
				got, err := h.Store.GetWorkSession(ctx, ws.ID)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(ws, got) {
					t.Fatalf("refused foreign session changed: before=%+v after=%+v", ws, got)
				}
				return
			}
			if response.Error != nil {
				t.Fatalf("compatible session root refused: %v", response.Error)
			}
			var lease coreproto.WorkerLeaseResult
			if err = json.Unmarshal(response.Result, &lease); err != nil {
				t.Fatal(err)
			}
			// A same-task session in a different root must not become the loss target.
			unrelated, err := h.Store.BeginWorkSession(ctx, model.BeginWorkSession{TaskID: id, AgentID: "independent", RepoRoot: t.TempDir(), ExecutionSource: "manual"})
			if err != nil {
				t.Fatal(err)
			}
			loss := executor.LeaseLoss{TaskID: id, ExecutionID: lease.ExecutionID, Lease: executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}, Reason: executor.LeaseLossOwnerMismatch}
			response = h.Call(coreproto.MethodWorkerLeaseLost, coreproto.WorkerLeaseLostParams{Loss: loss})
			if response.Error != nil {
				t.Fatalf("compatible session loss closure refused: %v", response.Error)
			}
			closed, err := h.Store.GetWorkSession(ctx, ws.ID)
			if err != nil {
				t.Fatal(err)
			}
			root, present := closed.Metadata["lease_root"]
			if closed.Status != model.WorkSessionStatusRevoked || closed.EndedAt == nil || closed.RepoRoot != sessionRoot || !present || root != workerRoot || closed.Metadata["lease_loss_reason"] != string(loss.Reason) {
				t.Fatalf("session root or exact loss outcome changed: %+v", closed)
			}
			got, err := h.Store.GetWorkSession(ctx, unrelated.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(unrelated, got) {
				t.Fatal("loss closed an unrelated same-task session")
			}
		})
	}
}
