# Gate SSE Streaming Protocol

Streaming gate evaluations (AI-powered reviews) use Server-Sent Events (SSE) to deliver real-time progress and the final verdict.

This specification is the source of truth for the streaming protocol; any plugin can implement it.

## Connection

Client sends `POST /gate/evaluate/stream` with a `GateRequest` body. Server responds with `Content-Type: text/event-stream`.

## Event Types

### `phase_start`

A review phase has begun.

```
event: phase_start
data: {"phase": "structural_analysis"}
```

Schema:
```json
{
  "phase": "string"
}
```

### `finding`

A single finding discovered during review.

```
event: finding
data: {"severity": "HIGH", "category": "Task Definition", "message": "Task lacks acceptance criteria", "recommendation": "Add verifiable AC", "action_class": "AUTO_FIX"}
```

Schema: Same as `Finding` in openapi.yaml.

### `phase_complete`

A review phase has finished.

```
event: phase_complete
data: {"phase": "structural_analysis"}
```

Schema:
```json
{
  "phase": "string"
}
```

### `done`

Review is complete. Contains the final verdict with all aggregated findings.

```
event: done
data: {"status": "approved", "findings": [...]}
```

Schema:
```json
{
  "status": "string",
  "findings": [Finding]
}
```

`status` values: `"approved"`, `"needs_revision"`, `"rejected"`.

### `error`

An error occurred during review. The stream will close after this event.

```
event: error
data: {"error": "review service timeout"}
```

Schema:
```json
{
  "error": "string"
}
```

## Heartbeat

The server sends SSE comments (`:` prefix) as heartbeats to keep the connection alive:

```
: heartbeat
```

Clients should ignore lines starting with `:`.

## Complete Example Session

```
: connected

event: phase_start
data: {"phase": "structural_checks"}

event: finding
data: {"severity": "LOW", "category": "Work Breakdown", "message": "14 of 14 tasks have no effort estimate", "recommendation": "Add estimated_hours", "action_class": "AUTO_FIX"}

event: phase_complete
data: {"phase": "structural_checks"}

event: phase_start
data: {"phase": "ai_review"}

event: finding
data: {"severity": "MEDIUM", "category": "Sequencing", "message": "no walking skeleton task found", "recommendation": "Add a foundation task", "action_class": "HUMAN_DECISION"}

event: phase_complete
data: {"phase": "ai_review"}

event: done
data: {"status": "approved", "findings": [{"severity": "LOW", "category": "Work Breakdown", "message": "14 of 14 tasks have no effort estimate", "recommendation": "Add estimated_hours", "action_class": "AUTO_FIX"}, {"severity": "MEDIUM", "category": "Sequencing", "message": "no walking skeleton task found", "recommendation": "Add a foundation task", "action_class": "HUMAN_DECISION"}]}
```

## Client Implementation

Two client patterns exist:

1. **StreamingDisplay** — writes real-time CLI output as events arrive
2. **MCPCollector** — accumulates events and produces a final result for MCP tool responses

Both implement a `HandleEvent(event)` method that switches on event type.

## SSE Parsing

Standard SSE parsing rules apply:
- Lines starting with `event:` set the event type
- Lines starting with `data:` contain the JSON payload (may span multiple lines)
- Blank line marks end of event
- Lines starting with `:` are comments (heartbeats)
- Scanner buffer should accommodate large payloads (4 MB max recommended)
