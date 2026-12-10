package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/testfixture"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestWeftLocal_DeliberateStateMigrationSmoke(t *testing.T) {
	projectRoot := initCleanPushedRepo(t)
	db := filepath.Join(t.TempDir(), "weft-local-smoke.db")

	// Smoke the config-validate + plugin-boot path via `weft scheduler start
	// --dry-run` (the successor to the retired `daemon start --dry-run`; the
	// scheduler cluster is advertised by the local weft-local backend).
	stdout, stderr, err := e2eutil.RunCLIInDirWithEnv(t, db, projectRoot, nil, "scheduler", "start", "--dry-run")
	if err != nil {
		t.Fatalf("scheduler dry-run failed: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	if strings.Contains(stdout+stderr, "defaultplugin") {
		t.Fatalf("scheduler startup output referenced defaultplugin:\nstdout:%s\nstderr:%s", stdout, stderr)
	}

	stderrBuf := &migrationSmokeStderrBuffer{}
	s := startMCPInDirCapturingStderr(t, db, projectRoot, stderrBuf)
	assertMigratedToolsAvailable(t, s)

	project := e2eutil.ToolObject(t, s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "weft-local migration smoke",
	}))
	projectID := e2eutil.StringField(t, project, "id")

	// The deploy gate resolves the release's repo: label against the basename
	// of the git worktree containing the plugin process's cwd (projectRoot
	// here), and refuses when it cannot. The release must declare that repo.
	release := e2eutil.ToolObject(t, s.CallTool("releases", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       "v-migration-smoke",
		"labels":     "repo:" + filepath.Base(projectRoot),
	}))
	releaseID := e2eutil.StringField(t, release, "id")

	designedTask := e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{
		"action":              "create",
		"project_id":          projectID,
		"release_id":          releaseID,
		"name":                "Build migrated lifecycle smoke",
		"description":         "Exercise the migrated SDLC plugin from tools through gates and storage.",
		"acceptance_criteria": "Design review passes and the task completes through MCP.",
		"priority":            "medium",
		"needs_design":        true,
	}))
	designedTaskID := e2eutil.StringField(t, designedTask, "id")
	if designedTask["status"] != "needs_design" {
		t.Fatalf("designed task status = %v, want needs_design", designedTask["status"])
	}

	plainTask := e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{
		"action":              "create",
		"project_id":          projectID,
		"release_id":          releaseID,
		"name":                "Document migrated smoke result",
		"description":         "Record the operator-visible outcome of the migration smoke.",
		"acceptance_criteria": "Smoke result is visible from the release lifecycle.",
		"priority":            "low",
	}))
	plainTaskID := e2eutil.StringField(t, plainTask, "id")

	_ = e2eutil.ToolObject(t, s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "create", "task_id": designedTaskID, "agent_id": "e2e-migration-design-author"}, migrationSmokeDesignContent)))

	designReview := e2eutil.ToolObject(t, s.CallTool("designs", map[string]any{
		"action":  "review",
		"task_id": designedTaskID,
	}))
	if designReview["status"] != "structural_precondition_passed" {
		t.Fatalf("design review status = %v, want structural_precondition_passed; response: %#v", designReview["status"], designReview)
	}
	if designReview["source"] != "local" || designReview["plugin_source"] != "weft-local" {
		t.Fatalf("design review source = %v plugin_source = %v, want local/weft-local", designReview["source"], designReview["plugin_source"])
	}
	assertTaskStatus(t, s, designedTaskID, "design_ready")
	if v, ok := designReview["status_transition"]; !ok || v != nil {
		t.Fatalf("review reported a transition: %#v", designReview)
	}

	planReview := e2eutil.ToolObject(t, s.CallTool("releases", map[string]any{
		"action": "review",
		"id":     releaseID,
	}))
	if planReview["source"] != "local" || planReview["plugin_source"] != "weft-local" {
		t.Fatalf("plan review source = %v plugin_source = %v, want local/weft-local", planReview["source"], planReview["plugin_source"])
	}

	release = e2eutil.ToolObject(t, s.CallTool("releases", map[string]any{
		"action": "update",
		"id":     releaseID,
		"status": "in_progress",
	}))
	if release["status"] != "in_progress" {
		t.Fatalf("release status = %v, want in_progress", release["status"])
	}

	// A structural review cannot admit implementation or deployment of the designed release.
	refused := e2eutil.ParseToolResult(t, s.CallTool("tasks", map[string]any{"action": "update", "id": designedTaskID, "status": "in_progress"}))
	if !refused.IsError {
		t.Fatal("structural review admitted implementation")
	}
	blocked := e2eutil.ParseToolResult(t, s.CallTool("releases", map[string]any{"action": "update", "id": releaseID, "status": "deployed", "allow_skip_code_review": true, "operator": "smoke-operator", "bypass_reason": "test code-review bypass"}))
	if !blocked.IsError {
		t.Fatal("release with unapproved design deployed")
	}
	attestE2EDesign(t, s, designedTaskID, designReview)
	completeTaskThroughMCP(t, s, designedTaskID, "e2e-migration-design-author")
	completeTaskThroughMCP(t, s, plainTaskID, "weft-local-smoke-agent")

	// The release_shipped guardrail requires release-scoped code-review
	// evidence for the in_progress→deployed transition. This smoke test
	// exercises the wiring end-to-end and does not have a code-review
	// pipeline configured, so use the explicit bypass with operator +
	// reason — exactly the operator path the gate documents for
	// emergencies and for environments without a code-review service.
	release = e2eutil.ToolObject(t, s.CallTool("releases", map[string]any{
		"action":                 "update",
		"id":                     releaseID,
		"status":                 "deployed",
		"allow_skip_code_review": true,
		"operator":               "weft-local-smoke-agent",
		"bypass_reason":          "e2e migration smoke: no code-review pipeline configured",
	}))
	if release["status"] != "deployed" {
		t.Fatalf("release status = %v, want deployed", release["status"])
	}

	if strings.Contains(stderrBuf.String(), "defaultplugin") {
		t.Fatalf("MCP startup output referenced defaultplugin:\n%s", stderrBuf.String())
	}
}

