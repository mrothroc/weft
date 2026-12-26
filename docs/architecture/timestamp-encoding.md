# Timestamp encoding

Anything written to a SQLite `TEXT` column that is later compared — `ORDER BY`,
`WHERE ... < ?`, an optimistic-concurrency equality check — must be formatted
with [`core/timefmt`](../../core/timefmt/timefmt.go).

```go
import "wefthq.dev/weft/core/timefmt"

createdAt := timefmt.Format(now)          // fixed width, UTC, 9 fractional digits
resolvedAt := timefmt.FormatNullable(ptr) // nil -> SQL NULL
t, err := timefmt.Parse(stored)           // accepts fixed-width AND legacy values
```

**Never use `time.RFC3339Nano` for such a value.** That is not a style
preference; it produces wrong query results.

## Why

`time.RFC3339Nano` trims trailing fractional zeros and omits the decimal point
entirely for whole seconds, so it emits **variable-width** strings. SQLite
compares `TEXT` lexically, and `'Z'` (0x5A) outranks every digit and `'.'`
(0x2E). Within the same second the byte order therefore disagrees with
chronological order, in two distinct shapes:

```
.1Z    sorts AFTER  .12Z      shorter fraction runs into 'Z'
05Z    sorts AFTER  05.5Z     whole second vs sub-second
```

A row written at `.100s` is returned as if it were later than one written at
`.120s`. The fixed nine-digit width makes byte order equal chronological order
by construction.

## A `rowid` tiebreak is not the remedy — this is the part that fooled everyone

`ORDER BY created_at ASC, rowid ASC` is still correct and still wanted: it
disambiguates rows whose timestamps compare **equal**. It does nothing for this
defect, because the two values are **distinct** and simply sort backwards — the
tiebreak is never consulted.

The cautionary case is `internal/daemon/escalation/store.go`. It was listed in
maintainer notes as a site "still lacking a tiebreak", was given one, and was
marked fixed — and stayed broken the whole time, because the remedy never
matched the defect. Applying a remedy and ticking the box is not the same as
asking whether it is the right remedy.

`tools/lint-order-by-tiebreak` checks for the **tiebreak only**. Read its
command header: it states plainly that it cannot detect lexical mis-ordering.
It is not a guard against this.

## The write-time guard (`tools/lint-timefmt`)

The ongoing correctness mechanism is that every timestamp write to a compared
column goes through `core/timefmt.Format`. In the `weft-local` SQLite store this
is the `formatTime` helper; the host quest and escalation stores call
`timefmt.Format` directly. `tools/lint-timefmt`, wired into `make check`,
enforces that invariant at build time.

The guard flags every `X.Format(time.RFC3339Nano)`,
`X.Format(time.RFC3339)`, and `X.Format("<non-canonical raw layout>")`.
`time.RFC3339` is included because its whole-second value has the same dangerous
shape: `05Z` sorts after `05.5Z` in one column. Any RFC3339 value that could
reach a compared column is therefore a candidate that must be justified. The
guard deliberately does not flag `time.Parse` — the read path, where
`timefmt.Parse` uses `RFC3339Nano` on purpose — or `timefmt.Format`. A genuine
wire, token, environment, display, DTO, or payload encoding that is parsed back
or never compared lexically carries an inline
`// timefmt-format-allow: <reason>` waiver; the reason is required.

There are currently 24 waived calls. They cover the heartbeat ping payload,
review-session environment variable, plugin-adapter OCC tokens (`json_helpers`
and `storage_adapter`), entityservice OCC/version token and `Record.Data`
payload, `gate_checkpoints` second-precision columns, provenance/session report
DTOs, MCP/CLI human-readable output, daemon-component wire parameters, quest
event payload, stale-binary status, and the escalation-notification DTO. Each
has been traced to a wire, display, notification, DTO, payload, or deliberately
second-precision storage path; none reaches a lexically ordered SQLite column.

## Wire encodings are a different thing, and are fine

