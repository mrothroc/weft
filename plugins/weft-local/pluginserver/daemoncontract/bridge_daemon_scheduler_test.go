package daemoncontract_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon"

	intexec "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
	"wefthq.dev/weft/plugins/weft-local/runtimeexecutor"
)

// Scheduler wire fixtures use core/plugin/daemonproto directly.

// hostHydratedWorkPayload is a VERBATIM mirror of daemon.HydratedWorkPayload +
// daemon.LeaseDecision (the SHARED contract lives in internal/daemon, imported
// here directly — this struct re-declares it only to assert the JSON key set
// independently of the daemon package types).
type hostHydratedWorkPayload struct {
	Schema   string                    `json:"schema"`
	TaskID   string                    `json:"task_id"`
	ScopeID  string                    `json:"scope_id,omitempty"`
	Priority string                    `json:"priority,omitempty"`
	Quest    *intexec.Quest            `json:"quest"`
	Decision hostHydratedLeaseDecision `json:"decision"`
}
type hostHydratedLeaseDecision struct {
	Mode                 string   `json:"mode"`
	FrontierIDs          []string `json:"frontier_ids"`
	Selector             string   `json:"selector"`
	DependencyChecked    bool     `json:"dependency_checked"`
	PreconditionsChecked bool     `json:"preconditions_checked"`
	GatesChecked         bool     `json:"gates_checked"`
}

// schedulerTestHarness owns a long-lived store + a stdio session against a
// server that has the daemon scheduler_* handlers registered. It builds on the
// shared daemonStdioSession (see daemon_stdio_harness_test.go).
type schedulerTestHarness struct {
	daemonStdioSession
}

func newSchedulerTestHarness(t *testing.T) *schedulerTestHarness {
	t.Helper()
	return &schedulerTestHarness{
		daemonStdioSession: startDaemonStdioSession(t, pluginserver.RegisterDaemonSchedulerHandlers),
	}
}

// seedRelease creates an in_progress release under a fresh project so its tasks
// land in the open-task frontier (ListAllOpenTasks filters on planned/in_progress).
func (h *schedulerTestHarness) seedRelease(name string) (projectID, releaseID string) {
	h.T.Helper()
	proj, err := h.projSvc.Create(context.Background(), model.CreateProject{Name: "sched-e2e-" + name})
	if err != nil {
		h.T.Fatalf("create project: %v", err)
	}
	rel, err := h.relSvc.Create(context.Background(), model.CreateRelease{
		ProjectID: proj.ID,
		Name:      "rel-" + name,
		Status:    "in_progress",
	})
	if err != nil {
		h.T.Fatalf("create release: %v", err)
	}
	return proj.ID, rel.ID
}

func (h *schedulerTestHarness) seedTask(projectID, releaseID, title, priority string) string {
	h.T.Helper()
	task, err := h.taskSvc.Create(context.Background(), model.CreateTask{
		ProjectID: projectID,
		ReleaseID: releaseID,
		Title:     title,
		Priority:  priority,
		Status:    string(model.TaskStatusTodo),
	}, activeReleaseFixtureApproval("in_progress"))
	if err != nil {
		h.T.Fatalf("create task %s: %v", title, err)
	}
	return task.ID
}

func (h *schedulerTestHarness) addDep(taskID, dependsOn string) {
	h.T.Helper()
	if _, err := h.store.CreateTaskDependency(context.Background(), model.CreateTaskDependency{
		TaskID:          taskID,
		DependsOnTaskID: dependsOn,
	}); err != nil {
		h.T.Fatalf("add dep %s->%s: %v", taskID, dependsOn, err)
	}
}

func mustSchedResult(t *testing.T, resp transport.Response) json.RawMessage {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("unexpected protocol error: %s: %s", resp.Error.Code, resp.Error.Message)
	}
	return resp.Result
}

func decodeLease(t *testing.T, resp transport.Response) daemonproto.SchedulerWorkLease {
	t.Helper()
	var lease daemonproto.SchedulerWorkLease
	if err := json.Unmarshal(mustSchedResult(t, resp), &lease); err != nil {
		t.Fatalf("decode lease into host struct: %v", err)
	}
	return lease
}

