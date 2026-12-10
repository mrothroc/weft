package install

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"

	"github.com/pelletier/go-toml/v2"
)

// codexInstaller registers weft as an MCP server with the OpenAI Codex CLI.
//
// Config location: ~/.codex/config.toml. The Codex CLI reads MCP servers
// from `[mcp_servers.<name>]` tables. Verified against an actual local
// Codex install — the CLI does not document a project-scope config.
//
// Schema (TOML):
//
//	[mcp_servers.weft]
//	command = "/path/to/weft"
//	args = ["mcp"]
//
// Note: the env block is a sub-table of mcp_servers.<name>, NOT a separate
// top-level table — this is how go-toml/v2 emits it when the parent struct
// has an Env map[string]string field.
//
// We preserve the entire TOML document on round-trip by parsing into
// map[string]any, mutating only the mcp_servers child, and re-emitting.
// Codex's config has many other top-level tables (model, projects.*,
// plugins.*, marketplaces.*, mcp_servers.*) that we MUST NOT drop.
type codexInstaller struct{}

func (c *codexInstaller) Name() string { return "codex" }

func (c *codexInstaller) Detect(scope Scope, projectRoot string) (string, error) {
	switch scope {
	case ScopeUser:
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home dir: %w", err)
		}
		return filepath.Join(home, ".codex", "config.toml"), nil
	case ScopeProject:
		// Codex CLI has no documented project-scope config file. Returning
		// ErrUnsupportedScope lets the CLI skip codex (with a warning) when
		// the user passes --scope project --all.
		return "", ErrUnsupportedScope
	default:
		return "", fmt.Errorf("unknown scope %q", scope)
	}
}

func (c *codexInstaller) Read(path string) (Config, error) {
	cfg, err := readTOMLConfig(path)
	if err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *codexInstaller) Upsert(cfg Config, name string, s MCPServer) (Config, error) {
	tc, ok := cfg.(*tomlConfig)
	if !ok {
		return nil, fmt.Errorf("codex: expected *tomlConfig, got %T", cfg)
	}
	return upsertTOML(tc, name, s)
}

func (c *codexInstaller) Remove(cfg Config, name string) (Config, error) {
	tc, ok := cfg.(*tomlConfig)
	if !ok {
		return nil, fmt.Errorf("codex: expected *tomlConfig, got %T", cfg)
	}
	return removeTOML(tc, name)
}

func (c *codexInstaller) Render(cfg Config) ([]byte, error) {
	tc, ok := cfg.(*tomlConfig)
	if !ok {
		return nil, fmt.Errorf("codex: expected *tomlConfig, got %T", cfg)
	}
	return renderTOML(tc)
}

func (c *codexInstaller) Write(path string, cfg Config) error {
	tc, ok := cfg.(*tomlConfig)
	if !ok {
		return fmt.Errorf("codex: expected *tomlConfig, got %T", cfg)
	}
	data, err := renderTOML(tc)
	if err != nil {
		return err
	}
	return atomicWrite(path, data, 0o600)
}

// tomlConfig wraps the parsed TOML document as map[string]any so we preserve
// arbitrary top-level keys on round-trip.
type tomlConfig struct {
	doc map[string]any
}

func (c *tomlConfig) isConfig() {}

func readTOMLConfig(path string) (*tomlConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &tomlConfig{doc: map[string]any{}}, nil
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return &tomlConfig{doc: map[string]any{}}, nil
	}
	var doc map[string]any
	if err := toml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if doc == nil {
		doc = map[string]any{}
	}
	return &tomlConfig{doc: doc}, nil
}

func upsertTOML(c *tomlConfig, name string, s MCPServer) (*tomlConfig, error) {
	servers := getTOMLServersMap(c)
	entry := map[string]any{
		"command": s.Command,
	}
	if len(s.Args) > 0 {
		// Copy so callers can't mutate our stored slice through the input.
		args := make([]any, 0, len(s.Args))
		for _, a := range s.Args {
			args = append(args, a)
		}
		entry["args"] = args
	}
	if len(s.Env) > 0 {
		env := make(map[string]any, len(s.Env))
		for k, v := range s.Env {
			env[k] = v
		}
		entry["env"] = env
	}
	servers[name] = entry
	c.doc["mcp_servers"] = servers
	return c, nil
}

func removeTOML(c *tomlConfig, name string) (*tomlConfig, error) {
	servers := getTOMLServersMap(c)
	delete(servers, name)
	if len(servers) == 0 {
		// Drop the empty parent table so we don't leave behind a stub
		// `[mcp_servers]` header. Other top-level keys stay intact.
		delete(c.doc, "mcp_servers")
	} else {
		c.doc["mcp_servers"] = servers
	}
	return c, nil
}

func renderTOML(c *tomlConfig) ([]byte, error) {
	var buf bytes.Buffer
	enc := toml.NewEncoder(&buf)
	enc.SetIndentTables(false)
	if err := enc.Encode(c.doc); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func getTOMLServersMap(c *tomlConfig) map[string]any {
	raw, ok := c.doc["mcp_servers"]
	if !ok || raw == nil {
		return map[string]any{}
	}
	if m, ok := raw.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}
