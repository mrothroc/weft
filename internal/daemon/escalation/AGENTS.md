# internal/daemon/escalation — orientation

Core-owned escalation store in `.weft/daemon.db`. Core owns this database
outright — it is **not** routed to the storage plugin. One SQLite DB per bounded
context; see the ownership matrix in the root [`AGENTS.md`](../../../AGENTS.md).

The core-owned `.weft/daemon.db` escalation inbox survives and is exposed through `worker escalations`. The MCP `daemon action=list_escalations` compatibility read stays callable pending remote same-record parity. The bundled `tasks list_escalations` is an optional convenience view over the same local inbox.

## ⚠️ Read this before touching timestamps here

This package is the cautionary example for the whole timestamp-ordering class,
and the lesson is about **remedies, not sites**.

`store.go` was listed in maintainer notes as a site "still lacking a `rowid`
tiebreak". It was given one. It was marked fixed. **It stayed broken**, because
a tiebreak only disambiguates timestamps that compare *equal*, and the actual
defect was that distinct `time.RFC3339Nano` values sort backwards (variable
width; `'Z'` outranks digits and `'.'`). The tiebreak was never consulted.

Applying a remedy and ticking the box is not the same as asking whether it is
the right remedy.

Writes now go through `core/timefmt.Format`. Both reads
(`ListPendingEscalationsLimited` and `ListAllEscalationsLimited` in `store.go`) keep `ORDER BY created_at ASC, rowid ASC` — still
correct, still wanted for genuine ties.

Full rule: **[docs/architecture/timestamp-encoding.md](../../../docs/architecture/timestamp-encoding.md)**

## The normalization migration

Historical rows written before the fix are re-spelled in place by
`normalizeTimestamps`, gated on a `_decision_inbox_meta` marker. The rewrite is
**lossless and same-instant** (`.1Z` and `.100000000Z` are the same instant) and
**idempotent** — a second pass changes zero rows, which
`timestamp_migration_test.go` asserts via `total_changes()`.

Two constraints if you extend it:

- **Every table in `daemon.db` must be explicitly owned** or
  `tools/lint-table-ownership` fails. `_decision_inbox_meta` is registered there;
  a new gate/meta table needs the same entry.
- The mixed-format test is the load-bearing one. Seed legacy ragged rows **and**
  canonical rows in an order where lexical and chronological disagree. A test
  over uniformly-formatted rows proves nothing — the boundary is what breaks.

### Older writers

The initial owner migration renames the historical tables to `decision_inbox`
and `_decision_inbox_meta` without copying rows. The original names remain
diagnostic-only views whose row reads (including bare counts and historical
column reads) raise an explicit upgrade error. They have no write handlers;
original index names are removed. Version-1 replay repairs the exact previous
constant-row diagnostic shape and refuses incompatible objects. An older
initializer cannot recreate tables alongside the migrated history; its index
creation fails on the view. Already-open old writers fail after schema reprepare.
The historical timestamp limitation still applies before this migration commits.

The operator will hand-migrate any remaining pre-v0.10.0 escalation databases,
so automated migration for those installations is no longer planned.
Owner maintenance must still prove process quiescence, including retained read transactions and
unproven drains; these guards are not process-drain evidence.

## Concurrent initialization

Worker creation and existing-only readers share `NewStore`. File existence does
not mean initialization has finished. Install `busy_timeout` before lock-taking
work, and retry the autocommit WAL switch on typed SQLite BUSY errors within its
bounded context: SQLite may bypass the busy handler during a lock upgrade.
Normalization uses `BEGIN IMMEDIATE` on one pinned connection before reading its
marker, so another opener's commit cannot invalidate a deferred read snapshot.
Do not change this to a deferred transaction or a process-local mutex. The
one-creator/many-readers regression also asserts the writer's escalation survives.

## `worktree_path` is for inspection, not re-entry (PR #1142)

Every terminal escalation (gate rejection, budget exhaustion, unavailable,
state handler) now preserves the workspace, so the recorded `worktree_path`
EXISTS after the escalation — but local resume (`daemon redispatch`) always
provisions a FRESH workspace and never re-enters the recorded one; after the
resumed run escalates, both directories exist (pinned by
`test/e2e/runtime/af_resume_workspace_test.go`). Rows carry
`unavailability_class` in `metadata_json` beside `unavailable_reason` (ADR 0011).
An MCP session that started before `.weft/daemon.db` existed still redispatches
(`lazy_store.go` re-asks existence at use time); the escalation pause
terminalizes the queue row in the same transaction; and the resumed run's gate
evaluations are attributed through redispatch-claim adoption
(`plugins/weft-local/pluginserver/AGENTS.md`).

## Owner migration maintenance

`owner_migration.go` versions only this component's schema through
`_decision_inbox_meta.schema_version`; the original unversioned layout is version
zero. Ordinary openers check ownership before initialization and again under
`BEGIN IMMEDIATE`. Maintenance blocks already-open ordinary readers and writers;
`OpenMigrationOwner` is existing-only and exposes scoped metadata sessions, never
an editable Store. Sessions fence every operation and replay by the immutable
plan and current maintenance epoch. They cannot activate or retire ownership.

Pre-versioning binaries have no schema-version refusal; the renamed namespace
and old-name views provide structural refusal instead. Normal opening migrates
both unversioned history and the original unshipped owner layout, keeping the
initial owner version. Administrative opening verifies the new namespace without
repair. No other daemon component's tables or versions are migrated here.
Production ownership still uses the legacy path.

## See also

- [`internal/quest/AGENTS.md`](../../quest/AGENTS.md) — the sibling core-owned store, same class
- [`core/AGENTS.md`](../../../core/AGENTS.md) — `timefmt` and the module boundary
