# stdio Transport Protocol Specification

**Version**: 1.0
**Status**: Published

## Overview

The stdio transport protocol defines how the weft host process communicates with plugin binaries. Weft spawns a plugin as a child process and exchanges structured messages over the child's standard input and standard output streams. The protocol covers the full plugin lifecycle: initialization handshake, request/response pairs, asynchronous progress reporting, and graceful shutdown.

Participants:

- **Host** (weft core): spawns the plugin binary, sends requests, and consumes responses.
- **Plugin** (child process): receives requests on stdin, writes responses to stdout, and emits diagnostics on stderr.

The protocol is used by any plugin whose manifest declares `transport: stdio`. See `specs/plugin/manifest-schema.md` for manifest details and `specs/plugin/http-transport.md` for the alternative HTTP transport.

## Transport

All messages are **line-delimited JSON**. Each message is a single JSON object terminated by a newline character (`\n`). Neither the host nor the plugin may split a message across multiple lines.

| Stream | Direction | Purpose |
|--------|-----------|---------|
| stdin  | host to plugin | Protocol messages (init, request, shutdown) |
| stdout | plugin to host | Protocol messages (init_response, response, progress) |
| stderr | plugin to host | Diagnostic logging; not parsed as protocol messages |

The host configures a scanner with a **1 MB line buffer** on the plugin's stdout. Any single message that exceeds 1 MB will be truncated by the scanner and discarded as malformed JSON. Plugins producing large payloads must ensure individual messages stay within this limit. The 1 MB default may be increased by consumer configuration via the Reader's `WithBuffer` option; production plugins should keep individual messages under 1 MB for portability.

Stderr output from the plugin is captured in memory by the host and logged at debug level. Plugins must never write protocol messages to stderr, and must never write non-JSON diagnostic output to stdout.

## Lifecycle

The full lifecycle of a stdio plugin proceeds through these phases:

```
Host                                Plugin
  |                                   |
  |--- spawn binary ----------------->|
  |                                   |  (plugin initializes)
  |--- init ------------------------->|
  |<-- init_response -----------------|
  |                                   |
  |--- request ---------------------->|
  |<-- progress (0..N) ---------------|  (optional, async)
  |<-- response ----------------------|
  |                                   |
  |  ... (more request/response pairs)
  |                                   |
  |--- shutdown --------------------->|
  |                                   |  (plugin cleans up, exits)
  |<-- process exit ------------------|
```

### Phase 1: Spawn

The host resolves the plugin binary path from the manifest's `binary` field relative to the plugin directory. It spawns the binary as a child process, inheriting the host's environment with any additional variables set via `SetEnv` (for example, `WEFT_API_URL`, `WEFT_TENANT_ID`, or `WEFT_PROJECT_ROOT`). The host creates pipes for stdin, stdout, and stderr.

### Phase 2: Handshake

Immediately after spawning, the host sends an `init` message and waits for an `init_response`. This exchange validates that the plugin is alive and speaks a compatible protocol version. The handshake must complete within **10 seconds**; if the plugin does not respond in time, the host marks the plugin as failed and closes the transport.

During the handshake, the host reads directly from the stdout scanner (the background read loop is not yet running). This means no other messages may be sent to the plugin until the handshake completes.

### Phase 3: Operation

After a successful handshake, the host starts a background read loop that dispatches incoming messages by `request_id`. The host may now send `request` messages and receive `response` messages. The plugin may also send `progress` messages at any time during a request.

Requests are multiplexed: the host may have multiple outstanding requests, each identified by a unique `request_id`. The plugin must include the matching `request_id` in every response and progress message.

### Phase 4: Shutdown

When the host needs to stop the plugin, it sends a `shutdown` message and closes stdin. The host waits up to **5 seconds** for the child process to exit. If the process does not exit within the grace period, the host sends SIGKILL to force termination.

## Message Types

