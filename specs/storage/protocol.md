# Storage Protocol

The storage spec defines how weft entities are persisted via a pluggable backend. The protocol runs over two transports: stdio (line-delimited JSON) and HTTP.

Derived from: `internal/storage/store.go`, `internal/model/errors.go`

## Message Envelope

### stdio Transport

One JSON message per line. Request:

```json
{"method": "list", "entity_type": "tasks", "params": {"release_id": "123", "status": "todo", "limit": 50}, "request_id": "req_001"}
```

Response:

```json
{"result": [{"id": "456", "name": "..."}], "request_id": "req_001"}
```

Error response:

```json
{"error": {"code": "NOT_FOUND", "message": "task 456 not found"}, "request_id": "req_001"}
```

### HTTP Transport

| Envelope Field | HTTP Mapping |
|---------------|-------------|
| `method: "list"` | `GET` (200) |
| `method: "get"` | `GET /{entity_type}/{id}` (200) |
| `method: "create"` | `POST /{entity_type}` (201) |
| `method: "update"` | `PATCH /{entity_type}/{id}` (200) |
| `method: "delete"` | `DELETE /{entity_type}/{id}` (204) |
| `method: "batch_update"` | `PATCH /{entity_type}` (200, filter in query params, patch in body) |
| `entity_type` | URL path segment |
| `params` | Query params (list/get) or JSON body (create/update/batch_update — see method-specific docs) |
| `request_id` | `X-Request-ID` header |

## Methods

