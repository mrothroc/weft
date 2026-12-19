# Plugin Authoring

Build a weft plugin when a workflow needs runtime components, MCP tools, or
plugin-owned gates. A plugin that declares only docs, skills, or slash commands
is an asset-only plugin: it is discoverable and installable, but its stdio
binary is not started.

## Runtime and asset-only plugins

Runtime plugins must declare at least one enabled `components` entry. Component
ownership is resolved by plugin precedence, and a stdio plugin is started only
when it owns at least one component after that resolution.

- Declare `patterns` to contribute `bundle.workflows` to process resolution.
- Declare the component named by each `bundle.tools[].component`; the default
  tool component is `tools`.
- Declare `gates` and implement the gate protocol to supply executable gates.
- Omit `components` only for an intentionally asset-only docs/skills plugin.

Zero-component stdio plugins are never handshaked. Their docs and managed
client assets still work, but their workflows and tools do not become runtime
capabilities.

## Source layout

```text
my-plugin/
├── plugin.yaml
├── go.mod
├── cmd/my-plugin/main.go
├── workflows/my-workflow.yaml
├── docs/my-guide.md
├── skills/my-skill.md
├── commands/my-command.md
└── schemas/items.json
```

## Working manifest skeleton

This skeleton describes a runtime plugin whose binary serves the `patterns`
and `tools` components:

```yaml
name: my-plugin
version: 1.0.0
description: "My domain plugin"
transport: stdio
binary: my-plugin

components:
  patterns:
    enabled: true
  tools:
    enabled: true

bundle:
  workflows:
    - name: my-workflow
      path: workflows/my-workflow.yaml
      description: "Custom lifecycle"

  tools:
    - name: items
      component: tools
      description: "Manage items"
      schema_path: schemas/items.json

  docs:
    - topic: my-guide
      path: docs/my-guide.md
      description: "How to use this plugin"

  skills:
    - id: my-skill
      path: skills/my-skill.md
      title: "Use my plugin"
      description: "Use when an agent needs to operate my domain workflow."
      install_as: my-skill
      conflict_policy: namespace
      tags: [workflow]

  slash_commands:
    - id: my-command
      command: my-command
      path: commands/my-command.md
      title: "Run my command"
      description: "Start the domain workflow."
      target_clients: [claude-code]
```

A stdio plugin that needs the local login name can set the top-level
boolean `consumes_login_name: true`. It defaults to false. The host passes
each nonempty `USER` and `LOGNAME` independently to the whole process.
Without the declaration, enforce mode strips both names and observe mode
keeps ordinary ambient inheritance.

## Bundle sections

<!-- weft:generated id=bundle-sections-doc -->
| Section | Status | Host behavior |
|---|---|---|
| `bundle.workflows` | Active | Loaded into process resolution when `patterns` is enabled. |
| `bundle.gates` | Active | Static executable-name inventory for workflow authoring validation; membership does not verify handlers or runtime routing. |
| `bundle.executors` | Inventory only | Recorded for diagnostics; no executor adapter is registered from this declaration. |
| `bundle.docs` | Active | Registered as topics for `weft docs`. |
| `bundle.skills` | Active | Merged and installed by `weft install` for supported clients. |
| `bundle.slash_commands` | Active | Installed for Claude Code; other clients report an explicit skip. |
| `bundle.tools` | Active | Published to CLI/MCP and routed to the declared live component. |
| `bundle.entities` | Inventory only | Validated and preserved; no storage or CRUD surface is provisioned. |
| `bundle.metadata` | Active | Consumed by the host for plugin-contributed vocabulary and capability metadata. |
<!-- /weft:generated id=bundle-sections-doc -->

### Workflows

`bundle.workflows` points at process YAML supplied by a plugin with an enabled
`patterns` component. Read the schema with:

```bash
{{invoke "docs" "get" "topic" "custom-workflows"}}
```

A project-local `.weft/process.yaml` takes precedence. Select a bundled process
by name through the project's process configuration.

### Tools

`bundle.tools` declares an MCP/CLI catalog entry. Core presents its JSON Schema
and routes calls to the declared `component` (`tools` by default), method
`handle`, in a booted plugin process. A declaration without a live component
handler is not an implementation.

Schemas may be inline under `schema` or referenced with `schema_path`; there is
no separate `bundle.schemas` section. For a `oneOf` action schema, core promotes
branch properties to the top-level presentation while retaining `oneOf` for
validators.

The host reserves `--output-format` to select JSON or table output on proxied
list actions. Tool admission rejects any tool or action property that
normalizes to that flag, including `output_format` and `output-format`.
CLI aliases cannot claim the reserved name.

### Gates and executors

`bundle.gates` and `bundle.executors` are inventory/diagnostic metadata today.
They do not register executable implementations. A gate provider must own the
`gates` component and implement the gate protocol. Project process files bind a
plugin-owned gate name with an empty mapping; non-empty declarative gate bodies
are rejected because they are not runtime configuration.

Read the executable gate contract with:

```bash
{{invoke "docs" "get" "topic" "gate-authoring"}}
```

### Docs

`bundle.docs` registers Markdown topics for `weft docs list` and `weft docs get
--topic <name>`. Docs work for runtime and asset-only plugins.

### Skills

`bundle.skills` entries are merged across active plugin packages and synced by
`weft install`. Claude Code, Cursor, Codex, Gemini, and OpenCode all have skill
adapters. The exact on-disk representation is client-specific; Claude Code,
Codex (native versions), Gemini, and OpenCode use `<name>/SKILL.md`, while Cursor
uses rules files.

