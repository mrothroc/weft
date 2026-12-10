package e2eutil

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// writeConfigMode writes a .weft/config.json with the given mode value.
//
// Deployment mode (basic/local/cloud) has been retired: the "mode" key is now
// ignored by config resolution (and triggers a one-time deprecation warning).
// This helper is retained because several e2e fixtures still write the key to
// exercise the "stale mode key is tolerated" path; it no longer changes
// component ownership, which is resolved purely by plugin source precedence.
func WriteConfigMode(t *testing.T, dir, mode string) {
	t.Helper()
	weftDir := filepath.Join(dir, ".weft")
	_ = os.MkdirAll(weftDir, 0o755)
	data := fmt.Sprintf(`{"mode": %q}`, mode)
	if err := os.WriteFile(filepath.Join(weftDir, "config.json"), []byte(data), 0o644); err != nil {
		t.Fatalf("write config.json: %v", err)
	}
}

// startMCPWithEnv launches MCP with extra environment variables.
// HOME is set to dir for session isolation between tests.
func StartMCPWithEnv(t *testing.T, dbPath, dir string, envPairs ...string) *MCPSession {
	t.Helper()

	return StartMCPWithBinary(t, HeadBinary(t, "StartMCPWithEnv"), dbPath, dir, envPairs...)
}

// StartMCPWithBinary launches MCP with an explicit binary and extra env pairs.
func StartMCPWithBinary(t *testing.T, binary, dbPath, dir string, envPairs ...string) *MCPSession {
	t.Helper()
	return startMCPSession(t, mcpLaunchWithBinary(binary, dbPath, dir, envPairs...))
}

// StartMCPOutsideProject uses the caller's isolated environment and leaves the
// working directory uninitialized so storage admission can be tested.
func StartMCPOutsideProject(t *testing.T, binary, dir string, env []string) *MCPSession {
	t.Helper()
	return startMCPSession(t, mcpSessionLaunch{binary: binary, dir: dir, env: env, outsideProject: true})
}
