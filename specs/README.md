# Weft Platform Interface Specs

v0.19.0 — Published interface contracts for the weft platform.

## Spec Index

| Spec | Directory | Description |
|------|-----------|-------------|
| **Gate** | [specs/gate/](gate/) | Quality gate evaluation protocol |
| **Resource** | [specs/resource/](resource/) | Queryable data source protocol |
| **Bridge** | [specs/bridge/](bridge/) | Bidirectional communication during gate execution |
| **Storage** | [specs/storage/](storage/) | Pluggable persistence backend protocol |
| **Plugin** | [specs/plugin/](plugin/) | Plugin format, transport, and lifecycle |

## File Listing

### Gate Interface
- `gate/openapi.yaml` — Gate evaluation endpoint schemas (GateRequest, Result, Finding, Dimension, Scoring)
- `gate/sse-events.md` — SSE streaming protocol for long-running gates (phase_start, finding, done, error)
- `gate/escalation-protocol.md` — Escalation pause/resume lifecycle (EscalationRequest, EscalationResponse)

### Resource Interface
- `resource/openapi.yaml` — Generic resource protocol + Knowledge Graph as a worked example resource
- `resource/protocol.md` — ResourceProvider interface, KG action mapping, extensibility example

### Bridge Interface
- `bridge/openapi.yaml` — Session creation, SSE stream, tool result endpoints
- `bridge/sse-events.md` — RSP session lifecycle and SSE event schemas
- `bridge/tool-callbacks.md` — Tool callback protocol, built-in tools, capability negotiation

### Storage Interface
- `storage/protocol.md` — Message envelope, transport mapping (stdio + HTTP), error codes, transactions
- `storage/core-entities.md` — Projects, releases, epics, journeys, tasks (CRUD + filters + batch)
- `storage/secondary-entities.md` — Designs, dependencies, review results, agents
- `storage/audit-entities.md` — Status transitions, progress, work logs, quests, strands, journal

### Plugin System
- `plugin/manifest-schema.md` — plugin.yaml format, component activation, discovery, JSON Schema
- `plugin/package-format.md` — plugin.json format, on-disk layout, platform selection, discovery
- `plugin/stdio-protocol.md` — Line-delimited JSON over stdin/stdout, handshake, routing, shutdown
- `plugin/http-transport.md` — HTTP/SSE mapping, auth token injection, worked example using an illustrative example plugin
- `plugin/registry-protocol.md` — Forward-looking spec for an HTTP-accessible plugin index. No public registry server is operated yet; see the document for current status.

## Cross-Spec Consistency

### stdio Message Envelope
The stdio envelope is consistent across all components:
```json
{"type": "request", "component": "<gates|resources|storage>", "method": "...", "params": {...}, "request_id": "..."}
```
Defined in `storage/protocol.md`, referenced by `plugin/stdio-protocol.md`.

### SSE Event Format
SSE events use the same format across gate streaming and bridge sessions:
- `event:` line sets event type
- `data:` line(s) contain JSON payload
- Blank line marks end of event
- `:` prefix lines are heartbeats

Shared event types: `phase_start`, `finding`, `phase_complete`, `done`, `error`.
Bridge adds: `tool_call`, `connected`.
Defined in `gate/sse-events.md`, referenced by `bridge/sse-events.md`.

### Error Codes
Shared error code enum across all specs:

| Code | HTTP | Description |
|------|------|-------------|
| `NOT_FOUND` | 404 | Entity does not exist |
| `INVALID` | 400 | Invalid input data |
| `CONFLICT` | 409 | Duplicate or constraint violation |
| `UNAUTHORIZED` | 401 | Authentication required |
| `FORBIDDEN` | 403 | Insufficient permissions |
| `TIMEOUT` | 504 | Operation timed out |

Defined in `storage/protocol.md`, used by all HTTP specs.

### Authentication
Auth token injection is documented once in `plugin/http-transport.md` and referenced by all HTTP-transport specs. Pattern: plugin manifest declares auth config, weft injects tokens as headers.