const migrationSmokeDesignContent = `<problem_analysis>The migration needs an end-to-end proof that plugin tools, gates, preconditions, and storage operate together.</problem_analysis>
<proposed_solution>Run a deliberate state smoke through MCP.<alternatives_considered>Unit-only checks were rejected because they do not prove runtime wiring.</alternatives_considered></proposed_solution>
<implementation_plan>Exercise design review, release plan review, task progress, completion, and deployment.<phases>create, review, implement, deploy</phases></implementation_plan>
<technical_decisions>Use Mode 1 and the embedded weft-local plugin.</technical_decisions>
<testing_strategy>Assert tool outputs and final release/task states.</testing_strategy>
<risk_assessment>Low risk because the test uses isolated temp storage.</risk_assessment>`

func completeTaskThroughMCP(t *testing.T, s *e2eutil.MCPSession, taskID, agentID string) {
	t.Helper()

	claimed := e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{
		"action":   "claim",
		"task_id":  taskID,
		"agent_id": agentID,
	}))
	if claimed["status"] != "claimed" {
		t.Fatalf("task %s status after claim = %v, want claimed", taskID, claimed["status"])
	}

	progress := e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{
		"action":     "log_progress",
		"task_id":    taskID,
		"agent_id":   agentID,
		"percentage": 50,
		"notes":      "migration smoke in progress",
	}))
	if progress["status"] != "claimed" {
		t.Fatalf("task %s status after progress = %v, want claimed", taskID, progress["status"])
	}

	mcpEnterWork(t, s, taskID, agentID)
	completed := e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{
		"action":   "complete",
		"task_id":  taskID,
		"agent_id": agentID,
		"summary":  "migration smoke task completed",
	}))
	if completed["status"] != "completed" {
		t.Fatalf("task %s status after complete = %v, want completed", taskID, completed["status"])
	}
}

func assertMigratedToolsAvailable(t *testing.T, s *e2eutil.MCPSession) {
	t.Helper()
	resp := s.Send("tools/list", map[string]any{})
	var list struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(resp.Result, &list); err != nil {
		t.Fatalf("unmarshal tools/list: %v", err)
	}
	seen := map[string]bool{}
	for _, tool := range list.Tools {
		seen[tool.Name] = true
	}
	for _, name := range []string{"projects", "releases", "tasks", "designs", "epics", "journeys", "decisions"} {
		if !seen[name] {
			t.Fatalf("tools/list missing migrated weft-local tool %q; seen=%v", name, seen)
		}
	}
}

func assertTaskStatus(t *testing.T, s *e2eutil.MCPSession, taskID, want string) {
	t.Helper()
	task := e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{
		"action": "get",
		"id":     taskID,
	}))
	if task["status"] != want {
		t.Fatalf("task %s status = %v, want %s", taskID, task["status"], want)
	}
}

// migrationSmokeStderrBuffer synchronizes the child stderr copier and live snapshots.
type migrationSmokeStderrBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *migrationSmokeStderrBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *migrationSmokeStderrBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func startMCPInDirCapturingStderr(t *testing.T, dbPath, dir string, stderr *migrationSmokeStderrBuffer) *e2eutil.MCPSession {
	t.Helper()

	cmd := exec.Command(e2eutil.HeadBinary(t, "startMCPInDirCapturingStderr"), "mcp")
	cmd.Dir = dir
	cmd.Env = e2eutil.BuildTestEnv(dir, dbPath, "WEFT_MODE=basic", "WEFT_RUNTIME_DIR="+e2eutil.PrivateRuntimeRoot(t))

	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}

	t.Cleanup(func() {
		_ = stdin.Close()
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
		}
	})

	s := &e2eutil.MCPSession{
		Cmd:    cmd,
		Stdin:  stdin,
		Reader: bufio.NewReader(stdout),
		T:      t,
		NextID: 1,
	}
	s.Initialize()
	return s
}

func initCleanPushedRepo(t *testing.T) string {
	t.Helper()

	remote := filepath.Join(t.TempDir(), "remote.git")
	runGit(t, "", "init", "--bare", remote)

	dir := t.TempDir()
	e2eutil.WriteConfigMode(t, dir, "basic")
	weftDir := filepath.Join(dir, ".weft")
	// Startup validation requires a registered host adapter and refuses unregistered ones.
	daemonConfig := []byte("max_concurrent: 1\nexecutors:\n  - name: claude\n    adapter: claude\n    max_concurrent: 1\n")
	if err := os.WriteFile(filepath.Join(weftDir, "daemon.yaml"), daemonConfig, 0o644); err != nil {
		t.Fatalf("write daemon config: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("migration smoke\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}

	runGit(t, dir, "init", "--initial-branch=main")
	runGit(t, dir, "config", "user.email", "smoke@example.test")
	runGit(t, dir, "config", "user.name", "Migration Smoke")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "initial smoke repo")
	runGit(t, dir, "remote", "add", "origin", remote)
	runGit(t, dir, "push", "-u", "origin", "main")

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "status", "--porcelain")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git status: %v", err)
	}
	if strings.TrimSpace(string(out)) != "" {
		t.Fatalf("fresh smoke repo is dirty:\n%s", out)
	}
	return dir
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}
