# TaskLifecycle Bounded Context

Task status ownership is intentionally narrow. `TaskService` owns task lifecycle transitions and is the only service layer allowed to decide changes to `tasks.status`, `tasks.claimed_by`, `tasks.claimed_at`, and `tasks.completed_at`.

Allowed APIs:

- `TaskService.Claim`, `Release`, `Complete`, `Transition`, `TransitionAndClearClaim`, `ApplyLifecycleUpdate`, `RepairZombie`, and `ReconcileRemoteLifecycle`.
- The storage port `storage.TaskLifecycleStore`, implemented by SQLite as `ClaimTaskLifecycle` and `UpdateTaskLifecycle`.
- Coordinator-only repair/reconciliation paths must use `*coordinator*` as the actor and must write `task_status_log` audit rows.

Disallowed APIs:

- Generic `TaskStore.UpdateTask` and `BatchUpdateTasks` must not write lifecycle columns.
- Sync, daemon, CLI, MCP, and plugin boundary code must not issue direct lifecycle SQL or construct generic task updates with lifecycle fields.
- Tests may seed edge cases directly only inside fixtures that are explicitly testing storage constraints or migration repair.

SQLite is the final backstop. The `tasks` table rejects `claimed` rows without non-empty `claimed_by` and non-null `claimed_at`, and rejects `completed` rows without `completed_at` or with stale claim fields. Migrations repair legacy malformed rows through coordinator audit before adding hard constraints. The timeout sweeper reports the count of malformed lifecycle rows so existing corruption is visible even when it cannot be repaired by timeout reclaim.
