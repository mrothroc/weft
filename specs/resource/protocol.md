# Resource Protocol

A resource is a queryable data source that gates, executors, or users can access. Plugins register resources; weft routes queries to the appropriate provider.

This specification defines the generic protocol. The examples below illustrate it with a knowledge-graph resource.

## Generic Interface

A resource provider implements:

```
ResourceProvider {
    Type() string                                    // e.g., "knowledge", "metrics"
    Get(ctx, id string) (any, error)                 // single entity by ID
    Query(ctx, action string, params any) (any, error) // action-based query
}
```

Plugins declare resources in their manifest:

```yaml
# plugin.yaml
resources:
  knowledge:
    provider: kg
    description: "Knowledge graph — decisions, relationships, patterns"
```

## Response Envelope

All resource responses use a standard envelope:

```json
{
  "data": { ... },
  "meta": {
    "resource_type": "knowledge",
    "action": "search",
    "duration_ms": 42
  }
}
```

Errors use the standard error format from the storage spec:

```json
{
  "error": {
    "code": "NOT_FOUND",
    "message": "decision xyz not found"
  }
}
```

## Worked Example: Knowledge Graph

[OpenAPI](openapi.yaml) owns the neutral capture field shapes in `CreateDecision`.
The bundled provider's [recording overlay](../../plugins/weft-local/schemas/decision-recording.overlay.yaml)
owns its tool field names, mappings, required fields, and allowed values.

The KG resource maps 6 actions to the `KnowledgeClient` interface:

| Action | Method | HTTP Mapping | Description |
|--------|--------|-------------|-------------|
| `decide` | `Decide(ctx, CreateDecision)` | `POST /resource/knowledge/decide` | Record a decision |
| `search` | `Search(ctx, query, SearchFilters)` | `POST /resource/knowledge/search` | Full-text search |
| `relate` | `Relate(ctx, CreateRelationship)` | `POST /resource/knowledge/relate` | Create entity relationship |
| `context` | `Context(ctx, topic, subject)` | `GET /resource/knowledge/context/{id}` | Get contextual knowledge |
| `history` | `History(ctx, decisionID)` | `GET /resource/knowledge/history/{id}` | Decision change history |
| `patterns` | `Patterns(ctx, subject, analysisType)` | `POST /resource/knowledge/patterns` | Pattern analysis within a scope |

### Context Lookup Contracts

The `context` action has two distinct, intentional shapes depending on the
provider, and they are NOT a single contract:

- **An HTTP resource API provider** (example): `Context(ctx,
  topic, subject)` — a topic/subject lookup against that provider's knowledge graph.
  The `topic` query parameter on `GET /resource/knowledge/context/{entity_id}`
  serves this shape.
- **Local stdio SDLC plugin** (`weft-local`): the live `knowledge action=context`
  handler takes `entity_id` + `entity_type` (both required) and resolves
  contextual records from the local SQLite store. It does NOT accept `topic`.

A caller targeting the local plugin must pass `entity_id`/`entity_type`; a
caller targeting an HTTP resource API provider uses `topic`/`subject`. The neutral
host-side context-hook provider system (`core/knowledge.ContextOp`, consumed by
`internal/executor`) is a third, separate surface with its own
`Topic`/`Subject`/`Kind` fields and is unrelated to either knowledge tool
action.

### SearchFilters Field Mapping

| Go Field | JSON Field | Type | Description |
|----------|-----------|------|-------------|
| `Subject` | `subject` | string | Filter by provider-defined scope |
| `Kind` | `kind` | string | Filter by provider-defined classification |
| `Status` | `status` | string | Filter by provider-defined status |
| `Limit` | `limit` | int | Max results (0 = backend default) |
| `Offset` | `offset` | int | Pagination offset (0 = start) |

## Extensibility Example: Metrics Resource

A hypothetical metrics resource showing how non-KG resources implement the same contract:

```yaml
# plugin.yaml for a monitoring plugin
resources:
  metrics:
    provider: prometheus
    description: "Query Prometheus metrics"
```

Provider implementation:

```
MetricsProvider {
    Type() -> "metrics"

    Get(ctx, id) -> single metric series by name
    Query(ctx, "range", {metric, start, end, step}) -> time series data
    Query(ctx, "alerts", {severity}) -> active alerts
}
```

HTTP mapping:

```
GET  /resource/metrics/{metric_name}
POST /resource/metrics/query  {"action": "range", "params": {"metric": "cpu_usage", "start": "...", "end": "...", "step": "1m"}}
POST /resource/metrics/query  {"action": "alerts", "params": {"severity": "critical"}}
```

The generic `/resource/{type}/query` endpoint handles any action. Resource-specific endpoints (like `/resource/knowledge/decide`) are convenience aliases that map to the same underlying provider.
