# Stage artifact hooks

ADR [0023](../adr/0023-engine-artifact-write-authority.md) makes the runner the
artifact publisher. Engines write declared workspace files and exit. Core treats
both content and plugin lifecycle policy as opaque. This declaration limits what
the runner trusts and forwards; it does not isolate the engine's filesystem or
remove credentials from its environment. Environment allowlists, TaskToken scope,
filesystem isolation and credential-scan wire-or-delete remain in Stage execution.

## Workflow declaration

A nonterminal work state pairs `outputs` with `artifact_hook`:

```yaml
outputs:
  - name: report
    path: .weft/artifacts/report.md
    media_type: text/markdown
artifact_hook:
  version: 1
  handler: example.store_review
  params: {category: proposal}
```

`core/process/definition_artifacts.go:ValidateArtifacts` validates both direct
parsing and loaded definitions. Names and paths must be unique, with no overlapping
paths. Paths are literal, canonical, workspace-relative descendants of the reserved
`.weft/artifacts/` prefix. Traversal, absolute paths, backslashes, NULs and expansion
syntax are refused. Hook parameters have string keys and values. Unknown nested
fields and null declarations are invalid. Output-count limits are defined by
`process.MaxOutputArtifacts`.

The Linux/Darwin collector in
`core/executor/artifact_files_unix.go:PrepareArtifactFiles` pins the workspace and
parent descriptors before execution, opens every component without following
symlinks and removes only prior declared single-link regular files. Each visit has
fresh slots. After successful joined `RuntimeEngine.Execute`, `ArtifactFiles.Collect`
checks directory identity, regular-file/link identity and read stability, freezes
bytes and computes digests. FIFOs and other special files cannot block collection.
UTF-8 content must contain a non-whitespace character. File and aggregate byte
limits are defined by `executor.MaxArtifactBytes` and `MaxArtifactBundleBytes`;
actual encoded request/receipt limits use `MaxArtifactWireBytes`. No partial bundle
is published. Other platforms refuse with `ARTIFACT_PLATFORM_UNSUPPORTED`;
[ADR 0024](../adr/0024-stage-artifacts-unix-only.md) records retaining this
restriction and the execution-support and behavioral-evidence criteria for expansion.

## Additive selected-owner protocol

The selected daemon owner declares `execution:artifact-hooks-v1` in its daemon
component capabilities and negotiates `artifact_hook_contract` through the existing
pinned daemon route. `daemonproto.ArtifactHookContract` advertises version, support
and callable handler names. This is the `execution:artifact-hooks-v1` contract;
a missing declaration or callable handler is not a successful publication.
`runcomposition.artifactDeclaration` reuses the selected component binding and
its restart-required validation. A callable method without the static declaration
is refused. No alternate capability owner, CLI or MCP fallback is attempted.

`executor.ArtifactHooks` exposes `Contract` and `Invoke`. Invoke carries a versioned
`ArtifactRequest` with phase `prepare`, `publish` or `read`, opaque hook identifier
and parameters, stage binding, deterministic operation key and sealed input digest.
`daemonproto.DecodeArtifactRequest` validates the envelope at the plugin ingress.
The existing task-coordination command gains optional `artifact` input and receipt
fields, and the negotiated `artifact` operation kind. Legacy absent fields retain
their encoding. Both processes use the shared closed decoders. The protocol is
additive; peers without the new contract refuse before an engine executes.

The binding captures run, attempt, generation, task, executing actor, workflow
hash, stage and visit. The author actor comes from trusted `RunStateContext.AuthorRef`. A restricted
independent-stage actor instead comes from its admitted stage principal and
observed invocation. The taskcoord adapter
checks it against its authenticated task attachment, and the plugin checks that
attachment under the active native task fence. Workflow parameters and engine
content cannot supply another author. This preserves ADR 0001 Amendment 4:
“the executor claims: a coordinator pre-claim does not fail the check, it removes
its subject.” Publication cannot replace the executing actor with a coordinator.

