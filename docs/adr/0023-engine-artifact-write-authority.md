# ADR 0023 — Engine artifact-write authority: the runner stores and reviews through plugin hooks

- **Status:** Accepted
- **Date:** 2026-10-21
- **Basis:** independently approved design; operator decisions KB `82b8622c`, `206e9033` and `c291c274`.
- **Related:** [ADR 0001](0001-design-primer-authorship-continuity.md), including Amendment 4; [ADR 0009](0009-active-project-workflow-dispatch.md); [ADR 0015](0015-plugin-owns-status-to-state-mapping.md); [ADR 0018](0018-workspace-binding-neutral-environment.md); [ADR 0019](0019-execution-model-and-placement.md), including Amendment 1; [ADR 0020](0020-run-identity-and-dispatch-placement.md); [ADR 0021](0021-run-event-log-and-resume.md).
- **Source snapshot:** `25a6b869cb9496182c795eec4939dbd1fdce9964`. Current-code observations below were checked at this HEAD. This record decides behavior and introduces no runtime implementation.

## Context

ADR 0019 and KB `82b8622c` require an agent to run the selected plugin workflow,
with its stages and gates, independently of placement. Amendment 1 and KB
`c291c274` put ad hoc orchestration before the run event log and Stage execution.
The immediate goal is a dispatched task, or a chosen workflow range, that can
produce a design, obtain independent approval where required, and implement it
without the orchestrating session driving each storage operation.

The stock design stage currently tells the engine to invoke design creation and
review itself, in both prompt forms:
`sdlc-contract/workflows/software-engineering.yaml:states[name=needs_design].prompt_template`
and
`sdlc-contract/workflows/software-engineering.yaml:states[name=needs_design].prompt_sections.sections[id=design-opening]`.
That makes artifact handoff depend on the engine's ability to invoke and
authenticate to weft. The runner should perform that handoff after observing the
engine's output, while the plugin retains domain policy and persistence.

There are useful existing boundaries to extend. `core/process/definition.go:State`
declares execution and prompt metadata but has no output-artifact declaration.
`core/gate/interfaces.go:StageOutput` carries opaque data and an engine-populated
path list; that list is not a runner-validated artifact bundle.
`core/worker/workflow_retry.go:WorkflowRunner.executeWorkAttempt` calls the engine,
clears the previous output and captures the successful return. It does not collect
declared files through a plugin artifact hook. This is the execution boundary to
extend, rather than creating another workflow or engine path.

Persistence, review and approval are different facts. On weft-local,
`plugins/weft-local/handlers_design.go:Plugin.registerDesignReviewHandlers` records
a structural receipt, reports that content was not evaluated and approval is still
required, and returns a null status transition. It never approves a design.
`plugins/weft-local/internal/service/design_attestations.go:DesignAttestationService.Attest`
requires current structural evidence and checks reviewer independence through
`plugins/weft-local/internal/designapproval/approval.go:RequireIndependence`.
The reviewer must differ from both the recorded design author and the current
claimant. Plugins whose review approves must remain able to use their own content
review; core must not encode either provider's approval procedure.

