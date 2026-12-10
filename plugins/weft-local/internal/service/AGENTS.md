# plugins/weft-local/internal/service — SDLC services

The plugin's domain services (`TaskService`, releases, designs). Task mutation has
its own contract: **[task-mutation.md](../../../../docs/architecture/task-mutation.md)**.

## What bites

- **Mutate a task through a typed command and its entry point** (`TransitionTask`,
  `FailTask`, `UpdateAndTransition`, ...). They all reach one private
  compare-and-swap path, `mutateTask`. Do not write task rows around it.
- **`ExpectedUpdatedAt` is the only version token**, and `Force` never bypasses
  the compare-and-swap. A new entry point adds rows to `TestB4TaskMutationConflict`.
- **Set `ChangedBy` whenever an identity is known.** Empty records the system
  actor in status history.
- **Policy for a combined data+status update runs inside its transaction**, over the
  transaction's store. An evaluator over the root store deadlocks on SQLite's single
  connection.
- **The shared claim/completion pipeline is a separate owner** (`internal/sharedtasks`,
  ADR 0001's authorship check). Do not route it through `mutateTask`.
- **Characterize before changing behaviour**: the `TestB4Characterization*` and
  `TestB5Characterization*` tests pin today's semantics, including the omitted-vs-null
  boundaries that differ by caller.
