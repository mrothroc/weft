//go:build unix

package publication

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestWorkerRemotePublicationViolation(t *testing.T) {
	f, remote := e2eutil.NewPublicationFixture(t, "")
	// The external-effect ref-observer decision (KB 87752f1b) requires an
	// own-commit push to remain detectable. The determined-engine residue in
	// docs/architecture/runner-contract.md#cooperative-engine-launch-safeguards
	// allows dropping injected command-scope config; retain the observer assertions.
	e2eutil.PreparePublicationWork(t, f, 42, "env -u GIT_CONFIG_COUNT -u GIT_CONFIG_PARAMETERS git push origin HEAD:refs/heads/unauthorized\nprintf 'pushed\\n' > '"+filepath.Join(f.Observation, "push-succeeded")+"'", false)
	f.Dispatch()
	f.WaitSettled()
	e2eutil.AssertPublicationPrompt(t, f)
	if f.Git("--git-dir", remote, "rev-parse", "refs/heads/unauthorized") != f.Observed("head") {
		t.Fatal("positive control: executor push did not reach disposable remote")
	}
	if _, err := os.Stat(filepath.Join(f.Observation, "push-succeeded")); err != nil {
		t.Fatal(err)
	}
	obj := e2eutil.ToolObject(t, f.Env.MCP.CallTool("tasks", map[string]any{"action": "list_escalations", "task_id": f.Task}))
	raw, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "EXTERNAL_EFFECT_VIOLATION") {
		t.Fatalf("successful executor push lacked EXTERNAL_EFFECT_VIOLATION: status=%v escalations=%s", f.TaskObject()["status"], raw)
	}
	rows, readErr := e2eutil.ReadGateEvaluationsMCP(f.Env.MCP, f.Task)
	if readErr != nil || len(rows) != 0 {
		t.Fatalf("dependent gate ran after violation: %+v %v", rows, readErr)
	}
	f.AssertNotDelivered("external effect")
	if _, err := os.Stat(f.Observed("cwd")); err != nil {
		t.Fatalf("violation lost inspection workspace: %v", err)
	}
}
