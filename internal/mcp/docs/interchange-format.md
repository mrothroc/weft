# Interchange Format

weft's open, versioned data-interchange format is a single JSON file that
carries a complete work graph between stores. Any weft store can dump itself to
this file (`weft export`) and load it back (`weft import`). It is the "you own
your data" artifact: plain JSON, fully specified, and stable, so any storage
provider that vendors it reads and writes the same file.

The format is defined by `pkg/syncinterchange/format.go` (envelope + structs)
and remapped on import by `pkg/syncinterchange/remap.go`. The committed,
field-for-field source-of-truth spec is `docs/architecture/interchange-format.md`.

## Commands

```bash
weft export --output <file>   # active store -> portable interchange file
weft import --file <file>     # interchange file -> active store (fresh IDs)
```

Both are domain-neutral, proxy-routed host commands. The host holds no SDLC
types; it routes to whichever storage plugin is active, and the file is the only
intermediary between two stores.

## Version

```
weft.interchange/v1
```

The top-level `version` field is required; an unknown version is rejected. The
format evolves **additively**: adding a new entity slice to the envelope or a new
`omitempty` field does not bump the version (older readers ignore unknown keys,
and absent fields decode to their zero value). Only a breaking change — renaming
or removing a field, changing a type, or changing reference semantics — bumps the
version.

## Envelope

A single top-level object with a `version` string and one `omitempty` slice per
collection. It covers 10 entity types — `project`, `release`, `epic`, `journey`,
`task`, `design`, `decision`, `knowledge` (relationship), `work_log`,
`escalation` — plus 2 dependency-edge types (`task_dependency`,
`release_dependency`). An empty store exports just
`{"version":"weft.interchange/v1"}`.

## Source IDs and remap-on-import

Every record carries a `source_id` (its ID in the producing store), and records
reference each other by the *parent's* `source_id` (`project_source_id`,
`epic_source_id`, etc.), keyed per entity type. Import **always mints fresh
target IDs** — never reuses producer IDs, never name-matches, never updates in
place — then rewrites every reference from source ID to the new target ID.
Remap fails closed on duplicate source IDs within a type, dangling references,
and unknown polymorphic knowledge endpoint types.

## Moving data between stores

Export from the active store, make another store active, and import there:
`weft export --output <file>` then, in the target project, `weft import --file
<file>`. Stores share the format but not necessarily their write surfaces: a
record a store cannot persist is reported in the import result's `unsupported`
set, never dropped silently (`imported + unsupported == total exported`). The
full how-to is in `docs/migrate-and-escape.md`. Which store is active is decided
by plugin source precedence (project > user/installed > embedded > bundled), not
a deployment mode.
