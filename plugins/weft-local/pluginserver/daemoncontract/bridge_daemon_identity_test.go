package daemoncontract_test

import (
	"context"
	"encoding/json"
	"testing"

	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"

	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayload"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// seedTaskWithProjectRoot creates a todo task and enqueues it scoped to the
// given project_root. An empty projectRoot enqueues an unscoped row.
func seedTaskWithProjectRoot(h *servertest.WorkerHarness, projectRoot string) string {
	h.T.Helper()
	projSvc := service.NewProjectService(h.Store)
	proj, err := projSvc.Create(context.Background(), model.CreateProject{Name: "scoped-project"})
	if err != nil {
		h.T.Fatalf("create project: %v", err)
	}
	task, err := h.TaskSvc.Create(context.Background(), model.CreateTask{
		ProjectID: proj.ID,
		Title:     "scoped task",
		Status:    string(model.TaskStatusTodo),
	})
	if err != nil {
		h.T.Fatalf("create task: %v", err)
	}
	rawPayload := servertest.MustEncodeQueuePayload(h.T, queuepayload.Spec{
		TaskSpec:       json.RawMessage(`{"prompt":"x"}`),
		RequiredEngine: "claude",
	})
	if err := h.Leaser.Enqueue(context.Background(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
		TaskID:      task.ID,
		RawPayload:  rawPayload,
		ProjectRoot: projectRoot,
	}); err != nil {
		h.T.Fatalf("enqueue scoped task: %v", err)
	}
	return task.ID
}

// TestWorkerRegister_RepoScopedLease asserts that after a worker registers with
// a specific worker_id + project_root, worker_lease only returns rows scoped to
// that root (or unscoped rows), and the lease is owned by the registered
// worker_id. A task scoped to a DIFFERENT root is not leased.
func TestWorkerRegister_RepoScopedLease(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)

	const rootA = "/repo/a"
	const rootB = "/repo/b"
	const workerA = "worker-a"

	// Enqueue a task scoped to repo B — worker A must NOT lease it.
	otherRepoTask := seedTaskWithProjectRoot(h, rootB)

	// Register worker A pinned to repo A.
	regResp := h.Call("worker_register", hostRegisterParams{Identity: coreworker.WorkerIdentity{
		WorkerID:    workerA,
		Engines:     []string{"claude", "codex", "engine"},
		MaxParallel: 1,
		Version:     "1.0",
		Labels:      map[string]string{coreworker.ProjectRootLabel: rootA},
	}})
	var reg coreworker.RegisterResponse
	if err := json.Unmarshal(servertest.MustResultBytes(t, regResp), &reg); err != nil {
		t.Fatalf("decode register: %v", err)
	}
	if reg.WorkerID != workerA {
		t.Fatalf("register worker_id = %q, want %q", reg.WorkerID, workerA)
	}

	// Lease now: only the repo-B task exists, which must NOT be returned.
	leaseResp := h.Call("worker_lease", coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})
	if leaseResp.Error == nil || leaseResp.Error.Code != "NO_TASKS" {
		t.Fatalf("worker_lease with only a different-repo task = %+v, want NO_TASKS", leaseResp.Error)
	}

	// Enqueue a task scoped to repo A — worker A MUST lease it.
	wantTask := seedTaskWithProjectRoot(h, rootA)

	leaseResp = h.Call("worker_lease", coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})
	var lease hostPluginWorkerLease
	if err := json.Unmarshal(servertest.MustResultBytes(t, leaseResp), &lease); err != nil {
		t.Fatalf("decode lease: %v", err)
	}
	if lease.TaskID != wantTask {
		t.Fatalf("leased task = %q, want repo-A task %q (repo-B task %q must stay pending)", lease.TaskID, wantTask, otherRepoTask)
	}

	// Ack must succeed and pin the claim to the registered worker_id.
	servertest.MustResultBytes(t, h.Call("worker_ack", hostLeaseTokenParams{LeaseToken: lease.LeaseToken}))
	claimed, err := h.TaskSvc.Get(context.Background(), wantTask)
	if err != nil {
		t.Fatalf("get claimed task: %v", err)
	}
	if claimed.ClaimedBy != workerA {
		t.Fatalf("ClaimedBy = %q, want registered worker %q (identity rebind)", claimed.ClaimedBy, workerA)
	}

	// The repo-B task must still be pending (never leased by worker A).
	other, err := h.TaskSvc.Get(context.Background(), otherRepoTask)
	if err != nil {
		t.Fatalf("get other-repo task: %v", err)
	}
	if other.Status != model.TaskStatusTodo {
		t.Fatalf("repo-B task status = %q, want todo (never leased by repo-A worker)", other.Status)
	}
}
