# weft-local SQLite store: what bites

Read before changing a migration, a table rebuild, or a storage test. General rules
(schema version, sentinel errors, optimistic concurrency, timestamps) are in
[docs/maintainer-guide.md § Critical rules](../../../../../docs/maintainer-guide.md#critical-rules)
and [timestamp-encoding.md](../../../../../docs/architecture/timestamp-encoding.md).

- **`SchemaVersion` lives in `schema.go`; bump it on every DDL change.** Never quote the
  current number in prose. After a bump, run all of `./plugins/weft-local/...` and add an
  upgrade test through the production opener:
  [maintainer-guide.md § Verification traps](../../../../../docs/maintainer-guide.md#verification-traps).
- **Fixtures copy tables by named columns, never `SELECT *`**; the same section says why.
- **On Linux, a `busy_timeout` wait under load can return `SQLITE_BUSY` early.** Reproduce
  store-open and lock failures on Linux, and never raise a timeout to cure one:
  [sqlite-busy-waits-on-linux.md](../../../../../docs/architecture/sqlite-busy-waits-on-linux.md).
- **`WithTx` is the write transaction: it takes the writer before the callback runs.** A deferred
  transaction that reads and then writes fails with `SQLITE_BUSY_SNAPSHOT` when another process
  commits in between, and `busy_timeout` does not retry that. Callers outside this package never
  reserve by hand. A snapshot that only reads uses `storage.ReadTx` (SQLite refuses a write inside
  it); a snapshot-first transaction that writes on purpose uses `storage.OptimisticTx` and must be
  listed with its reason in `tx_guard_test.go`. Inside this package, `ownTx` keeps the deferred form
  for transactions that order their own statements; a blanket reservation there breaks the writer
  barrier tests.
- **A test never writes into the checked-out tree**; build stores under `t.TempDir()`
  ([same section](../../../../../docs/maintainer-guide.md#verification-traps)).
- **A table rebuild that copies rows loses any column its copy SQL omits, and passes green.**
  Guard every rebuild with the PRAGMA-derived column check in `rebuild_column_helpers_test.go`:
  expected columns come from `PRAGMA table_info`, never a hand-written list, and every column's
  seeded value must survive. Tests that "exercise" a migration without asserting columns have
  missed this before.
- **Build a historical fixture from `schema.go`'s git history, not from the rebuild's own DDL.**
  A fixture derived from the rebuild is circular: a column missing from both passes.
- **Check the error on every destructive statement.** `_, _ = db.Exec(...)` on a copy, DROP or
  RENAME turns a failed rebuild into an empty table and a passing test. Discard only best-effort
  cleanup, with a one-line reason at the site.
- **Tests in package `sqlite` cannot import `sqlitetest`**: `sqlitetest` imports `sqlite`, so the
  import would be a cycle. Inline the checks there; other packages use `sqlitetest`, whose
  `ForceTaskStatus` is transactional and fails loudly.
- Released steps may accept a fully validated known successor shape on restamped stores, never install it, and never change DDL.
- **Some migrations run on every open, not only on upgrade.** Treat a migration's rarely taken
  branch as live code and test both branches directly.

- **Process-hold migration has an issuance boundary.** Pre-v70 acquisitions,
  including orphaned bound completion locks, retain their existing warning-only
  behaviour. Upgrade preserves them without creating a process hold, releasing
  their lock or re-queueing their task; it never guesses missing identity.
  Operators clear this legacy data manually through the existing pre-release
  cleanup procedure. The new hold protocol covers only acquisitions issued at
  v70 or later with captured declared-provider policy; its audited-release
  command does not retroactively adopt pre-v70 orphans.
