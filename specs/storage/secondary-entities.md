# Storage Spec: Secondary Entities

Designs, dependencies, review results, and agents. Derived from `internal/model/` and `internal/storage/store.go`.

## Designs

### Entity

| Field | Type | JSON | Notes |
|-------|------|------|-------|
| ID | string | `id` | |
| TaskID | string | `task_id` | |
| Content | string | `content` | JSON design document |
| Status | string | `status` | |
| CreatedAt | datetime | `created_at` | |
| UpdatedAt | datetime | `updated_at` | |

### CreateDesign

| Field | Type | JSON | Required |
|-------|------|------|----------|
| TaskID | string | `task_id` | Yes |
| Content | string | `content` | Yes |

### UpdateDesign

| Field | Type | JSON |
|-------|------|------|
| Content | *string | `content` |
| Status | *string | `status` |

### DesignFilter

| Field | Type | JSON |
|-------|------|------|
| TaskID | string | `task_id` |
| Status | string | `status` |
| Limit | int | `limit` |
| Offset | int | `offset` |

### Additional Operation

- `GetDesignByTaskID(ctx, taskID)` — convenience method returning the design for a specific task.

---

## Task Dependencies

Immutable edges: create, delete, list. No update operation.

### Entity

| Field | Type | JSON | Notes |
|-------|------|------|-------|
| ID | string | `id` | |
| TaskID | string | `task_id` | The dependent task |
| DependsOnTaskID | string | `depends_on_task_id` | The blocking task |
| CreatedAt | datetime | `created_at` | |

Semantics: TaskID depends on (is blocked by) DependsOnTaskID.

### CreateTaskDependency

| Field | Type | JSON | Required |
|-------|------|------|----------|
| TaskID | string | `task_id` | Yes |
| DependsOnTaskID | string | `depends_on_task_id` | Yes |

### TaskDependencyFilter

| Field | Type | JSON | Description |
|-------|------|------|-------------|
| TaskID | string | `task_id` | Find what blocks this task |
| DependsOnTaskID | string | `depends_on_task_id` | Find what depends on this task |

### Cycle Detection

```
POST /storage/task_dependencies/check-cycle
{
  "task_id": "A",
  "depends_on_task_id": "B"
}

Response:
{
  "has_cycle": false
}
```

`HasTaskDependencyCycle(ctx, taskID, dependsOnTaskID) (bool, error)` — checks whether creating the dependency would introduce a cycle. Called before creation.

---

## Release Dependencies

Same pattern as task dependencies.

### Entity

| Field | Type | JSON | Notes |
|-------|------|------|-------|
| ID | string | `id` | |
| ReleaseID | string | `release_id` | The dependent release |
| DependsOnReleaseID | string | `depends_on_release_id` | The blocking release |
| CreatedAt | datetime | `created_at` | |

### CreateReleaseDependency

| Field | Type | JSON | Required |
|-------|------|------|----------|
| ReleaseID | string | `release_id` | Yes |
| DependsOnReleaseID | string | `depends_on_release_id` | Yes |

### ReleaseDependencyFilter

| Field | Type | JSON | Description |
|-------|------|------|-------------|
| ReleaseID | string | `release_id` | Find what blocks this release |
| DependsOnReleaseID | string | `depends_on_release_id` | Find what depends on this release |

### Cycle Detection

Same as task dependencies: `HasReleaseDependencyCycle(ctx, releaseID, dependsOnReleaseID) (bool, error)`.

---

## Review Results

**Immutable**: write-once, never updated or deleted.

### Entity

| Field | Type | JSON | Notes |
|-------|------|------|-------|
| ID | string | `id` | |
| TaskID | string | `task_id` | |
| ReviewType | string | `review_type` | "design", "code", "plan" |
| Verdict | string | `verdict` | "approved", "needs_revision", "rejected" |
| FindingsJSON | string | `findings_json` | Serialized findings array |
| CreatedAt | datetime | `created_at` | |

### CreateReviewResult

| Field | Type | JSON | Required |
|-------|------|------|----------|
| TaskID | string | `task_id` | Yes |
| ReviewType | string | `review_type` | Yes |
| Verdict | string | `verdict` | Yes |
| FindingsJSON | string | `findings_json` | Yes |

### ReviewResultFilter

| Field | Type | JSON |
|-------|------|------|
| TaskID | string | `task_id` |
| ReviewType | string | `review_type` |
| Limit | int | `limit` |
| Offset | int | `offset` |

**Operations**: Create, Get (by ID), List. No Update, no Delete.

---

## Agents

Auto-created on first use. No registration required.

### Entity

| Field | Type | JSON | Notes |
|-------|------|------|-------|
| ID | string | `id` | |
| Name | string | `name` | Any string works as agent_id |
| LastSeen | datetime | `last_seen` | Updated on each interaction |
| TasksCompleted | int | `tasks_completed` | Monotonically incrementing |
| CreatedAt | datetime | `created_at` | |

### Operations

| Method | Description |
|--------|-------------|
| `GetOrCreateAgent(ctx, name)` | Returns existing agent or creates a new one |
| `GetAgent(ctx, name)` | Get by name (NOT_FOUND if absent) |
| `ListAgents(ctx)` | List all agents (no filter) |
| `UpdateAgentLastSeen(ctx, name)` | Touch the last_seen timestamp |
| `IncrementAgentTasksCompleted(ctx, name)` | Bump tasks_completed counter |

No CreateAgent or UpdateAgent — agents are implicitly managed.
