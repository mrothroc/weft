# Preamble migration: from CLAUDE.md / AGENTS.md / GEMINI.md to weft-sdlc

This guide is for users who currently rely on a global preamble file
(`CLAUDE.md`, `AGENTS.md`, `GEMINI.md`, `.cursorrules`) to teach an
AI assistant their software-development conventions — the PLAN.md
template, TDD cycle, walking-skeleton methodology, anti-patterns, and
debugging discipline.

In v6.1, weft ships those conventions as the **`weft-sdlc` plugin**:
a discoverable, install-able set of skills + slash commands that the
v6.0.5 install pipeline syncs into your AI client's skill / command
directories.

You can keep using your preamble — it still works. This guide
explains what now lives in the plugin, what should stay in your
preamble, and how to slim a 100-line preamble down to ~30 lines after
running `weft install`.

## What weft-sdlc replaces

When you install `weft-sdlc`, the following sections in your preamble
become redundant — your AI client will discover the same content via
the plugin's skills:

| Preamble section                                | Replaced by skill           |
|-------------------------------------------------|-----------------------------|
| PLAN.md template (Objective, Current State, …)  | `plan-structure`            |
| Walking skeleton vs. spike decision framework   | `walking-skeleton-vs-spike` |
| TDD cycle (Red / Green / Refactor)              | `tdd-cycle`                 |
| Brainstorming / intent exploration before code  | `brainstorming`             |
| "Evidence before assertions" / verification     | `objective-verification`    |
| No mocks / no TODOs / no skipped tests          | `anti-patterns`             |
| Reproduce / hypothesize / fix-root-cause        | `systematic-debugging`      |

Plus three slash commands for the most common scaffolding actions:

| Slash command  | Behavior                                              |
|----------------|-------------------------------------------------------|
| `/plan <obj>`  | Scaffold a 7-section PLAN.md for an objective         |
| `/spike <q>`   | Scaffold a time-boxed spike for a technical question  |
| `/skeleton <f>`| Scaffold a walking-skeleton plan, no-mocks reminders  |

## What stays in your preamble

Skills handle universal methodology. **Project-specific** and
**personal** content still belongs in your preamble:

- **Identity / contact** — your name, email, default git author.
- **Tooling preferences** — `bun` not `npm`, `rg` not `grep`, the
  exact `--project` / `--account` flags your cloud CLI expects.
- **Project paths and credentials** — service-account key locations,
  the absolute path to `~/.local/bin/weft`, your default project ID.
- **Harness-specific shortcuts** — your favorite Cursor rules,
  Claude Code settings, opencode workflow steps.
- **Domain conventions** — naming patterns specific to your codebase,
  a mapping from internal jargon to canonical terms.
- **Per-tool authentication** — the credential pattern for your
  cloud, the env vars your scripts expect.

If a piece of content is **universal** (would apply to any
software-engineering project), let `weft-sdlc` carry it. If it is
**specific** to your machine, your team, or your project, keep it in
the preamble.

## The managed-block convention

When you run `weft install --client codex` (or any preamble-style
client), weft inserts a **managed block** delimited by HTML comment
markers:

```markdown
<!-- weft-managed-start v=1 -->
…weft-sdlc skill content rendered into the preamble…
<!-- weft-managed-end -->
```

Only the content between the markers is owned by weft. Re-running
`weft install` updates the block in place. Uninstall strips the block
but preserves everything outside it. Edit anything you want above or
below the markers — weft will not touch it.

For per-file install targets (Claude Code skills, Cursor rules), the
guarantee is stricter: weft only writes files in `.claude/skills/`
and `.claude/commands/` (or the user-scope equivalents) and only
files with a provenance header naming `weft-sdlc` as the source.
Files that don't carry weft's provenance are never touched.

## On-demand vs. preamble loading

Different harnesses load skills differently. The same skill content
is delivered, but the cost model differs:

| Harness     | How skills load                                     | Cost shape                |
|-------------|-----------------------------------------------------|---------------------------|
| Claude Code | **On-demand** — matched by description, loaded when relevant | Pay only when triggered |
| Cursor      | **Always-on rules** — loaded into every prompt      | Pay every prompt          |
| Codex       | **Preamble block** in `AGENTS.md`                   | Pay every prompt          |
| Gemini CLI  | **Preamble block** in `GEMINI.md`                   | Pay every prompt          |
| opencode    | **Native skill tool** — on-demand                   | Pay only when triggered   |

Practical implication: on Claude Code / opencode, you can install all
seven `weft-sdlc` skills with negligible per-prompt cost. On
Cursor / Codex / Gemini, the preamble grows with each installed
skill, so you may want to be selective about which skills you keep
in user scope vs. project scope.

