package executortest

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const executortestImportPath = "wefthq.dev/weft/internal/executor/executortest"

// codexFakeAllowlist names files outside this package that may still reference
// WithCodexVersion, each with the reason it cannot write through
// WriteFakeEngine. Keys are repository-relative paths.
var codexFakeAllowlist = map[string]string{}

// TestCodexFakesAreWarmedThroughWriteFakeEngine keeps Codex fakes warmed.
//
// The Codex adapter's version probe runs under a fixed budget and is the first
// exec of a fake engine. A fake written with a raw writer pays the OS
// first-exec charge inside that budget and, under load, times the probe out
// before the fixture body runs. WriteFakeEngine adds the probe answer and pays
// that charge at write time, so outside this package WithCodexVersion has no
// conforming use: any reference to it is either redundant or feeds a raw
// writer. The guard therefore flags every reference rather than tracing where
// the script goes.
func TestCodexFakesAreWarmedThroughWriteFakeEngine(t *testing.T) {
	root := repositoryRoot(t)
	files := trackedGoFiles(t, root)
	if len(files) == 0 {
		t.Fatal("no tracked Go files found: the guard inventory is empty")
	}
	sources := make(map[string][]byte, len(files))
	for _, name := range files {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		sources[name] = data
	}
	if !bytes.Contains(sources["internal/executor/executortest/fakeengine.go"], []byte("func WithCodexVersion(")) {
		t.Fatal("inventory does not contain executortest's WithCodexVersion definition: the guard is not scanning this repository")
	}
	problems, err := unwarmedCodexFakeReferences(sources)
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
	for name := range codexFakeAllowlist {
		if _, ok := sources[name]; !ok {
			t.Errorf("allowlisted file %s is not tracked; remove its entry", name)
		}
	}
}

func TestCodexFakeGuardControls(t *testing.T) {
	const header = "package probe\n\nimport (\n\t\"os\"\n\tALIAS \"" + executortestImportPath + "\"\n)\n\n"
	for _, tc := range []struct {
		name  string
		alias string
		body  string
		bad   bool
	}{
		{name: "raw os.WriteFile", body: "func f(p, s string) { _ = os.WriteFile(p, []byte(executortest.WithCodexVersion(s)), 0o700) }", bad: true},
		{name: "assigned then written", body: "func f(p, s string) { s = executortest.WithCodexVersion(s); _ = os.WriteFile(p, []byte(s), 0o700) }", bad: true},
		{name: "function value", body: "var wrap = executortest.WithCodexVersion\nfunc f() { _ = os.Getenv }", bad: true},
		{name: "aliased import", alias: "fakes", body: "func f(p, s string) { _ = os.WriteFile(p, []byte(fakes.WithCodexVersion(s)), 0o700) }", bad: true},
		{name: "redundant wrap inside WriteFakeEngine", body: "func f(t testing.TB, p, s string) { executortest.WriteFakeEngine(t, p, executortest.WithCodexVersion(s)); _ = os.Getenv }", bad: true},
		{name: "WriteFakeEngine", body: "func f(t testing.TB, p, s string) { executortest.WriteFakeEngine(t, p, s); _ = os.Getenv }"},
		{name: "unrelated package", body: "type other struct{}\nfunc (other) WithCodexVersion(s string) string { return s }\nfunc f() { var executortest other; _ = executortest.WithCodexVersion(\"\"); _ = os.Getenv }"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			alias := tc.alias
			source := strings.Replace(header, "ALIAS ", "", 1)
			if alias != "" {
				source = strings.Replace(header, "ALIAS", alias, 1)
			}
			problems, err := unwarmedCodexFakeReferences(map[string][]byte{"probe/probe_test.go": []byte(source + tc.body + "\n")})
			if err != nil {
				t.Fatal(err)
			}
			if (len(problems) > 0) != tc.bad {
				t.Fatalf("bad=%v, problems=%v", tc.bad, problems)
			}
		})
	}
	problems, err := unwarmedCodexFakeReferences(map[string][]byte{
		"internal/executor/executortest/fakeengine_test.go": []byte("package executortest\n\nfunc f() { _ = WithCodexVersion(\"\") }\n"),
	})
	if err != nil || len(problems) != 0 {
		t.Fatalf("executortest itself must be exempt: %v, %v", problems, err)
	}
}

func unwarmedCodexFakeReferences(sources map[string][]byte) ([]string, error) {
	names := make([]string, 0, len(sources))
	for name := range sources {
		names = append(names, name)
	}
	sort.Strings(names)
	var problems []string
	for _, name := range names {
		if filepath.ToSlash(filepath.Dir(name)) == "internal/executor/executortest" {
			continue
		}
		if _, ok := codexFakeAllowlist[name]; ok {
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, name, sources[name], parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", name, err)
		}
		local := ""
		for _, spec := range file.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil || path != executortestImportPath {
				continue
			}
			local = "executortest"
			if spec.Name != nil {
				local = spec.Name.Name
			}
		}
		if local == "" || local == "_" {
			continue
		}
		if local == "." {
			problems = append(problems, fmt.Sprintf("%s dot-imports executortest; the guard cannot see its WithCodexVersion references", name))
			continue
		}
		ast.Inspect(file, func(node ast.Node) bool {
			selector, ok := node.(*ast.SelectorExpr)
			if !ok || selector.Sel.Name != "WithCodexVersion" {
				return true
			}
			if ident, ok := selector.X.(*ast.Ident); ok && ident.Name == local && !shadowedPackage(file, ident) {
				problems = append(problems, fmt.Sprintf("%s: executortest.WithCodexVersion outside executortest; write the fake with executortest.WriteFakeEngine, which answers the version probe and warms the file", fset.Position(selector.Pos())))
			}
			return true
		})
	}
	return problems, nil
}

// shadowedPackage reports whether ident names a local declaration rather than
// the imported package. Object resolution is skipped, so it looks for a
// declaration of the same name anywhere in the file; that is deliberately
// coarse, and the only cost is a missed flag in a file that shadows the
// package name.
func shadowedPackage(file *ast.File, ident *ast.Ident) bool {
	shadowed := false
	ast.Inspect(file, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.ValueSpec:
			for _, name := range n.Names {
				if name.Name == ident.Name {
					shadowed = true
				}
			}
		case *ast.AssignStmt:
			if n.Tok == token.DEFINE {
				for _, lhs := range n.Lhs {
					if id, ok := lhs.(*ast.Ident); ok && id.Name == ident.Name {
						shadowed = true
					}
				}
			}
		case *ast.Field:
			for _, name := range n.Names {
				if name.Name == ident.Name {
					shadowed = true
				}
			}
		}
		return !shadowed
	})
	return shadowed
}

func repositoryRoot(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("locate repository root: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func trackedGoFiles(t *testing.T, root string) []string {
	t.Helper()
	out, err := exec.Command("git", "-C", root, "ls-files", "-z", "--", "*.go").Output()
	if err != nil {
		t.Fatalf("list tracked Go files: %v", err)
	}
	var files []string
	for _, name := range strings.Split(string(out), "\x00") {
		if name != "" {
			files = append(files, name)
		}
	}
	return files
}
