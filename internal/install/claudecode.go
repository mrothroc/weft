package install

import (
	"fmt"
	"os"
	"path/filepath"
)

// claudeCodeInstaller registers weft as an MCP server with Anthropic's
// claude-code CLI.
//
// Config locations (per Anthropic's MCP docs):
//   - user scope:    ~/.claude.json — large JSON document also containing
//     project trust state and OAuth tokens. We MUST preserve unknown keys.
//   - project scope: <repo>/.mcp.json — small JSON, dedicated to MCP
//     servers. Repo-local; usually committed.
//
// Server schema (top-level "mcpServers"):
//
//	{
//	  "mcpServers": {
//	    "<name>": {
//	      "type": "stdio",
//	      "command": "...",
//	      "args": [...],
//	      "env": {...}
//	    }
//	  }
//	}
//
// claude-code requires "type": "stdio" for local stdio servers — omitting it
// causes the server to be ignored. We always set it.
type claudeCodeInstaller struct{}

func (c *claudeCodeInstaller) Name() string { return "claude-code" }

func (c *claudeCodeInstaller) Detect(scope Scope, projectRoot string) (string, error) {
	switch scope {
	case ScopeUser:
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home dir: %w", err)
		}
		return filepath.Join(home, ".claude.json"), nil
	case ScopeProject:
		if projectRoot == "" {
			return "", fmt.Errorf("project scope requires a project root")
		}
		return filepath.Join(projectRoot, ".mcp.json"), nil
	default:
		return "", fmt.Errorf("unknown scope %q", scope)
	}
}

func (c *claudeCodeInstaller) Read(path string) (Config, error) {
	cfg, err := readJSONConfig(path)
	if err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *claudeCodeInstaller) Upsert(cfg Config, name string, s MCPServer) (Config, error) {
	jc, ok := cfg.(*jsonConfig)
	if !ok {
		return nil, fmt.Errorf("claude-code: expected *jsonConfig, got %T", cfg)
	}
	return upsertJSON(jc, name, s, true)
}

func (c *claudeCodeInstaller) Remove(cfg Config, name string) (Config, error) {
	jc, ok := cfg.(*jsonConfig)
	if !ok {
		return nil, fmt.Errorf("claude-code: expected *jsonConfig, got %T", cfg)
	}
	return removeJSON(jc, name)
}

func (c *claudeCodeInstaller) Render(cfg Config) ([]byte, error) {
	jc, ok := cfg.(*jsonConfig)
	if !ok {
		return nil, fmt.Errorf("claude-code: expected *jsonConfig, got %T", cfg)
	}
	return renderJSON(jc)
}

func (c *claudeCodeInstaller) Write(path string, cfg Config) error {
	jc, ok := cfg.(*jsonConfig)
	if !ok {
		return fmt.Errorf("claude-code: expected *jsonConfig, got %T", cfg)
	}
	return writeJSON(path, jc)
}
