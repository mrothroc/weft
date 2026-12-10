# Local Worker Queue Separation

> Publication note (2026-11): product names and internal work-item identifiers are redacted; the record is otherwise unchanged. Originals: the archived repository.

**Date:** 2026-04-07
**Status:** Proposed
**KB Decision:** 44fb0c84 — "Local worker queue in core — workers work without hosted provider plugin"


> As-built update: This historical design’s daemon.go → RuntimeDispatcher → RunnerRuntime description is superseded. The scheduler now transfers public frontier grants to dispatch.Service pool admissions, and workers execute them; there is no separate local scheduler execution topology.

## Objective

Split the monolithic `C2Backend` interface into three focused interfaces so workers function locally with a SQLite task queue and no hosted provider plugin dependency. Cloud C2 becomes an optional upgrade the plugin provides.

## Problem

Workers appear to be a core feature but require the hosted provider plugin's C2 service to function. The `C2Backend` interface bundles three unrelated concerns — lifecycle management (register/heartbeat), task acquisition (lease), and execution reporting (progress/complete/fail/escalate) — into a single transport-shaped interface. This creates a false dependency: the execution engine, workflow runner, provisioner, and gates are all in core, but workers can't run without a cloud endpoint.

Meanwhile, `daemon action=enqueue` also requires the hosted provider plugin's `TaskEnqueuer`. There is no local path to queue a task for worker execution.

## Current Architecture

```
C2Backend (core/worker/backend.go)
  ├── Register / Heartbeat / Close    ← lifecycle (cloud-only concern)
  ├── LeaseTask                       ← task acquisition
  └── TaskSource (embedded)           ← execution reporting
        ├── AckTask
        ├── Progress
        ├── Complete
        ├── Fail
        └── Escalate
```

`WorkerLoop` takes a single `C2Backend` and uses all three concern groups. `RunnerRuntime` and `WorkflowRunner` only use `TaskSource` for reporting — they never touch lifecycle or leasing. The seam already exists in code; it just isn't expressed in the type system.

Two separate execution paths exist:
1. **Local daemon** (`internal/daemon/daemon.go`): DAG frontier computation, dispatches via `RuntimeDispatcher` → `RunnerRuntime`. No queue, no worker loop.
2. **Worker loop** (`internal/daemon/worker/loop.go`): Polls `C2Backend.LeaseTask()`, executes via `RunnerRuntime`. Requires hosted provider plugin.

Both converge at `RunnerRuntime.Run()` — the execution engine is already shared.

## Design

### New Interfaces

Delete `C2Backend` and `C2BackendFactory` from `core/worker/backend.go`. Replace with three interfaces:

```go
// TaskLeaser acquires work items from a queue.
// Local implementation: SQLite poll.
// Cloud implementation: C2 HTTP lease.
type TaskLeaser interface {
    // LeaseTask returns the next available task.
    // Returns executor.ErrNoTasks when the queue is empty.
    LeaseTask(ctx context.Context) (*executor.TaskLease, error)
}

// WorkerLifecycle manages worker registration and liveness with a remote
// coordinator. Nil for local workers.
type WorkerLifecycle interface {
    Register(ctx context.Context, identity executor.WorkerIdentity) (executor.RegisterResponse, error)
    Heartbeat(ctx context.Context) (executor.HeartbeatResponse, error)
    Close() error
}
```

`executor.TaskSource` (Ack, Progress, Complete, Fail, Escalate) is unchanged. It remains the reporting contract consumed by `RunnerRuntime` and `WorkflowRunner`.

`executor.OutputReporter` and `executor.GateEvaluationRecorder` (both optional, via type assertion) remain on the cloud reporter implementation only. `RunnerRuntime` checks `if reporter, ok := source.(OutputReporter)` and `WorkflowRunner` checks `if recorder, ok := backend.(GateEvaluationRecorder)`. Both have nil-safe fallbacks. The cloud reporter must implement both; the local reporter implements neither.

### Hosted Provider Plugin Factory

The hosted provider plugin registers capability `worker:c2` with a factory that returns all three:

```go
// C2Factory creates the three worker dependencies from configuration.
// Registered by the hosted provider plugin as capability "worker:c2".
type C2Factory func(cfg BackendConfig) (TaskLeaser, executor.TaskSource, WorkerLifecycle, error)
```

`BackendConfig` stays as-is (APIURL, TokenFunc, TenantID, PollInterval, BackoffMax).

The existing `httpC2Backend` in `internal/cli/daemon_worker_c2.go` is refactored into three adapters (or one struct implementing all three separately-injected interfaces — implementation choice, not architectural).

### WorkerLoop Refactor

New constructor signature:

```go
func NewWorkerLoop(
    leaser      TaskLeaser,
    reporter    executor.TaskSource,
    lifecycle   WorkerLifecycle,          // nil = local mode
    engineFactory EngineFactory,
    provisioner executor.Provisioner,
    gateRunner  executor.GateRunnerIface,
    identity    executor.WorkerIdentity,
    maxParallel int,
    pollInterval time.Duration,
    backoffMax   time.Duration,
) *WorkerLoop
```

