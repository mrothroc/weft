# Dispatch submission journal

Pool enqueue and redispatch use one guarded submission path. The host retains
preparation, immutable admission and invocation intent in the project's
`.weft/daemon.db`; the selected provider owns durable session reservations,
lifecycle receipts and queue acceptance. Each domain effect and its receipt share
one provider transaction. Queue insertion, acceptance receipt and session transfer
also commit together. An acknowledgement lost between the two databases is
reconciled from provider evidence after restart, without operator action.

Before any affected preparation, the host requires both `run_contract` and
`dispatch-lifecycle-receipts-v1` with all declared methods, matching durable
namespace and atomic acceptance/exclusive session ownership. The v2 lifecycle
result advertises guarded modes. Fresh push requires `push` before the host
creates a prompt task, intent, reservation or upload. Unadvertised push returns
`dispatch_mode_unsupported`. During the coordinated provider rollout a valid
v1 result can still serve poll and retained operations. See the
[guarded lifecycle receipt contract](daemon-stdio-protocol.md#guarded-lifecycle-receipt-contract).

Missing or partial receipt support returns `provider_lifecycle_receipts_required`
before creating work. There is no legacy negotiation flag or task-ID mutation
fallback. A retained occurrence
includes its frozen identity and the `weft dispatch-recovery` path in the refusal.
Upgrade compatible host and provider releases together, quiesce old writers and
restart their processes. Affected pool submissions stay refused until the selected
provider implements the complete contract; coordinate alternate provider rollout
before enabling them.

## Preparation and ownership

The host records preparation intent before `work_session_reserve`. The provider
returns a durable preparation ID, session and private ownership token. Distinct
preparations for the same task/root cannot share or steal the live reservation.
Exact reserve replay returns the original identity, including after reply loss.
Unpublished cleanup uses `work_session_release` with the exact preparation,
session, token and namespace. Release and session closure co-commit; a retained
released tombstone prevents late reserve from creating a replacement session.

Only the holder of the exact preparation, session, private ownership token and
provider namespace may release an unpublished preparation. The provider checks
that ownership inside its writer: preliminary release never closes a bound or
accepted session. A successor reservation after release has independent identity
and authority; replaying the old release or presenting its token cannot release
the successor.

Host publication atomically attaches the reservation to its frozen run.
Publication and preliminary release cannot both win. Once published, cleanup must
use fenced lifecycle abandon, and acceptance transfers ownership to the exact
queued run. Ordinary task cascades preserve reserved/bound sessions across all
roots. Reopened task ownership excludes competing lifecycle/deletion writers;
restoration clears only its own task owner. Abandon closes only its exact session,
retires its reservation and frees its slot in the same transaction as the closure
receipt. Accepted workers adopt only their authenticated queued run's session.

Fresh enqueue requests validate caller provider options before task creation,
reservation, upload or admission publication. Caller options must have at most
64 entries, nonempty UTF-8 keys of at most 128 bytes, UTF-8 values of at most
16 KiB, and a queue-encoded size of at most 64 KiB including JSON escaping.
The host also refuses case-folded key aliases.

For a push upload, the frozen request records the workspace URI, checksum and
merged opaque provider options together before guarded submission. An authorized
resend uses the original journaled request. A failure before publication can
require a fresh upload. Recovery views and audit display snapshots omit provider
option keys and values. Replay uses the original stored request bytes without
revalidating caller options. Request digests and stale-snapshot fencing also
use the original stored request bytes.

Ownership and handle tokens are private authority: never include them in errors,
logs, inspect output or public outcomes. Lifecycle calls install private diagnostic
routing before Send; the selected transport suppresses raw progress/stderr for
its remaining lifetime, including replacement startup.

## Reconciliation and fencing

The host persists a monotonically increasing occurrence epoch/claim before opening
a provider handle. A provider writer checks binding, namespace, generation and
handle token inside its transaction, before duplicate lookup or effects. Delayed
old open/apply/enqueue cannot overwrite newer authority. Epochs survive candidate
replacement; receipt identities and their original applied generation are immutable.
Host acknowledgement separately checks its current epoch, candidate/effect binding
and operator-recovery generation.

Under that current fence the host reads one strict provider snapshot and settles
matching receipts. No current task status, queue absence or session metadata can
substitute for a receipt.

| Durable provider evidence | Host retry action |
| --- | --- |
| Reopen | Acknowledge the exact command; continue the same run/session without another reopen. |
| Rejection seal | Prohibit acceptance of that candidate; reconcile any earlier reopen before compensation. A fenced absent reopen becomes `not_applied`, not an applied acknowledgement. |
| Restore | Acknowledge the original transition; leave the same escalation pending and proceed to abandon. Preserve every reserved/bound session during the cascade. |
| Abandon | Verify exact preparation/run/session, abandon effect and closure; acknowledge rejection without End/rebind/release. A terminal open permits receipt recovery without reviving its session. |
| Acceptance | Settle the frozen accepted run/key/request/time without enqueue, restore or abandon, even after queue pruning or ordinary task terminalization. |
| No acceptance after pending/unknown invocation | Preserve uncertainty; absence alone never means rejection. Resend only the original request under the unchanged dedup attestation/namespace and current fence. |

Each actual queue invocation has a distinct durable intent before Send.
`ClassifySubmission` retains accepted/rejected/unknown vocabulary. Acceptance wins
across invocations; an earlier pending/unknown invocation prevents rejection
compensation. A later definite refusal cannot erase earlier exposure. The provider
returns a closed, strictly correlated `dispatch_admission_policy_refused` only for
its current invocation; generic CONFLICT and malformed/unproven error details stay
unknown. Original error-envelope bytes must validate before normalized details
can authorize a definite rejection.

First acceptance checks current provider task eligibility/holds in the queue
writer. If ordinary terminalization commits first, acceptance refuses without
queue/receipt/transfer and authorized rejection cleanup leaves that task state
untouched. If acceptance commits first, later ordinary terminalization closes its
still-active transferred session atomically, including before worker acquisition.
Historical acceptance replay precedes today's task policy and session-liveness
checks; queue reaping is not responsible for closing that session.

A definite rejection is sealed before restore/abandon. Enqueue keys stay terminal.
Fully compensated redispatch may create a new run/session/provider key with a
predecessor link under the same occurrence key. Accepted work is never compensated.
Accepted local escalation resolution and its journal acknowledgement share the
escalation owner's transaction on the same physical daemon database: a crash
leaves both pending or both durable. Retry never resolves an accepted occurrence
through two independent writes.

## Retained evidence and growth

The host owns `dispatch_admissions`, `dispatch_enqueue_submissions`,
`dispatch_enqueue_attempts`, `dispatch_preparations`, `dispatch_provider_handles`,
`dispatch_provider_evidence`, `dispatch_admission_session_fences`,
`dispatch_admission_recoveries` and `dispatch_placement_terminal_observations`.
The observation table retains the host's verified attribution and receipt digest
for each settled terminal report it observes from a named placement provider.
These tables use host-owned schema markers independent of plugin schema versions.
Historical retirement markers migrate atomically into session fences. Old records
are never assigned invented tokens or provider receipts, and legacy uncertainty
remains inspectable/refused.

The provider retains reservation/tombstone rows and immutable per-run/per-kind
receipts for the authority's lifetime, independently of task/queue deletion. There
is no safe TTL or authorized compaction/deletion policy. Let H be durable host
preparation intents, P provider grants, C published candidates, O distinct fenced
occurrences and I invocation intents (including sends that never happened).
Provider reservations are at most P; lifecycle receipts at most 5C; current handle
rows at most O, with at most one task owner per task. Host preparations count H,
not P: pre-send failures and busy/namespace refusals can increase H while P stays
zero or unchanged. Conforming host-mediated grants satisfy P <= H. Invocation and
operator audit history grow separately with I and recorded operator actions.

Exact-ID replay returns the original evidence without appending rows. These are
logical cardinality bounds, not bounded lifetime disk usage: H/P/C/O/I grow with
distinct operations, payload sizes vary and SQLite pages/WAL add overhead. The
isolated `TestReceiptRetentionAccountingRealProvider` workload reports separate
host/provider rows, phases, page/freelist/WAL bytes, input sizes and elapsed time,
including H > 0 / P = 0, release tombstones, rejection, lost acknowledgement and
successful exact replay. It does not establish a universal byte-per-row bound.

## Recovery command

Every `weft dispatch-recovery` verb requires an explicit actor and an existing
journal. Inspection and the two effect recovery steps work offline. Only
`settle-refused` contacts a provider.

### Unknown enqueue with no lifecycle effects

When inspection shows a `refusal_hint`, the local record qualifies for a
provider check. Use the same root, exact key and run, and scope if needed.

```sh
weft dispatch-recovery settle-refused --root "$root" --admission-key "$key" \
  --run-id "$run" --actor "$actor" --reason "Close the refused enqueue"
```

The reason is public audit text. Keep secrets out of it. The pinned provider
must confirm a [final refusal](daemon-stdio-protocol.md#optional-dispatch-refusal-read)
with inactive session and lease. An unsupported provider, missing history,
changed authority or uncertain activity leaves the occurrence unresolved.
Check the original provider and retry with the same selector when proof is
available. There is no operator evidence override.

Success seals the rejection without invoking compensation. The original
attempts remain unchanged. If the reply was lost, inspect for a `complete`
audit event with evidence operation `settle-refused` and the decision digest.
Repeating settlement on a sealed row refuses. Quiesce and upgrade old writers
before use so all clients respect this terminal marker.

### Uncertain lifecycle effects

Receipt-capable occurrences automatically reconcile a lost acknowledgement under
a fresh provider fence. Operator recovery remains for legacy uncertain effects,
unavailable/inconsistent evidence, changed authority/namespace or an explicitly
started recovery. Those cases retain the typed **occurrence needs operator
recovery** refusal, frozen identity and command name. Use the following procedure
only after independently establishing the required facts.

A refusal names this command only when `begin` can accept it, which needs an
uncertain effect in `intent` state. Accepted redispatch resolution can fail
before its resolve intent is journaled: the escalation owner lacks atomic
settlement, it opens a different `daemon.db`, or the frozen request does not
describe a redispatch of its escalation. Nothing is uncertain then, so `begin`
would refuse. The host instead returns a typed resolution-precondition refusal
(`atomic_resolution_unavailable`, `escalation_database_mismatch` or
`frozen_request_inconsistent`) whose remedy says what to correct (restart the
daemon with an atomic escalation owner on the same `daemon.db`), after which
the same admission key settles. An inconsistent frozen request has no such
remedy and is reported as a defect. A resolve intent left by an earlier attempt
is uncertain and still routes here.

1. Run `weft dispatch-recovery inspect --root /absolute/project --admission-key KEY
   --run-id RUN --actor OPERATOR`. Add `--scope SCOPE` if required. The JSON shows
   the frozen binding, effect IDs, exact command digests, current generation,
   recovery ID, plan and audit. Inspection appends only an audit event with actor,
   canonical timestamp and exactly the displayed snapshot; admission, effect,
   generation and plan state are unchanged.
2. Independently stop old clients and verify that their provider requests have
   drained. Inspect the provider's actual session/task/escalation state against
   the displayed commands. A local file lock does **not** prove a remote request
   has stopped. If those facts cannot be established, keep the inspectable hold.
3. Run `weft dispatch-recovery begin` with the same selector and actor, and
   `--expected-plan PLAN`. Under the journal's lifecycle lock it checks the exact
   current binding/plan and an eligible uncertain lifecycle effect, advances the
   generation and records a new recovery ID. It fences cooperating stale handles.
4. Write the versioned JSON evidence below using the returned identifiers. Then
   run `weft dispatch-recovery complete` with the same selector and actor,
   `--recovery-id ID --evidence-file /absolute/evidence.json`. Completion verifies
   the generation, plan, namespace, exact effect token/digest and explicit drain
   assertions. `applied` records an operator-confirmed acknowledgement;
   `not_applied` permits a new normally fenced effect. Complete without begin or
   with a stale generation refuses. Exact repeated completion is audited and
   idempotent. Partial adjudication retains recovery mode until every uncertain
   effect is covered.
5. Retry normal dispatch with the original admission key. Acknowledged reopen
   continues the original candidate; acknowledged rejection compensation allows
   fresh redispatch. Accepted resolution recovery retains the accepted identity.

Example evidence (use actual values from begin; include only uncertain effects):

```json
{
  "version": 1,
  "recovery_id": "ID",
  "generation": 1,
  "plan": "PLAN",
  "reason": "Provider session independently confirmed abandoned",
  "provider_namespace": "RECORDED_NAMESPACE_OR_EMPTY_IF_UNEXPOSED",
  "reference": "Operator investigation record",
  "clients_stopped": true,
  "requests_drained": true,
  "session_live": false,
  "escalation_pending": true,
  "effects": {
    "abandon": {"id": "EFFECT_ID", "digest": "COMMAND_DIGEST", "result": "applied"}
  }
}
```

Applied reopen with a session requires `session_live: true`; applied restoration
requires `escalation_pending: true`. Never attest a live session if it has been
abandoned. Every inspect/begin/complete stores actor, timestamp, displayed facts
and supplied evidence in the immutable audit; inspect output includes them.
These are human adjudications, distinct from automatically reconciled provider
lifecycle receipts. Active operator recovery prevents automatic effect settlement
until its required adjudications complete.

## Inspection and client status

Inspection freezes the per-invocation ledger (token, run, request digest and
outcome), ordered by token, in the same transaction as the admission and effect
snapshot. Both the audit's displayed facts and the recovery plan digest include
that ledger. New or changed attempts invalidate an earlier plan. Re-inspect after
upgrading a host before beginning or completing an operator recovery.

`submission_accepted_settlement_pending` means the provider accepted but its host
journal settlement could not be acknowledged. Preserve the same admission key to
reconcile it; the session remains transferred. It is never a rejection.
`occurrence_needs_operator_recovery` distinguishes lifecycle adjudication from
queue uncertainty and preserves the actual accepted/rejected/unknown submission
disposition and frozen run/session identity. Use the named recovery command.

Local lifecycle serialization uses a **bounded set of 1024 stripes**, selected
from the persisted `(authority_scope, operation_key)` tuple in the journal. The
scope already includes the journal authority and operation kind. Hash the JSON
string tuple `["dispatch-lifecycle:v1", authority_scope, operation_key]` with
SHA-256, interpret its first eight bytes as an unsigned **big-endian** integer,
and take it modulo `LifecycleLockStripes` (1024). The filename is
`dispatch-lifecycle-<stripe>.lock`, with four lowercase hex digits (`0000` through
`03ff`), beside the journal. Run ID, recovery
generation, session, model and input digest are excluded: retries and replacement
candidates must retain the same owner. An explicit admission key and the default
task/escalation key are different journal admissions; their same-task conflicts
still meet the provider's reservation and task ownership checks.

Lifecycle, preparation and scheduler-submission locks use
`pathutil.OpenOrCreateRootFile` to open existing files, create missing files
exclusively and reopen a competing creator's file once, without replacing an
existing lock inode. Effect admission and lock authority remain with the
existing owners.

Submission, resolution, rejection cleanup and both recovery operations use this
same stripe owner. Different persisted occurrences may collide; collision only
serializes their ownership and never merges journal identity or recovery scope.
Recovery first resolves a unique persisted selector in a read transaction and closes it before attempting the file lock. Under the lock,
its existing writer transaction reselects the exact run and compares the captured
binding, plan, generation, recovery ID, invocation ledger, provider fence and
evidence. A changed or replaced selection refuses; recovery never redirects to a
successor. Audit-only inspections do not change that authority snapshot. No
SQLite writer is held while waiting for a stripe owner. Successful event
subscription runs after settlement and outside ownership, once per successful
Submit, including acknowledged replay.

Cross-occurrence state retains its existing protection; narrowing the file owner
does not change these transactions:

| State or competing effect | Protection |
| --- | --- |
| Provider epoch high-water and current handle | Persisted conflict key `(authority_scope, operation_key)` and fenced updates in `BEGIN IMMEDIATE`; exact generation/claim/handle checks before settlement. |
| Shared journal metadata, admission publication and session binding | Existing `BEGIN IMMEDIATE` transactions, unique bindings and compare-and-swap checks. |
| Issuer initialization and schema/migrations | Initialization under the existing SQLite writer transaction, including preparation paths outside lifecycle ownership. |
| Plugin dispatch reservations and task mutation | Provider writer transaction, exclusive task/root reservation and task-owner guards; typed task mutations retain `updated_at` CAS and required audit/receipt co-commit. |
| Cleanup, release, retirement and deletion | Exact preparation/session/token/namespace or fenced run/effect authority; provider writer guards prevent releasing another reservation or deleting an owned task. |
| Local escalation resolution and acknowledgement | The escalation owner's single borrowed transaction commits the resolution and exact journal acknowledgement together. |

Each owner uses a stable file with `flock` on Unix and a nonblocking exclusive
`LockFileEx` byte-range lock on Windows. Closing the owning handle, including
process exit, releases the lock (Windows release may complete asynchronously).
Other platforms refuse explicitly. Files are **never unlinked during operation**:
replacing the inode could admit two owners. Stripe files are created lazily and
never deleted: this protocol creates at most 1024 filenames per journal directory.
For 24 uniformly hashed concurrent occurrences, the expected number of colliding
pairs is `24*23/(2*1024) = 0.26953125`; the birthday approximation gives
`P(any collision) ≈ 1-exp(-0.26953125) = 23.6%` (about 24%). A two-way collision
adds roughly one holder's duration to the other request rather than serializing
all 24. Longer holds or multiple colliders can still exhaust the unchanged five
seconds; the timeout remains a real refusal, not a fairness or latency guarantee.
The lock coordinates local clients; it never proves remote drain.

**Upgrade requires quiescing old writers and restarting all host and recovery
clients.** Older directory-global `dispatch-lifecycle.lock` owners and the
previous full-hash occurrence filenames do not coordinate with these stripes.
Changing the stripe count, encoding or byte order likewise requires this cutover.
There is no shared legacy-lock bridge and
mixed-version concurrent writers are unsupported, consistent with the upgrade
contract above. The five-second acquisition wait and ten-millisecond polling are
unchanged; same-stripe acquisition is not FIFO.
Finalization closes its prepared handle once; retry any incomplete durable phase
through a fresh preparation with the same admission key.

## Scheduler acquisition effects

The provider's dispatch ledger also owns the closed `task_execution` authority
variant. This variant has no fabricated submission run, preparation or reservation.
The submission v1 method roster, receipts and session-transfer contract stay
unchanged. Both variants use `dispatchCurrentAuthority`, the existing serialized
writer, private transaction proof, receipt replay lookup and receipt insertion.

Before leasing, a scheduler host requires `scheduler_lifecycle_contract` with the
`scheduler-acquisition-effects-v1` marker, atomic effect receipts and acquisition
bound progress. A grant carries its task, root, provider namespace, acquisition
UUID, opaque token, checked generation and provider expiry. Requests missing that
complete capture fail closed. An actor label is never acquisition authority.

The provider reserves the SQLite writer before sampling its clock. New effects
require exact current identity, a live scheduler head, the recorded task claim,
and no competing execution hold; `now == expires_at` refuses. Current identity
is checked before receipt lookup, including replay. The domain effect, required
audit, exact attached-session closure, terminal head settlement and immutable
receipt commit together. Same-current-head terminal replay and Ack are historical
bookkeeping; Ack cannot manufacture a terminal effect. Old progress receipts
cannot admit progress after loss or replacement. Failure diagnostics obtain a
fresh admission through the same owner and never append on a fencing refusal.

Complete, Fail and Escalate are composite commands on `scheduler_lifecycle_apply`.
Escalate commits the existing delivery outbox with its pause and receipt; the
shared outbox recovery/delivery helper resumes after a crash. Hydration and marshal
rollback use conditional Nack with the full granted acquisition, including when
another attempt has already acquired the task. Timeout/reaper recovery discovers
persisted heads and rechecks current authority inside that same writer.

While the current head is scheduler-owned, acquisition-less public lifecycle
writes and append-only progress inserts refuse, including matching `daemon`
labels. Safe release sets the holder to none while retaining its generation and
history. A legitimate interactive claim then uses existing public policy and
atomically rotates that head into a new interactive epoch; public progress,
completion and release remain available on that same task. Its historical
scheduler capture still refuses. No offline override, claimant-label exemption,
or permanent ever-scheduled restriction exists.

Evidence remains lifetime-retained. Exact effect-ID replay adds no receipt row;
new effects and reservation tombstones are not reclaimed here. Reclaim belongs
to the filed follow-up **Bound lifetime-retained dispatch receipts, reservation
tombstones and host journal rows**. This is no TTL or bounded-retention promise.
