// Package cli — daemon worker import boundary lint.
//
// TestDaemonWorkerImports locks the import boundary established when the daemon
// worker was decoupled. The daemon worker code path must NOT pull
// in full-app construction surfaces or the (future) session package.
// Concretely, no source file in the worker-mode root set may import a path
// with any of these prefixes:
//
//   - wefthq.dev/weft/internal/app
//     (full-app wiring: auth, session, plugin manager bootstrap)
//   - wefthq.dev/weft/internal/session
//     (does not exist today; locked as a future regression class)
//
// Design choice — direct vs transitive:
// This is a DIRECT-import check on the worker-mode root file set
// (internal/cli/daemon_worker*.go and internal/cli/workergates/*.go).
// It does not walk the transitive package graph. A full transitive guard
// is the strict ideal but requires loading the build graph and is brittle
// across go.mod / build-tag changes; the deeper symbol set is already
// constrained by the worker-mode entry point's surface, so a direct check
// is sufficient for the value we want today (catching any future PR that
// re-introduces these prefixes at the worker boundary). If transitive
// regressions appear in practice, upgrade to a `golang.org/x/tools/go/packages`
// loader-based check.
package cli

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// forbiddenWorkerImportPrefixes lists import-path prefixes that the daemon
// worker code path must never pull in. See the package doc-comment above.
var forbiddenWorkerImportPrefixes = []string{
	"wefthq.dev/weft/internal/app",
	"wefthq.dev/weft/internal/session",
}

// TestDaemonWorkerImports asserts the daemon worker root file set has zero
// imports matching any forbidden prefix. On violation the failure message
// names the file, line, and offending import path so the regression is
// trivial to localise.
func TestDaemonWorkerImports(t *testing.T) {
	files, err := collectWorkerRootFiles(t)
	if err != nil {
		t.Fatalf("collecting worker root files: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("worker root file set is empty; expected at least daemon_worker.go")
	}

	fset := token.NewFileSet()
	for _, f := range files {
		af, err := parser.ParseFile(fset, f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parsing %s: %v", f, err)
		}
		for _, imp := range af.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("unquoting import in %s: %v", f, err)
			}
			for _, bad := range forbiddenWorkerImportPrefixes {
				if strings.HasPrefix(path, bad) {
					pos := fset.Position(imp.Pos())
					t.Errorf(
						"daemon worker import boundary violated: %s:%d imports %q "+
							"(forbidden — see internal/cli/daemon_worker_imports_test.go)",
						pos.Filename, pos.Line, path,
					)
				}
			}
		}
	}
}

// collectWorkerRootFiles returns the absolute paths of every .go source
// file in the daemon worker root set. The root set is:
//
//   - internal/cli/daemon_worker.go
//   - internal/cli/daemon_worker_*.go (siblings sharing the worker-mode role)
//   - internal/cli/workergates/*.go   (gate-runner adapters lifted out of internal/plugin)
//
// _test.go files are excluded — the boundary applies to production code.
func collectWorkerRootFiles(t *testing.T) ([]string, error) {
	t.Helper()

	// The test runs with cwd == package dir (internal/cli).
	cliDir, err := os.Getwd()
	if err != nil {
		return nil, err
	}

	var out []string

	cliEntries, err := os.ReadDir(cliDir)
	if err != nil {
		return nil, err
	}
	for _, e := range cliEntries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, "daemon_worker") {
			continue
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		out = append(out, filepath.Join(cliDir, name))
	}

	gatesDir := filepath.Join(cliDir, "workergates")
	gatesEntries, err := os.ReadDir(gatesDir)
	if err != nil {
		return nil, err
	}
	for _, e := range gatesEntries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		out = append(out, filepath.Join(gatesDir, name))
	}

	sort.Strings(out)
	return out, nil
}
