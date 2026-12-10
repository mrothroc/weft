---
name: plugin-authoring
description: >-
  Use when the user wants to create or change a weft plugin manifest, runtime
  component, bundled workflow, MCP tool, managed skill, slash command, gate, or
  entity declaration. Separates executable components from inventory-only and
  asset-only manifest sections, and points to the full plugin protocol guide.
---

# Authoring a weft plugin

First read the live reference:

```bash
weft docs get --topic plugin-authoring
```

The most important distinction is runtime ownership versus static assets:

<!-- weft:generated id=bundle-sections-skill -->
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
<!-- /weft:generated id=bundle-sections-skill -->

- A stdio plugin is booted only when it declares and wins at least one enabled
  `components` entry.
- `bundle.workflows` requires an enabled `patterns` component.
- `bundle.tools` requires a live handler for its named component (`tools` by
  default).
- Executable gates require a live `gates` component and protocol handler.
- `bundle.gates`, `bundle.executors`, and `bundle.entities` are
  inventory-only; they do not register implementations or provision storage.
- Docs, skills, and slash-command declarations are static assets and can ship
  from a zero-component plugin.

Slash commands install only for Claude Code today. Other client adapters report
them as skipped. Skills are supported for Claude Code, Cursor, Codex, Gemini,
and OpenCode.

Use `core/plugin/transport` for the init/heartbeat/request protocol, keep stdout
protocol-only, and verify every declared runtime capability through a live host
after installing the plugin.
