package runtime

import (
	"bufio"
	"database/sql"
	"io"
	_ "modernc.org/sqlite"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestDogfoodCanary_FirstSessionMode1MCP(t *testing.T) {
	t.Run("runtime_dir_set", func(t *testing.T) {
		runCanaryFirstSession(t, freshCanaryRuntimeDir(t))
	})
	t.Run("runtime_dir_unset", func(t *testing.T) {
		runCanaryFirstSession(t, "")
	})
	t.Run("fresh_install_env_contract", testFreshInstallEnvContract)
}

// testFreshInstallEnvContract pins freshInstallEnv's runtime contract: it never
// inherits the caller's WEFT_RUNTIME_DIR or WEFT_ADHOC_AUTHORITY_ROOT, and it
// carries exactly the runtime directory its caller passes.
func testFreshInstallEnvContract(t *testing.T) {
	chosenRuntime := filepath.Join(t.TempDir(), "chosen-runtime")
	t.Setenv("WEFT_RUNTIME_DIR", filepath.Join(t.TempDir(), "caller-runtime"))
	t.Setenv("WEFT_ADHOC_AUTHORITY_ROOT", filepath.Join(t.TempDir(), "caller-authority"))

	t.Run("runtime_dir_set", func(t *testing.T) {
		env := freshInstallEnv(t.TempDir(), chosenRuntime)
		if got, _ := envLookup(env, "WEFT_RUNTIME_DIR"); got != chosenRuntime {
			t.Fatalf("WEFT_RUNTIME_DIR = %q, want %q", got, chosenRuntime)
		}
		if got, ok := envLookup(env, "WEFT_ADHOC_AUTHORITY_ROOT"); ok {
			t.Fatalf("WEFT_ADHOC_AUTHORITY_ROOT = %q, want absent", got)
		}
	})
	t.Run("runtime_dir_unset", func(t *testing.T) {
		env := freshInstallEnv(t.TempDir(), "")
		if got, ok := envLookup(env, "WEFT_RUNTIME_DIR"); ok {
			t.Fatalf("WEFT_RUNTIME_DIR = %q, want absent", got)
		}
		if got, ok := envLookup(env, "WEFT_ADHOC_AUTHORITY_ROOT"); ok {
			t.Fatalf("WEFT_ADHOC_AUTHORITY_ROOT = %q, want absent", got)
		}
	})
}

// freshCanaryRuntimeDir creates the set arm's runtime directory: fresh, mode
// 0700, symlink-resolved (runtime destinations refuse symlink ancestors, and
// Darwin's /var is one), and outside the fresh HOME's .weft.
func freshCanaryRuntimeDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "runtime")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatalf("create runtime dir: %v", err)
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("resolve runtime dir: %v", err)
	}
	return resolved
}

