# Async Review Status Streaming

> Publication note (2026-11): product names and internal work-item identifiers are redacted; the record is otherwise unchanged. Originals: the archived repository.

## Problem

Weft's AI-powered reviews (code, design, plan) take 30-90 seconds. During this time, the MCP tool call blocks with no visible progress. The cloud review backend emits SSE status events ("Starting code review...", "Exploring codebase...", "Completing review...") and the full pipeline forwards them through the hosted provider plugin to the weft host — but Claude Code has no mechanism to display MCP server notifications during a tool call ([issue #4157](https://github.com/anthropics/claude-code/issues/4157)).

## Solution

Add opt-in async mode to existing review tools. When `async=true`, the review starts in a background goroutine and returns immediately with a `session_id`. A new `status` action on the same tools lets Claude check progress using cursor-based pagination. No new tools are added to the MCP tool list.

## Design Decisions

| Decision | Choice | Rationale |
|----------|--------|-----------|
| Sync vs async | Opt-in via `async=true` flag | Backward-compatible; sync path already works |
| Tracker scope | Shared `ReviewTracker` service | One implementation injected into all three review tools |
| Cursor model | Integer index into message slice | Simple, transparent, replayable from 0 |
| Eviction | LRU with max cap + completed TTL + orphan TTL | Caps memory; completed reviews expire; in-progress reviews survive normal LRU but orphaned cold-start sessions eventually expire |
| Source metadata | Normalized `review_source` block | Every review response shows whether the producer was local deterministic, cloud, or hybrid |

## ReviewTracker

A single struct shared across code, designs, and releases tools.

### Data Model

```go
type ReviewTracker struct {
    mu       sync.Mutex
    reviews  map[string]*activeReview
    order    []string // insertion order for LRU eviction
    maxSize  int      // max completed reviews to retain (default: 20)
    ttl      time.Duration // TTL for completed reviews (default: 10m)
    inProgressTTL time.Duration // TTL for orphaned in-progress reviews (default: 1h)
}

type activeReview struct {
    sessionID string
    gateName  string       // "code-review", "design-review", "plan-review"
    messages  []string     // progress messages, append-only under mutex
    result    *gate.Result // nil until done
    err       error        // nil unless failed
    done      bool
    startedAt time.Time
    doneAt    time.Time    // zero until done
}
```

### Methods

**`Start(gateName string) string`**
- Generates a UUID session ID
- Creates an `activeReview` entry with `startedAt = time.Now()`
- Appends session ID to `order`
- Runs eviction check (see Eviction below)
- Returns the session ID

**`Append(sessionID, message string)`**
- Appends message to the review's `messages` slice
- No-op if session ID not found (fail-safe)

**`Complete(sessionID string, result *gate.Result, err error)`**
- Sets `done = true`, `doneAt = time.Now()`, stores result and error
- No-op if session ID not found

**`Get(sessionID string, cursor int) (*ReviewStatus, error)`**
- Returns messages from `cursor` onward, the next cursor value, done flag, and result/error if done
- Returns error if session ID not found

**`List() []ReviewSummary`**
- Returns all reviews: `{session_id, gate_name, started_at, done}`
- Useful for Claude to discover active reviews without knowing session IDs

### Eviction

Eviction runs on `Start()` (no background goroutine needed):

1. Walk `order` from oldest to newest
2. Skip entries that are in-progress (`done == false`)
3. Evict completed entries that exceed TTL **or** when `len(reviews) > maxSize`
4. Evict in-progress entries only when `inProgressTTL` is configured and the session has exceeded it
5. Stop once `len(reviews) <= maxSize` and no more TTL-expired entries remain

This ensures live in-progress reviews are not evicted by normal LRU pressure, completed reviews expire naturally, and orphaned cold-start sessions cannot accumulate forever.

## Review Source Metadata

Every review response, async-start response, and review-status response includes a normalized source block:

```json
{
  "source": "cloud:plan_review",
  "review_source": {
    "source": "cloud:plan_review",
    "provider": "plan_review",
    "mode": "cloud",
    "trust": "remote",
    "review_kind": "plan"
  },
  "provider": "plan_review",
  "mode": "cloud",
  "trust": "remote",
  "review_kind": "plan"
}
```

The raw `source` remains the producer label. `mode` is the user-facing discriminator: `local`, `cloud`, `hybrid`, or `plugin`.

## Tool Integration

### Async Review Flow

When `async=true` is passed to a review action:

