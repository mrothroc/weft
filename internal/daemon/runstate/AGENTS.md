# internal/daemon/runstate — agent orientation

The run state record: one versioned row per run in the project's `.weft/daemon.db`
(`run_states`) holding affinity sessions, stage visits and the range hand-off. It is the
continuity source until the run event log replaces it. Behaviour and refusal codes:
[stage-execution-settings.md](../../../docs/architecture/stage-execution-settings.md);
decision: [ADR 0022](../../../docs/adr/0022-stage-execution-settings-and-session-continuity.md)
sections 5–6.

- **Every mutation goes through the lease-guarded writer** with a compare-and-swap on
  the record revision. Never write `run_states` directly; a stale acquisition must be
  refused, and a revision check alone cannot refuse an expired lease. Pool writes reach
  the writer only through the provider's `worker_run_state`, inside its lease mutation.
- **daemon.db is shared.** It can exist (the dispatch journal) without the run-state
  schema; a read then reports not-found and creates nothing. The first guarded Apply
  initializes.
- **A later range imports, it does not inherit.** Import copies sessions and outputs
  with provenance into the new run's record before engine effects; the predecessor's
  record is never mutated except to reserve its hand-off, which only one successor may
  consume.
- **Close in-flight visits before terminal.** A terminal run leaves no visit
  `in_flight`; a missing record is nothing to close, not an error.
- **Never build a session path from a RunID.** The retained session directory comes
  only from `core/executor.RetainedSessionDirectory`; a RunID is opaque and may hold
  separators. `NewWriter` refuses any other nonempty `SessionDirectory`.
- **The table belongs to `daemon.db`'s bounded context** (`tools/lint-table-ownership`).
  Tests use a private project root per test, because `daemon.db` lives under it.
