package verification

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
)

func TestChangedGoPackagesTestdataSelectsOwner(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, root string)
	}{
		{
			name: "plain",
			setup: func(t *testing.T, root string) {
				writeFile(t, filepath.Join(root, "changed", "testdata", "fixture", "data.go"), "package fixture\n")
			},
		},
		{
			name: "testdata_module",
			setup: func(t *testing.T, root string) {
				writeFile(t, filepath.Join(root, "changed", "testdata", "fixture", "go.mod"), "module example.invalid/fixture\n\ngo 1.24.0\n")
				writeFile(t, filepath.Join(root, "changed", "testdata", "fixture", "data.go"), "package fixture\n")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, base := selectionRepo(t)
			tc.setup(t, root)
			got, err := changedGoPackages(t.Context(), root, base)
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{"./changed"}; !reflect.DeepEqual(got, want) {
				t.Fatalf("selection=%q, want %q", got, want)
			}
		})
	}
}

func TestChangedGoPackagesTestdataModuleFileSelectsOwner(t *testing.T) {
	root, base := selectionRepo(t)
	writeFile(t, filepath.Join(root, "changed", "testdata", "fixture", "go.mod"), "module example.invalid/fixture\n\ngo 1.24.0\n")
	got, err := changedGoPackages(t.Context(), root, base)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"./changed"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("selection=%q, want %q", got, want)
	}
}

func TestChangedGoPackagesTestdataWithoutOwnerRunsFullSuite(t *testing.T) {
	root, base := selectionRepo(t)
	writeFile(t, filepath.Join(root, "assets", "testdata", "x.go"), "package x\n")
	got, err := changedGoPackages(t.Context(), root, base)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"./..."}; !reflect.DeepEqual(got, want) {
		t.Fatalf("selection=%q, want %q", got, want)
	}
}

// selectionOutsideModules builds a repo whose named directories are modules of
// their own. Their go.mod files are committed in the base so a later change
// under them is what drives the selection.
func selectionOutsideModules(t *testing.T, work string, modules ...string) (string, string) {
	t.Helper()
	root, _ := selectionRepo(t)
	for _, module := range modules {
		writeFile(t, filepath.Join(root, filepath.FromSlash(module), "go.mod"),
			"module example.invalid/"+strings.ReplaceAll(module, "/", "-")+"\n\ngo 1.24.0\n")
	}
	base := selectionCommit(t, root)
	if work != "" {
		writeFile(t, filepath.Join(root, "go.work"), work)
	}
	return root, base
}

func TestChangedGoPackagesPartitionsModules(t *testing.T) {
	const rootWork = "go 1.24.0\n\nuse .\n"
	assertPlan := func(t *testing.T, root, base, want string) {
		t.Helper()
		plan, err := changedPackages(t.Context(), root, base, nil)
		if err != nil || fmt.Sprint(plan) != want {
			t.Fatal(plan, err)
		}
	}
	touchTool := func(t *testing.T, root string) {
		t.Helper()
		writeFile(t, filepath.Join(root, "tool", "tool_test.go"), "package tool\nimport \"testing\"\nfunc TestTool(t *testing.T) {}\n")
		writeFile(t, filepath.Join(root, "tool", "testdata", "current.go"), "package current\n")
	}

	t.Run("no_work", func(t *testing.T) {
		root, base := selectionOutsideModules(t, "", "tool")
		touchTool(t, root)
		assertPlan(t, root, base, "[{tool [.]}]")
	})

	t.Run("root_work", func(t *testing.T) {
		root, base := selectionOutsideModules(t, rootWork, "tool")
		touchTool(t, root)
		assertPlan(t, root, base, "[{tool [.]}]")
	})

	t.Run("with_root_change", func(t *testing.T) {
		root, base := selectionOutsideModules(t, "", "tool")
		touchTool(t, root)
		writeFile(t, filepath.Join(root, "changed", "code.go"), "package changed\nconst Changed = true\n")
		assertPlan(t, root, base, "[{tool [.]} {. [./changed]}]")
	})

	t.Run("two_modules", func(t *testing.T) {
		root, base := selectionOutsideModules(t, "", "tool", "vendor/widget")
		writeFile(t, filepath.Join(root, "tool", "code.go"), "package tool\n")
		writeFile(t, filepath.Join(root, "vendor", "widget", "code.go"), "package widget\n")
		assertPlan(t, root, base, "[{tool [.]} {vendor/widget [.]}]")
	})

	t.Run("pending_full_suite", func(t *testing.T) {
		root, base := selectionOutsideModules(t, "", "tool")
		touchTool(t, root)
		if err := os.RemoveAll(filepath.Join(root, "changed")); err != nil {
			t.Fatal(err)
		}
		assertPlan(t, root, base, "[{tool [.]} {. [./...]}]")
	})

	t.Run("module_file_only", func(t *testing.T) {
		root, base := selectionOutsideModules(t, "", "tool")
		writeFile(t, filepath.Join(root, "tool", "go.mod"), "module example.invalid/tool\n\ngo 1.24.0\n\n// bump\n")
		assertPlan(t, root, base, "[{tool [./...]}]")
	})
}

