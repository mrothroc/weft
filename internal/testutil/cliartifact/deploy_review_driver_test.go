package cliartifact

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestDriverProbeFailureStderr(t *testing.T) {
	if os.Getenv("WEFT_TEST_DRIVER_PROBE_FAILURE") == "1" {
		_, _ = os.Stderr.WriteString("  driver probe diagnostic  \n")
		os.Exit(19)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"driver attestation", "driver child inventory"} {
		cmd := exec.CommandContext(t.Context(), self, "-test.run=^TestDriverProbeFailureStderr$")
		cmd.Env = replaceEnv(os.Environ(), "WEFT_TEST_DRIVER_PROBE_FAILURE", "1")
		_, err := driverProbeOutput(cmd, label)
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 19 {
			t.Fatalf("exit error lost: %v", err)
		}
		if !strings.Contains(err.Error(), label+":") || !strings.Contains(err.Error(), "driver probe diagnostic") {
			t.Errorf("diagnostic lost: %v", err)
		}
	}
}
