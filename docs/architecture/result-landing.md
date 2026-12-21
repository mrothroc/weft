# Result landing

**Status: Accepted.** This design covers Result landing I and II. The
operator ratified the
[ADR 0020 amendment](../adr/0020-run-identity-and-dispatch-placement.md#coordinator-landing)
and [ADR 0021 amendment](../adr/0021-run-event-log-and-resume.md#terminal-payload-result-reference--normative-now)
on 2026-12-07 (KB `b3437363`).

A dispatched run hands back a reachable named branch, with the repository,
base and head from its terminal delivery. Landing takes that result, or an
explicitly named manual branch, through integration and records what reached
the target. A green check on a source branch certifies that branch's tree.
Each landing check needs to certify the tree the target is about to receive.

## Decision 1 — Command, placement and authority

Add a foreground host command, `weft land`, registered directly at the real
CLI root. `weft land --root ROOT --queue FILE` takes an explicit ordered
manifest. `weft land resume --root ROOT --queue-id ID` resumes a journaled
queue, and `weft land hold` manages the target hold in Decision 7. The host
sequences neutral repository operations and renders their outcomes. The
plugins decide admission, gate policy, and what to do with a result's named
task. The host can compose the existing run-evidence readers, component
router and gate client without a plugin calling back into the CLI. A workflow
would put the target write under run authority and require a run simply to
resume coordinator integration. The host command keeps the operation
independent of dispatch placement.

Only the explicit operator or coordinator invocation can authorize the target
update. The land router and write methods are outside the worker method set,
runner, engine tool surface and scheduler. The Git provider uses the
coordinator's scoped credentials in its own process, with interactive prompts
disabled. The verification subprocess receives execution context and the
isolated workspace, without the target write context or its credentials.
Repository-controlled commands use the existing subprocess and environment
boundary. The provider and verification sandbox must keep their granted
authority separate.

[ADR 0020](../adr/0020-run-identity-and-dispatch-placement.md),
[ADR 0021](../adr/0021-run-event-log-and-resume.md) and
[ADR 0025](../adr/0025-self-hosted-worker-fleet.md#4-fetch-a-git-base-and-return-a-result-branch)
govern run delivery. Ad hoc and local pool runs never push. A self-hosted
fleet run has the create-only attempt result-ref exception in KB `d84d0e5e`,
which grants no integration, force-push or deletion authority. Landing never
updates or deletes the retained ref. An unmoved failed lease branch eligible
for the compare-delete ruling in KB `def8a8fd` carries no delivered work
that this queue can admit. Branch disposition remains with the existing
operator path, independent of cleaning the landing worktree. See
[runner contract](runner-contract.md#removing-a-completed-ad-hoc-result-branch).

Release I runs verification inline. The separate dispatched integrate-then-verify
work may later supply its typed verdict to the same admission for the target
write. A consumer would check the provider acknowledgment, exact target base,
ordered source heads, candidate tree and verification policy identity before
accepting a green verdict. A mismatch or unavailable verdict would require
fresh verification. The dispatched job would retain its existing run
authority and report a verdict for the coordinator to consume. Its workflow,
scheduling and artifact contract are outside this train.

### Collecting ad hoc results for review

Use `weft land auto-enqueue on --root ROOT` to collect future terminal
deliveries in this runtime. The default is off. Use `status` to inspect
the setting and `off` to stop collection. The scope is the initialized
project store and its Git common directory. Linked sources sharing that
store use the same setting. Runtime-only sources have no landing inbox.

After cleanup, full ad hoc dispatch selects a confirmed completion with a
validated branch or a confirmed `HUMAN_REVIEW_REQUESTED` escalation with
a clean committed result. Failed, refused, unconfirmed and stage-range runs
never enter the inbox. Neither snapshots nor recovery material qualify.
The producer freezes the selection, result and policy choice in the run's
`deciding` record before attempting insertion once. Only the enrolled host
writes these private records under the effective runtime root.

`weft land inbox --root ROOT` lists immutable `pending_review` records from
`landing/ingress/<project-key>/items/` in key order. Each key binds the
project, run and attempt. Evidence includes the task attachment when present,
engine, accepted terminal event identity and digest, physical source and
exact Git tuple. Completion also requires the finalizer receipt, attribution
checks and live branch validation. Review stops show `requires_human_acceptance` and the exact interval
to review. On weft-local an independent human can
[accept a task-backed review stop](code-review-invocation.md#accept-a-human-review-stop)
without dispatching another run. The inbox describes the requirement and
shows the journal's pinned acceptance once imported. Taskless stops have
no task attestation and remain ineligible.

On success the outcome line includes `enqueue=pending_review` and
`enqueue_key`. If collection fails, dispatch and `weft run wait` preserve
the run outcome and report `exit_code=9`, the original `run_exit_code`,
`enqueue=failed` and an `enqueue_reason` of `queue-busy`,
`admission-refused` or `store-error`. There is no automatic retry.
After resolving contention, checking the recorded evidence and branch,
or repairing the store, use
`weft land enqueue --root ROOT --run-id ID --attempt N`. This also works
when collection was off. Manual insertion rechecks the frozen delivery,
accepts identical evidence under the same key and refuses conflicts. It
leaves the published outcome unchanged.

After independent review, import a completed result or accepted review stop with
`weft land --root ROOT --from-ingress KEY --review-ref R --repository REPO --target-ref REF --git-provider G --verification-provider V`.
The original source must be the landing project. A linked source remains
visible without being relabeled. The host compares the frozen selection
and live receipt, then constructs a fresh one-item manifest. The storage
owner must admit the independent verdict under Decision 5 before the first
journal save or Git preparation. Raw inbox records fail `--queue` validation.
Each key maps to one journal ID. A repeat names the existing journal for
`land resume` and conflicting inputs are refused. The inbox preserves the
delivery and reports journal progress separately.

## Decision 2 — Ordered queue, recovery and exit status

The manifest is a closed, versioned object with a canonical project, a
provider-resolved repository and explicit target ref, and an ordered list of
items with unique item keys. Each item names a repository, full source ref,
base and full expected head OID, and either an exact run/attempt reference or
a manual engine-session reference. It carries a review reference and
provider-owned metadata. Run-backed manifests may use the run reference to
resolve the immutable delivery tuple during admission. Source and target
identity are never inferred from the operator's current branch. Reject
duplicate deliveries for one target, invalid input and unsupported provider
versions before effects. Take the list in the supplied order. Release I has
a fixed list for the invocation and no stack semantics.

For each item, check the hold and admission evidence, read the authoritative
target, prepare an isolated rebase and run the resolved gate plan. Admit the
conditional target write only after durable recording of the green
verification, with its exact target base, source head and candidate. Read
back the target, require the acknowledged integration commit and the verified
tree, then apply the policy owner's post-landing operation. Release II adds
the target health check before the write and the post-merge watch. The first
refusal or stop prevents execution of any later item. An explicitly flagged
completion is a landed result and the queue continues.

Use one private, versioned journal per queue under the effective project
runtime root. Store the frozen manifest and owner bindings, per-item intents,
verification and write receipts, confirmation, disposition and cleanup
state. Use atomic replacement and sync for durable progress and
`pathutil.OpenOrCreateRootFile` with the existing process-lock primitive.
Serialize active queues per canonical target in this coordinator scope.
The journal pins the storage installation that admitted the queue alongside
the Git and gates installations. Resume compares the recorded bindings before
reusing admission or making provider calls. A legacy journal without a storage
identity can acquire one before admission and preparation. A fully settled and
released legacy queue can report its saved dispositions after the Git and gates
identity checks. Unfinished admitted or effectful legacy work requires
reconciliation with the original storage provider.
The journal records integration facts and does not become an execution log
or a task store. Git compare-and-swap protects the target across independent
coordinators. The local lock and hold only coordinate invocations sharing
the same project runtime scope.

On resume, the journal identifies the first unfinished item. Confirm and
skip over the recorded landed prefix, including flagged items, without
resubmitting their Git writes. A known pre-write refusal restarts that item
from the current target and re-verifies it. A journaled write with no definite
response is `write-unconfirmed`. Recover only from a provider proof for the
same intent, or by confirming that the authoritative ref is exactly the
pre-recorded, operation-specific commit produced for that update. An
advanced target needs the original write proof and read-back confirmation.
An unchanged ref alone cannot prove an uncertain write never happened.
Without proof, stop and report the journal and the ref or evidence the
operator needs to reconcile. Never use an index override or an empty rebase
as a receipt for an earlier update. Resume a confirmed Git write awaiting
completion from the recorded evidence, with the same provider operation
key. A verified-tree mismatch stays a stopped incident for explicit
reconciliation. The queue neither pushes a rollback nor completes the item.
If recovery requires a new source head or queue order, submit a new
manifest for the remaining items with fresh evidence. The original journal
retains the landed prefix.

A rebase conflict is a typed refusal with a clean abort. When the source
head is already reachable from the target, report `already-on-target`.
When replay leaves the target tree unchanged without that ancestry, report
`empty-rebase`. Both name the item and stop, including when a user submits
a previously landed item in a fresh queue. With a known landed prefix and
an unlanded refusal, the result is still `refused`.

<!-- weft:generated id=land-exit-status -->
| Queue outcome | Exit | Meaning |
| --- | ---: | --- |
| `all-landed` | 0 | A nonempty queue has a confirmed landing for every item and every named task has acknowledged land evidence, including status-neutral audits for accepted review stops. |
| `refused` | 3 | A definite refusal blocked the next update, including `held`, `target-moved`, `verification-red` and `rebase-conflict`. An earlier prefix may have landed. |
| `stopped` | 4 | Cancellation, an operational failure, uncertain effect or post-write check prevented completion of the queue. Preserve any known effects in the report. |
| `landed-with-flags` | 5 | Every item landed and at least one named task's completion or completion evidence remains flagged. |
| `empty` | 6 | The input queue contains no items. No landing was attempted. |
<!-- /weft:generated id=land-exit-status -->

The CLI keeps its normal command-usage convention for failures before a
queue result exists. Use a single typed queue outcome-to-exit mapping in
the host coordinator and the CLI's existing `ExitCode()` path. Write one
final JSON object with queue ID, outcome, exit code, ordered item results,
the blocking reason and its next step, and provider attribution. Keep logs
and diagnostic output on stderr. The host owns the aggregate object, so it
uses the host JSON convention. Provider refusals retain the owner and typed
public details, and the host does not claim an unacknowledged item as landed.
See [CLI JSON output](cli-json-output.md).

The generated exit table shares the same Go mapping as `ExitCode()`.
The CLI tests exercise the exit code and report, including a conflict at
the second item and a refusal with no landed prefix.

## Decision 3 — Git host and CI capability contracts

Declare versioned `git-host:land-v1`, `landing:verification-v1` and
`landing:settlement-v1` on the `git_host`, `gates` and `storage` components
respectively. Release II adds `ci:land-watch-v1`.
The reference Git declaration is covered by the
[protocol-only component amendment](#amendment-protocol-only-git-host-component).
The host pins the selected active component bindings for the command,
checks compatible callable methods, and preserves the restart-required
latch on relevant binding change. Use the existing component router and
capability registry rules for their respective selection paths. Do not
choose the first enumerated capability. The privileged Git and CI routes
use a trusted installed or bundled owner authorized by the operator's
configuration. Resolve from the configured owner and its declarations,
with neither credentials nor storage mode selecting a provider. The policy
binding must belong to the same installation as the relevant authority for
its storage and lifecycle. Missing or inactive owners refuse the
operation. See [plugin precedence](bundled-plugins.md#precedence-three-mechanisms)
and [daemon owner bindings](daemon-owner-bindings.md).

Define method constants and versioned request/response decoders in
`core/plugin/daemonproto`. Reuse `core/plugin/transport` for stdio framing,
correlation, errors and deadlines. Decode at both ingress boundaries and
validate response identity against the request. Protocol malformed,
denied and unavailable errors keep their transport classification. The
land report translates them according to whether an update may have
entered. Add conformance cases under `core/plugin/daemonproto/conformancetest`
and run them against the registered weft-local provider in the root module.
Core's conformance suite has no import of that provider. Names below
describe proposed shapes. `Scope` carries the provider's canonical project,
repository and full target ref. IDs and OIDs are opaque, versioned and
bounded. Provider policy bodies and diagnostics are decoded by their owner.

### Release I Git methods

```text
git_host.read_target({scope, operation_id?})
  -> {scope, commit_oid, tree_oid, operation_receipt?}
git_host.prepare({scope, operation_id, source:{repository, ref, base_oid,
                  head_oid}, expected_target_oid})
  -> {scope, operation_id, source, expected_target_oid, candidate_oid,
      candidate_tree_oid, workspace_handle, verification_root?}
git_host.apply({scope, operation_id, source, expected_target_oid,
                candidate_oid, verified_tree_oid, workspace_handle})
  -> {scope, operation_id, old_target_oid, applied_commit_oid, receipt_ref}
git_host.release({scope, operation_id, workspace_handle?})
  -> {scope, operation_id, disposition: removed | already_removed}
```

The standalone tree read is part of `read_target`. It reads the live ref
and then the tree of that exact returned commit, without resolving the
same ref a second time or using a stale remote-tracking cache. The apply
receipt identifies the actual integrated commit. Its ID can differ from
the candidate for a provider that creates a new commit atomically, but
the provider must bind the update to the expected old target and candidate
head. Read-back verifies both commit and tree. An independently advanced
ref is a stop even if it happens to have the same tree. A tree mismatch is
detected after the write and blocks all later operations except cleanup
and incident recording.

Weft-local implements this with ordinary Git. Import the exact source and
target objects under an allocation-specific scratch ref namespace in the
approved source repository. Create a private detached linked worktree of
that repository under the runtime allocation. Replay only the declared
source interval onto the captured target. Leave source refs, the operator
checkout and checkout configuration intact. Validate base ancestry and
allow linear source intervals in Release I. Disable automatic conflict
resolutions and abort on a conflict. Derive the candidate commit and tree
from Git and freeze both before verification. Apply only the frozen,
verified candidate, which must be a fast-forward from the captured
target. Use an explicit Git
push lease with the captured old target OID and candidate OID as source
for a remote. A direct local ref compare-and-swap uses a bare target so
moving its ref cannot change the status of anyone's checkout. A checked
response must distinguish a rejected lease from transport uncertainty.
Commit-pinning rejects selection of a different candidate even if a
symbolic preparation ref changes. Recheck the named source at apply
admission. When source and target share a local ref store, include a
verify of the expected source in the same ref transaction. A plain Git
push across stores cannot atomically lock an external source ref. In that
case a move after the last source check cannot substitute new bytes
because the conditional push sends the immutable verified OID.

The workspace owner reuses the repository lock, identity checks and
checked removal behind `core/executor`'s `cleanupWorktreeLocked` and
`RemoveManagedWorktreeTree`. Expose the shared checked teardown for the
coordinator's disposable allocation and use it for immediate removal and
journal recovery. Record the allocation's identity before provisioning
completes. On failed preparation, the provider cleans up its partial
allocation before returning. After interruption, the operation ID can
resolve the same allocation for cleanup even if no handle reached the host.
Worker-owned slots still use the existing managed
worktree prune entry in `pluginserver/bridge_daemon_worker_workspaces.go`
and its disposition checks. Landing creates no run-owned slot, lease or
synthetic task record. Abort and drain verification before removal, check
that the Git registration is gone, and remove only provider scratch refs
under that allocation's identity. Unproven drain or failed checked
cleanup stops and retains the allocation for recovery. Reuse runtime-root
resolution and maintenance enrollment before scratch or journal writes.

A future provider can prepare a Git candidate and offer a conditional
integration operation and exact read-back on its own repository host.
The contract requires a provider-enforced predicate for both the old target
and the integrated head. A host feature that only pins an input head while
allowing the target to move is insufficient. The queue can use the same
wire contract when another installed provider maps it to a hosted Git
service. No such provider implementation is specified here.

### Release I policy and gate methods

| Component and wire method | Request | Result |
| --- | --- | --- |
| `storage/landing.admit` | Scope, item key, source, run evidence, review reference, optional owner input | Admission disposition, evidence references, optional admitted subject |
| `storage/land_settle` | Scope, item key, operation ID, source, applied commit OID, verified tree OID, optional policy digest and owner input | `applied`, `flagged` or `skipped` with echoed scope, item and operation, optional task, audit and diagnostic fields |
| `gates/land_verification_receipt` | Scope, source, pinned target OID, evaluated source-run gate evidence | Acceptance or refusal detail |
| `gates/land_verification_plan` | Prepared candidate, workflow selection and fallback, gate inventory | Operation ID, candidate and tree OIDs, policy digest and gate name |
| `gates/evaluate` | Plan's gate name and landing evidence carrying the same prepared request and policy digest | Evaluated gate verdict |
| `gates/land_verification_status` | Same prepared verification request | Operation ID and drain status |

The host reads host-owned terminal evidence through its existing store owners.
The proposed `landing.run_evidence` read is for a provider-owned placement.
Admission and settlement use one pinned storage binding. The host checks that
its active owner declares `landing:settlement-v1` before beginning provider
work. Missing capability refuses with `provider-unavailable`. If the selected
provider advertises settlement but its executable cannot serve the method, the
queue reports `provider-unavailable` and retains the confirmed write for
reconciliation. Weft-local's old `gates/land_settle` route returns
`FORBIDDEN` with `settlement_storage_owner_required`.

Before preparing a rebase, the host sends available gate evidence from the
same confirmed delivery to the pinned gates owner via
`land_verification_receipt`. Weft-local reads the policy from the commit at the
target ref. The receipt must match the retained result and its own complete
policy, including all commands required by the target in target order. Results
may add commands and must preserve a required standalone policy. A missing or
failing command refuses with `missing-engine-evidence` and names the command
and target OID in the detail.
When neither committed policy declares an environment, v1 command receipts
remain valid and an absent or workflow-only target still requires no
source receipt. When either policy declares an environment, weft-local
requires a v2 receipt matching the complete result policy, retained ref
and successful execution record. Ordered commands require explicit zero
exits. A test prefix requires a separate zero-exit build record with
either `tested` and a zero test exit or `no_packages` and no test exit.
The bounded identity includes the policy digest,
present names, exact tool versions and any public image expectation and
status. A qualified target requires the same policy source and preservation
of all its names, pins, image and plan kind. Ordered commands preserve
target order. A qualified test prefix must match the target argv and
timeout exactly. Admission recomputes the digest from the committed result
policy, including its configured prefix and timeout. An added environment
requirement is allowed. Removing the identity or downgrading to v1 blocks admission.
The queue rechecks admission if the
target head changes before preparation, including after a preceding item lands.
`storage/land_settle` delegates to the existing provider operations described
in Decision 6. The host forwards opaque task and policy data. The raw
`owner_input` and any `owner_subject` belong to the provider schema.
Use the existing `internal/plugin/gates_evaluate.go` caller for gate evaluation.
Release I's hold and journal are host coordinator operations.

### Release II CI methods and stack preparation

```text
ci.observation({scope, commit_oid, check_policy_ref, watch_ref?})
  -> {scope, commit_oid, check_policy_ref, watch_ref?,
      expected:[{check_key, class: direct | cascade}],
      checks:[{check_key, execution_ref, class, state, evidence_ref?}],
      roster_status: authoritative | unknown}
ci.watch({scope, applied_commit_oid, integration_receipt_ref, check_policy_ref,
          operation_id})
  -> {scope, applied_commit_oid, watch_ref, check_policy_ref}
git_host.prepare(..., replay_base_oid?, predecessor_receipt_refs?)
  -> {..., replay_base_oid?, predecessor_receipt_refs?}
landing.notify_base_change({scope, admission_ref, item_key, preparation_id,
                            predecessor_receipt_ref, original_base_oid,
                            predecessor_commit_oid, effective_base_oid,
                            candidate_oid})
  -> {scope, item_key, preparation_id, notice_ref}
```

`ci.watch` registers or retrieves the observation handle for an exact
landed commit. `ci.observation` can also answer for an existing target
without a watch registration. Results are for full OIDs and stable check
identities, scoped to a pinned required-check policy. Each state
distinguishes a successful evaluation, a terminal failure, pending/queued,
refused, absent and unknown. An authoritative declaration that no checks
are required for this exact commit is explicit; an empty provider response
cannot establish it. Watch receipts survive queue restart. The host uses
them to observe direct checks and outstanding cascade watches.

Stack preparation extends the Git request and acknowledgment without
changing the update proof. It uses a declared old base and the verified
landing receipt of the predecessor to derive the individual replay
interval. The policy owner supplies stack evidence through the existing
admission and plan shapes and records an idempotent notice for the
dependent item. There is no write to the original run or to its submitted
ref.

### Land reason codes

The queue status is the aggregate. The reason names the failed condition
and remains in the item report even after a prefix landed. All refusals
identify the item, the missing or conflicting evidence where applicable,
and the next step. Provider-native causes live in an attributed detail
field and do not become new top-level reason codes.

<!-- weft:generated id=land-reasons -->
| Slice | Approved reasons |
| --- | --- |
| Input and provider selection | `invalid-queue`, `empty-queue`, `queue-busy`, `provider-unavailable` |
| Git preparation, update and cleanup | `source-unavailable`, `source-moved`, `target-unavailable`, `target-moved`, `unsupported-history`, `rebase-conflict`, `already-on-target`, `empty-rebase`, `git-failed`, `write-unconfirmed`, `readback-unconfirmed`, `tree-mismatch`, `cleanup-unconfirmed` |
| Verification | `verification-red`, `verification-unavailable`, `candidate-changed` |
| Admission and hold | `missing-engine-evidence`, `missing-review-verdict`, `review-not-approved`, `held` |
| Completion flags and unnamed disposition | `completion-refused`, `completion-unconfirmed`, `flag-audit-unconfirmed`, `no-task-named` |
| Orchestration stops | `interrupted`, `journal-unavailable` |
<!-- /weft:generated id=land-reasons -->

The completion code set includes `no-task-named` as the successful skip
disposition. Admission, hold and settlement consume these codes through
their owning slices.

| Release II slice | Codes and meaning |
| --- | --- |
| II, target checks and post-merge watch | `target-checks-red`, `target-checks-no-verdict`, `ci-watch-unavailable`, `post-merge-check-failed`, `post-merge-check-no-verdict`. |
| II, stack admission | `invalid-stack`, `dependency-not-landed`, `dependency-base-moved`. Ordinary replay conflicts retain `rebase-conflict`. |

A definite pre-write policy refusal maps to `refused`. Infrastructure
failures that prevent evaluation, unconfirmed effects, cancellation and
post-write failures map to `stopped`. In particular a red verification is
a refusal, while an unavailable verification command is a stop. The
Release I **Land queue** slice owns the report and exit region. When the
reason roster becomes code-owned, generate its reference from the
coordinator codes and the provider contract, with the generator registered
alongside the exit region. Release II extends that source as it adds codes.

### Amendment: protocol-only Git host component

**Status: Proposed.** This amendment covers the manifest contract and the
publication checks required for Release I. The accepted landing boundary
in Decisions 1 and 3 still applies.

#### 1. Semantics and schema

Declare `components.git_host.protocol_only: true` in weft-local.
Ownership of a marked component makes it eligible to serve its direct
protocol. A plugin retained solely by one or more marked components has no
bundle tool, skill or documentation publication authority. A plugin with
another retained, unmarked component keeps its ordinary publication rules.
This lets the manifest author expose an operator protocol while keeping the
plugin's wider bundle tied to the bindings that make that bundle applicable.

The property is an optional boolean on any component declaration in
`plugin.yaml` or `plugin.json`. Omission and explicit `false` are equivalent.
A disabled component may carry it, with no effect while it is disabled.
The component map remains extensible. A name unknown to the host passes
the same name, shape and duplicate checks as any other component name.
An invalid name still fails manifest validation. A valid unknown component
can be owned, but availability of a protocol method is established at the
callable binding.

The Go field is `core/plugin.Component.ProtocolOnly bool`, with
`protocol_only,omitempty` JSON and YAML tags. The JSON schema adds a
property of type `boolean` at `$defs.component.properties.protocol_only`.
Its description covers exclusion from tool, skill and docs publication.
The required fields, the component-name pattern and the closed component
object stay unchanged. The host applies the default. The shared component
decoder must reject a supplied null or other non-boolean value, and reject
a repeated `protocol_only` key. The existing Go JSON decoder can accept
null as the bool's zero value. Explicit validation keeps a malformed opt-in
from silently becoming an ordinary declaration. See the
[manifest type](../../core/plugin/manifest.go) and
[package schema](../../specs/plugin/schemas/plugin-manifest.json).

Reject a manifest whose bundle tool targets a component marked
`protocol_only: true`. Check the effective tool target, including the
implicit `tools` target when the declaration omits `component`. A bundle
can still declare tools for other components. Apply this cross-field check
in the shared bundle validation used by the host's YAML and package JSON
parsers. The component schema validates its own object. Manifest
validation prevents a tool addressed to a marked component from becoming
callable merely because the same plugin also wins an ordinary binding.
See [manifest validation](../../internal/plugin/manifest.go) and
[bundle tool admission](../../internal/app/app_bundle_admission.go).

#### 2. Precedence, boot and binding changes

- **Discovery.** `DiscoverAllIncludingDisabled` keeps one manifest per
  plugin name using the existing discovery order. The marker gives a
  candidate no advantage. Same-name bundled binaries still outrank their
  embedded stubs during discovery.
- **Component ownership.** `PluginManager.Reconcile` ranks enabled
  declarations for each component by the existing source ranks and
  tie-breaks. A marked component is an ordinary owned component for
  `componentsOwnedBy` and `bootStdioPlugins`. A higher-precedence plugin
  that owns storage and omits `git_host` leaves that Git binding available
  to weft-local. A higher-precedence enabled declaration of `git_host`
  can win it. A plugin with zero retained components still has no runtime
  to boot. The marker changes only what a retained binding authorizes the
  plugin to publish.
- **Capability registry.** `registerManifestCapabilitiesByOwnership`
  publishes the declarations of the selected active components, including
  marked components. The existing registry ranks those contributions by
  source and resolves ties by plugin and component name. Trust and source
  come from that winner. The coordinator also validates the configured
  callable binding. A registry entry by itself grants no Git write.

Keeping these mechanisms independent preserves the availability of the
reference adapter without reversing ownership or inferring Git authority
from storage. See [plugin precedence](bundled-plugins.md#precedence-three-mechanisms).

`ResolveDaemonOwner` still reads the selected `daemon` binding. A marked
component counts for daemon dependency selection only if it actually owns
one of those dependency bindings. Owning `git_host` alone grants no daemon
or storage authority. `ResolveDaemonRouting` pins `daemon`, `workspace`
and `resources`. Decision 3's land command will pin its selected Git
binding separately. A change isolated to `git_host` leaves the daemon's
existing pin intact and invalidates a land pin that captured it. For a
watched component, `ComponentBinding.Same` compares the serialized
declaration as well as the owner, active state and transport, so a change
to the marker also changes that binding. Reuse the binding validator and
restart-required latch before admitting effects. A failed or changed
preferred binding supplies refusal evidence. See [daemon owner bindings](daemon-owner-bindings.md)
and [binding identity](../../internal/plugin/component_binding.go).

#### 3. Publication boundary

Weft-local retained solely through protocol-only ownership contributes no
CLI or MCP bundle tools, skills or documentation. The host checks admission
before reading assets, registering routes or copying files. Live callers use
the reconciled ownership view. Read-only callers use
`DiscoverPublicationInventory` and project ownership from the enabled,
name-deduplicated declarations with the same selector as reconciliation.
Incomplete or stale ownership withholds publication from opted-in
sources. Known empty ownership is distinct from unavailable evidence, so
asset-only coexistence continues to apply.
See [plugin publication admission](../../internal/plugin/publication.go).

- **CLI and MCP tools.** `admitToolCatalog` and
  `catalogPluginEligibility` guard the live CLI and MCP catalogs before
  schema reads or last-resort admission. Static `collectBootstrapTools`
  checks `AdmitBundlePublication` before projecting schemas. A degraded
  embedded fallback supplies an unknown ownership view and so withholds
  opted-in sources. CLI registration replaces its previous proxy
  projection before installing the admitted catalog.
  `projectlessBundleTools` and `projectLocation.rejectedTools` apply the
  same check before building refusal definitions.
  See [live catalog admission](../../internal/app/app_bundle_admission.go)
  and [CLI bootstrap](../../internal/cli/pluginproxy_bootstrap.go).
- **Skills.** `loadActivePluginBundles` excludes the source and its reader
  before `assets.Aggregate` runs for install or install-check. On the next
  install, the existing plan and index withdraw previously managed skill
  outputs. `generateSkill` checks admission before probing `skill.md`.
  Its `QueryMetaSkill` fallback also checks the active `meta` binding and
  source identity before calling the transport.
  See [install discovery](../../internal/cli/install_assets.go) and
  [skill generation](../../internal/cli/skill.go).
- **Docs.** `RegisterDiscoveredPluginDocs` and
  `RegisterManagedPluginDocs` check admission before reading doc assets.
  `docPublication.refresh` checks the current binding and manifest before
  allowing a refresh to read or reuse content. An ineligible source's set
  is replaced with the empty set through `docs.ReplacePluginTopicSet`.
  The refreshed catalog excludes that owner before qualified or
  unqualified lookup, including when a cached body exists. Admitted
  sources keep the rank, provenance and read-failure behavior in
  [ADR 0013](../adr/0013-documentation-precedence-and-provenance.md).
  See [docs registration and refresh](../../internal/app/app_doc_publication.go).

A caller with a managed transport handle can send only requests for the
retained marked components when those are its sole runtime bindings.
A call to `docs`, `skills`, `meta` or `tools` on a Git-only transport
returns `FORBIDDEN` with error kind `protocol_only_component` at host
admission, before a request reaches the provider. A handshake can advertise
handlers without granting their use. Lifecycle frames and health pings
keep the retained route operable.
See [transport admission](../../internal/plugin/publication_transport.go).

#### 4. Downstream compatibility and version skew

The inspected downstream storage provider's own stdio package manifest
declares storage, daemon and tools among its components. It omits
`git_host` and `protocol_only`. It needs no manifest change to keep those
bindings. When a downstream provider implements the Git protocol, it may
mark that component to opt into this publication rule. The field alone
adds neither Git methods nor a host land command.

The shape is additive for a new host reading an old manifest. The
omitted field defaults to false and existing enabled component and tool
declarations keep their current rules. A provider configured for landing
still needs the declared, callable Git contract.

This skew affects a user-installed weft-local newer than its host and
downstream installations running an older vendored host against a newer
manifest. An older host applying its closed JSON schema rejects the
unknown `protocol_only` property and refuses the package before
activation. That refusal is the intended fail-closed outcome under the
no-legacy rule.

The inspected older runtime readers can accept the manifest when schema
validation does not run. Their YAML and JSON decoders ignore the unknown
field, so the older runtime can keep the wider catalog eligible. Deploy
the updated host with its staged bundled package. A user-installed or
downstream package that relies on the publication boundary requires an
updated host. The publication policy has no stdio version negotiation.

#### 5. Alternative rejected — bind Git to the storage owner

Requiring the active storage owner to serve `git_host` could let
weft-local remain unbooted when it loses its other components. It would
also make landing unavailable whenever that backend lacks Git support,
even if a trusted local adapter can serve the repository. A separate
component lets the operator choose the Git authority and keeps task
completion and evidence policy with the task provider. Core owns the
generic manifest field, ranking and routing. Plugins own the Git effect
and all task lifecycle decisions.

[ADR 0020](../adr/0020-run-identity-and-dispatch-placement.md) and
[ADR 0021](../adr/0021-run-event-log-and-resume.md) reserve integration
for the coordinator after delivery. [ADR 0025](../adr/0025-self-hosted-worker-fleet.md)
authorizes only the fleet's create-only result publication during a run.
The proposal keeps those boundaries and follows the existing
component-by-component boot rule in [plugin guidance](../../internal/plugin/AGENTS.md).
The field describes how an arbitrary protocol binding affects publication,
consistent with the neutral-core rule in
[ADR 0016](../adr/0016-a-verification-surface-must-be-shown-expressible-before-it-is-built.md);
it also preserves the ranking and admission principles of
[ADR 0008](../adr/0008-review-owner-ranks-by-declared-gate-types.md) and
[ADR 0013](../adr/0013-documentation-precedence-and-provenance.md).

## Decision 4 — Declared verification on the rebased tree

**All required landing gates must pass.** Manual acceptance under Decision 5
waives no gate. If `verification` requested human review, evaluate it again
on the rebased tree. Red, unavailable or another request for review blocks
the update. A dispatch-only gate keeps its historical verdict and its
normal workflow obligations. The journal and each affected land receipt
record the acceptance ID, reviewer, time, terminal operation, requesting
gate when present and `waived_gates: []`. An engine request may have no
gate name. An escalation supplies no completion gate receipts. If Decision 3
requires a source receipt, its absence still blocks preparation.

Weft-local resolves the project's active workflow as declared by the
project and the policy owner, using the ADR 0009 resolver, the tiered
`core/process.LoadProjectWorkflowFile` and the same parse and static
inventory validation used for dispatch and workflow authoring. It resolves
against the admitted candidate checkout, preserving the active selection,
tier precedence and collision failures. The phase for Release I is
repository verification. Select the registered `verification` gate from
the active definition's verification bindings, coalescing repeated
bindings for the same project gate into one evaluation. Other workflow
and transition gates keep their existing execution and completion paths.
An absent binding, missing handler or tolerated unavailable gate supplies
no landing verdict. Use the existing `runtimegates` verification runner
and weft-local verification policy loader for the commands declared in
`.weft/process.yaml`, including existing Go fallback, timeout and
environment semantics. The item cannot supply commands, a replacement
workflow or a gate bypass. This reuses the check the repository declares
and keeps its policy with the current owner. See
[verification pipeline](verification-pipeline.md#repository-verification)
and [gate authoring](gate-authoring-surfaces.md).

For ordered commands and explicit test prefixes, weft-local resolves
`verification.environment` from the selected declaration. The prepared
candidate repeats the checks before any command or build, even after a
qualified source pass. Package selection uses the rebased target, so
a source build with `no_packages` cannot skip tests selected here. Required names
must be present in the verifier's isolated environment. Tool probes use
its search path. Missing prerequisites stop verification with
`verification-unavailable` when drain is confirmed. A nonzero evaluated
command remains `verification-red`. An image is advisory and supplies
no proof of execution in a container.

Bind the admitted workspace to the actual linked checkout, prepared head,
tree and base before executing. Use the existing allowed linked-worktree
root checks for local verification. Pass committed-candidate evidence
through the existing verification gate runner. Do not mint run or lease
attestation for this coordinator invocation. Resolve commands and read
inputs from the candidate and capture the digest of the resolved
definition, command policy and gate identity. Supply the rebased target
OID as the comparison base. A policy-changing result is reviewed at its
original submitted head and the effective candidate policy is recorded.
Planning, evaluation and status share the pinned gates installation and
verifier record. The plan reserves one operation under its record lock.
Evaluation consumes that reservation after rechecking the digest. Status
uses the same lock to confirm drain or close an unentered reservation.
For green, require an actual evaluated pass with the direct subprocess
outcome from the existing process runner. Inapplicable, skipped and
environment-only approvals supply no pass. Check the worktree identity,
head, index and tracked files again after the command. Logs, build outputs
and caches use the existing isolated execution/runtime paths outside the
operator checkout. Only the candidate's frozen Git objects can be applied.
Commit-sensitive checks certify the commit on which they ran. Release II
checks on the actual integrated commit supply separate post-merge evidence.

This policy uses the repository's existing expressible command forms.
A repository with the emulator failure can declare the emulator suite in
its existing `verification.commands` plan or in its configured runner.
Land evaluates that plan on each rebased tree before any write. Coverage
still depends on the declared plan including the check. Release I adds
neither language-based test inference nor a second verification schema.
Tests must demonstrate a branch that passes on its old base and fails on
the new one, with the target unchanged.

## Decision 5 — Engine and review evidence

For a dispatched result, resolve exact run ID, attempt, project, provider
scope and canonical delivery tuple. Except for the human-review amendment
below, require the confirmed successful
terminal delivery selected by the one `RunFinalizer`, with the original
base and the retained ref resolving to the recorded head. Compare the
run binding against the terminal operation and any run-state visit used
for engine attribution. A run ID, task status, prepared terminal, empty
terminal payload or retained recovery snapshot by itself proves no
successful result. These checks prevent an unrelated or stale run from
authorizing integration. Stage and engine-session continuity for both
in-tree placements is recorded by `internal/daemon/runstate` in
`daemon.db`. Read it as execution evidence, with acknowledgment and
delivery coming separately from the finalizer's receipt owner.

- **Ad hoc.** Reuse the confirmed terminal operation and managed result
  binding in the project's `.weft/daemon.db`. Factor the read from the
  `adhoclease` receipt owner used by `WithCompletedWorkspaceResult` and
  keep its settlement check. Read the `runstate` visit when present for
  attribution. The `weft run inspect` projection can show preparation
  without acknowledgment and is not the resolver. The usual
  `refs/heads/weft/lease/<workspace-id>` comes from the retained
  `WorkspaceResultRef`, captured by the managed provisioner and confirmed
  by the finalizer. Never reconstruct it from a queue or task identifier.
- **Pool.** Query the pinned placement's acquisition and terminal receipt
  owner with the same project, run and attempt. For a core-owned pool use
  its admission identity and `poolstore.InspectTerminal` in the project
  daemon store. For the provider-owned local pool use the weft-local
  historical grant and confirmed worker operation path under
  `pluginserver` and its storage provider. Keep the exact result
  descriptor with the acknowledged operation if the existing receipt
  only retains an acknowledgment. The runner already passes the result
  through `WorkerCompleteParams` to that handler. Such a projection belongs
  to the same terminal effect transaction. It must never backfill a result
  from a current branch or a task status. An older record that cannot
  prove the tuple refuses. A future fleet result has the same receipt
  contract and uses its recorded attempt-named result ref.
- **Manual.** The operator supplies a registered engine name and opaque
  session reference, together with the explicitly nominated source
  interval. Resolve a read-only session artifact through the engine
  adapter and operator-selected session custody, outside the candidate
  checkout. For weft-local use the native Pi session format and existing
  session inspector as the reference path. Match the session ID and
  recorded workspace to that repository, require evidence of an actual
  engine turn, and record the session digest and the operator's binding
  to the submitted head. Providers may resolve another engine's session
  through its own adapter. A free-form string, an unresolvable session,
  or a lane's assertion without a session artifact refuses. Session
  evidence attributes execution. The independent review and verification
  establish what can land.

**Human-review amendment (KB `e823e66c`).** A confirmed ad hoc
`HUMAN_REVIEW_REQUESTED` escalation can land directly from pending review.
The host compares the frozen delivery, settled operation, task attachment
and live retained branch. Weft-local requires the current human acceptance
of the complete original `base..head`, bound to that run, attempt and
pause. A failed run, refused delivery, different escalation or agent-only
approval cannot qualify. A raw manifest cannot select this exception.
Recheck the same approval before a new preparation and before applying
the verified candidate. If the retained head changes, refuse the update.
After an uncertain write, reconcile its original receipt before settlement.
The weft-local audit records integration without completing the paused task,
answering its question or granting completed-branch removal authority.

For all placements, resolve a code-review receipt for the canonical
repository, original head and reviewed base, with its verdict, issuer and
coverage. Weft-local accepts a complete applicable `review_results`
record with independently sourced, revision-bound evidence and whole
result coverage, or an independent review artifact admitted from
operator-controlled evidence custody. The latter is a bounded closed
record keyed by review reference with repository, base, head, reviewer,
terminal verdict and a resolvable evidence locator and digest. The
operator authenticates the reviewer and imports the artifact outside
source-controlled inputs. The provider verifies receipt identity, bytes
and the reviewer identity against the supplied engine attribution.
Use the existing review evidence owner and exact-commit principles from
`internal/releasecode`. The release-level result is usable only if those
bindings and coverage match this item. A `source_sha` fingerprint alone
does not bind a result head. Structural-only reviews, truncated scope,
pending/unknown verdicts, author assertions and unmatched evidence
supply no approval. A recorded revision or rejection verdict refuses
with the separate adverse-verdict code. The queue accepts only a resolved
applicable `APPROVED`. It does not rewrite or invalidate the review
record during rebase. A source update needs its own matching review.

## Decision 6 — Task completion and flags

A task-backed dispatch names the exact task held by its original provider
admission. The provider confirms it against the recorded result
association and does not accept a manifest override. A taskless run
names no task. A manual result can explicitly name one in the same
project and store; the policy owner validates it and binds that reference
to the admission. No selection from branch names, PR text or task titles.
A nonexistent or foreign nominated task refuses admission. A task omitted
by the result has the explicit `no task named` disposition after landing.

Only after confirmed tree equality call `storage/land_settle` on the
installation that admitted the task. Weft-local
routes through the same provider service used by `tasks complete`,
`TaskService.CompleteTo`, its shared completion handler and lifecycle
compare-and-swap. A legitimately claimable unclaimed task can first take
the existing ordinary claim path under the authorized actor. Otherwise
use the authorized claimant and retain existing completion-lock, process,
transition, precondition and gate checks. The coordinator cannot borrow
somebody else's claim, invent a terminal state or pass force. Preserve
the completion refusals in KB `6e78af44`. The provider owns all status
decisions and audits, including escalation under KB `c49189e8`.

Weft-local currently uses its unfinished-dependency check at implementation
entry. Its ordinary completion API does not promise to recheck it. In
this slice, put the landing-specific dependency requirement inside the
existing completion service operation for the landed request. Reuse the
same dependency reader and blocker rules under the existing task
lifecycle transaction with the current task version. An unfinished
blocker therefore refuses before the task mutation even if it was added
after the task was claimed. Keep ordinary completion entry semantics.
Apply existing process and gate refusals through the usual service and
store interface, without direct queue-side SQL.

Write the queue/item and stable operation key, merge commit, verified
tree, policy digest, verification verdict and evidence references for
engine, review and verification into the completion summary and provider
audit. A normal dispatched terminal may already have completed the
named task. Reconcile that provider-confirmed completion and attach the
land evidence through the provider's existing audit store. Do not reopen
it or emit another terminal report. Terminal status alone does not
authorize attributing a different run's completion to this result.
Use the store's transaction and existing audit lookup to replay the same
settlement key without duplicate progress or misattributing earlier
completion. An indeterminate completion must be reconciled against the
same provider operation evidence.

For a completion refusal, keep the landed Git receipt and task state,
and append a status-neutral progress entry with the exact refusal,
merge commit and operation key. Use the normal `LogProgress` path when
the actor and lifecycle permit it. For statuses or locks that forbid
ordinary actor progress, the task provider records an attributed
coordinator observation in its existing progress store through the
provider audit operation. It does not relabel the task or override its
claim. If the provider cannot acknowledge the audit, report that as a
flag too and keep retryable evidence in the queue journal. One flagged
item does not stall the next eligible landing. This lets the provider
preserve its task policy while making incomplete merge bookkeeping
visible and recoverable.

## Decision 7 — Deploy hold

`weft land hold set --root ROOT --target TARGET --reason REASON` writes a
durable coordinator hold for that canonical project, repository and ref.
`weft land hold status` shows its identity, reason, actor, timestamp and
revision. `weft land hold release` takes the same target and expected
revision so a stale release cannot remove a newer hold. Use the same
operator authorization as land. Retain the record and its audit in the
coordinator's runtime state.

Read the hold before each item, then recheck it inside the narrow effect
lock shared with the hold writer immediately before the conditional
update. Hold acknowledgment waits for an update already admitted under
that lock to settle. A pending uncertain write must be disclosed as
unconfirmed. The hold prevents the next admission and does not establish
a deploy-safe boundary for an earlier uncertain write. Verification in
progress can finish or be cancelled without advancing the target. Return
`held` and the resume command after releasing the hold. No auto-expiry
or force exists. The hold is distinct from a worker process hold and from
the maintenance intent journal. It grants no override to either owner.

## Decision 8 — Release slices

### Release I slices

1. **Git-host land capability.** Ship the versioned Git methods,
   stdio conformance suite against weft-local, pinned updates and
   isolated rebase teardown. In a real bare remote fixture prove a
   successful update and concurrent target movement refusal. Compare
   the operator checkout's HEAD and status before and after, and verify
   Git has no landing worktree left on success or abort. A real conflict
   must abort cleanly with an unchanged target.
2. **Land queue.** Ship the foreground CLI, ordered state machine,
   receipt journal, declared verification on the rebased tree and
   pinned update/read-back. Use the normal CLI root and assert help.
   Prove three real integrations in order with tree equality after
   each, a moved target between verify and write, a red rebased tree,
   a read-back mismatch and a real conflict in the second item of
   three. Check the retained prefix, exit contract, empty cases and
   cleanup. Show removal of the target pin and removal of the tree
   check each break their respective assertion. Register the
   code-generated exit and reason references. Provide the typed
   settlement and admission extension points used by the next slices.
3. **Land admission and hold.** Ship the evidence and hold gates and
   refusal guidance. Compare admitted matching finalizer and review
   receipts with missing and mismatched records. Show a hold between
   items, then release and resume with one write per item. Prove the
   admission test fails when its evidence check is removed.
4. **Task state from merges.** Ship the existing provider-path
   completion and status-neutral flagging. Prove the claimable-task
   path keeps merge commit and verified tree in the completion summary,
   an unfinished dependency refuses and records the flag without
   blocking queue continuation, and an unnamed result changes no task.
   Check that a flagged queue exits with the distinct code. Show the
   completion test fails when the provider call is removed.
5. **Release integration.** From the installed binary at the deploy
   commit, record two real retained results landing in order on a scratch
   target with equal verified and resulting trees, and both named tasks
   completed with land evidence. Record a missing-evidence refusal and
   its nonzero exit. Run `make check-full` on the deploy commit on Linux
   and m5 per the release contract, with source evidence for any
   pre-existing failures. Record the release-scoped independent review
   or its audited deferrals through the normal deployment gate.

The slices use real temporary repositories and a per-run isolated HOME
via `tools/check-runtime-isolation/run-isolated` for repository test gates.
Use `runtimeenv.Run` in test packages, maintain the serialized entry paths,
and use bounded fixture commands and fake engines. Check touched packages,
`lint-core-purity` and `TestM0Source` per the implementation tasks. Plugin
manifest and schema edits require `make stage-bundled-package` before the
binary and verification build. See the [maintainer guide](../maintainer-guide.md#verification-traps).

### Release II tasks

#### C — Provider-neutral post-merge checks and cascade watch

Implement the CI observation and watch contract above, with a weft-local
adapter that uses a declared local command through the existing isolated
process path at the exact integrated commit. Another installed provider
can supply the same contract over its own CI service. Keep a journaled observation handle
while direct and cascade results settle. Start the next item after
its predecessor's declared direct checks pass. Watch the later cascade
concurrently. Publication of a failed observation and admission of the
next write share the coordinator effect fence. Whichever is admitted
first determines whether that update can start. The watch can stop the
queue after a task was legitimately completed on confirmed integration.
Keep watching after the final merge until outstanding required
observations settle or an explicit deadline/cancellation produces a stop.
This preserves the distinction in KB `151c0632` between direct tests and
the later deployment cascade.

1. A core conformance suite exercises the versioned methods, full commit
   and execution identity, authoritative expected roster, malformed
   results, and the local command adapter through the real provider.
2. With direct green and a pending cascade for the first commit, the next
   item can land. If the cascade reports red before the following write
   fence, that update is never sent and the queue reports the failing
   commit and check. Prove a direct failure stops before the next write.
3. Queued, refused, cancelled, timed out, incomplete-roster and unavailable
   observations never produce a pass. Match the exact commit and check
   identities, including when observations arrive out of order.
4. Cancel and resume while a watch is pending. Reuse its observation
   identity, keep the landed prefix, and prove no duplicate Git write or
   duplicate direct-check launch. Final success requires every outstanding
   required watch to have a confirmed acceptable outcome.

#### B remainder — Refuse a target without green required checks

Use the CI capability from C to require an authoritative verdict for the
target commit before any landing update, including item one. Base the
decision on the declared required direct checks for that commit and the
known state of active cascade watches. Check again at effect admission
and send the Git write with the same expected target. A previously green
commit or a pending run cannot authorize an update to a different commit.

1. An initial red required check refuses with `target-checks-red`.
   Missing, pending/queued, refused or unavailable required verdicts
   refuse with `target-checks-no-verdict`. Each refusal leaves the target
   unchanged and identifies the exact commit and missing or red check.
2. A green verdict for an earlier commit cannot authorize the current
   target. Move the target after the check and prove the update fence
   refuses and nothing later lands.
3. Exact green required direct checks admit a control item. An explicitly
   computed empty required roster can admit when policy authoritatively
   declares no applicable required checks. An empty observation cannot.
4. Mutation proof removes the target health requirement and makes the
   red-target fixture fail. There is no queue override for landing a fix
   on red. An operator uses the repository's separately authorized
   recovery procedure.

#### E — Declared stacked results and base-change evidence

Allow an item to declare its predecessor and the exact original
predecessor head on which its delta depends. Keep input order. Validate
unique IDs, an earlier predecessor, acyclicity and source ancestry
before any effect. Use the predecessor's recorded landing receipt and
the declared old base to replay the dependent patch interval onto the
current target without replaying the predecessor's work. Publish the
base change before admitting its update. The policy provider uses its
existing task progress path to notify a named task's owner and returns
the notice receipt. The coordinator also includes the original base,
predecessor's integrated commit, effective target base and new candidate
in the land report keyed to the original run or manual result. A
taskless result gets the same notice in that report. The owner can
receive or retrieve it after a run ends. This observation grants no
authority to modify the run or report a second terminal outcome.

1. Land a real two-item stack whose predecessor changes commit identity.
   The dependent patch lands once, its rebased tree is independently
   verified, and the notice identifies the old and new bases.
2. Refuse a missing, forward or cyclic dependency before writes.
   A known unlanded predecessor blocks its dependent. A changed
   predecessor source head requires a refreshed dependent declaration
   and matching evidence. Unrelated queues retain Release I order.
3. A conflict in the dependent interval aborts cleanly and leaves the
   confirmed prefix and original branches intact. Stop before successors.
4. Resume after the predecessor lands and before the dependent update.
   Reuse the predecessor receipt and base-change identity, reverify the
   dependent against the current target and emit one notice per accepted
   preparation identity.

### Verification and cleanup deadlines

The weft-local landing adapter caps candidate command execution at eight
minutes. The host allows up to nine minutes for the gate call, including
planning checks inside evaluation and return of the result. After evaluation,
the coordinator makes a bounded 15-second drain-status request. When that
reply is unavailable, the common release path permits one additional
15-second drain-status attempt. Each wait starts from an independent context.
The checked Git release has a separate 45-second deadline. A missing positive
drain receipt leaves the operation journaled with `cleanup-unconfirmed` for
resume. The cancellation path prevents further target writes and preserves any
write acknowledgment already received.

### Failure evidence and boundaries

| Observed failure | Effect boundary and proof |
| --- | --- |
| All builds passed and a wrapper exit halted the queue. | Typed gate results and the single terminal-outcome mapping prevent a log parser, last shell expression or wrapper pipeline from supplying the decision. The real CLI tests cover a green control, refusal, stop and flag. |
| A result landed on main after a predecessor broke it. | Release II binds green direct checks to the exact target before the conditional write, with a red and a no-verdict control. The post-merge watch detects failures, including later cascade failures. Release I has no target health check. |
| Missing emulator suites let a result break main. | Release I runs the configured verification plan on the actual rebased candidate and withholds the write on red. A test executes the declared failing command on that tree. The repository owns the command roster. |
| A missing PR body was reported as “no merge result.” | The reference Git update needs only the typed input and provider receipt. Validate any provider-required metadata before effects. Report the actual refusal or the unconfirmed write explicitly. No path to success depends on log markers. |
| A shared worktree switched during the queue. | The provider owns an isolated detached checkout, immutable candidate and conditional Git update. Test that the operator checkout is unchanged and simulate the target race. Read-back tree equality detects an integration mismatch after the write. |
| Merged tasks stayed in progress or hit an ordering dependency. | The tree-confirmed receipt automatically reaches the normal provider completion path. Its existing authority and the provider dependency check prevent an invalid status transition. A progress flag and nonzero exit make unresolved completion visible. Advice identifies the blocker and recovery operation. |

## Open questions for the operator

None. The design review approved this design and the operator ratified
the ADR amendments on 2026-12-07 (KB `b3437363`).