// runCanaryFirstSession runs the first-session canary against its own fresh HOME
// and project, with runtimeDir as the child runtime selection (empty leaves the
// server on its own default under HOME).
func runCanaryFirstSession(t *testing.T, runtimeDir string) {
	t.Helper()
	home := t.TempDir()
	dbPath := filepath.Join(home, ".weft", "sdlc.db")
	assertUninitializedFirstSessionRefuses(t, home, runtimeDir)
	runFreshInstallInit(t, home, runtimeDir)
	s := startFreshInstallMCP(t, home, io.Discard, runtimeDir)
	db := openCanaryDB(t, dbPath)

	assertCanaryTools(t, s, "projects", "releases", "tasks", "auth")
	assertAuthLoggedOut(t, s)

	project := e2eutil.MustToolJSONMap(t, s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "canary-project",
	}))
	projectID := e2eutil.StringField(t, project, "id")
	assertDBString(t, db, "project name", "canary-project",
		`SELECT name FROM projects WHERE id = ?`, projectID)
	assertDBString(t, db, "project status", "active",
		`SELECT status FROM projects WHERE id = ?`, projectID)

	release := e2eutil.MustToolJSONMap(t, s.CallTool("releases", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       "v0.1",
	}))
	releaseID := e2eutil.StringField(t, release, "id")
	assertDBString(t, db, "release status", "planned",
		`SELECT status FROM releases WHERE id = ?`, releaseID)

	claimableTask := e2eutil.MustToolJSONMap(t, s.CallTool("tasks", map[string]any{
		"action":              "create",
		"project_id":          projectID,
		"release_id":          releaseID,
		"name":                "Fix quickstart typo",
		"description":         "Small documentation-only first task.",
		"acceptance_criteria": "Quickstart text is corrected.",
		"priority":            "low",
	}))
	claimableTaskID := e2eutil.StringField(t, claimableTask, "id")
	assertTaskRow(t, db, claimableTaskID, taskRowWant{
		Status:    "todo",
		Priority:  "low",
		ReleaseID: releaseID,
		ClaimedBy: "",
	})

	designTask := e2eutil.MustToolJSONMap(t, s.CallTool("tasks", map[string]any{
		"action":              "create",
		"project_id":          projectID,
		"release_id":          releaseID,
		"name":                "Design onboarding canary flow",
		"description":         "Define the first-session workflow and persistence assertions.",
		"acceptance_criteria": "Design-required work starts in needs_design.",
		"priority":            "critical",
		"needs_design":        true,
	}))
	designTaskID := e2eutil.StringField(t, designTask, "id")
	assertTaskRow(t, db, designTaskID, taskRowWant{
		Status:    "needs_design",
		Priority:  "critical",
		ReleaseID: releaseID,
		ClaimedBy: "",
	})

	updateTarget := e2eutil.MustToolJSONMap(t, s.CallTool("tasks", map[string]any{
		"action":              "create",
		"project_id":          projectID,
		"release_id":          releaseID,
		"name":                "Prepare release readiness checklist",
		"description":         "Capture release entry criteria before work starts.",
		"acceptance_criteria": "Checklist exists and is linked to the release.",
		"priority":            "high",
	}))
	updateTargetID := e2eutil.StringField(t, updateTarget, "id")
	assertDBInt(t, db, "release task count", 3,
		`SELECT COUNT(*) FROM tasks WHERE project_id = ? AND release_id = ?`, projectID, releaseID)

	updated := e2eutil.MustToolJSONMap(t, s.CallTool("tasks", map[string]any{
		"action":        "update",
		"id":            updateTargetID,
		"update_fields": map[string]any{"needs_design": true},
	}))
	if updated["status"] != "needs_design" {
		t.Fatalf("update_fields needs_design status = %v, want needs_design", updated["status"])
	}
	assertTaskRow(t, db, updateTargetID, taskRowWant{
		Status:    "needs_design",
		Priority:  "high",
		ReleaseID: releaseID,
		ClaimedBy: "",
	})
	assertDBInt(t, db, "needs_design task count", 2,
		`SELECT COUNT(*) FROM tasks WHERE release_id = ? AND status = 'needs_design'`, releaseID)

	filtered := e2eutil.ExtractItems(t, e2eutil.MustToolText(t, s.CallTool("tasks", map[string]any{
		"action":     "list",
		"project_id": projectID,
		"filter":     map[string]any{"release_id": releaseID},
	})))
	if len(filtered) != 3 {
		t.Fatalf("tasks list filter release_id returned %d tasks, want 3: %v", len(filtered), filtered)
	}

	blockedClaimRaw := s.CallTool("tasks", map[string]any{
		"action":   "claim",
		"task_id":  claimableTaskID,
		"agent_id": "canary-agent",
	})
	blockedClaim := e2eutil.ParseToolResult(t, blockedClaimRaw)
	if !blockedClaim.IsError {
		t.Fatalf("claim before release in_progress should be blocked by release_in_progress gate; got %s", e2eutil.ToolText(t, blockedClaimRaw))
	}
	if got := blockedClaim.Content[0].Text; !strings.Contains(got, "planned") || !strings.Contains(got, "in_progress") {
		t.Fatalf("release gate error = %q, want mention planned and in_progress", got)
	}
	assertTaskRow(t, db, claimableTaskID, taskRowWant{
		Status:    "todo",
		Priority:  "low",
		ReleaseID: releaseID,
		ClaimedBy: "",
	})

	review := e2eutil.MustToolJSONMap(t, s.CallTool("releases", map[string]any{
		"action": "review",
		"id":     releaseID,
	}))
	if review["source"] != "local" || review["plugin_source"] != "weft-local" {
		t.Fatalf("plan review source = %v plugin_source = %v, want local/weft-local", review["source"], review["plugin_source"])
	}
	if review["review_scope"] != "structural" || review["content_evaluated"] != false {
		t.Fatalf("expected a structural plan review: %v", review)
	}
	if _, ok := review["score"]; ok {
		t.Fatal("public plan review contains score")
	}
	assertDBString(t, db, "release still planned after review", "planned",
		`SELECT status FROM releases WHERE id = ?`, releaseID)

	release = e2eutil.MustToolJSONMap(t, s.CallTool("releases", map[string]any{
		"action": "update",
		"id":     releaseID,
		"status": "in_progress",
	}))
	if release["status"] != "in_progress" {
		t.Fatalf("release update status = %v, want in_progress", release["status"])
	}
	assertDBString(t, db, "release persisted status", "in_progress",
		`SELECT status FROM releases WHERE id = ?`, releaseID)

	claimed := e2eutil.MustToolJSONMap(t, s.CallTool("tasks", map[string]any{
		"action":   "claim",
		"task_id":  claimableTaskID,
		"agent_id": "canary-agent",
	}))
	if claimed["status"] != "claimed" {
		t.Fatalf("claim status = %v, want claimed", claimed["status"])
	}
	assertTaskRow(t, db, claimableTaskID, taskRowWant{
		Status:    "claimed",
		Priority:  "low",
		ReleaseID: releaseID,
		ClaimedBy: "canary-agent",
	})
	assertDBInt(t, db, "claim work log count", 1,
		`SELECT COUNT(*) FROM work_logs WHERE task_id = ? AND event_type = 'claim'`, claimableTaskID)

	mcpEnterWork(t, s, claimableTaskID, "canary-agent")
	completed := e2eutil.MustToolJSONMap(t, s.CallTool("tasks", map[string]any{
		"action":   "complete",
		"task_id":  claimableTaskID,
		"agent_id": "canary-agent",
		"summary":  "canary smoke task completed",
	}))
	if completed["status"] != "completed" {
		t.Fatalf("complete status = %v, want completed", completed["status"])
	}
	assertTaskRow(t, db, claimableTaskID, taskRowWant{
		Status:       "completed",
		Priority:     "low",
		ReleaseID:    releaseID,
		ClaimedBy:    "",
		CompletedSet: true,
	})
	assertDBInt(t, db, "complete work log count", 1,
		`SELECT COUNT(*) FROM work_logs WHERE task_id = ? AND event_type = 'complete'`, claimableTaskID)
	assertDBInt(t, db, "task completed transition count", 1,
		`SELECT COUNT(*) FROM task_status_log WHERE task_id = ? AND to_status = 'completed'`, claimableTaskID)
}

