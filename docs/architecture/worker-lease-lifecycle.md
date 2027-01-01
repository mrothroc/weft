# Worker lease lifecycle

One narrative for a worker lease, from grant to cleanup: how authority is granted,
kept, lost and given back, what a terminal report must survive, how the completion
lock follows the lease, where a `persistent_project` lease runs, and what an
operator does on upgrade or recovery. Each section says why the rule exists,
usually because something broke without it.

Values (TTLs, budgets, floors, schema versions) are deliberately not copied here.
Each is named by the constant that owns it; read the value there.

Scope: the host engine is `core/worker` and `core/executor`; the provider described
is the bundled `weft-local` SQLite store. Other providers implement the same host
contract (the `worker_*` methods in [daemon-stdio-protocol.md](daemon-stdio-protocol.md))
with their own storage.

## Source map

| Concern | Owner |
|---|---|
| Lease reference, loss reasons, `LeaseLostError` | [`core/executor/lease.go`](../../core/executor/lease.go) |
| Run admission and grant identity | [`core/executor/run_admission.go`](../../core/executor/run_admission.go) |
| Durable admission identity | [`dispatch/admission.go`](../../internal/daemon/dispatch/admission.go), [`admissionstore/store.go`](../../internal/daemon/dispatch/admissionstore/store.go) |
| Acquisition attempt allocation | [`sqlite/queue_acquisition.go`](../../plugins/weft-local/internal/storage/sqlite/queue_acquisition.go) |
| Capture refusal and saved-grant resolution | [`core/worker/run_admission.go`](../../core/worker/run_admission.go), [`loop_resume.go`](../../core/worker/loop_resume.go) |
| Lease handle, loss, terminal preparation | [`core/worker/lease_loss.go`](../../core/worker/lease_loss.go), [`loop_lease_loss.go`](../../core/worker/loop_lease_loss.go) |
| Rolling renewal | [`core/worker/lease_renewal.go`](../../core/worker/lease_renewal.go), [`loop_renewal.go`](../../core/worker/loop_renewal.go) |
| Undelivered-outcome ledger | [`core/worker/terminal_ledger.go`](../../core/worker/terminal_ledger.go) |
| Drain budget | `TerminalDrainBudget` in [`core/executor/terminal_report.go`](../../core/executor/terminal_report.go) |
| Checkpoint save/delete helpers | [`core/executor/checkpoint_shared.go`](../../core/executor/checkpoint_shared.go) |
| Workspace contract builder | `ProvisionOptsFromLease` in [`core/executor/provision_opts.go`](../../core/executor/provision_opts.go) |
| Managed worktrees | [`core/executor/workspace_worktree_managed.go`](../../core/executor/workspace_worktree_managed.go), [`_record.go`](../../core/executor/workspace_worktree_record.go), [`_recovery.go`](../../core/executor/workspace_worktree_recovery.go), [`_source.go`](../../core/executor/workspace_worktree_source.go), [`_location.go`](../../core/executor/workspace_worktree_location.go), [`workspace_disposition.go`](../../core/executor/workspace_disposition.go) |
| Root admission rule | [`plugins/weft-local/internal/storage/lease_root.go`](../../plugins/weft-local/internal/storage/lease_root.go) |
| Liveness and authority predicates | [`sqlite/queue_authority.go`](../../plugins/weft-local/internal/storage/sqlite/queue_authority.go) |
| Generation advance | [`sqlite/queue_generation.go`](../../plugins/weft-local/internal/storage/sqlite/queue_generation.go) |
| Grant, renewal, decline | [`sqlite/queue.go`](../../plugins/weft-local/internal/storage/sqlite/queue.go), [`sqlite/queue_renewal.go`](../../plugins/weft-local/internal/storage/sqlite/queue_renewal.go) |
| Completion lock record and reclaim | [`sqlite/task_completion_lock.go`](../../plugins/weft-local/internal/storage/sqlite/task_completion_lock.go), [`pluginserver/bridge_daemon_lock.go`](../../plugins/weft-local/pluginserver/bridge_daemon_lock.go) |
| Startup and periodic worktree prune | [`pluginserver/bridge_daemon_worker_workspaces.go`](../../plugins/weft-local/pluginserver/bridge_daemon_worker_workspaces.go), [`sqlite/queue_worktree_prune.go`](../../plugins/weft-local/internal/storage/sqlite/queue_worktree_prune.go) |
| Worker capacity and workspace selection | [`internal/cli/daemon_worker_capacity.go`](../../internal/cli/daemon_worker_capacity.go), [`daemon_worker_workspace.go`](../../internal/cli/daemon_worker_workspace.go) |
| Runtime root | [`internal/worker/runtimepath/runtimepath.go`](../../internal/worker/runtimepath/runtimepath.go) |
| Registration binding | [`pluginserver/bridge_daemon_worker_binding.go`](../../plugins/weft-local/pluginserver/bridge_daemon_worker_binding.go) |

The schema version that introduced each column or table is in the `SchemaVersion`
const and the migration files beside
[`schema.go`](../../plugins/weft-local/internal/storage/sqlite/schema.go).

## Operator registration and persistent root pins

The remote operator command `worker register` owns the local relationship between
a saved credential, its persistent project-root pin and the default-worker pointer.
It is separate from the provider's immutable in-memory registration binding below.
A different existing pin refuses before local writes unless the operator explicitly
passes `--rebind-project-root`; success reports both roots. New registration binds
its root immediately rather than letting a later cwd choose it at first startup.

