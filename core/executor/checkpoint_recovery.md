# Inspecting retained checkpoint evidence

A refused terminal report returns `TerminalReportError` from `RunnerRuntime.Run`
or `worker.WorkflowRunner.RunWorkflow`. It names complete, fail or escalate and
wraps the reporter's original cause. Core does not classify transport status codes.
A refusal means acceptance was not confirmed, including uncertain delivery.

WorkerLoop logs the refusal at ERROR, increments its refusal counter and continues
polling unless the optional embedder hook returns an error. It submits no secondary
report and keeps any valid checkpoint and available workspace. The hook is an
observation/stop decision API, not a reporting or checkpoint-deletion API. See
[the outcome contract](../../docs/architecture/executor-run-outcomes.md#run-outcomes-and-refused-terminal-reports).

## Operator SDK recipe

Use the **same CheckpointStore configured by the embedder**, with authorized read
access. The two existing SDK methods enumerate and load retained evidence. No new
command, schema or store contract is required. An embedder running one task per
process without a checkpoint store has no stored recovery record; existing
checkpoint writes are best-effort, so even a configured worker may have no row.

The following function accepts the operator's context, store and a protected
output writer. It emits selected inspection fields, never the lease token. Errors
from either reader stop the operation; inability to read is not successful recovery.
Gate evidence and workspace locations can be sensitive: keep the output restricted
to authorized operators.

```go
func inspectCheckpoints(ctx context.Context, store executor.CheckpointStore, out io.Writer) error {
    rows, err := store.ListCheckpoints(ctx)
    if err != nil {
        return fmt.Errorf("list recovery checkpoints: %w", err)
    }
    encoder := json.NewEncoder(out)
    for _, row := range rows {
        cp, err := store.LoadCheckpoint(ctx, row.TaskID)
        if err != nil {
            return fmt.Errorf("load checkpoint %q: %w", row.TaskID, err)
        }
        if cp == nil {
            return fmt.Errorf("load checkpoint %q returned no record", row.TaskID)
        }
        if !time.Now().Before(cp.ExpiresAt) {
            continue // outside the retained recovery window
        }
        // Explicit selection prevents accidental disclosure of the lease token.
        view := struct {
            TaskID        string            `json:"task_id"`
            WorkspacePath string            `json:"workspace_path"`
            WorkspaceURI  string            `json:"workspace_uri,omitempty"`
            PassedGates   []gate.GateResult  `json:"passed_gates"`
            StageOutput   json.RawMessage   `json:"stage_output"`
            ExpiresAt     time.Time         `json:"expires_at"`
        }{cp.TaskID, cp.WorkspacePath, cp.WorkspaceURI, cp.PassedGates, cp.StageOutput, cp.ExpiresAt}
        if err := encoder.Encode(view); err != nil {
            return fmt.Errorf("write recovery evidence: %w", err)
        }
    }
    return nil
}
```

Imports are `context`, `encoding/json`, `fmt`, `io`, `time`,
`wefthq.dev/weft/core/executor` and `wefthq.dev/weft/core/gate`.

Correlate TaskID with the refusal log or typed error. **GateCheckpoint records no
report kind or retention reason.** It records a gate stage, possibly before later
execution or credential checks, not proof that the entire run can be completed.
Inspect or copy the available workspace and gate evidence to operator-owned
storage. If the local path is unavailable, only use a workspace URI through an
embedder-authorized rehydrator; a URI does not guarantee the data remains available.
The daemon continues polling during inspection. Coordinate a pause through the
embedder if a stable copy is needed, and coordinate any new dispatch for the same
TaskID: its next checkpoint write may replace the retained row.

This recipe inspects/recovers workspace and evidence only. It never calls Ack,
Complete, Fail, Escalate or SaveCheckpoint. A checkpoint is not authorization to
report for another worker. Only the lease holder or its verified owner may complete
or fail that lease; never substitute a new token into saved evidence.

## Retention and later startup

BuildGateCheckpoint sets ExpiresAt from creation using `checkpointTTL`
(`checkpoint_shared.go`), unchanged by a refusal. The actual operator window ends
at saved ExpiresAt and may be shorter than that TTL after refusal. Reader access within that window is tested; no extension,
indefinite retention or operator response-time guarantee is provided. Exporting a
copy is an operator action, separate from checkpoint retention.

Startup resume may retry a still-valid checkpoint using its saved token on a later
boot; there is no durable marker distinguishing report refusal from a crash.
Another refusal retains the valid row, logs/counts it and invokes the hook, then
continues to other checkpoints/polling unless the hook requests stop. This does not
repair a vanished lease. Automatic recovery under a new lease, a versioned recovery
record and store/schema changes remain outside this implementation.

Startup first binds a row's saved acquisition. A row without a complete acquisition
identity (task, lease token, generation, execution ID), or whose grant cannot be
resolved, is neither reported nor deleted: it is retained and startup stops on the
run admission refusal. A bound row that holds a `HUMAN_BLOCKED` gate invocation for
its run is escalated before anything else and is retained whether or not that
escalation is accepted: it is what the human resolves against, and it holds the
identity that prevents redispatch. A retained blocked row whose grant no longer
resolves is left in place on later startups without stopping them, and logged at
ERROR with its task, run, invocation and gate. Its grant may have ended by expiry
before any escalation was delivered; the block held on queue authority is what
guarantees a human sees it. A coordinator that lists only the acquisitions a worker
currently holds never returns such a row, so this is mainly reached with a local
store. Remove it as an operator once the block is resolved (a worker's lease-bound
delete is refused). A bound expired or corrupted row is escalated and pruned only after the
escalation is accepted; a refused escalation retains it. Successful pruning increments the dedicated
`checkpoint_prune_expired_total` or `checkpoint_prune_corrupt_total` counter.
Ordinary post-report deletes use `checkpoint_delete_total`. Failed deletion is
logged and increments none of these removal counters. Core cannot remove corrupt
records that the adapter cannot enumerate or that lack an addressable task ID;
those require store-owner intervention. Idempotent deletion counts a successful
addressed operation, not a verified affected-row count.

Under an identity-verifying store, a resumed checkpoint with no recorded
invocation state for its run is escalated with
`GATE_INVOCATION_STATE_UNRECOVERABLE` and cleared after the escalation is
accepted. The state cannot be derived from the checkpoint. The operator must
redispatch the task, starting a new run with a fresh identity.

Checkpoint deletion after accepted reporting is best-effort. A failed deletion can
leave a row that startup retries; this interface does not promise exactly-once
reporting. A refused or unavailable synchronous progress acknowledgment stops
execution and attempts one ordinary Fail. An accepted Fail permits checkpoint
removal and normal failure cleanup. An unconfirmed Fail returns
`TerminalReportError` wrapping the distinct `ProgressReportError`; preserve the
checkpoint/workspace and issue no secondary report. Its recovery window and
operator-only recovery procedure are the same as for other terminal refusals.
