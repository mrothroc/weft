# SQLite busy waits end early on Linux

Under load on Linux, a weft SQLite wait bounded by `busy_timeout` can give up before
the configured time and return `SQLITE_BUSY` (`database is locked`). macOS does not do
this. Read this before diagnosing a lock error or a "busy before its deadline" test
failure, and before touching a busy timeout.

## Mechanism

Three layers combine:

1. **SQLite's default busy handler counts requested sleep, not elapsed time.** On a
   locked database it sleeps in growing steps and retries. It stops once the sum of the
   delays it *asked for* reaches `busy_timeout`, and it never reads a clock.
2. **The Linux `usleep` returns early on a signal.** weft uses the pure-Go SQLite from
   `modernc.org/sqlite`, whose C code runs on `modernc.org/libc`. On Linux that library
   translates musl, so `usleep` is a single `nanosleep` system call. An interrupted
   call returns early and is not resumed. POSIX permits this, so it is not a library
   bug. The darwin `usleep` is written in Go, which is why macOS waits the full time.
3. **Go's runtime interrupts threads routinely.** Asynchronous preemption sends
   `SIGURG` to running threads, and the busier the process, the more often it does.

Each interruption cuts a step short while SQLite still counts the whole step. On a
two-core Linux CI runner under load, a 45 ms `busy_timeout` set on the waiting
connection itself returned `SQLITE_BUSY` after 23 to 35 ms of wall time. The same
under-wait applies to every `busy_timeout` in weft. That includes the weft-local store
and the host daemon's SQLite stores: dispatch admission, the pool store and ad hoc
leases (`grep -rl busy_timeout` finds them).

## What to do

- **Reproduce on Linux.** A Linux CI runner or a Linux host under load reproduces the
  early return. No number of macOS runs rules it out.
- **Don't raise a timeout to cure it.** A longer `busy_timeout` under-waits by the same
  mechanism, and hides real contention.
- **Don't read an early `SQLITE_BUSY` on Linux as proof of a held lock or a
  read-to-write upgrade.** Measure the wall time to failure against the connection's
  `busy_timeout` (`PRAGMA busy_timeout` on the same connection). A gap means this
  mechanism, not a transaction-shape bug.
- **Where a path has its own deadline, wait on Go's clock.** Retry an early
  `SQLITE_BUSY` with a Go-timed backoff until that deadline, then return the deadline
  error. `time.Sleep` is not cut short by preemption.
- **The general fix is a busy handler that measures wall time** on every connection
  weft opens, replacing SQLite's default accounting without changing any configured
  timeout. Until weft installs one, treat every `busy_timeout` on Linux as an upper
  bound that load can shorten.

## Related

- [`internal/sqliteguard/AGENTS.md`](../../internal/sqliteguard/AGENTS.md): owner fences
  built on these connections
- [`plugins/weft-local/internal/storage/sqlite/AGENTS.md`](../../plugins/weft-local/internal/storage/sqlite/AGENTS.md):
  the weft-local store and its transaction shapes
