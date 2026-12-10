# ADR 0004 — Gate declarations select implementations; they do not create them

> Publication note (2026-11): product names and internal work-item identifiers are redacted; the record is otherwise unchanged. Originals: the archived repository.

- **Status:** Accepted; operator-ratified 2026-09-19
- **Date:** 2026-09-18
- **Decider:** implementing Codex agent for an internal weft task;
  the supervising reviewer's ruling to preserve permissive parsing without
  enabling KnownFields was the one reviewer input to this decision.
- **Related:** an internal release (AE); PRs #1122/#1124/#1125
  (waves 1–3).
- **Related:** an internal worker-loop task

## Context

The overview taught a declarative gate implementation that the project loader
rejects. The authoring CLI accepted the same file. Generated catalogs were
registered but absent from the build's generated-artifact guard, allowing
stale documentation to merge. The false script configuration affordance also
survived in the Go type despite having no runtime consumers.

## Decision

Preserve loader acceptance semantics except for removing unused typed fields.
Do not enable YAML KnownFields: that would change acceptance of every provider
workflow, beyond this task. Keep the existing raw-map tier-1 rejection and
reuse it in the authoring CLI after parsing, before inventory validation.

The following is the compatibility disposition adopted by this decision.
Tier 1 is `.weft/process.yaml`; tier 2 is `.weft/workflows/default.yaml`;
tier 3 is plugin-provided data; tier 4 is the core embedded fallback.

| Field | Tier 1 | Tier 2 | Tier 3 | Tier 4 |
|---|---|---|---|---|
| `deterministic` | Rejected in any non-empty body | Validated names; inert | Validated names; inert | Validated names; inert |
| `stochastic` | Rejected in any non-empty body | Validated; presence honours acceptance verifier opt-in only | Validated; presence honours acceptance verifier opt-in only | Validated; presence honours acceptance verifier opt-in only |
| `dimensions` | Rejected in any non-empty body | Validated; inert | Validated; inert | Validated; inert |
| `threshold` | Rejected in any non-empty body | Validated; inert | Validated; inert | Validated; inert |
| `type` | Rejected by raw-map check | Ignored as unknown key | Ignored as unknown key | Ignored as unknown key |
| `command` | Rejected by raw-map check | Ignored as unknown key | Ignored as unknown key | Ignored as unknown key |
| `args` | Rejected by raw-map check | Ignored as unknown key | Ignored as unknown key | Ignored as unknown key |
| `timeout` | Rejected by raw-map check | Ignored as unknown key | Ignored as unknown key | Ignored as unknown key |

The stochastic exception means a non-empty list under `acceptance_check`
enables its local stochastic verifier when that initialization path is active.
Endpoint and regime must be non-empty but their values do not configure
routing. Other gates gain no stochastic implementation from these fields.
Tier 4 describes how that parser handles metadata, not a new configuration
surface or an assertion that the current fallback enables the verifier.

Delete the script fields from `core/process.GateConfig`. Previously they were
decoded but unread. Well-typed values had no execution effect; now the keys
are ignored outside tier 1. Malformed values for these former fields also no
longer trigger their old Go-type decoding errors outside tier 1. Tier 1's
raw-map check still names the keys. Preserve permissive parsing deliberately.

Generate the overview catalog, evidence help, and empty-map binding example
through the existing `gendocregions` command and registry. Generate the script
stdout/migration contract from `gatecatalog.ScriptOutputContract`, shared with
the runtime error. Empty gate or bundle catalogs must fail before emitting
Markdown. Use docregions Verify as the read-only `verify` command in CI, Sync
in `make generate`, and cover every registered target in generated-artifact verification.

Mechanism update (2026-10-17): the original implementation repeated those targets
in `GENERATED_PATHS`. Verification now derives them from the same registry through
its existing parser, unioned with whole-file producer registrations. This preserves
the coverage decision above without requiring a second region-target list.

## Evidence and rationale

The whole-repository Go reader inventory follows `ProcessDefinition.Gates`,
its internal alias, `GateConfig`, and field selectors. Only validators and
initializers read deterministic names, dimensions, and thresholds. The two
stochastic presence consumers are `internal/app.shouldEnableStochasticACVerifier`
and `plugins/weft-local/internal/runtimeinit.shouldEnableStochasticACVerifier`.
No production reader existed for the deleted fields. One test-file consumer,
`tools/gen-weft-process/main_test.go`, asserted that generated project-local
gate bodies were empty; it was updated to check all four remaining fields.
The initial reader inventory missed this assertion. The reachability instrument
is the reader inventory plus `go vet ./...` run separately in the root,
`core/`, and `sdlc-contract/` modules, which also compiles test files; build
success does not cover those consumers. A temporary mutation disabling the
fields' YAML decoding left all tracked process-workflow load outcomes and the
repo's `workflow show` output unchanged; core process tests passed in both arms.
Passing tests alone are not reachability evidence.

The tracked YAML inventory found no script keys under top-level gate bodies.
The example plugin's illustrative gate used inert deterministic/scoring
metadata; replace that body with an empty declaration and explicitly retain
its unresolved-name waiver. Its asset-only manifest supplies no executable
component, so authoring validation cannot demonstrate end-to-end execution.

## Consequences and limits

Correcting these docs does not make `validation`-style custom gates work.
Weighted-dimension custom gates are not reachable from `.weft/process.yaml`,
and no host path constructs them from the retained provider metadata either.
The worker-loop pass-through in an internal task is unchanged.
The direct gate protocol catalog is not proof that every worker dispatch path
invokes every advertised capability.

`verify-generated` compares to HEAD: after regeneration, uncommitted generated
changes correctly remain red until committed. The read-only region check can
prove working-tree currency before that commit. Neither check validates
unmarked prose or proves the generator chose the right source.

## Alternatives rejected

- Enabling strict unknown-field decoding: an unrelated compatibility change.
- Implementing YAML script or weighted gates: a new execution surface, not a
  repair of the documented contract.
- Calling all metadata inert: would erase the real acceptance verifier opt-in.
- Copying catalog tables or checking prose assertions: would retain multiple
  drifting authorities instead of generating from the runtime catalog.
