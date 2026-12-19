# Plugin Package Format Specification

**Version**: 1.0
**Status**: Draft

## Overview

A weft plugin package is a directory containing a manifest file and either source code or platform-specific binaries. This specification defines the on-disk layout, manifest format, platform selection rules, discovery mechanism, and migration path from the legacy `plugin.yaml` format.

The manifest file (`plugin.json`) is the single source of truth for plugin metadata. Its structure is formalized by a JSON Schema at `specs/plugin/schemas/plugin-manifest.json`.

## Package Directory Structure

Every plugin package is a directory named after the plugin. The directory must contain a `plugin.json` manifest (or legacy `plugin.yaml`). The remaining contents depend on whether the plugin is distributed as source or binary.

### Source Plugin

Source plugins ship as compilable code. They are typically open-source and built from source during installation or as part of the weft build.

```
plugins/weft-local/
  plugin.json              # Package manifest (source of truth)
  cmd/
    main.go                # Entry point source
  internal/
    gates/                 # Component implementations
    storage/
  schemas/
    tasks.json             # Tool input schemas
    projects.json
  patterns/
    default.yaml           # Process definitions
    software-engineering.yaml
  go.mod
  go.sum
```

The `entry_point` field in the manifest points to the built binary name. For source plugins built as part of the weft tree, this is typically the binary name produced by `go build` (e.g., `"entry_point": "weft"`).

### Binary Plugin

Binary plugins distribute pre-compiled binaries for one or more platforms. They are used for plugins distributed in binary-only form, such as commercially licensed plugins.

> The `example-remote` examples in this section and below are an illustrative example plugin. They are used here purely to illustrate the on-disk layout and manifest fields a binary plugin would declare; `example-remote` is not a plugin you can install from this repository.

```
~/.weft/plugins/example-remote/
  plugin.json              # Package manifest (source of truth)
  bin/
    darwin-arm64/
      example-remote           # macOS Apple Silicon binary
    darwin-amd64/
      example-remote           # macOS Intel binary
    linux-amd64/
      example-remote           # Linux x86_64 binary
    linux-arm64/
      example-remote           # Linux ARM64 binary
    windows-amd64/
      example-remote.exe       # Windows x86_64 binary
```

When only a single platform is targeted (or a universal binary is provided), the binary may be placed directly in the plugin directory:

```
~/.weft/plugins/example-remote/
  plugin.json
  example-remote               # Single-platform binary
```

## Manifest Format (plugin.json)

The manifest declares plugin identity, transport, components, tools, and distribution metadata. The authoritative schema is `specs/plugin/schemas/plugin-manifest.json`.

### Required Fields

