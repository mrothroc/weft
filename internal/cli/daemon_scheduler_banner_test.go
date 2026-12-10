package cli

import (
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon"
)

// TestPrintConfigSummary_ShowsExecutionTimeout pins the startup banner against
// the silent-cap defect: the scheduler daemon enforces execution_timeout per
// attempt, but the banner used to print only session_timeout, so an operator
// could not see the limit that actually bounds one engine execution. Both must
// appear, and the printed value must be the configured one.
func TestPrintConfigSummary_ShowsExecutionTimeout(t *testing.T) {
	cfg := &daemon.Config{
		MaxConcurrent:    2,
		DispatchInterval: 3 * time.Second,
		SessionTimeout:   45 * time.Minute,
		ExecutionTimeout: 7 * time.Minute,
		DrainTimeout:     30 * time.Second,
	}

	out := captureStdout(t, func() { printConfigSummary(cfg) })

	if !strings.Contains(out, "execution_timeout: 7m0s") {
		t.Errorf("banner does not print execution_timeout: 7m0s; output:\n%s", out)
	}
	if !strings.Contains(out, "session_timeout:   45m0s") {
		t.Errorf("banner does not print session_timeout: 45m0s; output:\n%s", out)
	}
}
