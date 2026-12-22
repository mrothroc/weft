//go:build darwin || linux

package cli_singleshot

import (
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

func TestVerificationRejectionNamesFailingPackages(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"test", `import "testing"
func TestRoundTrip(t *testing.T) { t.Fatal("private-canary") }`, "TestRoundTrip"},
		{"setup", `import _ "example.invalid/widget"`, "setup failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSingleShotFixture(t, true)
			singleShotWrite(t, filepath.Join(f.root, ".weft", "process.yaml"), strings.ReplaceAll(singleShotWorkflow, "acceptance_check", "verification"), 0600)
			singleShotWrite(t, filepath.Join(f.root, "go.mod"), "module example.invalid\n\ngo 1.27\n", 0600)
			singleShotWrite(t, filepath.Join(f.root, "widget", "widget.go"), "package widget\n", 0600)
			singleShotGit(t, f.root, "add", "go.mod", "widget")
			singleShotGit(t, f.root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qam", "verification base")
			singleShotWrite(t, filepath.Join(f.bin, "pi"), `#!/bin/sh
set -eu
cat >/dev/null
file=widget/widget_test.go
if ! test -f "$file"; then
cat >"$file" <<'GO'
package widget
`+tc.body+`
GO
fi
echo >>"$file"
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
			if len(history.Rows) == 0 {
				t.Fatalf("no audit, exit %d: %s %s", code, out, stderr)
			}
			g := history.Rows[0]
			if g.EvaluationID == "" || g.TaskID != f.task || g.FromState != "work_a" || g.ToState != "work_b" || g.GateName != "verification" || g.Outcome != "rejected" || g.GateReason != "Build or tests failed" {
				t.Fatalf("wrong gate: %+v", g)
			}
			if !strings.Contains(g.Diagnostic, "example.invalid/widget") || !strings.Contains(g.Diagnostic, tc.want) || strings.Contains(g.Diagnostic, "private-canary") {
				t.Errorf("audit diagnostic=%q, want widget and %s", g.Diagnostic, tc.want)
			}
			for line := range strings.SplitSeq(out, "\n") {
				if strings.Contains(line, `gate="verification" provider="weft-local" edge="work_a->work_b"`) {
					t.Log(line)
					if !strings.Contains(line, "evaluation_attempt="+strconv.Itoa(g.Attempt)+" outcome=rejected policy=none audit=confirmed") || !strings.Contains(line, " diagnostic="+strconv.Quote(g.Diagnostic)+" gate_reason=") || g.Diagnostic == "" {
						t.Errorf("missing or inconsistent diagnostic: %s", line)
					}
					return
				}
			}
			t.Fatalf("missing gate line: %s", out)
		})
	}
}
