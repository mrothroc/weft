# Parameter contracts at the local tool boundary

The bundled `weft-local` plugin enforces two parameter contracts before any
handler runs, both derived from generated artifacts rather than restated in Go:

1. **Consumption.** Every advertised parameter reaches the handler for its action,
   and a parameter the action does not consume is refused.
2. **Required fields.** Every field an action's schema marks `required` is present
   and non-blank, or the request is refused.

Both refuse with `INVALID_PARAMS` naming the parameter.

## Consumption: every advertised parameter is consumed

The schema universe is derived at test time from every `schemas/*.json`, including
shared root properties, single-operation schemas, and nested object leaves.
Handler consumption is derived separately from typed registrations, reflection over
JSON fields, and AST reads/forwarding in the selected handler and request helpers.
Unknown registrations or missing handlers fail rather than disappearing from the
sweep. `TestParameterConsumption` prints every action, including clean actions.

`schemas/full/*.json` retains the full definitions. `make generate-schemas` first
refreshes task lifecycle/update fragments, then applies the exact triples in
[`internal/paramcontract/baseline.go`](../../plugins/weft-local/internal/paramcontract/baseline.go)
to produce advertised schemas. This inventory is NOT a test ignore list. Deleting
an entry restores the property and makes the schema-derived guard fail until it is
wired. A consumed baseline entry fails the staleness guard, and every entry must
name the filed task that retires it (`TestParameterContractArtifacts` rejects a
placeholder).

The same generation derives
[`internal/paramcontract/consumed.json`](../../plugins/weft-local/internal/paramcontract/consumed.json).
The typed handler boundary checks every supplied key against this action-specific
contract before decoding or calling services. The MCP host injects worker-lane
context into a plugin request only when its schema sets `_worker_lanes` to
`true` for the requested action under `x-weft-injected-inputs`. A missing or empty
declaration opts in to no actions. The `weft-local` generator derives this
metadata from the fields each action consumes. Null, zero, unknown nested keys,
and fields consumed only by other actions are refused, naming the parameter and
suggesting removal. Consumed legacy aliases and internal request fields remain
supported. The artifact guard compares generated contracts with fresh analysis of
handler source, preventing stale runtime permissions.

This was an immediate breaking change: a script passing a now-ignored flag stops
working on upgrade. Suppressed parameters are absent from discovery and CLI help,
so users are never directed to pass a known-unconsumed parameter. Full definitions
retain them for repair.

Consumption is a structural boundary property, NOT proof that the value was
persisted correctly, that every branch uses it, or that downstream service logic
honors it. A whole nested value forwarded to a service counts as consumed;
read-back tests remain necessary for persistence. A baselined triple is a KNOWN
tolerated defect, not a verified-clean one. Unsupported syntax must extend the
analyzer and its tests, not introduce a guard-side exemption.

### Decision (b) — accept the loss of generated branch closure

When the suppression baseline was emptied, `Suppress` passed through the full
definitions for tools with no entries. This removed the generated
`additionalProperties: false` on action branches in the advertised and shipped
bundled schemas for `decisions`, `knowledge`, and `releases`. A caller validating
directly against those schemas can now pass an extra property such as `status` on
`decisions search`. The host's MCP `tools/list` already flattened these branches
out of its input schemas.

Accept the loss because it changes schema-only validation of extra keys, while
the same unconsumed keys are still refused at dispatch. The bundled `weft-local`
plugin enforces the action's generated consumption contract before typed decode
or handler execution. Both revisions refused `status` on `decisions search` with
`INVALID_PARAMS`. The newly accepted `offset` on that action comes from the change
to what the handler consumes.

A structural diff of the old and new generated and staged schemas, keyed by tool
and action, would have caught the removed branch constraints at the time.

