//go:build unix

package cliartifact

import (
	"os"
	"strings"
	"testing"
)

func testBR25UnsupportedBindings(t *testing.T) {
	root, err := os.OpenRoot(RepositoryPath("internal/testutil/cliartifact"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	for _, source := range []struct {
		name, file, anchor string
		refusal            bool
	}{
		{"observed", "phase2_b_r25_run_unix_test.go", "result.ProcessFailure = execproc.WaitObserved(ctx, cmd)", false},
		{"refusal", "phase2_b_r25_bounds_unix_test.go", "if cmd.ProcessState == nil {", true},
	} {
		raw, err := root.ReadFile(source.file)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(string(raw), source.anchor) != 1 {
			t.Fatal("fixture anchor count", source.name)
		}
		t.Run(source.name+"_baseline", func(t *testing.T) {
			if err := bR25NoLateKill(raw, source.refusal); err != nil {
				t.Fatal(err)
			}
		})
		cases := []struct{ name, body, form string }{
			{"range_shadow", `for _, stderr := range []struct {
 String func(int, syscall.Signal) error
 }{{killGroup}} {
 _ = stderr.String(-cmd.Process.Pid, syscall.SIGKILL)
 }`, "*ast.RangeStmt"},
			{"type_switch", `switch stderr := value.(type) { case nil: _ = stderr }`, "*ast.TypeSwitchStmt"},
			{"func_literal_param", `_ = func(stderr bytes.Buffer) { _ = stderr }`, "*ast.FuncLit"},
			{"func_literal_result", `_ = func() (stderr bytes.Buffer) { return }`, "*ast.FuncLit"},
			{"select_comm", `select { case stderr := <-ch: _ = stderr }`, "*ast.SelectStmt"},
			{"label", `lifecycleLabel: _ = stderr`, "*ast.LabeledStmt"},
			{"local_type", `type stderr = bytes.Buffer`, "*ast.GenDecl"},
			{"local_const", `const stderr = 0`, "*ast.GenDecl"},
		}
		if !source.refusal {
			cases = append(cases, struct{ name, body, form string }{"result_shadow", `if true { err := other; _ = err }`, "named result err"}, struct{ name, body, form string }{"result_redeclare", `var result bytes.Buffer`, "named result result"})
		}
		for _, tc := range cases {
			t.Run(source.name+"_"+tc.name, func(t *testing.T) {
				body := string(raw)
				if tc.name == "range_shadow" {
					body = strings.Replace(body, "import (", "import (\n\"syscall\";", 1) + "\nvar killGroup = syscall.Kill\n"
				}
				inserted := tc.body + "\n" + source.anchor
				if !source.refusal {
					inserted = source.anchor + "\n" + tc.body
				}
				body = strings.Replace(body, source.anchor, inserted, 1)
				err := bR25NoLateKill([]byte(body), source.refusal)
				want := "r25_refused: unsupported binding " + tc.form
				if err == nil || err.Error() != want {
					t.Fatalf("%s: want %q, got %v", tc.name, want, err)
				}
				t.Log("WATCHED", err)
			})
		}
	}
}
