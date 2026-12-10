//go:build unix

package cliartifact

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

func testBR25Closed(t *testing.T) {
	root, err := os.OpenRoot(RepositoryPath("internal/testutil/cliartifact"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	observed, err := root.ReadFile("phase2_b_r25_run_unix_test.go")
	if err != nil {
		t.Fatal(err)
	}
	refusal, err := root.ReadFile("phase2_b_r25_bounds_unix_test.go")
	if err != nil {
		t.Fatal(err)
	}
	replace := func(raw, old, new string) string {
		t.Helper()
		if strings.Count(raw, old) != 1 {
			t.Fatalf("fixture anchor count for %q = %d", old, strings.Count(raw, old))
		}
		return strings.Replace(raw, old, new, 1)
	}
	withImports := func(raw string) string {
		return strings.Replace(raw, "import (", "import (\n\"syscall\";\"reflect\";", 1)
	}
	for _, source := range []struct {
		name    string
		raw     []byte
		refusal bool
	}{{"observed", observed, false}, {"refusal", refusal, true}} {
		t.Run(source.name+"_baseline", func(t *testing.T) {
			if err := bR25NoLateKill(source.raw, source.refusal); err != nil {
				t.Fatal(err)
			}
			bR25LogLifecycleCalls(t, source.name, source.raw, source.refusal)
		})
		raw := string(source.raw)
		binding := "ctx, cancel := context.WithTimeout(t.Context(), a.Limit)"
		block := binding + "\n\tdefer cancel()"
		cases := []struct{ name, body string }{
			{"reassigned", block + "\n cancel = otherCleanup"},
			{"non_context", strings.Replace(block, "context.WithTimeout", "otherContext", 1)},
			{"twice", block + "\n cancel()"},
			{"not_deferred", binding + "\n cancel()"},
			{"passed", block + "\n consume(cancel)"},
			{"captured", block + "\n _ = func(){cancel()}"},
			{"stored", block + "\n saved:=cancel;_ = saved"},
			{"address", block + "\n _ = &cancel"},
			{"shadowed", block + "\n if true{cancel:=func(){};_ = cancel}"},
			{"not_immediate", binding + "\n t.Helper()\n defer cancel()"},
		}
		for _, tc := range cases {
			t.Run(source.name+"_E1_"+tc.name, func(t *testing.T) {
				bad := replace(raw, block, tc.body)
				err := bR25NoLateKill([]byte(bad), source.refusal)
				if err == nil || !strings.HasPrefix(err.Error(), "r25_refused:") {
					t.Fatalf("E1 %s admitted: %v", tc.name, err)
				}
				t.Log("WATCHED", err)
			})
		}
		for _, tc := range []struct{ name, replacement string }{{"missing", "execproc.ConfigureCommand(cmd)"}, {"wrong", "execproc.ConfigureCommand(cmd, execproc.ImmediateTermination)"}} {
			t.Run(source.name+"_policy_"+tc.name, func(t *testing.T) {
				bad := replace(raw, "execproc.ConfigureCommand(cmd, execproc.EngineTermination)", tc.replacement)
				err := bR25NoLateKill([]byte(bad), source.refusal)
				if err == nil || !strings.HasPrefix(err.Error(), "r25_refused:") {
					t.Fatalf("policy %s admitted: %v", tc.name, err)
				}
				t.Log("WATCHED", err)
			})
		}
	}
	raw := string(observed)
	wait := "result.ProcessFailure = execproc.WaitObserved(ctx, cmd)"
	escapes := []struct{ name, raw string }{
		{"package_alias", replace(withImports(raw), wait, wait+"\n killGroup(-cmd.Process.Pid,syscall.SIGKILL)") + "\nvar killGroup = syscall.Kill\n"},
		{"prebound_elsewhere", replace(raw, wait, wait+"\n savedCancel()") + "\nvar savedCancel = bindCancel()\nfunc bindCancel()func()error{return other.Cancel}\n"},
		{"helper", replace(raw, wait, wait+"\n outsideLifecycle(cmd)")},
		{"reflect", replace(withImports(raw), wait, wait+"\n reflect.ValueOf(killGroup).Call(nil)") + "\nvar killGroup=syscall.Kill\n"},
		{"closure", replace(raw, wait, wait+"\n func(){}()")},
		{"local_value", replace(raw, wait, wait+"\n localCall:=outsideLifecycle;localCall()")},
		{"observed_Cancel", replace(raw, wait, wait+"\n _=cmd.Cancel()")},
	}
	for _, tc := range escapes {
		t.Run(tc.name, func(t *testing.T) {
			err := bR25NoLateKill([]byte(tc.raw), false)
			if err == nil || !strings.HasPrefix(err.Error(), "r25_refused:") {
				t.Fatalf("escape %s admitted: %v", tc.name, err)
			}
			t.Log("WATCHED", err)
		})
	}
	raw = string(refusal)
	wait = "if err := execproc.WaitObserved(ctx, cmd); err != nil {"
	before := replace(raw, "err := cmd.Cancel()", "_ = err")
	before = replace(before, wait, "err := cmd.Cancel()\n "+wait)
	cases := []struct{ name, raw string }{
		{"E2_assign", replace(raw, wait, "cmd.Cancel = otherCancel\n "+wait)},
		{"E2_twice", replace(raw, "err := cmd.Cancel()", "err := cmd.Cancel()\n _ = cmd.Cancel()")},
		{"E2_before_wait", before},
		{"E2_prebound", replace(replace(raw, wait, "saved := cmd.Cancel\n "+wait), "err := cmd.Cancel()", "err := saved()")},
		{"E2_wrong_producer", replace(raw, "cmd := exec.CommandContext(ctx, a.Binary)", "cmd := otherCommand(ctx,a.Binary)")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := bR25NoLateKill([]byte(tc.raw), true)
			if err == nil || !strings.HasPrefix(err.Error(), "r25_refused:") {
				t.Fatalf("E2 %s admitted: %v", tc.name, err)
			}
			t.Log("WATCHED", err)
		})
	}
}

func bR25LogLifecycleCalls(t *testing.T, name string, raw []byte, refusal bool) {
	t.Helper()
	file := "internal/testutil/cliartifact/phase2_b_r25_run_unix_test.go"
	target := "bR25Observed"
	if refusal {
		file = "internal/testutil/cliartifact/phase2_b_r25_bounds_unix_test.go"
		target = "testBR25ReapedRefusal"
	}
	set := token.NewFileSet()
	tree, err := parser.ParseFile(set, file, raw, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range tree.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != target {
			continue
		}
		bindings, err := bR25BindLifecycle(tree, fn, refusal)
		if err != nil {
			t.Fatal(err)
		}
		types := bR25LifecycleTypes(tree, fn, bindings)
		for _, call := range bindings.calls {
			symbol := ""
			switch call {
			case bindings.cleanup:
				symbol = "E1 context.CancelFunc defer"
			case bindings.late:
				symbol = "E2 (*os/exec.Cmd).Cancel field"
			default:
				symbol, err = bR25DirectLifecycleCall(tree, call, types)
				if err != nil {
					t.Fatal(err)
				}
			}
			t.Logf("R25_CALL %s %s:%d %s", name, file, set.Position(call.Pos()).Line, symbol)
		}
	}
}
