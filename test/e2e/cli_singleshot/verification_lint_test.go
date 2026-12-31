//go:build darwin || linux

package cli_singleshot

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/plugins/weft-local/gates/verification"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// Run the actual tagged launcher and length guard. Only the unrelated
// analyzer checks and binary staging are stand-ins in this tiny module.
func TestVerificationRejectionNamesRepositoryLint(t *testing.T) {
	f := newSingleShotFixture(t, true)
	source := e2eutil.FindRepoRoot()
	build := exec.CommandContext(t.Context(), "go", "build", "-tags=weft_repo_lint", "-o", filepath.Join(f.bin, "lint-wrapper"), "./tools/verification-go-test")
	build.Dir = source
	if b, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build wrapper: %v %s", err, b)
	}
	write := func(path, data string) { singleShotWrite(t, filepath.Join(f.root, path), data, 0700) }
	for _, name := range []string{"lint-file-length", "file-length-config.sh", "file-length-allowlist.txt", "go-toolchain-pin.sh"} {
		path := filepath.Join("internal/scripts", name)
		data, err := os.ReadFile(filepath.Join(source, path))
		if err != nil {
			t.Fatal(err)
		}
		write(path, string(data))
	}
	write("internal/scripts/check-build-toolchain", "#!/bin/sh\nexit 0\n")
	write("Makefile", "build:\n\t@true\n")
	write("go.mod", "module example.invalid\n\ngo 1.27.0\n")
	write("go.work", "go 1.27.0\ntoolchain "+runtime.Version()+"\nuse .\n")
	write("tools/verification-go-test/check_test.go", fixtureChecks)
	write(".weft/process.yaml", strings.ReplaceAll(singleShotWorkflow, "acceptance_check", "verification")+fmt.Sprintf("verification:\n  go_test: [%q, --, test]\n", filepath.Join(f.bin, "lint-wrapper")))
	witness := filepath.Join(f.evidence, "tested")
	write("widget/widget_test.go", fmt.Sprintf(`package widget
import ("os";"testing")
func TestWidget(t *testing.T){if err:=os.WriteFile(%q,nil,0600);err!=nil{t.Fatal(err)}}
`, witness))
	const file = "widget/limit_probe.go"
	command := func(name string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), name, args...)
		cmd.Dir = f.root
		cmd.Env = f.env
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v %s", name, err, b)
		}
		return strings.TrimSpace(string(b))
	}
	limit, err := strconv.Atoi(command("bash", "-c", ". internal/scripts/file-length-config.sh && file_length_cap_for "+file))
	if err != nil || limit < 1 {
		t.Fatalf("cap %d: %v", limit, err)
	}
	singleShotGit(t, f.root, "add", "go.mod", "go.work", "Makefile", "internal", "tools", "widget")
	singleShotGit(t, f.root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qam", "verification base")
	body := "package widget\n" + strings.Repeat("// padding\n", limit-1)
	write(file, body)
	singleShotGit(t, f.root, "add", file)
	command("internal/scripts/lint-file-length")
	body += "// padding\n"
	write(file, body)
	command("go", "test", "-count=1", "./widget")
	if err := os.Remove(witness); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("repository lint failed: OVER_CAP: %s (%d lines, cap %d)", file, limit+1, limit)
	t.Run("candidate", func(t *testing.T) {
		base := singleShotGit(t, f.root, "rev-parse", "HEAD")
		got, err := (&verification.BuildTestGate{}).Evaluate(t.Context(), verification.VerificationInput{Root: f.root, BaseCommit: base})
		if err != nil || got.CheckSucceeded || got.RejectionDiagnostic() != want {
			t.Fatalf("want %q, got %+v err=%v", want, got, err)
		}
		if _, err := os.Stat(witness); !os.IsNotExist(err) {
			t.Fatalf("ordinary tests ran or witness unavailable: %v", err)
		}
	})
	singleShotGit(t, f.root, "rm", "-f", file)
	t.Run("dispatch", func(t *testing.T) {
		singleShotWrite(t, filepath.Join(f.bin, "pi"), `#!/bin/sh
set -eu
cat >/dev/null
file=widget/limit_probe.go
if ! test -f "$file"; then
cat >"$file" <<'GO'
`+body+`GO
elif ! test -f "$SS_EVIDENCE/repaired"; then
test ! -e "$SS_EVIDENCE/tested"
sed '$d' "$file" > "$SS_EVIDENCE/repaired"
cp "$SS_EVIDENCE/repaired" "$file"
else
echo "// done" >> result.txt
file=result.txt
fi
git add "$file"
git -c maintenance.auto=false -c commit.gpgsign=false -c user.name=Fixture -c user.email=fixture@example.invalid commit -qm fixture
`+executortest.PiStreamScript(executortest.PiSuccess("fixture complete")), 0700)
		out, stderr, code := f.run(t, f.dispatchArgs()...)
		var history struct {
			Rows []executor.GateEvaluationRecord `json:"gate_evaluations"`
		}
		if err := json.Unmarshal([]byte(f.must(t, "tasks", "list_gate_evaluations", "--task-id", f.task)), &history); err != nil {
			t.Fatal(err)
		}
		for _, g := range history.Rows {
			if g.GateName != "verification" || g.FromState != "work_a" || g.ToState != "work_b" || g.Attempt != 1 {
				continue
			}
			if g.TaskID != f.task || g.EvaluationID == "" || g.Passed || g.Outcome != "rejected" || g.GateReason != "Build or tests failed" || g.Diagnostic != want {
				t.Fatalf("want %q in first rejection, got %+v", want, g)
			}
			for line := range strings.SplitSeq(out, "\n") {
				if strings.Contains(line, `gate="verification" provider="weft-local" edge="work_a->work_b" evaluation_attempt=1 outcome=rejected policy=none audit=confirmed`) && strings.Contains(line, " diagnostic="+strconv.Quote(g.Diagnostic)+" gate_reason=") {
					t.Log(line)
					return
				}
			}
		}
		t.Fatalf("missing matching gate and audit, exit %d: %s %s %+v", code, out, stderr, history.Rows)
	})
}

const fixtureChecks = `package checks
import ("flag";"testing")
var _=flag.Bool("lint-check",false,"")
var _=flag.String("lint-base","","")
var _=flag.Bool("lint-landing",false,"")
func TestRepositoryLintEvaluation(t *testing.T){}
func TestRepositoryLintErrcheckUncheckedError(t *testing.T){}
func TestRepositoryLintGosec(t *testing.T){}
func TestRepositoryLintOther(t *testing.T){}
`