```
1. Validate inputs (unchanged)
2. sessionID := tracker.Start(gateName)
3. Spawn goroutine:
   a. Build context with progress callback:
      ctx = plugin.WithProgress(ctx, func(msg string) {
          tracker.Append(sessionID, msg)
      })
   b. result, err := gateSvc.RunGate(ctx, ...)
   c. tracker.Complete(sessionID, result, err)
4. Return immediately:
   {"session_id": "xxx", "status": "in_progress", "mode": "cloud", "provider": "plan_review"}
```

Without `async=true`, the review blocks exactly as today. No behavior change for the default path.

### Status Action

**`action=status`** (no session_id) — list all reviews:

```json
{
  "reviews": [
    {"session_id": "abc", "gate_name": "code-review", "started_at": "...", "done": false},
    {"session_id": "def", "gate_name": "design-review", "started_at": "...", "done": true}
  ]
}
```

**`action=status session_id=xxx cursor=0`** — get progress for a specific review:

```json
{
  "session_id": "xxx",
  "gate_name": "code-review",
  "started_at": "...",
  "expires_at": "...",
  "cleanup_strategy": "ttl",
  "review_source": {"source": "code-review", "mode": "local", "trust": "deterministic"},
  "messages": ["Starting code review...", "Exploring codebase..."],
  "cursor": 2,
  "done": false
}
```

When done with success:

```json
{
  "session_id": "xxx",
  "messages": ["Completing review..."],
  "cursor": 3,
  "done": true,
  "result": { "disposition": "APPROVED", "score": 85, "findings": [...] }
}
```

When done with error:

```json
{
  "session_id": "xxx",
  "messages": [],
  "cursor": 1,
  "done": true,
  "error": "gate pipeline failed: connection timeout"
}
```

### Context for Background Goroutine

The goroutine needs a context that outlives the MCP tool call. Use `context.Background()` — the review should complete even if the original MCP request context is cancelled. The progress callback closure captures `tracker` and `sessionID` directly, not the request context.

The MCP session context (for `SendProgress`) is NOT used in async mode since the original request has already returned. Progress is stored in the tracker instead.

## Tool Definition Changes

All three tools (code, designs, releases) get the same additions:

### New Parameters

| Parameter | Type | Description |
|-----------|------|-------------|
| `async` | boolean | When true, start the review in the background and return a session_id immediately |
| `session_id` | string | Session ID for status checks (required for `status` with a specific review) |
| `cursor` | number | Integer cursor for pagination (default: 0). Returns messages from this index onward |

### Action Enum

Add `"status"` to each tool's action enum.

### Description Updates

Add guidance to each tool's description:

> For long-running reviews, pass `async=true` to start the review in the background. Use `action=status session_id=... cursor=0` to stream progress. The status action returns accumulated messages since your last cursor position. When `done=true`, the result field contains the full review output.

## File Changes

| File | Change |
|------|--------|
| `internal/mcp/review_tracker.go` | New. `ReviewTracker`, `activeReview`, `ReviewStatus`, `ReviewSummary`. Methods: `Start`, `Append`, `Complete`, `Get`, `List` |
| `internal/mcp/review_tracker_test.go` | New. Tests: start/append/complete lifecycle, cursor pagination, LRU eviction, TTL expiry, concurrent access, list with mixed states, get with unknown session ID |
| `internal/mcp/code.go` | Add `tracker` field, `async` handling in `handleReview`, new `handleStatus`, add `"status"` to action enum, add `async`/`session_id`/`cursor` params to definition |
| `internal/mcp/designs.go` | Same pattern as code.go |
| `internal/mcp/releases.go` | Same pattern as releases.go |
| `internal/app/app.go` | Create `ReviewTracker{maxSize: 20, ttl: 10 * time.Minute}`, inject into all three tools via option |

## Testing

### Unit Tests (review_tracker_test.go)

- **Lifecycle**: Start → Append → Complete → Get returns all messages and result
- **Cursor pagination**: Get with cursor=0 returns all, cursor=N skips first N
- **LRU eviction**: Fill past maxSize, verify oldest completed entries are evicted
- **TTL expiry**: Complete a review, advance time, verify eviction on next Start
- **In-progress protection**: In-progress reviews are never evicted regardless of age or count
- **Concurrent access**: Parallel Append/Get/Complete calls don't race (run with `-race`)
- **Unknown session**: Get/Append/Complete with unknown ID return appropriate error/no-op
- **List**: Returns summaries for all tracked reviews, both active and completed

### Integration Tests (in existing tool test files)

- **Async review returns immediately**: `code action=review async=true` returns `session_id` and `status: "in_progress"` without blocking
- **Status without session_id lists reviews**: After starting an async review, `code action=status` includes it in the list
- **Status with cursor returns progress**: Messages accumulate and cursor advances correctly
- **Sync review unchanged**: `code action=review` (no async flag) blocks and returns result as before