// assertUninitializedFirstSessionRefuses pins the first-use refusal: HOME is
// a project only after weft init, and the refusal names that fix.
func assertUninitializedFirstSessionRefuses(t *testing.T, home, runtimeDir string) {
	t.Helper()
	s := startFreshInstallMCP(t, home, io.Discard, runtimeDir)
	result := e2eutil.ParseToolResult(t, s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "canary-project",
	}))
	if !result.IsError || len(result.Content) == 0 {
		t.Fatalf("uninitialized first session created a project: %+v", result)
	}
	if text := result.Content[0].Text; !strings.Contains(text, `"NO_PROJECT_STORE"`) || !strings.Contains(text, "weft init") {
		t.Fatalf("uninitialized first session refusal = %s, want NO_PROJECT_STORE naming weft init", text)
	}
	if _, err := os.Stat(filepath.Join(home, ".weft", "sdlc.db")); !os.IsNotExist(err) {
		t.Fatalf("refused first session left a store: %v", err)
	}
}

// runFreshInstallInit runs the real weft init in HOME, the fix the refusal names.
func runFreshInstallInit(t *testing.T, home, runtimeDir string) {
	t.Helper()
	cmd := exec.Command(e2eutil.HeadBinary(t, "runFreshInstallInit"), "init")
	cmd.Dir = home
	cmd.Env = freshInstallEnv(home, runtimeDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("weft init in HOME: %v\n%s", err, out)
	}
}