func decodePayload(t *testing.T, item daemonproto.WorkItem) hostHydratedWorkPayload {
	t.Helper()
	var payload hostHydratedWorkPayload
	if err := json.Unmarshal(item.Payload, &payload); err != nil {
		t.Fatalf("decode work payload: %v", err)
	}
	return payload
}

// TestDaemonScheduler_E2E_FrontierLease_RespectsDeps is THE behavioral proof:
// frontier-lease against a multi-task dependency graph selects only eligible
// tasks (dependency gating) and returns a fully-hydrated, orchestration-decided
// work item.
//
// Graph: release rel with three open tasks (all status TaskStatusTodo):
//
//	A: no deps, medium priority
//	B: depends_on C, critical priority (blocked while C is open)
//	C: no deps, low priority
//
// B must NEVER be leased while C is incomplete, even though B is critical
// priority. Only after C completes does B become eligible.
func TestDaemonScheduler_E2E_FrontierLease_RespectsDeps(t *testing.T) {
	t.Parallel()
	h := newSchedulerTestHarness(t)
	projID, relID := h.seedRelease("deps")
	a := h.seedTask(projID, relID, "task A", "medium")
	b := h.seedTask(projID, relID, "task B (blocked)", "critical")
	c := h.seedTask(projID, relID, "task C", "low")
	h.addDep(b, c)

	window := daemonproto.SchedulerLeaseParams{Version: 1, Window: daemonproto.FrontierWindow{IDs: []string{relID}}}

	// First two leases must pick A and C (in some order); never B.
	leased := map[string]bool{}
	for i := 0; i < 2; i++ {
		lease := decodeLease(t, h.Call("scheduler_lease", window))
		if lease.Item.Key == b {
			t.Fatalf("lease %d selected blocked task B %q before its dep C completed", i, b)
		}
		if lease.Item.Key != a && lease.Item.Key != c {
			t.Fatalf("lease %d selected unexpected task %q (want A=%s or C=%s)", i, lease.Item.Key, a, c)
		}
		leased[lease.Item.Key] = true

		// Assert the work item is FULLY HYDRATED + orchestration-decided.
		payload := decodePayload(t, lease.Item)
		if payload.Schema != daemon.HydratedWorkPayloadSchema {
			t.Fatalf("payload schema = %q, want %q", payload.Schema, daemon.HydratedWorkPayloadSchema)
		}
		if payload.Quest == nil || payload.Quest.Task.ID != lease.Item.Key {
			t.Fatalf("payload quest.task.id = %v, want %q (not hydrated)", payload.Quest, lease.Item.Key)
		}
		if payload.Quest.Task.Title == "" {
			t.Fatalf("quest.task.title empty — hydration did not load the task")
		}
		if !payload.Decision.DependencyChecked {
			t.Fatal("decision.dependency_checked = false, want true")
		}
		if payload.Decision.GatesChecked || payload.Decision.PreconditionsChecked {
			t.Fatal("decision.gates_checked/preconditions_checked = true; gated pipeline must stay host-driven in T1b")
		}
		if lease.Item.Metadata["payload_schema"] != daemon.HydratedWorkPayloadSchema {
			t.Fatalf("metadata.payload_schema = %q, want %q", lease.Item.Metadata["payload_schema"], daemon.HydratedWorkPayloadSchema)
		}

		if err := h.applyScheduler(lease.Acquisition, daemonproto.SchedulerLifecycleCommand{Kind: "session_begin", ExecutorName: schedulerWirePtr("fixture")}); err != nil {
			t.Fatal(err)
		}
		// Complete the leased task so the frontier advances.
		if err := h.applyScheduler(lease.Acquisition, daemonproto.SchedulerLifecycleCommand{Kind: "complete", Summary: schedulerWirePtr("done in e2e")}); err != nil {
			t.Fatalf("complete leased task %s: %v", lease.Item.Key, err)
		}
		// Ack the lease (drops the volatile reservation).
		mustSchedResult(t, h.Call("scheduler_ack", daemonproto.SchedulerLeaseTokenParams{Version: 1, Acquisition: lease.Acquisition}))
	}

	if !leased[a] || !leased[c] {
		t.Fatalf("first two leases were %v, want both A=%s and C=%s", leased, a, c)
	}

	// Now C is complete -> B becomes eligible.
	lease := decodeLease(t, h.Call("scheduler_lease", window))
	if lease.Item.Key != b {
		t.Fatalf("after C completed, lease selected %q, want B=%s", lease.Item.Key, b)
	}
	payload := decodePayload(t, lease.Item)
	if payload.Quest == nil || payload.Quest.Task.ID != b {
		t.Fatalf("B lease not hydrated: %v", payload.Quest)
	}
}

