package codex

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"strings"
	"testing"
)

// Direct syntax only; computed commands and arbitrary wrapper shapes are not covered.
func adapterCleanupSource(t *testing.T, corpus fs.FS, path string) string {
	t.Helper()
	data, err := fs.ReadFile(corpus, path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
func adapterCleanupFunction(t *testing.T, corpus fs.FS, path, name string) string {
	t.Helper()
	source := adapterCleanupSource(t, corpus, path)
	fs := token.NewFileSet()
	file, err := parser.ParseFile(fs, path, source, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == name {
			return source[fs.Position(fn.Pos()).Offset:fs.Position(fn.End()).Offset]
		}
	}
	t.Fatalf("missing guarded function %s:%s", path, name)
	return ""
}
func TestWorkerArgumentPreparationHasNoWrapper(t *testing.T) {
	checkTestWorkerArgumentPreparationHasNoWrapper(t, os.DirFS("."))
}

func checkTestWorkerArgumentPreparationHasNoWrapper(t *testing.T, corpus fs.FS) {
	t.Helper()
	paths, err := fs.Glob(corpus, "*.go")
	if err != nil || len(paths) == 0 {
		t.Fatalf("adapter guard corpus: %v", err)
	}
	for _, name := range paths {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		source, err := fs.ReadFile(corpus, name)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, source, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if typ, ok := n.(*ast.TypeSpec); ok {
				if typ.Name.Name == "WorkerAdapter" {
					t.Error("duplicate worker decoration wrapper")
				}
				if st, ok := typ.Type.(*ast.StructType); ok {
					for _, field := range st.Fields.List {
						if len(field.Names) == 0 {
							if sel, ok := field.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "CLIExecutor" {
								t.Error("embedded CLI worker decoration wrapper")
							}
						}
					}
				}
			}
			return true
		})
	}

	if !strings.Contains(adapterCleanupFunction(t, corpus, "executor.go", "NewWorkerAdapterFactory"), "PrepareArgs") {
		t.Error("worker factory must use CLIExecutor.PrepareArgs")
	}
}
func TestManagedGitRootsUsesConfigDir(t *testing.T) {
	checkTestManagedGitRootsUsesConfigDir(t, os.DirFS("."))
}

func checkTestManagedGitRootsUsesConfigDir(t *testing.T, corpus fs.FS) {
	t.Helper()
	body := adapterCleanupFunction(t, corpus, "workspace.go", "managedGitRoots")
	if !strings.Contains(body, "config.ConfigDir(home)") || strings.Contains(body, `".weft"`) {
		t.Error("managed Git roots must use ConfigDir without a second home layout")
	}
}

func TestAdapterFixtureUsesSharedGitSetup(t *testing.T) {
	checkTestAdapterFixtureUsesSharedGitSetup(t, os.DirFS("."))
}

func checkTestAdapterFixtureUsesSharedGitSetup(t *testing.T, corpus fs.FS) {
	t.Helper()
	if body := adapterCleanupFunction(t, corpus, "managed_workspace_test.go", "managedCodexRepoWithGitName"); !strings.Contains(body, "gitfixture.Init(") || strings.Contains(body, `"init"`) {
		t.Error("adapter repository setup must delegate to gitfixture.Init")
	}
	if body := adapterCleanupFunction(t, corpus, "managed_workspace_test.go", "codexGit"); !strings.Contains(body, "gitfixture.Run(") || strings.Contains(body, "exec.Command") {
		t.Error("adapter Git driver must delegate to gitfixture.Run")
	}
}
