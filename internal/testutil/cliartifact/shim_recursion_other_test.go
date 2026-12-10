//go:build !unix

package cliartifact

import (
	"os"
	"testing"
)

// Process-group probes are Unix-specific; retain a pure self-identity control
// on other platforms without skipping or introducing a platform API mismatch.
func testGoShimBinding(t *testing.T) {
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := rejectOwnerExecutable(path); err == nil {
		t.Fatal("owner executable accepted as real Go")
	}
}
