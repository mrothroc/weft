# Local design attestation

The local design-review pipeline runs deterministic structural and security
heuristic checks. It judges no content, supplies no quality score and never
changes a task or design. A passing result is a prerequisite for independent
review, not permission to implement. For retained task results, see
[independent code review and landing](code-review-invocation.md#attest-and-land-a-retained-task-result-on-weft-local).

## Reviewer of record and tool surface

An orchestrator or human submits the review verdict through the plugin-owned
`designs` tool, action `attest`. The orchestrator is the reviewer of record when
it submits under its identity; it may obtain the content review from an
independent reviewer agent. The submitted identity must itself be independent.
The local plugin contains no LLM and does not authenticate aliases or verify
that an external review actually occurred.

```sh
weft designs review --task-id "$TASK_ID"
weft designs attest --task-id "$TASK_ID" \
  --structural-review-id "$STRUCTURAL_REVIEW_ID" \
  --reviewer-id independent-reviewer --reviewer-kind agent \
  --verdict APPROVED
```

`task_id`, `structural_review_id`, `reviewer_id`, `reviewer_kind` and `verdict`
are required. Reviewer kind is exactly `agent` or `human`; verdict is exactly
`APPROVED` or `NEEDS_REVISION`. Identities are trimmed, opaque and case-sensitive.
Reviewer identity must differ from the recorded design author and any retained
`task.claimed_by`, even when the task's current status is not claimed. Blank
recorded authors cannot receive a new attestation. Refusals name
`reviewer_not_design_author` or `reviewer_not_task_claimant` separately.
Independent human attestation is the sanctioned non-agent review route.

Null, empty arrays and omitted findings count as absent. APPROVED defaults
to `[]`; NEEDS_REVISION requires nonempty
findings with nonblank messages. MCP accepts a `findings` array or
`findings_file`; CLI uses `--findings-file` or inline `--json`. When inline
findings are null or empty, `findings_file` alone supplies the findings. Nonempty
inline findings plus a file, unknown fields and malformed findings are refused.
A findings
file is read on the plugin's machine, resolves inside the configured project
root, must be regular and contains one JSON array of at most 256 KiB. The actual
open is confined with `os.OpenRoot`. Severity and action-class enums and all
accepted finding fields are pinned by `schemas/full/designs.json` and the typed
handler/service validation.

CLI flags and help come from that schema through the existing plugin proxy,
with no host SDLC command. The repository schema generator writes the advertised
schema and parameter-consumption inventory. Handler failures use the existing
INVALID_PARAMS, FORBIDDEN, CONFLICT, NOT_FOUND and INTERNAL envelopes; service
refusals additionally expose `Details.rule`. Normal command failure exits with
the existing proxy's nonzero exit contract; help succeeds without dispatch.

## Artifact binding and allowed source states

Structural review returns its persisted `structural_review_id` and
the current `design_revision` it checked. The revision pairs the stored content's
SHA-256 (`content_sha`) with fixed-width `design_updated_at`. Attest takes the
`structural_review_id`, which must name the latest passing
structural attempt for the current artifact and revision. Missing, failed,
incomplete, foreign or stale receipts cannot authorize either verdict. A new
content replacement invalidates permission even if the bytes are identical.

A new submission requires a stored draft and an unlocked task in needs_design,
design_ready or a design-phase claimed state. Claimed requires current-cycle
needs_design history with no subsequent implementation start. Other states are
refused with `attestation_source_state`, naming task/design state and lock.
Submission cannot bypass dependency, workflow or release prerequisites.

APPROVED is immutable for a revision: only an exact normalized retry succeeds.
Such a retry may occur after ordinary advancement, rechecks current reviewer
independence, and refuses cancelled or locked tasks. Negative identical retries
are idempotent; different negative feedback appends a record, and a later
APPROVED submission may supersede negative feedback. A new revision begins a
new review cycle. The latest attestation is authoritative; a stale or negative
record never falls back to an older positive.

## Atomic mutation and read contracts

`DesignAttestationService` owns one real SQLite transaction spanning design
status, attestation insertion, typed task transitions and mandatory status
history. APPROVED changes the design to approved and moves the task to
ready_for_implementation through existing legal intermediate edges. A claimed
design-phase task passes through needs_design and design_ready. NEEDS_REVISION
leaves the draft unchanged and returns the task to needs_design; an already
needs_design task requires no fake transition/history. Claims and assignments
are preserved. Any write, history, policy or commit failure rolls everything
back.

`TaskTransitionCommand.RequireAudit` is opt-in. It rejects SkipAudit and missing
transaction/audit/policy bindings, propagates history failures and rebinds
configured policy and definition readers to the transaction. Omitted/false
retains ordinary best-effort auditing. Task rows still use the existing typed
command and private compare-and-swap path.

Migration 58 adds `design_review_attestations` and
`design_approval_grandfathers`. The optional repository reader contract is
GetDesignAttestation by ID, GetLatestDesignAttestation by design ID and paged
ListDesignAttestations. Ordering uses persisted sequence, not clock ties. Only
a transaction handle advertises CreateDesignAttestation. The rows persist
reviewer identity/kind, verdict/findings, reviewed revision, structural receipt,
author/claimant snapshots and applied design timestamp. Root/lazy stores expose
readers and a real WithDesignAttestationTx capability.

The canonical `designapproval.ResolveCurrent` reader validates the current
artifact, latest evidence and linked receipt. Runtime implementation-entry
preconditions, service/embedded transition projections and reconcile consume
it. Projection score is only an internal binary permission adapter to the
existing transition gate, never a local content-quality score. Reconcile is
read-only in both compatibility modes and cannot repair partial approval or
move lifecycle state. Reader errors fail closed.

In weft-local, `designs get`, each `list` item, `get_by_task`, design-based
`status`, `update`, and `attest` return `design_revision` for the current stored
design represented by the response. `approval_revision` identifies the revision
named by the returned attestation, legacy grandfather snapshot, or operator
override. It is `null` when no such evidence is returned. Evidence objects also
carry their own `approval_revision`. Approval can advance the design's update
timestamp while preserving the evidence revision. Editing the design invalidates
prior approval, and `approval_valid` remains the read-back permission indicator.

Design-based `status` and `get_by_task` also return `structural_review` with
`reviewed_revision` when a matching receipt is available. This can be the
original structural revision linked to a valid attestation. Async session-only
status remains a structural session poll.
Plan DesignCoverageGate is an advisory description/dependency-fan-out check;
it reads no approval evidence and does not grant implementation permission.

## Migration-time grandfathering

The operator's cutover decision preserves qualifying in-flight historical work.
Migration 58 evaluates eligibility once, persists a cutover marker and snapshots
permission as `approval_source=legacy_grandfathered`. Fresh stores record fresh
mode with no enrollment. Reopen, post-upgrade promotion, manual approval and
imports never enroll new rows.

Direct qualifying statuses are ready_for_implementation, in_progress, verified,
reviewing and completed. Claimed, blocked, waiting_for_human and escalated need
current-cycle history witnessing readiness or later work after the last reset.
Other statuses do not qualify. Every enrolled task also needs an approved
nonblank design and an old generic approved design-review row with no typed
structural/override/unknown evidence kind. A qualifying phase without those
artifacts remains unapproved and needs attestation. Malformed candidate evidence
fails migration rather than inventing permission. Legacy blank authors may be
preserved; no reviewer identity or judged content is invented.

The separate snapshot pins design ID, author, content hash and updated instant,
legacy review ID, task status/version at cutover, any phase witness and cutover
metadata. Original task/design/review/history rows remain untouched, including
completed history. New metadata uses canonical timestamp encoding of the parsed
instant, preserving the original historical timestamp spelling. A replacement,
edit/revert or new entity invalidates the snapshot permanently for that revision.
Consumers validate the saved snapshot, never current-phase eligibility.

## Audited operator override

In weft-local, when independent review is unavailable, an operator can approve
the current stored artifact with a named approver and a specific reason.

```sh
weft designs update "$DESIGN_ID" --status approved \
  --approver "$OPERATOR_NAME" --override-reason "$REASON"
```

The plugin records the declared name, reason, local OS account and exact design
revision in an immutable override receipt. Task and design writes commit with
the receipt. Managed dispatch ownership blocks the command, including when the
caller launches another CLI process for the held task. Local processes can share
an OS account, so the UID does not establish which human issued the command.

Read the result using `designs get`, `designs list --json` or `designs status`.
A valid override reports `approval_source=operator_override`. It satisfies
`approved_design_if_required` and is recorded at implementation entry and
completion. Release deploy reports the recorded exception separately and still
requires its independent release evidence. An authorship handoff grants no
design approval. Old approval status with no receipt, attestation or pinned
grandfather evidence grants no permission. To obtain ordinary approval, use
`weft designs review --task-id <task-id>` followed by independent `weft designs attest`.

Tests pin both identity checks independently, source/revision/retry semantics,
every transaction write stage, required history and unset-flag behavior, actual
v57 upgrade enrollment and public cutover read-back. The real MCP runtime test
covers structural review, self-refusal, independent attestation, readiness and
claim/start. Isolated mutation copies retain red failures and byte-identical
restoration receipts. Runtime e2e cost must be measured before final integration.

## Dispatched independent reviewer

The stock workflow also supports a [dispatched reviewer stage](independent-design-stage.md).
Its plugin hook uses the same attestation transaction, canonical independence and
revision checks with a private live-acquisition/RunState proof. Public locked-task
attestation remains refused. The author retains the claim and completion lock;
the reviewer receives only a host-issued stage effect principal after an observed
fresh native invocation. This makes no filesystem or credential isolation claim.
