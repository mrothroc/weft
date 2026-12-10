package install

import (
	"fmt"
	"os"
	"path/filepath"
)

// cursorInstaller registers weft as an MCP server with Cursor.
//
// Config locations (per https://cursor.com/docs/context/mcp):
//   - user scope:    ~/.cursor/mcp.json
//   - project scope: <repo>/.cursor/mcp.json
//
// Both files use the same top-level "mcpServers" schema as claude-code, but
// without the "type" field for stdio servers. Cursor accepts (and ignores)
// the type field if present, but to keep our output minimal and match what
// Cursor itself writes, we omit it.
type cursorInstaller struct{}

func (c *cursorInstaller) Name() string { return "cursor" }

func (c *cursorInstaller) Detect(scope Scope, projectRoot string) (string, error) {
	switch scope {
	case ScopeUser:
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home dir: %w", err)
		}
		return filepath.Join(home, ".cursor", "mcp.json"), nil
	case ScopeProject:
		if projectRoot == "" {
			return "", fmt.Errorf("project scope requires a project root")
		}
		return filepath.Join(projectRoot, ".cursor", "mcp.json"), nil
	default:
		return "", fmt.Errorf("unknown scope %q", scope)
	}
}

func (c *cursorInstaller) Read(path string) (Config, error) {
	cfg, err := readJSONConfig(path)
	if err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *cursorInstaller) Upsert(cfg Config, name string, s MCPServer) (Config, error) {
	jc, ok := cfg.(*jsonConfig)
	if !ok {
		return nil, fmt.Errorf("cursor: expected *jsonConfig, got %T", cfg)
	}
	return upsertJSON(jc, name, s, false)
}

func (c *cursorInstaller) Remove(cfg Config, name string) (Config, error) {
	jc, ok := cfg.(*jsonConfig)
	if !ok {
		return nil, fmt.Errorf("cursor: expected *jsonConfig, got %T", cfg)
	}
	return removeJSON(jc, name)
}

func (c *cursorInstaller) Render(cfg Config) ([]byte, error) {
	jc, ok := cfg.(*jsonConfig)
	if !ok {
		return nil, fmt.Errorf("cursor: expected *jsonConfig, got %T", cfg)
	}
	return renderJSON(jc)
}

func (c *cursorInstaller) Write(path string, cfg Config) error {
	jc, ok := cfg.(*jsonConfig)
	if !ok {
		return fmt.Errorf("cursor: expected *jsonConfig, got %T", cfg)
	}
	return writeJSON(path, jc)
}