The [security limitations in core/executor/AGENTS.md](../../core/executor/AGENTS.md#what-bites)
remain material. In particular, the credential scan is unwired:
`core/executor/runtime.go:RunnerRuntime.SetSecurityPolicy` has no non-test call
site in this repository, and
`core/executor/runtime_cleanup.go:RunnerRuntime.verifyCredentials` returns without
scanning when no policy is attached. Artifact ingestion must not be advertised as
credential scanning or isolation. KB `206e9033` distinguishes host-observed
evidence from engine assertions and authenticated runtime attestation, and places
the enforcement anchor in controlled execution rather than harness secrecy.

## Decision

### Declared artifacts are the runner's ingestion boundary

The resolved stage definition names each output artifact and its exact
workspace-relative path under the reserved `.weft/artifacts/` prefix. The engine
is instructed to write its declared stage artifacts there. The runner reads only
those declarations for the artifact handoff; an engine-reported path list, glob,
stdout message or undeclared file cannot expand the read surface. Ordinary source
edits during implementation remain governed by their workspace scope.

This is a declaration of artifact-write authority, not physical write confinement.
Without filesystem isolation an engine can still write anywhere its process
permissions allow, including elsewhere in its workspace. The declaration constrains
what the runner trusts as emitted output and forwards to a plugin. It does not
prove content correctness, prevent copying sensitive bytes into an allowed file,
or prevent other workspace changes.

Paths must be canonical relative file paths below that prefix. Reject absolute,
drive and network paths, backslashes, empty or dot components, `..`, and expansion
syntax instead of cleaning an unsafe spelling into acceptance. Names and resolved
paths must be unique. Use the captured provisioned workspace directory as the
root, with root-relative opens that resist component replacement and follow no
symlink at any path component. Require regular files, refuse multiply linked
outputs, and fail when containment cannot be established. A check followed by an
unprotected open is insufficient.

Prepare fresh declared output slots for each stage visit without recursively
deleting an engine-chosen path. Refuse unsafe preexisting entries. A previous
visit's file cannot satisfy a later visit's missing output. After successful engine
exit and termination/join of its admitted work, recheck execution authority and
read the whole required bundle into bounded runner-owned snapshots. Do not publish
outputs from failed, timed-out, cancelled or authority-lost execution. A streamed
completion assertion is not process-exit evidence.

Enforce per-file, aggregate and encoded-request size limits before invoking the
hook; reject rather than truncate. The downstream contract owns the concrete
limits and their transport validation. Zero-byte output is empty; declared text
must be valid UTF-8 and contain something other than Unicode whitespace. A
nonempty but meaningless document remains a content-review concern. Missing or
empty required output fails the stage closed with a typed reason.

Validate every required file before any bundle persistence effect. Freeze exact
bytes, sizes and content digests, detect observed changes during collection, and
pass the snapshot rather than a path for the plugin to reopen. These read-side
checks do not establish quiescence against an unrestricted malicious writer.

### The runner invokes an opaque plugin-owned hook

Core invokes a versioned, domain-neutral artifact port. The stage binds an opaque
operation and plugin-owned parameters to its declared outputs. The host routes
the operation to the explicitly selected active owner through the existing plugin
protocol. `core/plugin/transport/envelope.go:Request` already carries opaque
parameters, and `core/plugin/transport/envelope.go:Response` carries an opaque
result or structured error. Extend
that protocol rather than adding CLI subprocesses or another framing convention.

The hook request carries the runner-captured run/acquisition, stage visit,
operation identity, executing actor and artifact snapshots. Private execution
authority must authorize the effect; correlation labels and actor strings alone
are not authorization. The plugin validates the association between the admitted
execution and the supplied actor at its trusted boundary. This decides attribution
and effect ownership, not the engine's credential contract.

The response explicitly acknowledges the operation and input identity and returns
opaque stored-revision, receipt and feedback references. Storage acknowledgment
does not imply review acknowledgment, successful lifecycle movement or approval.
For example, the current
`plugins/weft-local/internal/service/designs.go:DesignService.Create` persists the
design but logs an attempted task-transition error rather than returning it.
The new hook must acknowledge required control effects explicitly; that create
return alone cannot certify workflow advancement.

The plugin owns section assembly, storage, revision identity, review policy and
approval. Core owns no design type, design-section parser or attestation rule.
The stock workflow may name design-section files because that is plugin workflow
data; the generic collector treats them like any other declared artifact bundle.
The downstream change must satisfy `make lint-core-purity` and wire the same port
for pool and ad hoc execution.

Missing capability or handler, incompatible version, failed invocation, malformed
or mismatched acknowledgment, and unreadable or invalid artifacts all fail closed
with typed reasons. Preserve the underlying authority, restart-required and
required-audit errors. No unresolved-gate waiver can satisfy a required artifact
hook, and no failure may fall back to engine-run weft, direct engine MCP writes or
another provider. Do not advance to dependent gates or stages without the required
acknowledgments.

Keep a stable operation key and any partial receipts. An uncertain reply after
possible persistence is an unknown outcome, not permission to repeat the write.
Exact retry or reconciliation requires provider support for that same operation;
changed input under the same key is a conflict. Revision replacement must compare
the expected stored revision and preserve the recorded author. Keep required
effects fenced by the executing acquisition and preserve the established
finalization and audit contracts; this introduces no second outcome owner or
exactly-once execution promise.

### Authorship survives runner-owned storage and independent review

[ADR 0001 Amendment 4 — “the executor claims: a coordinator pre-claim does not fail
the check, it removes its subject”](0001-design-primer-authorship-continuity.md#amendment-4--the-executor-claims-a-coordinator-pre-claim-does-not-fail-the-check-it-removes-its-subject)
requires the head that authors the design to claim first. A coordinator pre-claim
before any approved design yields NOT_APPLICABLE, rather than the assumed
MISMATCH; it can remove the later check's subject. Runner-owned I/O must preserve
the authoring head's identity, not substitute the coordinator or service that
submitted the operation. The amendment does not make claim enforcement universal.

The plugin must record `design_author = executing agent`, supplied explicitly
from the validated stage binding. Keep execution authority holder, author/reviewer
and submitting service distinct. Ignore identity claims inside artifact content.
The current local creation handler resolves explicit agent identity before its
claimant fallback
(`plugins/weft-local/handlers_design.go:Plugin.registerDesignCRUDHandlers`);
the hook must not accidentally rely on that fallback to identify a different
transport holder. An author change remains an explicit audited handoff, not a
metadata rewrite. The temporary honest proxy attribution described by KB
`a81a755c` and `ebb6e5a4` is not permission to impersonate an executor.

After the author engine exits, the runner stores its artifact and requests review
of the exact stored revision through the hook. On weft-local, structural success
leaves approval pending. An independent reviewer head, in its own session, reads
that stored revision through a plugin read operation. The runner supplies the
returned snapshot as review context, then consumes the reviewer's declared verdict
artifact after reviewer exit and submits it under the bound reviewer identity.
Neither head needs to run weft for storage, review or attestation. A distinct
session label with the same actor does not establish reviewer independence.

On weft-local the plugin records `designs attest` or its hook equivalent only
for an independent reviewer and current revision. Preserve the revision's content
hash and update stamp
(`plugins/weft-local/internal/model/design_attestation.go:DesignRevision`),
the current structural receipt, and approval's applied update stamp. The existing
validation checks these relationships
(`plugins/weft-local/internal/designapproval/approval.go:validateAttestation`).
An edit, including an edit followed by a revert, cannot inherit an old verdict.
NEEDS_REVISION returns feedback to the authoring session; revised content needs
fresh review and verdict before implementation. Plugins whose review approves
may satisfy the approval gate through their own revision-bound review instead.
Workflow capability selection and plugin evidence choose that route; core must
not branch on provider names or mistake structural success for approval.

There is an integration constraint, not an implicit exemption:
`plugins/weft-local/internal/service/design_attestations.go:DesignAttestationService.Attest`
currently refuses a task with a completion lock. The independent-review work must
provide a narrowly authorized internal adapter for in-run attestation, validating
the exact live acquisition and lock while retaining transactional independence
and revision checks. Preserve the public locked-task refusal. Do not unlock/relock,
reclaim as the reviewer or remove the guard globally to make attestation succeed.

The author continues through revision and implementation under the separately
owned session-affinity contract. The stage-execution-settings ADR owns selection
and affinity syntax; this record assumes none of its contents. A chosen stage
range cannot waive unmet approval preconditions. A design-only range may finish
with stored/reviewed evidence and approval pending; implementation-only entry
requires valid current plugin approval evidence.

### Release and security boundary

The **environment allowlist, TaskToken scope, filesystem isolation, and the
credential-scan wire-or-delete question are left to the Stage execution release**.
That release answers the process exposure and confinement questions raised by
core/executor/AGENTS.md and KB `206e9033`. This ADR answers only which declared
workspace artifacts the runner accepts and who stores/reviews them. It decides
neither harness packaging nor runtime-attestation implementation. KB `6fb1a9f8`'s
temporary engine-launch allowance supplies no isolation guarantee.

Host-observed collection establishes that the runner read particular bytes and
received particular acknowledgments. It is not engine honesty, content approval,
credential absence or authenticated runtime attestation. Keep that distinction
when exporting evidence under KB `206e9033`.

Following ADR 0019 Amendment 1 and KB `c291c274`, keep opaque artifact, revision,
operation and receipt references in the run's own state record before the run log
ships. The reviewer obtains content through the plugin hook, without log-derived
context transfer. Later log adoption must preserve those identities and must not
repeat plugin effects while replaying history. This record adds no durable log,
separate session authority or core design store.

## Consequences

An engine can produce a design without possessing weft access for its artifact
handoff. The runner owns validation and forwarding; plugins retain persistence,
content policy, independent attestation and approval. This preserves the design
as the author's implementation primer without granting the author self-approval.

The downstream artifact-hook work must extend stage declarations, collect files
after termination, implement fenced plugin store/review/read operations and
remove engine-run design commands from both stock prompt forms. Independent
review work must add the reviewer stage, revision feedback routing and the fenced
local attestation adapter. Both must test missing/empty artifacts, absent/failing
hooks, wrong identity, stale revision, lock/authority loss and unknown delivery;
negative and mutation controls must demonstrate refusal before implementation.
The concrete protocol, limits and tests belong to those reviewed implementations.

Publication can fail after content was stored. Preserve truthful partial receipts
and refuse dependent effects rather than claiming approval or blindly retrying.
Without isolation the engine retains broader physical write capabilities, so this
release cannot advertise the later credential or filesystem boundary as complete.

This record changes no code, schema, prompt, gate or security policy. Its accepted
decision constrains downstream implementation; it is not evidence that artifact
hooks or unattended independent approval already ship.

## Alternatives

**Engine invokes weft using a scoped credential.** This preserves the engine's
storage/review responsibility and makes handoff depend on credential work. Scoped
access may be useful for other authorized tasks, but artifact submission needs no
engine-held store authority.

**Engine writes directly through MCP.** Changing transport does not establish
runner-owned attribution or constrain which content, target and revision are
submitted. It also couples each harness to plugin operations.

**Core owns a design type or parser.** This moves domain vocabulary and approval
policy into the generic runner and duplicates the plugin's design vertical.

**Arbitrary paths, globs or engine-reported artifact lists.** These let the output
being evaluated choose the runner's read surface. Exact declarations, containment
checks and frozen bytes provide a bounded handoff instead.

**Stdout-framed artifacts.** This mixes progress and protocol observations with
artifact publication and requires another completion/framing convention. Files
read after exit and existing plugin transport provide separate boundaries.

**Store success or structural pass implies approval.** This removes independent
content judgment and current-revision binding. Successful storage and structural
review must remain distinguishable from approval.

**Coordinator becomes the design author.** Substituting the submitter destroys the
authorship relationship Amendment 4 requires. Honest temporary proxy attribution
must remain explicit, without becoming the dispatched runtime contract.

**Wait for isolation or the run log.** The ingestion and plugin-I/O boundary can
ship earlier with honest limits. It neither supplies those later guarantees nor
requires their implementation to preserve executing-author attribution now.

## Amendment — as built in the Ad hoc orchestration release (2026-10-22)

The Consequences above describe this record as accepted before any implementation.
The implementation shipped in the Ad hoc orchestration release:

- **Collection and hook.** Declared artifacts are collected after engine exit and
  handed to the active plugin through a versioned artifact-hook capability; the
  contract is in [stage-artifact-hooks.md](../architecture/stage-artifact-hooks.md).
  Collection is implemented for Linux and Darwin; other platforms refuse with a
  typed reason.
- **Independent review.** The in-run attestation path records the verdict under a
  host-issued reviewer principal, bound to the exact stored revision, and keeps the
  public locked-task refusal unchanged
  ([independent-design-stage.md](../architecture/independent-design-stage.md)).
- **Findings.** Hook findings carry their severity and feed the same revision
  channel as gate findings, so a rejected design re-enters the author's session
  with the findings as data.
- **Placement.** Pool refuses an artifact-declaring stage only when the run starts
  there or cannot avoid it; ad hoc requires the hook only for such stages and
  refuses any other reached artifact stage at its entry, before the engine runs.
- **Storage plugins.** The bundled local plugin implements the hook. The cloud
  storage plugin's implementation belongs to its companion release; until then,
  stages that declare artifacts are refused under that owner.

## Amendment — pool placement as built in the Unified dispatch release (2026-10-25)

The placement bullet above described the interim rule. A pool run now publishes
artifact stages through the same plugin hook, sent as `worker_artifact` and served
inside the acquisition's lease mutation, with the registered executing worker as
author; a provider that does not serve pool artifact hooks keeps the legacy
contract and refuses an unavoidable artifact stage
([stage-artifact-hooks.md](../architecture/stage-artifact-hooks.md)).
