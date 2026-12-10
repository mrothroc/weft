# internal/quest — orientation

Core-owned quest store (`.weft/quest.db`). Quest is a **core capability with
plugin sinks** — core owns this store outright; it is not routed to the storage
plugin. See the ownership matrix in the root [`AGENTS.md`](../../AGENTS.md).

## ⚠️ Timestamp ordering: the WIDTH matters, not just the tiebreak

`created_at` is written via [`core/timefmt`](../../core/timefmt/timefmt.go) as a
**fixed-width** UTC RFC 3339 nanosecond string, so byte order equals
chronological order. `ORDER BY created_at ASC, rowid ASC` is correct **given
that writer**; the tiebreak now only disambiguates exact-equal timestamps (`id`
comes from `rand.Text()` — random, so useless as a secondary sort).

> A raw `time.RFC3339Nano` write produces ragged fractions that mis-sort
> **DISTINCT** values, and **no tiebreak can fix that** — a tiebreak only fires
> on equal keys. Always write through `timefmt.Format`.

Why, the two inversion shapes, the wire-vs-column distinction, and the
migration/idempotency contract:
**[docs/architecture/timestamp-encoding.md](../../docs/architecture/timestamp-encoding.md)**

**The history is the lesson.** This class was "fixed" repeatedly by adding
tiebreaks — `status_log.go`, `knowledge.go`, the SDLC v40→v41 work, the quest
journal read. A tiebreak was the right remedy for *ties* and the wrong remedy
for *mis-sorted distinct values*, and nothing distinguished the two cases. See
[`internal/daemon/escalation/AGENTS.md`](../daemon/escalation/AGENTS.md) for the
site that was listed, fixed, ticked off, and stayed broken.

### A unit test cannot reproduce this — don't trust one

Dropping the tiebreak still passes at unit scale, because SQLite incidentally
returns rowid order for small in-memory sorts; it only reorders tied rows under
larger or spilled sorts. So:

- A regression test asserting order proves the `ORDER BY` is **honored**. It
  does **not** protect against someone deleting the tiebreak later.
- Mutating the tiebreak to `rowid DESC` **does** fail deterministically — that's
  the mutation worth running.
- The real protection is the lint, not the test.

**The bug that taught this was filed as a LOW "flaky test."** It was a
production ordering defect, and the task's own suggested fix — *"make the test
tolerant of same-instant ties"* — would have permanently suppressed it behind a
green suite. Treat an intermittent failure in this package as a signal about the
code until proven otherwise.

## Store layout

One SQLite DB per bounded context is a decided invariant (`3cb60c28-f994-466f-8eeb-7e93cdd3767b`),
enforced by `tools/lint-table-ownership`. Quest tables belong here; SDLC tables
belong to the storage plugin's `.weft/sdlc.db`. Do not cross them.

`Service.Journal` reverses the store's ascending list to render most-recent-first
— which is why an ordering defect in the store surfaces as a wrong *first*
entry rather than a scrambled list.

## See also

- Root [`AGENTS.md`](../../AGENTS.md) — capability ownership (quest is core-owned)
- [`docs/data-model.md`](../../docs/data-model.md) — entity shapes
