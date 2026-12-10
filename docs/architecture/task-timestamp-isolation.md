# Task timestamp isolation

Operator decision, 2026-09-16: isolate corrupt task rows and return readable
rows, with an explicit diagnostic. Fail-fast leaves the entire listing unusable;
read-time coercion silently violates the [timestamp lexical ordering
contract](timestamp-encoding.md). Isolation neither updates nor repairs storage.
This document records the requested decision and its implementation rationale.

The list path (`scanTaskList` through `scanTask`) requires the exact spelling
produced by `core/timefmt.Format`:
UTC RFC3339 with nine fractional digits, `YYYY-MM-DDTHH:MM:SS.000000000Z`.
The shared `timefmt.Parse` remains tolerant for migrations and import envelopes.
Score timestamps use the same storage encoding. Only task list reads receive this stricter check, after the existing
normalization migration. Offset timestamps and trimmed fractions are isolated,
not silently normalized. Nullable `claimed_at`, `completed_at`, and `wsjf_scored_at` still accept
SQL NULL. Each isolated task reports its first invalid timestamp; repair and
re-list to discover additional bad cells in the same row.

## Response contract

`tasks list --all-projects --json` supplies the JSON contract below (the CLI defaults to a
human-readable table). Both forms succeed with exit 0 when only timestamp corruption is present.
The existing `items` array and `pagination` object retain their types and meaning.
The following sibling fields are additive, never wrappers around `items`:

```json
{
  "items": [],
  "pagination": {"limit": 50, "offset": 0, "count": 0, "has_more": false},
  "isolated_count": 1,
  "isolated_tasks": [{
    "task_id": "example-task",
    "column": "updated_at",
    "value": "2026-09-16 18:03:54",
    "expected_format": "RFC3339 with 9 fractional digits in UTC (YYYY-MM-DDTHH:MM:SS.000000000Z)"
  }],
  "recovery": "docs/architecture/task-timestamp-isolation.md#recovery"
}
```

Healthy listings always include `isolated_count: 0` and `isolated_tasks: []`.
`recovery` is present when isolation is nonzero. Existing consumers decoding
only `items` and `pagination` continue to work, including partial listings;
`TestTaskIsolationWireCompatibility` proves this for both handler and CLI JSON.
Consumers must inspect `isolated_count` before treating results as complete.

The query scans all matching rows, reports all isolated IDs on every page, and
applies limit/offset to **readable rows**. `pagination.count` counts returned
readable items, and `has_more` uses a readable lookahead row. Therefore neither
a corrupt first row nor an all-corrupt page can hide later readable results.
Diagnostics cover the filtered query, not just the returned page or other
filters. This costs a full filtered scan on each page; only the requested
readable page and the isolation diagnostics are retained in memory.

The raw plugin response also carries the existing neutral `_weft_cli` control
field when isolation is nonzero. Its `stdout` contains the above JSON without
that control field, its `stderr` contains the isolated count and each named
error/recovery reference, and `exit_code` is 0. The CLI prints those streams;
the MCP host returns the JSON and warning as separate text content blocks.
This avoids the host's debug-only capture of subprocess stderr. No core
pagination or CLI wiring changes are required. For genuinely unparseable timestamps,
`tasks get` returns an INTERNAL error preserving task ID, column, value, expected
format and recovery reference.

## Recovery

No timestamp repair action exists in the task CLI. Use this targeted, offline
SQLite recipe. Stop all processes using this store, including daemon/MCP
sessions, before copying or repairing it. Substitute the database path, task
ID, reported value/column and **a verified original timestamp** from a trusted
backup or audit source. Never infer a timezone or invent lost precision. If no
trusted value exists, retain the isolated row and investigate its provenance.

```sh
# All connections must be stopped; checkpoint any outstanding WAL first.
sqlite3 .weft/sdlc.db 'PRAGMA wal_checkpoint(TRUNCATE);'
cp .weft/sdlc.db .weft/sdlc.db.before-timestamp-repair

# Example: replace literals with the reported ID/value and verified original.
# Use only created_at, updated_at, claimed_at, completed_at or wsjf_scored_at as the column.
sqlite3 .weft/sdlc.db <<'SQL'
BEGIN IMMEDIATE;
UPDATE tasks
SET updated_at = '2026-09-16T18:02:35.979664000Z'
WHERE id = 'REPORTED_TASK_ID'
  AND updated_at = '2026-09-16 18:03:54';
SELECT changes();
COMMIT;
SQL
# Expect changes() = 1. Zero means the ID/value did not match: investigate.
weft --db .weft/sdlc.db tasks list --all-projects --json
# Confirm isolated_count is zero for this filter (or repeat for remaining rows).
```

Use `cp` for backups and restores; keep the corrupt copy for investigation.
Do not use `datetime('now')` or `strftime` to manufacture a replacement. The
fixed-width representation is required even if the original instant is known
only to whole seconds. The guarded UPDATE prevents overwriting a cell whose
value has changed since diagnosis. The CLI fixture evidence below verifies this
recipe with a known original value, as well as a separate cp restoration arm.

## Coverage and limits

- All five timestamps read by `scanTask` are covered: `created_at`, `updated_at`,
  `claimed_at`, `completed_at`, and `wsjf_scored_at`. The first bad cell yields a typed
  `TimestampParseError`; `ListTasks` returns readable rows plus a typed
  `TaskIsolationError`. The service remains a passthrough. The entity adapter
  preserves partial records **and** the error; the task list handler explicitly
  converts the error to the additive report.
