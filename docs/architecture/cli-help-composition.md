# CLI help composition: help is not an inventory

Entity commands are not hand-written. `internal/cli/pluginproxy` mirrors the active
plugin's advertised tool catalog into `weft <tool> <action>` commands, so what a
command accepts is decided at run time by the live plugin selection. `--help` is
rendered from a different, earlier tree. This page explains why the two differed,
what was fixed, and what still differs.

## How the two trees were built

`Execute()` pre-registers the command tree from a bootstrap pass, and `initApp`
(`internal/cli/root.go`) returns early on `--help`, deliberately, so help never
boots the App or touches a store. So the live `pluginproxy.Register(...)` never ran
for a help invocation, and help rendered the bootstrap tree, which read
`plugin.DiscoverEmbedded()`: the lowest-precedence manifest. `__complete` does not
take that early return, which is why shell completion told the truth while help
did not.

Measured before the fix, across every tool and action pair: 25 pairs whose flags
were registered but invisible in help; 12 pairs whose flags help advertised and the
command refused (`tasks update --status`, `projects create --priority` and
`code review --files` all errored at run time while listed); and 2 commands absent
from help entirely. The fix points the help bootstrap at full discovery, stamps
each tool with its own source rank, and deduplicates on the canonical precedence
ladder, **for a help invocation only**. Doing it on every command added a second
disk-discovery pass, which `TestAACapstone` caught by counting plugin-skip warnings.
`root.go` is unchanged.

The CLI applies `plugins_disabled` before it registers any embedded tool and
uses the same resolved config for the all-tier help pass. This keeps disabled
plugins out of the command tree even though registration is additive. If config
resolution fails, the CLI keeps the embedded declarations and emits one
`CLI_PLUGIN_DISCOVERY_DEGRADED` warning before skipping the all-tier pass. If
all-tier discovery fails after config resolves, the CLI keeps the enabled
embedded declarations and warns.

The "is this help?" decision runs before the live registration, against the
bootstrap tree, so it must not mistake an action the bootstrap cannot see for a
help request. When the static tree stops at a help-only parent such as the
host's `tasks` (which carries only `dispatch`) and a further word remains, that
word can name an action only the live catalog contributes: with weft-local
disabled, an installed plugin's `tasks get` is absent from the bootstrap tree.
Treating that as help skipped the live registration, and Cobra refused the
action's flags as unknown (`weft tasks get --task-id …` failed this way once
`plugins_disabled` reached the embedded pass, which had been hiding it behind
the disabled weft-local's stubs). Such a word now counts as help only with an
explicit help flag, or when it is Cobra's `help` usage word. An unknown word
therefore boots the App before Cobra prints the parent's usage.

## What still bites

- **`weft __complete <tool> <action> --` is the instrument for "what does this
  command actually accept".** It resolves the live tree. Use it on any host that
  predates the fix: believing help over the command once blocked a deploy for an
  hour, because `code review --release-id` had always been accepted and help never
  showed it.
- **Help lists the core `quest` command inside an initialized project.**
  The bootstrap and the live catalog share the static `quest` declaration in
  `internal/app` and require a selected project root with a `.weft` directory.
  Help can render the declaration at `CoreSourceRank` even when config resolution
  or enabled plugin discovery fails. App boot attaches the quest transport for dispatch.
- **The bootstrap tree is static discovery; dispatch uses the live
  `ActiveBundleTools()` selection.** Help can show inputs from a higher-ranked
  declaration whose plugin did not win component ownership, failed, or did
  not boot. When CLI registration reaches a lower-ranked live provider for
  the same tool, it can emit `PLUGIN_TOOL_HELP_DISPATCH_DIVERGENCE` once for that
  tool. The warning identifies both plugins and reports differing schema
  properties as `action.property` (or `property` for a command without actions)
  in `missing_from_dispatch` and `missing_from_help`. The catalog reads the
  skipped schema only when a higher-ranked declaration may differ from the
  live winner. Blocked fallbacks retain their existing
  `PLUGIN_TOOL_PRECEDENCE_INVERSION` error. Help continues to render from static
  discovery without booting the App.

## Required action inputs

Generated help marks unconditional inputs as required and describes alternative
groups. The CLI checks the effective request after merging typed flags,
positional input and input JSON. A missing input or conflicting alternatives
produce a local `INVALID_PARAMS` error before sending the tool request.
A conflict identifies which inputs came from flags and which came from JSON.
The plugin still owns value and policy validation.

Bootstrap checks each declaration with the same action-description renderer
used by the live catalog. A render error names the plugin, tool and schema
location. Bootstrap skips that declaration and continues registering siblings.
The help passes remain additive, so an already registered embedded declaration
can still appear when a higher-tier declaration of the same name is rejected.

## Guards

- `TestCLIMCPParameterParity` (`internal/cli/pluginproxy/`) compares CLI-reachable
  against MCP-declared parameters per tool and action, with a reasoned allowlist.
  Under mutation it names `releases update: allow_skip_code_review`, the earlier
  instance's own flag, so the class is guarded, not just the bug.
- `TestGeneratedRequiredInputs` checks required markers and observes sends and
  diagnostics across the generated catalog.
- `test/e2e/runtime/help_composition_test.go` asserts the rendered help end to end,
  because four per-stage unit tests all stayed green while the ordering between
  the stages was wrong.

## Rendering rules

- **Help renders a flag's JSON Schema `default`, `minimum` and `maximum`
  generically** (`internal/cli/pluginproxy/flag_codec.go`). Never hand-copy a limit into a
  schema description: list limits are generated from the pagination constants,
  and a duplicate would render twice.
- **Use `--output-format json` for CLI list, get, and search commands.**
  JSON list and search print pagination hints on stderr when the response
  reports `has_more`. The default table view remains limited to proxied
  actions named `list`. See [CLI JSON output](cli-json-output.md).
- **Result shapes.** Paginated lists return `{items,pagination}`, and so do
  `decisions search` and `knowledge history`; `knowledge search` keeps its own
  fields and adds `pagination`. Other non-paginated collections (dependencies,
  escalations) return `{data}`. Dependencies are `tasks add_dep` / `remove_dep` /
  `list_deps` (and the `releases` equivalents), not a static `deps` group.
