package runtime

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"wefthq.dev/weft/core/testutil/gitfixture"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func writeMarkdownVerificationWorkflow(t *testing.T, root string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(e2eutil.FindRepoRoot(), ".weft", "process.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var workflow map[string]any
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatalf("decode source workflow: %v", err)
	}
	workflow["verification"] = map[string][][]string{
		"commands": {{"fixture-missing-tool"}},
	}
	data, err := yaml.Marshal(workflow)
	if err != nil {
		t.Fatalf("encode fixture workflow: %v", err)
	}
	path := filepath.Join(root, ".weft", "process.yaml")
	if err := os.WriteFile(path, data, 0600); err != nil { // #nosec G703 -- root is this test's owned temporary worker root.
		t.Fatal(err)
	}
	return path
}

func TestEnqueueResolvesWorkflowForMarkdownOnlyVerificationTask(t *testing.T) {
	env := e2eutil.NewLocalWorkerEnv(t, 10*time.Millisecond)
	gitfixture.Run(t, env.Root, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(env.Root, "README.md"), []byte("# Markdown fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	path := writeMarkdownVerificationWorkflow(t, env.Root)
	gitfixture.Run(t, env.Root, "add", "-f", "--", "README.md", ".weft/process.yaml")
	gitfixture.Run(t, env.Root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "seed fixture")

	project := env.CreateProject(t, "Markdown verification admission")
	created := e2eutil.ToolObject(t, env.MCP.CallTool("tasks", map[string]any{
		"action": "create", "project_id": project, "name": "Write probe.md", "description": "Commit one Markdown file.",
		"acceptance_criteria": "The committed probe.md contains the requested text.", "estimated_hours": 1,
	}))
	task := e2eutil.StringField(t, created, "id")
	enqueued := e2eutil.ToolObject(t, env.MCP.CallTool("daemon", map[string]any{
		"action": "enqueue", "task_id": task, "executor": "codex", "model": "fixture-model",
	}))
	if enqueued["status"] != "enqueued" || enqueued["workflow"] != "weft-development" {
		t.Fatalf("want admission with the weft-development workflow, got %v", enqueued)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Verification map[string][][]string `yaml:"verification"`
	}
	// Mapping decode rejects a duplicate verification key.
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatalf("decode written workflow: %v", err)
	}
	commands := workflow.Verification["commands"]
	if len(workflow.Verification) != 1 || len(commands) != 1 || len(commands[0]) != 1 || commands[0][0] != "fixture-missing-tool" {
		t.Fatalf("want one verification key containing only the fixture command, got %v", workflow.Verification)
	}
}

func TestWorkerMarkdownOnlyVerificationFirstAttempt(t *testing.T) {
	for _, tc := range []struct {
		name, expectedStatus, outcome, reason string
		declared                              bool
	}{
		{"not_applicable", "completed", "not_applicable", "no verification commands declared and no go.mod at the project root", false},
		{"missing_command", "escalated", "rejected", "fixture-missing-tool", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := e2eutil.NewLocalWorkerEnv(t, 10*time.Millisecond)
			bin := filepath.Join(env.Root, "bin")
			for _, name := range []string{"git", "ps", "cat", "sh", "sleep", "kill", "uname", "dirname", "id"} {
				path, err := exec.LookPath(name)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
					t.Fatal(err)
				}
			}
			childEnv := e2eutil.BuildTestEnv(env.Home, env.DBPath, "PATH="+bin)
			probe := exec.Command("/bin/sh", "-c", "if command -v go; then exit 1; fi; command -v git")
			probe.Env = childEnv
			if out, err := probe.CombinedOutput(); err != nil {
				t.Fatalf("fixture PATH must have Git and no Go: %v: %s", err, out)
			}
			rootGit := func(args ...string) string {
				t.Helper()
				cmd := exec.Command("git", args...)
				cmd.Dir = env.Root
				cmd.Env = childEnv
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %v: %s", args, err, out)
				}
				return strings.TrimSpace(string(out))
			}
			rootGit("init", "-q", "-b", "main")
			if err := os.WriteFile(filepath.Join(env.Root, "README.md"), []byte("# Markdown fixture\n"), 0600); err != nil {
				t.Fatal(err)
			}
			rootGit("add", "README.md")
			if tc.declared {
				writeMarkdownVerificationWorkflow(t, env.Root)
				rootGit("add", "-f", ".weft/process.yaml")
			}
			rootGit("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "seed fixture")
			calls := filepath.Join(env.Root, "turns")
			script := fmt.Sprintf(`#!/bin/sh
set -eu
cat >/dev/null
if [ ! -f %q ]; then
    printf 'Expected Markdown\n' > probe.md
    git add -- probe.md
    git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false commit -qm 'write Markdown'
    message=committed
else
    message='<weft-no-change>\n{\"version\":1,\"reason\":\"Already committed\",\"checks\":[{\"name\":\"probe.md\",\"result\":\"present\"}]}\n</weft-no-change>'
fi
printf 'turn\n' >> %q
thread=fixture-thread
`, calls, calls) + e2eutil.NativeCodexStream("message", "thread") + "\n"
			config, err := daemon.LoadConfig(env.Root)
			if err != nil {
				t.Fatal(err)
			}
			if len(config.Executors) != 1 {
				t.Fatalf("expected a single fixture executor, got %d", len(config.Executors))
			}
			engine := config.Executors[0].Name
			executortest.WriteFakeEngine(t, filepath.Join(bin, engine), script)
			project := env.CreateProject(t, "Markdown verification")
			created := e2eutil.ToolObject(t, env.MCP.CallTool("tasks", map[string]any{
				"action": "create", "project_id": project, "name": "Write probe.md", "description": "Commit one Markdown file.",
				"acceptance_criteria": "The committed probe.md contains the requested text.", "estimated_hours": 1,
			}))
			task := e2eutil.StringField(t, created, "id")
			enqueue := map[string]any{
				"action": "enqueue", "task_id": task, "executor": engine, "model": "fixture-model",
			}
			if !tc.declared {
				enqueue["workflow"] = "software-engineering"
			}
			enqueued := e2eutil.ToolObject(t, env.MCP.CallTool("daemon", enqueue))
			if enqueued["status"] != "enqueued" {
				t.Fatalf("enqueue: %v", enqueued)
			}
			stderr, stop := e2eutil.AFStartWorkerWithBinary(t, e2eutil.HeadBinary(t, "first-attempt verification worker"), env.Root, childEnv)
			t.Cleanup(func() {
				if t.Failed() {
					e2eutil.AFLogWorkerStderr(t, stderr)
				}
			})
			var status string
			deadline := time.Now().Add(e2eutil.WorkerTerminalTimeout)
			for time.Now().Before(deadline) {
				taskState := e2eutil.ToolObject(t, env.MCP.CallTool("tasks", map[string]any{"action": "get", "task_id": task}))
				status = e2eutil.StringField(t, taskState, "status")
				if status == "completed" || status == "escalated" || status == "blocked" {
					break
				}
				time.Sleep(25 * time.Millisecond)
			}
			stop()
			rows, err := e2eutil.ReadGateEvaluationsMCP(env.MCP, task)
			if err != nil {
				t.Fatal(err)
			}
			var verification []e2eutil.GateEvaluation
			for _, row := range rows {
				if row.GateName == "verification" {
					verification = append(verification, row)
				}
			}
			if len(verification) != 1 || verification[0].Attempt != 1 ||
				verification[0].Outcome != tc.outcome || verification[0].Passed {
				t.Fatalf("want first-attempt %s verification, status=%s, audit=%+v", tc.outcome, status, verification)
			}
			row := verification[0]
			if !tc.declared {
				// Verification is not applicable here, so completion needs another
				// evaluated pass: the acceptance check compares the path the AC names.
				var acceptance []e2eutil.GateEvaluation
				for _, r := range rows {
					if r.GateName == "acceptance_check" {
						acceptance = append(acceptance, r)
					}
				}
				if len(acceptance) != 1 || !acceptance[0].Passed || acceptance[0].EvaluatedPass == nil || !*acceptance[0].EvaluatedPass {
					t.Fatalf("want one evaluated acceptance_check pass over the named path: %+v", acceptance)
				}
			}
			if tc.declared {
				if len(row.Violations) != 1 || row.Violations[0].Type != "environment" ||
					row.Violations[0].Severity != "INFO" || !strings.Contains(row.Violations[0].Description, tc.reason) {
					t.Fatalf("want one launch diagnostic: %+v", row)
				}
			} else if row.GateReason != tc.reason || row.PolicyAction != "continue" || len(row.Violations) != 0 {
				t.Fatalf("want explicit not-applicable audit: %+v", row)
			}
			if status != tc.expectedStatus {
				t.Fatalf("status=%q, want %q", status, tc.expectedStatus)
			}
			if got, err := os.ReadFile(calls); err != nil || string(got) != "turn\n" {
				t.Fatalf("want one engine turn: %q, %v", got, err)
			}
			history := e2eutil.ToolObject(t, env.MCP.CallTool("tasks", map[string]any{"action": "list_status_history", "task_id": task, "limit": 200}))
			terminals := 0
			for _, entry := range history["history"].([]any) {
				event := entry.(map[string]any)
				if event["new_status"] == tc.expectedStatus {
					terminals++
					if !tc.declared && !strings.Contains(fmt.Sprint(event["change_reason"]), "0 revisions") {
						t.Fatalf("completion lacks zero-revision receipt: %v", event)
					}
				}
			}
			if terminals != 1 {
				t.Fatalf("want one terminal receipt, found %d", terminals)
			}
			if !tc.declared {
				ref := rootGit("for-each-ref", "--format=%(refname)", "refs/heads")
				var retained string
				for _, candidate := range strings.Fields(ref) {
					if candidate != "refs/heads/main" {
						retained = candidate
					}
				}
				if retained == "" || rootGit("show", retained+":probe.md") != "Expected Markdown" {
					t.Fatalf("expected retained Markdown at %q", ref)
				}
			}
		})
	}
}
