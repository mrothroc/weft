# Remote Runner Protocol Specification

**Version**: 1.0
**Status**: Draft

## Overview

The Remote Runner Protocol defines the contract between weft core's RunnerRuntime and TaskSource implementations. It enables distributed task execution across remote workers while maintaining gate verification guarantees.

## Transport

Messages are exchanged over the TaskSource plugin interface. Remote orchestrator plugins translate between this interface and their transport (HTTP polling, gRPC streaming, WebSocket, etc.).

## Message Types

### Worker Registration

**`Register(identity WorkerIdentity)`**

Sent by the worker on startup. Declares capabilities to the task coordinator.

```go
type WorkerIdentity struct {
    WorkerID     string            // unique worker identifier
    Engines      []string          // engine names this worker can run; the host's runnable set is internal/executor.BuiltinAdapterNames
    Labels       map[string]string // capability labels for routing (e.g., "gpu": "true")
    MaxParallel  int               // max concurrent task leases (default: 1)
    Version      string            // protocol version ("1.0")
}
```

**Response**: `RegisterResponse{WorkerID, HeartbeatInterval, Accepted}`

### Heartbeat

**`Heartbeat()`**

Sent periodically by the worker (interval from RegisterResponse). Missing heartbeats trigger lease revocation after `HeartbeatTimeout` (default: 3 × HeartbeatInterval).

**Response**: `HeartbeatResponse{OK, ServerTime}`

### Task Lease

**`LeaseTask() (*TaskLease, error)`**

Worker polls for available tasks. Returns nil if no tasks are available (worker should backoff and retry). The lease is exclusive — only one worker holds it.

```go
type TaskLease struct {
    LeaseToken   string          // opaque token for subsequent operations
    TaskID       string          // the task being leased
    TaskSpec     json.RawMessage // task description, AC, constraints
    Contract     TaskContract    // execution contract (timeouts, budgets)
    LeaseTimeout time.Duration   // max time before lease auto-revokes
}

type TaskContract struct {
    ExecutionTimeout time.Duration // max time for engine execution
    RevisionBudget   int          // max gate rejection retries (default: 2)
    GateNames        []string     // gates to run after execution
    WorkspaceMode    string       // "container", "worktree", "tmpdir"
    RepoURL          string       // git repo to clone for workspace
    Branch           string       // branch to check out
}
```

**Error codes**:
- `NO_TASKS_AVAILABLE` — backoff and retry
- `WORKER_NOT_REGISTERED` — re-register
- `WORKER_UNHEALTHY` — heartbeat missed, re-register

### Task Acknowledgement

**`AckTask(leaseToken string)`**

Worker confirms it has received and will begin processing the task. Must be sent within `AckTimeout` (default: 30s) of LeaseTask or the lease is revoked.

**Error codes**:
- `LEASE_EXPIRED` — lease was revoked, do not proceed
- `LEASE_NOT_FOUND` — invalid token

### Progress Reporting

**`Progress(leaseToken string, percentage int, message string)`**

Worker reports execution progress. Must be sent at least every `ProgressInterval` (default: 60s) or the lease is considered stale.

**Error codes**:
- `LEASE_EXPIRED` — stop execution, cleanup workspace

### Task Completion

**`Complete(leaseToken string, result RunResult)`**

Worker reports successful task completion with gate results.

The canonical types are [`executor.RunResult`](../../core/executor/runtime.go),
[`CompletionSummary`](../../core/executor/completion_summary.go), and
[`ExecutionMetrics`](../../core/executor/runtime_metrics.go). Completion metadata
uses optional counts: absent means unknown, while a present zero is measured.

RunnerRuntime retains its aggregate verdict-round counts, revision count and
verdict disposition. Workflow completion instead reports acknowledged audit rows
and additional engine executions caused by gate rejection, scoped to the current
invocation, without populating legacy metrics or inventing a disposition.
Checkpoint-resume completion omits unavailable counts. The local text and lifetime
history comparison rules are documented in
[completion summaries](../../docs/architecture/daemon-stdio-protocol.md#completion-summaries).


### Task Failure

**`Fail(leaseToken string, err error)`**

Worker reports unrecoverable failure. The task coordinator decides whether to reassign or escalate to human.

**Reasons reported in failure**: the reason string is prefixed by one of the
constants defined in code, which is the authority (a list copied here drifted):
the `EscalationReason*` constants in
[core/executor/runtime_escalation.go](../../core/executor/runtime_escalation.go)
and `ExecutionTimeoutReason` in
[core/executor/execution_timeout.go](../../core/executor/execution_timeout.go).

## Timeout Semantics

| Parameter | Default | Description |
|-----------|---------|-------------|
| HeartbeatInterval | 30s | How often workers send heartbeats |
| HeartbeatTimeout | 90s | Missing heartbeats before worker is marked unhealthy |
| AckTimeout | 30s | Time to acknowledge a leased task |
| ProgressInterval | 60s | Maximum gap between progress reports |
| LeaseTimeout | 30m | Maximum total lease duration |
| ExecutionTimeout | 15m | Maximum engine execution time per attempt |

## Retry Behavior

- **Worker registration**: Retry with exponential backoff (1s, 2s, 4s, max 30s)
- **Heartbeat failure**: Re-register immediately
- **Lease polling**: Backoff on NO_TASKS_AVAILABLE (1s, 2s, 4s, max 30s)
- **Progress/Complete/Fail and gate-evaluation audit**: a failed report never "logs and continues". A refused or unacknowledged progress report ends the run (`ProgressReportError`); an unconfirmed terminal report returns `TerminalReportError` and is not re-sent; an undeliverable gate-evaluation record returns `GateEvaluationRecoveryError`. The last two preserve the workspace for recovery. The authoritative contract is [executor-run-outcomes.md § Run outcomes and refused terminal reports](../../docs/architecture/executor-run-outcomes.md#run-outcomes-and-refused-terminal-reports).

## Error Codes

| Code | HTTP Equiv | Retryable | Description |
|------|-----------|-----------|-------------|
| NO_TASKS_AVAILABLE | 204 | Yes (backoff) | No tasks in queue |
| WORKER_NOT_REGISTERED | 401 | No (re-register) | Worker identity unknown |
| WORKER_UNHEALTHY | 503 | No (re-register) | Heartbeat timeout exceeded |
| LEASE_EXPIRED | 410 | No (stop work) | Lease was revoked |
| LEASE_NOT_FOUND | 404 | No | Invalid lease token |
| INTERNAL_ERROR | 500 | Yes | Coordinator internal error |

## Versioning

The protocol version is declared in `WorkerIdentity.Version`. The task coordinator must reject workers with incompatible versions. Version negotiation follows semver:
- **Patch** (1.0.x): backward compatible, no rejection
- **Minor** (1.x.0): new optional fields, old workers still work
- **Major** (x.0.0): breaking changes, old workers rejected

## Security Considerations

- Lease tokens are opaque, unguessable, and single-use
- Workers must not persist credentials to disk
- The task coordinator should validate that Complete/Fail comes from the worker that holds the lease
- Egress violations detected by the workspace provisioner trigger immediate Fail
