# Bridge Tool Callback Protocol

Remote gates can request client-side context during evaluation. The bridge routes these requests to local tool executors, validates capabilities, enforces path security, and returns results.

This specification is the source of truth for the protocol — the contract any plugin implements. The flows below are illustrated with an example plugin that exercises the protocol end-to-end; any third-party plugin can implement the same contract independently.

## Capability Negotiation

At session creation, the client declares which tools it supports:

```json
{
  "review_type": "code",
  "capabilities": {
    "tools": ["read_file", "glob_files"]
  }
}
```

The server only sends `tool_call` events for tools in the declared list. If a tool is not declared, the server must work without it (graceful degradation).

## Built-in Tools

### `read_file`

Read a file from the client's filesystem.

**Arguments:**

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `path` | string | yes | Absolute path to the file |

**Result:**

```json
{
  "content": "package main\n\nfunc main() {...}",
  "encoding": "utf-8",
  "size": 1234
}
```

**Constraints:**
- Path must be within declared allowed roots (validated via symlink resolution)
- Maximum file size: 10 MB
- Binary files are rejected (null bytes or invalid UTF-8)
- Must be a regular file (not directory, symlink target must resolve to regular file)

**Error cases:**
- File not found: `EXECUTION_ERROR`
- Path outside allowed roots: `EXECUTION_ERROR`
- File too large: `EXECUTION_ERROR`
- Binary file: `EXECUTION_ERROR`

### `glob_files`

Find files matching a glob pattern.

**Arguments:**

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `pattern` | string | yes | Glob pattern (e.g., `*.go`, `**/*.yaml`) |
| `base_path` | string | no | Base directory (defaults to first allowed root) |

**Result:**

```json
{
  "matches": [
    {
      "path": "/Users/dev/project/main.go",
      "size": 1234,
      "modified": "2026-03-06T12:00:00Z"
    }
  ],
  "count": 1
}
```

**Constraints:**
- `base_path` must be within allowed roots
- All matched paths are validated against allowed roots (defense in depth)
- Pattern cannot be empty
- Returns empty array (not null) when no matches

## Request/Response Flow

### Server sends `tool_call` SSE event:

```
event: tool_call
data: {"call_id": "tc_001", "tool": "read_file", "arguments": {"path": "/Users/dev/project/main.go"}, "timeout": "30s"}
```

### Client executes and POSTs result:

```
POST /bridge/session/{id}/tool-results
Content-Type: application/json

{
  "call_id": "tc_001",
  "result": {"content": "package main...", "encoding": "utf-8", "size": 456},
  "duration": "12ms"
}
```

### Or on error:

```json
{
  "call_id": "tc_001",
  "error": {
    "code": "EXECUTION_ERROR",
    "message": "file not found: /Users/dev/project/main.go",
    "retryable": false
  },
  "duration": "1ms"
}
```

## Error Codes

| Code | Meaning | Retryable |
|------|---------|-----------|
| `CAPABILITY_DENIED` | Tool not in declared capabilities | No |
| `TIMEOUT` | Execution exceeded timeout or context cancelled | Yes |
| `EXECUTION_ERROR` | Tool failed (file not found, path violation, etc.) | No |

## Path Security

The ToolBridge enforces path security for all filesystem tools:

1. Allowed roots are canonicalized at bridge creation (absolute path + symlink resolution)
2. Every requested path is canonicalized before checking
3. Path must be exactly an allowed root or have an allowed root as prefix (with separator)
4. This prevents directory traversal attacks (`../../etc/passwd`) and symlink escapes
