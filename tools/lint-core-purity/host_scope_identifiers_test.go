package main

import (
	"fmt"
	"strings"
	"testing"
)

func TestHostScopeIdentifierDefinitions(t *testing.T) {
	forms := []struct{ name, source string }{
		{"short", `func f() { NAME := ""; _ = NAME }`},
		{"var", `var NAME string`}, {"const", `const NAME = ""`},
		{"type", `type NAME string`}, {"func", `func NAME() {}`},
		{"param", `func f(NAME string) {}`}, {"result", `func f() (NAME string) { return }`},
		{"field", `type X struct { NAME string }`},
		{"embedded", `type NAME struct{}; type X struct { NAME }`},
		{"label", `func f() { NAME: for { break NAME } }`},
	}
	for _, path := range []string{"internal/plugin/plugin_env.go", "internal/cli/workspace.go"} {
		for _, name := range []string{"projectids", "project_ids", "ProjectIDs", "PROJECT_IDS", "projectID", "projectId", "ProjectID", "project_id", "PROJECT_ID", "allProjects", "AllProjects", "all_projects", "ALL_PROJECTS"} {
			for _, form := range forms {
				t.Run(path+"/"+name+"/"+form.name, func(t *testing.T) {
					got := scopeReviewFixture(t, "", strings.ReplaceAll(form.source, "NAME", name), path)
					if len(got) == 0 {
						t.Fatalf("scope definition escaped: %s %s in %s", form.name, name, path)
					}
				})
			}
		}
	}
}

func TestHostScopeIdentifierUses(t *testing.T) {
	for _, path := range []string{"internal/plugin/plugin_env.go", "internal/cli/workspace.go"} {
		for _, name := range []string{"projectids", "project_ids", "ProjectIDs", "PROJECT_IDS", "projectID", "projectId", "project_id", "PROJECT_ID", "allProjects", "ALL_PROJECTS"} {
			for _, body := range []string{`func f() string { return NAME }`, `func f() { x := NAME; _ = x }`, `func f() { NAME = "other" }`, `func f() bool { return NAME == "" }`, `func f() { println(NAME) }`} {
				got := scopeReviewFixture(t, "var "+name+" string", strings.ReplaceAll(body, "NAME", name), path)
				if len(got) == 0 {
					t.Errorf("scope use escaped: %s in %s", strings.ReplaceAll(body, "NAME", name), path)
				}
			}
			got := scopeReviewFixture(t, fmt.Sprintf("func %s() {}", name), "func f() { "+name+"() }", path)
			if len(got) == 0 {
				t.Errorf("scope function use escaped: %s in %s", name, path)
			}
		}
	}
}

func TestHostScopeUnrelatedIdentifiers(t *testing.T) {
	for _, path := range []string{"internal/plugin/plugin_env.go", "internal/cli/workspace.go"} {
		if got := scopeReviewFixture(t, "", `type projectRoot string; func projectDirectory(projectName projectRoot) (projectPath projectRoot) { currentProject := projectName; return currentProject }`, path); len(got) != 0 {
			t.Fatalf("neutral identifier rejected: %+v", got)
		}
	}
}
