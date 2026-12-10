//go:build unix

package enrollmenttest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"testing"

	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func recorderSource(t *testing.T, changes map[string][]byte, recipe *ordinaryComposition, path string) []byte {
	t.Helper()
	if raw := changes[path]; raw != nil {
		return raw
	}
	if recipe != nil {
		if s := recipe.load(path); s != nil {
			return []byte(s.source)
		}
		return nil
	}
	raw, err := os.ReadFile(cliartifact.RepositoryPath(path))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func addOrdinaryRecorder(t *testing.T, recipe *ordinaryComposition, changes map[string][]byte) {
	t.Helper()
	failureTraceOverlay(t, changes, recipe)
	if recipe.err == nil {
		naturalOverlay(t, changes, recipe)
	}
}

func recorderAnchorMismatch(s *recipeSource, name string, fs *token.FileSet, matches []*ast.FuncDecl) error {
	var offsets []int
	for _, fn := range matches {
		offsets = append(offsets, fs.Position(fn.Pos()).Offset)
	}
	anchor := name
	original := token.NewFileSet()
	if file, err := parser.ParseFile(original, s.name, s.original, 0); err == nil {
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == name && fn.Body != nil {
				anchor = s.original[original.Position(fn.Pos()).Offset : original.Position(fn.Body.Lbrace).Offset+1]
				break
			}
		}
	}
	return s.mismatch("natural_record", anchor, offsets)
}

func addOrdinaryRecorderLifecycle(recipe *ordinaryComposition, changes map[string][]byte) {
	for _, site := range []struct{ path, anchor, before, after string }{
		{"internal/cli/adhoc_enroll_process_test.go", "\t\tExecute()", "NaturalStart()", "NaturalEnd(0)"},
		{"internal/cli/command_exit.go", "\tos.Exit(code)", "NaturalEnd(code)", ""},
	} {
		qualifier := recipe.useImport(site.path, enrollmentScopeImport, "naturalTrace")
		guard := recipe.guard(site.path, NaturalRecord)
		replacement := "if " + guard + " { " + qualifier + "." + site.before + " }\n" + site.anchor
		if site.after != "" {
			replacement += "\nif " + guard + " { " + qualifier + "." + site.after + " }"
		}
		recipe.put(site.path, "natural_lifecycle", site.anchor, replacement)
		if recipe.err != nil {
			return
		}
		changes[site.path] = []byte(recipe.files[site.path].source)
	}

	path := "internal/daemon/sqliteuri/uri.go"
	for _, pkg := range []string{"context", "database/sql", "encoding/json", "fmt", "os", "sync", "syscall", "time", "golang.org/x/sys/unix"} {
		recipe.useImport(path, pkg, "")
	}
	recipe.useImport(path, "strconv", "enrollmentScopeStrconv")
	recipe.append(path, "natural_recorder", enrollmentNaturalRecorderSource+scenarioScopeSource())
	if recipe.err == nil {
		changes[path] = []byte(recipe.files[path].source)
	}
}