The existing pin owner publishes pending-registration intent before pin/credential
mutation. Every cooperating start reaching that check refuses on pending or corrupt
intent with a non-drift error, before any base selection or root-scoped derivation.
Save and pin/pointer finalisation must succeed before the intent is removed. Valid
same-target/scope explicit retry converges; refresh/revoke preserve the guard and
stop remains usable. This does not fence older/already-running workers or replace
provider lease authority. Marker format, lifecycle, operator recovery and credential
fallback boundaries are described in
[worker credential auth boundary](worker-credential-auth-boundary.md#registration-and-root-intent).

## Registration binding

Before any lease, `worker_register` gives the bundled plugin's worker bridge its
identity: the worker id, acquisition root and advertised engine inventory. The bridge builds one immutable
`workerBinding` for that registration (task service, leaser, reporter and
escalation writer, all for that id, root and inventory) and publishes it only once it is
complete. Every worker request captures the published binding at admission and
uses that same binding through commit, delivery and receipt; registration never
repoints a binding that a request is using.

- **Re-registering the same id, root and normalized engine set** is accepted and changes nothing.
- **A change of id, root or engine set while the current binding holds leases** is refused
  with `CONFLICT` and kind `worker_binding_held`, naming which dimension changed.
  Release the leases (drain), then register again.
- **A change while worker requests are in flight**, or when the registration's
  evidence went stale or its admission budget ran out before it could publish, is
  refused with `CONFLICT` and kind `worker_binding_busy`; retry. Publication takes
  the registration gate with `TryLock` inside a bounded admission budget and never
  waits behind requests, so a registration cannot starve heartbeats or renewals.
  An exhausted budget is always this refusal, at every preparation step: it is
  contention, never an unreadable store.
- **The worker retries a busy registration, the first one included.** The kind is
  the shared constant `daemonproto.ErrorKindWorkerBindingBusy`; the host backend
  maps it to `executor.ErrRegistrationBusy`, and `WorkerLoop.Run` waits a jittered
  poll interval and registers again until its context ends. Every other
  registration error ends the loop at once. Workers that start together register
  together, and the first registration used to return the provider's "retry" as
  a fatal error, so a worker under that contention never started.
- **A redispatch grant is never delivered to an unregistered worker.** The bridge
  boots with a placeholder identity; a lease of a redispatch-reserved task before
  `worker_register` is refused with `NOT_REGISTERED` and its grant is compensated
  with `DeclineLease` (see [§ 1](#1-grant)), consuming no attempt, budget or
  failure audit.

**Why.** Registration used to rebind the leaser in place. A request that had
already started could commit under one identity and report under another, and a
root change with leases outstanding left those leases owned by a binding nobody
held. One immutable binding per registration, captured per request, makes each
request's identity a single fact. The tests are the
`bridge_daemon_worker_binding_*_test.go` files beside the source.

## 1. Grant

A lease is a `task_queue` row in the `leased` state. The host holds an
`executor.LeaseRef` of two fields: `Token`, which for weft-local is the queue row's
id, and `Generation`, the row's integer `lease_generation`. Every grant advances the
generation through `leaseGenerationAdvance`, the one shared increment with its
exclusive headroom bound. The host treats both fields as opaque; only the provider
evaluates ownership. The token is a bearer value: never log it. Use
`worker.LeaseID` for a public fingerprint.

**Weft-local emitters carry `lease_id`, never the row id.** Because the
weft-local token is the queue row id, every outward surface names a row by
its task id and `worker.LeaseID` (`lease_id`): the reap refusal log, the
retained-worktree log and prune report (report version 2), the
`run_identity_required` refusal message and details, and the completion-lock
headroom error. `TestLeaseTokenNeverReachesAnEmitter` (plugins/weft-local)
refuses a log call, error or message constructor, or refusal `Details` entry in
weft-local or core that is handed the token, a field equal to it, or a key that
names it. `TestLeaseTokenAbsentFromOutwardSurfaces` checks the real paths byte
for byte. Two surfaces keep the value deliberately. The queue read API returns
`queue_id`: it is the authenticated local operator surface, and its row-data
error names the row for the same reason. Work-session metadata
`lease_queue_row_id` is private persisted state that authority, adoption and
recovery read; no handler serializes it outward. The worker-channel lease-loss
echo carries the reference because the host decodes it to fence the loss.
Redaction is the current increment (operator decision KB `4db9c7a0`);
separating a public row id from a per-grant secret token is the root-cause
alternative and needs an ADR 0020 amendment.

**Engine matching precedes acquisition.** The registered inventory is a copied,
sorted set of exact configured names, not adapter names or every capability the
host can resolve explicitly. Both pending and expired rows must match this set
through the same grant implementation. A read-only hint confers no authority;
selection is repeated after writer reservation inside the acquisition transaction.
Decode, task read and execution binding use that transaction's scoped store.

The canonical payload's `required_engine` remains the one stored representation.
Guarded JSON extraction narrows candidates with bound engine parameters; typed
payload validation checks the engine that will actually be delivered. Contradictory
duplicate keys are retained for typed diagnosis, then skipped on parser divergence
with reason `queue_engine_parser_divergence`, distinct from ordinary mismatch.
The diagnostic is bounded to once per leaser and contains no payload or bearer.

An empty registered set leases nothing and logs `worker_engines_empty` once per
leaser before any acquisition SQL. No compatible row uses the ordinary no-work
response and backoff. Empty or absent row engines remain invalid; omitted dispatch
engines must resolve before enqueue, never through a worker-side default.
Re-registration alone never clears an uncertain acquisition: its original captured
binding must resolve the exact outstanding grant before new acquisition can resume.
Inventory matching does not change renewal, decline or terminal authority.

**Why a generation and not just the token.** A row is re-leased with the same id, so
a token alone cannot tell the current holder from an earlier one. A delayed write
from a worker that already lost the row would pass a token-only check. The
generation is the fence. `ExecutionID` on the `LeaseBinding` is correlation for
logs and notifications; it is not a fence and cannot replace the generation.

**Run identity precedes the grant.** Dispatch mints an opaque run once per scoped
admission key, after validation and before submission. The daemon admission
journal preserves that identity across a host restart and rejects changed input
under the same key. A lookup is evidence of the prepared identity; it does not
authorize another submission or prove provider acceptance. The first submission
request stamps dispatch time once. That timestamp is neither engine start nor
checkpoint resume time.

**An attempt counts acquisitions, not fencing changes.** The provider allocates
the first attempt when an authenticated grant is bound. Refusal before grant
consumes none. Re-acquisition after lease loss keeps the run and dispatch time,
advances its attempt and binds a new generation. Renewal and reconnection of the
same grant keep the attempt. Completion-lock generation changes do not count as
acquisitions. Intentional redispatch creates a new run with its own first attempt
and an authoritative predecessor link. Task correlation, execution correlation,
checkpoint retry state and generation never supply either run entropy or an
acquisition counter.

**Capture requires resolved identity.** `captureExecution` validates the supplied
Run against the exact grant before publishing a handle. An unresolved or
mismatched Run produces `RunAdmissionError`, releases any local permit and, when
supported, declines only the provider's exact grant within a bounded deadline.
It starts no engine, gate, report, checkpoint write or workspace cleanup, and is
ineligible for fallback failure reporting. Successful capture freezes the Run in
the handle and lease context; renewal, execution and detached finalization carry
those facts unchanged. The type comments in `run_admission.go` own the field and
zero-value contract; callers must supply facts rather than synthesize them.

**Root admission has one owner.** `storage.LeaseRootAdmits` (Go) and
`LeaseRootAdmissionSQL` (SQL) in `lease_root.go` decide whether an acquisition's
project root admits a row or session: an unrooted acquisition admits any scope; a
rooted one admits its own scope or an unscoped row or session. Binding, close and
rebind of work sessions use the same rule as leasing. Reuse it; never copy the
predicate. It became one owner after the session-binding root check and the lease
root check disagreed, so a rooted worker could not bind sessions it had leased.

**Authority is evaluated inside the mutation.** `leaseLivenessPredicate` is the one
owner-agnostic definition of an active grant: the row id, `status='leased'`, the
exact generation, an expiry after now, and the root rule.
`leaseAuthorityPredicate` adds the registered owner (`leased_by`). Both are SQL
fragments for the `WHERE` clause of the write they guard. Never read them first
and write afterwards: the read-then-write gap is exactly where a successor takes
the row.

**Admission refuses before execution.** The worker does not start an engine unless
the provider serves renewal (`worker_renew`), the registered heartbeat interval is
positive, the captured lease reference is complete, a fresh acquisition advertises
a positive TTL, and the platform supports process-group cancellation, so that a
loss can stop the engine's whole process tree. A refused admission is compensated
with `DeclineLease`, which expires exactly that acquisition and writes no task
lifecycle field. An exact admission decline can record pre-entry evidence for
that acquisition. It preserves an existing hold and any launch evidence. A
provider resolving its own unpublished prepared response can record pre-entry
evidence after confirmed expiry. Ordinary saved-grant resolution leaves the
recovery state unchanged. A decline is compensation after the permit is released.

**Authority time follows writer serialization.** In weft-local,
`WithLeaseMutation`, `RenewLease` and `DeclineLease` reserve SQLite's writer as
their transaction's first SQL statement, then sample the injected lease clock.
The shared authority predicate evaluates that sample inside the same transaction.
A grant that expired while waiting for the writer is refused with typed
`LeaseLossExpired`; renewal cannot revive it and decline cannot rewrite its
expiry. Refusal diagnostics use the transaction's connection. `CheckLeaseRef`
remains a read-only preflight and cannot authorize a later write. An admitted
mutation retains the writer through its atomic callback and commit; this is an
admission-time check, not a requirement that its callback finish before expiry.

**Mutation contention can replay only an uncommitted attempt.** The local
provider may replay numeric busy codes 5 and 261 at BEGIN or a body statement.
Body replay requires the existing handler-owned rollback to return nil before
COMMIT entry. A mixed permanent cause, definite fence refusal, cancellation,
unknown outcome, rollback error or ErrTxDone prevents replay. Once COMMIT has
been entered, an error follows the existing required-acknowledgment failure
path. The transaction keeps its original context and cancellation owner; a
request never joins cancellation-owned rollback or issues a repair rollback.

The request keeps its immutable capture, registration admission and execution
gate through commit and publication. Before every extra attempt and immediately
before callback or duplicate admission, it compares that capture with current
root registration, identity and the explicit-loss latch. Each attempt reserves
the writer and repeats the authoritative fence. Progress and terminal callbacks
are replayable; read-only RunState context/load/lookup are also eligible.
Entered Apply, artifact, acknowledgment, output, lock, gate and workflow callbacks
are excluded because their independent effects are not proven rolled back.
Duplicate terminal delivery skips the callback and retains the same fence.

The retry campaign permits at most three extra attempts with cancellable
10/20/40-ms backoffs. Starts and callback admission must fit a single 250-ms
campaign ceiling, further limited by the original operation deadline. This
ceiling starts at the first certified busy failure; it does not shorten healthy
operations or an admitted callback's existing permission. No retry extends lease
authority. The bound limits attempt count and admission, not physical native-call
latency: the existing COMMIT/rollback waits and background ownership remain.
Successful commit releases the transaction's pool connection before callbacks;
shared generation tracking is retired only after that commit. An exhausted or
ineligible failure keeps its original typed causes and wire classification.

## 2. Renewal

Renewal is rolling. Each `RenewLease` re-anchors the expiry at the provider's
current time plus its TTL (weft-local: `defaultQueueLeaseDuration` in `queue.go`);
it never accumulates. The registered heartbeat cadence triggers renewal, but a
rolling reply is awaited against the last confirmed conservative deadline.
Cadence is a liveness frequency, not an RPC latency budget: crossing a heartbeat
does not remove authority the lease already holds. An acknowledgment must name
the same lease, carry finite validity no larger than advertised, and arrive while
both the previous confirmed deadline and its own validity remain unexpired.
The new local deadline is anchored at request start, less the margin in
`lease_renewal.go`, so latency consumes authority rather than adding it. A reply
after confirmed expiry cannot recover the acquisition.

**Why.** Without renewal, a lease expired while its task was still running and the
queue handed the same task to a second worker. Two engines then worked the same
task, and either could report.

**The first renewal of a fresh grant waits as long as the grant is valid.** Its RPC
timeout is the advertised TTL less the margin in `lease_renewal.go`, the same
window every later renewal has. The timeout used to be the larger of the cadence
and one second. Workers that acquire together renew together, and each first
renewal queues behind its peers' acquisition transactions on the provider's one
store writer; with eight workers that queue passed one second and a valid grant
failed admission. The longer wait grants no authority: bootstrap still requires a
valid acknowledgment, and the confirmed deadline stays anchored at request start.
A resumed acquisition has no advertised TTL, so its first RPC keeps the larger of
the cadence and `minimumInitialRenewalTimeout`; a provider requesting rapid
heartbeats otherwise failed admission because the first RPC could not finish in
one heartbeat. Later calls retain the registered trigger cadence and use
confirmed expiry as their request deadline.

**A resumed acquisition has a ceiling.** Startup checkpoint resume has no
advertised TTL, so its bootstrap validity is capped at
`MaxResumeRenewalHeartbeatIntervals` heartbeats. A reply alone never grants
unbounded authority.

**Transient attempts consume existing authority, never grant new time.** A provider
may return a bound `RenewalTransientError` for a deadline, statement cancellation
or store contention. Rolling renewal uses the retry limit and cancellable
backoffs in `lease_renewal_retry.go:requestRenewal`, strictly within its unchanged
confirmed deadline. A pending reply stays with the same call; no replacement can
overlap it. The retry limit bounds work per cadence, not the lifetime of confirmed
permission. Exhausted bound transients, or a backoff that cannot fit, end the
campaign without loss: an unconfirmed attempt does not prove ownership gone.
The controller releases its attempt and pool queue entry so the next registered
tick or heartbeat scan can retry within the unchanged deadline. The watchdog and
synchronous effect/active checks remain armed. No error, retry or evidence write
extends expiry. Bootstrap has no confirmed authority to consume and does not
retry. A matching provider refusal revokes the grant during an ordinary heartbeat
or entry renewal, even when a provider expiry refusal arrives before the
confirmed local deadline. Local expiry timers still check that deadline.
Missing support, malformed acknowledgment and generic provider errors fail closed.

**Entry renewal requires fresh confirmation.** A managed invocation with a
provider grant uses the same renewal controller and exact-grant renewal as
heartbeat activity. It requires a matching finite acknowledgement from that
request. A bootstrap acknowledgement, a prior heartbeat, or a heartbeat
returning without error after exhausted retries supplies no entry authority.
When entry is waiting, an ordinary renewal yields its remaining retries after
a transient reply. A provider call already in flight keeps the serialization
slot until it returns. Entry then sends its own renewal under the record lock.
A matching provider refusal preserves its loss reason. Invalid or exhausted
unconfirmed renewal ends entry as `renewal_unavailable` lease loss. An observed
loss or cancellation retains precedence. The worker leaves the retained record
in place and makes no terminal report or cleanup call for the refusal.

**Ad hoc continuity is unresolved until it can be checked.** Native continuity
acquisition, validation and failure publication belong to
`withContinuityValidation`. Gates, writers, issuer lookup, rotation and opening
route through that boundary, including acquisition failures before a witness
comparison. Nested work borrows its owner-bound, lifetime-scoped proof rather
than claiming that a lock is held. Read-only inspection and provisional
enrollment retain their existing no-repair and no-authority rules.

A qualified transient denies the attempted effect and records unresolved
validation without asserting rollback. Renewal from that state must successfully
revalidate and retain the native lock through its conditional expiry update.
It grants no time while validation is unavailable, so persistent unavailability
ends through confirmed expiry. Hard integrity or unknown validation failures
quarantine the store; a later successful check cannot undo that latch. Publication
and renewal admission are ordered, and an older success cannot clear a newer
failure. Healthy renewal retains its existing path. TTL, cadence and retry
campaign rules do not change.

Classification examines the complete error tree. A hard or unknown sibling
defeats transience, and incomplete traversal fails closed. Context cancellation
must come from the supplied operation context's captured outcome; a dependency's
internal deadline cannot be reinterpreted after an outer caller later cancels.
Causes survive the validation wrappers. Ordinary rotation-policy refusals are
operation results, even when their Go error type is also used by integrity
failures. Only the boundary's acquisition and validation phases publish
continuity failures. A source ownership guard detects bypasses, while real
competing-writer tests establish native serialization through renewal.

**Settlement abandons renewal, not authority.** Both terminal admission paths
close renewal admission and cancel the pending request before joining its local
campaign. This lets a determined outcome proceed without waiting for a slow or
uncooperative provider to return. Cancellation accepts no acknowledgment, grants
no time and starts no retry; it is not evidence that ownership was lost. The
watchdog remains armed until terminal confirmation, and frozen delivery stays
bounded by confirmed authority and `executor.TerminalDrainBudget`. A matching
definite loss arriving during settlement still cancels delivery before
confirmation. Late success cannot revive renewal, and a cancelled call is never
followed by a replacement for that acquisition.

**Workspace activity follows accepted renewal without a second call.** The controller uses the original authority provider and publishes only validated accepted activity. Managed provisioning still writes and validates the initial durable admission anchor before handing its root to a runner. One acquisition-local consumer records later activity independently of authority acknowledgment and the informational event pump. It retains one in-flight write plus one newest pending epoch; intermediate activity anchors can coalesce. It never holds observer metadata locks over callbacks, disk sync, logging or event delivery. The latest pending anchor drains even without another heartbeat, and serial callbacks plus the managed record's exact-reference/nonregression checks prevent older evidence overwriting newer evidence.

**A slow or failed record cannot revoke a renewed lease.** Accepted and physically persisted epochs are separate. Informational observations distinguish pending, failed, recorded and not-applicable, preserve the last durable anchor and do not label queued RAM as durable evidence. Failure logs the public lease fingerprint and preserves the old record and stale marker/hold. Later accepted activity can retry during execution; successful result readiness repairs failed or actually stale evidence through the same serial consumer before inspecting it. Readiness and result capture still reject actual stale/quarantined evidence; optional recording cannot waive required trust checks. Startup pruning still protects every live grant and retains stale/unreadable or unresolved published recovery material under its transactional checks.

**Reconcile failed evidence at a fixed recording frontier before successful result readiness.**
Before external-effect settlement and result capture, the acquisition-local
workspace owner atomically closes physical recording admission and captures the
latest accepted and published anchor under controller-to-observer metadata
ordering. Accepted metadata publication shares that ordering; no physical write,
filesystem probe or diagnostic delivery runs under those locks. Pending activity
or a working callback is separate from a completed recording failure. Readiness
checks both the completed-attempt error and actual stale activity evidence.

Healthy evidence permits readiness without joining, cancelling or replaying the
optional callback. The captured frontier is diagnostic and is not claimed durable.
The existing callback can finish, but no new physical recording starts. A failure
published before settlement or capture still triggers its unchanged recovery
check; readiness does not waive stale, quarantine, identity or result validation.
A healthy readiness decision is never proof of physical drain.

When failed or stale evidence requires repair, the existing serial consumer joins
its earlier callback and reconciles only the captured frontier, with bounded
recovery replay inside `executor.TerminalDrainBudget` and earlier caller/confirmed
authority limits. It does not chase later accepted epochs or reset its budget.
Renewal continues independently after cutoff without scheduling physical writes.
Successful recording grants no authority and cannot clear quarantine or an
independent observation hold. Failed repair, invalid authority or an unjoined
required writer returns recovery and retains material. Late success cannot restart
reporting or authorize cleanup.

**Close physical observation before every disposition and physical cleanup.**
Terminal authority admission joins authority renewal only. Preservation and
positive disposition both require actual physical closure before reaching the raw
provisioner, whose mutex can still be owned by recording. This includes unsettled
preservation requested by deferred finalization after a settlement/capture refusal,
and a recovery hold after checkpoint-clearance failure following confirmed delivery.
The same bounded close caches any failure before returning through required hold
delivery; unconfirmed drain withholds every raw disposition write and cleanup.
Existing conservative durable evidence remains intact, without fabricating a new
preservation acknowledgment or starting another recording campaign. Repeated
closure observes the same failure, including after actual late join.

A distinct observation hold protects unjoined material and cannot be cleared by a
late recorder success. Already-admitted physical I/O can outlive cancellation;
its target is never removed while it remains unjoined. Background join releases
only its local hold and grants no automatic cleanup. Loss admits no new writes or
cleanup. A confirmed terminal outcome remains confirmed while later checkpoint,
preservation or best-effort evidence failures remain observable.

## 3. Loss

The loss reasons are the `LeaseLossReason` constants in `core/executor/lease.go`.
A loss cancels the `LeaseHandle` context, which stops execution, including the
engine's process group. The host notifies the provider (`worker_lease_lost`), and
the provider closes the dispatch work session; sessions also close on terminal
outcome and on supersession.

**A failed loss report is classified, not collapsed to `INTERNAL`.** The
provider's single loss-report transaction (`handleLeaseLost`) classifies its
store failure: SQLITE busy/locked or the attempt deadline returns
`LOSS_REPORT_UNAVAILABLE` with neutral `{phase, category, outcome}` facts;
custody or session conflicts return `CONFLICT`/`FORBIDDEN`; a correlation miss
`NOT_FOUND`; only an unclassifiable failure stays `INTERNAL`. The worker retries
any non-nil refusal, and the retry is idempotent (the settled session and the
`proven_drained` hold are reused), so contention delays the record rather than
losing or double-recording it. The code is additive and its decoder is
transform-only: an unknown or absent code is passed through unchanged.

**Why.** A worker that lost its lease used to keep running as a zombie, still able
to write workspace and report results for a task the queue had already given away.

Rules that follow:

- **A loss never authorizes a fallback terminal report.** `LeaseLostError` carries
  the cause; the worker submits no Fail or Escalate on its behalf.
- **The loser never cleans**, including partial allocations. Loss removes cleanup
  authority, not recovery material: the successor, the checkpoint or an operator
  may still need the tree.
- **Loss observers return promptly.** They must not synchronously retire, or wait
  for retirement or execution drain of their own handle, even indirectly. A blocked
  observer cannot hold terminal admission past the loss or its original deadline;
  actual retirement may finish in the background.
- **Close physical observation before positive disposition or teardown.**
  Authority acknowledgment and physical evidence have separate completion facts.
  An unjoined writer retains the workspace; optional I/O never joins terminal
  authority admission or revokes a grant.

## 4. Terminal delivery

A recipe-classified engine rate limit settles the current acquisition with
one Fail. Its bounded, redacted stderr diagnostic follows the ordinary
terminal preparation, acknowledgment and retention rules. Redispatch requires
a new acquisition under the existing policy.

A run that has decided its outcome must be able to report it even if shutdown
starts. The order is fixed: build the outcome, run final gates, write any required
audit, cancel output, then declare explicit readiness through
`prepareWorkerTerminal` (`LeaseHandle.Prepare`). Readiness closes ordinary and
renewal admission, joins any renewal attempt already admitted (without holding the
handle mutex), and sets one reporting deadline. A prepared workflow Complete with final state
and progress descriptors has at most three `executor.TerminalDrainBudget`
intervals (15 seconds total) from preparation, clipped to the caller deadline
and confirmed lease expiry, including for reports without execution evidence.
Preparation and the renewal join share the first five seconds with state entry.
Progress ends by second ten. Progress and Complete each get at most five seconds
from their own start, always within the original deadline. A selected notification
failure uses the remaining window with a five-second limit. Direct reports retain
their single five-second budget.

During that window only frozen final notifications and reports defer local
shutdown. Provider loss, renewal refusal and confirmed expiry still revoke
immediately, and unfinished work still cancels at once.

**Why.** Two defects shared this window. A shutdown signal discarded an outcome the
run had already determined, so a finished task was reported as nothing. And a
renewal racing the terminal report could record a false loss for a healthy task;
joining the in-flight renewal removed it.

`WorkerLoop.Run` names what it could not deliver: an undelivered prepared outcome
produces `undelivered terminal outcome for task(s): …` (`terminal_ledger.go`),
including after the task has retired. The CLI closes its manager and exits nonzero
with that error on stderr. If the execution drain itself is unconfirmed within the
budget, Run says so and core-owned transports stay open until the drain finishes,
which matters only in an embedder that keeps running. The deferred task unlock is
cleanup only: it is outside delivery permission and its budget, and correctness
does not depend on it (see section 5).

### Evidence-bearing Complete

A supplied execution ID survives capture and saved-grant recovery. The
bundled issuer allocates one when its lease does not already carry an ID.
The host keeps the grant generation as the opaque acquisition string.

The existing terminal drain deadline bounds evidence delivery and can shorten
to confirmed grant expiry. The worker may send one identical replay after a
typed transient authorizes it. An evidence-bearing credential refresh shares
that extra-send slot. A permanent no-write rejection ends delivery as
unsubmitted. Expiration before a possible write also stays unsubmitted.
A possibly committed send with no confirming receipt remains
`TerminalReportError`. These outcomes keep recovery material and permit no
second terminal operation.

### Ad hoc grant release

Host-owned ad hoc grants in `daemon.db` classify `terminal`, `revoked` and
`declined` as **released** through
[`adhoclease.GrantReleased`](../../internal/daemon/adhoclease/grant_released.go).
SQL consumers use `GrantReleasedStatesSQL()` for the corresponding `IN` or
`NOT IN` list; both derive from the same state set. `acquiring`, `active`,
`settling`, `revoking`, empty and unknown states are not released. Expiry alone
is not release.

The two terminal vocabularies preserve different retirement evidence:
`terminal` records terminal retirement, while `revoked` records fencing.
`declined` also belongs because refusal compensation retires authority without
claiming execution or delivery. Existing fencing, recovery, legacy enrollment
and issuer rotation already recognize all three as retired. These are a code
classification over existing persisted states, not new storage or wire values.

In the current implementation, `submitTerminal` confirms the report and leaves
the grant `settling`; dispatch subsequently calls `Fence` for success, failure
and escalation alike, ending at `revoked`. Historical `terminal` and `declined`
rows remain released. Release does not imply success, confirmed delivery,
closed task bindings or proven process drain: consumers must check that evidence
separately. Checks authorizing a particular refusal or fenced range handoff may
require its specific state rather than the broader released classification.

### Checkpoints around the terminal report

- **Never delete a checkpoint before its terminal report is confirmed**, a prune
  included: an expired or corrupt checkpoint is escalated and deleted only once that
  escalation is accepted (metered separately), and a refused escalation retains it.
  Startup resume first binds the checkpoint's saved acquisition; a row it cannot
  bind is neither reported nor deleted, and startup stops on the run admission
  refusal, as it does when the checkpoint list cannot be read. Every delete carries
  the captured `LeaseBinding` of the acquisition that wrote the checkpoint, so a
  verifying store authorises it against that lease, never a later one. A
  `HUMAN_BLOCKED` invocation for the run is escalated before expiry, any prune or any
  gate, and that checkpoint is never deleted by a worker, even after its escalation is
  accepted (`Finalization.RetainCheckpoint`; a verifying store refuses the delete with
  `executor.ErrCheckpointRetained`). A retained blocked checkpoint whose grant has
  ended is left in place on later startups instead of stopping them. Prune
  notifications have their own delivery-ledger entries.
- **Save and delete through the shared helpers** in `checkpoint_shared.go`:
  `SaveCheckpointMetered`; `SaveWorkspaceCheckpointMetered`, which marks
  `WorkspaceRecoveryState` pending before saving (a failed save leaves it pending);
  and `DeleteCheckpointMetered`. Delete paths check lease loss on the original
  context, then delete on a cancellation-detached context capped at
  `TerminalDrainBudget`, so a cancelled run still removes the row it is entitled
  to remove, and a lost one removes nothing. AST guards
  (`core/worker/checkpoint_save_wiring_test.go`) fail if a save site bypasses the
  helper; a gate-retry save that skipped the recovery bookkeeping is why.
- **A checkpoint save is a command, and its identity is not its content.**
  `BuildGateCheckpoint` mints a `CommandID`; resending the same value is a
  delivery retry that a verifying store replays without writing again, and the
  same id with different content is refused as a conflict. Any save of a
  loaded, copied or changed checkpoint goes through `ReissueCheckpointCommand`.
  Startup resume once resent the loaded id with new progress, so every resume
  save after the first was refused. The id is deliberately not a content hash:
  re-saving earlier content after a later save would replay the earlier receipt
  and silently skip the write.
- **A gate dispatch persists its invocation identity first** when the store
  implements `executor.InvocationScoper`. The identity is the SHA-256 of the
  store's scope, task, state, gate, input hash and run ID, each prefixed by its
  8-byte big-endian length, so a timeout retry, crash or resume recomputes the
  same invocation, and the stored record (with any attached session) is recovered
  before another attempt is made. A scoper with an empty scope, or a lease with
  no admitted run, refuses the dispatch rather than running it unrecorded. A
  `HUMAN_BLOCKED` invocation for the run stops dispatch and escalates once, and the
  checkpoint is retained; it is never retried, waived by an unavailable policy or
  redispatched, and only a newly admitted run clears it. Forwarding stores preserve the scoper and its
  absence through `executor.PreserveInvocationScope`.
- **Build the workspace contract with `executor.ProvisionOptsFromLease`.** Both
  runners provision from it, and `provision_opts_wiring_test.go` guards the call
  sites. Before it existed, the flat runtime dropped the patch URI and digest and
  the workflow runner dropped the workspace digest.
- **Terminal acknowledgment precedes ordinary failure cleanup**, and preservation
  and recovery holds stay intact.

Under an identity-verifying store, a resumed checkpoint with no recorded
invocation state for its run is escalated with
`GATE_INVOCATION_STATE_UNRECOVERABLE` and cleared after the escalation is
accepted. The state cannot be derived from the checkpoint. The operator must
redispatch the task, starting a new run with a fresh identity.

The outcome errors themselves (`TerminalReportError`, `HandledRunError` and the
rest) are documented in [executor-run-outcomes.md](executor-run-outcomes.md);
operator inspection of a retained checkpoint is
[`core/executor/checkpoint_recovery.md`](../../core/executor/checkpoint_recovery.md).

## 5. Completion lock

`daemon_lock` sets the task's `LockedBy` so an executor cannot bypass gates by
calling `weft tasks complete` itself. Taking the lock is also where a worker adopts
a `daemon redispatch` claim under its own identity
(`TaskService.AdoptRedispatchClaim`, called from `handleLock`), before any executor
effect; a refused lock ends admission.

Each lock records its holding acquisition (task, locker, queue row, generation and
root) in the plugin-owned `task_completion_locks` table, written atomically with
`LockedBy`. On the current schema an unbound lock write is refused.

**Release happens in the terminal transaction.** A committed `complete`, `fail` or
`escalate` releases the lock this execution holds in the same transaction, and
only that lock. A late unlock is a no-op that cannot clear a successor's lock.

**A dead holder's lock is reclaimed by the next live acquisition.** When a live
acquisition needs the lock and the recorded holder is no longer live under
`leaseLivenessPredicate`, `PrepareCompletionLock` fences the dead holder by
advancing its row's generation through `leaseGenerationAdvance`, retires the
record and clears `LockedBy`. The dead holder's delayed terminal report, renewal or
unlock then fails whatever its clock says. Every clear compares against the durable
record, and a cold checkpoint rebind restores its held-lock state only on an exact
record match. If the generation has no headroom left,
`CompletionLockHeadroomError` asks for coordinated maintenance; legacy unlock does
not apply to a bound lock.

**Why.** A worker killed mid-run, or one whose terminal report could not be
delivered, left its lock behind. The redispatched task could then never complete,
because every later worker found it locked by a process that no longer existed.

**Legacy locks** were written before the record existed: `LockedBy` is set and no
record exists. They are never reclaimed automatically, because nothing proves their
holder is dead. The terminal refusal and a once-per-registration WARN print the
exact recovery command; the procedure is in section 10.

## 6. Managed workspace (persistent shared/worktree modes)

A `persistent_project` worker using `shared` (the default) or `worktree` never
executes in its live checkout. These policies coincide at any valid concurrency,
including the default global cap of 3. Each lease gets
its own Git worktree and branch, allocated by `NewManagedWorktreeProvisioner` under
the runtime root's workspaces directory. The provisioner is opt-in (explicit
legacy constructors keep their contracts) and is bound per lease with
`ScopeManagedLease` before acquisition; a factory without admission evidence
cannot provision. The source checkout is not changed. On the worker side,
`core/worker/loop_lease_loss.go` scopes each execution's provisioner, and
`workspace_lease.go` binds managed acquisition to its captured lease and admission
renewal, inside the loss guard.

- **The record is closed and versioned** (`workspace_worktree_record.go`), written
  owner-only. Unknown keys, unsupported versions and invalid records are
  quarantined, never inferred away, and loading a legacy record confers no lease
  authority.
- **`unpublished` certifies only an allocating workspace never handed to a runner**
  (`workspace_disposition.go`). Publication durably withdraws that certificate
  before returning the workspace, and checked updates forbid returning to it,
  because recovery may now depend on the tree.
- **Git metadata operations take a bounded cross-process lock** keyed by the
  canonical common directory (`workspace_worktree_lock.go`), so linked aliases
  serialize together; non-unix locking refuses. Checked cleanup reports Git removal
  errors and keeps metadata for repair. Never `RemoveAll` behind Git's back, and
  never prune registrations broadly to repair one tree.
- **Fresh workflow delivery is a named local result.** Successful managed
  acquisition attaches its immutable repository, branch, base and lease identity
  to the Workspace. Before success entry or Complete preparation, the workflow
  captures a clean committed `WorkspaceResultRef`: canonical common directory,
  full `refs/heads/weft/lease/<id>` branch, and complete base/head object IDs.
  Capture checks the ready record, acquisition, root/registration, symbolic branch,
  readable commits and ancestry. Missing or moved refs, dirty work and invalid
  evidence return `WorkspaceResultRecoveryError`; no Complete or fallback Fail
  destroys the recovery tree. The acknowledged terminal summary and completion
  event name the result. Checked cleanup removes the tree/record and retains the
  branch; if the captured ref changes before cleanup, it keeps the tree too.
  No merge or push occurs. The branch is an intentional local delivery. See
  [removing a completed ad hoc result branch](runner-contract.md#removing-a-completed-ad-hoc-result-branch)
  for the post-integration disposal and handoff checks. Legacy modes, flat runs and checkpoint-only
  completion retain their existing contracts.
- **Gates evaluate the lease root.** A managed flat run carries the provisioned
  lease root and the original artifact in its gate evidence, even without a
  workflow runner (`core/worker/workspace_gate.go`). Never substitute the source
  tree.
- **Startup containment fails closed.** `executor.ValidateManagedWorktreeLocation`
  refuses a workspaces directory, prune-report directory or runtime root inside
  the source checkout or its Git common directory, on canonical paths so a
  symlink or linked alias cannot slip past. The same rule runs before CLI
  bootstrap for an explicit runtime root and again at allocation.
- **The source must have a commit.** `ResolveManagedSourceHead` checks HEAD at
  startup and again before each allocation; `ManagedSourceHeadUnborn` adds the
  "needs at least one commit" hint only for a structurally detected unborn
  branch. A later source or allocation failure refuses; there is no shared-checkout
  fallback.
- **Escalated work is retained.** A workspace that an escalation names is kept for
  human inspection and is pruned only after the escalation is resolved; local
  redispatch provisions a fresh workspace.

### Built-in tmpdir recovery

The built-in provisioner keeps the checkout and a provenance marker in a private
allocation directory. A pool worker allocates under `tmpdir-allocations` in its
worker runtime root ([§ 8](#8-runtime-root)); other callers use the process
temporary directory. A clone starts from a captured checkout and Git
baseline. A repository-less allocation starts empty. The worker treats a regular
file as covered when its current SHA-256 matches the digest recorded for its
path after a validated store acknowledgment. The same acknowledgment covers the
directories that artifact preparation created for that attempt. Coverage omits
only those entries from the checkout comparison and leaves the full Git state in
the clone check. Failed publishes, rewritten artifacts, and extra files can leave
uncovered work. The worker logs the task and workspace path and keeps that work
for inspection. A clean Complete declares `no_workspace_result`. Patch
publication is a separate task.

When a pool run retains a built-in tmpdir allocation, the worker sends
`worker_hold_workspace_recovery` with its exact lease token and generation and
the allocation directory. It retries unconfirmed requests with bounded backoff
while the lease remains valid. Weft-local records the original grant and
allocation, sets `external_effect_recovery_state` to `held` with reason
`tmpdir_uncovered_changes`, and advances the generation in one transaction.
The queue row stays `leased` and the task receives no terminal report. The
generation fence ends the old grant's authority and queue admission excludes
the held row after expiry. Releasing the process-capacity hold with
`weft worker release-hold` does not make the held recovery row admissible.

A worker that dies mid-run reports nothing, so weft-local records each tmpdir
allocation at acquisition. A tmpdir worker registers its private allocation
root, which worker processes sharing a runtime root share. Acquisition records the run's allocation,
`<root>/weft-ws-<digest>-g<generation>`, in the queue row, and the worker
creates exactly that directory with an exclusive owner-only `mkdir`. The digest
is a one-way hash of the queue id and generation, which makes the name unique to
one acquisition without carrying the queue id: that id is the private lease
token, and the workspace path is published in run events, logs and the recovery
listing. The worker refuses
an existing entry, including a symlink, rather than entering it. A completed or
released run removes its allocation as before; only a held one stays. A registration
without a usable absolute root refuses tmpdir acquisition. When a tmpdir grant
expires while still `leased`, no terminal report, release or hold ended it.
The next weft-local poll then holds the row through the same write as the
worker's own hold: the same reason, grant record and generation advance, naming
the recorded allocation. The poll commits that hold before reaping or admission,
and admission repeats it inside its own transaction. A worker hold that names
another path is held under the recorded allocation, and the mismatch is logged
as `tmpdir_allocation_locator_mismatch`. A scheduler-linked run keeps its one
recovery owner, scheduler pool recovery, which admission already requires for
its expired grant. For an expired tmpdir run that owner writes the same hold
straight after its expiry check, before any transfer, release or task fence:
the hold re-dispatches nothing, so its only authority is the exact expired
grant. The task keeps its claim, status, completion lock and sessions.

The expiry hold is conservative. It cannot tell a run that wrote nothing, such
as one that died before engine entry, from one that left work, so it holds
both. A row acquired before allocations were recorded is still held, with no
allocation in its grant. Find its directory from the worker's logged workspace
path.

A held row stays listed under `held_executions` by
`weft workspace recovery-list` until an operator discards it. Discard is the
only way out of a held tmpdir row. Weft has no release that returns the row to
admission: that would re-run the task beside the retained allocation, and
redispatching the task already starts fresh work on a new queue row.

To discard a held tmpdir row:

1. Run `weft workspace recovery-list` and note the row's `lease_fingerprint`,
   `lease_generation` and `runtime_locator`.
2. Copy out whatever you need from the allocation at `runtime_locator`, as
   described below.
3. If `weft worker list` shows a process-capacity hold for the same run,
   release it first with `weft worker release-hold`. Discard refuses the row
   while that hold is still `held`.
4. Run `weft workspace recovery-discard-held <lease_fingerprint>
   --expected-generation <lease_generation> --reason <text>`. Pass the same
   `--request-id` on a retry after an unknown outcome.

Weft-local accepts the discard only from local operator process credentials.
It refuses the request unless the row is still `held` with reason
`tmpdir_uncovered_changes`, its workspace kind is `tmpdir`, and the listed
fingerprint and generation still name the saved original grant, one generation
behind the row. A refusal writes nothing. In one transaction an accepted
discard:

- marks the queue row `failed` with `terminal_at`, so it never re-enters admission;
- clears its recovery state, which removes it from the listing;
- releases the original acquisition's claim, completion lock and work session,
  so the task can be redispatched. A task that already has a live successor
  row keeps its custody. A completion lock left by a killed worker is retired
  only for this exact grant, and only once every unproven process hold on the
  task is this row's hold, released with `weft worker release-hold`;
- records the operator, reason and original grant in the
  `tmpdir_recovery_discards` audit table, plus a task history entry.

The receipt names the allocation directory. Neither weft nor weft-local ever
deletes it: pruning stays the manual step below.

On restart the worker first resolves and renews the saved grant. An existing
blocked gate keeps its escalation and retention rules. A tmpdir checkpoint
identified by the configured provisioner or by the adjacent marker otherwise
stays on hold before gate replay, expiry pruning, or rehydration. Neither the
checkpoint nor the marker can reconstruct the live baseline. An unresolvable grant
follows the existing startup admission refusal and retains the row.

Use the logged path and saved task identity to locate the exact allocation and
checkpoint. Coordinate with the worker and provider to verify that the original
acquisition and its writers are stopped or fenced. Copy out the checkout,
including its Git metadata when present, and export any needed checkpoint
evidence before redispatch. A new acquisition can replace the task's checkpoint
row. Use the [checkpoint recovery recipe](../../core/executor/checkpoint_recovery.md)
for the available evidence and its retention window.

Prune the specific private allocation directory only after preserving or
deliberately discarding its work, verifying that no active acquisition uses it,
and resolving any retained checkpoint through the provider. Keep the adjacent
marker alongside the checkout until that cleanup. Managed-worktree pruning does
not settle tmpdir recovery. A process temporary directory can be reclaimed by
the operating system, so export important material promptly.

## 7. Startup and periodic prune

Weft-local scans the registered source's managed worktrees before the startup
registration reply and then every `worktreePruneInterval` while that binding is
registered. The interval is defined in `bridge_daemon_worker.go`. A same-binding
registration reuses the ticker. Replacing the binding or deregistering cancels it.
The stdio session cancels and joins periodic work within its drain budget before
closing the store. An empty acquisition root never starts a sweep.

Both triggers call `pruneRegisteredWorkspaces` and recheck eligibility under the
SQLite write transaction immediately before checked removal (`queue_worktree_prune.go`).

- Any owner's live grant protects the root; stale or unreadable evidence retains it.
- An ordinary orphan needs an absent row, or a non-NULL expired expiry with
  idleness strictly beyond twice the recorded heartbeat. NULL is never expired.
- A positive release permits deferred cleanup of terminal or absent rows,
  separately from orphan eligibility. Unresolved escalation, checkpoint and outbox
  holds still protect the root.
- Only an `allocating` record still marked `unpublished` is certified as a
  disposable crash allocation; terminal or different-generation rows also release
  it. A published root needs positive proof.
- A lost or crashed published root without proof is retained **by design** and
  reported for inspection. It is never deleted merely because its former owner
  stopped.

Each pass uses `worktreePruneBudget`. One backend lock covers both triggers through
reporting. An overlapping attempt skips immediately and logs `pass_in_progress`
with its trigger. The periodic pass uses no worker request slot. Its SQLite
writer reservation can delay renewal within the sweep budget. When the renewal's
own deadline expires waiting for that reservation, the handler reports
`RENEWAL_TRANSIENT` with category `deadline_exceeded`.

Prune errors leave work for a later pass and registration still succeeds. Each
pass emits one INFO summary with counts, incompleteness and duration. Startup uses
`worker startup worktree prune complete` and periodic uses
`worker periodic worktree prune complete`.

Each source gets an owner-only, atomically written report under the runtime root's
`worktree-prune-reports` directory. Resolve it through `runtimepath.Current()` and
its layout accessors; never reconstruct the path. A retained entry carries
identity, reason, age and a shell-quoted manual
`git -C <source> worktree remove --force -- <root>` command: inspect before running
it. An incomplete scan preserves earlier entries, and reporting must never dirty
the source.

## 8. Runtime root

The runtime root holds the worker registry and logs, the managed workspaces, the
tmpdir allocations and the prune reports. `WEFT_RUNTIME_DIR` relocates it; the default is under `$HOME/.weft`.
An explicit root must be an existing real directory of exactly mode 0700 owned by
the invoking user (or absent, for writers to create), and the CLI refuses a root
inside the source checkout or its Git common directory before bootstrap can write
anything. Remote worker credentials under `$HOME/.weft/workers` are **not**
relocated. Every component derives these paths from `internal/worker/runtimepath`;
a guard test there fails on a second derivation. Precedence, the pool model and the
limits of the no-HOME-write guarantee:
[daemon-config.md § Worker runtime pools](daemon-config.md#worker-runtime-pools).

## 9. Concurrency

A worker's lease capacity is the minimum of the global `max_concurrent` and each
available executor's cap ([daemon-config.md § Worker lease concurrency](daemon-config.md#worker-lease-concurrency)).
Persistent shared/worktree workers use the same bound: there is no special cap.
Their managed construction requires a `LeaseWorkspaceProvisioner`, which gives
every lease its own worktree (`validateManagedWorkerProvisioner`).

Dedicated is the explicit exception: it uses the existing project-root provider
with no-op cleanup and requires configured top-level `max_concurrent == 1`. A
smaller derived effective capacity cannot satisfy that configured rule. This is
per-worker serialization, not a cross-worker root lock. Ephemeral workers support
shared tmpdir execution; worktree/dedicated and unknown shapes refuse with typed
`WORKER_WORKSPACE_REFUSED`. The complete mapping and remedies are in
[daemon configuration](daemon-config.md#worker-workspace-policy).

**Why the old cap existed.** Before per-lease worktrees, every lease of a
persistent worker ran in the one live checkout, so two concurrent leases would have
edited the same files. The cap of 1 was correct for that design and was removed
together with it.

## 10. Operator procedures

**Upgrade host and pool provider together.** The run contract changes admission,
grant delivery and worker capture as one boundary. Stop the project's dispatch
producers, daemon, workers and MCP servers before replacing the host and active
plugin. Open the project through the upgraded plugin's normal store opener, then
restart those processes together. For the bundled plugin, stage the package
before rebuilding the host; an old staged binary is still an old provider.
Out-of-tree pool providers and worker embedders must adopt the core type and
[run_contract v1](daemon-stdio-protocol.md#pool-run-contract-and-admission-journal)
before using the upgraded worker. Raw executor and scheduler contracts remain
separate; this pool admission change does not synthesize identity for them.

**Legacy queue rows remain inspectable, without invented identity.** The queue
migration leaves their new identity columns, including the attempt counter,
NULL. They are never acquired, renewed or rebound under the new contract. A
`run_identity_required` refusal names the queue row and the remedy: a new
dispatch. Inspect retained evidence and dispatch deliberately; copying a task
id, retry count or old generation into identity is not a migration. Valid new
admissions can still be leased while legacy rows remain. The migration and
fresh-schema definitions beside `schema.go` own the exact columns and indexes.

**Resolve a saved grant before capture.** Startup checkpoint recovery asks the
provider's read-only resolver for the saved exact grant, then validates the Run
and obtains a bootstrap renewal. Resolution neither acquires a replacement grant
nor allocates another attempt. Missing support, an unresolved Run or a binding
mismatch retains the checkpoint and stops startup before polling; no engine is
called and no fallback report or cleanup follows that refusal. Inspect the
retained evidence before choosing a new dispatch. A successful resolution is
not renewal authority by itself.

**Upgrading to the completion-lock record.** Locks written by an older plugin have
no record, and an active legacy holder cannot be detected. So:

1. Stop every weft daemon, worker and MCP server for the project, and any surviving
   executor process.
2. Open the project once with the upgraded plugin so the store migrates.
3. Run the audited `weft tasks unlock_legacy_completion_lock` for **every** legacy
   lock. It requires the expected holder and an operator label, refuses when a
   bound record exists, is guarded against concurrent change, and pins the
   database it acts on. The refusal message prints the exact command.
4. Restart workers.

The coordinator and operator labels are self-asserted, not authentication. Never
force-clear a bound record; the reclaim in section 5 handles dead holders.

**Retained worktrees.** Read the prune report, inspect the tree, then run its
manual command if the work is not needed. A tree is retained because nothing proved
it disposable; deleting it is an operator decision.

**Retained checkpoints.** See
[`core/executor/checkpoint_recovery.md`](../../core/executor/checkpoint_recovery.md).

## Related

- [executor-run-outcomes.md](executor-run-outcomes.md) — what `Run` returns, and
  who may report afterwards
- [daemon-stdio-protocol.md](daemon-stdio-protocol.md) — the `worker_*` wire methods
- [daemon-config.md](daemon-config.md) — concurrency and runtime pool configuration
- [e2e-harness.md](e2e-harness.md) — observing a worker from an e2e test

## Shared single-run lease boundary

`WorkerLoop` and direct `RunOnceExecutor.RunOnce` callers use one captured acquisition, one renewal controller and one finalizer. The pool drives the controller from successful heartbeats; standalone execution supplies its cadence driver. Both retain bootstrap renewal and the independent expiry watch even if the driver stops. Saved-grant compatibility passes its existing resume flag to the same internal bootstrap helper. Pool registry, wake and cleanup-drain bookkeeping remain caller-owned; the standalone seam performs no worker registration or pool poll.

Weft-local records a release-checked work entry in the acquisition's admission
transaction before launching the engine. Pool completion-lock acquisition and
ad hoc activation use the same task lifecycle writer. A workflow-free run uses
the owner's built-in release-state check, and a workflow run still checks its
declared stage transitions. The finalizer never creates this lifecycle evidence.

Required run reporting goes through one `EventSink` and the private authenticated binding. Run ID and lease generation in the envelope are correlations to validate against authority, never authority themselves. Loss cancels execution and cannot authorize a fallback report, checkpoint save or loser cleanup. The sole `RunFinalizer` prepares and confirms the terminal operation; confirmed outcomes preserve their existing precedence and only their permitted retention/clearance effects may follow.

Renewal acknowledgment ordering is deliberate. The controller validates and accepts the raw RPC reply before publishing accepted activity to the acquisition-local physical recorder. That consumer records asynchronously, outside the acknowledgment deadline; callback latency and record failure cannot revoke renewed authority.

The driver notifies `renewalEventPump` with a nonblocking cue after acknowledgment. The pump uses its own bounded context to project accepted activity and physical persistence status through best-effort `renewal_observation` and `workspace_renewal_record` events; it never repeats the physical write. A blocked sink cannot delay or revoke the grant, and queued diagnostics may coalesce or drop. Physical recording closes before positive disposition or cleanup, under the retention rules in the Renewal section.

A true no-workflow invocation uses `RunnerRuntime` with the same lease, renewal, workspace, result capture and finalizer. Managed flat gate metadata requires the configured builder; missing managed input is typed recovery, not a bare-runner fallback. A successful managed run retains a named reachable result branch and sends its strict `result_reference` through the terminal sink payload. Explicit non-workspace results identify their absence. Each invocation emits its own admitted run start, placement and dispatch-to-start latency; cross-acquisition start continuity and durable-log resume remain deferred.

## Managed external-effect evidence

Worktrees marked `recovery-unsettled` and closed worktrees without exact
pre-entry proof require manual inspection and authorization before disk reclamation.
An expiry reconciler sets `entry_closed` under the record writer lock before
using an unstarted record as pre-entry proof. The marker stays with the
record through later disposition changes and prevents engine entry.
After committing `pre_entry_verified`, the owner writes
`owner_verified_pre_entry` with the original lease identity under the same
lock. A ready, closed, unstarted record with matching proof and no recovery
cause is eligible for discard after re-grant. Other recovery holds and
references still apply. Reclamation removes the unchanged branch and clean
worktree. If the proof write is interrupted, discard remains refused.
An expired managed grant without a persisted host scope is held as
`runtime_origin_unverified`. Lease expiry supplies neither origin nor process evidence.
Host probing, Git lookup, directory scanning and record-lock acquisition each
have a separate lookup deadline. The hold reason identifies the phase that
timed out. An unreadable saved retirement tuple is retained with an
`retirement_evidence_unreadable` hold and task history while the sweep continues.
At the generation limit, the provider commits `generation_exhausted` with the
original grant tuple. The held state refuses renewal even though the generation
cannot advance. Later sweeps skip the held grant.

Run `workspace recovery-list --root <source>` to inspect retained acquisitions
and worktrees. `held_executions` shows the provider's original generation and
bounded hold reason, even when its runtime inventory cannot be opened.
`entries` includes known branches and worktrees from earlier generations,
including retained closed unstarted worktrees. Check `hold_scan` before
interpreting an empty hold list. Check `inventory_gaps` and unresolved entries
for evidence that could not be read. Use the original source checkout and the
recorded host and runtime to inspect that evidence.

For hold inspection, the same plugin must own the selected storage and daemon
bindings. Split storage and daemon ownership makes the hold scan unavailable
and refuses reclaim. The owning plugin's daemon manifest opts in with
`config.workspace_recovery_holds: v1` alongside
`config.adhoc_issuer_inspection: verification-only-v1`. The host starts the
verification-only session with the canonical original source in
`WEFT_PROJECT_ROOT` and **sets `WEFT_DB` to an empty string**. The provider
resolves its own storage and authorization scope from that context.

The read-only `daemon.workspace_recovery_holds` method takes `{}` and returns
`daemonproto.WorkspaceRecoveryHolds`. The declaration carries the method
version. Report all unresolved external-effect holds for the original source,
including holds whose task or runtime is no longer available. Return
`{"holds":[]}` only after verifying there are none. An incomplete or failed
read must return a protocol error. Report the original run and task identity
and use the acquisition fingerprint only when it identifies the managed worktree.

`hold_scan: complete` means the provider returned a validated inventory.
`hold_scan: no_authority` means the resolved owner omitted the declaration.
`hold_scan: unavailable` means ownership or inspection could not be verified.
Listing can still report native workspace eligibility when the provider is
unavailable. Reclaim makes its own check and refuses when the scan is
unavailable or a provider hold matches the workspace.

If inspection reaches its deadline, the scan is `unavailable` with
`hold_scan_detail: inspection timed out`. Recovery list writes
`provider hold scan unavailable (inspection timed out)` to stderr and keeps
its JSON output on stdout. Reclaim refuses with the same detail.

When a hold omits its lease fingerprint, list matches the exact `run_id` and
`task_id` against records in the current runtime's workspace inventory.
A matching workspace shows the provider's hold reason and `reclaimable: false`.
The hold records the first matching workspace ID and the inventory reason
`matched_by_run_and_task`, with acquisition identity still unresolved. A hold
with no local match stays in `held_executions` with the inventory reason
`unmatched_without_lease_fingerprint`.

Before authorizing any disk reclamation, inspect the retained branch,
worktree, and task history together and preserve evidence still needed for
recovery. The listing grants no cleanup or re-grant authority. Held and
unresolved material remains ineligible for ordinary reclaim and discard.
Releasing a process-capacity hold does not clear an external-effect hold.
There is no automatic release or retry for a held execution. Coordinate any
manual disposition with the grant owner after reviewing the original attempt.

The bundled provider records acknowledgement for the exact grant. Both
`worker_ack` and the execution-bound completion lock record it in the same
writer transaction as admission. A new task-bearing grant from a binding with
the `bound_lock_ack_v1` admission-contract proof starts `unacknowledged`.
Every other grant starts `unknown`. Decline verifies pre-entry only when the
exact grant has persisted `unacknowledged` state and no launch row. Otherwise
an `evidence_required` grant stays awaiting classification. A rebind without
the admission-contract proof downgrades `unacknowledged` to `unknown`.

Managed worktree record v5 preserves historical v1/v2/v3/v4 decoding and extends
`external_effect`: scope, monotonic invocation ordinal, stage/visit, status and
configuration/baseline/post digests. Allocation writes `unstarted`; each actual
engine invocation durably writes `pending` before entry and `unchanged` or
`violation` before releasing output. Observer, renewal and disposition updates
reread under an acquisition-specific record lock in the repository common
directory. Git metadata operations use a separate repository lock, so they cannot
block the renewal recorder. Cleanup takes the Git lock before the record lock;
record writers never take the Git lock. External-reference reads take neither
lock. The managed entry writer first locks and validates the record, then
renews the exact grant, rechecks local loss, cancellation and the confirmed
deadline, and holds the lock through the durable `pending` write. Renewal
activity publishes asynchronously to the physical recorder, so the entry
writer can finish without joining a recorder waiting for the same lock.
Historical records acquire no observation evidence through conversion.

Attribution version 1 references a digest-bound, owner-only manifest beside the
record, outside the engine worktree. It binds the acquisition/workspace/repository
identity, object format, initial full object inventory, monotonic novel-object
inventory and observed managed tips. Immutable manifests are written before the
exact pending ordinal is settled through the existing record writer. Object scans
run outside both locks. Missing, altered or oversized evidence is recovery; an
orphan manifest never grants continuation. Only an unstarted v4 workspace can
initialize attribution evidence before its first invocation. Started historical
workspaces require inspection; their original settled cleanup semantics remain.

Pending/violation evidence independently blocks cleanup and automatic pruning,
even after lease expiry, consumed escalation or cleanup-ready disposition. Managed
checkpoint continuation checks evidence before expiry handling, rehydration or gate
replay; missing/legacy evidence requires inspection. No automatic repair or marker
release is supplied. Clean, settled local delivery still captures the allocated
branch/base/head and checked cleanup retains the branch. Runs acquire no remote
write credential and never push.

Read-only observation covers effective configured fetch/push endpoints (including
Git URL rewrites), pinned before execution. It uses isolated config-free readers,
no interactive authentication/helpers, allowed local-file/HTTPS/SSH transports and
no redirects. Limits are 32 endpoints, 8 MiB per advertisement and 32 MiB aggregate.
Object queries additionally have 8 MiB per-command and 32 MiB aggregate per-phase
output limits; manifests are capped at 32 MiB. Truncation never establishes a
complete inventory or graph. Shallow, promised, missing or corrupt graphs cannot
prove disjointness; replacement objects and grafts cannot substitute for raw history.
The same bounded reader uses Git's integrity check for stored hashes and connectivity;
parseable bytes under the wrong object hash cannot certify a complete graph or inventory.
Advertised ref names are checked by Git, with valid names cached within the observation;
these checks share the existing endpoint and phase deadlines.
Unavailable reads fail closed; URLs and raw transport errors are excluded from
diagnostics. Private endpoints needing unavailable authentication may therefore
refuse execution. Metadata-only operations and hidden/unconfigured refs remain
outside `configured_git_refs_v1`.

Every ref delta is compared with the run footprint, including old-side ancestry,
all merge parents and tag objects. Complete disjoint changes are ignored. A missing
local graph for a hosted ref is **fail-closed recovery, not pass-through**; busy
shared hosted repositories can still interrupt local-only runs. The observer reads
already available objects and pinned local-file destinations, never downloads
objects or obtains additional credentials. A third party publishing run material
still associates with the run. Shared object storage can conservatively associate
other local writers too; this evidence does not prove remote writer identity.
For the accepted snapshot-observer limits, see the [runner contract](runner-contract.md#configured-external-reference-observations) (KB 87752f1b).

### Attested attribution profile (version 2)

A host that can prove exclusive ref-write authority over an invocation may bind
the `ExternalEffectAuthority` port before the engine can write. The observer
records the run's possible write routes and opening cursor in the immutable
baseline manifest with the pending record, and never downgrades that workspace
to the snapshot rule. After the engine returns, the host fences new writes and
seals coverage with the accepted ref-changing transactions on the run's channel
(destination, full ref, before/after OIDs, sequence). Any accepted in-scope
transaction is `EXTERNAL_EFFECT_VIOLATION`, even when the net advertisement is
unchanged or a later foreign value overwrites it. A complete seal with no
accepted transaction and complete advertisements, configuration and durable
evidence is `unchanged`; the observed deltas are recorded as unattributed
foreign and need no target lookup. A missing, stale, incomplete or unresolved
proof is `EXTERNAL_EFFECT_RECOVERY_REQUIRED` with `attribution_unavailable`.
The v2 scope covers every ref the bound principal can update, not only read
advertisements, so local lease tips, shared-store novelty and ref names are
never attribution evidence. Attribution version 1 remains the default until a
launch boundary covers all engine write routes into the configured destinations.

## Delegated gate lifetime

A declaring stdio gate receives a bearer when the held pool acquisition
supplies one. The worker captures pool origin at admission and supplies its
handle's reader, including during checkpoint resume. A missing reader or
bearer in a pool run refuses the declared call. Checkpoint recovery retains
the pool requirement without restoring any bearer. Ad hoc execution holds a
host-owned lease and sends an ordinary gate frame for provider-session
authentication.

Each delegated send rereads the local handle before writing. The handle denies
disclosure after ordinary effects close, observed lease loss, or expiry of the
last confirmed renewal deadline. Equality is expired even before the watchdog
runs. The confirmed lease deadline bounds the invocation, and settlement
cancels the delegated send. Gate calls do not renew a lease. The issuer
enforces cancellation, settlement and provider-side fencing, including for
calls admitted before the host observes the fence.

## Attested ephemeral roots

The host can attest a successfully provisioned ephemeral root independently of
managed Git change evidence. Root verification uses this lease's existing ordinary
effect fence and confirmed renewal deadline, not filesystem lifetime or heartbeat
activity. Terminal settlement, loss, abort and retirement close verification
permission; worker death closes the live verifier channel. See
[attested lease roots](attested-lease-roots.md) for the neutral protocol, exact-root
scope, TTL/replay behavior and tests. This does not change workspace retention,
terminal-report ownership or the standalone verdict of non-managed gates.

## Foreground interruption and plugin lifetime

Foreground process-group SIGINT must leave the stdio peer alive while an already
prepared terminal outcome drains. The transport isolates its child with setpgid;
worker cancellation does not close the host-lifetime pipe. Existing authority,
terminal budgets and refusal/retention behavior remain unchanged. Drain joins
execution and cleanup, stops and joins heartbeat, then sends deregistration before
manager shutdown closes the plugin. A stopped worker's pulse is removed immediately
only when that provider operation succeeds; crash recovery still uses expiry.
Expiry ends authority for the old attempt. The bundled allocation check
refuses replacement while an external-effect recovery decision is required or
held. Verified pre-entry or proven non-managed attempts can requeue under the
existing lease and process-drain checks.

The bundled plugin independently watches a read-only lifetime pipe established by
its host, including during initialization and synchronous requests. Host SIGKILL
closes the writer in the kernel on Darwin and Linux. Cancellation followed by the
bounded watchdog ends even an uncooperative plugin process. This does not infer
provider rollback, revoke authority locally, retry an unknown report, or prove all
helper descendants disappeared. See [stdio child lifetime](daemon-stdio-protocol.md#stdio-child-signals-and-host-lifetime).

## Scheduler frontier acquisitions

The scheduler frontier uses provider-issued token plus generation and a retained
acquisition UUID in the shared dispatch lifecycle ledger. It does not reuse a pool
queue token or create a second fencing owner. Its negotiated command and receipt
contract is documented in [dispatch submission journal](dispatch-submission-journal.md#scheduler-acquisition-effects).

`QueueLeaseOwner` freezes this capture before execution. Renewal keeps its existing
attempt lifetime cap, conservative acknowledgement deadlines and raw-EOF rules.
Loss stops local admission and conditionally notifies the provider using the
captured acquisition. Notification failure cannot restore authority: the provider
also refuses expired or replaced captures inside its writer transaction.

Simple progress is wrapped before fan-in with the immutable capture, effect ID,
owned session and local loss guard. Consumption checks loss again; a tracker
update follows provider acknowledgement and compares both acquisition and session.
Gated progress uses the same captured context and conditional tracker update.
Detached cleanup preserves the capture instead of looking up the latest task
holder. Neither stale terminal delivery nor stale progress can mutate a successor.

Release closes only the acquisition's attached session and makes the task
claimable under its existing policy. A later interactive claim on that same task
works through the public API while old scheduler captures remain fenced. Retained
heads and receipts are not pruned; the filed follow-up **Bound lifetime-retained
dispatch receipts, reservation tombstones and host journal rows** owns reclaim.

Process observation capabilities are attached per acquisition before workspace
or engine effects, including flat execution. An existing contextual observer
cannot be replaced by a pool factory; the ad hoc observer retains its own authority.
Final typed uncertainty travels with the Finished callback, independently of the
human diagnostic. Core's retained-evidence recovery interpreter supplies process
proof only: capacity admission and retirement still belong to the authenticated
provider's revision-fenced decision. A complete proof is distinct from the audited
waiver below; time passing or a shorter roster supplies neither authority.

## Audited process-hold release

An operator can explicitly waive one provider capacity hold whose process drain
remains unknown:

```text
weft worker release-hold HOLD_ID --expected-revision REV --reason TEXT [--request-id UUID] [--json]
```

Use the hold identity and revision observed in `weft worker list --output-format json`.
For a plugin-owned hold, the selected provider must declare `execution:process-drain-hold-v1`
for the command to send the RPC. The bundled local provider declares this capability for
its complete hold, listing, audited release and workspace-admission contract.

Before cutover, the core pool store keeps its own process holds. `weft worker list`
shows their blocking capacity and retained workspace debt with provider `pool`
so operators can identify which store owns the hold. `weft worker release-hold`
looks up the hold ID in the core store first, through a read-only connection that never
creates `daemon.db` or its pool catalog, so a hold the core store does not own keeps
routing to the plugin. The core release audit lives in `pool_process_recovery_operations`.

There is no automatic, age-based, bulk or force waiver of unknown process proof.
A later complete authenticated census is a distinct positive-proof exception,
using the hold revision and current acquisition-generation fences. A clock,
restart, worker disappearance or missing record cannot supply that proof. Local actor identity is
`uid:<effective OS uid>`, with source `local_os_project_owner`, read from process
credentials: by the provider for a plugin-owned hold, and by the CLI for a core-store hold.
No actor flag or request member exists.
A worker execution credential is insufficient authorization.

Reason and expected revision are required. A revision changed by a drain proof
or another release refuses without any mutation. A successful release records
one immutable audit for the hold, including actor, reason, revisions, operation
identity, provider time, retained evidence snapshot and queue effect. The snapshot records
its capture time separately from the original observation time. It explicitly
says fresh census is unavailable; capacity waiver is not process-death proof.
Checkpoints and dirty workspaces remain retained. The live worker's conservative
local concurrency permit is not remotely reset; a restarted worker uses the
provider's capacity accounting.

The command prints `release operation_id=UUID` to stderr before sending. Keep
that UUID, or supply `--request-id` yourself. If delivery or the response is
uncertain, retry **the identical request id, hold, revision and reason**. Exact
retry returns the saved receipt, including after restart or a later acquisition;
it does not release again. A new request against an already retired hold conflicts.
The same method provides the subsequent audit read without another mutation.

Text output is a summary line followed by the full audit JSON object:

```text
released hold=HOLD_ID revision=REV->NEXT queue_effect=EFFECT audit_id=AUDIT_ID operation_id=UUID replayed=BOOL
```

With `--json`, stdout contains one `{"audit":{...},"replayed":false}` result
and a newline (`replayed:true` on exact retry). Operational errors contain one
`{"error":{"code":"CODE","message":"SAFE MESSAGE","operation_id":"UUID"}}`
object and a newline; an invalid or unavailable operation id is omitted.
Syntax/flag errors report a safe diagnostic without promising JSON.

| Exit | Meaning / error code |
| --- | --- |
| 0 | Committed release or verified exact replay |
| 1 | Known rolled-back failure / `process_hold_release_failed` |
| 2 | Syntax or invalid intent / `invalid_arguments` |
| 3 | Provider unsupported / `process_hold_release_unsupported` |
| 4 | Hold revision or operation conflict / `process_hold_conflict` |
| 5 | Operator authorization required / `process_hold_operator_required` |
| 6 | Indeterminate transport, commit or receipt / `process_hold_release_outcome_unknown` |

`queue_effect=requeued` means one existing retained runnable row became eligible.
It preserves its run, admission key and dispatch identity; the ordinary allocator
alone creates the next acquisition attempt. Release never submits a dispatch or
creates a queue row. Concurrent polling and exact receipt replay cannot create a
second eligibility transition. A blocked, cancelled, failed or terminal row is
not reopened (`not_runnable`); other surviving task debt yields `still_held`.
An override does not make the retained workspace safe for persistent reuse.

### Retained workspace admission and hold discovery

Releasing capacity does not prove drain or make a retained project root safe to
reuse. A declared provider checks unresolved material holds before granting work
and again inside Ack, including Ack for a task already claimed by that worker.
The real dedicated provisioner requires this bound Ack admission on every
Provision. The host derives `process_drain_workspace=persistent_root` or
`lease_isolated` from its selected provisioner and sends the label only to the
selected declared binding. A missing profile does not refuse a peer by version;
it takes the conservative path when an actual retained-root hazard exists.

Persistent admission refuses equal, containing or contained retained roots,
including canonical symlink aliases, across tasks, workers and restart. Operator
release, age and directory cleanliness do not clear that material obligation.
The typed refusal is `WORKER_WORKSPACE_REFUSED`, with reason
`process_workspace_reuse_unproven`. Its remedy is exactly:

> select an existing isolated workspace policy and restart the worker; persistent reuse requires authorized complete census proof

There is no automatic policy substitution. The existing managed worktree or
tmpdir policy can supply a fresh isolated workspace. A successor checkpoint gets
its own invocation ledger; the original complete checkpoint remains on its hold
with its digest. Successor cleanup can remove only its own authenticated active
projection, and cannot delete the old inspection copy. Complete census proof can
clear a still-held acquisition through the revision-fenced command below. After
an audited capacity waiver, that command cannot clear the retained material.

A refusal WARN contains only provider, worker identity and public lease
fingerprint. Before a grant exists, the fingerprint field is empty. It carries no
lease token, generation, root, arbitrary cause or process evidence.

### Worker roster evidence

The new `EVIDENCE` column in `weft worker list` identifies the basis of each
`STATE`. The programmatic interface `--output-format json` returns the same verdict in `workers[].status` and
`workers[].evidence_level`.

| Evidence | State | Meaning |
|---|---|---|
| `verified_local` | `alive` | The process exists and its kernel start time and executable match the runtime registry entry. |
| `verified_local` | `dead` | The local check rejected liveness because the PID check failed, the process identity differed, or its identity probe failed closed. |
| `local_unverified` | `unknown` | The registry has an entry, but the platform cannot verify process identity. |
| `remote_reported` | `reachable` | The provider reports qualifying contact within its freshness window. |
| `remote_reported` | `stale` | The provider reports earlier qualifying contact that has aged beyond its freshness window. |
| `remote_reported` | `absent` | The provider explicitly confirms there is no active registration for this ID in the queried scope. |
| `remote_reported` | `unknown` | The provider's observation is inconclusive, missing, or unrecognized. Legacy values such as `healthy`, `unhealthy`, and `online` render this way. |

A local registry entry wins by opaque worker ID, including entries marked
`dead` or `unknown`. Fleet location comes from labels. A same-host label can
yield `location=local` with `remote_reported` evidence. A missing fleet ID
supplies no absence evidence. A failed fleet read warns on stderr and keeps the
local roster.

Roster verdicts describe a point-in-time observation. Detached startup
requires accepted registration and the parent's startup COMMIT. Dispatch
admission and the project worker pulse use separate checks. Stop, prune, and
hold-release operations use their own authorization and evidence rules.

For a declared provider, `weft worker list` requests the existing opt-in hold
listing. Text shows hold identity, revision, evidence and age, including orphaned
workers absent from the runtime registry. JSON includes the provider observation
time and `workers[].process_drains[]`. A valid releasable entry has
`state=held_unknown`, a nonempty `hold_id` and positive `hold_revision`.
`execution_correlation=unavailable` honestly omits `execution_id`; never require
an execution identifier to select a crash hold for release.

A malformed provider entry becomes a host-produced `invalid_entry` diagnostic at
its original array position, preserving valid siblings. Text says “invalid
process-drain entry; hold inventory incomplete”; JSON includes the fixed error
code and entry index. Stderr reports a fixed WARN with selected provider and
worker/entry indexes, without the bad payload or decoder cause. Exit zero means
the envelope was read and diagnostics rendered, not that the inventory is fully
healthy. A provider claiming to emit `invalid_entry` is rejected. Plain listing
requests keep their existing null request and unenriched response shape.


## Linux host identity provisioning

The Linux worker uses the first valid machine identity it can read, in this
order. The kernel boot ID and the engine's PID view are checked separately.

1. `/etc/machine-id`
2. `/var/lib/dbus/machine-id`
3. `/etc/weft/host-id`

The two system files accept 32 hexadecimal characters with surrounding
whitespace and allow distribution-managed symlinks. The operator file accepts
exactly 32 lowercase hexadecimal characters with one optional trailing LF.
Every candidate must be nonzero and resolve to a regular file owned by root
with group and other write permissions clear. For the operator file, Weft also
requires root-owned `/etc` and `/etc/weft` directories with those write
permissions clear and rejects symlinks at each component.

Have deployment tooling provision a persistent ID for each worker. Use a
root-owned `0755` directory at `/etc/weft` and a root-owned `0644` file.
A worker-specific image can carry its assigned file. With a shared image,
install the file at deployment or mount it read-only at `/etc/weft/host-id`.
Give replicas distinct IDs and keep the assigned value when replacing the
same worker. Use the provisioned file directly and let Weft derive the origin
digests. Weft only reads these files.

If all candidates fail, the native probe refuses with one
`native process host source unavailable` diagnostic listing each path and
its reason in order. The worker's lease and saved-binding refusal
(`native process origin unavailable: …`) and `weft worker recover-hold`'s
refusal, in text and in JSON `error.message`, carry that diagnostic verbatim
after their summary; their error kinds and exit codes are unchanged. A
malformed identity keeps the generic message. Use the reasons to restore the worker's assigned value
and correct its file format, permissions, or mount. Check the origin on the
pinned worker host in both the normal SSH execution session and the
recovery-only SSH session. Both sessions need the same identity files and
the engine's PID view. Keep the assigned value when introducing a higher
priority source. A different selected value requires re-enrollment for
future work. Existing holds retain their original recovery origin.

## Recovery census command contract

The host registers `recover-hold` with authenticated provider ports. The bundled
provider implements its durable record and transactional recovery handlers under
`execution:process-drain-recovery-v1`. The command requires that selected provider
capability; codec declarations and the core interpreter alone do not establish
support. Lease and saved-grant resolution also require it before any send or
engine effect. A declaring provider refuses workers without version/native-origin
selection before acquisition.

```text
weft worker recover-hold HOLD_ID --expected-revision REV [--request-id UUID] [--json]
```

Run it on the original engine host using the hold identity/revision from
`weft worker list --output-format json`. Native machine, census process view and boot identity
must match exactly within the same derivation version. A hold written under the
older Darwin boot-time derivation remains held when the current capture uses the
boot session UUID. It cannot authorize recovery census or establish process
death. Its capacity can be waived through the audited `release-hold` command.
Durable final Joined or NotStarted records must cover every launch. Missing
records, pending/running launches and sticky identity or visibility
uncertainty cannot be replaced by a later empty census. Classified whole-table
outage history can be superseded by complete proof, preserving its count and
provenance. A retained zombie descendant waits for absence. Proof does not resume
an engine, deliver a terminal report, remove a checkpoint or clean a workspace.
Other artifact, dirty-work and external-effect obligations retain their owners.

The request ID identifies the finish operation; begin has a deterministic UUID v5
derived from it. Before listing or sampling, an exact retry reads the immutable
finish receipt, then the begin receipt. A saved finish returns its original
accepted result, even after later campaigns or waiver. A saved begin without
finish means a sample may have been lost: it cannot authorize resampling.
The provider commits begin before one native census. Only its first non-replayed
ACK permits that sample. Finish records strengthened unknown history or complete
positive proof, fenced by the post-begin hold revision and the generation frozen
at begin. It cannot adopt a later generation. Pending observation has no timeout,
reset or automatic release; lost unrecorded observation retains the audited
waiver route. No local retry file or process-death assumption fills that gap.

A positive finish and `release-hold` compete on the same hold revision and shared
provider decision. One can retire capacity; the loser writes no receipt or
eligibility effect. Recovery does not insert a queue row or reopen a blocked or
terminal task. Unknown finish remains held. A waiver keeps process material
unknown; it is not relabelled as a census proof.

`--json` emits the actual finish receipt, including state, operation/census IDs,
revisions, queue effect, accepted evidence and replay flag. An unknown finish
prints that receipt and exits 1; it never reports begin as completed recovery.
Text output gives the same outcome summary followed by the full receipt. Errors
use the release command's structured error envelope and omit raw provider causes.
The finish operation ID is announced on stderr before mutation.

| Exit | Meaning |
| --- | --- |
| 0 | Complete positive proof committed, or that finish receipt replayed. |
| 1 | Held/ineligible outcome or known recovery failure. |
| 2 | Invalid arguments, revision or operation ID. |
| 3 | Required provider capability/method unsupported. |
| 4 | Hold revision, acquisition generation or operation intent conflicted. |
| 5 | Native origin capture failed, the origin derivation is incompatible, or same-version identities differ. |
| 6 | Outcome unknown or committed receipt output failed; retry the same intent. |

The exit-5 error kind is `process_recovery_origin_capture_failed` when the native
capture is unavailable, `process_recovery_origin_unverifiable` when the retained
origin uses an incompatible derivation, or `process_recovery_origin_mismatch`
when comparable origins differ.

There is no actor, reason, force, bulk or age flag. Complete proof is the only
census authority; the existing independently authenticated `release-hold` command
remains the only unproven capacity waiver. An automatic proof-only caller could
use the same protocol after deliberate review; this command introduces no boot
scan, timer or automatic census release path.

## Process-drain capacity ownership

A declared provider captures its hold policy at allocation. An unknown or absent
process drain on Fail, Escalate or lease loss preserves the acquisition debt;
crash expiry, scheduler reconciliation and cancellation preserve it before
retiring grant identity, including grants without completion locks. Held slots
count against the registered parallel limit. Age, expiry, restart and retry never
waive an unknown hold. The positive-proof exception is a complete authenticated
census under the recovery contract above, with the same revision/generation
fences; otherwise the hold persists until audited waiver. That recovery surface
is not supplied by the hold-only capability.

The worker also retains its local concurrency permit on unknown drain for a
declared binding. The new host cannot acquire or resolve pool work from a provider
without the required recovery capability. The core's historical undeclared-binding
settlement still warns with public provider/run correlation and the lease
fingerprint, never a bearer token or arbitrary process error; it supplies no host
grant fallback. Its runtime registry marker is only the latest local observation:
it is not durable provider hold inventory, a complete attempt history, remote
evidence or proof of death. Removing
a registry entry removes that marker; absence of a marker proves nothing.

## Report-only runtime observations

[Reconciliation](cli-json-output.md#report-only-reconciliation) uses
`daemon:reconcile-runtime-v1` on the authorized owner. The provider must
authorize each `reconcile_runtime_v1` read against the original snapshot.
It returns a runtime revision covering the current subject, runs, authority
facts and advice. The host checks for changes across source-side reads.
Missing capability, inconsistent evidence and unavailable required stores
yield `not_evaluated` with reason `runtime_unavailable`. An explicit
`applicability` of `none` requires no source reads.

The host looks up the expected admission in the source project's
`.weft/daemon.db`. A confirmed missing admission or an authoritative
provider report of an absent expected run yields `run_missing`. An
undispatched entity, a queue wait or a missing optional visit cannot
establish this. A matching outstanding continuation yields `run_parked`.
A prepared termination yields `terminal_unconfirmed` only with evidence
that the matching settlement remains outstanding.

Only in-flight acquisitions expecting a lease can report `lease_missing`,
`lease_fenced` or `lease_expired`. The existing ad hoc issuer checks the
grant and generation under continuity validation. For pool runs the provider
reports the lease disposition using its own clock. The latest visit alone
cannot establish loss. Termination and ordinary release suppress lease
findings. A report never proves process death, frees capacity or authorizes
a retry.
