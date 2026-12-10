//go:build darwin || linux

package fleetssh

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The real-sshd fixture (startSSHD) builds only where launch_test.go does.
func TestRealSSHWorkerOperations(t *testing.T) {
	f := startSSHD(t)
	writeFixtureFile(t, f.dir, "peer-worker-operations", "", 0o600)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	a := &fleetAuthority{}
	err := ServeSSH(ctx, f.config, fixtureEnrollment(), a)
	if diagnostic, readErr := os.ReadFile(filepath.Join(f.dir, "peer-worker-error")); readErr == nil {
		t.Fatalf("forced-command worker operation matrix: %s", diagnostic)
	}
	if !isQuietSessionEnd(err) {
		t.Fatalf("coordinator did not complete the forced-command worker operation matrix: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.dir, "peer-received-reply")); err != nil {
		t.Fatalf("forced-command peer did not observe the worker acknowledgments: %v", err)
	}
	checkWorkerOperations(t, a)
}
