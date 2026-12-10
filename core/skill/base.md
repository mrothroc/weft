---
name: core
description: Core weft CLI basics, quest tracking, and workspace management
priority: 0
---

# weft CLI

weft uses a dynamic CLI surface generated from plugin tool schemas. The general invocation pattern is:

```
weft <tool> <action> [--flag value ...]
```

Tools and actions are discovered at startup from active plugins. Each plugin registers tools with typed parameters that become CLI flags. Use `weft --help` to see available tools; use `weft <tool> --help` to see actions and flags for a specific tool.

## Output Formatting

All commands accept `--output` (`-o`) to control output format:

- `text` (default) -- human-readable output for terminal use
- `json` -- structured JSON for piping to other tools or programmatic consumption
- `id` -- prints only the created/affected entity ID, useful for scripting and command chaining

When building automation or chaining commands, prefer `--output json` or `--output id`.

## Quest: Cognitive Focus Tracking

Quest is a LIFO stack that tracks what you are working on. It provides context continuity across tool invocations and conversation turns.

Actions:
- `weft quest status` -- show current focus (active quest and stack depth)
- `weft quest new --title "..."` -- push a new quest onto the stack
- `weft quest side --title "..."` -- push a side-quest (preserves parent context)
- `weft quest done` -- pop the current quest, return to parent
- `weft quest switch --id <id>` -- switch active quest without popping
- `weft quest journal --entry "..."` -- append a journal entry to the active quest
- `weft quest lobby` -- list all quests in the stack

Always check `quest status` at the start of a session to restore context. Use `quest side` for interruptions so you can return to the original task with `quest done`.

## Workspace

weft detects the project root by walking up from the current directory looking for a `.weft/` directory. Project-scoped configuration lives in `.weft/config.json`. The SDLC database (`.weft/sdlc.db`) stores all local project data.

Key paths:
- `.weft/config.json` -- project configuration (plugins, settings)
- `.weft/sdlc.db` -- SQLite database for local project state
- `~/.config/weft/config.json` -- user-scoped configuration (fallback)

If no `.weft/` directory is found, weft operates in a degraded mode with user-scoped defaults only.
