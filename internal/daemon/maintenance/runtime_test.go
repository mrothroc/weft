package maintenance_test

import (
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/maintenance/internal/profiletest"
)

func TestM0HelperMainOrder(t *testing.T) {
	root := profileRepository(t)
	for _, name := range []string{"owner_profiles_test.go", "profileattachments/profiles_test.go", "profileepochs/profiles_test.go", "profilerefusals/profiles_test.go", "profilereplay/profiles_test.go"} {
		checkProfileAdapter(t, filepath.Join(root, "internal/daemon/maintenance", name), "TestMain", "os.Exit(profiletest.OwnerFixtureMain(m.Run, admissionstore.New))")
	}
	shared := filepath.Join(root, "internal/daemon/maintenance/internal/profiletest/artifact.go")
	checkOwnerMainOrder(t, shared, "OwnerFixtureMain")
	for _, name := range []string{"internal/daemon/maintenance/m0inventory/handoff_sessions_test.go", "internal/sqliteguard/maintenance_owner_fixture_test.go"} {
		path := filepath.Join(root, name)
		checkProfileAdapter(t, path, "TestMain", "os.Exit(ownerFixtureMain(m.Run))")
		checkOwnerMainOrder(t, path, "ownerFixtureMain")
	}
}

func checkOwnerMainOrder(t *testing.T, name, function string) {
	t.Helper()
	entry := profileFunction(t, name, function)
	if len(entry.Body.List) < 3 {
		t.Fatal("owner helper child detection does not precede setup", name)
	}
	first, ok := entry.Body.List[0].(*ast.IfStmt)
	if !ok {
		t.Fatal("owner helper child detection does not precede setup", name)
	}
	call, ok := first.Cond.(*ast.CallExpr)
	if !ok {
		t.Fatal("owner helper child detection does not precede setup", name)
	}
	callee, ok := call.Fun.(*ast.Ident)
	if !ok || callee.Name != "ownerLegacyChild" {
		t.Fatal("owner helper child detection does not precede setup", name)
	}
	direct := false
	ast.Inspect(first.Body, func(n ast.Node) bool {
		if ret, ok := n.(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
			if c, ok := ret.Results[0].(*ast.CallExpr); ok {
				if id, ok := c.Fun.(*ast.Ident); ok && id.Name == "run" {
					direct = true
				}
			}
		}
		return true
	})
	if !direct {
		t.Fatal("owner helper child detection does not precede setup", name)
	}
}

func profileNodeText(t *testing.T, n ast.Node) string {
	t.Helper()
	var out strings.Builder
	if err := format.Node(&out, token.NewFileSet(), n); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func checkProfileAdapter(t *testing.T, file, function, want string) {
	t.Helper()
	body := profileFunction(t, file, function).Body.List
	if len(body) != 1 || profileNodeText(t, body[0]) != want {
		t.Fatal("fixture adapter bypassed its shared entry", file, function)
	}
}

func TestM0OwnerHelperCensusComposition(t *testing.T) {
	source, err := parser.ParseFile(token.NewFileSet(), filepath.Join(profileRepository(t), "internal/daemon/maintenance/owner_profiles_test.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	bound := false
	for _, decl := range source.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "ownerHelperScoped" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 4 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "CheckScopedProjectQuiescenceForTest" {
				return true
			}
			required, ok := call.Args[3].(*ast.CompositeLit)
			if !ok || len(required.Elts) != 1 {
				return true
			}
			row, ok := required.Elts[0].(*ast.Ident)
			bound = ok && row.Name == "row"
			return true
		})
	}
	if !bound {
		t.Fatal("helper census required anchor omitted")
	}
}

func profileRepository(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("owner-profile repository location unavailable")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "../../.."))
	if _, err := os.Stat(filepath.Join(root, "go.work")); err != nil {
		t.Fatal("owner-profile repository marker", err)
	}
	return root
}
func profileFunction(t *testing.T, file, function string) *ast.FuncDecl {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range parsed.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == function {
			return fn
		}
	}
	t.Fatal("owner-profile composition declaration missing", function)
	return nil
}

func profileCalls(t *testing.T, file, function string) map[string]int {
	t.Helper()
	calls := map[string]int{}
	ast.Inspect(profileFunction(t, file, function).Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if ok {
			switch name := call.Fun.(type) {
			case *ast.Ident:
				calls[name.Name]++
			case *ast.SelectorExpr:
				if receiver, ok := name.X.(*ast.Ident); ok {
					calls[receiver.Name+"."+name.Sel.Name]++
				}
			}
		}
		return true
	})
	return calls
}

func TestM0HelperAbsoluteLaunch(t *testing.T) {
	binary := os.Getenv("GO_WEFT_TEST_M0_OWNER_BINARY")
	cmd, err := profiletest.OwnerCommand(t.Context(), "serve", profiletest.OwnerSelection{})
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(cmd.Path) || cmd.Path != binary || cmd.Args[0] != binary {
		t.Fatalf("helper launch path is not absolute: path=%q argv0=%q want=%q", cmd.Path, cmd.Args[0], binary)
	}
}

func TestM0OwnerHelperCompletionBeforeExit(t *testing.T) {
	own := filepath.Join(profileRepository(t), "internal/daemon/maintenance/internal/profiletest/cleanup.go")
	raw, err := os.ReadFile(own)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "completed helper was killed before exit") {
		t.Fatal("cleanup matrix lost completion-before-exit assertion")
	}
}

func TestM0OwnerCleanupMatrixSingleLifetime(t *testing.T) {
	root := profileRepository(t)
	directory := filepath.Join(root, "internal/daemon/maintenance")
	matrices := 0
	err := filepath.WalkDir(directory, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, "_test.go") {
			return err
		}
		source, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(source, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if name, ok := call.Fun.(*ast.SelectorExpr); ok && name.Sel.Name == "ExerciseCleanup" {
					matrices++
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if matrices != 1 {
		t.Fatalf("cleanup matrix executes more than once: %d", matrices)
	}
	own := filepath.Join(directory, "internal/profiletest/cleanup.go")
	source, err := parser.ParseFile(token.NewFileSet(), own, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	calls := profileCalls(t, own, "ExerciseCleanup")
	if calls["NewOwnerProfileFixture"] != 1 || calls["WithOwnerProfileProvider"] != 1 || calls["NoDescendantsCleanup"] != 1 {
		t.Fatal("cleanup matrix lost single lifetime or native assertions")
	}
	for _, decl := range source.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "ExerciseCleanup" {
			continue
		}
		nested := false
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if loop, ok := n.(*ast.RangeStmt); ok {
				ast.Inspect(loop.Body, func(inner ast.Node) bool {
					if call, ok := inner.(*ast.CallExpr); ok {
						if name, ok := call.Fun.(*ast.Ident); ok && name.Name == "NewOwnerProfileFixture" {
							nested = true
						}
					}
					return true
				})
			}
			return true
		})
		if nested {
			t.Fatal("cleanup matrix repeats bootstrap per exit path")
		}
		var paths []string
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if loop, ok := n.(*ast.RangeStmt); ok {
				if values, ok := loop.X.(*ast.CompositeLit); ok {
					for _, value := range values.Elts {
						if literal, ok := value.(*ast.BasicLit); ok {
							paths = append(paths, strings.Trim(literal.Value, "\""))
						}
					}
				}
			}
			return true
		})
		if strings.Join(paths, ",") != "return,error,goexit,panic,cancel,ignore-eof,withhold-init-ack,malformed-init-ack" {
			t.Fatal("cleanup matrix lost an exit path")
		}

	}

}
