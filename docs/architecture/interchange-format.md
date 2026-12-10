# Interchange Format (`weft.interchange/v1`)

The committed source-of-truth specification for weft's **open, versioned data
interchange format** — a single JSON file that carries a complete weft work
graph between stores. This is the **"you own your data"** artifact: any weft
store can dump itself to this file, and any weft store can load it back. The
format is plain JSON, fully specified here, and stable.

The format is defined by [`pkg/syncinterchange/format.go`](../../pkg/syncinterchange/format.go)
and remapped on import by [`pkg/syncinterchange/remap.go`](../../pkg/syncinterchange/remap.go).
**This document and that package are kept in lockstep; the package is
authoritative and this spec must match it field-for-field.**

The format is **domain-neutral and OSS-bound**: it lives in `pkg/`, holds no
storage opinion, and can be vendored unchanged by an installed storage plugin so
both stores serialize/deserialize through identical structs and cannot drift.

For the user-facing workflows that move data through this file between stores, see
[migrate-and-escape.md](../migrate-and-escape.md).

## What produces and consumes the file

| Direction | Command | Handler |
|-----------|---------|---------|
| Store → file | `weft export --output <file>` | local: [`plugins/weft-local/handlers_interchange.go`](../../plugins/weft-local/handlers_interchange.go) `handleExportInterchange`; an installed storage plugin supplies its own export handler |
| File → store | `weft import --file <file>` | local: `handleImportInterchange`; an installed storage plugin supplies its own import handler |

`weft export` / `weft import` are **domain-neutral, proxy-routed host
commands**. The host holds zero SDLC types: it routes the request to whichever
storage plugin is active, and the interchange file is the only intermediary
between the two stores.

## Version

```go
const Version = "weft.interchange/v1"
```

- The top-level `version` field is **required**. An envelope with an empty
  version is rejected (`missing interchange version`); an envelope whose version
  is not `weft.interchange/v1` is rejected with
  [`ErrUnsupportedVersion`](../../pkg/syncinterchange/format.go).
- **Additive-evolution rule.** Adding a new entity slice to the envelope or a
  new `omitempty` field to an existing record does **not** bump the version. A
  consumer of an older binary simply ignores envelope keys it does not
  recognize, and an `omitempty` field absent from an older producer decodes to
  its zero value. The version is bumped only on a **breaking** change (renaming
  or removing a field, changing a field's type, or changing reference
  semantics). This is why the package comment calls out that "additive entity
  slices extend the envelope without a version bump."

## Envelope

The top-level payload is a single
[`Envelope`](../../pkg/syncinterchange/format.go) object. Every entity collection
is an `omitempty` slice, so an empty store exports `{"version":"weft.interchange/v1"}`
and a partial graph omits the slices it has no records for.

```jsonc
{
  "version": "weft.interchange/v1",
  "projects":             [ /* Project */ ],
  "releases":             [ /* Release */ ],
  "epics":                [ /* Epic */ ],
  "journeys":             [ /* Journey */ ],
  "tasks":                [ /* Task */ ],
  "designs":              [ /* Design */ ],
  "decisions":            [ /* Decision */ ],
  "knowledge":            [ /* KnowledgeRelationship */ ],
  "work_logs":            [ /* WorkLog */ ],
  "escalations":          [ /* Escalation */ ],
  "task_dependencies":    [ /* TaskDependency */ ],
  "release_dependencies": [ /* ReleaseDependency */ ]
}
```

The envelope covers **10 entity types** plus **2 dependency-edge types**:
`project`, `release`, `epic`, `journey`, `task`, `design`, `decision`,
`knowledge` (relationship), `work_log`, `escalation`; and the
`task_dependency` / `release_dependency` edges.

The file is written as stable, two-space-indented JSON
([`Marshal`](../../pkg/syncinterchange/format.go) calls `json.MarshalIndent`).

## The source-ID reference scheme

Every record carries a **`source_id`**: the record's ID **in the store that
produced the file**. Records never reference each other by their own native ID —
they reference each other by the *parent's* `source_id` (e.g. a release carries
`project_source_id`, a task carries `project_source_id` / `epic_source_id` /
`journey_source_id` / `release_source_id`). The two dependency-edge types also
carry their own `source_id` (so the edge itself can be remapped) plus the
`source_id`s of the two endpoints they connect.

`source_id`s are **opaque per-type strings**. The format does not assume a
source ID is unique across entity types; reference resolution always keys by
`(entity type, source id)`.

### Remap-on-import (fresh target IDs)

Import **always mints fresh target IDs** — it never reuses the producer's IDs
and never tries to match by name. [`Remap`](../../pkg/syncinterchange/remap.go)
walks the envelope in dependency order (projects → releases → epics → journeys →
tasks → designs → decisions → work logs → escalations → dependency edges →
knowledge), mints a fresh target ID per record via a caller-supplied `MintFunc`,
then rewrites every `*_source_id` reference from the old source ID to the new
target ID.

