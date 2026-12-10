# Task mutation in weft-local

Every change to a task row in the bundled plugin goes through
`plugins/weft-local/internal/service` (`TaskService`). This document is the
contract for that path: what a caller asks for, where the version check happens,
and what is atomic.

## One request type per operation

Callers express a mutation as an operation-specific command, not as a list of
generic options. The commands live in `task_commands.go`:

| Command | Service entry point | Intent |
|---|---|---|
| `TaskDataUpdate` | `UpdateData` | data fields only |
| `TaskTransitionCommand` | `TransitionTask` | a policy-checked status change |
| `TaskClearClaimCommand` | `TransitionTaskAndClearClaim` | a status change that also clears the claimant |
| `TaskLifecycleCommand` | `ApplyTaskLifecycle` | a lifecycle write with explicit field effects |
| `TaskClaimClearIntent` | `BlockTask`, `FailTask`, `EscalateTask` | the claim-clearing terminal-ish transitions |
| `TaskPauseCommand`, `TaskPauseEscalationCommand` | `PauseTask`, `PauseTaskWithEscalation` | pause, optionally recording a pending escalation |
| `TaskUpdateCommand` | `UpdateAndTransition` | data and status in one request (below) |

Each field's meaning is documented on the field. A few carry decisions that are
easy to get wrong:

- **`ExpectedUpdatedAt`** is the single version token. `nil` binds the write to
  the snapshot the service itself loaded. There is no second token: the earlier
  option API allowed one on the patch and one on the options, and its
  "which one wins" behaviour was retired with it.
- **`Force`** bypasses transition *policy* only. Valid statuses and storage
  invariants still apply.
- **`ChangedBy`** is the audit actor; empty means the system actor. Set it
  wherever an identity is known: status history shows exactly what you pass.
- **`DesignClear`** authorizes an audited `needs_design -> todo` clear. It is not
  a design approval and not the claim-time authorship waiver.
- **Omitted versus null** follows the existing boundary of each caller (handler
  string fields treat JSON `null` as omitted; the entity service treats a string
  `null` as "clear"). The refactor that introduced the commands pinned these
  boundaries with characterization tests rather than normalizing them.

## One private mutation path and its compare-and-swap

All the entry points above except `UpdateAndTransition`'s combined case funnel
into one private function, `mutateTask` (`task_mutation.go`). It loads the
snapshot, applies the policy check, builds the patch, and writes with a
compare-and-swap on `updated_at`:

- a token that does not match the snapshot at entry returns `ErrConflict`
  without writing;
- an intervening write between the snapshot and the storage write also returns
  `ErrConflict`, because storage refuses the stale `updated_at`;
- `Force` does not bypass the compare-and-swap.

The behaviour is pinned per entry point by `TestB4TaskMutationConflict`
(stale at entry, intervening write, fresh positive control, and the forced
variant). There is no name-based guard any more: the type system removes the
ways to pass a version twice, and the conflict table proves each entry point
checks it.

Deliberate exceptions, each for a stated reason: `Create` has no prior row;
`Delete` is unversioned; append-only writers (progress, gate evaluations,
progress failures) never rewrite the row; bulk updates are a separate
lifecycle port; the timed-out-claim reclaimer deliberately skips a row that
changed underneath it (it treats `ErrConflict` as "someone else got there").

The shared claim and completion pipeline (`internal/sharedtasks`) is **not** routed
through `mutateTask`. It writes through the storage ports directly and keeps its
own owner, because the ADR 0001 authorship check lives in the shared handler.

## Bound preconditions on lifecycle writes

- `ApplyTaskLifecycle` checks the non-forced status edge after validating its
  legality. Field-only updates and unchanged statuses have no edge to check.
  The command has characterization and concurrency coverage and currently has
  no production callers.
- `BatchUpdate` checks each changing row's bound preconditions during
  validation, before applying any row. A combined release and status update
  evaluates the requested release. Data-only and same-status rows have no
  edge. `Force` skips the transition policy. The storage writer still enforces
  its lifecycle invariants.
- `Complete` and `CompleteTo` select the success terminal through the shared
  completion pipeline. The plugin evaluates bindings from that same definition
  against the owned task snapshot before the lifecycle write. An edge with
  bindings requires an evaluator. An authorized retry of an existing terminal
  receipt acknowledges the settled write without evaluating it again.

The bootstrap and daemon services wire the registry and its transaction-bound
evaluators. A mutation in an already admitted transaction uses its storage
ports for policy reads. The shared claim handler continues to own the separate
[claim-time authorship policy](design-authorship-continuity.md).

## Data and status together are all-or-nothing

`tasks update` with both data fields and a status change calls
`UpdateAndTransition` once. The service:

1. opens one storage transaction (or joins an ambient one, whose owner must
   propagate any error);
2. evaluates transition policy **inside** that transaction, through a policy
   evaluator built over the transaction's store (wired in `bootstrap.go` with
   `WithUpdateAndTransitionPolicyFactory`);
3. applies the data patch and the lifecycle change in one compare-and-swap write
   (`UpdateTaskDataAndLifecycle`, an optional storage port implemented on the
   SQLite transaction store only);
4. writes the status-history row inside the same transaction.

A refused transition or a failed history write therefore leaves **neither**
change. A storage backend without the port refuses the combined request rather
than degrading to two writes.

Why the policy runs inside the transaction: the SQLite store holds a single
connection (`MaxOpenConns(1)`, deliberately). An evaluator built over the root
store, called while the transaction holds that connection, blocks. A test with a
bounded deadline fails if the root evaluator is ever wired back in.

Audit strictness follows the request shape: a request carrying at least one
data field makes the history write required (a failure rolls back both); a
status-only request keeps the ordinary best-effort audit. One visible
consequence: a request with both an invalid foreign key and a refused
transition may now report the policy refusal first, because no speculative data
write happens any more.

## Changing this code

- Add a new mutation as a command plus an entry point that calls `mutateTask`;
  add its rows to the conflict table.
- Characterize before changing behaviour: the existing
  `TestB4Characterization*` and `TestB5Characterization*` tests are the pattern.
- The tool schema for `tasks update` is checked against the handler's decoded
  fields by `TestTaskUpdateSchemaMatchesHandlerParams`; change both together,
  then regenerate and restage the schemas.

## Release admission and completion evidence

The storage writer checks the effective release on claim and entry to work.
Completion requires a release-checked work transition after the latest claim.
It also validates current design approval when required and records its evidence
in the completion audit. That storage check covers design approval specifically.
The completion service evaluates the process definition's bound preconditions
before invoking the writer.
The task CAS and required status history share a transaction. The upgrade
records grandfathered work for eligible existing tasks until their next
claim. The SQL cutover deliberately includes custom initial statuses, and
their grandfather events grant no exemption without claim evidence.
Interchange restores tasks in their saved status and preserves any original
completion time. It writes no claim, release-check or grandfather evidence.
An imported active task needs a new claim and a checked work transition before
it can complete.

On claim or work entry, `claim_waiver_approved_by` and `claim_waiver_reason`
jointly authorize one action in a release outside `in_progress`. Status
history records the approver and reason under `approvals.claim_waiver`.
A claim starts a new claim epoch. Waiving that claim permits acquisition only.
A waived work transition supplies post-claim release-check evidence. For example,
a waived `todo → claimed` starts the epoch, an admitted `claimed → in_progress`
supplies the evidence, and `completed` can then use it.
On claim, `design_cleared_by` and `design_cleared_reason` authorize an
authorship handoff and retain the existing handoff reason in status history.
One claim may carry both pairs and records both when both are consumed.