| Method | Description | Returns |
|--------|-------------|---------|
| `list` | Filter and paginate entities | Array of entities |
| `get` | Get single entity by ID | Entity or NOT_FOUND |
| `create` | Create new entity | Created entity with server-generated ID |
| `update` | Partial update ([RFC 7396](#partial-update-semantics)) | Updated entity |
| `delete` | Remove entity by ID | Empty or NOT_FOUND |
| `batch_update` | Update multiple entities matching filter | `{"updated_count": N}` |

### params Structure by Method

| Method | `params` contents | HTTP body |
|--------|------------------|-----------|
| `list` | Filter fields (flat) | N/A (query params) |
| `get` | `{"id": "..."}` | N/A (path param) |
| `create` | Entity fields (flat) | Entity fields |
| `update` | `{"id": "...", "data": {...}}` | `data` object only (RFC 7396 merge patch) |
| `delete` | `{"id": "..."}` | N/A (path param) |
| `batch_update` | `{"filter": {...}, "data": {...}}` | `data` object (filter in query params) |

### batch_update Payload

The `batch_update` method uses explicit `filter` and `data` fields in `params`:

```json
{"method": "batch_update", "entity_type": "tasks", "params": {"filter": {"release_id": "r_456", "status": "todo"}, "data": {"status": "backlog"}}, "request_id": "req_005"}
```

- `filter` — same fields as the entity's `list` filter
- `data` — RFC 7396 merge patch applied to all matching entities

HTTP mapping: `PATCH /{entity_type}?{filter_params}` with the `data` object as the JSON body.

## Response Codes

Mapped from `internal/model/errors.go`:

| Code | HTTP Status | Go Error | Description |
|------|-------------|----------|-------------|
| `NOT_FOUND` | 404 | `model.ErrNotFound` | Entity does not exist |
| `INVALID` | 400 | `model.ErrInvalid` | Invalid input data |
| `CONFLICT` | 409 | `model.ErrConflict` | Duplicate ID or constraint violation |
| `UNAUTHORIZED` | 401 | `model.ErrUnauthorized` | Authentication required |
| `FORBIDDEN` | 403 | `model.ErrForbidden` | Insufficient permissions |
| `INTERNAL` | 500 | `model.ErrInternal` | Unexpected server-side error |
| `QUEUED` | 202 | `model.ErrQueued` | Operation accepted but deferred (offline/sync mode) |

**Note:** `QUEUED` (202) is not an error — it indicates the operation was accepted and will be processed asynchronously. All other codes indicate failures.

Error format:

```json
{
  "error": {
    "code": "CONFLICT",
    "message": "task with ID 456 already exists",
    "details": {}
  }
}
```

The `details` field is optional and provides structured context for validation errors:

```json
{
  "error": {
    "code": "INVALID",
    "message": "validation failed",
    "details": {
      "fields": {
        "name": "required",
        "priority": "must be one of: low, medium, high, critical"
      }
    }
  }
}
```

## Transaction Protocol

### stdio

```json
{"method": "begin_tx", "request_id": "tx_001"}
{"method": "create", "entity_type": "tasks", "params": {...}, "request_id": "tx_001_1"}
{"method": "create", "entity_type": "task_dependencies", "params": {...}, "request_id": "tx_001_2"}
{"method": "commit_tx", "request_id": "tx_001"}
```

On error, send `{"method": "rollback_tx", "request_id": "tx_001"}`.

**Scoping:** Each stdio connection supports at most one active transaction. A `begin_tx` while a transaction is already open returns an `INVALID` error. The `request_id` on transaction commands is a correlation identifier, not a transaction handle — scoping is implicit per connection.

**Timeout:** The server MUST roll back and close any transaction that has been idle beyond the configured timeout. Default: 30 seconds. Implementations MAY make this configurable, but MUST NOT exceed 300 seconds (5 minutes) to prevent unbounded resource usage.

**Failure within a transaction:** If a command within a transaction fails (returns an error response), the transaction remains open. The client may retry the failed operation or send `rollback_tx` to abort. The server does NOT auto-rollback on individual command failures — only idle timeout or explicit rollback/commit triggers transaction cleanup.

### HTTP

```
POST /tx
Content-Type: application/json

{
  "operations": [
    {"method": "create", "entity_type": "tasks", "params": {...}},
    {"method": "create", "entity_type": "task_dependencies", "params": {...}}
  ]
}
```

All operations succeed or all fail (atomic). The response is an array of result objects, one per operation, in the same order as the input `operations` array:

```json
{
  "results": [
    {"result": {"id": "t_789", "name": "..."}},
    {"result": {"id": "td_012", "from_task_id": "..."}}
  ]
}
```

If any operation fails, the entire transaction is rolled back and a single error response is returned.

### Why Two Models?

The two transaction models are intentionally different, optimized for their transport:

- **stdio** is for long-lived local processes (CLI, plugins). Session-based transactions allow interleaving reads between writes, which is natural for interactive workflows.
- **HTTP** is stateless. Atomic operation arrays avoid the need for server-side session state, connection affinity, or cleanup of abandoned transactions.

Both models provide identical ACID guarantees. Implementations MUST ensure that a transaction either fully commits or fully rolls back, regardless of transport.

## Partial Update Semantics

Updates follow [RFC 7396 (JSON Merge Patch)](https://www.rfc-editor.org/rfc/rfc7396) semantics:

| JSON Field State | Effect |
|-----------------|--------|
| **Omitted** (key absent) | Field is **not changed** |
| **Explicit `null`** | Field is **set to null** (for nullable fields) |
| **Present with value** | Field is **updated** to the new value |

**This distinction is critical.** Sending `{"name": "new name"}` changes only the name. Sending `{"name": "new name", "description": null}` changes the name AND clears the description.

Example — update a task's name without touching other fields:

```json
{"method": "update", "entity_type": "tasks", "params": {"id": "t_123", "data": {"name": "Revised name"}}, "request_id": "req_010"}
```

Example — clear a task's optional description:

```json
{"method": "update", "entity_type": "tasks", "params": {"id": "t_123", "data": {"description": null}}, "request_id": "req_011"}
```

**Warning:** Callers that serialize structs to JSON must ensure omitted fields are truly absent from the payload, not serialized as `null`. Many JSON libraries serialize zero-values as `null` by default — this will clear fields unintentionally. Use `omitempty` (Go), `exclude_unset` (Python/Pydantic), or equivalent.

## Pagination

All `list` methods accept `limit` and `offset` parameters for pagination:

| Parameter | Type | Default | Maximum | Description |
|-----------|------|---------|---------|-------------|
| `limit` | int | 50 | 1000 | Maximum entities to return |
| `offset` | int | 0 | — | Number of entities to skip |

If `limit` exceeds 1000, the server silently clamps it to 1000.

**Default sort order:** Results are ordered by primary key (ascending) unless the entity spec defines a different default. This ensures deterministic pagination — the same `offset` always returns the same results as long as the dataset hasn't changed.

The response is an array of entities. If the array length equals `limit`, there may be more results — increment `offset` by `limit` and fetch again. If fewer than `limit` results are returned, you have reached the end.

Entity-specific filters (e.g., `release_id`, `status`) are applied before pagination. See entity spec files for available filter fields per entity type.

## Concurrency

Implementations SHOULD use optimistic concurrency control (OCC) to prevent lost updates. The specific mechanism is implementation-defined:

- **SQLite backends** may use `updated_at` timestamp comparison
- **Columnar remote backends** may use row versioning or conditional writes
- **HTTP transports** may expose OCC via `If-Match` / `ETag` headers

When a concurrent modification is detected, the server returns a `CONFLICT` error. Callers should re-read the entity and retry the update.

## Entity Types

The Store interface comprises 16 sub-interfaces:

| Entity Type | Store Interface | Mutable | Key Operations |
|------------|----------------|---------|----------------|
| `projects` | ProjectStore | Yes | CRUD |
| `releases` | ReleaseStore | Yes | CRUD |
| `epics` | EpicStore | Yes | CRUD |
| `journeys` | JourneyStore | Yes | CRUD |
| `tasks` | TaskStore | Yes | CRUD + BatchUpdate |
| `designs` | DesignStore | Yes | CRUD + GetByTaskID |
| `task_dependencies` | TaskDependencyStore | Immutable | Create/Delete/List + HasCycle |
| `release_dependencies` | ReleaseDependencyStore | Immutable | Create/Delete/List + HasCycle |
| `review_results` | ReviewResultStore | Immutable | Create/Get/List |
| `status_transitions` | StatusLogStore | Immutable | Create/List |
| `agents` | AgentStore | Upsert | GetOrCreate/Get/List/UpdateLastSeen |
| `task_progress` | TaskProgressStore | Append-only | Create/List |
| `work_logs` | WorkLogStore | Append-only | Create/List |
| `quests` | QuestStore | Yes | CRUD |
| `strands` | StrandStore | Yes | CRUD |
| `quest_journal` | QuestJournalStore | Immutable | Create/List |

**Terminology:** "Immutable" means the entity does not support `update` — once created, its fields cannot be changed. Immutable entities CAN be deleted. "Append-only" means the entity supports `create` and `list` only (no update, no delete). "Upsert" (AgentStore) means `create` returns the existing entity on CONFLICT instead of erroring — effectively "get or create" semantics.

**Note on `batch_update`:** Although defined as a general protocol method, `batch_update` is currently only available on `tasks` (TaskStore). Other entity types may add support in future versions. Callers should check entity-specific spec files for supported methods.

**Note on "Key Operations":** Operations like `HasCycle`, `GetByTaskID`, and `GetOrCreate` are internal convenience methods on the Go storage interface, not separate protocol methods. `HasCycle` is called internally during `create` to reject cyclic dependencies. `GetByTaskID` is a `list` with a `task_id` filter. `GetOrCreate` (AgentStore) is a `create` that returns the existing entity on CONFLICT instead of erroring. All protocol communication uses the standard 6 methods above; implementations compose convenience operations internally.

See entity-specific spec files for detailed schemas.