## Before / after examples

### Claude Code — `~/.claude/CLAUDE.md`

**Before** (~100 lines): your CLAUDE.md duplicates the PLAN.md
template, the TDD cycle, the walking-skeleton framework, the
anti-pattern catalog, and your tooling preferences.

**After** (`weft install --client claude-code --scope user`):

```markdown
# Personal preferences

- Email: <you@example.com>
- Default cloud project: <project-id>
- Always use --account=<you@example.com> for your cloud CLI
- Service account key: ~/.config/cloud/service-account-key.json
- Always `bun` not `npm`
- `ast-grep` is available; prefer it for AST-aware search
- `~/.local/bin/weft` is the canonical weft binary

# Project paths

- weft (OSS core): <path/to/your/weft/checkout>

# Harness-specific

- Always check `kubectx` before any kubectl command
- `mcp__pal__clink` codex is unlimited; prefer for content-heavy tasks
```

About 30 lines. Skills handle the rest, on-demand.

### Cursor — `.cursor/rules/`

**Before**: a handful of `.cursorrules` files duplicating the same
TDD / planning / verification content.

**After** (`weft install --client cursor --scope project`):

- `.cursor/rules/weft-sdlc-plan-structure.mdc` (managed by weft)
- `.cursor/rules/weft-sdlc-tdd-cycle.mdc` (managed by weft)
- `.cursor/rules/weft-sdlc-objective-verification.mdc` (managed)
- … one file per skill …

Your project-specific rules (codebase patterns, internal jargon)
stay where you wrote them. The weft-managed rules carry a provenance
header so `git diff` makes the source obvious.

### Codex — `~/.codex/AGENTS.md` or repo `AGENTS.md`

**Before** (~80 lines): your AGENTS.md preamble lists the universal
SDLC rules followed by your tooling and project notes.

**After** (`weft install --client codex --scope user`):

```markdown
# Personal preferences (user-authored)
- Email: <you@example.com>
- Always use --account=<you@example.com> for your cloud CLI
- Always `bun` not `npm`
- ~/.local/bin/weft

<!-- weft-managed-start v=1 -->
# Skills (managed by weft)

## weft-sdlc/plan-structure
…rendered skill body…

## weft-sdlc/tdd-cycle
…rendered skill body…

## weft-sdlc/walking-skeleton-vs-spike
…rendered skill body…

…all seven skills rendered as sections within the managed block…
<!-- weft-managed-end -->

# Project-specific notes (user-authored)
- Branch naming: feat/<release>-<slug>
- Default region: us-central1
```

The managed block is owned by weft. The user-authored sections above
and below are yours forever.

### Gemini CLI — `~/.gemini/GEMINI.md`

Same shape as the Codex example. The managed block is delimited by
the same HTML comment markers. User content above and below is
preserved across re-installs and uninstalls.

### opencode — `.agents/skills/`

opencode's native `skill` tool reads from `.agents/skills/` (and
several other paths). `weft install --client opencode --scope project`
writes the seven skills into `.agents/skills/<id>.md`. Slash commands
are exposed via opencode's native command surface where supported.

## Migration steps

1. **Install the plugin** for your harness:
   ```
   weft install --client claude-code --scope user
   weft install --client cursor --scope project
   weft install --client codex --scope user
   weft install --all  # detect installed harnesses, deploy to each
   ```
2. **Read the diff before applying** — every install supports
   `--dry-run` and prints the exact files / blocks it would write.
3. **Trim your preamble** — delete the sections that the table above
   marks as replaced. Keep the personal / tooling / project sections.
4. **Verify** — open a fresh session with your AI client and ask a
   planning / TDD question. Confirm the assistant references the
   `weft-sdlc` skill rather than your old preamble content.
5. **Commit** — your slimmed preamble goes back into version control
   exactly as before; nothing about source control changes.

## Uninstalling

`weft uninstall --client <name>` reverses the install:

- Per-file installs: removes only the files weft wrote (those with
  the weft-sdlc provenance header).
- Managed-block installs: strips the block, leaves user content
  intact.
- Idempotent: re-running uninstall is a no-op.

If you want to disable the plugin without uninstalling, add
`weft-sdlc` to `plugins_disabled` in your `.weft/` config. Re-running
`weft install` then removes the plugin's contributions on the next
sync.

## Why this matters

Preamble content is invisible to anyone but you. It doesn't version
with the project, doesn't render in the AI client's "available
skills" listing, and drifts as conventions evolve. Skills are
discoverable, versioned with the binary, and shared across every
weft user. The migration is one-way only in the sense that your
preamble gets shorter — your conventions stay exactly the same.
