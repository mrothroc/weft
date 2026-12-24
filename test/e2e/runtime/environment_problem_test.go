//go:build unix

package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/bundledprereq"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

const (
	environmentProblemSecret   = "sk-1234567890abcdefghijkl"
	environmentProblemWorkflow = `process: {name: trust-fixture}
initial: working
states:
 - name: working
   executor_action: execute
   execution: {engine: codex, model: fixture-model}
 - {name: in_progress}
 - {name: delivered, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [delivered]}
 - {from: delivered, to: [in_progress]}
 - {from: in_progress, to: [delivered]}
`
	environmentProblemEngine = `#!/bin/sh
set -eu
cat >/dev/null
printf '%s\n' 'ENVIRONMENT_PROBLEM/v1 tool_failure missing fixture tool token sk-1234567890abcdefghijkl'
exit 5
`
)

type environmentProblemInspection struct {
	TerminalConfirmed bool `json:"terminal_confirmed"`
	Terminal          *struct {
		Kind string `json:"kind"`
	} `json:"terminal"`
	EnvironmentProblem *struct {
		Source string `json:"source"`
		RunID  string `json:"run_id"`
		TaskID string `json:"task_id"`
		Kind   string `json:"kind"`
		Detail string `json:"detail"`
	} `json:"environment_problem"`
}

type environmentProblemInbox struct {
	Count               int              `json:"count"`
	Escalations         []map[string]any `json:"escalations"`
	EnvironmentProblems []struct {
		Source string `json:"source"`
		RunID  string `json:"run_id"`
		TaskID string `json:"task_id"`
		Kind   string `json:"kind"`
		Detail string `json:"detail"`
	} `json:"environment_problems"`
}

func newEnvironmentProblemFixture(t *testing.T) (*e2eutil.PublicationFixture, string) {
	t.Helper()
	cache := t.TempDir()
	f := e2eutil.NewPublicationWorkspaceWithEngines(t, true, environmentProblemWorkflow, "", e2eutil.WorkerConfigYAML(), map[string]string{
		"codex": environmentProblemEngine,
	}, "WEFT_BUNDLED_PLUGIN_CACHE="+cache)
	return f, cache
}

func TestEnvironmentProblemLifecycle(t *testing.T) {
	for _, placement := range []string{"adhoc", "pool"} {
		t.Run(placement+"/staged_provider", func(t *testing.T) {
			f, _ := newEnvironmentProblemFixture(t)
			runID, taskID := runEnvironmentProblem(t, f, placement)
			assertEnvironmentProblemReport(t, f, placement, runID, taskID)
		})
		t.Run(placement+"/provider_without_capability", func(t *testing.T) {
			f, cache := newEnvironmentProblemFixture(t)
			installProviderWithoutCapability(t, f, cache)
			runID, taskID := runEnvironmentProblem(t, f, placement)
			assertUnsupportedProviderControl(t, f, placement, runID, taskID)
		})
	}
}

func runEnvironmentProblem(t *testing.T, f *e2eutil.PublicationFixture, placement string) (runID, taskID string) {
	t.Helper()
	if placement == "pool" {
		f.Dispatch()
		runID = poolRunID(t, f.Env, f.Task)
		taskID = f.Task
		f.WaitSettled()
		return runID, taskID
	}

	taskID = f.Env.CreateTask(t, f.Project, "Report missing fixture tool", "Report a missing fixture tool.")
	out, err := f.CLI("tasks", "dispatch", taskID, "--placement", "adhoc", "--executor", "codex", "--root", f.Env.Root, "--output-format", "json")
	if err == nil {
		t.Fatalf("environment problem dispatch succeeded: %s", out)
	}
	var report struct {
		Outcome  string `json:"outcome"`
		ExitCode int    `json:"exit_code"`
		RunID    string `json:"run_id"`
	}
	if err := json.Unmarshal(out, &report); err != nil {
		t.Fatalf("decode foreground result: %v\n%s", err, out)
	}
	if report.Outcome != "environment_problem" || report.ExitCode != 5 || report.RunID == "" {
		t.Fatalf("foreground outcome=%q exit_code=%d run=%q, want environment_problem/5 with run; output: %s", report.Outcome, report.ExitCode, report.RunID, out)
	}
	return report.RunID, taskID
}