Prepare acknowledges an absent stored artifact or the exact mutable revision to
replace. Publish carries the complete frozen named bundle and expected revision.
The host journals the exact intent before calling the plugin. The plugin keeps its
native task fence through storage, review, checked lifecycle mutation and receipt
commit. The acknowledgment echoes the operation, input digest and stage binding,
returns a stored reference/revision and review outcome, and explicitly acknowledges
that the lifecycle was satisfied with durable receipt evidence. A log entry or a
successful storage call alone does not acknowledge a lifecycle transition.

Review outcomes are `pending`, `approved` or `revision_required`. Core does not
infer approval from storage or structural success. Acknowledged revision feedback
uses the same author-visit revision budget as gate feedback. The runner persists
the receipt in the existing RunState completed-visit output before dependent work.
A publication with an uncertain outcome or mismatched acknowledgment requires
inspection of its exact operation receipt; it is never blindly resent.

Read requires an exact stored reference and revision and returns canonical stored
content with matching identity. Stale revision requests refuse rather than reading
latest silently. The [independent attestation stage](independent-design-stage.md) consumes this
operation through a restricted, transaction-fenced locked-task adapter. A revised design requires a
fresh independent verdict, bound to that revision.

When an independent work visit publishes approval that advances the revision of
its single pinned artifact from its independence anchor, a rejection on the
visit's direct outgoing edge ends the attempt. The runner records the gate's
findings and waits for the audit acknowledgment before reporting a handled gate
refusal. Retrying that work visit would use the superseded input revision. This
rule uses the completed publication's receipt and the matching artifact
reference. An active finding dispute still follows its escalation path.
Workflow authors who want another author visit can route revision
feedback before publishing approval. Existing hook acknowledgments and
exact-revision checks carry the same meaning.

## Local storage owner

`plugins/weft-local/internal/service/artifact_hooks.go:ArtifactHookService.Invoke`
implements `design.store_review` inside the existing task-coordination transaction.
It reuses section assembly, `DesignService` without its best-effort automatic
transition port, the structural review pipeline and review-result recorder. It
explicitly performs typed task lifecycle transitions, reads back stored authorship
and lifecycle state, and retains claim and lock ownership. In-place revision requires
an exact revision and the same author of a mutable draft. Approved cycles cannot
be overwritten through this hook.

