# Plugin Manifest Schema

A plugin bundles pattern definitions, gate configurations, resource configurations, and optionally a storage backend as an installable unit.

## plugin.yaml Format

```yaml
name: my-plugin                    # Required. Unique identifier.
version: 1.0.0                     # Required. SemVer.
description: "Short description"   # Optional.
author: "Author Name"              # Optional.
license: "MIT"                     # Optional.

transport: stdio                   # Required. "stdio" or "http".
binary: my-plugin-binary           # Required for stdio. Binary name on PATH.
endpoint: ${WEFT_API_URL}          # Required for http. Service URL.

dependencies:                      # Optional. Other plugins required.
  - name: example-remote                 # illustrative — example plugin
    version: ">=1.0.0"

components:                        # Required unless bundle-only.
  gates:
    enabled: true
    config:
      review_types: [plan, code, design]
  resources:
    enabled: true
    config:
      types: [knowledge]
  storage:
    enabled: false
  patterns:
    enabled: true
    config:
      default: patterns/full-lifecycle.yaml
```

## Fields

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `name` | string | Yes | Plugin identifier (lowercase alphanumeric + hyphens) |
| `version` | string | Yes | SemVer version |
| `description` | string | No | Human-readable description |
| `author` | string | No | Author or organization |
| `license` | string | No | SPDX license identifier |
| `transport` | string | Yes | `"stdio"` or `"http"` |
| `binary` | string | stdio only | Binary name or path (see [Binary Resolution](#binary-resolution)) |
| `endpoint` | string | http only | Service URL (supports env var substitution) |
| `consumes_login_name` | boolean | No | Defaults to false. Opts a stdio plugin into nonempty host `USER` and `LOGNAME` values, independently of credentials. Without opt-in, enforce strips both and observe preserves ambient inheritance. |
| `dependencies` | array | No | Required plugins (see [Version Constraints](#version-constraints)) |
| `components` | object | Yes, unless `bundle` is present | Component declarations |

## Binary Resolution

For stdio plugins, weft resolves the `binary` field in this order:

1. **PATH lookup** — search `$PATH` for the binary name
2. **Relative to manifest** — resolve relative to the directory containing `plugin.yaml` (e.g., `binary: ./bin/my-plugin`)
3. **Absolute path** — use as-is if the value starts with `/`

The first match wins. This allows bundled plugins in `.weft/plugins/my-plugin/` to ship their binary alongside the manifest without requiring PATH installation.

**Convention for bundled plugins:** Use `binary: ./my-binary` (with `./` prefix) to ensure the local bundled binary is used regardless of what's on PATH. Without `./`, a system-wide binary of the same name found on PATH will take precedence.

> **Future work:** Binary integrity verification (checksums/signatures) will be addressed in a future plugin packaging and distribution spec. The manifest format intentionally does not include checksums — that concern belongs to the distribution layer, not the plugin description.

## Version Constraints

Dependency version constraints use simple SemVer comparison operators:

| Operator | Meaning | Example |
|----------|---------|---------|
| `>=` | Greater than or equal | `>=1.0.0` |
| `>` | Greater than | `>1.0.0` |
| `=` | Exact match | `=1.0.0` |
| `<` | Less than | `<2.0.0` |
| `<=` | Less than or equal | `<=1.5.0` |

Only a single operator + version per dependency is supported. Complex range expressions (e.g., `>=1.0.0 <2.0.0`) are not supported — use `>=1.0.0` and rely on SemVer compatibility guarantees.

If no operator is provided (e.g., `version: "1.0.0"`), exact match (`=`) is assumed.

## Environment Variable Substitution

String fields that support `${VAR}` syntax (currently `endpoint` only) are expanded by the weft runtime at plugin load time.

**Behavior:**
- `${VAR}` is replaced with the value of environment variable `VAR`
- If the variable is **not set**, plugin loading **fails with an error**. This prevents silent misconfiguration (e.g., connecting to an empty URL).
- Only `${NAME}` syntax is supported — no defaults, no nested expansion, no shell expressions.
- Substitution happens once at load time, not per-request.
- Substitution is **opt-in per field** — currently only `endpoint` supports it. The `binary` field does NOT support substitution to prevent command injection via environment variables.

## Component Types

Component names are extensible. Any name matching `^[a-z][a-z0-9_-]*$` is accepted, reconciled, and routed through the generic component router. The names below are well-known host/plugin conventions, not an exhaustive allowlist.

Set `protocol_only: true` to keep a direct protocol route active without
admitting bundle tools, skills or docs by itself. The field defaults to
`false`. A tool must target an unmarked component, including when its
implicit target is `tools`. When a plugin retains only marked components,
its bundle publication is withheld.

| Component | Purpose |
|-----------|---------|
| `gates` | Gate evaluators |
| `resources` | Queryable data sources |
| `storage` | Persistence backend |
| `patterns` | Process definitions |
| `quest` | Cognitive focus tracking |
| `auth` | Authentication and token management |
| `review` | Review-service transport |
| `workspace` | Workspace upload/dehydration |
| `meta` | Plugin metadata/service operations |
| `daemon` | Daemon scheduling/work execution |
| `escalations` | Human-in-the-loop escalation transport |

### `gates`

Gate evaluators. When enabled, the plugin receives gate evaluation requests.

```yaml
components:
  gates:
    enabled: true
    config:
      review_types: [plan, code, design]
      timeout: 120s
```

### `resources`

Queryable data sources.

```yaml
components:
  resources:
    enabled: true
    config:
      types: [knowledge]
```

### `storage`

Persistence backend for weft entities.

```yaml
components:
  storage:
    enabled: true
    config:
      backend: remote
      project: my-project
```

### `patterns`

Process definitions (state machines + gate bindings).

```yaml
components:
  patterns:
    enabled: true
    config:
      default: patterns/full-lifecycle.yaml
```

## Component Activation Config

Users control which components are active in `.weft/config.json`:

```json
{
  "plugins": {
    "example-remote": {
      "gates": true,
      "storage": true,
      "resources": true,
      "patterns": false
    }
  }
}
```

This lets an operator enable one plugin's gates while another plugin provides storage, or enable both from the same plugin. (`example-remote` here is an illustrative example plugin — see the HTTP plugin example below for full context.)

## Plugin Discovery

Weft searches these paths in order:

1. `.weft/plugins/` — project-local plugins
2. `~/.weft/plugins/` — user-global plugins
3. Built-in — the default plugin embedded in the weft binary

Each directory contains plugin directories with a `plugin.yaml` manifest.

## Complete Examples

### stdio Plugin (weft-default)

```yaml
name: weft-default
version: 0.1.0
description: "Default weft patterns with deterministic gates"
transport: stdio
binary: weft  # The weft binary itself serves as the default plugin

components:
  gates:
    enabled: true
    config:
      types: [structural, completeness]
  patterns:
    enabled: true
    config:
      default: simple-lifecycle
```

### HTTP Plugin (example)

This is an illustrative example plugin. It is shown here only to illustrate how an HTTP-transport plugin with multiple components declares itself; it is not distributed from this repository and the spec is fully implementable without it.

```yaml
name: example-remote
version: 1.0.0
description: "AI reviews, knowledge graph, database storage (illustrative example)"
author: "Example Author"
license: "MIT"
transport: http
endpoint: ${WEFT_API_URL}

dependencies: []

components:
  gates:
    enabled: true
    config:
      review_types: [plan, code, design]
      timeout: 120s
  resources:
    enabled: true
    config:
      types: [knowledge]
  storage:
    enabled: true
    config:
      backend: remote
  patterns:
    enabled: true
    config:
      default: full-lifecycle
```

## JSON Schema for Validation

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "type": "object",
  "required": ["name", "version", "transport", "components"],
  "additionalProperties": false,
  "properties": {
    "name": {"type": "string", "pattern": "^[a-z0-9-]+$"},
    "version": {"type": "string", "pattern": "^\\d+\\.\\d+\\.\\d+(-[a-zA-Z0-9.-]+)?(\\+[a-zA-Z0-9.-]+)?$"},
    "description": {"type": "string"},
    "author": {"type": "string"},
    "license": {"type": "string"},
    "transport": {"type": "string", "enum": ["stdio", "http"]},
    "binary": {"type": "string"},
    "endpoint": {"type": "string"},
    "consumes_login_name": {"type": "boolean", "default": false},
    "dependencies": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["name", "version"],
        "additionalProperties": false,
        "properties": {
          "name": {"type": "string"},
          "version": {"type": "string", "pattern": "^(>=|>|=|<|<=)?\\s*\\d+\\.\\d+\\.\\d+(-[a-zA-Z0-9.-]+)?(\\+[a-zA-Z0-9.-]+)?$"}
        }
      }
    },
    "components": {
      "type": "object",
      "propertyNames": {"pattern": "^[a-z][a-z0-9_-]*$"},
      "additionalProperties": {"$ref": "#/$defs/component"}
    }
  },
  "allOf": [
    {
      "if": {"properties": {"transport": {"const": "stdio"}}},
      "then": {"required": ["binary"]}
    },
    {
      "if": {"properties": {"transport": {"const": "http"}}},
      "then": {"required": ["endpoint"]}
    }
  ],
  "$defs": {
    "component": {
      "type": "object",
      "required": ["enabled"],
      "additionalProperties": false,
      "properties": {
        "enabled": {"type": "boolean"},
        "protocol_only": {"type": "boolean"},
        "activate_when": {"type": "object"},
        "capabilities": {
          "type": "array",
          "items": {
            "type": "object",
            "additionalProperties": false,
            "properties": {
              "name": {"type": "string"},
              "category": {"type": "string"},
              "composable": {"type": ["boolean", "null"], "default": false},
              "trust": {"type": "string"},
              "label": {"type": "string"}
            }
          }
        },
        "handles_gate_types": {
          "type": "array",
          "items": {"type": "string"}
        },
        "config": {"type": "object"}
      }
    }
  }
}
```