func poolRunID(t *testing.T, env *e2eutil.LocalWorkerEnv, taskID string) string {
	t.Helper()
	var runID string
	if err := env.DB.QueryRow(`SELECT COALESCE(run_id, '') FROM task_queue WHERE task_id = ?`, taskID).Scan(&runID); err != nil {
		t.Fatalf("read pool run id: %v", err)
	}
	if runID == "" {
		t.Fatalf("pool task %s has no run id", taskID)
	}
	return runID
}

func assertEnvironmentProblemReport(t *testing.T, f *e2eutil.PublicationFixture, placement, runID, taskID string) {
	t.Helper()
	inspected := environmentProblemInspect(t, f, runID)
	if inspected.Terminal == nil || inspected.Terminal.Kind != "fail" {
		t.Fatalf("run inspect did not retain a failed terminal: %+v", inspected)
	}
	if placement == "adhoc" && !inspected.TerminalConfirmed {
		t.Fatalf("adhoc run inspect did not confirm the terminal: %+v", inspected)
	}
	problem := inspected.EnvironmentProblem
	if problem == nil {
		t.Fatalf("run inspect omitted the environment problem section for %s run %s", placement, runID)
	}
	if problem.Kind != "tool_failure" || problem.RunID != runID || problem.TaskID != taskID {
		t.Fatalf("environment problem identity/kind = %+v, want tool_failure run=%s task=%s", problem, runID, taskID)
	}
	if strings.Contains(problem.Detail, environmentProblemSecret) || !strings.Contains(problem.Detail, "[REDACTED]") || strings.TrimSpace(problem.Detail) == "" {
		t.Fatalf("environment problem detail was not safely redacted: %q", problem.Detail)
	}

	inbox := environmentProblemInboxFor(t, f)
	if inbox.Count != 0 || len(inbox.Escalations) != 0 {
		t.Fatalf("environment problem entered human review: count=%d escalations=%+v", inbox.Count, inbox.Escalations)
	}
	if len(inbox.EnvironmentProblems) != 1 {
		t.Fatalf("inbox environment problems = %+v, want exactly one", inbox.EnvironmentProblems)
	}
	row := inbox.EnvironmentProblems[0]
	if row.RunID != runID || row.TaskID != taskID || row.Kind != "tool_failure" {
		t.Fatalf("inbox row = %+v, want run=%s task=%s kind=tool_failure", row, runID, taskID)
	}
	if strings.Contains(row.Detail, environmentProblemSecret) || !strings.Contains(row.Detail, "[REDACTED]") {
		t.Fatalf("inbox detail was not safely redacted: %q", row.Detail)
	}
}

func assertUnsupportedProviderControl(t *testing.T, f *e2eutil.PublicationFixture, placement, runID, taskID string) {
	t.Helper()
	inspected := environmentProblemInspect(t, f, runID)
	if inspected.EnvironmentProblem != nil {
		t.Fatalf("provider without capability exposed an environment problem section: %+v", inspected.EnvironmentProblem)
	}
	inbox := environmentProblemInboxFor(t, f)
	if inbox.Count != 0 || len(inbox.Escalations) != 0 {
		t.Fatalf("control run entered human review: %+v", inbox)
	}
	if len(inbox.EnvironmentProblems) != 0 {
		t.Fatalf("provider without capability exposed inbox environment problems: %+v", inbox.EnvironmentProblems)
	}
	// Without the advertised capability the host exposes no report section and
	// keeps only the ordinary blocked failure with its redacted diagnostic.
	history := e2eutil.ToolObject(t, f.Env.MCP.CallTool("tasks", map[string]any{"action": "list_status_history", "task_id": taskID, "limit": 200}))
	raw, err := json.Marshal(history["history"])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), environmentProblemSecret) {
		t.Fatalf("control task history leaked the report secret: %s", raw)
	}
	var entries []map[string]any
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatal(err)
	}
	blocked := false
	for _, entry := range entries {
		if entry["new_status"] == "blocked" {
			blocked = true
			if reason, _ := entry["change_reason"].(string); strings.TrimSpace(reason) == "" || strings.Contains(reason, environmentProblemSecret) {
				t.Fatalf("control terminal diagnostic is missing or unsafe: %q", reason)
			}
		}
	}
	if !blocked {
		t.Fatalf("control %s run did not settle as a blocked failure: %s", placement, raw)
	}
}

