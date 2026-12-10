# SDLC tool vocabulary

Providers run the same checks against their own schemas and registrations.
`table.go` owns the shared spelling and placement. `vocabulary.json` is its
generated reference. The package embeds it so vendor copies carry the same table. Run `go run ./cmd/gentoolvocab --check` from the
`sdlc-contract` directory to check that reference. The package uses the standard
library and can be built outside the weft workspace.

| Surface | Canonical fields |
|---|---|
| Releases list | `all_statuses` controls archived inclusion when the caller omits a status. |
| Design writes | The six named sections in `DesignSections`. The hosted provider writes document sections through create and store. Its update action handles status. |
| Task create | `name`, `assigned_agent`. |
| Task update | `update_fields.name`, `update_fields.assigned_agent`. weft-local also accepts these spellings at the top level and its CLI routes the flags into the nested object. |
| Task get and list | The task record contains `name` and exposes `assigned_agent` when assigned. Response envelopes follow each provider's existing contract. |

The task read migration preserves the hosted `name` field. Clients of weft-local
get and list switch from `title` to `name` and from `assigned_to` to
`assigned_agent`. This is a prepublication cutover with no dual-key period.
The SQLite, interchange and storage-component protocols keep their own fields.
A read probe should use a claimed fixture to account for optional claim
metadata and should compare the entity record as well as its envelope.

## Update policy

Both providers support `status` in batch updates through their audited
lifecycle services. The weft-local schema and comments previously omitted it
and described a refusal. The local service already admitted legal transitions,
recorded a status-history entry, and refused conflicts with `needs_design`.
The local schema now reflects that policy.

The hosted provider accepts `design_cleared_by` and `design_cleared_reason`
inside `update_fields`. weft-local accepts the pair at the top level and
passes it to its audited design-clear command. The hosted provider applies
`due_date` through its task storage. weft-local supplies WSJF scoring instead.
The exact differences and reasons are part of the generated reference.

## Provider verification

Call `CheckSchemas` with the production schema directory or its embedded
filesystem. Derive single and batch key inventories from the provider's
registrations or generator inputs and run `CheckUpdateFields` against them.
Check the generated schema's corresponding key sets using
`UpdateFieldsFromSchema`. For cross-provider verification, pass both
independently derived inventories to `CompareUpdateFields`.

Feed unmodified provider get and list results to `ObserveTaskReads` with
the expected task ID, name and active claimant. It verifies the caller's
`name` readback, claim fields and the selected row. `CompareTaskReads`
compares the observed record and envelope keys across providers. Record any
new deliberate difference with a reason. Optional fields require fixtures
with values when the check needs to distinguish omission from absence.

Providers can opt into host validation with `x-weft-argument-paths`. Its
per-action list contains consumed property paths, including deliberate
decode-only and injected inputs. A leaf permits its entire value. A dotted
path permits the named child of an object. The host checks literal keys before
transport, including keys supplied through raw JSON flags and MCP.
