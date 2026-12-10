package admissionstore

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
)

// TestNewWithBusyTimeoutForTestProductionGuard proves the test-only constructor
// is referenced only by its defining file in production code. It walks every Go
// source file in the module under the repository root, skips test files and the
// vendor/testdata trees, and refuses any non-test reference outside store.go.
func TestNewWithBusyTimeoutForTestProductionGuard(t *testing.T) {
	root, err := os.OpenRoot("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	const symbol = "NewWithBusyTimeoutForTest"
	const definition = "internal/daemon/dispatch/admissionstore/store.go"

	scanned, definitionSeen := 0, false
	var offenders []string
	err = fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "vendor", "node_modules", "testdata":
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		scanned++
		data, err := fs.ReadFile(root.FS(), path)
		if err != nil {
			return err
		}
		references := false
		for _, line := range strings.Split(string(data), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "//") {
				continue
			}
			if strings.Contains(line, symbol) {
				references = true
				break
			}
		}
		if !references {
			return nil
		}
		if path == definition {
			definitionSeen = true
			return nil
		}
		offenders = append(offenders, path)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scanned <= 1000 {
		t.Fatalf("guard is vacuous: scanned only %d non-test Go files under the repository root", scanned)
	}
	if !definitionSeen {
		t.Fatalf("guard is vacuous: never found %s in %s", symbol, definition)
	}
	if len(offenders) != 0 {
		t.Fatalf("%s is test-only but referenced by production files: %v", symbol, offenders)
	}
	t.Logf("scanned %d non-test Go files; %s referenced only by %s", scanned, symbol, definition)
}
