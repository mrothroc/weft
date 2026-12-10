// Package install provides per-client adapters for registering the weft MCP
// server with AI coding assistants (claude-code, codex, cursor) and
// syncing managed assets for skill-only clients (gemini, opencode, pi).
//
// Adapters declare their capabilities by the interfaces they implement, so an
// adapter never advertises a surface it cannot honor. MCP-config-capable
// clients (claude-code, codex, cursor) implement MCPRegistrationInstaller — the
// uniform lifecycle (Detect → Read → Upsert/Remove → Render → Write) — while
// asset-only clients (gemini, opencode, pi) implement AssetCapableInstaller only.
// ClientInstaller (just Name) is the common base returned by New/All so the CLI
// holds a heterogeneous set and type-asserts the specific capability each
// client supports rather than sniffing a sentinel "unsupported" error.
//
// The package is deliberately filesystem-pure aside from Read/Write: callers
// pass scope and projectRoot and get back paths, parsed Configs, and rendered
// bytes. This keeps the CLI testable (no real config files are touched in
// tests) and lets us add `--dry-run` by skipping Write.
package install

import (
	"errors"
	"fmt"
)

// Scope selects between a user-global config file (Scope == "user") and a
// per-repo config file (Scope == "project"). The semantics of "project" are
// adapter-specific: claude-code writes .mcp.json, cursor writes .cursor/mcp.json,
// codex has no documented project-scope config (we error in that case).
type Scope string

const (
	ScopeUser    Scope = "user"
	ScopeProject Scope = "project"
)

// ServerName is the canonical key used to register weft in each client's
// config. We use "weft" everywhere; constants here so callers don't sprinkle
// the literal across the codebase.
const ServerName = "weft"

// MCPServer is the canonical, client-agnostic description of the weft MCP
// server entry. Each adapter is responsible for translating this into its
// client's specific schema (e.g. claude-code adds `type: "stdio"`, codex
// flattens into TOML tables).
//
// Command is the absolute or PATH-resolvable path to the weft binary.
// Args is the command-line arguments — typically just []string{"mcp"}.
// Env is a map of environment variables passed to the spawned MCP process.
type MCPServer struct {
	Command string
	Args    []string
	Env     map[string]string
}

// Config is an opaque, adapter-specific value. claude-code and cursor return
// a *jsonConfig (JSON object); codex returns a *tomlConfig. Callers must not
// inspect the contents — only round-trip Config through the adapter's
// Upsert/Remove/Render/Write methods.
type Config interface {
	// isConfig is a marker method that prevents callers outside this package
	// from constructing arbitrary Config values.
	isConfig()
}

// ServerEntry returns the decoded arguments and environment of an installed server.
func ServerEntry(c Config, name string) MCPServer {
	var servers map[string]any
	switch config := c.(type) {
	case *jsonConfig:
		servers = getServersMap(config)
	case *tomlConfig:
		servers = getTOMLServersMap(config)
	}
	entry, _ := servers[name].(map[string]any)
	previous := MCPServer{}
	switch args := entry["args"].(type) {
	case []string:
		previous.Args = append([]string(nil), args...)
	case []any:
		for _, arg := range args {
			if value, ok := arg.(string); ok {
				previous.Args = append(previous.Args, value)
			}
		}
	}
	previous.Env = make(map[string]string)
	if environment, ok := entry["env"].(map[string]any); ok {
		for key, raw := range environment {
			if value, ok := raw.(string); ok {
				previous.Env[key] = value
			}
		}
	}
	return previous
}

// ClientInstaller is the minimal capability every client adapter shares: it
// knows its own name. It is the common base returned by New/All so the CLI can
// hold a heterogeneous set of clients and then type-assert the specific
// capabilities (MCP registration and/or managed-asset sync) each one actually
// supports. This replaces the former "every client implements the full MCP
// Installer" assumption, under which asset-only clients (gemini, opencode) had
// to stub every MCP method with a hard error.
type ClientInstaller interface {
	// Name returns the canonical client name (e.g. "claude-code"). This is
	// the value the user passes to --client.
	Name() string
}