The [`doc-regions` schema](../../plugins/weft-local/schemas/full/doc-regions.json)
also passes through suppression without branch closure because it has no
baseline entries. This decision covers that closure question. The doc-regions
schema-shape follow-up covers [per-action advertising](#scope-of-the-consumption-contract).

### Scope of the consumption contract

The consumption contract establishes that each advertised name reaches the
selected action's handler. A shared handler can satisfy that relation even when
one action ignores a forwarded value. In doc-regions, the handler forwards
`paranoid` for every action. Verify and sync can use it to run generators twice.
List discovers regions without running generators, so its branch does not
advertise the flag. Direct dispatch still accepts it on list as a no-op because
the generated contract records the forwarding. Each action refuses unknown keys
through the same dispatch check described in [decision (b)](#decision-b--accept-the-loss-of-generated-branch-closure).

The [release-status enum repair](../../plugins/weft-local/handlers_release_create_status_test.go)
found that create and update accepted `archived` even when their schemas left it
out. The [alternatives type repair](#schema-types-compatible-request-decoding)
found that the decision creation schemas advertised a string that the handlers'
array-only decoder refused. Both satisfied the name-level relation.

Under [ADR 0016](../adr/0016-a-verification-surface-must-be-shown-expressible-before-it-is-built.md),
these cases do not justify a unified guard. The release lifecycle exposes a
finite runtime status set to compare with its enums. The alternatives mismatch
is visible in a decode probe using the schema's advertised string shape. For
doc-regions, the derived schema and consumption map agreed about the forwarded
name, so detecting the mismatch required tracing what list actually does. The
existing artifacts express different parts of these contracts. Focused schema,
enum, and decode tests cover the observed failures with the evidence each needs.

## Schema types: compatible request decoding

`TestParameterSchemaDecode` enumerates the shipped schemas with
`paramcontract.Actions` and matches them to `RegisteredParameterTypes`, the
same typed registrations dispatch uses. It decodes each property into a fresh
request with unknown fields refused, including populated nested objects and
array items. Missing schemas or registrations fail the sweep. The `action`
discriminator belongs to dispatch and need not appear in the request struct.

This is a detection guard for incompatible JSON shapes, not runtime schema
validation or proof that every schema-valid value decodes. Number probes are
integral (existing number schemas feed integer fields), string probes use a
valid date-time, and enum/const probes use a declared value. Value constraints,
numeric ranges and custom-decoder semantics still need focused tests. Untyped
properties impose no type assertion.

Decision alternatives accept either a comma-separated string or an array of
strings through a shared decoder with labels. Both forms trim whitespace and
drop empty items before persistence. Alternatives reject other JSON types with
`INVALID_PARAMS` naming the field. Read-back tests cover both decision creation
actions. Both schemas declare a string or an array of strings. On the CLI,
`--alternatives` takes comma-separated text and `--json` can carry an array.

## Required fields: enforced once, at dispatch

`Plugin.HandleRequest` checks required fields before handler lookup, decode,
preconditions, scope gates and store access
([`required_fields.go`](../../plugins/weft-local/required_fields.go)). The check
reads each action's `required` list from the embedded derived schema
(`schemas/<tool>.json`), so adding a field to a schema's `required` enforces it with
no Go change. To learn what an action requires, read its schema; this doc does not
copy the lists.

- **Missing, `null` or blank is refused.** A string is blank when it is empty after
  trimming; `isBlank` in [`plugin.go`](../../plugins/weft-local/plugin.go) is the one
  definition, shared by this check and the handler-side `requireFields`, so the two
  cannot drift. Any other JSON value counts as present, including `0`, `false`,
  `{}` and `[]`.
- **A legacy bare `id` satisfies a required field only where two generated facts
  agree**: the schema property lists `id` among its `x-weft-cli-aliases`, and
  `consumed.json` marks `id` consumed for that action. Where they disagree the field
  is enforced strictly.
- **Cross-field one-of rules stay in the handlers**, because a flat `required` list
  cannot express them (for example `code review` accepts `code_files` or `files`;
  `tasks batch` accepts `update_fields` or the legacy `update`). Each such
  alternative is a row in `TestSchemaRequiredFieldsAcceptAlternativeShapes`, which
  drives it through `HandleRequest` and fails if the row names an action or field
  that no longer exists. Do not move a one-of into `required`: it would refuse the
  alternative spelling.

**Why.** `tasks list_deps`, `releases list_deps` and `tasks list_work_logs` passed an
absent or blank `id` straight to a store filter where `""` means "no filter", and
returned every row in the store, unscoped across tasks and releases. The same gap,
a schema-required field not refused before the handler, existed across much of the
plugin. Per-handler validators that only duplicated a schema-required field were
removed with this change; a handler keeps only the rules a schema cannot state.

`TestSchemaRequiredFieldsAreValidated` enumerates every action from the shipped
schemas and proves the refusal over a seeded store, and
`TestRequiredParameterContractDerivesFromSchema` proves the check reads the schema
rather than a Go copy.

## Validation

`make build`, `go test ./plugins/weft-local -run 'Parameter|Required' -v`,
`make stage-bundled-package`, and `make check`. Commit full inputs, advertised
schemas, runtime contracts, and staged bundled artifacts together.
