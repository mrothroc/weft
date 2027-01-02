# weft

**Your agent and harness can change. Your rules still apply.**

Weft is a tool for your coding agent. Tell your agent what you want and
which checks must pass. It uses Weft to launch workers, track parallel
changes and send work back for revision while you move on to something else.

`AGENTS.md` gives your agent instructions. Weft enforces the gates you
define in YAML, even when different models handle different stages.

[Website](https://wefthq.dev) · [Examples](https://wefthq.dev/examples.html) · [Try it with your agent](#first-useful-result)

![Claude Code specifies three CSV columns. Codex reports success and the unit test passes, but a Weft gate catches the missing currency column. Codex fixes it, both checks pass, and Pi writes the docs without another prompt from you.](docs/demos/verification-gate.gif)

The unit test passed. A separate check caught the missing currency column
before the next agent wrote the docs. This local run used scripted agents.
[See the transcript and workflow YAML](docs/demos/verification-gate.md).

## First useful result

Open your coding agent in a repository with tests. If it can run terminal
commands, give it this request:

```text
Use Weft in this repo. Follow the first-use guide and document how to
run one test in the README. Run the exact command you wrote. Only mark
the task complete if it passes. Show me the diff, output and task history.
```

If Weft isn't installed, point your agent to the [release binary](#from-release-binaries)
or install it yourself. The guide is available with `weft docs get --topic first-use`.
Your agent runs the check and records the result in the local SQLite database.
You don't need a Weft account, MCP setup or a separate worker.

For the next task, stay in the same conversation. Try “Add a second example
for a failing test and check that it fails for the reason we expect.”

**Want to see Weft send work back?** On macOS or Linux with Go and a
signed-in coding agent CLI, try this separate exercise. It uses your model account.

```text
Use Weft's first-workflow guide in a new disposable repository.
Let the worker break the build and fix it without my help. Show me
the failed gate, the revision and the passing verdict in order.
```

Your agent can read the exercise with `weft docs get --topic first-workflow`.
Using v0.21.0? Give it the [two setup notes for that release](AGENTS.md#using-weft-for-the-first-time).

### Try Weft from the terminal

Prefer to run the commands yourself? Try a small task in a disposable repository.

1. After [installation](#installation), create a practice repository outside
   the Weft clone. The `-c` options set an identity for the first commit only.

   ```bash
   mkdir ~/weft-practice && cd ~/weft-practice && git init
   git -c user.name='Weft Practice' -c user.email=practice@example.invalid commit --allow-empty -m init
   ```

2. Complete one task from the terminal. No assistant registration or worker is
   needed; replace `<project-id>` and `<task-id>` with the IDs each command
   prints:

   ```bash
   weft init
   weft projects create --name 'My first project'
   weft tasks create --project-id <project-id> --name 'Document the project purpose' \
     --description 'Create PURPOSE.md containing First useful result.' \
     --acceptance-criteria "test -s PURPOSE.md && grep -q 'First useful result' PURPOSE.md"
   weft tasks claim --task-id <task-id> --agent-id first-use-agent
   weft tasks update --id <task-id> --status in_progress
   weft tasks log_progress --task-id <task-id> --agent-id first-use-agent --percentage 0 \
     --notes 'Writing the project purpose, then checking the acceptance command.'
   # Continue logging progress as work advances.
   echo 'First useful result' > PURPOSE.md
   test -s PURPOSE.md && grep -q 'First useful result' PURPOSE.md && echo 'acceptance passed'
   weft tasks complete --task-id <task-id> --agent-id first-use-agent \
     --summary 'PURPOSE.md added; the acceptance command exited 0.'
   weft tasks list_status_history --task-id <task-id>
   ```

   Completion requires the move to `in_progress`. Log your approach immediately
   because your claim expires after 30 minutes without progress.

   The history lists `todo` → `claimed`, `claimed` → `in_progress` and
   `in_progress` → `completed`, newest first; the completion row carries your
   summary as its `change_reason`.

### Connect your agent over MCP (optional)

To give your agent direct access to the same task history, run the command
for your client from the repository root, then restart the client.

```bash
# Claude Code (project scope)
weft install --client claude-code --scope project --install-db "$PWD/.weft/sdlc.db"

# Codex (user scope)
weft install --client codex --install-db "$PWD/.weft/sdlc.db"
```

Ask your agent to show the most recent task in that project. For other clients,
see [Set up with your AI assistant](#set-up-with-your-ai-assistant).

`weft init` writes `.weft/.gitignore`, which keeps weft's databases,
credentials and runtime state out of Git; commit that file. Do not commit what
`weft install` writes: `.mcp.json` and, under `.claude/`, its skills, commands
and `.weft-managed-index.json`. They hold this machine's paths and install
state, and a committed copy without this machine's index is treated as
user-authored, so later installs refuse to update it. A project-scope
`weft install` ends by printing the exact `.gitignore` lines for what it wrote;
add them to your `.gitignore` and run `weft install` on each machine.

### What to try next

Run `weft docs get --topic first-use-recipes` for parallel tasks, decisions
across sessions, custom checks and model selection. For setup help, run
`weft docs get --topic first-use` or request `first-use` through MCP.
Already joining an assigned task? Read `weft docs get --topic agent-onboarding`.

### Run one local prompt

Choose foreground ad hoc for a local job whose result you can wait for. Use
`--placement pool` to submit to a configured worker queue and return on
acceptance. Ad hoc dispatch has no detached mode: it always
runs in the foreground.

With an installed, authenticated engine CLI and a committed Git baseline, start
with `weft tasks dispatch --help`, then run:

```sh
weft tasks dispatch --placement adhoc --prompt "Write a short repository layout summary in layout-notes.md" --executor codex --model <model> --root "$PWD"
```

Replace `<model>` with a model your engine CLI can run. A fresh install has no
default model: the default workflow's first stage opens a native engine session,
and without `--model`, a `model` for the executor in `daemon.yaml`, or
`execution.model` on the stage, dispatch is refused with `STAGE_MODEL_REQUIRED`.
Weft runs the engine in a separate provisioned checkout and retains a local
branch without pushing it. Save the run ID, branch, base and head when
reported. Read the final `outcome=` using the exit table in dispatch help.
Use `weft run --help` to find retained failure diagnostics. Check task status
and gate verdicts separately, and verify the result independently before
using it.

Run `weft docs get --topic executor-adapters` for engine readiness, timeouts,
the result fields and how to inspect a failed run.

## Where weft fits

Weft sits below a team tracker. Tickets in GitHub Issues, Linear, or Jira carry
the feature, its benefit, and team triage; one ticket becomes one weft release
(or epic), and that release is the implementation plan. Its tasks, ordering,
acceptance criteria, gates, and evidence stay with the people and agents doing
the work. Size the ticket first: one release, a release train, or a one-off job.
Plan size and execution are separate choices; a one-off job or a release task
can run through foreground ad hoc dispatch (`weft tasks dispatch --placement
adhoc`), a pool worker, or your own agent. Choose the engine from what you have
installed and logged in (`weft docs get --topic release-planning` § "Choose An
Engine For Ad Hoc Dispatch") and run the § "Before Your First Ad Hoc Run"
checklist before the first run. Weft does not import tickets as tasks or export
tasks as tickets, and there is no tracker sync. Link the work back to its ticket
with a `ticket:<system>:<id>` release label — for example
`ticket:github:owner/repo#123` or `ticket:linear:ABC-123` — and find a ticket's
releases with `weft releases list --label`.

## Features

- **MCP server** (stdio transport) for seamless integration with AI coding assistants
- **CLI** for direct terminal use
- **Plugin system** — storage, gates, tools, and workflows come from plugins resolved by source precedence; third-party extensible
- **Local SQLite storage out of the box** — the bundled `weft-local` plugin works fully offline with no account
- **Agent orchestration** — dispatch through `weft tasks dispatch`: `--placement pool` queues to a plugin worker; `--placement adhoc` runs once in-process with the same runner, gates and finalizer. Ad hoc runs support per-stage engines, models and session continuity; pool placement refuses unsupported stage settings. See [dispatch and placement](docs/architecture.md#dispatch-and-placement) and [stage execution settings](docs/architecture/stage-execution-settings.md).
- **Verification gates** — deterministic structural checks; an installed review plugin can add AI-powered gates
- **Escalation protocol** — gate-paused workflows that surface human decisions
- **Project management** — organize projects with releases, epics, and journeys
- **Task management** — create, assign, and track tasks with priority, status, and dependencies
- **Design documents** — store and review structured design documents linked to tasks
- **Decision records** — track architectural and technical decisions per project
- **Quest system** — cognitive focus tracking with a LIFO quest stack and workstream isolation
- **Pluggable capabilities** — an installed plugin can supersede any single component (storage, gates, review, the daemon) while everything else stays on the bundled default
- **Designed for AI–human collaborative development workflows**

## Installation

<!-- weft:generated id=git-minimum-readme -->
Supported minimum: Git 2.36.0, for all of weft.
Managed workspaces, engine launch and workspace binding depend on Git 2.31–2.36 features and refuse older Git with a typed error. Other paths may happen to work on older Git but are unsupported.
<!-- /weft:generated id=git-minimum-readme -->

The minimum comes from `git worktree list --porcelain -z`, introduced in
[Git 2.36](https://github.com/git/git/blob/v2.36.0/Documentation/RelNotes/2.36.0.txt).
Git 2.32 config isolation is covered by this minimum. Git 2.45 lazy-fetch protection
has an older-Git mitigation: partial-clone/promisor repositories are refused.
Git 2.46 empty push-URL reset has deny-only fallback A; see
[the runner contract](docs/architecture/runner-contract.md#cooperative-engine-launch-safeguards).
See the [Git invocation inventory](docs/architecture/git-requirements.md) for floors and sources.

If you already use weft-local, see [upgrading and restoring the SQLite store](docs/migrate-and-escape.md#upgrading-a-weft-local-sqlite-store).

### From source

```bash
go install wefthq.dev/weft/cmd/weft@latest
```

**`go install` installs the host only.** For SDLC workflows with the bundled
weft-local provider, use `make install` below or use a [release binary](#from-release-binaries).
The Go-installed binary's module version is available through `go version -m`.

To build with the bundled provider, clone the repository and use its workspace-aware
target. Follow the pinned toolchain instructions in [CONTRIBUTING.md](CONTRIBUTING.md#local-toolchain-and-linter-recipe).

The build needs Go (see the pin note below), Git 2.36 or newer, and, for the
toolchain support guard, `jq` and `curl` 8.4 or newer.

```bash
git clone https://github.com/mrothroc/weft.git
cd weft
make install                          # builds, then copies weft to ~/.local/bin (override with INSTALL_DIR=...)
export PATH="$HOME/.local/bin:$PATH"  # add this line to your shell profile to keep it
weft --version
```

The first build needs network access: it downloads Go modules, and the
toolchain guard fetches and caches Go's support-window evidence (see
[CONTRIBUTING.md](CONTRIBUTING.md#local-toolchain-and-linter-recipe)). Using
weft afterwards needs no account and no network. A supported Go newer than the
repository's pin (such as a later patch release) is fine for `make build`;
`make check` and `make lint` need the exact pinned version.

`make install` puts a copy of the binary on your PATH. Use `make build` alone
only when you want a local `./weft` in the clone, for example while working on
weft itself.

`weft install` writes the absolute path of the binary it runs as, with symlinks
resolved, into the assistant's MCP configuration. Install a copy as above rather
than symlinking the clone's `./weft`: otherwise rebuilding or moving the clone
changes or breaks what the assistant runs. After pulling and rebuilding, run
`make install` again to update the copy, and rerun `weft install` if you move it.

### From release binaries

Install the `weft-<TAG>-<os>-<arch>` asset for your platform; it already includes the bundled weft-local provider. The examples below use [v0.22.0](https://github.com/mrothroc/weft/releases/tag/v0.22.0). For a newer [release](https://github.com/mrothroc/weft/releases/latest), substitute its tag in the commands.

| Platform | Asset |
|---|---|
| macOS, Apple silicon | `weft-v0.22.0-darwin-arm64` |
| macOS, Intel | `weft-v0.22.0-darwin-amd64` |
| Linux x86-64 | `weft-v0.22.0-linux-amd64` |
| Linux ARM64 | `weft-v0.22.0-linux-arm64` |
| Windows x64 | `weft-v0.22.0-windows-amd64.exe` |
| Windows ARM64 | `weft-v0.22.0-windows-arm64.exe` |

The `weft-local-<TAG>-*` assets are the same bundled plugin binary published on its own; you do not need them to install or use weft. They exist so the bundled provider can be inspected or checksummed separately.

#### macOS and Linux

```sh
VERSION=v0.22.0
ASSET="weft-${VERSION}-$(uname -s | tr '[:upper:]' '[:lower:]')-$(uname -m | sed -e 's/x86_64/amd64/' -e 's/aarch64/arm64/')"
cd "$(mktemp -d)"
curl -fsSLO "https://github.com/mrothroc/weft/releases/download/${VERSION}/${ASSET}"
curl -fsSLO "https://github.com/mrothroc/weft/releases/download/${VERSION}/checksums.txt"
sha256() { if command -v sha256sum >/dev/null; then sha256sum "$@"; else shasum -a 256 "$@"; fi; }
grep " ${ASSET}\$" checksums.txt | sha256 -c - &&
  mkdir -p "$HOME/.local/bin" &&
  install -m 755 "$ASSET" "$HOME/.local/bin/weft"
export PATH="$HOME/.local/bin:$PATH"
weft --version
```

The checksum check prints `<asset>: OK`, and `weft --version` prints `weft version v0.22.0`. The install step runs only when the checksum check passes, so a `FAILED` line (or no matching line) leaves nothing installed. `ASSET` resolves to one of the names in the table above, so you can confirm it with `echo "$ASSET"`; set `VERSION` to any release tag.

Keep weft on PATH:

```sh
# bash
echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.bashrc
# zsh
echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.zshrc
# fish
fish_add_path ~/.local/bin
```

A macOS binary downloaded with a web browser is quarantined and Gatekeeper refuses it; clear the attribute with `xattr -d com.apple.quarantine <file>` before installing. Downloading with `curl` as above sets no quarantine attribute.

#### Windows (PowerShell)

```powershell
$Version = 'v0.22.0'
$Asset = "weft-$Version-windows-amd64.exe"   # on Windows on ARM: "weft-$Version-windows-arm64.exe"
$Dir = Join-Path $env:LOCALAPPDATA 'Programs\weft'
New-Item -ItemType Directory -Force -Path $Dir | Out-Null
$Base = "https://github.com/mrothroc/weft/releases/download/$Version"
Invoke-WebRequest -UseBasicParsing -Uri "$Base/$Asset" -OutFile "$Dir\$Asset"
Invoke-WebRequest -UseBasicParsing -Uri "$Base/checksums.txt" -OutFile "$Dir\checksums.txt"
$Expected = ((Get-Content "$Dir\checksums.txt" | Where-Object { $_ -match " $([regex]::Escape($Asset))$" }) -split '\s+')[0]
$Actual = (Get-FileHash -Algorithm SHA256 -Path "$Dir\$Asset").Hash
if (-not $Expected -or $Actual -ne $Expected) { Remove-Item "$Dir\$Asset"; throw "SHA-256 mismatch for $Asset" }
Move-Item -Force "$Dir\$Asset" "$Dir\weft.exe"
$UserPath = (Get-Item 'HKCU:\Environment').GetValue('Path', '', 'DoNotExpandEnvironmentNames')
if (($UserPath -split ';') -notcontains $Dir) { New-ItemProperty -Path 'HKCU:\Environment' -Name Path -PropertyType ExpandString -Value "$Dir;$UserPath" -Force | Out-Null }
$env:Path = "$Dir;$env:Path"
weft --version
```

The hash comparison is case-insensitive (`-ne` in PowerShell). The `HKCU:\Environment` lines add the folder to your user PATH, keeping entries such as `%USERPROFILE%\bin` unexpanded; terminals opened after you sign out and back in see it, and the `$env:Path` line covers the current one.

Release binaries lag `main` until the next `v*` tag; see [§ Limits and rollout, item 1](docs/architecture/host-binary-staleness.md#limits-and-rollout).
Windows binaries currently do not support running the worker or engines; managed workspaces and engine launch are Linux and macOS only ([ADR 0024](docs/adr/0024-stage-artifacts-unix-only.md)).

## Set up with your AI assistant

After installing the binary, register weft as an MCP server with your AI assistant. The fastest path is the `weft install` subcommand — it writes an idempotent entry into your client's MCP config, resolving the absolute path of the running weft binary so the assistant can spawn it on demand.

```bash
# Pick the client you use:
weft install --client claude-code   # writes ~/.claude.json
weft install --client cursor        # writes ~/.cursor/mcp.json
weft install --client codex         # writes ~/.codex/config.toml

# Or install into every detected client at once:
weft install --all
```

`weft install` does two things in one pass: it registers the MCP server entry and syncs bundled skills, including first-use and SDLC guidance from `weft-sdlc` and platform-authoring guidance from `weft-platform` (e.g. `custom-workflow`, `gate-authoring`) into the client's skill directory (e.g. `~/.claude/skills/`). Each managed file carries a `<!-- weft-managed: ... -->` provenance comment, and an index at `<client-config-dir>/.weft-managed-index.json` records every file weft wrote. **Custom skill files you authored yourself are never touched** — weft only manages files it can identify by index entry. See `weft docs get --topic plugin-authoring` for the bundle schema and conflict policies.

Then **restart your assistant** so it picks up the new MCP server. Ask it something like *"create a weft project for this repo and add a task"* — the SDLC tools described below should be available.

Useful flags:

| Flag | Purpose |
|------|---------|
| `--scope user` (default) | Write to your user-level config (e.g. `~/.claude.json`). |
| `--scope project` | Write to the current repo's config (e.g. `<repo>/.mcp.json`, `<repo>/.cursor/mcp.json`). Codex CLI does not support per-project config and is gracefully skipped. |
| `--install-db <path>` | Override the `WEFT_DB` value in the entry's env. Default: `~/.weft/sdlc.db`. |
| `--dry-run` | Print the rendered config without writing. |
| `--all` | Install into every client detected (config file present OR binary on `PATH`). |

To remove the entry without disturbing other MCP servers in your config:

```bash
weft uninstall --client claude-code
weft uninstall --all
```

### What you get out of the box

`weft install` registers the bundled `weft-local` plugin — a complete offline SDLC toolchain backed by a local SQLite database. **No account, no login, no network access required.** The MCP server exposes:

| Tool | What it does |
|------|--------------|
| **projects** | Create and manage projects. |
| **releases** | Plan releases, link dependencies, run a deterministic plan review. |
| **epics** | Group related work into epics. |
| **journeys** | Define user journeys that cut across epics. |
| **tasks** | Create, claim, release, complete, and log progress on tasks; manage dependencies and batch operations. |
| **designs** | Store and review structured design documents linked to tasks. |
| **decisions** | Record and search architectural and technical decisions. |
| **knowledge** | Knowledge-graph operations: decide, search, relate, context, history, patterns. |
| **code** | Run deterministic static code-review checks on named files; a release-scoped review records the evidence the deploy gate requires. |
| **quest** | Cognitive focus tracking with a LIFO quest stack and workstream isolation. |

The bundled plugin also ships pattern definitions (the `software-engineering` and `simple-pipeline` workflows), embedded docs (try `weft docs list`), and the deterministic gate suite. You can be productive immediately — point your assistant at a repo and ask it to plan and execute work.

### Plugins

**Most users never need to install a plugin.** The bundled `weft-local` plugin ships inside the `weft` binary: no download, registry, account, or network is required. `weft init` creates `.weft/`, and the first command that writes creates the SQLite store at `<project-root>/.weft/sdlc.db`.

```bash
weft init          # Initialize the fully offline default.
weft projects create --name "My Project"
```

#### See what is active

`weft plugin list` shows the plugins available to the current project, one row per plugin with the source it was resolved from and the capabilities it can provide. On a fresh install, with nothing added, everything comes from inside the binary: the default `weft-local` plugin reports source `bundled`, and the other built-in plugins report `embedded`. Both ship inside the `weft` binary and differ only in precedence rank (below); a `bundled` plugin also shows the cache directory it runs from. `installed` and `project` mean a plugin was installed onto disk.

#### Precedence

Capabilities are resolved by source precedence. The highest-ranked source that provides a component wins:

| Source | Location | Rank |
|--------|----------|------|
| `project` | `<project-root>/.weft/plugins/` | highest |
| `installed` / `user` | `~/.weft/plugins/` | |
| `embedded` | Ships inside the `weft` binary | |
| `bundled` | The default `weft-local` plugin, also inside the binary | lowest |

The bottom two tiers both ship inside the binary and differ only in rank. The default `weft-local` plugin sits at the very bottom, which is what lets anything you install supersede it.

Two properties are worth internalizing:

- **Resolution is per component, not per plugin.** Storage, gates, tools, workflows, and the rest are selected independently, so an installed plugin can supersede exactly one capability and leave everything else on the default.
- **A plugin name resolves once, at its highest tier.** Install the same plugin both to `~/.weft/plugins/` and to `<project-root>/.weft/plugins/` and the project-local copy wins; `weft plugin list` reports the winning tier only.

That second property is directly observable with the example plugin in this repository. Installing it for your user account (`weft plugin install ./examples/weft-example`) lists it as `user`:

```text
NAME           VERSION  SOURCE    TRANSPORT  COMPONENTS
weft-example   1.0.0    user      stdio
weft-local     0.1.0    bundled   stdio      storage, gates, patterns, daemon
weft-platform  0.1.0    embedded  stdio
weft-sdlc      0.1.0    embedded  stdio
```

Installing it again with `--project` shadows that copy, and the reported source flips to `project`:

```text
NAME           VERSION  SOURCE    TRANSPORT  COMPONENTS
weft-example   1.0.0    project   stdio
weft-local     0.1.0    bundled   stdio      storage, gates, patterns, daemon
weft-platform  0.1.0    embedded  stdio
weft-sdlc      0.1.0    embedded  stdio
```

Removing the project-local copy returns the listing to `user`.

#### Install from the registry

`weft plugin search` lists what the registry publishes; `weft plugin install` fetches and installs it by name.

```bash
# Discover what is available.
weft plugin search

# Install the version the registry publishes.
weft plugin install <name>

# Pin an exact version.
weft plugin install <name>@<version>
```

An install prints the index it consulted, the resolved version, and where the plugin landed:

```text
Fetching plugin index from https://registry.wefthq.dev/v1/index.json...
Installing <name> (<version>)...
Installed plugin "<name>" (<version>) to ~/.weft/plugins/<name>
```

Installs go to `~/.weft/plugins/` by default. Use `--project` to install into the current repository instead, or `--force` to overwrite an existing installation:

```bash
weft plugin install <name> --project
weft plugin install <name> --force
```

| Flag | Purpose |
|------|---------|
| `--project` | Install into `<project-root>/.weft/plugins/` instead of `~/.weft/plugins/`. |
| `--force` | Overwrite a plugin of the same name that is already installed. |
| `--registry <url>` | Use a different registry index instead of the default. |
| `--no-build` | For local-directory installs, skip building from Go source. |

#### The registry

The default registry index is `https://registry.wefthq.dev/v1/index.json`. Every entry carries a per-platform download URL and a SHA-256 checksum, and weft verifies the checksum of what it downloads before installing.

Point weft at a different index with `--registry <url>`, accepted by `weft plugin search`, `weft plugin install`, and `weft plugin update`:

```bash
weft plugin search --registry <url>
weft plugin install <name> --registry <url>
weft plugin update <name> --registry <url>
```

#### Install from a local directory

Pass a directory to install a plugin under the normal precedence rules:

```bash
# Install into ~/.weft/plugins/.
weft plugin install ./path/to/plugin

# Install into this repository only.
weft plugin install ./path/to/plugin --project
```

An argument that contains a path separator, starts with `.`, or names an existing directory is treated as a local install rather than a registry lookup. The installed plugin is reported the same way a registry install is:

```text
Installed plugin "weft-example" (1.0.0) to ~/myrepo/.weft/plugins/weft-example
```

If the directory is a Go plugin source layout — `go.mod` at the root plus `cmd/<plugin-name>/main.go` — the installer runs `go build` for you and copies the resulting binary into the install tree, so there is no separate build step. The build runs before the install is committed, so a build failure leaves any previous install untouched. Pass `--no-build` to skip it and copy the manifest only:

```bash
weft plugin install ./path/to/plugin --no-build
```

See [docs/plugin-dev.md](docs/plugin-dev.md) for the full plugin development loop.

#### Remove a plugin

```bash
weft plugin uninstall <name>
```

Uninstall checks the project-local plugin directory first, then the user directory, and removes the first copy it finds:

```text
Removed plugin "weft-example" from ~/myrepo/.weft/plugins/weft-example
```

#### Moving your data between stores

Your whole work graph exports to a single open, versioned JSON file that imports
into any weft store, so you can move work between checkouts or between storage
providers at any time: see **[Export and import](docs/migrate-and-escape.md)**.

### Manual setup (any MCP-compatible client)

If your client is not yet supported by `weft install` (or you prefer to hand-edit), add an MCP server entry yourself.

JSON clients (Claude Code at `~/.claude.json`, Cursor at `~/.cursor/mcp.json`, etc.):

```json
{
  "mcpServers": {
    "weft": {
      "type": "stdio",
      "command": "weft",
      "args": ["mcp"],
      "env": {
        "WEFT_DB": "/path/to/your/sdlc.db"
      }
    }
  }
}
```

(The `"type": "stdio"` field is required by Claude Code; Cursor accepts the entry without it.)

TOML clients (Codex at `~/.codex/config.toml`):

```toml
[mcp_servers.weft]
command = "weft"
args = ["mcp"]

[mcp_servers.weft.env]
WEFT_DB = "/path/to/your/sdlc.db"
```

Whichever route you take, restart the assistant after editing the config.

## Usage

### MCP server

Once registered (via `weft install` or the manual config above), the assistant launches weft for you on demand. You can also run the server directly for debugging:

```bash
weft mcp
```

### CLI

Use weft directly from the terminal for project management:

Entity lists (releases, tasks, epics, journeys, designs and decisions) and
knowledge search require project scope. Create a workspace, assign its projects,
and run `weft workspace bind <workspace-name>`, or pass `--project-id <id>`;
`--all-projects` explicitly includes every project and unassigned rows.
`weft projects list` lists the project catalog and does not require workspace scope.

<!-- weft:generated id=skill-list-reference -->
`weft skill list` prints every managed skill shipped by the active plugins,
one row per skill with its plugin id, stem, source (`<plugin>/<id>`) and the
weft-managed header's content hash. `weft skill list --output-format json`
emits the same rows as a JSON array with keys `plugin`, `stem`, `source` and
`hash`.
<!-- /weft:generated id=skill-list-reference -->

```bash
# Projects
weft projects create --name "My Project"
weft projects list
weft projects get <id>

# Workspaces (bind the current checkout)
weft workspace create main
weft workspace assign main <project-id>
weft workspace bind main

# Releases
weft releases create --project-id <id> --name "v1.0.0"
weft releases list --project-id <id>

# Tasks
weft tasks create --project-id <id> --name "Implement login" --priority high
weft tasks list --project-id <id>
weft tasks claim --task-id <id> --agent-id <your-agent-id>
weft tasks update --id <id> --status in_progress
weft tasks log_progress --task-id <id> --agent-id <your-agent-id> --percentage 0 --notes "<describe your approach>"
# Continue logging progress as work advances.
# Implement and run the acceptance checks before completing:
weft tasks complete --task-id <id> --agent-id <your-agent-id> --summary "<actual verification evidence>"

# Epics and journeys
weft epics create --project-id <id> --name "User Authentication"
weft journeys create --name "Login Flow" --epic-id <id>

# Designs: authoring and review guidance
weft docs get --topic design-documents

# Knowledge graph (decisions, relationships, patterns)
weft knowledge decide --project-id <id> --title "Use PostgreSQL" --rationale "Mature RDBMS" --decided-by human
weft knowledge search --project-id <id> --query "database"

# Quest (cognitive focus tracking)
weft quest new --title "Implement auth module"
weft quest side --title "Fix failing test"
weft quest done --summary "Auth module complete"
weft quest status
weft quest switch "auth"

# Configuration
weft config list
weft config set export.enabled true
weft config unset export.enabled

# Version
weft version
```

### Storage location

The optional MCP setup in the quickstart sets `--install-db` to the repository store so MCP and
CLI agree. Without that flag, `weft install` writes a user-level store path
(`~/.weft/sdlc.db`) into the MCP entry. That explicit setting overrides the
normal CLI default described below.


Weft stores its SDLC database at `<project-root>/.weft/sdlc.db`, where the project root is determined by walking up from CWD to find a `.git` or `.weft` directory (similar to how git finds its repo root). If no marker is found, the current directory is used.

You can override this with the `WEFT_DB` environment variable or the `--db` flag:

```bash
export WEFT_DB=/path/to/custom/sdlc.db
# or
weft --db /path/to/custom/sdlc.db projects list
```

### Environment variables

| Variable | Purpose | Default |
|----------|---------|---------|
| `WEFT_WORKSPACE` | Host-injected workspace name, resolved from directory bindings at plugin attachment time. Ambient shell values are ignored. Rebinds take effect on the next CLI invocation or daemon restart. | Empty when unbound |
| `WEFT_DB` | Override database file path | `<project-root>/.weft/sdlc.db` |
| `WEFT_API_URL`, `WEB_APP_URL`, `WEFT_API_TOKEN`, `WEFT_AUTH_TOKEN` | Forwarded to an installed plugin that provides the `auth` component, for its remote API, browser login and CI tokens. weft-local has no auth component and ignores them. | (supplied by that plugin) |
| `WEFT_WORKER_CREDENTIAL` | Requests a remote worker. With weft-local's daemon, `weft worker start` refuses while it is set; unset it to run the local worker. | (none) |

### Workers

`weft worker start` runs a worker that drains this project's local task queue; it
needs no login and no credential. `-d` runs it detached, `weft worker list` shows
running workers, and `weft worker logs` reads a detached worker's log. Dispatch work
to it with `weft tasks dispatch`.

`weft auth` and `weft worker register` exist for installed plugins that provide an
`auth` component or a remote worker backend; with only weft-local they report that
no such provider is active. Such a plugin documents its own login and worker
registration. The host-side contract it relies on is
[docs/architecture/worker-credential-auth-boundary.md](docs/architecture/worker-credential-auth-boundary.md).

## Architecture at a glance

Weft runs both as an MCP server (for Claude Code and other MCP clients) and as a standalone CLI. At its heart it is a **generic process runner**: the core **owns no domain**. It provides domain-neutral primitives — a YAML process engine, a gate-enforcing transition runner, a worker engine, an executor framework, and the host↔plugin protocol — and routes every domain capability to whichever plugin is active. All SDLC vocabulary (projects, tasks, releases, designs, epics, journeys, decisions, reviews) lives in a plugin, never in the core.

Capabilities (storage, gates, tools, workflows) are resolved by **source precedence** — the highest-ranked source that provides a component wins:

1. **project-local** — a plugin under the current repo (highest priority)
2. **user-installed** — a plugin installed with `weft plugin install`
3. **embedded** — plugins compiled into the host binary
4. **bundled** — the default `weft-local` plugin (lowest priority)

The bundled `weft-local` plugin is the default and needs no setup. An installed plugin can **supersede** it for the components it provides — for example, to add AI-powered code/design/plan reviews or a hosted storage/sync backend. Installing such a plugin is entirely optional; weft is fully functional with the bundled default alone.

For the full picture, see [docs/architecture.md](docs/architecture.md) and [docs/plugin-equivalence.md](docs/plugin-equivalence.md).

## Development

### Prerequisites

- Go 1.27+ (use the pinned toolchain; see CONTRIBUTING.md)
- SQLite (bundled via `modernc.org/sqlite`, no CGO required)

### Build and test

```bash
make build       # Build the binary
make test        # Run unit and integration tests
make test-race   # Run tests with race detector
make test-e2e    # Build binary and run end-to-end tests
make vet         # Run go vet
make check       # Run vet + test (CI target)
make clean       # Remove build artifacts
```

### Project structure

Weft is organized around a domain-neutral core plus a set of plugins that provide the actual domains — the bundled default SDLC plugin lives under `plugins/weft-local/`. The stable top-level layout:

```
cmd/
  weft/              Host entry point (thin: sets up logging, calls cli.Execute)
  weft-local/        Bundled local SDLC plugin binary (runs as a stdio subprocess)
core/                Domain-neutral platform primitives (no SDLC vocabulary):
  plugin/            Host <-> plugin stdio protocol (transport, handshake, discovery)
  process/           YAML state-machine engine
  transition/        Synchronous, gate-enforcing transition runner
  gate/              Domain-free gate contract
  worker/            Task-leasing worker engine
  executor/          Executor framework (claude, codex, stdio adapters)
  ...                knowledge, registry, routing, schema, result, entity, auth, skill
internal/            Host composition (domain-neutral):
  app/               Composition root (wires plugins -> the active bundle)
  cli/               Cobra command surface + plugin-proxy generation
  mcp/               MCP server + plugin tool catalog
  daemon/            Headless scheduler / escalation / worker driver
  plugin/            Plugin discovery, manifests, bundled materialization
  ...                process, capability, config, install, quest, service
plugins/
  weft-local/        Bundled default SDLC plugin: owns its model, storage (SQLite),
                     services, gates, tool handlers, workflows, and docs — fully offline
  weft-platform/     Asset-only plugin: platform-authoring skills (custom-workflow, gate-authoring)
  weft-sdlc/         Asset-only plugin: SDLC methodology skills + slash commands
sdlc-contract/       Canonical SDLC lifecycle YAMLs (shared contract module)
specs/               Published interface specs (gate, resource, bridge, storage, plugin, executor)
test/e2e/            End-to-end tests (binary subprocess)
```

See [docs/architecture/bundled-plugins.md](docs/architecture/bundled-plugins.md) for how the bundled plugin is packaged into the host binary and driven over stdio.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) for guidelines on how to contribute to weft.

## Security

See [SECURITY.md](SECURITY.md) for our security policy and how to report vulnerabilities.

## License

Apache License 2.0. See [LICENSE](LICENSE) for the full text.