`time.RFC3339Nano` is correct wherever a timestamp is serialized and parsed
back rather than lexically compared. These are deliberately unchanged:

| Site | Why it is safe |
|---|---|
| `core/plugin/transport` heartbeat/ping | parsed back to `time.Time`; never SQL-ordered |
| plugin-adapter OCC tokens, entityservice version tokens | round-tripped through `Parse`; the SQL comparison binds `timefmt.Format(expected)` |
| daemon scheduler protocol, interchange envelopes | JSON payloads, not columns |
| `weft-local` review-session env var | not a column |

So a `grep` for `RFC3339Nano` names candidates; it does not identify defects.
**Read the write path.** A wrong blast-radius estimate has already been made
from a raw grep in this repo — it claimed 19 affected files in the weft-local
SQLite store, where the real number was zero, because those files *parse* with
`RFC3339Nano` for back-compatibility and write through `formatTime`.

## Historical rows

A write-path fix alone leaves every pre-existing row ragged, and a mixed table
still inverts at the old/new boundary. Each affected store therefore carries an
in-place normalization migration that re-parses and re-formats existing values:

| Store | Gate |
|---|---|
| `plugins/weft-local` SDLC store | schema `v40 -> v41` (`migrateV40ToV41`) |
| `internal/quest` (`.weft/quest.db`) | schema `v1 -> v2`, `_quest_meta.schema_version` |
| `internal/daemon/escalation` (`.weft/daemon.db`) | store-owned normalization marker (see `internal/daemon/escalation/physical_tables.go`) |

The rewrite is **lossless and same-instant** — `.1Z` and `.100000000Z` parse to
the identical `time.Time`, so only the spelling changes. All three are
idempotent: a second pass changes zero rows.

These one-time, gated normalization migrations are **historical-row cleanup**
for values written by older code; they are not the ongoing correctness
mechanism. New rows stay canonical because every write goes through
`timefmt.Format`, enforced by `tools/lint-timefmt` above.

`timefmt.Parse` uses `time.RFC3339Nano` on purpose, so it reads both the
canonical form and legacy values. Do not "tighten" it to the fixed layout —
that would break pre-migration rows and import envelopes.

### Known limitation

The migrations are one-time and gated. A process running **pre-upgrade** code
concurrently with the migration can write ragged rows after the gate flips,
which the gate then skips permanently. This is accepted at parity with the
already-shipped `v40 -> v41` pattern: the window is a transient local-database
upgrade, and a stale value causes a false optimistic-concurrency conflict, which
is a safe failure the caller retries. Write-time canonical enforcement in code
is now enforced by `tools/lint-timefmt`; the only remaining transient race is
the runtime migration window described here, which stays accepted at parity
with `v40 -> v41`.

## Ad hoc run step timings

Ad hoc run inspection orders per-step records — external-effect precheck and
postcheck, process drain, and each gate evaluation — by their `started_at` and
`finished_at` values. Those operation payloads format both timestamps with
`timefmt.Format` so lexical order matches execution order, and the inspect
reader parses them with `timefmt.Parse`.

## Adding a new store or column

1. Format every timestamp write through `timefmt.Format` / `FormatNullable`.
2. Parse with `timefmt.Parse`.
3. Keep the `rowid` tiebreak on timestamp `ORDER BY` — it is still needed for
   genuine ties.
4. If the table can already contain rows written by older code, add a gated,
   idempotent normalization migration.
5. Test a **mixed-format** table: seed legacy ragged rows *and* canonical rows in
   an order where lexical and chronological disagree, then assert the read comes
   back chronological. A test over uniformly-formatted rows proves nothing —
   it is the boundary that breaks.

## Corrupt task rows after migration

Persisted task-row reads require canonical fixed-width UTC timestamps and isolate
malformed rows during `tasks list`. This task-specific check does not change the
shared legacy/import parser. See [task timestamp isolation](task-timestamp-isolation.md)
for the additive response contract, operator decision, recovery command and limits.
