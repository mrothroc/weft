# ADR 0028 — Report the next transition's gates as a punch list

Status: Accepted (2026-12-21); operator-ratified 2026-12-21.

[ADR 0029](0029-owner-declared-reconciliation-actions.md) proposes an opt-in exception for owner-declared actions.

The operator's 2026-12-19 decisions put reconciliation in core, define the goal as a state of the entity's own process and limit the capability to reporting. The core purity rule in [CONTRIBUTING.md](../../CONTRIBUTING.md#core-domain-neutrality) applies to the algorithm, vocabulary and routing. Plugins own entity semantics, evidence and suggested commands. Core never executes a remedy, submits work, records an evaluation or advances an entity.

### 1. Request and path

`reconcile.Run(ctx, request, observer)` accepts `{"entity":{"kind":"sample","id":"7"},"target":"ready"}`. Use `entity.Ref`. Require each field separately to be nonblank, keep identifiers opaque and compare state names exactly. The active project and authenticated principal come from the host. No caller-supplied status, workflow path, provider, evidence, gate list or apply switch is accepted.

Parse the owner's original YAML with `process.ParseAndValidate`. Use `process.NewStateMachine`, cache its sorted `States()` once and validate both endpoints before checking for equality. Refuse `invalid_request`, `invalid_definition`, `unknown_current`, `unknown_target` or `unreachable_target` with the offending field or endpoints and a recovery hint. A declared current state equal to target yields `at_target`, no edge and zero gate calls.

Run iterative FIFO breadth-first search from current. For each dequeued state consider destinations in ascending Go string order, accepting only `IsLegalTransition` edges. Mark seen on enqueue and retain each state's first hop. First discovery selects the fewest transitions, breaking ties by lexicographic order of the entire state sequence. Explicit terminal exits remain possible, terminals acquire no implicit universal exits, and self-loops cannot requeue. Exhaustion means unreachable. For V declared states, search enqueues at most V states, probes at most V² pairs and uses O(V) additional space beyond the state machine. Check cancellation during traversal. Gate cost and results never change the route.

Evaluate only `transition.BoundGates(def, current, firstHop)` in binding order. Use zero-based position within that edge to distinguish duplicate names. No other edge, precondition, executor stage or prospective evidence enters this report.

### 2. Observation over the existing plugin protocol

Introduce an optional `daemon:reconcile-v1` declaration on the active daemon component. Route through the existing pinned `RouteDaemon` binding. For v1 the daemon provider must also be the selected storage owner for the subject. Compare the independent storage binding with the daemon owner before sending the reference and recheck both bindings before returning a report. Missing or split ownership yields `owner_unavailable`. This comparison grants no storage access. The owner must still authorize the kind and ID in the authenticated scope. Never pick a provider by credentials, probe unrelated plugins or fall back to a local store. A missing capability returns `observation_unsupported` with an upgrade hint.

Define two read-only operations on component `daemon`. Put method constants, DTOs and operation-specific codecs in `core/plugin/daemonproto`. Use the existing `core/plugin/transport` request and response envelopes, request IDs, deadline propagation, error codes and framing. Use `DecodeParams` with explicit presence checks, `DecodeDaemonResponse` and typed strict result decoding. Validate before sending and at receipt. A null, empty or mismatched success cannot become a zero-value verdict.

- `reconcile_snapshot_v1` receives the entity reference. The owner authorizes the read and returns the reference, opaque revision, mapped `current`, `process_name`, original `process_yaml`, its `definition_sha256` and observation declarations keyed by edge, ordinal and gate name. A revision binds the canonical entity and relevant evidence or an immutable read snapshot. The host verifies the name and byte digest. Return `entity_not_found`, `state_unmapped`, `lifecycle_unsupported` or `snapshot_unavailable` for missing entity, unmappable state, unsupported lifecycle or failed read respectively. An access refusal takes precedence and reveals no entity data.
- `reconcile_observe_gate_v1` receives that reference, revision, definition digest, `from`, `to`, `binding_index`, `gate` and mandatory `observe_only:true`. Return the same binding and snapshot identity with a canonical `result.Result` or a protocol error. Require an explicit boolean `passed` and matching gate identity. Use the owner's canonical binding options and evidence. Do not accept supplied overrides. The handler checks read access, snapshot identity, equality of `from` to current state, legal edge, binding occurrence and current declaration before entering a dedicated read-only evaluator. Pin evidence during the read or verify the revision again before answering. An unavailable consistent read cannot produce a verdict.

[ADR 0009](0009-active-project-workflow-dispatch.md) governs dispatch-backed workflows. Resolve through the same active loader and compare the resolved name and original bytes with the owner's answer. A fixed entity lifecycle instead comes from its owner's canonical definition. [ADR 0015](0015-plugin-owns-status-to-state-mapping.md) leaves status translation with the plugin. An enqueue start hint cannot stand in for the current state. Leave existing dispatch methods unchanged.

A wrong reference, changed revision, definition mismatch or binding identity mismatch invalidates the whole observation as `snapshot_mismatch`. Re-read on a new request. Treat loss of read authority as fatal. Propagate a latched daemon restart error intact. The observer interface carries these fatal errors distinctly from ordinary per-gate failures. Do not combine snapshots, retry against another owner or hide cancellation in a partial report.

### 3. Optional remedy

Add `Remedy *Remedy` with JSON tag `remedy,omitempty` to `core/result.Violation`. The object has `command` and `required_authority`. Require a nonblank single-line command without control characters and exactly `agent` or `operator` for a present object. Missing or null means no advice. Omit nil on output. Never infer authority from severity, retry policy or caller identity. Treat commands as untrusted display text.

Keep the existing `type`, `description` and `severity` fields, the gate alias and annotation alignment. Share remedy validation in `core/result` across observation boundaries. Malformed advice cannot grant authority or erase a rejection. For an otherwise decodable violation, retain its fields, omit invalid advice and flag `invalid_remedy` on the item. A malformed result that cannot be decoded yields a diagnostic for that binding. Old payloads retain their original shape. New consumers accept both shapes. Limit new production of remedies to compatible peers until older strict consumers have upgraded.

### 4. Gate declarations and item semantics

The provider declares a mode per binding occurrence with its read-only observer registration. `observe_only` means cheap and safe to inspect without effects. `expensive` requires a validated remedy to run the check explicitly with the right evidence and authority. The snapshot's `bindings` array contains metadata only, for example `{"from":"cold","to":"amber","binding_index":1,"gate":"survey","mode":"expensive","remedy":{"command":"sample survey 7","required_authority":"operator"}}`. It cannot add or remove definition bindings. If the active evaluator belongs to a different provider and has no verified read-only observation path, leave that binding unsupported. Unknown, absent, contradictory or malformed declarations disable observation. Workflow authors cannot opt an arbitrary handler in. No change to gate YAML, `Gate.Check`, `gates.evaluate` or `transition.Run` is necessary.

| Observation | Output in binding order |
| --- | --- |
| Expensive | One `not_evaluated` item with reason `expensive` and the provider's run remedy. Missing or invalid required advice yields `invalid_declaration` and no guessed command. |
| No safe observer | One `not_evaluated` item with `observation_unsupported` or `invalid_declaration` and a diagnostic. |
| Evaluated pass or valid non-applicability | No item. Apply the existing gate predicates. An explicit skipped approval yields `not_evaluated` with `evaluation_skipped`. |
| Rejection | One `violation` item per violation, in source order with exact fields and optional remedy. With no violations emit one `rejected` item using the reason or a neutral fallback. |
| Error, malformed verdict or per-gate deadline | One `not_evaluated` item with a stable reason and bounded, sanitized diagnostic. Continue with the next binding. |

Use the same disposition invariants as `internal/plugin.DecodeGateResult` for the shared result fields. Reject contradictory flags and a claimed pass with violations as malformed for observation. Reuse `gate.GateResult.IsNotApplicable` and `IsEvaluatedPass` after validating flags. There is no aggregate authorization verdict.

Evaluate sequentially with an independent child timeout of five seconds per cheap check, capped by the parent deadline. Cancel each child promptly. A late response cannot override the timeout. A cancelled or expired parent terminates the request. Use `gate.ClassifyEvaluationError` against the still-live parent and the evaluation error for known reasons, otherwise use `evaluation_error`. This is diagnostic reporting. Never turn an `on_unavailable` token into an approval or apply worker policy here.

### 5. Report and CLI

The second task adds `weft reconcile --kind sample --id 7 --target ready [--output-format json]` with `--json` as a shorthand. No apply mode. Default text shows entity, current and target, selected edge, coverage and one line per item with gate or run, reason, diagnostic or description, severity when supplied and any command with required authority. Escape control characters. Say “Already at target” or “No gate findings on this edge” for the respective empty cases.

For example, the text view of a partially observed edge would read

    sample 7   cold → amber   target ready   1 violation, 1 not evaluated
    shape   HIGH   Supply a boundary   [agent] sample set-boundary 7
    survey  not evaluated (expensive)   Requires an explicit run   [operator] sample survey 7

JSON mode writes exactly one object to stdout. Notices go to stderr. Use the canonical violation type for each finding and project its fields once into the item. The same report in JSON follows.

    {"version":1,"entity":{"kind":"sample","id":"7"},"process_name":"flow","current":"cold","target":"ready","status":"next_transition","next":{"from":"cold","to":"amber"},"items":[{"source":"gate","gate":"shape","binding_index":0,"kind":"violation","type":"missing","description":"Supply a boundary","severity":"HIGH","remedy":{"command":"sample set-boundary 7","required_authority":"agent"}},{"source":"gate","gate":"survey","binding_index":1,"kind":"not_evaluated","reason":"expensive","diagnostic":"Requires an explicit run","remedy":{"command":"sample survey 7","required_authority":"operator"}}]}

Always encode successful `items` as an array, including `[]`. At target omit `next`. Coverage is apparent from the selected edge and `not_evaluated` items. A refused request returns a typed error, rendered as one object with `version`, `status:"refused"`, `reason` and `diagnostic`, without a successful list. Exit 0 for a produced report including findings, expensive checks and explicit skips. Exit 2 with the full report when an error left a gate unevaluated, so incomplete gate coverage cannot pass for a clean report. Exit 1 for refusal or operational failure. Consumers must inspect items. This command grants no permission to transition.

### 6. Runtime gaps reserved for the second task

The host will append `source:"run"` items with `run_id` when known, `kind` (`gap` or `not_evaluated`), `reason`, `diagnostic` and optional remedy after gate items, ordered by run ID then reason, including at target when applicable. Correlate by authenticated scope, owner, store and subject, then run, attempt and generation. Never join by bare entity ID. Require explicit owner confirmation of run applicability. Use the source project's `internal/daemon/runstate` reader, dispatch journal, ad hoc issuer and authoritative pool provider as applicable. A read-only scoped projection may be needed. Do not initialize absent stores or infer pool leases from continuity rows.

- `run_missing` requires an explicit expected run binding and authoritative absence of its corresponding run. Ordinary undispatched entities and pre-entry queue waits do not qualify.
- `run_parked` reports a confirmed outstanding parked continuation awaiting human action or authorized resumption. Check owner disposition and matching source evidence. Suppress consumed or superseded parks.
- `lease_missing`, `lease_expired` or `lease_fenced` requires an in-flight acquisition expected to hold a lease and the authority's matching absence, expiry or generation loss. Exclude confirmed terminal, parked and normally released acquisitions.
- `terminal_unconfirmed` requires prepared terminal evidence and an authoritative outstanding settlement. A prepared visit alone cannot establish delivery. Ambiguous, changing or unavailable required evidence yields `not_evaluated` with `runtime_unavailable`, never inferred loss or clean health.

These are observations under [the lease lifecycle](../architecture/worker-lease-lifecycle.md). They cannot prove process death, free a hold, renew, requeue, resume or dispatch. No assumption about repeated admission keys authorizes a remedy. This first change supplies the gate report and observation contract only.
