package workspacebinding

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const adr0018ImportPath = "wefthq.dev/weft/internal/workspacebinding"

// adr0018Readers lists the Go files below root that reach the bindings file:
// by importing this package, or by spelling the file's name in a string
// literal. It also reports how many files it parsed, so a caller can refuse a
// scan that looked at nothing.
func adr0018Readers(t *testing.T, root string, includeTests bool) (readers []string, scanned int) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name := entry.Name(); name == "testdata" || name == "vendor" || (strings.HasPrefix(name, ".") && path != root) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || (!includeTests && strings.HasSuffix(path, "_test.go")) {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		scanned++
		reads := false
		ast.Inspect(file, func(node ast.Node) bool {
			if lit, ok := node.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if value, err := strconv.Unquote(lit.Value); err == nil && (value == adr0018ImportPath || strings.Contains(value, bindingsFileName)) {
					reads = true
				}
			}
			return !reads
		})
		if reads {
			readers = append(readers, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(readers)
	return readers, scanned
}

// TestADR0018PluginsDoNotReadBindingsFile pins "Plugins do not read the
// bindings file": the host resolves the workspace name once and injects it, so
// no production file of a plugin, of core, or of the plugin contract module
// imports this package or names its file. Test files may: they stage bindings
// for the host side of a fixture.
func TestADR0018PluginsDoNotReadBindingsFile(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repo, "go.work")); err != nil {
		t.Fatalf("repository root not found from the package directory: %v", err)
	}
	for _, tree := range []string{"plugins", "core", "sdlc-contract"} {
		readers, scanned := adr0018Readers(t, filepath.Join(repo, tree), false)
		if scanned == 0 {
			t.Fatalf("%s: no production Go file scanned; the guard would pass on anything", tree)
		}
		for _, path := range readers {
			rel, _ := filepath.Rel(repo, path)
			t.Errorf("%s reads the workspace bindings (imports %s or names %s); a plugin takes the injected workspace name instead (ADR 0018)", rel, adr0018ImportPath, bindingsFileName)
		}
	}
	// Positive controls on the real tree: the scanner sees this package's own
	// production file by its file-name literal, and a plugin test file by its
	// import. A scanner that matched nothing would fail here.
	own, _ := adr0018Readers(t, filepath.Join(repo, "internal", "workspacebinding"), false)
	if len(own) == 0 {
		t.Fatal("control: the scanner did not find the file-name literal in this package")
	}
	withTests, _ := adr0018Readers(t, filepath.Join(repo, "plugins"), true)
	if len(withTests) == 0 {
		t.Fatal("control: the scanner did not find the plugin test files that import this package")
	}
}

// TestADR0018BoundaryScannerDetectsEachSpelling proves the scanner on staged
// sources: a plain, an aliased and a blank import are each found, a file-name
// literal is found, and a file that only mentions the package in a comment or
// imports a sibling path is not.
func TestADR0018BoundaryScannerDetectsEachSpelling(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		want         bool
	}{
		{"plain import", "package p\nimport \"" + adr0018ImportPath + "\"\nvar _ = workspacebinding.Load\n", true},
		{"aliased import", "package p\nimport wb \"" + adr0018ImportPath + "\"\nvar _ = wb.Load\n", true},
		{"blank import", "package p\nimport _ \"" + adr0018ImportPath + "\"\n", true},
		{"file name literal", "package p\nconst f = \".weft/" + bindingsFileName + "\"\n", true},
		{"raw file name literal", "package p\nconst f = `" + bindingsFileName + "`\n", true},
		{"comment only", "package p\n// " + adr0018ImportPath + " and " + bindingsFileName + " are host-owned.\n", false},
		{"sibling package", "package p\nimport _ \"" + adr0018ImportPath + "x\"\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "source.go"), []byte(tc.source), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "source_test.go"), []byte("package p\nimport _ \""+adr0018ImportPath+"\"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			readers, scanned := adr0018Readers(t, root, false)
			if scanned != 1 {
				t.Fatalf("scanned=%d, want the one production file", scanned)
			}
			if got := len(readers) == 1; got != tc.want {
				t.Fatalf("detected=%t want %t (%v)", got, tc.want, readers)
			}
		})
	}
}