// TestDaemonScheduler_Lease_NoWork asserts an empty frontier yields NO_WORK.
func TestDaemonScheduler_Lease_NoWork(t *testing.T) {
	t.Parallel()
	h := newSchedulerTestHarness(t)
	_, relID := h.seedRelease("empty")
	resp := h.Call("scheduler_lease", daemonproto.SchedulerLeaseParams{Version: 1, Window: daemonproto.FrontierWindow{IDs: []string{relID}}})
	if resp.Error == nil || resp.Error.Code != "NO_WORK" {
		t.Fatalf("empty frontier lease = %+v, want NO_WORK", resp.Error)
	}
}

// Ack requires the co-committed terminal receipt and is replayable for the
// same current head. It cannot manufacture a completion or revoke a successor.
func TestDaemonScheduler_AckRequiresReceiptAndReplays(t *testing.T) {
	t.Parallel()
	h := newSchedulerTestHarness(t)
	project, release := h.seedRelease("ack")
	h.seedTask(project, release, "only task", "high")
	lease := decodeLease(t, h.Call("scheduler_lease", daemonproto.SchedulerLeaseParams{Version: 1, Window: daemonproto.FrontierWindow{IDs: []string{release}}}))
	p := daemonproto.SchedulerLeaseTokenParams{Version: 1, Acquisition: lease.Acquisition}
	if response := h.Call("scheduler_ack", p); response.Error == nil {
		t.Fatal("Ack succeeded without terminal receipt")
	}
	if err := h.applyScheduler(lease.Acquisition, daemonproto.SchedulerLifecycleCommand{Kind: "session_begin", ExecutorName: schedulerWirePtr("fixture")}); err != nil {
		t.Fatal(err)
	}
	if err := h.applyScheduler(lease.Acquisition, daemonproto.SchedulerLifecycleCommand{Kind: "complete", Summary: schedulerWirePtr("done")}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		response := h.Call("scheduler_ack", p)
		mustSchedResult(t, response)
		if _, err := daemonproto.DecodeSchedulerAcquisitionAckResult(response.Result); err != nil {
			t.Fatal(err)
		}
	}
}