func startFreshInstallMCP(t *testing.T, home string, stderr io.Writer, runtimeDir string) *e2eutil.MCPSession {
	t.Helper()

	cmd := exec.Command(e2eutil.HeadBinary(t, "startFreshInstallMCP"), "mcp")
	cmd.Dir = home
	cmd.Env = freshInstallEnv(home, runtimeDir)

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

func freshInstallEnv(home, runtimeDir string) []string {
	envMap := make(map[string]string)
	for _, e := range os.Environ() {
		k, v, _ := strings.Cut(e, "=")
		envMap[k] = v
	}
	for _, key := range []string{
		"WEFT_DB",
		"WEFT_API_URL",
		"WEFT_API_TOKEN",
		"WEFT_AUTH_TOKEN",
		"WEFT_MODE",
		"WEFT_RUNTIME_DIR",
		"WEFT_ADHOC_AUTHORITY_ROOT",
	} {
		delete(envMap, key)
	}
	if runtimeDir != "" {
		envMap["WEFT_RUNTIME_DIR"] = runtimeDir
	}
	envMap["HOME"] = home
	if runtime.GOOS == "windows" {
		envMap["USERPROFILE"] = home
		envMap["HOMEDRIVE"] = filepath.VolumeName(home)
		envMap["HOMEPATH"] = strings.TrimPrefix(home, filepath.VolumeName(home))
	}
	envMap["WEFT_NO_KEYCHAIN"] = "1"

	result := make([]string, 0, len(envMap))
	for k, v := range envMap {
		result = append(result, k+"="+v)
	}
	return result
}

func envLookup(env []string, key string) (string, bool) {
	for _, e := range env {
		k, v, _ := strings.Cut(e, "=")
		if k == key {
			return v, true
		}
	}
	return "", false
}

// openCanaryDB opens the canary's .weft/sdlc.db for assertion reads. A live
// `weft mcp` process (startFreshInstallMCP) is the writer of every row these
// assertions observe, so the opener must carry the weft-local store's contract:
// one pinned connection plus PRAGMA busy_timeout=5000. Delegating to
// openCapstoneDB keeps that contract in one place; reverting this to a bare
// sql.Open reintroduces the SQLITE_BUSY flake (guarded by
// TestOpenCanaryDBCarriesStoreContract).
func openCanaryDB(t *testing.T, dbPath string) *sql.DB {
	t.Helper()
	return e2eutil.OpenCapstoneDB(t, dbPath)
}

// TestOpenCanaryDBCarriesStoreContract is the durable guard on openCanaryDB's
// delegation. It inspects the handle instead of re-running a lock race: the
// SQLITE_BUSY behaviour itself is covered by TestOpenCapstoneDBWaitsForWALLock,
// which openCanaryDB now delegates to. A bare sql.Open reports busy_timeout=0
// here and leaves the pool unpinned, so it fails both checks.
func TestOpenCanaryDBCarriesStoreContract(t *testing.T) {
	db := openCanaryDB(t, filepath.Join(t.TempDir(), "sdlc.db"))

	var timeout int
	if err := db.QueryRow("PRAGMA busy_timeout").Scan(&timeout); err != nil {
		t.Fatalf("reading busy_timeout: %v", err)
	}
	if timeout != 5000 {
		t.Fatalf("busy_timeout = %d, want 5000", timeout)
	}
	if got := db.Stats().MaxOpenConnections; got != 1 {
		t.Fatalf("MaxOpenConnections = %d, want 1", got)
	}
}

func assertCanaryTools(t *testing.T, s *e2eutil.MCPSession, names ...string) {
	t.Helper()

	seen := map[string]bool{}
	for _, tool := range e2eutil.ListMCPTools(t, s) {
		seen[tool.Name] = true
	}
	for _, name := range names {
		if !seen[name] {
			t.Fatalf("tools/list missing %q; seen=%v", name, seen)
		}
	}
}

func assertAuthLoggedOut(t *testing.T, s *e2eutil.MCPSession) {
	t.Helper()

	status := e2eutil.MustToolJSONMap(t, s.CallTool("auth", map[string]any{"action": "status"}))
	if status["logged_in"] != false {
		t.Fatalf("fresh session logged_in = %v, want false", status["logged_in"])
	}
}

type taskRowWant struct {
	Status       string
	Priority     string
	ReleaseID    string
	ClaimedBy    string
	CompletedSet bool
}

func assertTaskRow(t *testing.T, db *sql.DB, taskID string, want taskRowWant) {
	t.Helper()

	var status, priority, releaseID, claimedBy string
	var completedAt sql.NullString
	err := db.QueryRow(
		`SELECT status, priority, COALESCE(release_id, ''), claimed_by, completed_at FROM tasks WHERE id = ?`,
		taskID,
	).Scan(&status, &priority, &releaseID, &claimedBy, &completedAt)
	if err != nil {
		t.Fatalf("query task %s: %v", taskID, err)
	}
	if status != want.Status {
		t.Fatalf("task %s status = %q, want %q", taskID, status, want.Status)
	}
	if priority != want.Priority {
		t.Fatalf("task %s priority = %q, want %q", taskID, priority, want.Priority)
	}
	if releaseID != want.ReleaseID {
		t.Fatalf("task %s release_id = %q, want %q", taskID, releaseID, want.ReleaseID)
	}
	if claimedBy != want.ClaimedBy {
		t.Fatalf("task %s claimed_by = %q, want %q", taskID, claimedBy, want.ClaimedBy)
	}
	if completedAt.Valid != want.CompletedSet {
		t.Fatalf("task %s completed_at set = %v, want %v", taskID, completedAt.Valid, want.CompletedSet)
	}
}

func assertDBString(t *testing.T, db *sql.DB, label, want, query string, args ...any) {
	t.Helper()

	var got string
	if err := db.QueryRow(query, args...).Scan(&got); err != nil {
		t.Fatalf("%s query failed: %v", label, err)
	}
	if got != want {
		t.Fatalf("%s = %q, want %q", label, got, want)
	}
}

func assertDBInt(t *testing.T, db *sql.DB, label string, want int, query string, args ...any) {
	t.Helper()

	var got int
	if err := db.QueryRow(query, args...).Scan(&got); err != nil {
		t.Fatalf("%s query failed: %v", label, err)
	}
	if got != want {
		t.Fatalf("%s = %d, want %d", label, got, want)
	}
}
