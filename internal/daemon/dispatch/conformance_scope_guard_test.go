package dispatch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunIdentityGuardConformanceScope(t *testing.T) {
	for _, path := range []string{"core/plugin/daemonproto/conformancetest", "core/conformancetest"} {
		t.Run(path, func(t *testing.T) {
			root := t.TempDir()
			for _, dir := range []string{path, "internal", "plugins"} {
				if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
					t.Fatal(err)
				}
			}
			file := filepath.Join(root, path, "fixture.go")
			if err := os.WriteFile(file, []byte("package conformancetest\nfunc fixture(){ _ = RunBinding{RunID:\"fixture\",Attempt:1} }\n"), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := inspectRunIdentitySources(root)
			expected := "unreviewed RunID source"
			if path == "core/plugin/daemonproto/conformancetest" {
				expected = "empty run identity inventory"
			}
			if err == nil || !strings.Contains(err.Error(), expected) {
				t.Fatalf("scope classification: got %v want %s", err, expected)
			}
		})
	}
}
