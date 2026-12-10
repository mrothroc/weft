package main

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"strings"
	"testing"
)

func scopeReviewFixture(t *testing.T, declarations, body, path string) []violation {
	t.Helper()
	fset := token.NewFileSet()
	decl, err := parser.ParseFile(fset, "declarations.go", "package fixture\n"+declarations, 0)
	if err != nil {
		t.Fatal(err)
	}
	use, err := parser.ParseFile(fset, "use.go", "package fixture\n"+body, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Types: map[ast.Expr]types.TypeAndValue{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
	cfg := types.Config{}
	if _, err := cfg.Check("fixture", fset, []*ast.File{decl, use}, info); err != nil {
		t.Fatal(err)
	}
	return checkHostScopeInterpretation(fset, use, info, path)
}

func TestHostScopeValueSpecsEveryBudgetFile(t *testing.T) {
	for _, path := range hostScopeInterpretationPaths {
		for _, source := range []string{`var projectID string`, `const allProjects = true`, `func f() { var projectId string; _ = projectId }`} {
			if got := scopeReviewFixture(t, "", source, path); len(got) == 0 {
				t.Errorf("missed ValueSpec %s in %s", source, path)
			}
		}
	}
}

func TestHostScopeNameNormalization(t *testing.T) {
	for _, name := range []string{"project_id", "project-id", "projectID", "projectId", "ProjectID", "PROJECT_ID", "all_projects", "all-projects", "allProjects", "AllProjects", "ALL_PROJECTS", "WORKSPACE_SCOPE_REQUIRED", "INVALID_SCOPE_ARGUMENTS", "SCOPE_CONTEXT_UNAVAILABLE"} {
		t.Run(name, func(t *testing.T) {
			source := `func f(m map[string]string) string { return m["` + name + `"] }`
			if got := scopeReviewFixture(t, "", source, hostScopeInterpretationPaths[0]); len(got) == 0 {
				t.Fatalf("scope spelling missed: %s", name)
			}
		})
	}
	for _, name := range []string{"projectRoot", "projectIdentity", "my_project_id", "allProjectsCount", "project", "workspaceName"} {
		if scopeInterpretationName(name) {
			t.Errorf("unrelated name rejected: %s", name)
		}
	}
	if got := scopeReviewFixture(t, "", `var projectRoot string; func f() string { return projectRoot }`, hostScopeInterpretationPaths[0]); len(got) != 0 {
		t.Fatalf("neutral identifier rejected: %+v", got)
	}
}

func TestHostScopeMethodSelectionIsNotAField(t *testing.T) {
	decl := "type Box struct { Opaque string `json:\"project_id\"` }; func (Box) Neutral() {}"
	for _, body := range []string{`func f(b Box) { b.Neutral() }`, `func f() { _ = Box.Neutral }`} {
		if got := scopeReviewFixture(t, decl, body, hostScopeInterpretationPaths[0]); len(got) != 0 {
			t.Errorf("method index interpreted as field index: declaration=%s; violations=%+v", decl, got)
		}
	}
	if got := scopeReviewFixture(t, decl, `func f(b Box) string { return b.Opaque }`, hostScopeInterpretationPaths[0]); len(got) == 0 {
		t.Fatal("tagged field selection escaped")
	}
}

func TestHostScopeImportSubpackages(t *testing.T) {
	const prefix = "wefthq.dev/weft/sdlc-contract/workspacescope"
	for _, tc := range []struct {
		suffix string
		want   int
	}{{"", 1}, {"/adapter", 1}, {"/adapter/nested", 1}, {"extra", 0}, {"-other/adapter", 0}} {
		t.Run(tc.suffix, func(t *testing.T) {
			root := t.TempDir()
			writeHostScopeRootsFixture(t, root)
			writeTempGoFile(t, root, "internal/example/example.go", `package fixture; import _ "`+prefix+tc.suffix+`"`)
			got, err := scanHostScopeImports(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != tc.want {
				t.Fatalf("scope import segment boundary %q: got %+v want %d", tc.suffix, got, tc.want)
			}
		})
	}
}

func TestHostScopeImportSkipsNonProductionTrees(t *testing.T) {
	root := t.TempDir()
	writeHostScopeRootsFixture(t, root)
	for _, dir := range []string{"testdata", "vendor", ".hidden"} {
		writeTempGoFile(t, root, "internal/example/"+dir+"/fixture.go", `package fixture; import _ "wefthq.dev/weft/sdlc-contract/workspacescope"`)
	}
	writeTempGoFile(t, root, "internal/example/live.go", "package example")
	got, err := scanHostScopeImports(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("nonproduction imports scanned: %+v", got)
	}
}

func TestHostScopeIndependentEnforceCategory(t *testing.T) {
	root := newScopeMutationRepo(t)
	writeTempGoFile(t, root, hostScopeInterpretationPaths[0], `package fixture; func f(m map[string]string) bool { return m["project_id"] != "" }`)
	t.Chdir(root)
	var stdout, stderr bytes.Buffer
	code := runCLI(&stdout, &stderr, cliOptions{mode: modeEnforce, scope: scopeHardGate, format: formatText})
	if code != 1 || !strings.Contains(stderr.String(), "host-scope-interpretation: 1 violation(s)") {
		t.Fatalf("scope category missing: rc=%d stdout=%s stderr=%s", code, &stdout, &stderr)
	}
}
