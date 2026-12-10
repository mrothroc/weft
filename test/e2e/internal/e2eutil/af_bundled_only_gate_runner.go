package e2eutil

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
)

func AssertAFGateAudit(t *testing.T, env *LocalWorkerEnv, taskID string, expected map[string]string) {
	t.Helper()
	records, err := ReadGateEvaluationsMCP(env.MCP, taskID)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]bool)
	for _, entry := range records {
		r := entry.GateEvaluationRecord
		notes := fmt.Sprintf("%+v", entry)
		t.Logf("task_progress.notes=%s", notes)
		want, ok := expected[r.GateName]
		if !ok {
			t.Errorf("unexpected gate audit: %s", notes)
			continue
		}
		if r.SchemaVersion != 1 || r.EvaluationID == "" {
			t.Errorf("invalid audit identity: %s", notes)
		}
		if want == "passed" {
			if r.Outcome != "passed" || !r.Passed || r.PolicyAction != "none" || r.UnavailableReason != "" {
				t.Errorf("want passed verdict: %s", notes)
			}
			if r.EvaluatedPass == nil || *r.EvaluatedPass != (r.GateName == "verification") {
				t.Errorf("expected evidence from verification only: %s", notes)
			}
			if r.GateName == "acceptance_check" && (len(r.Violations) != 2 || r.Violations[0].Severity != "INFO" || !strings.Contains(r.Violations[0].Description, "not a git repository") || r.Violations[1].Type != "standalone_check_verdict" || r.Violations[1].Severity != "INFO" || r.Violations[1].Description != "standalone check verdict, not evidence of work") {
				t.Errorf("non-git acceptance evidence was lost: %s", notes)
			}
		} else if r.Outcome != "unavailable" || r.PolicyAction != want || r.UnavailableReason != "provider_unavailable" || r.Passed {
			t.Errorf("want unavailable/%s: %s", want, notes)
		}
		seen[r.GateName] = true
	}
	for name, want := range expected {
		if !seen[name] {
			t.Errorf("missing %s audit for %s; observed %v", want, name, seen)
		}
	}
}

func SeedAFVerificationWorkspaceAt(t *testing.T, root string) {
	t.Helper()
	path := filepath.Join(root, "bin", "codex")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	seed := fmt.Sprintf(`
pwd > %q
cat > go.mod <<'MOD'
module example.com/af-fixture

go 1.24.0
MOD
cat > answer.go <<'GO'
package fixture
func Answer() int { return 42 }
GO
cat > answer_test.go <<'GO'
package fixture
import ("os"; "testing")
func TestAnswer(t *testing.T) {
 if Answer() != 42 { t.Fatal("wrong answer") }
 root, err := os.Getwd()
 if err != nil { t.Fatal(err) }
 if err := os.WriteFile(%q, []byte(root), 0600); err != nil { t.Fatal(err) }
}
GO
if [ -e .git ] && [ "$(git rev-parse --is-inside-work-tree 2>/dev/null)" = true ]; then
 git add -- go.mod answer.go answer_test.go
 git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false commit --allow-empty -qm 'fixture verification input'
fi
`, filepath.Join(root, "executor-root"), filepath.Join(root, "verification-root"))
	script := strings.Replace(string(original), "set -eu", "set -eu\n"+seed, 1)
	bin, err := os.OpenRoot(filepath.Join(root, "bin"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bin.Close() }()
	writeErr := execproc.WriteExecutableFile(func() (*os.File, error) {
		return bin.OpenFile("codex", os.O_WRONLY|os.O_TRUNC, 0755)
	}, strings.NewReader(script))
	if writeErr != nil {
		t.Fatal(writeErr)
	}
}
