package cli

import (
	"log/slog"
	"os"
	"testing"
)

// Capture the entire host log stream externally: root's sink remains stderr.

func TestAuthExecRootLogBoundaryChild(t *testing.T) {
	if os.Getenv("WEFT_TEST_ROOT_LOG_BOUNDARY") != "1" {
		return
	}
	configureLogging(true)
	slog.Warn("host diagnostic "+executionCredentialCanary, "value", executionCredentialCanary)
	os.Exit(0)
}