Changes to `Run()`:
- If `lifecycle != nil`: register, start heartbeat loop, handle re-registration, close on shutdown (current cloud behavior preserved exactly).
- If `lifecycle == nil`: skip registration and heartbeat, go straight to poll loop.
- Poll loop is unchanged: acquire semaphore, call `leaser.LeaseTask()`, backoff on `ErrNoTasks`, launch `runTask` goroutine.
- `WorkflowRunner` receives `reporter` instead of `backend`.
- `runTask` passes `reporter` to `RunnerRuntime`.
- Shutdown ordering preserved: drain tasks, cancel heartbeat (if any), close lifecycle (if any).
- **`WorkerLoop` is the sole owner of lifecycle shutdown.** The CLI must not also defer `Close()` — currently both the CLI (`internal/cli/daemon.go:272`) and `WorkerLoop.Run()` call `Close()`, which is harmless today (no-op) but would double-close real resources after the split.

### SQLite Task Queue

New table, schema version 22:

```sql
CREATE TABLE task_queue (
    id                TEXT PRIMARY KEY,
    task_id           TEXT NOT NULL,
    task_spec         BLOB NOT NULL,
    status            TEXT NOT NULL DEFAULT 'pending',
    priority          INTEGER NOT NULL DEFAULT 0,
    leased_at         DATETIME,
    leased_by         TEXT,
    lease_expires_at  DATETIME,
    created_at        DATETIME NOT NULL DEFAULT (datetime('now')),

    CHECK (status IN ('pending', 'leased', 'completed', 'failed'))
);

CREATE INDEX idx_task_queue_status ON task_queue(status, priority DESC, created_at);
CREATE INDEX idx_task_queue_lease_expiry ON task_queue(status, lease_expires_at);
```

**`SQLiteTaskLeaser`** implements `TaskLeaser`:

```go
type SQLiteTaskLeaser struct {
    db       *sql.DB
    workerID string
}
```

- `LeaseTask`: atomic `UPDATE ... WHERE id = (SELECT id FROM task_queue WHERE (status='pending' OR (status='leased' AND lease_expires_at < datetime('now'))) ORDER BY priority DESC, created_at LIMIT 1) RETURNING *`. Sets `lease_expires_at = datetime('now', '+5 minutes')`. Returns `executor.ErrNoTasks` on zero rows. Safe under `MaxOpenConns(1)`.
- **Lease token = task ID** (not queue row ID). The existing `LocalTaskSource` assumes `leaseToken == taskID` in every method (Progress, Complete, Fail, Escalate, claim release). Changing this would require a translation layer across all methods. Instead, `SQLiteTaskLeaser` tracks the queue row ID internally for status updates and returns `taskID` as the lease token.
- **Abandoned lease recovery**: the `LeaseTask` query also reclaims rows where `status='leased' AND lease_expires_at < datetime('now')`. No separate sweeper needed. Default lease duration: 5 minutes (configurable). Workers refresh the lease via periodic progress reports that update `lease_expires_at`.

**Local reporter**: Existing `LocalTaskSource` in `scheduler/task_source_adapter.go` is reused as-is for Ack/Progress/Complete/Fail/Escalate (all use `leaseToken` as `taskID`, which is correct since the leaser returns `taskID` as the token). A separate `QueueStatusUpdater` hook is called by `SQLiteTaskLeaser` on terminal states to mark queue rows as completed/failed. This keeps `LocalTaskSource` unchanged and avoids coupling it to queue internals.

### Local Enqueue Path

`daemon action=enqueue` currently requires `TaskEnqueuer` (cloud only). Change:

- New `LocalEnqueuer` implementing `TaskEnqueuer`:
  - `SubmitTask` receives an already-hydrated `EnqueueRequest` (hydration happens in `handleEnqueue` before calling `SubmitTask`, same as cloud path).
  - Inserts into `task_queue` table with the serialized task spec.
  - Validates executor availability against local `ExecutorRegistry` (not C2 worker list).
- Selection logic in `handleEnqueue`:
  - If cloud `TaskEnqueuer` is available (plugin installed) and `target=cloud` → use cloud enqueuer.
  - Otherwise → use `LocalEnqueuer`.
- Worker validation for local: check `ExecutorRegistry.RegisteredNames()` instead of querying C2 workers.

This means `daemon action=enqueue` works with zero plugins installed.

### Local Daemon Scheduler — No Change

The scheduler path (`daemon.go` → `RuntimeDispatcher` → `RunnerRuntime`) is unaffected. It computes frontiers from the DAG and dispatches directly — it does not use the worker loop or the task queue. These are two different task-sourcing strategies:

- **Scheduler**: "What should run based on the dependency graph" (declarative).
- **Enqueue → worker**: "Run this specific task now" (imperative).

Both converge at `RunnerRuntime.Run()`.