| Field | Type | Description |
|-------|------|-------------|
| `name` | string | Unique plugin identifier. Must match `^[a-z0-9-]+$`. |
| `version` | string | SemVer version string (e.g., `"1.2.0"`). |
| `components` | object | Component declarations. Required unless `bundle` is present. |
| `entry_point` | string | Binary name or path (stdio) or service URL (http). See [Entry Point Resolution](#entry-point-resolution). |

### Optional Fields

| Field | Type | Description |
|-------|------|-------------|
| `description` | string | Human-readable summary. |
| `author` | string | Author name or organization. |
| `license` | string | SPDX license identifier (e.g., `"Apache-2.0"`, `"proprietary"`). |
| `transport` | string | `"stdio"` (default) or `"http"`. |
| `platforms` | object | Platform-specific binary paths. See [Platform Selection](#platform-selection). |
| `dependencies` | array | Required plugins with version constraints. |
| `tools` | array | Tool declarations exposed by the plugin. |
| `consumes_login_name` | boolean | Defaults to false. When true, the host supplies each nonempty `USER` and `LOGNAME` to the stdio process. Otherwise enforce strips both and observe preserves ambient inheritance. |
| `credentials` | array | Credential requirements (env vars the plugin reads). |
| `auth` | object | Authentication configuration for HTTP transport. |
| `hooks` | object | Lifecycle hook declarations. See [Hooks](#hooks). |
| `skills` | array | **Reserved** for future use as capability tags for discovery and routing. Existing usage remains valid; new manifests should NOT add entries here without justification. To declare AI-client-facing skill assets that `weft install` syncs into Claude Code / Cursor / Codex, use [`bundle.skills`](#bundle-installable-client-assets) instead (added in manifest schema v1.1.0 / v6.0.5). |
| `agents` | array | Agent definitions provided by the plugin. See [Agents](#agents). |
| `bundle` | object | Plugin asset bundle (workflows, gates, executors, docs, AI-client skills, slash commands, MCP tools, entities). Added in v1.1.0. See [Bundle](#bundle-installable-client-assets). A manifest must declare at least one of `components` or `bundle`. |

### Complete Example: Source Plugin

```json
{
  "name": "weft-local",
  "version": "0.1.0",
  "description": "SDLC tools for local project management",
  "author": "wefthq",
  "license": "Apache-2.0",
  "transport": "stdio",
  "entry_point": "weft",
  "tools": [
    {
      "name": "tasks",
      "description": "Task lifecycle management",
      "actions": ["list", "get", "create", "update", "delete", "claim", "release", "log_progress", "complete"],
      "schema": "schemas/tasks.json"
    },
    {
      "name": "projects",
      "description": "Project management",
      "actions": ["list", "get", "create", "update", "delete"],
      "schema": "schemas/projects.json"
    }
  ],
  "components": {
    "storage": {
      "enabled": true,
      "config": {
        "backend": "sqlite"
      }
    },
    "gates": {
      "enabled": true,
      "config": {
        "types": ["structural"]
      }
    },
    "patterns": {
      "enabled": true,
      "config": {
        "processes": ["default", "software-engineering"]
      }
    }
  }
}
```

### Complete Example: Binary Plugin (Multi-Platform)

The `example-remote` plugin shown here is an illustrative example — it shows how a multi-platform binary plugin declares itself, and is not a plugin you can install from this repository.

```json
{
  "name": "example-remote",
  "version": "1.0.0",
  "description": "Example remote plugin providing reviews, database storage, and knowledge graph (illustrative example)",
  "author": "Example Author",
  "license": "MIT",
  "transport": "stdio",
  "entry_point": "example-remote",
  "platforms": {
    "darwin/arm64": {
      "binary_path": "bin/darwin-arm64/example-remote"
    },
    "darwin/amd64": {
      "binary_path": "bin/darwin-amd64/example-remote"
    },
    "linux/amd64": {
      "binary_path": "bin/linux-amd64/example-remote"
    },
    "linux/arm64": {
      "binary_path": "bin/linux-arm64/example-remote"
    }
  },
  "auth": {
    "type": "bearer",
    "token_env": "WEFT_API_TOKEN"
  },
  "credentials": [
    {
      "name": "api-token",
      "description": "Example service API authentication token",
      "env_var": "WEFT_API_TOKEN",
      "required": true
    }
  ],
  "components": {
    "gates": {
      "enabled": true,
      "config": {
        "types": ["code_review", "design_review", "plan_review"]
      }
    },
    "storage": {
      "enabled": true,
      "config": {
        "backend": "remote-store"
      }
    },
    "resources": {
      "enabled": true,
      "config": {
        "types": ["knowledge-graph"]
      }
    },
    "patterns": {
      "enabled": true,
      "config": {
        "processes": ["software-engineering"]
      }
    },
    "quest": {
      "enabled": true
    },
    "auth": {
      "enabled": true
    }
  }
}
```

## Entry Point Resolution

The `entry_point` field specifies how to launch the plugin process (stdio) or reach the plugin service (http).

### stdio Transport

For stdio plugins, `entry_point` is a binary name or path. Resolution order:

1. **Platform override** — if `platforms` contains a key matching `runtime.GOOS + "/" + runtime.GOARCH`, use the `binary_path` from that entry (resolved relative to the plugin directory).
2. **Relative to manifest** — if `entry_point` starts with `./` or `../`, resolve relative to the directory containing `plugin.json`.
3. **Plugin directory** — look for `entry_point` as a file in the plugin directory.
4. **PATH lookup** — search `$PATH` for the binary name.
5. **Absolute path** — if `entry_point` starts with `/`, use as-is.

The first match wins. Platform override (step 1) always takes priority when a matching platform entry exists.

### http Transport

For HTTP plugins, `entry_point` is the base URL of the service. Environment variable substitution (`${VAR}` syntax) is supported:

```json
{
  "transport": "http",
  "entry_point": "${WEFT_API_URL}"
}
```

Substitution occurs once at plugin load time. If the referenced variable is not set, plugin loading fails with an error.

## Platform Selection

The `platforms` object maps platform keys to binary metadata. Platform keys use the format `"os/arch"` where `os` and `arch` correspond to Go's `runtime.GOOS` and `runtime.GOARCH` values.

### Supported Platform Keys

| Key | OS | Architecture |
|-----|----|-------------|
| `darwin/arm64` | macOS | Apple Silicon (M1+) |
| `darwin/amd64` | macOS | Intel x86_64 |
| `linux/amd64` | Linux | x86_64 |
| `linux/arm64` | Linux | ARM64 (aarch64) |
| `windows/amd64` | Windows | x86_64 |
| `windows/arm64` | Windows | ARM64 |

Other `GOOS/GOARCH` combinations are valid but uncommon.

### Selection Algorithm

1. Build the platform key: `runtime.GOOS + "/" + runtime.GOARCH`.
2. Look up the key in the `platforms` object.
3. If found, resolve `binary_path` relative to the plugin directory.
4. If not found, fall back to the `entry_point` field (standard resolution).
5. If neither resolves to an executable, plugin loading fails with an error indicating the unsupported platform.

### Platform Entry Schema

Each platform entry is an object with the following fields:

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `binary_path` | string | Yes | Path to the binary, relative to the plugin directory. |

## Components

Components declare what capabilities a plugin provides. At least one component must be declared unless the manifest is bundle-only. Component names are extensible: any key matching `^[a-z][a-z0-9_-]*$` is accepted, reconciled, and routed generically. The table below lists well-known component names, but it is not exhaustive.

| Component | Purpose |
|-----------|---------|
| `gates` | Quality gate evaluation (structural, AI-powered) |
| `resources` | Queryable data sources (knowledge graph, etc.) |
| `storage` | Persistence backend for weft entities |
| `patterns` | Process definitions (state machines + gate bindings) |
| `quest` | Cognitive focus tracking |
| `auth` | Authentication and token management |
| `review` | Review-service transport |
| `workspace` | Workspace upload/dehydration |
| `meta` | Plugin metadata/service operations |
| `daemon` | Daemon scheduling/work execution |
| `escalations` | Human-in-the-loop escalation transport |

Each component is an object with:

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `enabled` | boolean | Yes | Whether the component is active. |
| `activate_when` | object | No | Config snapshot predicate that determines when this component activates. |
| `capabilities` | array | No | Capabilities registered when this component is active. Each item has `name`, `category`, `trust`, and `label`. |
| `handles_gate_types` | array | No | Gate type names handled by this component. Preferred over the deprecated `config.types` list, which the host reads only when this field is empty (and logs a deprecation warning). Names are matched exactly against workflow bindings — there is no hyphen/underscore normalization, and the shipped workflows use underscore names. For the `review` component the count of distinct non-blank names decides ownership between equal-rank plugins, and a selected review owner declaring none refuses host boot (ADR 0008). |
| `config` | object | No | Component-specific configuration. |

The `config` object is open-ended — its schema depends on the component type and is validated by the component implementation, not by the manifest schema.

The `components` field must be a JSON object (in `plugin.json`) or a YAML mapping (in `plugin.yaml`) whose keys are component names. The legacy array form (`"components": ["gates", "auth"]`) is no longer supported and is rejected by both the JSON and YAML manifest parsers; declare each component explicitly as an object, e.g. `"components": { "gates": { "enabled": true } }`.

### Delegated gate credential declarations

For stdio only, a component may declare `delegated_gate_methods`. Each object
contains one exact `method` and a nonempty `gates` list of exact gate names.
Methods are unique within the component, and gate names are unique within each
entry. The declaration means **attach the bearer when a held pool lease
supplies one**. Bearer delivery requires the child's acknowledgement of the
stdio extension. A pool invocation without a live bearer is refused before
dispatch. A typed invocation without a pool acquisition uses an ordinary
frame with the field omitted. The provider authenticates through its own
session in session mode and still refuses a credential-less declared request
in worker mode. A gate inventory entry alone does not request credentials.
`consumes_credentials` remains the separate process environment declaration.

## Tools

The `tools` array declares MCP tools the plugin exposes. Each tool declaration allows the host to register the tool with the MCP client and route invocations to the plugin.

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `name` | string | Yes | Tool name. Must match `^[a-z0-9-]+$`. |
| `description` | string | No | Human-readable description. |
| `actions` | array | Yes | List of supported action strings. |
| `schema` | string | No | Path to JSON Schema file for tool input validation, relative to plugin directory. |

## Credentials

The `credentials` array declares environment variables the plugin reads for authentication or configuration.

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `name` | string | Yes | Credential identifier (e.g., `"api-token"`). |
| `description` | string | No | Human-readable purpose. |
| `env_var` | string | Yes | Environment variable name. Must match `^[A-Z][A-Z0-9_]*$`. |
| `required` | boolean | No | If `true`, plugin fails to start without this variable. Default: `false`. |

## Auth

The `auth` object declares how the host should inject authentication headers for HTTP transport plugins.

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `type` | string | Yes | `"bearer"` or `"custom"`. |
| `token_env` | string | No | Environment variable for bearer token (required when type is `"bearer"`). |
| `headers` | object | No | Custom headers with `${ENV_VAR}` substitution (used when type is `"custom"`). |

For stdio plugins, the `auth` object documents the plugin's authentication requirements but the host does not inject headers — the plugin reads credentials directly from environment variables declared in `credentials`.

## Hooks

The `hooks` object declares lifecycle callbacks the plugin wants to receive. Hooks are invoked by the host at specific points in the plugin or task lifecycle.

| Hook | When Invoked | Description |
|------|-------------|-------------|
| `post_install` | After plugin installation | Run setup scripts, create directories, validate prerequisites. |
| `pre_uninstall` | Before plugin removal | Clean up resources, export data. |
| `post_update` | After plugin version update | Run migrations, validate compatibility. |

Each hook is an object with:

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `command` | string | Yes | Command to execute, relative to the plugin directory. |
| `timeout` | string | No | Maximum execution time (e.g., `"30s"`, `"5m"`). Default: `"60s"`. |

Example:

```json
{
  "hooks": {
    "post_install": {
      "command": "./scripts/setup.sh",
      "timeout": "120s"
    },
    "pre_uninstall": {
      "command": "./scripts/cleanup.sh"
    }
  }
}
```

## Skills

> **Reserved field — read this before adding entries.** As of manifest
> schema v1.1.0 / weft v6.0.5, the top-level `skills` array is reserved
> for future use as a capability-tag list (discovery / routing).
> Existing manifests still parse unchanged — there is no breaking
> change. New plugins that need to ship skill markdown installable into
> Claude Code / Cursor / Codex MUST use `bundle.skills` (see
> [Bundle (installable client assets)](#bundle-installable-client-assets)).
> The fate of this top-level field is being tracked for cleanup once
> the v6.0.5 install pipeline lands; do not extend its shape.

The `skills` array declares capability tags that describe what the plugin can do. Skills are used for plugin discovery and routing — the host can match task requirements to plugin capabilities.

Each skill is an object with:

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `name` | string | Yes | Skill identifier (e.g., `"code-review"`, `"remote-storage"`). Must match `^[a-z0-9-]+$`. |
| `description` | string | No | Human-readable description of the capability. |

Example:

```json
{
  "skills": [
    { "name": "code-review", "description": "Code review via a remote review service" },
    { "name": "plan-review", "description": "Design and plan quality evaluation" },
    { "name": "remote-storage", "description": "remote-backed entity persistence" }
  ]
}
```

## Bundle (installable client assets)

The `bundle` block (added in manifest schema v1.1.0 / weft v6.0.5)
declares plugin assets that flow through the install pipeline. Phase 2
of v6.0.5 codifies the schema; aggregation across active plugins is
implemented in Phase 4 and the `weft install` sync into AI-client
directories is implemented in Phase 5.

A manifest must declare at least one of `components` or `bundle`.

### `bundle.gates[]` worker input compatibility

The gates component may declare `worker_context` on a gate entry alongside
`name`, `type` and `evidence_help`. Both JSON and YAML use the same shape:
`worker_context: {supported: false, reason: "requires caller document"}`.
`supported` is a required boolean when the object is present; false requires a
nonblank string reason. Explicit null or malformed objects refuse manifest
loading. Use `{supported: true}` for a gate accepting standard worker input.

Optional boolean `binding_validation: true` requires `supported: false` and
allows the selected catalog owner to accept a configured occurrence. The
host sends `gates.validate_binding` with `{"gate_name":"inspect","options":{"level":1}}`.
Validate without executing the gate or writing state. Return
`{"gate_name":"inspect","valid":true}` or `INVALID_PARAMS`. Missing support,
a malformed reply or a different name refuses execution. During evaluation
`evidence_json` includes `binding` with zero-based `index`, `from`, `to`, `gate`
and the same `options` object. Bare bindings retain the declared refusal.

For unconfigured gates, omission preserves legacy input compatibility:
there is no early compatibility refusal, no inferred support and no fallback
evaluator. Existing evidence validation and fail-closed runtime errors remain.
The selected gates owner's declaration applies only to worker evaluations of
that gate, not to evidence-rich direct calls or to another provider's route.
See [gate authoring surfaces](../../docs/architecture/gate-authoring-surfaces.md#declaring-worker-input-compatibility)
for binding scope and the required author remedy.

### `bundle.gates[]` evaluation limits

Declare `evaluation_timeout` as a positive Go duration up to 75 minutes.
Include every phase of one evaluation, including any fallback or comparison.
For that catalog gate, the host allows the larger of the existing plugin
request limit and the declared duration plus one minute each for admission
and reply. A caller deadline still applies. Omitting the field preserves the
existing request limit.

Set `validate_evaluation_policy: true` alongside the duration when project
configuration can exceed that limit. At workflow load the host calls
`gates.validate_binding` with the selected name and duration, for example
`{"gate_name":"inspect","evaluation_timeout":"25m0s"}`. Check the policy
without running the gate. Return the same name and `valid: true`, or
`INVALID_PARAMS` naming the requested and supported values. This check is
independent of worker input compatibility and occurrence options.

### `bundle.skills[]`

Markdown skill assets installable into AI-client skill directories.

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `id` | string | Yes¹ | Plugin-scoped identity. Must match `^[a-z0-9][a-z0-9-]*$`. |
| `name` | string | No | Legacy alias for `id`. If both are set they must be equal. New manifests should use `id`. |
| `path` | string | Yes | Markdown file path relative to the plugin directory. |
| `title` | string | No | Human-readable title. |
| `description` | string | No | Trigger hint surfaced when the AI client suggests this skill. |
| `target_clients` | array of string | No | AI clients to install into. Canonical examples: `claude-code`, `cursor`, `codex`. Each entry must match `^[a-z0-9][a-z0-9-]*$`. Omit the field for "all clients". An explicit empty array is rejected. |
| `priority` | int | No | Tiebreaker on conflict, range `0..100`. Default: `50`. An explicit `0` is preserved verbatim (the parser uses pointer typing internally). |
| `tags` | array of string | No | Free-form non-empty tags. |
| `install_as` | string | No | Filename (without extension) used inside the client's skills directory. |
| `conflict_policy` | enum | No | `namespace` (default for skills), `error`, or `override`. |
| `overrides` | array of string | No | Explicit `<plugin>/<asset-id>` references this skill replaces. |

¹ `id` is required; for backward compatibility a legacy entry with only
`name` is also accepted, and the parser fills `id` from `name`.

### `bundle.slash_commands[]`

Slash-command markdown assets installable into AI-client command
directories. Slash commands default to `conflict_policy: error` because
two plugins responding to the same `/<command>` produce nondeterministic
UX.

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `id` | string | Yes | Plugin-scoped identity. Must match `^[a-z0-9][a-z0-9-]*$`. |
| `path` | string | Yes | Markdown file path relative to the plugin directory. |
| `command` | string | Yes | User-visible token surfaced as `/<command>`. Must match `^[a-z0-9][a-z0-9-]*$`. |
| `title` | string | No | Human-readable title. |
| `description` | string | No | Description surfaced by the client. |
| `target_clients` | array of string | No | Same rules as `bundle.skills[].target_clients`. |
| `priority` | int | No | Same rules as `bundle.skills[].priority`. Default: `50`. |
| `tags` | array of string | No | Free-form non-empty tags. |
| `conflict_policy` | enum | No | Same enum as skills. **Default: `error`.** |
| `overrides` | array of string | No | Same rules as `bundle.skills[].overrides`. |

### Example

```yaml
bundle:
  skills:
    - id: custom-workflow
      path: skills/custom-workflow.md
      title: "Author a custom workflow"
      description: "Triggered when user describes a non-SDLC workflow"
      target_clients: [claude-code, cursor, codex]
      priority: 50
      tags: [platform-authoring]
      install_as: custom-workflow
      conflict_policy: namespace
      overrides: []
  slash_commands:
    - id: scaffold-workflow
      path: commands/scaffold-workflow.md
      command: scaffold-workflow
      target_clients: [claude-code, cursor]
      priority: 50
      conflict_policy: error
      overrides: []
```

### Validation errors

The parser produces actionable, indexed validation errors. Examples:

```
plugin manifest: bundle.skills[0].target_clients[1] "BAD-TYPO" must be a non-empty client identifier matching ^[a-z0-9][a-z0-9-]*$ (examples: claude-code, cursor, codex)
plugin.json: bundle.slash_commands[0].command is required
plugin manifest: bundle.skills[0] has conflicting id "alpha" and legacy name "beta"; set only one (or both equal)
```

## Agents

The `agents` array declares agent definitions the plugin provides. An agent definition describes a pre-configured agent persona that can be launched by the orchestrator.

Each agent is an object with:

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `name` | string | Yes | Agent identifier. Must match `^[a-z0-9-]+$`. |
| `description` | string | No | What the agent does. |
| `engine` | string | No | Preferred execution engine (e.g., `"claude"`, `"codex"`, `"stdio"`). |
| `skills` | array | No | List of skill names this agent requires from the plugin ecosystem. |

Example:

```json
{
  "agents": [
    {
      "name": "reviewer",
      "description": "Automated code and design reviewer",
      "engine": "claude",
      "skills": ["code-review", "plan-review"]
    }
  ]
}
```

## Plugin Discovery

The host discovers plugins by scanning directories for `plugin.json` (or `plugin.yaml`) manifests. Directories are searched in priority order:

1. **Project-local**: `.weft/plugins/<name>/` — plugins scoped to the current project.
2. **User-global**: `~/.weft/plugins/<name>/` — plugins installed for the current user.
3. **Built-in**: Plugins embedded in or bundled with the weft binary.

When the same plugin name appears in multiple locations, the first match wins (project-local overrides user-global).

### Manifest Precedence

Within a plugin directory, the host looks for manifests in this order:

1. `plugin.json` — canonical format.
2. `plugin.yaml` — legacy format (supported for backward compatibility).

If both files exist, `plugin.json` takes precedence and `plugin.yaml` is ignored.

## Migration from plugin.yaml to plugin.json

The `plugin.yaml` format documented in `specs/plugin/manifest-schema.md` remains fully supported. Plugin authors may migrate at their convenience.

### Field Mapping

| plugin.yaml | plugin.json | Notes |
|------------|-------------|-------|
| `name` | `name` | Identical. |
| `version` | `version` | Identical. |
| `description` | `description` | Identical. |
| `author` | `author` | Identical. |
| `license` | `license` | Identical. |
| `transport` | `transport` | Identical. Defaults to `"stdio"` if omitted in plugin.json. |
| `binary` | `entry_point` | Renamed. Same resolution semantics. |
| `endpoint` | `entry_point` | Merged into `entry_point` (transport determines interpretation). |
| `auth` | `auth` | Identical structure. |
| `consumes_login_name` | `consumes_login_name` | Identical optional boolean. |
| `credentials` | `credentials` | Identical structure. |
| `dependencies` | `dependencies` | Identical structure. |
| `tools` | `tools` | Identical structure. |
| `components` | `components` | Identical structure. |
| — | `platforms` | New field (no YAML equivalent). |
| — | `hooks` | New field (no YAML equivalent). |
| — | `skills` | New field (no YAML equivalent). |
| — | `agents` | New field (no YAML equivalent). |

### Migration Steps

1. Copy the YAML manifest content to JSON format.
2. Rename `binary` or `endpoint` to `entry_point`.
3. Add `platforms` entries if distributing multi-platform binaries.
4. Add `hooks`, `skills`, `agents` as needed.
5. Validate against the JSON Schema: `specs/plugin/schemas/plugin-manifest.json`.
6. Remove `plugin.yaml` (optional — it will be ignored when `plugin.json` exists).

## Security Considerations

- Binary plugins execute arbitrary code on the host. Only install plugins from trusted sources.
- The `hooks` field allows executing commands during install/uninstall. Hooks run with the user's permissions and are not sandboxed.
- Credential environment variables declared in `credentials` are visible to the plugin process. Do not declare credentials the plugin does not need.
- The `entry_point` field for stdio plugins does not support `${VAR}` substitution to prevent command injection via environment variables.
- Binary integrity verification (checksums, signatures) is out of scope for this specification and will be addressed in a future plugin distribution spec.

## Versioning

This specification follows semantic versioning. Changes to the manifest format are versioned through the JSON Schema's `$id` field.

- **Patch**: Clarifications, examples, non-normative additions.
- **Minor**: New optional fields (backward compatible).
- **Major**: Required field changes, removed fields, semantic changes.
