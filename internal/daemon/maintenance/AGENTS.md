# internal/daemon/maintenance — the maintenance intent journal

The host's deny-only record of live weft processes (cohorts) and planned owner
maintenance (intents). Full doc:
[maintenance-intent-journal.md](../../../docs/architecture/maintenance-intent-journal.md).

## What bites

- **It only denies.** Nothing here grants access, starts a session or certifies a
  drain. Owner stores keep their own fences (`internal/sqliteguard`).
- **Its directory comes from `runtimepath.Current()`**, so it follows an explicit
  runtime root (KB bbb19bd3). Never derive the path yourself, and never point tests
  at the operator's runtime root.
- **Enroll before any creating effect, validate before enrolling.** A new command
  or entry point that creates state before `StartHost` (or its child and ad hoc
  variants) breaks the command-tree enrollment test.
- **Read-only commands do not enroll.** `internal/cli/readonly_commands.go` owns
  the closed allowlist (`docs list`, `docs get`, `mcp --docs-only`); those
  commands create nothing and skip both enrollment points. A new entry requires
  the no-state guard test. `weft mcp` without `--docs-only` creates state and
  still enrolls.
- **An elapsed teardown wait is not drain evidence.** On a teardown timeout the
  cohort stays unfinished; don't "fix" that by finishing it.
- **`CheckQuiescent` is a denial predicate.** An empty registry proves nothing; a
  coordinator needs fresh, independent process evidence under the live intent.
- **Index writes are the cross-process evidence.** A change that adds index
  rewrites per tool call shows up in the replacement-count test; update it
  deliberately, never delete it.