All messages share a `type` field that identifies the message kind. The host uses a `MessageEnvelope` (containing only the `type` field) to peek at the message type before full deserialization.

For formal JSON Schema definitions of each message type, see `specs/plugin/schemas/`.

### init

Direction: host to plugin

Sent once, immediately after the plugin process starts. Informs the plugin of the protocol version and the capabilities the host supports.

```json
{
  "type": "init",
  "protocol_version": "1.1",
  "capabilities": {
    "gates": true,
    "resources": true,
    "storage": true
  }
}
```

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `type` | string | yes | Always `"init"` |
| `protocol_version` | string | yes | The protocol version the host speaks (currently `"1.1"`) |
| `capabilities` | object | yes | Map of capability names to booleans; tells the plugin which component types the host understands |

### init_response

Direction: plugin to host

Sent exactly once, in response to `init`. Declares the plugin's identity and the components it provides.

The `example-remote` name in the example below is an example plugin used for illustration; any plugin substitutes its own name and component list.

```json
{
  "type": "init_response",
  "name": "example-remote",
  "version": "1.0.0",
  "components": ["gates", "storage", "resources", "patterns", "quest", "auth", "config", "sync"],
  "protocol_version": "1.1"
}
```

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `type` | string | yes | Always `"init_response"` |
| `name` | string | yes | Plugin name matching the manifest |
| `version` | string | yes | Plugin version (SemVer) |
| `components` | array of string | yes | List of component names this plugin provides |
| `protocol_version` | string | yes | The protocol version the plugin speaks |

### request

Direction: host to plugin

A request for the plugin to perform an operation on a specific component.

```json
{
  "type": "request",
  "component": "gates",
  "method": "evaluate",
  "params": { "gate_name": "inspect", "evidence_json": "{}" },
  "request_id": "req_001"
}
```

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `type` | string | yes | Always `"request"` |
| `component` | string | yes | Target component (e.g., `"gates"`, `"storage"`, `"resources"`) |
| `method` | string | yes | The operation to invoke on the component |
| `params` | object | yes | Method-specific parameters (opaque to the protocol layer) |
| `request_id` | string | yes | Unique identifier for correlating responses and progress messages |

The `request_id` must be unique among all currently outstanding requests. The host generates it; the plugin must echo it back in the corresponding response.

#### Delegated gate credential extension

The host advertises `protocol.delegated_gate_credential_v1` in
`init.capabilities`. A supporting child replies with
`delegated_gate_credential_v1: true` only when offered. Base version 1.0 remains
valid for ordinary frames. A fresh child negotiates independently.

A declaration means **attach the bearer when a held pool lease supplies one**.
For a negotiated request to an exact declaring gate, the optional
`execution_credential` member is a closed object requiring the nonblank,
control-free string `task_id` and the string `token` matching
`[A-Za-z0-9._-]{8,8192}`. Use the shared frame codec to keep the object
separate from `params`. If a pool invocation has no live bearer, the host
refuses before sending the gate request with `UNAUTHORIZED` and
`details.error_kind = "worker_session_unavailable"`.

An invocation without a pool acquisition uses an ordinary request frame with
the member omitted. The provider authenticates through its own session in
session mode. A provider in worker mode refuses an absent or rejected bearer
for a declared gate with the same code and error kind, without falling back
to a session. The provider establishes its mode independently of the request.
Providers must not emit the bearer in responses, progress, or stderr.

### response

Direction: plugin to host

Sent exactly once per request. Contains either a result or an error, never both.

**Success response:**

```json
{
  "type": "response",
  "result": { "passed": true, "gate_name": "inspect", "violations": [] },
  "request_id": "req_001"
}
```

**Error response:**

```json
{
  "type": "response",
  "error": {
    "code": "NOT_FOUND",
    "message": "task 456 not found",
    "details": { "entity_type": "tasks", "id": "456" }
  },
  "request_id": "req_001"
}
```

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `type` | string | yes | Always `"response"` |
| `result` | object | conditional | Present on success; absent on error |
| `error` | ProtocolError | conditional | Present on error; absent on success |
| `request_id` | string | yes | Must match the `request_id` of the originating request |