func environmentProblemInspect(t *testing.T, f *e2eutil.PublicationFixture, runID string) environmentProblemInspection {
	t.Helper()
	out, err := f.CLI("run", "inspect", "--run-id", runID, "--root", f.Env.Root)
	if err != nil {
		t.Fatalf("run inspect %s: %v\n%s", runID, err, out)
	}
	var inspection environmentProblemInspection
	if err := json.Unmarshal(out, &inspection); err != nil {
		t.Fatalf("decode run inspect: %v\n%s", err, out)
	}
	return inspection
}

func environmentProblemInboxFor(t *testing.T, f *e2eutil.PublicationFixture) environmentProblemInbox {
	t.Helper()
	out, err := f.CLI("worker", "escalations")
	if err != nil {
		t.Fatalf("worker escalations: %v\n%s", err, out)
	}
	var inbox environmentProblemInbox
	if err := json.Unmarshal(out, &inbox); err != nil {
		t.Fatalf("decode worker escalations: %v\n%s", err, out)
	}
	return inbox
}

func installProviderWithoutCapability(t *testing.T, f *e2eutil.PublicationFixture, cache string) {
	t.Helper()
	// Materialize the bundled payload before the project-local shadow exists so
	// the copy has the real binary and all supporting files.
	if out, err := f.CLI("plugin", "list", "-o", "json"); err != nil {
		t.Fatalf("materialize bundled plugin: %v\n%s", err, out)
	}
	manifest := bundledprereq.RequireMaterializedArtifact(t, cache, "plugin.yaml")
	src := filepath.Dir(manifest)
	dst := filepath.Join(f.Env.Root, ".weft", "plugins", "weft-local")
	if err := os.MkdirAll(dst, 0o700); err != nil {
		t.Fatalf("mkdir project-local plugin: %v", err)
	}
	copyPluginTree(t, src, dst)
	dropCapability(t, filepath.Join(dst, "plugin.yaml"), "execution:environment-problems-v1")
}

func copyPluginTree(t *testing.T, src, dst string) {
	t.Helper()
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatalf("read plugin payload %s: %v", src, err)
	}
	for _, entry := range entries {
		from, to := filepath.Join(src, entry.Name()), filepath.Join(dst, entry.Name())
		info, err := entry.Info()
		if err != nil {
			t.Fatalf("stat %s: %v", from, err)
		}
		if entry.IsDir() {
			if err := os.MkdirAll(to, 0o700); err != nil {
				t.Fatalf("mkdir %s: %v", to, err)
			}
			copyPluginTree(t, from, to)
			continue
		}
		body, err := os.ReadFile(from) // #nosec G304 -- fixture-owned plugin payload.
		if err != nil {
			t.Fatalf("read %s: %v", from, err)
		}
		mode := info.Mode().Perm()
		if mode == 0 {
			mode = 0o600
		}
		if err := os.WriteFile(to, body, mode); err != nil { // #nosec G703 -- fixture-owned project-local plugin copy.
			t.Fatalf("write %s: %v", to, err)
		}
	}
}

func dropCapability(t *testing.T, manifest, capability string) {
	t.Helper()
	raw, err := os.ReadFile(manifest) // #nosec G304 -- fixture-owned project-local plugin manifest.
	if err != nil {
		t.Fatalf("read manifest %s: %v", manifest, err)
	}
	lines := strings.Split(string(raw), "\n")
	entry := "- name: " + capability
	found := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == entry {
			if found >= 0 {
				t.Fatalf("%s declares %s more than once", manifest, capability)
			}
			found = i
		}
	}
	if found < 0 {
		t.Fatalf("%s does not declare %s", manifest, capability)
	}
	indent := len(lines[found]) - len(strings.TrimLeft(lines[found], " "))
	end := found + 1
	for end < len(lines) {
		next := lines[end]
		if strings.TrimSpace(next) == "" {
			break
		}
		if len(next)-len(strings.TrimLeft(next, " ")) <= indent {
			break
		}
		end++
	}
	if end <= found+1 {
		t.Fatalf("%s: capability %s has no fields beneath it", manifest, capability)
	}
	out := append(append([]string{}, lines[:found]...), lines[end:]...)
	if err := os.WriteFile(manifest, []byte(strings.Join(out, "\n")), 0o600); err != nil { // #nosec G703 -- fixture-owned project-local plugin manifest.
		t.Fatalf("write manifest %s: %v", manifest, err)
	}
}