// MCPRegistrationInstaller is the capability for clients that can register the
// weft MCP server in a config file. claude-code, codex, and cursor implement
// it; gemini, opencode and pi do NOT (they have no MCP config surface). The CLI
// drives it via Detect → Read → Upsert/Remove → Render → Write. A client that
// does not implement this interface is simply skipped for the MCP-entry path
// by compile-time type assertion rather than by sniffing a sentinel error.
type MCPRegistrationInstaller interface {
	ClientInstaller

	// Detect returns the path to the config file for the given scope and
	// project root. It does NOT require the file to exist; missing files are
	// handled by Read (which returns an empty config, not an error). If the
	// adapter does not support the requested scope (e.g. codex has no
	// project scope), Detect returns ErrUnsupportedScope.
	Detect(scope Scope, projectRoot string) (string, error)

	// Read loads the config from path. If the file does not exist or is
	// empty, Read returns an empty Config (not an error). If the file
	// exists but is malformed, Read returns the parse error so the caller
	// can decide whether to abort or overwrite.
	Read(path string) (Config, error)

	// Upsert inserts or updates the named MCP server entry in the config.
	// It is idempotent: calling Upsert twice with the same arguments
	// produces the same result. Other entries in the config are preserved.
	Upsert(c Config, name string, s MCPServer) (Config, error)

	// Remove deletes the named MCP server entry from the config. It is
	// idempotent: removing a non-existent entry is a no-op (returns nil
	// error). Other entries are preserved.
	Remove(c Config, name string) (Config, error)

	// Render returns the serialized form of the config (JSON for
	// claude-code/cursor, TOML for codex). This is what Write would
	// persist, and is also used to print --dry-run output.
	Render(c Config) ([]byte, error)

	// Write atomically persists the config to path. It creates parent
	// directories as needed. Write is the only adapter method that touches
	// the filesystem during mutation; everything else is pure.
	Write(path string, c Config) error
}

// Installer is retained as an alias of MCPRegistrationInstaller for the
// MCP-config-capable adapters and their round-trip tests. Prefer the explicit
// capability names (MCPRegistrationInstaller / AssetCapableInstaller) in new
// code; ClientInstaller is the common base for heterogeneous iteration.
type Installer = MCPRegistrationInstaller

// ErrUnsupportedScope is returned by Detect when the requested scope is not
// supported by the client (e.g. codex has no documented project-scope file).
var ErrUnsupportedScope = errors.New("scope not supported by this client")

// SupportedClients is the canonical list of client names accepted by the
// --client flag. The order here is the order they appear in CLI help and
// in --all detection.
var SupportedClients = []string{"claude-code", "codex", "cursor", "gemini", "opencode", "pi"}

// New returns the installer for the named client, or an error if the name is
// not recognized. The returned value is a ClientInstaller; callers type-assert
// MCPRegistrationInstaller and/or AssetCapableInstaller for the capabilities
// the specific client actually supports.
func New(name string) (ClientInstaller, error) {
	switch name {
	case "claude-code":
		return &claudeCodeInstaller{}, nil
	case "codex":
		return &codexInstaller{}, nil
	case "cursor":
		return &cursorInstaller{}, nil
	case "gemini":
		return newGeminiInstaller(), nil
	case "opencode":
		return newOpenCodeInstaller(), nil
	case "pi":
		return newPiInstaller(), nil
	default:
		return nil, fmt.Errorf("unknown client %q (supported: %v)", name, SupportedClients)
	}
}

// All returns one installer per supported client, in SupportedClients order.
// Used by --all to iterate without hard-coding the list at the call site.
func All() []ClientInstaller {
	out := make([]ClientInstaller, 0, len(SupportedClients))
	for _, name := range SupportedClients {
		ins, err := New(name)
		if err != nil {
			// Should never happen — SupportedClients is the source of truth.
			continue
		}
		out = append(out, ins)
	}
	return out
}

// MCPInstallers returns the subset of All() that support MCP server
// registration (claude-code, codex, cursor), in SupportedClients order.
func MCPInstallers() []MCPRegistrationInstaller {
	var out []MCPRegistrationInstaller
	for _, ins := range All() {
		if mcp, ok := ins.(MCPRegistrationInstaller); ok {
			out = append(out, mcp)
		}
	}
	return out
}

// AssetInstallers returns the subset of All() that support managed-asset sync,
// in SupportedClients order. Every client currently supports assets.
func AssetInstallers() []AssetCapableInstaller {
	var out []AssetCapableInstaller
	for _, ins := range All() {
		if a, ok := ins.(AssetCapableInstaller); ok {
			out = append(out, a)
		}
	}
	return out
}
