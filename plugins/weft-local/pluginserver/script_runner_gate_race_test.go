package pluginserver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScriptRunnerStatRejectsSymlinkSwap(t *testing.T) {
	for _, parent := range []bool{false, true} {
		name := "script"
		if parent {
			name = "parent"
		}
		t.Run(name, func(t *testing.T) {
			root, outside := t.TempDir(), t.TempDir()
			t.Setenv(gateScriptRootEnv, root)
			inside := filepath.Join(root, "nested")
			if err := os.Mkdir(inside, 0700); err != nil {
				t.Fatal(err)
			}
			for _, dir := range []string{inside, outside} {
				if err := os.WriteFile(filepath.Join(dir, "gate.sh"), []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			swapped := false
			_, err := validateScriptPathAfterContainment(filepath.Join(inside, "gate.sh"), func() {
				swapped = true
				source, target := filepath.Join(inside, "gate.sh"), filepath.Join(outside, "gate.sh")
				if parent {
					source, target = inside, outside
				}
				if err := os.Rename(source, source+".saved"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, source); err != nil {
					t.Fatal(err)
				}
			})
			if !swapped {
				t.Fatal("containment boundary not reached")
			}
			if err == nil || !strings.Contains(err.Error(), "symlink") {
				t.Fatalf("trust walk accepted a post-containment symlink escape: %v", err)
			}
		})
	}
}
