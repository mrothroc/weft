package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestHostScopeInterpretationPatterns(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"read", `func f(m map[string]string) bool { return m["project_id"] != "" }`},
		{"comma-ok", `func f(m map[string]string) bool { _, ok := m["all_projects"]; return ok }`},
		{"constant-concatenation", `const key = "project_" + "id"; func f(m map[string]string) string { return m[key] }`},
		{"closure", `var f = func(m map[string]string) string { return m["project_id"] }`},
		{"write", `func f(m map[string]string) { m["project_id"] = "x" }`},
		{"selector", `type X struct { AllProjects bool }; func f(x X) bool { return x.AllProjects }`},
		{"project-selector", `type X struct { ProjectId string }; func f(x X) bool { return x.ProjectId != "" }`},
		{"tagged-field", "type X struct { Scope string `json:\"project_id\"` }; func f(x X) string { return x.Scope }"},
		{"flag", `func get(s string) string { return s }; var value = get("all-projects")`},
		{"camel-projectID", `type X struct { projectID string }; func f(x X) string { return x.projectID }`},
		{"camel-projectId", `func f(x map[string]string) string { return x["projectId"] }`},
		{"camel-allProjects", `type X struct { allProjects bool }`},
		{"embedded", `type ProjectID string; type X struct { ProjectID }`},
		{"embedded-pointer", `type AllProjects struct{}; type X struct { *AllProjects }`},
		{"refusal", `const reason = "WORKSPACE_SCOPE_REQUIRED"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "fixture.go", "package fixture\n"+tc.body, 0)
			if err != nil {
				t.Fatal(err)
			}
			info := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Types: map[ast.Expr]types.TypeAndValue{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
			cfg := types.Config{}
			if _, err := cfg.Check("fixture", fset, []*ast.File{f}, info); err != nil {
				t.Fatal(err)
			}
			got := checkHostScopeInterpretation(fset, f, info, "internal/workspacebinding/bindings.go")
			if len(got) == 0 {
				t.Fatalf("host-scope-interpretation missed %s without any routing sink", tc.name)
			}
			for _, v := range got {
				if v.kind != "host-scope-interpretation" {
					t.Fatalf("wrong category: %+v", v)
				}
			}
		})
	}
}

func TestHostScopeInterpretationBudget(t *testing.T) {
	want := []string{
		"internal/workspacebinding/bindings.go", "internal/plugin/plugin_env.go", "internal/plugin/plugin_env_allowlist.go",
		"internal/app/app_plugins.go", "internal/cli/workspace.go", "internal/cli/daemon_worker.go",
		"internal/cli/daemon_runtime.go", "internal/cli/daemon_plugin_oneshot.go", "internal/mcp/docs/topics.go",
	}
	for _, path := range want {
		if !slices.Contains(hostScopeInterpretationPaths, path) {
			t.Errorf("missing production host coverage: %s", path)
		}
	}
	if len(hostScopeInterpretationPaths) != len(want) {
		t.Fatalf("budget drift: %v", hostScopeInterpretationPaths)
	}
}

func TestHostScopeImportScan(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{"internal/newpkg/new.go", "cmd/other/main.go", "core/newpkg/new.go", "pkg/syncinterchange/new.go", "tools/newpkg/main.go", "test/helper/new.go"} {
		writeTempGoFile(t, root, path, "package fixture\nimport _ \"wefthq.dev/weft/sdlc-contract/workspacescope\"\n")
	}
	writeTempGoFile(t, root, "internal/newpkg/new_test.go", "package fixture\nimport alias \"wefthq.dev/weft/sdlc-contract/workspacescope\"\n")
	got, err := scanHostScopeImports(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 6 {
		t.Fatalf("expected six production roots and no test import: %+v", got)
	}
	for _, v := range got {
		if filepath.IsAbs(v.file) {
			t.Fatalf("expected repo-relative path: %s", v.file)
		}
		if filepath.Base(v.file) == "new_test.go" {
			t.Fatal("scanned test as production")
		}
	}
}

func TestHostScopeInterpretationRealBudget(t *testing.T) {
	got, err := runHostScopeInterpretation(repoRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("neutral host and exact proxy must pass: %+v", got)
	}
}

func TestHostScopeProxyDoesNotInterpretForwardedValue(t *testing.T) {
	source := `package fixture
 type EntityRequest struct { Body map[string]string }
 var workspaceAssignCmd = func(args []string) EntityRequest {
  projectID := args[1]
  if projectID == "special" { projectID = "other" }
  return EntityRequest{Body:map[string]string{"project_id":projectID}}
 }`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "fixture.go", source, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Types: map[ast.Expr]types.TypeAndValue{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
	cfg := types.Config{}
	if _, err := cfg.Check("fixture", fset, []*ast.File{f}, info); err != nil {
		t.Fatal(err)
	}
	if got := checkHostScopeInterpretation(fset, f, info, "internal/cli/workspace.go"); len(got) == 0 {
		t.Fatal("proxy exception permitted a project-value branch")
	}
}

func TestHostScopeImportRootsAndRelativePaths(t *testing.T) {
	for _, rootName := range []string{"internal", "cmd", "core", "pkg", "tools", "test"} {
		t.Run(rootName, func(t *testing.T) {
			root := t.TempDir()
			writeHostScopeRootsFixture(t, root)
			path := rootName + "/nested/example.go"
			writeTempGoFile(t, root, path, "package fixture\nimport _ \"wefthq.dev/weft/sdlc-contract/workspacescope\"\n")
			got, err := scanHostScopeImports(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].file != path {
				t.Fatalf("missing import or non-relative path: %+v", got)
			}
		})
	}
}
func TestHostScopeCoverageRejectsUncheckedBudget(t *testing.T) {
	original := hostScopeInterpretationPaths
	t.Cleanup(func() { hostScopeInterpretationPaths = original })
	hostScopeInterpretationPaths = append(append([]string{}, original...), "internal/plugin/plugin_env_test.go")
	_, err := runHostScopeInterpretation(repoRoot(t))
	if err == nil || !strings.Contains(err.Error(), "budget file not checked: internal/plugin/plugin_env_test.go") {
		t.Fatalf("unchecked budget accepted: %v", err)
	}
}
func TestHostScopeCanonicalRoots(t *testing.T) {
	root := repoRoot(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	relative, err := filepath.Rel(cwd, root)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("relative", func(t *testing.T) {
		got, err := runHostScopeInterpretation(relative)
		if err != nil || len(got) != 0 {
			t.Errorf("root %s: %v %+v", relative, err, got)
		}
	})
	t.Run("symlink", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "checkout")
		if err := os.Symlink(root, link); err != nil {
			t.Skipf("os.Symlink unsupported: %v", err)
		}
		got, err := runHostScopeInterpretation(link)
		if err != nil || len(got) != 0 {
			t.Errorf("root %s: %v %+v", link, err, got)
		}
	})
}
func TestHostScopeProxyVarDeclaration(t *testing.T) {
	source := `package fixture
 type EntityRequest struct { Body map[string]string }
 var workspaceAssignCmd = func(args []string) EntityRequest {
  var projectID = "other"
  return EntityRequest{Body:map[string]string{"project_id":projectID}}
 }`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "fixture.go", source, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Types: map[ast.Expr]types.TypeAndValue{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
	cfg := types.Config{}
	if _, err := cfg.Check("fixture", fset, []*ast.File{f}, info); err != nil {
		t.Fatal(err)
	}
	if got := checkHostScopeInterpretation(fset, f, info, "internal/cli/workspace.go"); len(got) == 0 {
		t.Fatal("proxy exception permitted arbitrary var projectID")
	}
}