The source Markdown body may include frontmatter, but the installer synthesizes
the client-facing metadata from the manifest and adds a `weft-managed`
provenance marker.

| Field | Required | Purpose |
|---|---:|---|
| `id` | yes | Stable plugin-scoped identity matching `^[a-z0-9][a-z0-9-]*$`. |
| `path` | yes | Markdown path relative to the plugin directory. |
| `description` | no | Trigger description presented to the client. |
| `target_clients` | no | Client identifiers; omit for all clients. An empty list is invalid. |
| `install_as` | no | Requested installed stem; defaults to `id`. |
| `conflict_policy` | no | `namespace` (default), `error`, or `override`. |
| `overrides` | no | Explicit `<plugin>/<id>` targets required by `override`. |

Installing one plugin re-syncs the managed asset set for every already
configured client. `--project` scopes the plugin installation, not that asset
sync. Use `--no-sync-assets` to suppress it.

### Slash commands

`bundle.slash_commands` installs only for Claude Code today, under
`.claude/commands/<command>.md`. Cursor, Codex, Gemini, and OpenCode record an
explicit skipped-asset notice because their slash-command adapters are not
wired. Use `target_clients: [claude-code]` unless that limitation is acceptable.

`command` is required and omits the leading slash. Slash-command
`conflict_policy` is always `error` (or empty, which defaults to `error`);
namespace and override policies are invalid.

### Entities

`bundle.entities` is inventory-only metadata today. Core does not provision
SQLite tables, collections, indexes, or CRUD handlers from it. A storage plugin
must own its schema and migrations and expose operations through a runtime
component/tool.

## Managed assets and drift

For each client and scope, `weft install` writes a
`.weft-managed-index.json`. Weft only modifies paths recorded in that index. If
an operator edits a managed file, the next sync reports drift and refuses to
overwrite it unless the operator explicitly uses the supported force flow.

## Stdio protocol

Stdout is protocol-only. A runtime plugin must first answer the host `init`
frame with an `init_response` containing the shared protocol version and the
components it serves. It then handles newline-framed request envelopes such as:

```json
{"type":"request","component":"tools","method":"handle","params":{"tool":"items","arguments":{"action":"list"}},"request_id":"req-1"}
```

and responds with the matching request ID:

```json
{"type":"response","result":{"items":[]},"request_id":"req-1"}
```

Use `core/plugin/transport` as the shared wire implementation so the host and
plugin cannot drift. See `{{invoke "docs" "get" "topic" "plugin-environment-and-transport"}}` for environment, handshake, heartbeat,
restart, and credential rules.

## Example: an operator-configured command reviewer

A user-installed plugin that advertises `review:reviewer-v1` with
`composable: true` participates in the composable review chain. The
`examples/command-reviewer/` directory is a complete, tested provider: run
normally it serves the standard stdio protocol; run with
`--once --script NAME -- args...` it performs exactly one review by validating
the V1 request, running the confined script `NAME` with the request on stdin,
validating the script's single V1 response, and printing it. Both the executable
and the script are confined to `WEFT_GATE_SCRIPT_ROOT`; the executable lives at
`<root>/<discovery_source>/<plugin_id>/<component>` and the script directory is
the working directory. Install it on each executing machine:

```sh
P="$HOME/.weft/plugins/command-reviewer"
export WEFT_GATE_SCRIPT_ROOT="$P/bin"
mkdir -p "$P/bin/user/command-reviewer"
go build -o "$P/bin/user/command-reviewer/command_review" ./examples/command-reviewer
install -m 0700 ./examples/command-reviewer/codex-review "$P/bin/codex-review"
```

Copy `examples/command-reviewer/plugin.yaml` into `$P` so the host discovers
the provider. The example `codex-review` script expects `COMMAND_REVIEWER_CLI`.
The weft-local command adapter forwards a limited environment. Install a script
that invokes your configured reviewer directly and emits one V1 response.
Use the same `input_id` as the request. A missing verdict blocks deployment.

### Reviewer V1 requests on weft-local

The reviewer exchange stays at version 1. Release evidence uses version 2.
The request identifies a release or a workflow run. The file roster is
nonempty and sorted by path. A change interval uses distinct resolved
`base_ref` and `head_commit` IDs. Deleted files use base bytes. For a release
without a usable interval, equal IDs mean review the declared HEAD files.
Every file must have status `C` in that scope. A workflow run always requires
distinct commits and exactly its bound task.

A release with zero tasks after excluding cancellations sends `roster.task_ids` as `[]`. The field
must be present. A null (nil) list is invalid. A reviewer built with the
older decoder rejects equal-commit requests and empty task lists. Rebuild
it with the current `plugins/weft-local/reviewer` codec before enabling it.

## Test locally

1. Put the source in the standard Go layout shown above.
2. Run `weft plugin install . --force`; the installer builds the binary when
   the Go layout is present.
3. Run `weft plugin list` and verify the plugin owns the intended components.
4. Run `weft docs list` to verify doc assets.
5. Select the bundled process and run `weft workflow show`, or create
   `.weft/process.yaml` and validate that local definition with the same command.
6. Invoke every declared tool/gate through the live host to prove the matching
   component handler exists.

The repository's `examples/weft-example/` directory is an asset/schema fixture,
not a complete runtime plugin: it has no binary implementation or component
handlers. Use the bundled `weft-local` plugin and
`core/plugin/transport` server tests as executable references.
