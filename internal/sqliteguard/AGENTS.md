# internal/sqliteguard — storage-owner maintenance fences

Neutral primitives that storage owners compose to fence their own SQLite stores
during owner maintenance, plus immutable migration metadata sessions. The package
doc (`doc.go`) is the contract; read it first. Context: the escalation store's use
in [`internal/daemon/escalation/AGENTS.md` § Owner migration maintenance](../daemon/escalation/AGENTS.md#owner-migration-maintenance),
and the host-side journal in
[maintenance-intent-journal.md](../../docs/architecture/maintenance-intent-journal.md).

## What bites

- **It owns no database or tables.** Declarations, migrations and table-ownership
  registration stay with each storage owner; only owners compose these primitives,
  through typed ports, never raw handles or cross-owner SQL.
- **Reads check the fence on the same connection and snapshot as their data.**
  Borrowed transactions keep their owner. Don't add a check on a separate
  connection: it can see a different snapshot.
- **Write fences are owner-installed triggers under the writer.** A fence check
  inside a write uses the caller's connection or transaction. In an owner that
  serializes writes on one connection, asking for a second writer from inside a
  write is a self-deadlock.
- **On Linux, `busy_timeout` under load ends early.** An early `SQLITE_BUSY` there is
  not proof of contention, and a longer timeout does not cure it:
  [sqlite-busy-waits-on-linux.md](../../docs/architecture/sqlite-busy-waits-on-linux.md).
- **Metadata sessions grant nothing.** They fence each operation and replay by
  plan, phase and epoch; they carry no domain effect, activation or retirement
  authority. `OwnerReadContext` bypasses read fences only, never write triggers.