- The four non-list paths (single-task fetch, release-batch reads, reclaimable
  claimed-task reads, and OCC-update RETURNING) use `scanTaskTolerant`. They
  accept every value parseable by `time.Parse(time.RFC3339Nano, ...)`, returning
  the parsed instant without writing a canonical spelling back to storage.
  Only genuinely unparseable values remain fail-fast, with the same detailed
  `TimestampParseError`. Other tables and timestamp helpers are unchanged;
  this is not a generic store isolation or repair mechanism.
- Non-timestamp scan failures, query failures and iteration failures remain
  fatal. Filters evaluated by SQLite before scanning can exclude corrupt rows;
  isolation does not certify filtered-out data. Nullable fields are not repaired.
- Existing internal callers checking a non-nil error remain fail-closed.
  Release-completion guidance is suppressed on partial task lists. No exhaustive
  audit of all internal/external callers is claimed: consumers ignoring errors
  or the new isolation metadata can still mistake partial results for complete
  results. Successful exit status alone does not establish completeness.
- Fixed-width writes are unchanged. The sort regression seeds canonical `.100`
  and `.120` instants plus a trimmed `.1Z` row: the trimmed value is excluded
  and named, canonical rows retain correct ordering across pages, and reads
  never rewrite the bad value. Isolation cannot make SQLite's raw comparison
  of malformed strings correct; it prevents those values entering returned rows.

This asymmetry is intentional: a row with `.1Z` or `+00:00` is readable through
`tasks get` and the other three non-list paths, but isolated from `tasks list`.
The list relies on lexical timestamp ordering: trimmed `.1Z` sorts after
`.12Z` even though its instant is earlier. A single-row read or the other
non-list reads do not need that ordered-list guarantee. Making non-list reads
strict would newly reject previously readable data; making list reads tolerant
would reintroduce the sort-order hazard. Preserve both policies independently.
The OCC update retains its existing write behavior; tolerance adds no repair.

## Verified CLI mutation and recovery transcript

Executed in the task worktree against its `./weft` binary, built with `make build`;
`go version -m ./weft` reports `go1.24.4`, module `wefthq.dev/weft/cmd/weft`.
Other installed plugins were temporarily disabled via project config
so the bundled local plugin owned storage/tools; that temporary config was
removed after the run. `WEFT_API_URL=''` was used for the fixture commands.
An installed storage plugin otherwise takes precedence even with `--db`.

The fixture contains two tasks created through the CLI. With all connections
closed, the backup/mutation/restore commands were:

The commands and transcripts below are historical evidence. To repeat this
whole-store probe with current scoped reads, add `--all-projects` to each task list
invocation.

```sh
sqlite3 .task-fixture/sdlc.db 'PRAGMA wal_checkpoint(TRUNCATE);'
cp .task-fixture/sdlc.db .task-fixture/sdlc.db.before
sqlite3 .task-fixture/sdlc.db "UPDATE tasks SET updated_at='2026-09-16 18:03:54' WHERE id='739bedec088d0fa4';"
./weft --db .task-fixture/sdlc.db tasks list --json
cp .task-fixture/sdlc.db.before .task-fixture/sdlc.db
./weft --db .task-fixture/sdlc.db tasks list --json
```

For recovery verification, the same cell was corrupted again and backed up with
`cp .task-fixture/sdlc.db .task-fixture/sdlc.db.corrupt`, then the SQL below ran.
The transcript projects stdout to IDs and isolation metadata to omit unchanged
task descriptions and fields; exit status and stderr are recorded verbatim.
The default table-output command also passed: the surviving ID was present,
the isolated ID was absent from the table and explicitly reported on stderr.

```text
POSITIVE CONTROL
command: ./weft --db .task-fixture/sdlc.db tasks list --json
exit=0
stdout (projected to task_ids, isolated_count, isolated_tasks):
{"task_ids":["739bedec088d0fa4","06c3fa7829c7450a"],"isolated_count":0,"isolated_tasks":[]}
stderr:
(empty)
MUTATED
command: ./weft --db .task-fixture/sdlc.db tasks list --json
exit=0
stdout (projected to task_ids, isolated_count, isolated_tasks):
{"task_ids":["06c3fa7829c7450a"],"isolated_count":1,"isolated_tasks":[{"task_id":"739bedec088d0fa4","column":"updated_at","value":"2026-09-16 18:03:54","expected_format":"RFC3339 with 9 fractional digits in UTC (YYYY-MM-DDTHH:MM:SS.000000000Z)"}]}
stderr:
1 task(s) isolated
task 739bedec088d0fa4: cannot parse updated_at "2026-09-16 18:03:54" (want RFC3339 with 9 fractional digits in UTC (YYYY-MM-DDTHH:MM:SS.000000000Z)); recovery: docs/architecture/task-timestamp-isolation.md#recovery
RESTORED (cp .task-fixture/sdlc.db.before .task-fixture/sdlc.db)
command: ./weft --db .task-fixture/sdlc.db tasks list --json
exit=0
stdout (projected to task_ids, isolated_count, isolated_tasks):
{"task_ids":["739bedec088d0fa4","06c3fa7829c7450a"],"isolated_count":0,"isolated_tasks":[]}
stderr:
(empty)
RECOVERY SQL:
BEGIN IMMEDIATE; UPDATE tasks SET updated_at='2026-09-17T00:39:01.424962000Z' WHERE id='739bedec088d0fa4' AND updated_at='2026-09-16 18:03:54'; SELECT changes(); COMMIT;
changes=1
RECOVERED (guarded UPDATE using known original timestamp)
command: ./weft --db .task-fixture/sdlc.db tasks list --json
exit=0
stdout (projected to task_ids, isolated_count, isolated_tasks):
{"task_ids":["739bedec088d0fa4","06c3fa7829c7450a"],"isolated_count":0,"isolated_tasks":[]}
stderr:
(empty)
```