Exactly one of `result` or `error` must be present. If both are present, the host treats the message as an error. If neither is present, the host treats it as a successful response with a null result.

For `gates.evaluate` and `review.evaluate`, the result must echo the request's
nonempty `gate_name` exactly. See the
[gate evaluation contract](http-transport.md#same-gate-evaluation-stdio-vs-http) and the
[routed review request envelope](../../docs/architecture/gate-route-envelope.md).

### progress

Direction: plugin to host

Sent zero or more times between receiving a request and sending the final response. Used for long-running operations to report status to the caller.

```json
{
  "type": "progress",
  "percentage": 50,
  "message": "Analyzing code structure...",
  "request_id": "req_001"
}
```

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `type` | string | yes | Always `"progress"` |
| `percentage` | integer | yes | Completion estimate, 0-100 |
| `message` | string | yes | Human-readable status description |
| `request_id` | string | yes | The request this progress relates to |

Progress messages are informational; they do not affect the request outcome.

### shutdown

Direction: host to plugin

Sent once when the host wants the plugin to terminate.

```json
{
  "type": "shutdown"
}
```

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `type` | string | yes | Always `"shutdown"` |

The plugin should perform cleanup (flush buffers, close network connections, release resources) and exit with code 0. The host closes stdin immediately after sending this message. See the Timeout Semantics section for what happens if the plugin does not exit promptly.

## Components

Plugins declare their capabilities through the `components` list in the `init_response` message. Each component name corresponds to an interface the plugin implements:

| Component | Interface | Description |
|-----------|-----------|-------------|
| `gates` | GateProvider | AI-powered review evaluation (plan, code, design reviews) |
| `storage` | StorageProvider | CRUD operations against a backing data store |
| `resources` | ResourceProvider | Query and retrieval of project resources |
| `patterns` | PatternProvider | Process definition YAML files for workflows |
| `quest` | QuestProvider | Cognitive focus tracking sessions |
| `auth` | AuthComponent | Authentication flows (OAuth, token-based) owned by the plugin |
| `config` | ConfigProvider | Runtime configuration updates (e.g., token refresh) |
| `sync` | SyncProvider | Bidirectional data synchronization |
| `meta` | MetaProvider | Read-only embedded metadata (manifest, skill, workflow) |

### Component Activation

The host activates components based on configuration, not solely on what the plugin declares. The process is:

1. The plugin declares all components it *can* provide in `init_response.components`.
2. The host reads the user's plugin configuration (from `weft.yaml`) to determine which components to activate.
3. The host activates the intersection of declared and configured components.

If the plugin declares components not present in the host configuration, those components are ignored. If the configuration references components the plugin did not declare, the host logs a warning but does not fail.

### Message Routing

When the host sends a `request`, the `component` field determines which handler processes it. On the plugin side, a typical implementation maintains a registry of `ComponentHandler` objects keyed by component name:

```go
type ComponentHandler interface {
    HandleRequest(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error)
}
```

If a request targets a component the plugin does not handle, the plugin must return an error response with code `COMPONENT_NOT_AVAILABLE`.

### Meta Component

The `meta` component is an optional, read-only component that allows the host to request embedded metadata from the plugin over stdio. This eliminates the need for loose files on disk — the plugin binary itself carries its metadata and can serve it on demand.

Plugins declare `meta` support by including it in their manifest `components` section and in their `init_response.components` list. The host checks `ActiveComps["meta"]` before sending meta requests.

#### Methods

| Method | Description | Returns |
|--------|-------------|---------|
| `manifest` | Returns the plugin.json manifest content | JSON string (the raw manifest JSON) |
| `skill` | Returns the skill.md content for skill composition | JSON string (raw markdown with frontmatter) |
| `workflow` | Returns the default workflow YAML for extraction to disk | JSON string (raw YAML content) |

All three methods accept an empty `params` object (`{}`). The `result` value
must be a bare JSON-encoded string. Providers must encode the text directly as
the value of `result`.

The host enforces the existing string contract. A provider that sends
`{"content":"..."}` owns the handler fix in its own release. Accepting that
object at launch would create a public compatibility obligation and require
a sunset. The refusal tells plugin authors exactly what to send.

For `meta/skill` and `meta/workflow`, an empty string (`""`) means the provider
offers no skill or workflow, respectively. The host logs at DEBUG with the
plugin name and method, omits the skill contribution, and writes no file.

The meta decoder refuses other result shapes, including objects, numbers,
arrays, `null`, and malformed or missing result bytes. On extraction, the host
logs one WARN diagnostic and skips the skill contribution or workflow file.
The diagnostic is a `ProtocolError` with code `INVALID_RESULT`. Its details
identify the plugin, the method, and the expected result shape.

| Detail | Value |
|--------|-------|
| `error_kind` | `invalid_meta_result` |
| `plugin` | The plugin name |
| `method` | The qualified method, such as `meta/workflow` |
| `expected_shape` | `a JSON-encoded string` |

#### Host Behavior

- **`meta/skill`**: When generating the composite skill document, if a plugin has no `skill.md` file on disk, the host requests it via `meta/skill`. Falls back to no skill contribution if both disk and transport fail.
- **`meta/workflow`**: After plugin activation, if the plugin declares `meta`, the host queries `meta/workflow` and writes the returned YAML to `.weft/workflows/<plugin-name>.yaml` — but only if the file does not already exist. This preserves user customizations.
- **`meta/manifest`**: Reserved for future host inspection of the plugin's self-reported manifest. The host currently sends no requests for this method.

#### Example Exchange

```json
{"type":"request","component":"meta","method":"skill","params":{},"request_id":"meta-001"}
```

```json
{"type":"response","result":"---\nname: my-plugin\npriority: 50\n---\n\n# My Plugin\n\nInstructions here.\n","request_id":"meta-001"}
```

## Error Model

Errors are represented as ProtocolError objects within `response` messages. The plugin never sends a bare error string; all errors are structured.

### ProtocolError Structure

```json
{
  "code": "NOT_FOUND",
  "message": "task 456 not found",
  "details": {
    "entity_type": "tasks",
    "id": "456"
  }
}
```

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `code` | string | yes | Machine-readable error code (UPPER_SNAKE_CASE) |
| `message` | string | yes | Human-readable error description |
| `details` | object | no | Additional structured context for debugging |

The `code` and `message` fields are concatenated to form the Go `error` string as `"CODE: message"`.

### Standard Error Codes

| Code | Meaning | Retryable |
|------|---------|-----------|
| `COMPONENT_NOT_AVAILABLE` | Request targeted a component the plugin does not provide | No |
| `HANDLER_ERROR` | The component handler returned a non-protocol error | Depends on cause |
| `NOT_FOUND` | The requested entity does not exist | No |
| `INVALID_PARAMS` | Request parameters failed validation | No |
| `UNAUTHORIZED` | Authentication required or token expired | No (re-authenticate) |
| `PLUGIN_CRASHED` | Synthetic; injected by the host when the plugin process exits unexpectedly | No (plugin restart) |
| `TIMEOUT` | Synthetic; injected by the host when a request exceeds its context deadline | Yes (with backoff) |

Plugins may define additional domain-specific error codes beyond this list. All codes must use UPPER_SNAKE_CASE.

### Host-Generated Errors

Two error codes are never sent by the plugin itself; they are generated by the host transport layer:

- **`PLUGIN_CRASHED`**: When the plugin process exits (or stdout closes) while requests are pending, the host delivers this error to every pending request's response channel. The error message is always `"plugin process exited unexpectedly"`.
- **`TIMEOUT`**: When the context deadline for a request expires before the plugin responds, the host removes the request from the pending map and returns `context.DeadlineExceeded` to the caller. The plugin process is not killed; it may still be processing other requests.

### Malformed JSON Handling

If the host receives a line on stdout that is not valid JSON:

1. The line is silently skipped (no error is raised to any pending request).
2. No warning is logged to the caller. The read loop continues processing subsequent lines.
3. Plugins should write non-protocol output to stderr, not stdout.

## Progress Reporting

Plugins may send `progress` messages during long-running operations to give the caller visibility into execution status. Progress reporting is opt-in on both sides.

### Host Side

The caller attaches a `ProgressFunc` to the request context using `WithProgress`:

```go
ctx := plugin.WithProgress(ctx, func(message string) {
    fmt.Printf("Progress: %s\n", message)
})
resp, err := transport.Send(ctx, req)
```

The host's read loop inspects each incoming `progress` message, extracts the `request_id`, and routes it to the registered callback for that request. If no callback is registered (the caller did not use `WithProgress`), the progress message is written to the host's stderr as `[plugin] <message>`.

When the request completes (response received or context cancelled), the host automatically unregisters the progress callback.

### Plugin Side

The plugin sends progress messages to stdout between receiving a request and sending the final response:

```json
{"type":"progress","percentage":25,"message":"Loading data...","request_id":"req_001"}
{"type":"progress","percentage":75,"message":"Running analysis...","request_id":"req_001"}
{"type":"response","result":{"score":87.5},"request_id":"req_001"}
```

Progress messages with an empty `message` field are silently discarded by the host.

### Ordering Guarantees

Progress messages must arrive before the final response for a given `request_id`. Once the host receives a `response` for a request, any subsequent progress messages for that `request_id` are ignored because the callback has already been unregistered and the response channel removed from the pending map.

## Timeout Semantics

The protocol defines several timeout boundaries at different phases of the lifecycle:

| Timeout | Duration | Phase | Description |
|---------|----------|-------|-------------|
| Handshake timeout | 10 seconds | Handshake | Time from sending `init` to receiving `init_response` |
| Request timeout | Caller-controlled | Operation | Set via Go context deadline on the `Send` call |
| Shutdown grace period | 5 seconds | Shutdown | Time from sending `shutdown` to force-killing the process |

### Handshake Timeout

If the plugin does not send an `init_response` within 10 seconds of receiving `init`, the host:

1. Marks the plugin as failed (`StateFailed`).
2. Captures any stderr output for diagnostics.
3. Closes the transport (which kills the child process).
4. Logs the failure with the plugin name and any stderr content.

The plugin cannot recover from a handshake timeout; the host must re-spawn the binary to retry.

### Request Timeout

Request timeouts are governed by the Go `context.Context` passed to `Send`. When the context deadline expires:

1. The pending request is removed from the dispatch map.
2. The caller receives `context.DeadlineExceeded` (or `context.Canceled` if cancelled).
3. The plugin process continues running; it is not killed for a single timeout.
4. If the plugin eventually sends a response for the timed-out request, the response is silently discarded because no pending channel exists for that `request_id`.

### Shutdown Timeout

When the host calls `Close` on the transport:

1. A `shutdown` message is written to the plugin's stdin.
2. Stdin is closed (the plugin sees EOF on its input).
3. The host waits up to 5 seconds for the process to exit.
4. If the process has not exited after 5 seconds, the host sends SIGKILL to force termination.

### Scanner Buffer Limit

The stdout scanner uses a 1 MB buffer (`1024 * 1024` bytes). If a single line of output exceeds this limit, the scanner returns a buffer-overflow error and the read loop terminates. When the read loop terminates, all pending requests receive a `PLUGIN_CRASHED` error.

## Versioning

The protocol version is exchanged during the handshake. Both `init` and `init_response` carry a `protocol_version` field.

### Current Version

The current protocol version is `"1.1"`.

### Negotiation Rules

The host sends its protocol version in `init`. The plugin sends its protocol version in `init_response`. The host then compares the two values:

- **Exact match**: Proceed normally.
- **Mismatch**: The host logs a warning including the expected and received versions, the plugin name, but continues operation. This permissive behavior allows forward-compatible plugins to work with older hosts and vice versa during transition periods.

Future major version bumps may introduce strict rejection of incompatible versions.

### Version Evolution

Version numbers follow semantic versioning principles:

- **Patch** (1.0.x): Bug fixes in serialization or timing. Fully backward compatible. No negotiation changes.
- **Minor** (1.x.0): New optional fields added to existing message types, or new message types introduced. Old implementations ignore unknown fields and continue to work.
- **Major** (x.0.0): Breaking changes to message structure or semantics. Hosts and plugins with different major versions are incompatible and the host should reject the plugin during handshake.

### Runtime context

Protocol 1.1 adds the optional top-level request member `runtime_context`.
The final sender includes it only when both handshake versions advertise
major 1 and minor 1 or higher. Each stdio child negotiates independently.
A request sent to a 1.0 peer omits the member. Its method parameters are
unchanged. An upgraded receiver refuses an unnegotiated occurrence and
rejects duplicate or case-folded member names in the raw request.

The context carries the recipient identity, the active component owners and
lists of resolved provider records keyed by capability. The payload starts
at version 1 and is separately versioned from the request envelope. The
host stamps it at request admission, outside caller-supplied arguments.
Protected methods can require the context and refuse when it is unavailable.
Each capability list contains one winner by default. When every active
contributor for that name declares `composable: true`, it contains every
distinct active provider in descending discovery precedence (project,
user and installed tied, embedded, bundled), then ascending plugin ID and
component. Each entry binds `plugin_id`, `discovery_source` and `component`.
Component ownership stays singular. Mixed declarations refuse publication.
The host refuses oversized composable contexts at the 64 KiB V1 limit
without truncating the list. Consumers decide how to use the providers.
See [the request schema](schemas/request.json) for the payload shape.

## Security Considerations

### Process Isolation

Each plugin runs as a separate OS process. The host does not share memory with the plugin. Communication is restricted to the stdin/stdout/stderr pipes established at spawn time.

The plugin inherits the host process's user identity and file system permissions. The host does not currently sandbox the plugin's file system or network access beyond process-level isolation. Plugin authors are responsible for limiting their own scope of operations.

### Credential Handling

Plugins own their own authentication mechanisms. The host may pass
operator-supplied credential environment variables to a plugin only when the
plugin manifest explicitly declares credential consumption; otherwise the host
strips those variables from the inherited environment before spawning the
plugin. The host does not synthesize login sessions or push refreshed user
tokens into plugin transports.

Plugins must not write credentials to stdout or stderr. If a credential is
included in a `params` object (for example, an API key for a downstream
service), the plugin must treat it as sensitive and avoid logging it. Plugins
that persist refresh material are responsible for doing so inside their own
bounded context.

### Manifest Validation

Before spawning a plugin, the host validates its manifest against the full schema. This includes:

- Verifying the binary path resolves to an executable file within the plugin directory.
- Checking that all declared dependencies are installed (present in the set of loaded plugins).
- Confirming that required credentials (environment variables marked `required: true`) are present.
- Validating that the transport type is a supported value (`"stdio"` or `"http"`).

If any validation check fails, the plugin is not spawned and is marked as `StateFailed` with a descriptive error.

### Stderr Trust Boundary

The host captures plugin stderr for diagnostic purposes but does not parse it as protocol messages. This prevents a malicious or buggy plugin from injecting protocol-level commands through stderr. Only stdout is parsed as protocol data.

### Plugin Binary Resolution

The host resolves the plugin binary path using `ResolveBinary`, which looks for the binary relative to the plugin's installation directory. Absolute paths and PATH-based resolution are supported. The host does not execute binaries outside the expected locations without explicit configuration.