// TestDaemonScheduler_Fail_MarksFailed asserts fail releases the lease and marks
// the task failed; exact same-effect replay returns its immutable receipt.
func TestDaemonScheduler_Fail_MarksFailed(t *testing.T) {
	t.Parallel()
	h := newSchedulerTestHarness(t)
	projID, relID := h.seedRelease("fail")
	taskID := h.seedTask(projID, relID, "doomed task", "high")

	lease := decodeLease(t, h.Call("scheduler_lease", daemonproto.SchedulerLeaseParams{Version: 1, Window: daemonproto.FrontierWindow{IDs: []string{relID}}}))
	mustSchedResult(t, h.Call("scheduler_fail", schedulerWireFail(t, lease, "boom")))

	final, err := h.taskSvc.Get(context.Background(), taskID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	// TaskService.Fail transitions to blocked (Fail delegates to Block), which
	// is the local plugin's fail semantics. The key behavioral assertion is that
	// fail releases the lease + transitions the task off its leased state.
	if final.Status != model.TaskStatusBlocked {
		t.Fatalf("task status = %q, want blocked (Fail->Block semantics)", final.Status)
	}

	resp := h.Call("scheduler_fail", schedulerWireFail(t, lease, "boom"))
	if resp.Error != nil {
		t.Fatalf("same-effect terminal replay refused: %v", resp.Error)
	}
}

// TestDaemonScheduler_Nack_ReleasesForRetry asserts nack drops the lease and
// releases the task claim without marking it failed, so the same task can be
// leased again with incremented attempt accounting.
func TestDaemonScheduler_Nack_ReleasesForRetry(t *testing.T) {
	t.Parallel()
	h := newSchedulerTestHarness(t)
	projID, relID := h.seedRelease("nack")
	taskID := h.seedTask(projID, relID, "retryable task", "high")
	window := daemonproto.SchedulerLeaseParams{Version: 1, Window: daemonproto.FrontierWindow{IDs: []string{relID}}}

	lease := decodeLease(t, h.Call("scheduler_lease", window))
	mustSchedResult(t, h.Call("scheduler_nack", daemonproto.SchedulerNackParams{Version: 1, Acquisition: lease.Acquisition, Reason: "connection refused"}))

	afterNack, err := h.taskSvc.Get(context.Background(), taskID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if afterNack.Status != model.TaskStatusTodo {
		t.Fatalf("task status = %q, want todo after nack release", afterNack.Status)
	}

	retryLease := decodeLease(t, h.Call("scheduler_lease", window))
	if retryLease.Item.Key != taskID {
		t.Fatalf("retry lease selected %q, want %q", retryLease.Item.Key, taskID)
	}
	if retryLease.Attempt != lease.Attempt+1 {
		t.Fatalf("retry attempt = %d, want %d", retryLease.Attempt, lease.Attempt+1)
	}

	resp := h.Call("scheduler_nack", daemonproto.SchedulerNackParams{Version: 1, Acquisition: lease.Acquisition, Reason: "again"})
	if resp.Error == nil || resp.Error.ErrorKind() != daemonproto.ErrorKindLifecycleFenced {
		t.Fatalf("re-nack = %+v, want acquisition fencing", resp.Error)
	}
}

// TestDaemonScheduler_Extend_PushesExpiry asserts extend moves the lease expiry forward.
func TestDaemonScheduler_Extend_PushesExpiry(t *testing.T) {
	t.Parallel()
	h := newSchedulerTestHarness(t)
	projID, relID := h.seedRelease("extend")
	_ = h.seedTask(projID, relID, "extend task", "high")

	lease := decodeLease(t, h.Call("scheduler_lease", daemonproto.SchedulerLeaseParams{Version: 1, Window: daemonproto.FrontierWindow{IDs: []string{relID}}}))
	var ext daemonproto.SchedulerExtendResult
	if err := json.Unmarshal(mustSchedResult(t, h.Call("scheduler_extend",
		daemonproto.SchedulerExtendParams{Version: 1, Acquisition: lease.Acquisition, By: 10 * time.Minute})), &ext); err != nil {
		t.Fatalf("decode extend: %v", err)
	}
	if !ext.ExpiresAt.After(lease.ExpiresAt) {
		t.Fatalf("extended expiry %v not after original %v", ext.ExpiresAt, lease.ExpiresAt)
	}
}

// TestDaemonScheduler_ScopeRecompute_ReturnsFrontier asserts the scope methods
// surface the active release frontier.
func TestDaemonScheduler_ScopeRecompute_ReturnsFrontier(t *testing.T) {
	t.Parallel()
	h := newSchedulerTestHarness(t)
	projID, relID := h.seedRelease("scope")
	_ = h.seedTask(projID, relID, "scope task", "high")

	var rec daemonproto.SchedulerScopeResult
	if err := json.Unmarshal(mustSchedResult(t, h.Call("scheduler_scope_recompute", struct{}{})), &rec); err != nil {
		t.Fatalf("decode recompute: %v", err)
	}
	if !containsID(rec.FrontierIDs, relID) {
		t.Fatalf("recompute frontier = %v, want to contain %s", rec.FrontierIDs, relID)
	}

	var cur daemonproto.SchedulerScopeResult
	if err := json.Unmarshal(mustSchedResult(t, h.Call("scheduler_scope_current", struct{}{})), &cur); err != nil {
		t.Fatalf("decode current: %v", err)
	}
	if !containsID(cur.FrontierIDs, relID) {
		t.Fatalf("current frontier = %v, want to contain %s", cur.FrontierIDs, relID)
	}
}

// TestDaemonScheduler_OnItemComplete_Reports asserts the on-item-complete scope
// hook returns a frontier without erroring.
func TestDaemonScheduler_OnItemComplete_Reports(t *testing.T) {
	t.Parallel()
	h := newSchedulerTestHarness(t)
	projID, relID := h.seedRelease("oic")
	taskID := h.seedTask(projID, relID, "oic task", "high")
	mustSchedResult(t, h.Call("scheduler_scope_recompute", struct{}{}))

	var res daemonproto.SchedulerOnItemCompleteResult
	if err := json.Unmarshal(mustSchedResult(t, h.Call("scheduler_scope_on_item_complete",
		daemonproto.SchedulerOnItemCompleteParams{ItemKey: taskID, ScopeID: relID})), &res); err != nil {
		t.Fatalf("decode on_item_complete: %v", err)
	}
	// Frontier should still contain the release (it is not yet fully complete).
	if !containsID(res.FrontierIDs, relID) {
		t.Fatalf("on_item_complete frontier = %v, want to contain %s", res.FrontierIDs, relID)
	}
}

// TestDaemonScheduler_Lease_HydratesFullQuest proves real hydration: the leased
// payload carries the task title plus plugin-owned criteria context loaded from the store.
func TestDaemonScheduler_Lease_HydratesFullQuest(t *testing.T) {
	t.Parallel()
	h := newSchedulerTestHarness(t)
	projID, relID := h.seedRelease("hydrate")
	task, err := h.taskSvc.Create(context.Background(), model.CreateTask{
		ProjectID:          projID,
		ReleaseID:          relID,
		Title:              "hydrate me",
		AcceptanceCriteria: "must hydrate fully",
		Priority:           "high",
		Status:             string(model.TaskStatusTodo),
	}, activeReleaseFixtureApproval("in_progress"))
	if err != nil {
		t.Fatalf("create task: %v", err)
	}

	lease := decodeLease(t, h.Call("scheduler_lease", daemonproto.SchedulerLeaseParams{Version: 1, Window: daemonproto.FrontierWindow{IDs: []string{relID}}}))
	payload := decodePayload(t, lease.Item)
	if payload.Quest == nil {
		t.Fatal("quest nil")
	}
	if payload.Quest.Task.Title != "hydrate me" {
		t.Fatalf("hydrated title = %q, want %q", payload.Quest.Task.Title, "hydrate me")
	}
	if got := payload.Quest.Context.Extra[runtimeexecutor.WeftLocalAcceptanceCriteriaKey]; got != "must hydrate fully" {
		t.Fatalf("hydrated criteria extra = %v, want %q", got, "must hydrate fully")
	}
	if payload.TaskID != task.ID || payload.ScopeID != relID {
		t.Fatalf("payload task/scope = %s/%s, want %s/%s", payload.TaskID, payload.ScopeID, task.ID, relID)
	}
}

func containsID(ids []string, want string) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

func schedulerWirePtr[T any](v T) *T { return &v }
func schedulerWireFail(t *testing.T, w daemonproto.SchedulerWorkLease, reason string) daemonproto.SchedulerFailParams {
	t.Helper()
	d, e := daemonproto.SchedulerLifecycleCommandDigest(w.Acquisition, daemonproto.SchedulerLifecycleCommand{Kind: "fail", Reason: &reason})
	if e != nil {
		t.Fatal(e)
	}
	return daemonproto.SchedulerFailParams{Version: 1, Acquisition: w.Acquisition, Reason: reason, EffectID: "fail-" + w.Acquisition.AcquisitionID, CommandDigest: d}
}
