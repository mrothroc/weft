package main

import (
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// newScopeMutationRepo keeps real go-list/type-check fixtures outside the checkout.
func newScopeMutationRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("GOWORK", "off")
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module fixture\n\ngo 1.24.4\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range hostScopeInterpretationPaths {
		writeTempGoFile(t, root, path, "package fixture\n")
	}
	writeHostScopeRootsFixture(t, root)
	writeTempGoFile(t, root, "core/fixture/clean_test.go", "package fixture\n")
	writeTempGoFile(t, root, "internal/fixture/clean_test.go", "package fixture\n")
	// runCLI loads the shared host-scan scope from the repo root; this fixture
	// stands in for a real checkout, so give it the file (a missing scope is a
	// fail-closed error, which is itself covered by the scope tests).
	if err := os.MkdirAll(filepath.Join(root, "tools", "lint-core-purity"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tools", "lint-core-purity", "host-scan-dirs.txt"), []byte("core\ninternal/plugin\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func writeHostScopeRootsFixture(t *testing.T, root string) {
	t.Helper()
	for _, dir := range hostScopeImportRoots {
		writeTempGoFile(t, root, dir+"/fixture/clean.go", "package fixture\n")
	}
}

// TestHostScopeMutationHarness is normally a clean full-budget integration test.
// Opt-in probes inject a violation and intentionally fail, recording diagnostics
// and saved-byte restoration without ever modifying a production checkout file.
func TestHostScopeMutationHarness(t *testing.T) {
	root := newScopeMutationRepo(t)
	probe := os.Getenv("WEFT_SCOPE_GUARD_MUTATION")
	path := hostScopeInterpretationPaths[0]
	body := ""
	switch probe {
	case "":
	case "M-lint":
		body = `func f(m map[string]string) bool { return m["project_id"] != "" }`
	case "M-lint-field":
		path = "internal/plugin/plugin_env.go"
		body = `type Metadata struct { AllProjects bool }; func f(m Metadata) bool { return m.AllProjects }`
	case "M-lint-screaming":
		body = `const key = "PROJECT_ID"; func f(m map[string]string) bool { return m[key] != "" }`
	case "M-lint-skip":
		original := hostScopeInterpretationPaths
		t.Cleanup(func() { hostScopeInterpretationPaths = original })
		path = "internal/plugin/plugin_env_test.go"
		hostScopeInterpretationPaths = append(append([]string{}, original...), path)
		writeTempGoFile(t, root, path, "package fixture\n")
	default:
		t.Fatalf("unknown mutation: %s", probe)
	}
	if body != "" {
		confined, err := os.OpenRoot(root)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := confined.Close(); err != nil {
				t.Error(err)
			}
		})
		file := filepath.Join(root, path)
		original, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		before := sha256.Sum256(original)
		mutated := append(append([]byte{}, original...), []byte(body+"\n")...)
		if sha256.Sum256(mutated) == before {
			t.Fatal("mutation did not apply")
		}
		t.Cleanup(func() {
			if err := writeScopeMutationBytes(confined, path, original); err != nil {
				t.Error(err)
				return
			}
			restored, err := os.ReadFile(file)
			if err != nil {
				t.Error(err)
				return
			}
			if sha256.Sum256(restored) != before {
				t.Error("restoration SHA256 mismatch")
			}
			t.Logf("%s fixture restored SHA256=%x", probe, before)
		})
		if err := writeScopeMutationBytes(confined, path, mutated); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s applied to fixture budget path %s: before=%x mutated=%x", probe, path, before, sha256.Sum256(mutated))
	}
	got, err := runHostScopeInterpretation(root)
	if err != nil {
		t.Fatalf("guard error: %v", err)
	}
	if len(got) > 0 {
		t.Fatalf("guard rejected fixture: %+v", got)
	}
	t.Logf("checked %d/%d clean fixture budget files", len(hostScopeInterpretationPaths), len(hostScopeInterpretationPaths))
}

func writeScopeMutationBytes(root *os.Root, path string, data []byte) error {
	file, err := root.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	return errors.Join(err, file.Close())
}