For a protected design, weft-local returns `ARTIFACT_REVISION_CONFLICT` at
prepare with the recorded author and a recovery action. Wait for a live
claimant to finish and release the task. For an approved design, use the
approved implementation route. If an earlier run failed, inspect its
publication, failure and release receipts. For a draft that no acquisition
published, the operator may discard it explicitly with `designs delete`;
deleting a design can remove linked attestations. `designs delete` refuses
closed while an active replacement binding or task guard references the
draft, naming that reference, and succeeds after the acquisition is released.
The [failed draft replacement rule](design-authorship-continuity.md#failed-ad-hoc-drafts)
requires preserving that evidence.

For a fresh ad hoc claim from `needs_design`, weft-local binds the current
draft to the task guard. Prepare checks the publication, failure and release
receipts for the same acquisition and task incarnation, excludes prior approval
evidence, and reserves the exact revision. Releasing the guard clears ownership
of the reservation. Publish repeats the checks and requires the reserved
revision. The coordinator transaction retires the old row and creates a new
design under the executing actor with its own structural review. A refusal
rolls back both changes. Task lookup and listing show the current design.
The retired design and its reviews remain readable by ID.

Local structural review never approves. Its acknowledgment reports pending
independent approval, or revision feedback; existing approval gates still apply.
Plugins whose review approves implement their own policy behind the same opaque
contract. Core has no design type. No independent verdict is fabricated here.

## Failures and rollout

### Failed execution preserves declared files

An executed artifact stage that fails retains its workspace if any fresh declared
slot exists or its absence cannot be established safely. Empty, partial, invalid
and oversized files are recovery material too. The runner observes only metadata
through the collector's pinned, no-follow directory descriptors; it does not read
or publish failed output bytes. Ordinary failure and timeout still select their
existing single terminal report. A failure without declarations, or with all fresh
slots provably absent after joined execution, keeps ordinary cleanup. Existing
loss, cancellation, uncertain-publication and refused-report holds remain in force.

The sole RunFinalizer makes this a sticky `recovery-unsettled` hold, including for
legacy deleting provisioners. Files remain under their original declared paths;
they are not committed, stored, reviewed or approved by preservation. Preparation
can already have called the hook. A later gate refusal can follow an acknowledged
publication: retain that real receipt without undoing it or publishing again.
An aborted visit is not a successful range handoff. Recovery requires an operator
and normal authorized publication/review before dependent work.

The terminal event carries `artifact_recovery` beside the existing Git result
reference. It names run, stage, visit, workspace, declared path observations,
`validation=unvalidated`, and, for managed workspaces, record digest plus exact
`list_command` and `reclaim_command` argument arrays. No file content or bearer
token is included. These are observations, never new execution authority.

Physical Fail reports append the descriptor to the original reason using this
versioned byte grammar:

```text
<original reason><LF><JSON><LF>WEFT_ARTIFACT_RECOVERY_V1:<N><LF>
```

Read the final footer, parse canonical positive decimal N (no leading zeros), and
take exactly N UTF-8 bytes immediately before the footer's leading LF. Require
valid descriptor JSON and the preceding separator LF. Removing that separator and
suffix restores the original reason exactly, even if it contains newlines or a
fake footer. N is bounded by `executor.MaxArtifactRecoveryBytes`; the complete
template is validated before engine execution. Escalate carries the same JSON in
`metadata.artifact_recovery`. File content and publication limits are unchanged.

### Operator disk inventory and explicit discard

Use the same runtime selection (`WEFT_RUNTIME_DIR`, if overridden) as the run:

```bash
weft workspace recovery-list --root /absolute/source
weft workspace recovery-reclaim WORKSPACE --root /absolute/source --expected-record DIGEST --discard
```

Both commands return JSON and operate without plugin App boot. The source-scoped
list includes allocated bytes, `size_complete`, age in seconds, run, stage, root,
record digest, and `reclaimable` with a refusal reason when applicable. The bounded
no-follow walk measures the workspace tree, including ignored files, without
following symlinks or charging the external shared Git object store to each root.
Hard links within one tree are counted once. `size_complete=false` means a partial
observation, not a total. `--walk-limit` bounds entries per tree; the list has a
10-second deadline. Observed directory changes/read errors mark sizes incomplete.
Completion describes traversal, not an atomic filesystem snapshot.
SDK discovery can quarantine invalid records, but never deletes their trees.

Reclaim supports only host-authorized ad hoc entries with a matching recorded
failure descriptor. It requires explicit discard intent and the current digest,
checks retired authority, process/operation recovery readiness and closed native
attachments under the existing ad hoc effect gate, then removes exactly one tree
and finalizes its metadata through the checked SDK within 30 seconds. It retains
the branch and sibling roots and issues no lifecycle or terminal report. Live,
pool, unknown, non-held, stale, unresolved-process and unresolved-operation entries
are refused. Listing reports pool/unknown entries as not reclaimable here. After
renewal or any record change, obtain a fresh digest from the list. A failed removal
retains metadata for inspection/retry. There is no automatic TTL or eviction.
Pool reclamation remains separate follow-up work.

Typed reasons include `ARTIFACT_MISSING`, `ARTIFACT_EMPTY`,
`ARTIFACT_DECLARATION_INVALID`, `ARTIFACT_PATH_INVALID`, `ARTIFACT_PATH_UNSAFE`, `ARTIFACT_TOO_LARGE`,
`ARTIFACT_NOT_REGULAR`, `ARTIFACT_MALFORMED`, `ARTIFACT_CHANGED`,
`ARTIFACT_READ_FAILED`, `ARTIFACT_PLATFORM_UNSUPPORTED`,
`ARTIFACT_BINDING_INVALID`, `ARTIFACT_IDENTITY_MISMATCH`,
`ARTIFACT_REVISION_CONFLICT`, `ARTIFACT_HOOK_UNAVAILABLE`,
`ARTIFACT_HOOK_VERSION_UNSUPPORTED`, `ARTIFACT_HOOK_OUTCOME_UNKNOWN`,
`ARTIFACT_HOOK_FAILED`, `ARTIFACT_LIFECYCLE_REFUSED` and
`ARTIFACT_ACK_MISMATCH`. Missing files and definitive refusals fail closed;
unavailable hooks select one escalation; unknown publication/receipt outcomes carry `ArtifactRecoveryError`, preserve
evidence and prohibit fallback reporting or cleanup. Ordinary failures retain the
typed cause through the existing RunFinalizer's single terminal report.

Both placements supply the fenced hook and RunState attachment. Ad hoc sends an
artifact request as a journaled task-coordination operation; a pool acquisition
sends it as `worker_artifact`, which the provider serves inside the acquisition's
lease mutation with the registered executing worker as author. The host policy
(`taskcoord.ArtifactHooks`: contract, handler and actor checks) and the provider
effect (`service.RunArtifact`: attestation proof, hook, acknowledgment checks) are
shared; only the transport and the fence differ. Before each prepare or publish,
the pool transport journals the exact sealed request in its in-flight visit
(`artifact_intent`) through the run's required event sink. The provider records an
exact receipt, acknowledgment or typed refusal, in the same transaction as the
hook's effects; a definitive refusal rolls the effects back. A repeated request is
answered from its receipt without repeating the effect, and a changed input under
the same operation key is refused. After an uncertain send the transport reads the
receipt once through `worker_artifact_inspect`, which needs no authority and invokes
no hook; without a receipt the outcome stays unknown (`ArtifactRecoveryError`) and
is never resent. Pool admission and
stage entry follow [placement](stage-execution-settings.md#placement): a provider
that does not serve pool artifact hooks keeps the legacy contract and refuses an
artifact stage the run cannot avoid as `EXECUTION_CONTRACT_UNSUPPORTED`.

Hook preflight uses the same required-stage selection in both placements:
the start and the executable part of a unique forward corridor to the run's end.
An optional or unreachable artifact declaration does not require a hook for an
ordinary run. An arrival-only range end does not execute its artifact stage.
Ambiguous paths defer availability checks to the actual stage entry, before
planning or engine/session resolution. Reached artifact stages still require the
selected owner's hook and contract; unavailable hooks escalate without changing
placement. A later preparation check remains in force if availability changes.

### Gate observations in an early run report

Structured run observations include `GateRosterSource` alongside `GateNames`:

* `contract` identifies a flat run's configured roster, including a genuinely
  empty roster.
* `evaluations` identifies workflow names observed in gate-evaluation receipts.
  These may be a partial prefix or attempted evaluations; they do not certify a
  complete planned roster or approved verdicts.
* `unobserved` means the workflow has no observed evaluation names. A null or
  empty `GateNames` here does **not** mean the workflow declares no gates.

External tools must inspect this provenance before interpreting an empty list.
CLI output uses `gates=unresolved gate_roster_source=unobserved` for that last case;
a configured empty flat roster retains `gates=[] gate_roster_source=contract`.
Observed workflow lists retain their JSON array with source `evaluations`.
Unknown provenance must not be treated as a certified empty workflow roster.

Artifact preflight can stop before prompt-capability observation, gate selection
or evaluation, so its gate observation is unobserved even for a workflow with
many bindings. This reporting term describes missing runtime observation, not the
gate inventory's `unresolved` unavailability class. It does not change gate
policy, resolve providers for display or weaken required audit acknowledgment.

## Independent-stage extensions

`artifact_hook_contract` may advertise `stage-actors-v1`, `artifact-inputs-v1`
and `revision-routing-v1`. An independent stage requires all three; an older
owner can still serve author-only calls. Requests add `inputs`: exact original
publication binding, hook, stored reference, revision and receipt. Completed
stage outputs retain this metadata and their original hook for exact reads.
Publication acknowledgments may add `next_state` only with
`review=revision_required`; the runner validates the declared transition and range
before traversal, reusing its acquisition-wide revision budget.

The optional `ArtifactStagePlanner` returns a bounded frozen input bundle and an
`execute` or `satisfied` plan. This is trusted host policy behind an opaque core
interface. A satisfied visit requires a durable approved lifecycle receipt and
records no engine session. The plugin admits a restricted stage principal, inside
its fence, against a live RunState visit. Pool publication requires the observed
native session. For ad hoc publication, weft-local verifies the signed native
witness or a signed fresh-process witness with the observed launch nonce.
Parent acquisition authority does not change. See
[independent design stage](independent-design-stage.md) for capability selection,
wire fields, local attestation admission and typed failures.

Workflow route states can declare the neutral `status_projection` field to name
the plugin status recorded on state entry. This metadata does not add a public
status: the lifecycle generator excludes projected routes, validates their
non-route targets and rejects missing, unknown, self or chained targets and
conflicting duplicate route/status declarations. Core carries the opaque value;
the plugin owns its status semantics (ADR 0015). See the
[independent stage's continuation route](independent-design-stage.md).


## Revision feedback delivery

Hook rejection and ordinary gate rejection share the runner's existing
`revision` envelope. Typed hook findings retain message, severity, category and
recommendation, plus the acknowledged publication reference, revision and receipt.
The revision budget and declared author affinity remain the same for both paths.
A source state's retry guidance is carried in that envelope; a missing retry
prompt does not suppress acknowledged findings. Structural success still leaves
independent approval pending.

The optional `artifact-findings-v1` contract extension negotiates typed findings.
The `artifact-finding-identity-v1` extension offered by weft-local negotiates
feedback version 2, which carries optional `rule_id` and `target_anchor` on the
typed finding. The host selects `artifact_feedback_version` on the coordination
command in both placements. This option is part of the journaled intent and
preserves the sealed inner artifact request and stage declaration hash. The plugin persists a typed receipt
only for a negotiated command. Legacy peers retain message-only feedback without
invented severity. Invalid, inconsistent or oversized negotiated findings fail
closed. Bounds are defined beside `executor.ArtifactFinding` and validated by
`executor.ValidateArtifactFindings`; no message is silently truncated.

`internal/executor/cliexec/feedback.go:RenderFeedbackData` is the single feedback
encoder for CLI prompt paths, including Claude's template seam and legacy worker
transports. Revision context and recorded resume decisions are delimited review
DATA under the original task/workflow rules. The compact JSON body escapes line
breaks and angle brackets and records its encoded length, so a finding cannot
introduce a closing delimiter line or a new Markdown instruction section. This
framing does not isolate the model or confer authority on finding text. JSON-stdin
CLI recipes keep valid Quest JSON and include the same derived block in a copied
`RenderedSections`; argv and native-session recipes retain their transports.
External stdio executors retain the structured ExecuteRequest/Quest protocol.
Neither transport delivery nor data framing certifies how an external engine
interprets it. The host never substitutes another reviewer or principal.

The stock artifact examples are checked against live structural review rules,
including the nonempty nested tags accepted in file bodies. They are executable
conformance examples, not a second review-requirements table. Canonical and staged
workflow copies must agree through producer-driven staging.

## Interrupted visit evidence

Before terminal admission retires active authority, the finalizer requests a
required RunState writer acknowledgment for any interrupted visit. Fail/Escalate
closes it as `aborted`, preserving observed session and acquisition provenance;
it never fabricates a successful output or marks that visit complete. Complete
with an open visit is an invariant failure. Closure uses the same required event
sink, authority fence and CAS as other RunState writes. An acknowledgment failure
blocks reporting and retains recovery evidence rather than selecting a fallback.

An aborted visit records terminal preparation, not confirmed provider delivery.
Refused or uncertain terminal delivery keeps its ordinary recovery semantics.
Crashes, lease loss and unconfirmed artifact publication do not authorize a
post-terminal or authority-free database repair. Such unconfirmed runs may retain
open visits as inspection evidence. Aborted visits cannot authorize session
replay or a successful range handoff.
