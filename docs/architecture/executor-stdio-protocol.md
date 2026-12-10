# Executor stdio protocol (external executor binaries)

Status: accepted (R3 A6, 2026-06-11; shared line reader 2026-12-03)

`internal/executor/stdio/` is the host-side driver for **external executor
binaries**: arbitrary programs registered through the executor registry
(adapter name `stdio`, binary path in the config's `Model` field) that perform
task work and report back over their own stdin/stdout. This document records
the executor wire contract and its use of the shared
`core/plugin/transport` line reader.

## Wire contract

One process, one request, one unidirectional event stream:

1. The host spawns the configured binary (workspace, when set, becomes the
   subprocess working directory) and writes a single newline-terminated JSON
   `ExecuteRequest` to its stdin, then closes stdin:

   ```json
   {"action":"execute","task_id":"<id>","quest":{ ...hydrated quest... }}
   ```

2. The binary writes newline-delimited JSON events to stdout. Each line is an
   `action`-keyed envelope; the recognized actions and their required fields
   (defined in `internal/executor/protocol.go`):

   | action     | required fields                          |
   |------------|------------------------------------------|
   | `progress` | `task_id`, `percentage` in [0,100]        |
   | `complete` | `task_id` (plus `evidence` array)         |
   | `failed`   | `task_id`, `reason`                       |
   | `escalate` | `task_id`, `question`                     |

3. The stream ends when the process exits. Stderr is captured (capped at
   1 MiB) and folded into the failure reason when the process exits non-zero.

Robustness semantics (locked by tests in `internal/executor/stdio/`):

- **Lenient line handling.** Malformed JSON, unknown actions, and events
  missing required fields are skipped, not fatal — a binary that prints stray
  diagnostics to stdout does not kill the run.
- **Line cap.** The shared reader accepts up to 16 MiB per stdout line,
  excluding the line terminator. It drains an oversized line and reports a
  synthetic `failed` event with an in-memory `*transport.FrameSizeError`
  (`FRAME_TOO_LARGE`). The adapter continues delivering subsequent events,
  including the engine's terminal event.
- **Non-zero exit** with no terminal event produces a synthetic `failed`
  event carrying the exit code and captured stderr.
- **Stderr after stdout ends.** Once stdout reaches EOF, the adapter waits for
  stderr EOF for at most `execproc.StdioWaitDelay` or until cancellation. A
  descendant still holding stderr then has its pipe closed unread, and the
  post-join process census reports the drain as unconfirmed
  (`PROCESS_DRAIN_UNCONFIRMED`); pipe closure is never treated as process exit.
- **Cancellation** closes the event channel promptly (the host closes the
  stdout pipe to unblock the reader) and reaps the process in the background.

**The wire format is frozen.** External executor binaries in the wild speak
this exact byte format; any change must remain byte-compatible.

## Executor envelopes and shared framing

`core/plugin/transport` is the host↔plugin stdio protocol: `type`-keyed
request/response envelopes correlated by `request_id`, an
`init`/`init_response` handshake, component/method routing, heartbeats, and an
explicit shutdown message — shared by both sides of the link so host and
plugin binaries cannot drift (see
[daemon-stdio-protocol.md](daemon-stdio-protocol.md)).

The executor protocol keeps its own envelopes and lifecycle:

- External executors are **not weft plugins**: no handshake, no capability
  negotiation, no multiplexing, no request correlation, no shutdown message.
  Process exit *is* the lifecycle.
- The envelopes differ (`action`-keyed events vs `type`-keyed
  request/response) and the error posture differs (lenient skip-and-continue
  vs strict framing).
The host reads both streams with `core/plugin/transport.Reader`. The
executor adapter retains its own validation, cancellation and reaping.

R3 A6 originally kept the executor on its own 1 MiB scanner. That changed
on 2026-12-03: a longer engine event ended the stream, so the executor now
shares only the line reader, which delivers events up to the plugin frame
cap in full and survives an oversized line. The envelopes stay separate.
The legacy duplicate driver at `internal/executor/stdio.go` was removed in
R3 A6.
