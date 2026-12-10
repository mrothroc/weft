package e2eutil

import (
	"testing"
)

// StartMCPInDir launches the weft binary in MCP mode with CWD set to the given dir.
// HOME is set to dir for session isolation between tests.
func StartMCPInDir(t *testing.T, dbPath, dir string) *MCPSession {
	t.Helper()
	return startMCPSession(t, mcpLaunchInDir(HeadBinary(t, "StartMCPInDir"), dbPath, dir))
}
