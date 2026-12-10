//go:build darwin || linux

// Package checkselection runs the gate selector's proofs inside the normal
// root test leg, so a broken trigger fails make check rather than going unseen.
package checkselection

import (
	"os/exec"
	"testing"
)

func TestCheckSelection(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "python3", "-B", "-m", "unittest", "discover", "-v", "-s", ".", "-p", "test_*.py")
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatal(err)
	}
}
