//go:build unix

package runtime

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

const boundWorkflow = e2eutil.PublicationBaseWorkflow + `gates: {script_runner: {}}
gate_bindings:
  - transition: {from: working, to: delivered}
    gate: script_runner
    auto: true
    script_path: checks/review
    args: ["one argument", "$literal"]
`

func TestScriptRunnerBindingDispatch(t *testing.T) {
	for _, placement := range []string{"pool", "adhoc"} {
		for _, outcome := range []string{"clean", "high"} {
			t.Run(placement+"/"+outcome, func(t *testing.T) {
				root := t.TempDir()
				dir := filepath.Join(root, "checks")
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
				script := `#!/bin/sh
set -eu
test "$#" = 2
test "$1" = 'one argument'
test "$2" = '$literal'
test "$(git -C "$WEFT_GATE_WORKSPACE" show HEAD:answer.txt)" = delivered
echo ran >> marker
`
				high := outcome == "high"
				if high {
					script += `echo '{"severity":"HIGH","message":"unchecked error"}'
`
				}
				if err := execproc.WriteExecutable(filepath.Join(dir, "review"), []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
				f := e2eutil.NewPublicationWorkspaceWithEngines(t, true, boundWorkflow, "", e2eutil.WorkerConfigYAML(), nil, "WEFT_GATE_SCRIPT_ROOT="+root)
				engine, witness := evidenceFixtureEngine(t, f.Env, `echo delivered >answer.txt
git add answer.txt probe.txt
git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false commit --allow-empty -qm result`)
				if out, err := f.CLI("workflow", "show"); err != nil {
					t.Fatalf("static load: %v %s", err, out)
				}
				if placement == "pool" {
					f.Dispatch()
					f.WaitSettled()
				} else {
					f.Task = f.Env.CreateTask(t, f.Project, "review fixture", "Commit answer.txt.")
					out, err := f.CLI("tasks", "dispatch", f.Task, "--placement", "adhoc", "--executor", engine, "--model", "fixture-model", "--root", f.Env.Root)
					if (err != nil) != high {
						t.Fatalf("dispatch: %v %s", err, out)
					}
				}
				assertEvidenceEngineRan(t, witness, f.Env.Root)
				rows, err := e2eutil.ReadGateEvaluationsMCP(f.Env.MCP, f.Task)
				marker, readErr := os.ReadFile(filepath.Join(dir, "marker"))
				if err != nil || len(rows) == 0 || readErr != nil || strings.Count(string(marker), "ran\n") != len(rows) {
					t.Fatalf("audit=%+v err=%v marker=%q %v", rows, err, marker, readErr)
				}
				wantProvider := "weft-local"
				if placement == "pool" {
					// pluginWorkerBackend.RecordGateEvaluation clears the serving ID before worker RPC.
					wantProvider = ""
				}
				for _, r := range rows {
					if r.TaskID != f.Task || r.GateName != "script_runner" || r.Provider != wantProvider || r.FromState != "working" || r.ToState != "delivered" || r.Attempt < 1 || r.ProgressID == "" || r.Passed == high {
						t.Fatalf("audit %+v", r)
					}
					if high {
						if r.Outcome != "rejected" || len(r.Violations) != 1 || r.Violations[0].Description != "unchecked error" || r.Violations[0].Type != "script_finding" || r.Violations[0].Severity != "HIGH" {
							t.Fatalf("finding %+v", r)
						}
					} else if r.Outcome != "passed" || r.EvaluatedPass == nil || !*r.EvaluatedPass || len(r.Violations) != 0 {
						t.Fatalf("pass %+v", r)
					}
				}
				delivered := false
				for _, e := range f.History() {
					if e["new_status"] == "delivered" || e["new_status"] == "completed" {
						delivered = true
					}
				}
				if delivered == high {
					t.Fatalf("history %+v", f.History())
				}
			})
		}
	}
}

func TestGateAuthoringReviewerExample(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	doc := firstUseCLI(t, dir)("docs", "get", "--topic", "gate-authoring")
	if !strings.Contains(doc, "validated binding") || !strings.Contains(doc, "script_path") {
		t.Fatal("missing binding guidance")
	}
	src := firstUseDocFence(t, doc, "python")
	review := filepath.Join(dir, "review")
	if err := execproc.WriteExecutable(review, []byte(src), 0700); err != nil {
		t.Fatal(err)
	}
	fake := `#!/bin/sh
set -eu
test "$PWD" = "$WEFT_GATE_WORKSPACE"
test "$*" = 'check --isolated --no-cache --output-format json --select F .'
echo diagnostic >&2
echo "$ROWS"
exit "$STATUS"
`
	if err := execproc.WriteExecutable(filepath.Join(dir, "ruff"), []byte(fake), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		rows, status string
		ok           bool
	}{
		{`[{"message":"first"},{"message":"second"}]`, "1", true}, {"[]", "0", true}, {"bad", "0", false}, {"[]", "1", false}, {"[]", "2", false},
	} {
		cmd := exec.CommandContext(t.Context(), review, "--select", "F")
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "WEFT_GATE_WORKSPACE="+dir, "ROWS="+tc.rows, "STATUS="+tc.status)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if (err == nil) != tc.ok || !strings.Contains(stderr.String(), "diagnostic") {
			t.Fatalf("%+v: %s %v %s", tc, out, err, stderr.String())
		}
		if tc.ok && tc.status == "1" {
			lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
			if len(lines) != 2 {
				t.Fatal(lines)
			}
			for i, want := range []string{"first", "second"} {
				var row map[string]string
				if json.Unmarshal([]byte(lines[i]), &row) != nil || len(row) != 2 || row["severity"] != "HIGH" || row["message"] != want {
					t.Fatal(lines)
				}
			}
		} else if len(out) != 0 {
			t.Fatalf("unexpected stdout %s", out)
		}
	}
}
