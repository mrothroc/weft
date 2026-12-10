# Bridge SSE Events — Review Session Protocol (RSP)

The bridge uses Server-Sent Events for bidirectional communication during gate execution. The server streams review progress; when it needs client-side context, it sends `tool_call` events and waits for the client to POST results back.

This specification is the source of truth for the protocol — the contract any plugin implements. The flows below are illustrated with an example plugin that exercises the protocol end-to-end; any third-party plugin can implement the same contract independently.

## Session Lifecycle

```
Client                                    Server
  |                                         |
  |--- POST /bridge/session --------------->|  Create session
  |<-- {session_id, stream_url} ------------|
  |                                         |
  |--- GET  /bridge/session/{id}/stream --->|  Connect SSE
  |<-- event: connected --------------------|
  |                                         |
  |<-- event: phase_start ------------------|  Review begins
  |<-- event: finding ----------------------|  Finding discovered
  |<-- event: tool_call --------------------|  Server needs file
  |                                         |
  |--- POST /bridge/session/{id}/tool ----->|  Client sends result
  |    results                              |
  |                                         |
  |<-- event: finding ----------------------|  More findings
  |<-- event: phase_complete ---------------|  Phase done
  |<-- event: phase_start ------------------|  Next phase
  |<-- event: phase_complete ---------------|
  |<-- event: done -------------------------|  Review complete
  |                                         |
```

## Event Types

### `connected`

Session is ready. No data payload.

### `phase_start`

```json
{"phase": "structural_analysis"}
```

### `finding`

Same schema as gate Finding (see specs/gate/openapi.yaml).

```json
{"severity": "HIGH", "category": "Task Definition", "message": "...", "recommendation": "..."}
```

### `tool_call`

Server requests client-side tool execution. Client must POST the result to `/bridge/session/{id}/tool-results`.

```json
{
  "call_id": "tc_abc123",
  "tool": "read_file",
  "arguments": {"path": "/Users/dev/project/main.go"},
  "timeout": "30s"
}
```

### `phase_complete`

```json
{"phase": "structural_analysis"}
```

### `done`

Review complete. Contains final status and result.

```json
{
  "session_id": "sess_xyz",
  "status": "completed",
  "result": "...",
  "total_duration": "45.2s",
  "phase1_duration": "12.1s",
  "phase2_duration": "33.1s"
}
```

### `error`

Review failed. Stream closes after this event.

```json
{"error": "review service timeout"}
```

## Heartbeat

The server sends SSE comments as keepalives:

```
: heartbeat
```

## SSE Parsing

- `event:` line sets event type
- `data:` line(s) contain JSON payload
- Blank line marks end of event
- `:` prefix lines are comments (heartbeats)
- Recommended scanner buffer: 4 MB max
