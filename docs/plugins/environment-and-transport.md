# Plugin Environment Contract and Stdio Transport Protocol

This page is the canonical reference for plugin authors and contributors working on
the weft stdio plugin system. It documents the environment variables the host injects
into every plugin process, the stdio wire protocol, the heartbeat contract, and
the lifecycle invariants a plugin binary must satisfy. Every value here is sourced
from the implementation: `internal/plugin/plugin_env.go`, `internal/plugin/heartbeat.go`,
`internal/plugin/handshake.go`, `core/plugin/transport/`, and `cmd/weft-local/main.go`.

See `{{invoke "docs" "get" "topic" "bundled-plugins"}}` for the bundled packaging pipeline and
`{{invoke "docs" "get" "topic" "plugin-authoring"}}` for the manifest schema and bundle sections.

---

## Environment Contract

### Neutral Keys (Always Injected)

The shared host environment attachment injects exactly six neutral keys into
each attached stdio plugin subprocess, regardless of what the manifest declares. These are defined in `internal/plugin/plugin_env.go` as
`NeutralEnvKeys`:

| Key | Value injected by host | Plugin usage |
|-----|------------------------|--------------|
| `WEFT_PROJECT_ROOT` | Absolute path to the operator's project/checkout root; may be empty string when no project is active | Prefix for project-relative paths (config files, `.weft/` subdirectory) |
| `WEFT_DB` | Host-resolved SQLite store path for the receiving plugin/context. For the bundled `weft-local` plugin this is the SDLC/project store path, by default `<projectRoot>/.weft/sdlc.db`. It is **not** a universal database shared by all weft stores. | Pass directly to that plugin/context's storage layer; do not re-derive from `WEFT_PROJECT_ROOT`. Do not reuse it for an unrelated bounded-context store — those use their own sibling files. |
| `WEFT_PLUGIN_CONFIG` | JSON-encoded `ConfigSnapshot` blob for this plugin's config; may be empty string when the plugin declares no config | Unmarshal for plugin-specific settings (see `resolveExportEnabled` in `cmd/weft-local/main.go`) |
| `WEFT_WORKSPACE` | Opaque workspace name resolved by the host at attach time; empty when unbound | Optional plugin context; the plugin owns any mapping to its domain entities |
| `WEFT_STORE_ABSENT_READS` | Reserved host read policy; defaults to `0` | See [Selected Store Read Policy](#selected-store-read-policy) |
| `WEFT_ADHOC_ISSUER_INSPECTION` | Empty for ordinary startup; `verification-only-v1` only for the selected issuer-context inspection session | Honor before initialization: serve only the ad hoc v2 scope contract, without migration, enrollment, refresh or unrelated component startup; see [issuer context export](../architecture/adhoc-issuer-context.md) |

Empty values are injected when the host does not have a value so the plugin always
sees the key in its environment.

**Implementation note:** `BuildPluginEnvironment` in `internal/plugin/plugin_env.go`
constructs the `PluginEnvironment` struct, then `ApplyToTransport` calls `SetEnv` and
`UnsetEnv` on the transport before `Start()` is called. These six keys are the
_entire_ neutral contract — no domain-specific keys are ever added to this list.

### Selected Store Read Policy

`WEFT_STORE_ABSENT_READS` carries the host's policy for reads of the selected
`WEFT_DB` path. It expresses no entity or scope rule. `storepaths.EvaluateRead`
owns canonical-path identity and initialization-marker legitimacy for CLI reads,
MCP boot and the scheduler/worker loaders. `plugin.ApplySelectedStoreReadPolicy`
updates the selected path and policy in declarations and transport restart
snapshots before child startup, without changing workspace, config or credentials.

| Value | Read of an absent selected file |
| --- | --- |
| `0` (default), unset, or an unknown non-JSON value | weft-local evaluates the selected path at first use |
| `1` | Host-approved empty view for the initialized project's canonical path |
| `{"version":1,"refuse":"<host-composed message>"}` | Refuse this read with the supplied actionable message; open normally if the file exists |

The host composes an alternate-path refusal naming the resolved selection and the
project's canonical path. An uninitialized canonical selection includes the
`weft init` remedy. A versioned policy must have version 1 and a nonempty refusal
message. Malformed or unsupported versioned JSON yields an
`invalid selected-store read policy` refusal on absent reads. Direct Plugin
construction uses its supplied project root and options.

Auth App startup, workspace entity commands and one-shot daemon routing check the
local-consuming owner's selected path before starting the plugin. Persistent MCP
and scheduler and worker loaders can boot without opening the store. The weft-local
provider calls `storepaths.EvaluateRead` on first read even when no host decision
was supplied. Canonical absence returns a request-local empty view. Other missing
paths return the actionable refusal. If the file is present, the provider uses
SQLite's existing-file mode so a later disappearance cannot trigger creation.
The next request observes an intentional write or an externally created file.

A deliberate mutation opens the selected store, including an explicitly selected
alternate path. The provider gives preparatory reads the same write context.
Worker registration and lease mutations can open the store on first use. Worker
inventory, liveness, and cost summary use read admission before resolving an SQL
backend.

The key is excluded from the ambient allowlist and stripped in both enforce and
observe modes; only explicit transport injection supplies it. The installer
persists `WEFT_DB`, never this policy. No new protocol method or handshake field
is involved.

### Workspace Binding Snapshot

The host owns directory-to-workspace binding names. Git checkouts, linked worktrees
and detached-HEAD worktrees share their repository's common Git directory identity.
Non-Git directories use the nearest bound ancestor. The plugin receives only the
name: it never opens the host bindings file or interprets repository identity.
The host does not interpret project identifiers, scope policy or refusal rules.
Workspace names pass the neutral-context admission test in ADR 0018; this amendment
is not precedent for domain keys.

The name is resolved once at attach time, before plugin loading. A CLI invocation
uses its cwd; a persistent MCP host, daemon scheduler or worker uses its project
root. MCP calls carry no caller cwd: one daemon serves the workspace of its
`WEFT_PROJECT_ROOT`. Worktrees agree through the common Git directory. There is no
per-call override. A rebind takes effect on the next CLI invocation or daemon restart.

Recovery and reload replay the attached name without reading binding state again,
even if the bindings file has since become unreadable or corrupt. Lookup errors
surface during boot/attachment (app boot error or CLI/daemon command error), never
as a new crash-recovery dependency. The host explicitly sets the key, including an
empty value when unbound, in both enforce and observe modes; ambient
`WEFT_WORKSPACE` never supplies the value and is excluded from the ambient allowlist.

Binding-file read or JSON errors and errors identifying the current directory
remain boot/attach errors, including for `weft workspace` commands. Identity errors
name the directory, include Git's diagnostic when available, and explain how to
repair metadata, permissions or trusted `safe.directory` configuration. A missing
or empty bindings file retains the unbound fast path.

Individual invalid or unresolvable other records are skipped with a warning naming
only their stored path and workspace name (visible with `-v` or
`WEFT_LOG_LEVEL=warn`). If a skipped record could match the
current directory, resolution returns unbound instead of selecting another
workspace. In a Git checkout, an unknown legacy identity prevents ancestor fallback; a separately
established repository match can still succeed. No record lookup is added to
recovery. Repair an individual record from a healthy directory with
`weft workspace unbind --path <stored-path>`: the path matches the stored string
exactly, and the target's Git identity is not read. Whole-file corruption requires
file repair; removing one blank-name record also requires that no other blank-name
records remain, because writes reject blank names.

Resolution checks stored paths, then stored common Git directories, before probing
legacy records. A cheap match does not probe other legacy repositories or detect
hidden conflicts in those records. Legacy identity results, including errors, are
memoized for the process lifetime. Re-running `weft workspace bind <name>` upgrades
a legacy record by storing its common Git directory. A new CLI invocation or daemon
restart observes repaired legacy records.

A workspace name and a plugin store are independent context values. The bundled
local plugin keeps its per-checkout store model: sharing a workspace name does not
share rows between stores. To read the same workspace assignments from a worktree,
pass the same explicit `--db <store-path>` as the main checkout. A different store
with no assignments refuses scoped reads with `WORKSPACE_SCOPE_REQUIRED`; it does
not return an empty success. The plugin alone decides membership and read scope.

### Login name

Set the optional top-level boolean `consumes_login_name: true` in plugin.yaml
or `"consumes_login_name": true` in plugin.json to receive the host's login
names. The host passes each nonempty `USER` and `LOGNAME` independently to
the entire stdio process. It leaves missing or empty names unset and never
derives one from the other. With the declaration omitted or false, enforce
mode strips both names. Observe mode retains ordinary ambient inheritance
and logs which keys enforcement would drop.

These labels convey no authentication authority. The declaration is independent
of `consumes_credentials` and has no effect on HTTP transport. Crash recovery
replays saved login settings for declaring plugins. Undeclared plugins in
observe mode inherit the current ambient names on each start. Explicit
plugin reload reads the new
declaration and resolves login names again. The bundled weft-local plugin
opts in for verification commands.

### Credential Keys (Declared-Only)

Credential environment variables (`WEFT_API_TOKEN`, `WEFT_AUTH_TOKEN`,
`WEFT_REFRESH_TOKEN`, `WEFT_API_KEY`, `WEFT_TENANT_ID`, `WEFT_TASK_TOKEN`) are **not** in the neutral
contract. The host enforces least-privilege:

- If the manifest sets `consumes_credentials: true`, the loader passes current credential
  env-var values into the plugin process.
- Otherwise, the loader explicitly strips those keys from the inherited `os.Environ()`
  snapshot by calling `UnsetEnv` for each one. A plugin that does not declare
  `consumes_credentials` cannot accidentally receive operator tokens that happen to
  be set in the host's shell environment.

**Manifest declaration:**

```yaml
name: my-plugin
version: 1.0.0
transport: stdio
binary: bin/my-plugin
consumes_credentials: true   # opt in only when the plugin calls a remote API as the operator
```

Most plugins should omit `consumes_credentials` (it defaults to `false`). Only
plugins that call a remote API on the operator's behalf need it.

### Scoped executor credentials

`WEFT_TASK_TOKEN` belongs to the shared declaration-gated credential inventory,
not the ambient allowlist or neutral keys. Only consuming stdio plugins receive
it. A consuming provider selects it before any profile/session initialization;
presence forbids profile reads, writes, refresh and fallback to operator tokens.
Its opaque text must match `[A-Za-z0-9._-]{8,8192}` exactly; present-empty and
invalid values are refused without echoing them.

Supervisors use `weft auth exec --scope-id <reference> --subject-id <executor> -- <program>`
to request and hand off a credential through the child's environment,
without stdout, argv or disk delivery. The selected storage owner may advertise
`storage:execution-credential-v1`. HTTP task-token use is explicitly unsupported;
HTTP `token_env` references to any shared credential key also require
`consumes_credentials` before lookup. Full codecs, refusal shapes, provider
obligations and secrecy rules are in
[the execution credential contract](../architecture/execution-credentials.md).

### Ambient Environment Allowlist

Beyond the host-injected keys (neutral, declared login names and declared credentials), a plugin
subprocess also inherits ambient environment variables from the host process.
For defense-in-depth the host can construct the child environment from an
**explicit allowlist** of generic infrastructure keys instead of inheriting the
host environment wholesale. This behaviour is selected by the host env var
`WEFT_PLUGIN_ENV_MODE`:

| Mode | Value | Behaviour |
|------|-------|-----------|
| Enforce (default) | `enforce` (or unset) | The child env is built from the allowlist intersected with the host env, plus the host-injected keys. All other ambient keys are dropped. |
| Observe | `observe` | Opt-in escape hatch: the child inherits the host environment except reserved host-only policy keys. The host additionally logs, once per spawn, which ambient keys **would be dropped** under enforcement. Behaviour-neutral. |

An unrecognised value defaults to `enforce` (fail-closed). The variable is read
by the **host** only; the plugin binary never sees it.

**The allowlist** (generic infrastructure only — no credentials, no domain
vocabulary; the canonical list lives in `internal/plugin/plugin_env_allowlist.go`
as `PluginEnvAllowlist`):

<!-- weft:generated id=plugin-env-allowlist -->
`HOME`, `LANG`, `LC_ALL`, `LC_CTYPE`, `PATH`, `SYSTEMROOT`, `TEMP`, `TMP`, `TMPDIR`, `TZ`, `USERPROFILE`, `WEFT_ADHOC_AUTHORITY_ROOT`, `WEFT_BUNDLED_PLUGIN_CACHE`, `WEFT_GATE_SCRIPT_ROOT`, `WEFT_HEARTBEAT_INTERVAL`, `WEFT_HEARTBEAT_MAX_MISSES`, `WEFT_LOG_FILE`, `WEFT_LOG_LEVEL`, `WEFT_NO_KEYCHAIN`, `WEFT_REVIEW_MAX_BYTES`, `WEFT_RUNTIME_DIR`.
<!-- /weft:generated id=plugin-env-allowlist -->

`WEFT_ADHOC_AUTHORITY_ROOT` selects the persistent parent of ad hoc issuer
directories. Plugins that launch `weft adhoc enroll` must preserve this setting
unchanged and remove `WEFT_DB` from the child environment. If the launcher
cannot preserve the setting, stop before launching the command. Never retry
with the override removed. The host validates the path during
[enrollment](../architecture/adhoc-issuer-context.md#preferred-enrollment-path).

`WEFT_RUNTIME_DIR` and `WEFT_BUNDLED_PLUGIN_CACHE` are non-secret path settings;
they also survive the bounded replacement environment used by repository doc
generators. `WEFT_NO_KEYCHAIN` is a non-secret switch that tells a plugin to keep
its session in a file-backed store instead of the OS keychain, for hosts with no
keychain session such as an SSH login to macOS or a CI container.
`WEFT_REVIEW_MAX_BYTES` is a non-secret size limit: weft-local's code review reads
it as the override for its in-memory review byte cap (default 50 MiB), so a large
repository can raise the cap without the setting being dropped at the spawn
boundary.

Credential keys are **deliberately excluded** from the ambient allowlist — they
reach a plugin only via explicit injection gated by `consumes_credentials`,
never via ambient inheritance. The credential strip (`UnsetEnv`) still runs in
both modes as a backstop, so the credential boundary is unaffected by the env
mode.

**Migration path.** The audit window has passed and the default is now enforce.
Operators who need the old behaviour can set `WEFT_PLUGIN_ENV_MODE=observe` and
inspect the per-spawn audit records:

```
WEFT_LOG_LEVEL=info weft <command> 2>&1 | grep 'plugin env audit'
```

Each record names (key names only, never values) the `would_drop` keys for that
spawn. Once you have confirmed that none of your plugins rely on an ambient key
outside the allowlist (add any genuinely-required infrastructure key to
`PluginEnvAllowlist` first), remove the observe override so the default enforce
mode drops the rest.

### Heartbeat Tuning Keys

These env vars are read by the host's heartbeat dispatcher at startup and override
the compiled defaults:

| Key | Format | Default | Minimum | Maximum |
|-----|--------|---------|---------|---------|
| `WEFT_HEARTBEAT_INTERVAL` | Go duration string (e.g. `"30s"`, `"500ms"`) | `10s` | `100ms` | `60s` |
| `WEFT_HEARTBEAT_MAX_MISSES` | Integer | `3` | `1` | (none) |

Values outside the bounds are clamped and a `Warn`-level slog event is emitted.
Values that cannot be parsed fall back to the default with a `Warn` log.
These keys are read by the _host_ (not the plugin binary); the plugin does not need
to handle them.

### DB Path Resolution (Plugin Side)

`WEFT_DB` names the SQLite store for the plugin/context receiving it — **not** the
host's universal database. The bundled `weft-local` plugin treats it as the
SDLC/project store path and resolves that store in this priority order (from
`cmd/weft-local/main.go::resolveDBPath`):

1. `WEFT_DB` — operator-explicit override; use verbatim if non-empty.
2. `WEFT_PROJECT_ROOT` — derive `$WEFT_PROJECT_ROOT/.weft/sdlc.db` if non-empty.
3. Fallback — `~/.weft/sdlc.db` via `os.UserHomeDir()`.

Always prefer `WEFT_DB` when it is set; the host has already resolved the correct
SDLC/project store path and injected it so the plugin and host open the same file.

Local storage is partitioned one SQLite DB per bounded context: `weft-local` owns
`sdlc.db`; core owns `quest.db` (focus tracking) and `daemon.db` (escalations).
Each is its own file — a plugin must **not** open `WEFT_DB` as the store for an
unrelated bounded context; derive that context's own filename from the shared
`.weft` base directory. The core quest store resolves beside the effective
SDLC/project store (`filepath.Dir(WEFT_DB)` when `WEFT_DB` is set, otherwise
`$WEFT_PROJECT_ROOT/.weft`); the daemon store resolves at
`$WEFT_PROJECT_ROOT/.weft/daemon.db` (its plugin-side writer keys off the project
root). The host centralizes this resolution in `internal/storepaths`.

---

## Stdio Transport Protocol

### Overview

The host communicates with every stdio plugin over the plugin's `stdin` / `stdout`
pipes using **newline-delimited JSON**. Each frame is a single JSON object terminated
by `\n`. The implementation lives in `core/plugin/transport/` (the shared contract
package) and `internal/plugin/` (the host-side transport logic).

Transport success means the plugin answered; it does not establish that an
arbitrary remote mutation is durable. Anything granting further authority must
rely on a typed receipt or authoritative readback. Host callers allocate a fresh
request ID for every invocation; delayed responses must not satisfy later calls.
Domain admission/effect keys remain stable independently of transport IDs.

The framing is defined in `core/plugin/transport/frame.go`:
- Shared reader limit: **16 MiB (16,777,216 bytes)**, defined by
  `transport.DefaultMaxFrameBytes`, overridable per reader with `WithBuffer`.
  The limit counts encoded JSON bytes, including escaping, and excludes the LF
  or CRLF terminator. Exactly-limit frames are accepted. Host and bundled plugin
  readers use the same default in both directions, including the init handshake.
- Encoding: UTF-8 JSON, no BOM, exactly one object per line.
- Oversized lines are discarded through their newline with bounded memory. The
  shared Reader returns a typed `FrameSizeError` (`FRAME_TOO_LARGE`) and can read
  the next frame. It never accumulates the rest of an oversized payload.
- The host checks encoded request size before registering a pending request or
  writing any bytes. The shared Writer itself remains uncapped; a peer's reader
  enforces its own configured limit. The bundled plugin replies to oversized
  post-init requests with `FRAME_TOO_LARGE`, preserving an unambiguous request ID
  when available, and continues serving. Oversized init frames fail startup.

For an oversized response with an unambiguous root-level `type` and `request_id`,
only the matching pending request receives `FRAME_TOO_LARGE`. Identifiable orphan
responses and oversized progress frames do not complete another request. Errors
name the limit and include `limit_bytes`, `observed_bytes`, and `direction`.

If routing cannot be trusted (for example missing, duplicate, malformed, or
excessively large routing fields), the host conservatively refuses **all requests
pending when that line has finished draining** with `FRAME_TOO_LARGE`. These
errors additionally carry `correlation: "unavailable"` and `affected_requests`.
This includes calls without deadlines; none of that pending snapshot remains
waiting. Later requests use the same session, and late replies are ignored.
A frame-size refusal by itself does not retire the stream or authorize restart
or replay. A refusal returned from the response arm remains `FRAME_TOO_LARGE`,
including the existing affected-pending snapshot rule. Only queued successful
responses take precedence over deadline resolution: when the deadline arm wins,
a queued error (including `FRAME_TOO_LARGE`) does not qualify. Confirmed exit is
`PLUGIN_CRASHED` with retirement/latching; otherwise the existing deadline/timeout
result applies. Active commands are never replayed or restarted.
A response refusal does not establish that backend effects were rolled back;
callers must reconcile uncertain operations before retrying.

Recovery requires reaching the newline or EOF. A peer that stalls mid-line or
streams forever without a delimiter can still block a caller without a deadline;
use cancellation/deadlines and explicit teardown for that case. Real EOF continues
to fail remaining pending calls through the existing crash policy. Out-of-tree
plugins must adopt the shared Reader update to accept the raised request limit
and implement recoverable request handling; an older peer may retain its old
limit. No protocol version or message-schema change negotiates a larger limit.

Plugin `stderr` is **not** part of the protocol. It is captured separately; see
the [Stderr Capture Model](#stderr-capture-model) section.

### Message Types

All frames carry a `type` field. The full set from `core/plugin/transport/envelope.go`:

| Type | Direction | Purpose |
|------|-----------|---------|
| `init` | host → plugin | First frame after spawn; carries `protocol_version` and `capabilities` |
| `init_response` | plugin → host | Plugin identity and supported components; completes the handshake |
| `request` | host → plugin | Invoke a method on a component; carries `component`, `method`, `params`, `request_id` |
| `response` | plugin → host | Result or error for a `request`; carries `result` or `error`, same `request_id` |
| `progress` | plugin → host | In-flight progress update for a long-running request; carries `percentage`, `message`, `request_id` |
| `shutdown` | host → plugin | Graceful shutdown signal; plugin should flush and exit |

### Handshake Sequence

After spawning the plugin binary the host performs a synchronous handshake before
starting the normal request/response read loop. The timeout for this handshake is
**10 seconds** (defined as `DefaultHandshakeTimeout` in `core/plugin/transport/handshake.go`).

```
Host                              Plugin
  |                                  |
  |--- init -----------------------> |   {"type":"init","protocol_version":"1.0","capabilities":{"protocol.request":true,"protocol.heartbeat":true,"protocol.shutdown":true}}
  |                                  |
  |<-- init_response -------------- |   {"type":"init_response","name":"...","version":"...","components":[...],"protocol_version":"1.0"}
  |                                  |
  |  [version negotiation]           |
  |  [start read loop]               |
```

**`init` fields:**
- `protocol_version`: `"1.0"` (defined as `ProtocolVersion` in `core/plugin/transport/handshake.go`)
- `capabilities`: `{"protocol.request": true, "protocol.heartbeat": true,
  "protocol.shutdown": true}` — protocol-level framing tokens, not component
  names. Component IDs such as `gates` and `storage` are plugin-owned opaque
  strings and are not enumerated by the host. `DefaultHostCapabilities` in
  `core/plugin/transport/handshake.go` is the source of truth. The old
  component-name values (`gates`, `resources`, and `storage`) are no longer
  advertised; a plugin that checked those keys should treat their absence as
  equivalent to the old present-and-`true` value. The framing protocol is
  unchanged, and capability-map keys do not participate in version negotiation.

**`init_response` fields:**
- `name`: plugin manifest name
- `version`: plugin manifest version
- `components`: list of component names the plugin serves (e.g. `["tools","gates","storage"]`)
- `protocol_version`: the protocol version the plugin understands

**Version negotiation** (`Negotiate` in `core/plugin/transport/handshake.go`) is
currently permissive: any version mismatch is logged at `Warn` level but does not
fail the handshake. Strict-mode rejection is reserved for a future protocol version.

If the plugin does not send `init_response` within 10 seconds, or exits before sending
it (indicated by `io.EOF` on stdout), the host closes the transport and returns an error.
Callers must not start the read loop after a handshake timeout.

### Which plugins are handshaked (boot activation)

The host does **not** handshake every discovered plugin. At startup,
`bootStdioPlugins` first reconciles component ownership, then considers only stdio
plugins that have not already failed and own at least one component in the
post-reconciliation ownership snapshot. The predicate is **owned after
`Reconcile`, not declared**: `Manifest.EnabledComponents()` exists, but it is not
the boot predicate. A plugin can declare components yet be skipped after losing all
of them to higher-precedence providers.

An asset-only plugin declares no runtime components and is also skipped, while its
assets remain available through a separate discovery path. Activating one would
spawn its `binary` — often the `binary: weft` placeholder, which points at the host
itself. The host's normal non-protocol stdout violates invariant #5 and produces a
`parsing init response: invalid character …` boot error on every command. See
[Boot Activation & Store-Safety Contract](../architecture/boot-and-store-safety.md)
for the complete activation and storage-safety rules.

### Request / Response Envelope

All requests carry:

```json
{
  "type": "request",
  "component": "tools",
  "method": "handle",
  "params": { ... },
  "request_id": "550e8400-e29b-41d4-a716-446655440000"
}
```

All responses carry the same `request_id`:

```json
{
  "type": "response",
  "result": { ... },
  "request_id": "550e8400-e29b-41d4-a716-446655440000"
}
```

Error responses use `error` instead of `result`:

```json
{
  "type": "response",
  "error": {
    "code": "NOT_FOUND",
    "message": "item not found",
    "details": {}
  },
  "request_id": "550e8400-e29b-41d4-a716-446655440000"
}
```

The `details` map is optional. `code` is a machine-readable error token;
`message` is a human-readable description.

### Workspace upload result

The `workspace.upload` request carries `task_id` and `workspace_path`. A successful
result can carry `provider_options` alongside the existing `object_path` and
`sha256` fields. Omit the member or send an empty object to supply no options.
This is an additive member of the existing result and uses the same protocol
version. A workspace-upload provider that requires delivery must use a host
that supports the member.

The host accepts a JSON object with nonempty UTF-8 string keys and UTF-8 string values.
It refuses duplicate keys, case-folded aliases, null and other non-string
values. The inclusive limits are 64 entries, 128 UTF-8 bytes per key,
16 KiB per value, and 64 KiB for each of the original and queue-encoded options
objects. The queue-encoded limit includes JSON escaping. The merged object
also satisfies the entry and encoded size limits. Bad shape, size or key
collisions cause an `INVALID_PARAMS` refusal with kind
`workspace_upload_options_invalid`.

On fresh enqueues, the same entry, key, value and queue-encoded size limits
apply to caller options from `--provider-options` or `provider_options`.
The host checks the coerced string map before preparing the dispatch.
Empty keys, invalid UTF-8, case-folded key aliases and exceeded bounds cause
an `INVALID_PARAMS` refusal with kind `provider_options_invalid`.
Replay uses the journaled request without revalidating its options.

Push dispatch merges disjoint keys into `contract.provider_options`.
An uploader key matching a caller option or a host-owned dispatch field
under case folding causes a refusal. The workspace-upload provider owns
the meaning of these strings. The host keeps them with the corresponding
artifact URI and checksum, and suppresses free-form stdio diagnostics for
the upload. Providers keep option keys and values out of diagnostics.

### Delegated gate requests

The host offers `protocol.delegated_gate_credential_v1` in `init.capabilities`.
A supporting child acknowledges it with `delegated_gate_credential_v1: true`
in `init_response` only when offered. The base protocol stays at 1.0, and an
older peer exchanges ordinary frames. Each restarted child must negotiate
again.

A stdio provider opts in with `components.<component>.delegated_gate_methods`.
Each entry names one method and a nonempty list of exact gate names. The host
reads the selected owner's declaration. For a declared call on a live held
pool lease, the host adds the optional top-level
`execution_credential` object with `task_id` and `token`. This field is private
to the invocation and separate from `params`. Use the shared stdio codec and
`ValidateTaskToken` policy. The bearer is never put in argv, a plugin environment
variable, or an HTTP request by the host transport.

A declaring pool invocation without a live eligible bearer fails with
`UNAUTHORIZED` and `details.error_kind = "worker_session_unavailable"`.
A declared invocation without a pool acquisition uses the ordinary request
frame with the field omitted. In session mode, the provider authenticates
through its own session. In worker mode, the provider uses the request bearer
exclusively and applies the same refusal when it is absent or rejected.
The provider determines its mode independently of the frame. A live pool
invocation requires a child that negotiated the extension. Ordinary requests
can use a child that has not negotiated it. HTTP and embedded transports do
not carry this extension.

### Heartbeat Protocol

The host sends periodic heartbeat pings to detect stalled or crashed plugins. The
ping uses method name `plugin.ping` on component `plugin` — both defined as
`MethodPing` in `core/plugin/transport/heartbeat.go`.

Default heartbeat parameters (source: `internal/plugin/heartbeat.go` and
`core/plugin/transport/heartbeat.go`):

| Parameter | Default | Environment override |
|-----------|---------|---------------------|
| Interval | `10s` | `WEFT_HEARTBEAT_INTERVAL` |
| Per-ping timeout | `5s` | (not overridable; derived from `DefaultPingTimeout`) |
| Consecutive miss threshold | `3` | `WEFT_HEARTBEAT_MAX_MISSES` |
| Latency gauge window | `10` samples | (not overridable) |

A ping is a normal `request` frame:

```json
{
  "type": "request",
  "component": "plugin",
  "method": "plugin.ping",
  "params": {},
  "request_id": "heartbeat-1"
}
```

The expected response:

```json
{
  "type": "response",
  "result": {
    "timestamp": "2026-06-05T21:00:00.000000000Z"
  },
  "request_id": "heartbeat-1"
}
```

`timestamp` must be an RFC3339Nano UTC string (`time.RFC3339Nano`). The helper
`transport.NewPingResponse(now)` generates a correctly-formatted response.

**Implementing the ping handler** — the plugin server must register a handler for
`component="plugin"`, `method="plugin.ping"` and return a `PingResponse`. In the
`pluginserver` package this is wired by the dispatcher automatically for plugins
using `pluginserver.NewServer`. A plugin that implements its own server must handle
this method or the host will report consecutive heartbeat misses and trigger the
unhealthy hook.

**Structured log fields** emitted by the host on each ping:

| slog field | Success value | Miss value |
|------------|---------------|------------|
| `plugin` | plugin name | plugin name |
| `latency_ms` | round-trip ms | round-trip ms |
| `missed` | `false` | `true` |
| `consecutive_miss_count` | `0` | count of consecutive misses |

On miss: `Warn`-level event `"plugin heartbeat missed"`. On threshold breach:
`Error`-level event `"plugin unhealthy: consecutive missed heartbeats exceeded threshold"`.

### Idle-Only Restart Policy

The `IdleRestartPolicy` (source: `internal/plugin/transport_stdio_lifecycle.go`)
implements `PluginUnhealthyHook` with these semantics:

- **Idle** (`activeRequests == 0`): triggers a single restart attempt via
  `RecoverableTransport.restartIdle()`. On restart failure or if max restarts
  (default `3`) are exceeded, the plugin is marked permanently failed.
- **Active** (`activeRequests > 0`): does not restart. The plugin is immediately
  marked failed and all subsequent `Send` calls return `PLUGIN_CRASHED`.

This means a heartbeat failure during an in-flight command is treated as a fatal
crash, not a transient glitch. Design long-running plugin commands to complete
within a reasonable time relative to the heartbeat timeout (`5s`) to avoid false
positives.

### Shutdown

The host sends a `shutdown` frame before closing the plugin's stdin pipe:

```json
{"type":"shutdown"}
```

After sending the frame the host waits up to **5 seconds** (`DefaultShutdownTimeout`
in `core/plugin/transport/handshake.go`) for the plugin process to exit. If the
process does not exit, the host sends `SIGTERM` on POSIX or `os.Kill` on Windows
(`internal/plugin/signal_{unix,windows}.go`), waits another **500 ms**, then sends
the final hard kill. `DefaultTerminateGracePeriod` in
`core/plugin/transport/handshake.go` is the source of truth for that grace period.

Plugin binaries should drain pending work and call `os.Exit(0)` when they receive
EOF on stdin or the `shutdown` message, whichever comes first.

### Host-Mediated Interactive Login

Interactive login is driven by the host because a plugin subprocess has no access
to the operator's TTY — its `stdin` and `stdout` are the transport pipes.
`PluginAuthClient.Login` no-ops when a valid session already exists. Otherwise it
requires a non-nil output and a terminal; if either is absent, it returns:

```text
interactive browser login requires a terminal; run `weft auth login` from a terminal, or use `weft auth login --token <token>`
```

The host calls `login_begin` with no params. Any optional parameters a plugin may
define are therefore not exercised by this host. The response carries `login_url`,
`session_handle`, and optional RFC3339 `expires_at`; the host rejects an empty
`login_url` or `session_handle`.

Before displaying or opening the plugin-supplied URL, the host accepts only
`http`/`https` URLs with a non-empty host. This prevents a compromised or buggy
plugin from inducing the host to print or launch a `file://`, `javascript:`, or
other non-web URL. Opening the browser is best-effort: failure prints a message and
the flow continues.

The host then calls `login_complete` with `{session_handle}` and decodes the result
as the existing `Session` JSON. If `login_begin` is unavailable, it falls back to
the legacy `login` method only for `METHOD_NOT_FOUND`, `NOT_FOUND`,
`COMPONENT_NOT_AVAILABLE`, or `UNKNOWN_METHOD`, plus `HANDLER_ERROR` messages that
contain either `unknown auth method` or `unknown method` after lowercasing. A real
`login_begin` failure must not match this set and therefore never silently enters
the legacy path.

---

## Stderr Capture Model

The host admits a delegated gate bearer to the existing literal inventory
before writing its request frame. Error details, progress and stderr share
that inventory. Worker structured logging and detached capture see the
admitted value before the provider can emit it, including for late diagnostics.
Providers must keep credentials and reversible encodings out of output.

Plugin `stderr` output is captured by the host's transport and routed to the host's
structured log stream. From `internal/plugin/transport_stdio.go`:

- A background goroutine reads every line from the plugin's stderr pipe.
- Each line is emitted as a `Debug`-level slog event with fields:
  - `plugin`: the plugin's manifest name
  - `source`: `"stderr"`
  - `line`: the raw stderr text
- Lines are also retained in a **64 KB ring buffer** (`maxCapturedStderrBytes`). It
  is a ring, not append-only: once the retained bytes reach 64 KB, the **oldest**
  lines are evicted and the **most recent** 64 KB are kept (newest-wins). For crash
  diagnostics the last lines a plugin printed before dying — the panic/fatal output —
  are the most useful, so the capture preserves the tail rather than the head. A
  single line longer than the cap is truncated to its trailing 64 KB. The buffer is
  accessible via `StdioTransport.Stderr()` for diagnostics on crash.

**Inspecting plugin stderr in the host log stream:**

When running weft with a debug-level logger, plugin stderr lines appear as:

```
level=DEBUG msg="plugin stderr" plugin=weft-local source=stderr line="..."
```

To surface stderr during development, run:

```bash
WEFT_LOG_LEVEL=debug weft <command>
```

and filter for `source=stderr` or the specific plugin name.

Plugin binaries should write structured diagnostics to stderr (plain text or JSON)
rather than stdout, which is reserved for the protocol frames. Any write to stdout
that is not valid newline-delimited JSON (or arrives outside the expected
request/response sequence) is skipped by the host's frame reader and may silently
corrupt the protocol stream. Use stderr for all diagnostic output.

---

## Worked Examples

### 1. Declare env requirements in the manifest

A plugin that reads project root and config, but does **not** need operator
credentials:

```yaml
name: my-plugin
version: 1.0.0
description: "Example plugin"
transport: stdio
binary: bin/my-plugin
# consumes_credentials omitted → defaults to false
# WEFT_PROJECT_ROOT, WEFT_DB, WEFT_PLUGIN_CONFIG, WEFT_WORKSPACE, WEFT_STORE_ABSENT_READS, WEFT_ADHOC_ISSUER_INSPECTION are always injected
```

A plugin that calls a remote API on the operator's behalf:

```yaml
name: my-remote-plugin
version: 1.0.0
transport: stdio
binary: bin/my-remote-plugin
consumes_credentials: true   # host will forward WEFT_API_TOKEN etc.
```

### 2. Implement the ping handler

Using the `pluginserver` package (the recommended approach — used by `weft-local`):

```go
// pluginserver.NewServer registers the plugin.ping handler automatically.
// No additional code is needed.
server := pluginserver.NewServer("my-plugin", Version, components, registry)
return server.Serve(os.Stdin, os.Stdout)
```

For a custom server that reads frames directly, respond to any request with
`component="plugin"` and `method="plugin.ping"`:

```go
import (
    "encoding/json"
    "time"

    "wefthq.dev/weft/core/plugin/transport"
)

func handlePing(requestID string, w *transport.Writer) error {
    // transport.Response.Result is json.RawMessage, so marshal the payload first.
    result, err := json.Marshal(transport.NewPingResponse(time.Now()))
    if err != nil {
        return err
    }
    return w.WriteFrame(transport.Response{
        Type:      transport.TypeResponse,
        RequestID: requestID,
        Result:    result,
    })
}
```

The `transport.NewPingResponse(time.Now())` helper returns
`PingResponse{Timestamp: now.UTC().Format(time.RFC3339Nano)}`.

### 3. Inspect plugin stderr in the host log stream

Run any weft command with debug logging enabled:

```bash
WEFT_LOG_LEVEL=debug weft tasks list --project-id <project-id> 2>&1 | grep 'source=stderr'
```

Each line written by the plugin binary to its own stderr appears in the host's
log as:

```
level=DEBUG msg="plugin stderr" plugin=weft-local source=stderr line="<plugin output>"
```

To capture the buffered stderr from a crashed plugin in a test:

```go
rt := plugin.NewRecoverableTransport(binaryPath, plugin.DefaultRecoveryConfig())
// ... perform operations ...
captured := rt.Stderr()  // most recent 64 KB of stderr (ring buffer, newest-wins)
```

---

## Lifecycle Invariants

These rules apply to all stdio plugins:

1. **Startup**: the plugin must write `init_response` to stdout within **10 seconds** of
   receiving `init` on stdin. Any output before `init` arrives is a protocol error.
2. **Heartbeat**: the plugin must respond to `plugin.ping` within **5 seconds**. Three
   consecutive timeouts trigger the unhealthy hook (idle restart or active fail).
3. **Crash during command**: an unanswered request receives `PLUGIN_CRASHED` when
   the plugin exits, even for exit zero, with retirement/latching and no active
   command restart or replay. A complete, decoded, correlated successful response
   already queued for this invocation takes precedence over a coincident deadline
   or later exit. Error responses remain failures. The exited stream cannot accept
   new work; existing idle-only recovery applies after active calls unwind.
4. **Shutdown**: on receiving `shutdown` (or EOF on stdin), the plugin must flush and exit
   within **5 seconds**, or the host will `SIGTERM` then `SIGKILL`.
5. **Stdout is protocol-only**: the plugin must write only well-formed newline-delimited
   JSON frames to stdout. Diagnostic output must go to stderr.
6. **Stderr is advisory**: the host captures stderr but does not interpret it as protocol.
   Crash diagnostics in stderr are available via `StdioTransport.Stderr()`.

Metadata writes and auth browser opening/`login_complete` check the context before
starting follow-on work. If skipped, successful retrieval/setup remains reported
through the existing logger/output writer; setup without a returned session does
not mean authenticated. A failed or short skip-status write is a reporting error
preserving setup evidence, not a transport failure, and the CLI exits nonzero.
A real late token-login success still reports authentication; if its context is
done, MCP skips capability/tool-catalog refresh and explicitly says availability
was not refreshed, without claiming new tools are available. No follow-on retry
is implied by any of these outcomes.

---

## See Also

- `{{invoke "docs" "get" "topic" "plugin-authoring"}}` — manifest schema, bundle sections, tools, entities
- `{{invoke "docs" "get" "topic" "bundled-plugins"}}` — how host-bundled plugins are materialized and ranked
- [`core/plugin/transport/doc.go`](../../core/plugin/transport/doc.go) — wire-protocol contract package
- [`internal/plugin/plugin_env.go`](../../internal/plugin/plugin_env.go) — `NeutralEnvKeys`, `BuildPluginEnvironment`
- [`internal/plugin/heartbeat.go`](../../internal/plugin/heartbeat.go) — `HeartbeatDispatcher`, env var parsing
- [`internal/plugin/transport_stdio_lifecycle.go`](../../internal/plugin/transport_stdio_lifecycle.go) — `IdleRestartPolicy`
- [`internal/plugin/handshake.go`](../../internal/plugin/handshake.go) — `Handshake`, `GracefulShutdown`

### Host lifetime descriptor

`WEFT_HOST_LIFETIME_FD` is a reserved Unix transport boot key, separate from the
neutral application environment snapshot above. Immediately before Start the host
replaces any ambient or explicit overlay with the actual decimal descriptor for a
read-only pipe endpoint in `exec.Cmd.ExtraFiles` (3 plus its slice offset). Only the
host retains the write endpoint, close-on-exec; no child receives a writer. A new
transport/recovery instance gets a fresh pipe. The host closes its read copy after
Start and releases the writer on failed Start, natural exit, abort or completed
shutdown. Individual request cancellation does not close it.

The bundled entrypoint consumes and unsets the key before initialization can spawn
helpers. It duplicates the reader with CLOEXEC, closes the original inherited
descriptor and registers a nonblocking duplicate with the Go poller so normal
shutdown can cancel and join a pending read. Helpers inherit neither the boot key
nor the monitor descriptor. A present invalid, non-pipe or writable descriptor
refuses startup. An absent key permits standalone/older-host stdin mode.

EOF or a read failure cancels the plugin run independently of stdio dispatch. If
run and its deferred cleanup do not return within `hostlifetime.DefaultGrace`, the
watchdog exits the process with status 1; it does not wait for logs or shutdown
hooks. Tests inject grace and synchronize on initialization/exit rather than
asserting narrow wall-clock latency. Host SIGKILL therefore requires no host-side
cleanup or Linux-only parent-death facility. The guarantee applies to the monitored
plugin process, not arbitrary helpers, suspended processes or other providers that
have not adopted this boot contract. Ordinary shutdown still uses the existing
shutdown frame, stdin close and direct-child signals after worker drain.
