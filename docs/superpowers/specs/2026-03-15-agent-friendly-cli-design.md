# Agent-Friendly CLI Design Spec

> Publication note (2026-11): product names and internal work-item identifiers are redacted; the record is otherwise unchanged. Originals: the archived repository.

Based on [Manus article](https://www.reddit.com/r/ExperiencedDevs/comments/1rufgfk/) principles: progressive --help discovery, navigational error messages, consistent output format.

## Design Decisions

**Consumers**: Both agents (via bash/terminal) and humans equally. MCP remains the primary agent interface; CLI is first-class for bash-based agents (Codex, Manus-style `run()`, CI/CD scripts).

**Output format**: Raw data on stdout, metadata on stderr. `--output json` produces pure pipeable JSON. `--output id` produces one ID per line. Default is human text tables.

**Cloud features**: CLI calls the same service/BFF layer as MCP tools. No MCP-in-process wrapper.

## Release Plan

### v1.0.0 — Agent-Friendly CLI Framework (Tier 1)

Foundation that makes the existing CLI dramatically more useful for agents.

| Task | Depends On | Priority |
|------|-----------|----------|
| Create shared output formatter package | — | critical |
| Add --output json/id to projects | formatter | high |
| Add --output json/id to tasks | formatter | high |
| Add --output json/id to releases | formatter | high |
| Add --output json/id to epics/journeys/designs/quests | formatter | high |
| Create navigational error framework | — | high |
| Wire navigational errors into all CLI commands | error framework | medium |
| Ensure bare commands show usage + dynamic root help | — | medium |

**Parallelism**: Formatter and error framework can be built in parallel. All `--output` tasks can be parallelized once formatter is done. Help task is independent.

### v1.1.0 — MCP Parity: Missing Actions (Tier 2)

Blocked by v1.0.0. Adds missing MCP actions to existing CLI commands.

| Task | Priority |
|------|----------|
| Add tasks batch subcommand | high |
| Add tasks work-logs and escalation subcommands | medium |
| Add labels support to releases CLI | medium |
| Add async review + status polling (releases/designs/code) | medium |
| Add auth set-mode subcommand | medium |

**Parallelism**: All tasks are independent and can be worked in parallel.

### v1.2.0 — MCP Parity: Missing Commands (Tier 3)

Blocked by v1.1.0. Adds entirely new CLI commands.

| Task | Priority |
|------|----------|
| Add weft sync command (push/pull/status) | high |
| Add weft docs command (list/get) | medium |
| Implement weft knowledge CLI via BFF client | medium |

**Parallelism**: All three are independent.

## Architecture

### Output Formatter (`internal/cli/output.go`)

```go
type OutputMode string
const (
    OutputText OutputMode = "text"  // default: tabwriter tables
    OutputJSON OutputMode = "json"  // pure JSON on stdout
    OutputID   OutputMode = "id"    // one ID per line
)

// RegisterOutputFlag adds --output/-o to a cobra command
func RegisterOutputFlag(cmd *cobra.Command) { ... }

// GetOutputMode reads the flag value
func GetOutputMode(cmd *cobra.Command) OutputMode { ... }

// Formatter handles output rendering with timing metadata
type Formatter struct { mode OutputMode; start time.Time }

func NewFormatter(cmd *cobra.Command) *Formatter { ... }
func (f *Formatter) PrintList(items any) error { ... }
func (f *Formatter) PrintItem(item any) error { ... }
func (f *Formatter) PrintID(ids ...string) error { ... }
func (f *Formatter) Done() { /* writes [Xms] to stderr in json mode */ }
```

**Contract**: stdout is pure data (JSON or text). stderr gets `[Xms]` footer in json/id mode only.

### Navigational Errors (`internal/cli/errors.go`)

```go
type NavigationalError struct {
    Err        error
    Suggestion string // concrete command to try
}

func (e *NavigationalError) Error() string {
    return fmt.Sprintf("%s\nTry: %s", e.Err, e.Suggestion)
}

// Helpers
func NotFoundErr(entity, id, listCmd string) error { ... }
func ValidationErr(field, hint string) error { ... }
func AuthRequiredErr() error { ... }
```

### Manus Technique Mapping

| Manus Technique | Weft Implementation |
|----------------|---------------------|
| Level 0: command list injection | Root `weft` shows all commands with one-line descriptions |
| Level 1: bare command → usage | `weft tasks` shows subcommand list (cobra default, verified) |
| Level 2: missing args → params | `weft tasks create` (no args) shows required flags |
| Error messages as navigation | NavigationalError with `Try:` suggestion |
| Consistent output format | `[Xms]` stderr footer in json mode |
| Pipe-friendly | `--output id` mode, exit codes |
| Two-layer architecture | Execution layer (service/store) separate from presentation (Formatter) |

## Weft Project IDs

- **Project**: the internal project
- **v1.0.0**: an internal release
- **v1.1.0**: an internal release (depends on v1.0.0)
- **v1.2.0**: an internal release (depends on v1.1.0)