Remap enforces three invariants, each surfaced as a typed error:

| Error | Meaning |
|-------|---------|
| [`ErrDuplicateSourceID`](../../pkg/syncinterchange/remap.go) | the same `source_id` appears twice within one entity type |
| [`ErrDanglingRef`](../../pkg/syncinterchange/remap.go) | a non-empty reference points at a `source_id` that no record in the file defines |
| [`ErrUnknownEntityType`](../../pkg/syncinterchange/remap.go) | a polymorphic knowledge endpoint names a `from_type` / `to_type` that is not a portable entity type |

`SourceMaps` returns both a per-type map (`ByType`, authoritative for reference
rewriting) and a flat convenience map (`Flat`, a single `source_id → target_id`
view, unambiguous only when source IDs are globally unique across types — which
holds for weft-local IDs by collision improbability, not by any time ordering;
see [ID Generation](../architecture.md#id-generation)). **Reference rewriting always
resolves through `ByType`, never `Flat`**, so a theoretical cross-type source-ID
collision cannot corrupt the imported graph.

The `weft import` result reports the flat `source_to_target` map and an
`imported` count so callers can correlate every original record with its new ID.

## Entity reference

Field tables below are exact transcriptions of the Go structs in
[`format.go`](../../pkg/syncinterchange/format.go). JSON keys with `,omitempty`
are emitted only when non-zero. `source_id` is always present and never empty.
Timestamps are RFC 3339 (`*time.Time` → `null`/absent when nil).

### `project` — `Project`

| JSON key | Go type | Notes |
|----------|---------|-------|
| `source_id` | string | required |
| `name` | string | required |
| `description` | string | omitempty |
| `status` | string | omitempty |
| `priority` | string | omitempty |
| `process_name` | string | omitempty |

### `release` — `Release`

| JSON key | Go type | Notes |
|----------|---------|-------|
| `source_id` | string | required |
| `project_source_id` | string | reference → `project.source_id` |
| `name` | string | required |
| `description` | string | omitempty |
| `status` | string | omitempty |
| `labels` | []string | omitempty |
| `reviewed_at` | *time.Time | omitempty |
| `source_sha` | string | omitempty |

### `epic` — `Epic`

| JSON key | Go type | Notes |
|----------|---------|-------|
| `source_id` | string | required |
| `project_source_id` | string | reference → `project.source_id` |
| `name` | string | required |
| `description` | string | omitempty |
| `status` | string | omitempty |
| `priority` | int | omitempty |
| `due_date` | *time.Time | omitempty |
| `acceptance_criteria` | string | omitempty |

### `journey` — `Journey`

| JSON key | Go type | Notes |
|----------|---------|-------|
| `source_id` | string | required |
| `epic_source_id` | string | omitempty; optional reference → `epic.source_id` |
| `name` | string | required |
| `description` | string | omitempty |
| `status` | string | omitempty |
| `priority` | int | omitempty |
| `due_date` | *time.Time | omitempty |

### `task` — `Task`

| JSON key | Go type | Notes |
|----------|---------|-------|
| `source_id` | string | required |
| `project_source_id` | string | reference → `project.source_id` |
| `epic_source_id` | string | omitempty; optional reference → `epic.source_id` |
| `journey_source_id` | string | omitempty; optional reference → `journey.source_id` |
| `release_source_id` | string | omitempty; optional reference → `release.source_id` |
| `title` | string | required |
| `description` | string | omitempty |
| `acceptance_criteria` | string | omitempty |
| `status` | string | omitempty |
| `priority` | string | omitempty |
| `assigned_to` | string | omitempty |
| `estimated_hours` | float64 | omitempty |
| `wsjf_user_value` | int | optional scorecard factor, 1–10 |
| `wsjf_time_criticality` | int | optional scorecard factor, 1–10 |
| `wsjf_risk_reduction` | int | optional scorecard factor, 1–10 |
| `wsjf_job_size` | int | optional scorecard factor, 1–10 |
| `wsjf_scored_by` | string | original scoring actor |
| `wsjf_scored_at` | time.Time | original scoring instant |
| `completed_at` | *time.Time | omitempty |

The six WSJF fields travel together when a task is scored. Readers derive the score from these factors.

> Task `ClaimedBy`, `ClaimedAt`, and `LockedBy` are **intentionally excluded** —
> they are non-portable runtime lease and lock state. Durable `status` and
> `completed_at` are retained. (See the package doc in `format.go`.)

### `design` — `Design`

| JSON key | Go type | Notes |
|----------|---------|-------|
| `source_id` | string | required |
| `task_source_id` | string | reference → `task.source_id` |
| `content` | string | omitempty |
| `status` | string | omitempty |
| `reviewed_at` | *time.Time | omitempty |

### `decision` — `Decision`

| JSON key | Go type | Notes |
|----------|---------|-------|
| `source_id` | string | required |
| `project_source_id` | string | reference → `project.source_id` |
| `title` | string | required |
| `description` | string | omitempty |
| `decision_type` | string | omitempty |
| `status` | string | omitempty |
| `superseded_by` | string | omitempty; optional reference → `decision.source_id` |
| `rationale` | string | omitempty |
| `alternatives` | []string | omitempty |
| `decided_by` | string | omitempty |
| `impact_level` | string | omitempty |
| `confidence` | float64 | omitempty |

### `work_log` — `WorkLog`

| JSON key | Go type | Notes |
|----------|---------|-------|
| `source_id` | string | required |
| `task_source_id` | string | omitempty; optional reference → `task.source_id` |
| `agent_name` | string | omitempty |
| `event_type` | string | omitempty |
| `summary` | string | omitempty |
| `created_at` | time.Time | required (non-pointer; always emitted) |

### `escalation` — `Escalation`

| JSON key | Go type | Notes |
|----------|---------|-------|
| `source_id` | string | required |
| `task_source_id` | string | reference → `task.source_id` |
| `question` | string | omitempty |
| `options` | []string | omitempty |
| `metadata` | map[string]string | omitempty |
| `resolved_at` | *time.Time | omitempty |
| `answer` | string | omitempty |
| `executor_name` | string | omitempty |
| `context_summary` | string | omitempty |
| `created_at` | time.Time | required (non-pointer; always emitted) |

Import requires an escalation capability; a configured local project root supplies it even before `.weft/daemon.db` exists. A validated import carrying escalations may create that database. An import without escalations, an invalid envelope, and export of an absent store create no daemon artifacts. Existing-store export includes pending and resolved escalations linked to the exported tasks.

### `knowledge` — `KnowledgeRelationship`

A **polymorphic** edge between any two portable entities.

| JSON key | Go type | Notes |
|----------|---------|-------|
| `source_id` | string | required (the relationship's own id) |
| `from_source_id` | string | reference → `<from_type>.source_id` |
| `from_type` | EntityType | one of the 10 entity types (see below) |
| `to_source_id` | string | reference → `<to_type>.source_id` |
| `to_type` | EntityType | one of the 10 entity types |
| `relation_type` | string | omitempty |
| `description` | string | omitempty |

`from_type` / `to_type` must be a value for which
[`ValidEntityType`](../../pkg/syncinterchange/format.go) returns true: `project`,
`release`, `epic`, `journey`, `task`, `design`, `decision`, `knowledge`,
`work_log`, `escalation`. The two dependency-edge kinds are **not** valid
relationship endpoints (they are structural edges, never the target of a
semantic relationship).

### `task_dependency` — `TaskDependency`

| JSON key | Go type | Notes |
|----------|---------|-------|
| `source_id` | string | required (the edge's own id) |
| `task_source_id` | string | reference → `task.source_id` |
| `depends_on_task_source_id` | string | reference → `task.source_id` |

### `release_dependency` — `ReleaseDependency`

| JSON key | Go type | Notes |
|----------|---------|-------|
| `source_id` | string | required (the edge's own id) |
| `release_source_id` | string | reference → `release.source_id` |
| `depends_on_release_source_id` | string | reference → `release.source_id` |

## Out of scope (intentionally not in the format)

The package doc enumerates the records the v1 format **does not** carry, by
design — they are runtime/derived state, not portable durable data:

- Task `claimed_by` / `claimed_at` / `locked_by` (runtime lease + lock state).
- `task_progress`, `task_status_log`, `review_results`, `quests`/`strands`, and
  `work_sessions`.

`completed_at` (task) and the durable `status` of each record *are* retained.

## Cross-store divergences

The format is identical on both sides, but the two stores do not have identical
write surfaces. A store that cannot persist a record kind it receives reports it
in the import result's **`unsupported` set** rather than dropping it silently —
import accounting holds `imported + unsupported == total`. Which record kinds a store
may report as unsupported is documented for operators in [migrate-and-escape.md](../migrate-and-escape.md#what-survives-a-move).
weft-local reports `unsupported.escalations` only when neither a project root nor
an explicit escalation store is configured. Physical database absence at a
configured root does not mean the capability is unsupported.

An identical import normally returns a successful no-op. If an earlier import
omitted escalations because no capability was configured, replay after enabling
it refuses with `FAILED_PRECONDITION`, `manual_repair_required`, and the missing
escalation source IDs. Reconcile the earlier import before retrying; replay does
not backfill rows or duplicate the main graph. Fully mapped replays remain valid.

The main and escalation databases use separate transactions. A processing failure
rolls both back; a failure committing the escalation transaction after the main
commit reports partial persistence and manual repair. This is not a distributed
atomic commit. An explicit failed import may leave an empty database and schema.
Escalation portability uses the operator's configured project root, even when
`--db` points elsewhere or a worker leases work in another directory.
