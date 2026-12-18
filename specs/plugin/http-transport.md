# HTTP Transport Mapping

Plugins running as services communicate with weft over HTTP/SSE. The same protocol messages from the stdio spec are mapped to HTTP conventions.

## Request Mapping

| stdio Field | HTTP Mapping |
|------------|-------------|
| `type: "request"` | Implicit (it's an HTTP request) |
| `component` | URL path prefix: `/gates/`, `/resources/`, `/storage/` |
| `method` | HTTP method + path |
| `params` | Query params or JSON body |
| `request_id` | `X-Request-ID` header |

### Method → HTTP Verb

| stdio method | HTTP | Path |
|-------------|------|------|
| `evaluate` | POST | `/{component}/evaluate` |
| `evaluate_stream` | POST | `/{component}/evaluate/stream` (returns SSE) |
| `get` | GET | `/{component}/{entity_type}/{id}` |
| `list` | GET | `/{component}/{entity_type}?{filter_params}` |
| `create` | POST | `/{component}/{entity_type}` |
| `update` | PATCH | `/{component}/{entity_type}/{id}` |
| `delete` | DELETE | `/{component}/{entity_type}/{id}` |
| `query` | POST | `/{component}/{resource_type}/query` |

## Response Mapping

| stdio Field | HTTP Mapping |
|------------|-------------|
| `type: "response"` | Implicit |
| `result` | Response body |
| `error.code` | HTTP status code (see error mapping) |
| `request_id` | `X-Request-ID` response header |

### Error Code → HTTP Status

| Error Code | HTTP Status |
|-----------|-------------|
| `NOT_FOUND` | 404 |
| `INVALID` | 400 |
| `CONFLICT` | 409 |
| `UNAUTHORIZED` | 401 |
| `FORBIDDEN` | 403 |
| `TIMEOUT` | 504 |
| `PLUGIN_CRASHED` | 502 |

## SSE Streaming

For long-running operations (gate evaluations), the HTTP transport uses SSE:

```
POST /gates/evaluate/stream
Content-Type: application/json

{ "artifact": {...}, "gate_config": {...} }
```

Response:
```
HTTP/1.1 200 OK
Content-Type: text/event-stream

event: phase_start
data: {"phase": "structural_analysis"}

event: finding
data: {"severity": "HIGH", "category": "...", "message": "..."}

event: done
data: {"source": "remote", "score": 87.5, "disposition": "APPROVED", "findings": [...]}
```

SSE event format is identical to the gate SSE spec (specs/gate/sse-events.md).

## Authentication

HTTP transport plugins handle authentication via token injection:

1. Plugin manifest declares auth requirements:
   ```yaml
   transport: http
   endpoint: ${WEFT_API_URL}
   auth:
     type: bearer
     token_env: WEFT_AUTH_TOKEN
   ```

2. Weft reads the token from the configured source (env var, keychain, etc.)

3. Weft injects the token as an `Authorization` header on every request:
   ```
   Authorization: Bearer <token>
   ```

4. Plugin-specific headers can also be configured:
   ```yaml
   auth:
     type: custom
     headers:
       X-BFF-Token: ${BFF_TOKEN}
   ```

## Worked example: an HTTP-transport plugin

This specification is the full contract for HTTP transport. The remainder of this section walks through the wire-level requests an example HTTP-transport plugin makes against a companion BFF (Backend-For-Frontend) service. The example is illustrative only — **it is not required to implement or use this transport spec**. It is included here to ground the abstract method/path/header mapping above in a concrete worked example. Plugin authors writing their own HTTP-transport plugins replace this example with their own service URL, headers, and routes.

The hostnames and paths shown (e.g. `api.example.com/review/sessions`) are illustrative; the actual endpoints a plugin uses are configured at runtime via `${WEFT_API_URL}`.

```yaml
name: example-remote
transport: http
endpoint: ${WEFT_API_URL}
auth:
  type: custom
  headers:
    Authorization: Bearer ${WEFT_AUTH_TOKEN}
    X-BFF-Token: ${BFF_TOKEN}
```

### Gate evaluation via BFF:

```
POST https://api.example.com/review/sessions
Content-Type: application/json
Authorization: Bearer <token>
X-BFF-Token: <bff_token>

{
  "review_type": "plan",
  "context_mode": "LOCAL",
  "project_data": {...},
  "capabilities": {"tools": ["read_file", "glob_files"]}
}
```

Response: session ID + stream URL (same as bridge spec).

### Storage via BFF:

```
GET https://api.example.com/data/v1/tasks?release_id=123&status=todo
Authorization: Bearer <token>
X-BFF-Token: <bff_token>
```

### Resource (KG) via BFF:

```
POST https://api.example.com/knowledge/search
Content-Type: application/json
Authorization: Bearer <token>

{
  "query": "design enforcement",
  "filters": {"project_id": "p1", "decision_type": "architectural"}
}
```

> **Plugin-specific note.** The BFF service, database-backed storage, and AI-powered review gates referenced in this example are behaviors of this example plugin, not of weft core. The HTTP transport spec above is the full contract — any third-party plugin can satisfy it without reproducing that example plugin's internals.

## Same Gate Evaluation: stdio vs HTTP

For synchronous `gates.evaluate` and `review.evaluate`, the request carries
the requested binding in a top-level `gate_name`. A successful result must
include a boolean `passed` and echo that same nonempty `gate_name` exactly,
including case. A review provider may use the separate request `type` to
choose the evaluator. The result still echoes `gate_name`. This applies to
both transports and to direct invocations, which use the requested gate
name as the binding. See the [routed review request envelope](../../docs/architecture/gate-route-envelope.md).

The host refuses a different, empty, missing, or null result name with
`INVALID_RESULT`. A catalog result must also include a `violations` array.
A review result can omit that array and carry provider-specific evidence
under `details`.

A neutral gate result may also carry an optional `dispute_acknowledgements`
array. Each entry has `dispute_id`, `reviewed_head`, `resolution`
(`upheld` or `withdrawn`), and a bounded nonblank `reason`. The member is
omitted when empty; an explicit null, a non-array value, unknown fields, or an
invalid entry is refused as `INVALID_RESULT`.


**Catalog gate over stdio**

```json
{"type":"request","component":"gates","method":"evaluate","params":{"gate_name":"inspect","evidence_json":"{}"},"request_id":"g1"}
```
```json
{"type":"response","result":{"passed":true,"gate_name":"inspect","violations":[]},"request_id":"g1"}
```

**Review gate over HTTP**

The example provider declares `quality: [change]` in `review_kind_by_type`.

```
POST /review/evaluate
Content-Type: application/json
X-Request-ID: g1

{"gate_name":"verification","type":"quality","review_kind":"change","project_data":{}}
```
```
HTTP/1.1 200 OK
X-Request-ID: g1
Content-Type: application/json

{"passed":true,"gate_name":"verification"}
```