### What Gets Deleted

| Item | Location | Replacement |
|------|----------|-------------|
| `C2Backend` interface | `core/worker/backend.go` | `TaskLeaser` + `executor.TaskSource` + `WorkerLifecycle` |
| `C2BackendFactory` | `core/worker/backend.go` | `C2Factory` |
| `C2TaskSource` interface | `core/executor/tasksource.go` | Already covered by `TaskSource` — verify usage and remove if redundant |
| Re-export aliases | `internal/daemon/worker/backend.go` | Updated to new types |
| Re-export aliases | Public worker alias package | Updated to new types |
| `C2TaskSource` tests | `core/executor/tasksource_test.go` | Updated or removed |

### What Gets Added

| Item | Location | Purpose |
|------|----------|---------|
| `TaskLeaser` interface | `core/worker/backend.go` | Task acquisition abstraction |
| `WorkerLifecycle` interface | `core/worker/backend.go` | Cloud-only registration/heartbeat |
| `C2Factory` type | `core/worker/backend.go` | Hosted provider plugin factory signature |
| `task_queue` table | `internal/storage/sqlite/schema.go` | Local persistent task queue |
| `SQLiteTaskLeaser` | `internal/storage/sqlite/queue.go` | Local `TaskLeaser` implementation |
| `LocalEnqueuer` | `internal/mcp/daemon_enqueue.go` | Local `TaskEnqueuer` implementation |
| Queue status updates | `internal/daemon/scheduler/task_source_adapter.go` | Mark queue rows on complete/fail |

## Phases

### Phase 1: Extract the Boundary

Refactor `WorkerLoop` to accept `{TaskLeaser, executor.TaskSource, WorkerLifecycle}` instead of `C2Backend`. Update all re-export aliases (`internal/daemon/worker/backend.go` and the public worker alias package), `C2TaskSource` test fixtures, CLI wiring (`internal/cli/daemon.go`), and app wiring (`internal/app/app.go`). Fix shutdown ownership: remove CLI's deferred `Close()` so `WorkerLoop` is the sole lifecycle owner.

**Validation**: All existing worker loop tests pass. `go build ./...` compiles cleanly. Cloud worker mode functions identically.

### Phase 2: Refactor Cloud Backend

Split `httpC2Backend` into adapters satisfying the three interfaces. Update `C2Factory` registration. Update CLI daemon wiring in `internal/cli/daemon.go`.

**Validation**: Parity tests covering register/heartbeat errors, `ErrNoTasks` backoff, ack/progress/complete/fail/escalate, `ReportOutput` flush, lease cleanup, and shutdown ordering.

### Phase 3: Add Local SQLite Queue

Implement `task_queue` table, `SQLiteTaskLeaser`, and `LocalEnqueuer`. Wire local worker mode in CLI daemon: if no hosted provider plugin, use SQLite leaser + `LocalTaskSource` + nil lifecycle.

**Validation**: E2E test: enqueue locally, worker leases from SQLite, runs through `RunnerRuntime`, completes/fails correctly. No duplicate leasing under contention.

### Phase 4: Optimize Delivery (deferred)

Only after Phase 3 is proven correct, consider replacing polling with push/wakeup for local mode (e.g., channel signal on enqueue). Not in scope for this spec.

## Gotchas

1. **AckTask belongs in reporting, not acquisition.** It's part of the execution contract (`TaskSource`), not the leasing protocol. Don't move it to `TaskLeaser`.

2. **Semaphore-before-lease must be preserved.** The current worker loop acquires a semaphore slot *before* calling `LeaseTask`. This prevents holding leases you can't execute immediately. Don't change this ordering.

3. **Heartbeat runs on a detached context during drain.** The lifecycle refactor must preserve shutdown ordering: drain tasks first, then stop heartbeat, then close lifecycle. Current code creates a separate `hbCtx` for this — keep that pattern.

4. **Optional reporter interfaces via type assertion.** `RunnerRuntime` checks `if reporter, ok := source.(OutputReporter)` for output flushing. `WorkflowRunner` checks `if recorder, ok := backend.(GateEvaluationRecorder)` for gate evaluation recording. Cloud reporter must implement both; local reporter implements neither. Both callers have nil-safe fallbacks. Preserve these assertions in the refactor.

5. **SQLite claim semantics.** Claim happens at lease time (the `UPDATE` that sets `status='leased'`), not at report time. This matches the cloud model where lease acquisition = claim. The `LocalTaskSource.Complete` additionally marks the queue row as completed.

6. **Queue row ID vs task ID.** A task can be re-queued (e.g., after escalation resolution). The queue row ID is the lease token; the task ID is embedded in the spec. This allows multiple queue entries for the same task without conflict.

7. **`C2TaskSource` in `core/executor/tasksource.go`.** Verify whether anything uses this interface directly. If it's only consumed through `C2Backend`, it can be deleted. If other code imports it, keep it as a convenience composition of the new interfaces.