func TestBuildTestGateNestedRootUnresolved(t *testing.T) {
	t.Setenv("GOWORK", "off")
	root, base := selectionOutsideModules(t, "", "tool")
	writeFile(t, filepath.Join(root, "tool", "tool_test.go"), "package tool\nimport \"testing\"\nfunc TestTool(t *testing.T) {}\n")

	if err := os.Remove(filepath.Join(root, "tool/go.mod")); err != nil {
		t.Fatal(err)
	}
	started := false
	gate := &BuildTestGate{testRunner: func(context.Context, execproc.Spec) execproc.Result {
		started = true
		return execproc.Result{}
	}}
	evaluation, err := gate.Evaluate(t.Context(), VerificationInput{Root: root, BaseCommit: base})
	if err != nil {
		t.Fatal(err)
	}
	if !evaluation.Blocked {
		t.Fatalf("evaluation not blocked: %+v", evaluation)
	}
	if evaluation.CheckSucceeded {
		t.Fatalf("evaluation unexpectedly succeeded: %+v", evaluation)
	}
	if started {
		t.Fatalf("a go test process was started for a module outside the workspace")
	}
	if len(evaluation.Findings) != 1 {
		t.Fatalf("findings = %+v, want exactly one", evaluation.Findings)
	}
	finding := evaluation.Findings[0]
	if finding.Category != "module_root_unresolved" || !strings.Contains(finding.Message, "tool") {
		t.Fatalf("finding = %+v, want category %q naming tool", finding, "module_root_unresolved")
	}
}

func TestChangedGoPackagesKeepsWorkspaceMember(t *testing.T) {
	root, _ := selectionRepo(t)
	writeFile(t, filepath.Join(root, "go.work"), "go 1.24.0\n\nuse (\n\t.\n\t./member\n)\n")
	writeFile(t, filepath.Join(root, "member", "go.mod"), "module example.invalid/member\n\ngo 1.24.0\n")
	writeFile(t, filepath.Join(root, "member", "pkg", "code.go"), "package pkg\n")
	base := selectionCommit(t, root)
	writeFile(t, filepath.Join(root, "member", "pkg", "code.go"), "package pkg\nconst Changed = true\n")

	got, err := changedGoPackages(t.Context(), root, base)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"./member/pkg"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("selection=%q, want %q", got, want)
	}
}

func TestChangedGoPackagesUnreadableWorkRunsFullSuite(t *testing.T) {
	root, base := selectionRepo(t)
	writeFile(t, filepath.Join(root, "go.work"), "this is not a go.work file\n")
	writeFile(t, filepath.Join(root, "changed", "code.go"), "package changed\nconst Changed = true\n")
	got, err := changedGoPackages(t.Context(), root, base)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"./..."}; !reflect.DeepEqual(got, want) {
		t.Fatalf("selection=%q, want %q", got, want)
	}
}

func changedGoPackages(ctx context.Context, root, base string) ([]string, error) {
	p, err := changedPackages(ctx, root, base, nil)
	if err != nil {
		return nil, err
	}
	if p.nested() {
		return nil, fmt.Errorf("unexpected nested selection %v", p)
	}
	if len(p) == 0 {
		return []string{}, nil
	}
	return p[0].packages, nil
}
