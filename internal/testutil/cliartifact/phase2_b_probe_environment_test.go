package cliartifact

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

// Pure composition, before the child starts. Never mutate testing.T's process
// state: the real parent called by B001 is entitled to call t.Parallel.
func bProbeEnvironment(base []string, scenario, poison, home, goroot string) []string {
	env := replaceEnv(base, "GO_WEFT_P2_OWNER_CASE", scenario)
	env = replaceEnv(env, "GO_WEFT_P2_POISON_DIR", poison)
	env = replaceEnv(env, "GO_WEFT_P2_REAL_GOROOT", goroot)
	env = replaceEnv(env, "PATH", poison+string(os.PathListSeparator)+environmentValue(base, "PATH"))
	env = replaceEnv(env, realGoEnv, "")
	if scenario == "B010" || scenario == "B031" {
		env = replaceEnv(env, "HOME", home)
	}
	return env
}

func testBProbeEnvironment(t *testing.T) {
	t.Run("outer_environment", func(t *testing.T) {
		for _, scenario := range []string{"B001", "B005", "B008", "B010", "B013", "B031"} {
			base := []string{"PATH=/saved", "GO_WEFT_CLI_REAL_GO=/real/go", "HOME=/original"}
			env := bProbeEnvironment(base, scenario, "/owned/poison", "/owned/home", "/real/root")
			if environmentValue(env, "PATH") != "/owned/poison"+string(os.PathListSeparator)+"/saved" || environmentValue(env, realGoEnv) != "" {
				t.Fatalf("%s poison not composed before Start: %v", scenario, env)
			}
			want := "/original"
			if scenario == "B010" || scenario == "B031" {
				want = "/owned/home"
			}
			if environmentValue(env, "HOME") != want {
				t.Fatalf("%s HOME not composed before Start", scenario)
			}
			if base[0] != "PATH=/saved" {
				t.Fatal("mutated parent environment")
			}
		}
	})
	t.Run("parallel_safe_dispatch", func(t *testing.T) {
		f, err := parser.ParseFile(token.NewFileSet(), "probe.go", bMergedOwnerProbe, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			x, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			if x.Name == "t" && (sel.Sel.Name == "Setenv" || sel.Sel.Name == "Chdir") {
				t.Errorf("probe marks testing state before real parallel parent: t.%s", sel.Sel.Name)
			}
			return true
		})
		if !strings.Contains(bFutureOwnerCases, `case "B001":TestAdhocEnrollConcurrentWALRecovery(t)`) {
			t.Fatal("B001 bypassed real parent")
		}
		if !strings.Contains(bFutureOwnerCases, `case "B005":_ = buildEnrollmentOverlay(t)`) {
			t.Fatal("B005 does not reach real helper directly")
		}
		if !strings.Contains(bFutureOwnerCases, `case "B008":_ = buildEnrollmentWALOverlay(t)`) {
			t.Fatal("B008 does not reach real helper directly")
		}
	})
}
