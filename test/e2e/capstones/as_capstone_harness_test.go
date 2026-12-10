//go:build unix

package capstones

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// asFixture is the AS capstone's isolated project: its own .weft (created by
// e2eutil.NewCLIFixture's `init`), its own sdlc.db, the SELECTED binary, and a private
// PATH carrying the capstone's own fake `codex` and the desktop-notifier shims.
//
// Every subprocess (CLI, `weft mcp`, `weft worker start`, `weft scheduler
// start`) must run through THIS fixture so all of them use the one selected
// binary and the one store. The fixture passes that host to each CLI, MCP,
// scheduler and worker launch.
type asFixture struct {
	cli       e2eutil.CLIFixture // isolation, env, --db, root (init already ran)
	binary    string
	execLog   string // fake codex appends "start|end|prompt ..." lines here
	notifyLog string // notifier shim argv log
	release   string // when present, the fake codex stops blocking
	mcp       *e2eutil.MCPSession
	db        *sql.DB

	// workerPID is the `weft worker start` process started by startWorker.
	// stopWorkerGracefully signals THIS pid only (never the process GROUP) so the
	// worker can drain and deregister before the group teardown reaps the plugin
	// child; stopWorker signals the whole group.
	workerPID int

	// workerStop stops the `weft worker start` process started by startWorker,
	// so a test can end the worker mid-test (e.g. before starting a scheduler).
	// asStartWorker also registers its own t.Cleanup (group teardown), so this is
	// a deliberate early stop, not the only one.
	workerStop func()
}

func newASFixture(t *testing.T, binary string) *asFixture {
	t.Helper()
	base := e2eutil.NewCLIFixture(t, binary)
	f := &asFixture{
		cli:       base,
		binary:    binary,
		execLog:   filepath.Join(base.Root, "as-exec.log"),
		notifyLog: filepath.Join(base.Root, "as-notify.log"),
		release:   filepath.Join(base.Root, "as-release"),
	}
	binDir := filepath.Join(base.Root, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	e2eutil.WriteDaemonConfig(t, base.Root, e2eutil.WithFixtureExecutorEnv(t, e2eutil.WorkerConfigYAML(), "AS_ENGINE_EXEC_LOG", "AS_ENGINE_RELEASE", "AS_ENGINE_ROOT", "AS_ENGINE_VERIFICATION_WORKFLOW"))
	asWriteFakeCodex(t, filepath.Join(binDir, "codex"))
	for _, name := range []string{"osascript", "notify-send"} {
		e2eutil.WriteNotifyShim(t, filepath.Join(binDir, name), f.notifyLog)
	}
	// The capstone's bin dir is FIRST on PATH so `codex` resolves here and never
	// to the real engine. The notifier shims stop the real desktop notifier.
	pathEnv := binDir + string(os.PathListSeparator) + os.Getenv("PATH")
	f.cli.Env = e2eutil.SetEnv(f.cli.Env, "PATH", pathEnv)
	f.cli.Env = e2eutil.SetEnv(f.cli.Env, "AS_ENGINE_EXEC_LOG", f.execLog)
	f.cli.Env = e2eutil.SetEnv(f.cli.Env, "AS_ENGINE_RELEASE", f.release)
	// Second line of defence: the fake codex stops blocking if the fixture root
	// disappears, so an engine the teardown failed to reap cannot spin forever.
	f.cli.Env = e2eutil.SetEnv(f.cli.Env, "AS_ENGINE_ROOT", base.Root)
	f.db = e2eutil.OpenCapstoneDB(t, f.cli.DB)
	return f
}

// asWriteFakeCodex writes the capstone's own fake engine. It is NOT
// e2eutil.WriteFakeCodex: it must (1) log start/end, (2) record whether the
// prompt carried the DESIGN-stage marker, and (3) block on a release file when
// AS_ENGINE_RELEASE is set, so a test controls exactly when the run finishes
// instead of guessing with sleeps.
func asWriteFakeCodex(t *testing.T, path string) {
	t.Helper()
	script := `#!/bin/sh
set -eu
input=$(cat)
task_id=$(printf '%s' "$input" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p' | head -n 1)
if [ -z "$task_id" ]; then
  task_id=unknown
fi
if [ -n "${AS_ENGINE_EXEC_LOG:-}" ]; then
  printf 'start %s\n' "$task_id" >> "$AS_ENGINE_EXEC_LOG"
  if printf '%s' "$input" | grep -q 'DESIGN stage'; then
    printf 'prompt %s design\n' "$task_id" >> "$AS_ENGINE_EXEC_LOG"
  else
    printf 'prompt %s implement\n' "$task_id" >> "$AS_ENGINE_EXEC_LOG"
  fi
fi
if [ -n "${AS_ENGINE_RELEASE:-}" ]; then
  # The release file's ABSENCE is the normal blocking state, so the escape hatch
  # is the fixture root itself: if it is gone (t.TempDir's RemoveAll ran, e.g.
  # because the worker's teardown missed this grandchild), stop blocking instead
  # of spinning forever. AS_ENGINE_ROOT is the fixture root directory.
  while [ ! -f "$AS_ENGINE_RELEASE" ]; do
    if [ -n "${AS_ENGINE_ROOT:-}" ] && [ ! -d "$AS_ENGINE_ROOT" ]; then
      echo "fixture root gone; abandoning blocked run" >&2
      exit 3
    fi
    sleep 0.05
  done
fi
if printf '%s' "$input" | grep -q 'LOCAL_WORKER_FAIL'; then
  if [ -n "${AS_ENGINE_EXEC_LOG:-}" ]; then
    printf 'end %s fail\n' "$task_id" >> "$AS_ENGINE_EXEC_LOG"
  fi
  echo "simulated failure for $task_id" >&2
  exit 7
fi
if [ -n "${AS_ENGINE_VERIFICATION_WORKFLOW:-}" ]; then
  mkdir -p .weft
  cp "$AS_ENGINE_VERIFICATION_WORKFLOW" .weft/process.yaml
fi
thread="fake-thread-$task_id"
message="simulated success for $task_id"
` + e2eutil.NativeCodexStream("message", "thread") + `
if [ -n "${AS_ENGINE_EXEC_LOG:-}" ]; then
  printf 'end %s success\n' "$task_id" >> "$AS_ENGINE_EXEC_LOG"
fi
`
	executortest.WriteFakeEngine(t, path, script)
}

// startMCP starts (once) the MCP session for this fixture using the SELECTED
// binary and the fixture's own root/.weft store.
func (f *asFixture) startMCP(t *testing.T) *e2eutil.MCPSession {
	t.Helper()
	if f.mcp == nil {
		f.mcp = e2eutil.StartMCPWithBinary(t, f.binary, f.cli.DB, f.cli.Root, f.cli.Env...)
	}
	return f.mcp
}

// restartMCP stops the current MCP session (closing its stdin and waiting,
// bounded, for exit) and starts a fresh one, so the superseded `weft mcp` does
// not keep holding the store for the rest of the test.
func (f *asFixture) restartMCP(t *testing.T) *e2eutil.MCPSession {
	t.Helper()
	if old := f.mcp; old != nil {
		f.mcp = nil
		_ = old.Stdin.Close()
		exited := make(chan struct{})
		go func() { _ = old.Cmd.Wait(); close(exited) }()
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			_ = old.Cmd.Process.Kill()
			<-exited
		}
	}
	return f.startMCP(t)
}

// enqueue calls the daemon tool's enqueue action and returns the parsed tool
// result. A JSON-RPC-level error is an instrument failure; a refused enqueue
// comes back as IsError=true with the refusal text in Content[0].Text, which
// the caller asserts on.
func (f *asFixture) enqueue(t *testing.T, args map[string]any) e2eutil.ToolResult {
	t.Helper()
	a := map[string]any{"action": "enqueue", "executor": "codex"}
	for k, v := range args {
		a[k] = v
	}
	resp := f.startMCP(t).TryCallTool("daemon", a)
	if resp.Error != nil {
		t.Fatalf("daemon enqueue JSON-RPC error: %s", string(resp.Error))
	}
	return e2eutil.ParseToolResult(t, resp.Result)
}

// queueCount counts task_queue rows for a task. Read-only, through the shared
// opener that carries the pinned connection + busy_timeout contract.
func (f *asFixture) queueCount(t *testing.T, taskID string) int {
	t.Helper()
	var n int
	if err := f.db.QueryRow(`SELECT count(*) FROM task_queue WHERE task_id=?`, taskID).Scan(&n); err != nil {
		t.Fatalf("task_queue count: %v", err)
	}
	return n
}

// queueProcessNames returns the workflow.process_name of every queued row for
// the task, decoded from the task_spec envelope.
func (f *asFixture) queueProcessNames(t *testing.T, taskID string) []string {
	t.Helper()
	rows, err := f.db.Query(`SELECT task_spec FROM task_queue WHERE task_id=?`, taskID)
	if err != nil {
		t.Fatalf("task_queue rows: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var spec []byte
		if err := rows.Scan(&spec); err != nil {
			t.Fatal(err)
		}
		var envelope struct {
			Workflow struct {
				ProcessName string `json:"process_name"`
				StartState  string `json:"start_state"`
			} `json:"workflow"`
		}
		if err := json.Unmarshal(spec, &envelope); err != nil {
			t.Fatalf("task_spec envelope: %v raw=%s", err, spec)
		}
		out = append(out, envelope.Workflow.ProcessName)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// taskStatus reads the task's status directly (read-only) so an assertion about
// an unchanged status cannot be satisfied by a cache.
func (f *asFixture) taskStatus(t *testing.T, taskID string) string {
	t.Helper()
	var status string
	if err := f.db.QueryRow(`SELECT status FROM tasks WHERE id=?`, taskID).Scan(&status); err != nil {
		t.Fatalf("task status: %v", err)
	}
	return status
}

// lateStatusTask creates a project + task and drives it to a late status via
// the CLI only (the plan's measured path: claim -> in_progress -> <late>).
func (f *asFixture) lateStatusTask(t *testing.T, late string) (projectID, taskID string) {
	t.Helper()
	projectID = f.cli.Project(t)
	taskID = f.cli.Task(t, projectID, "as late-status "+late)
	f.cli.Run(t, "tasks", "claim", "--task-id", taskID, "--agent-id", "as-fixture")
	f.cli.Run(t, "tasks", "update", "--task-id", taskID, "--update-fields", `{"status":"in_progress"}`)
	f.cli.Run(t, "tasks", "update", "--task-id", taskID, "--update-fields", `{"status":"`+late+`"}`)
	if got := f.taskStatus(t, taskID); got != late {
		t.Fatalf("instrument: task status=%q want=%q", got, late)
	}
	return projectID, taskID
}

// releaseEngine lets a blocked fake codex finish.
func (f *asFixture) releaseEngine(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(f.release, []byte("go\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// reBlockEngines re-arms the fake codex's block for every LATER engine start by
// removing the release file. The escalating run consumed the release (that is
// how it walked to escalated), so deleting it restores the initial blocking
// state: any engine started after this point blocks until releaseEngine is
// called again. It is the honest way to hold a redispatched run in flight — no
// sleep is used to guess when the engine is running.
func (f *asFixture) reBlockEngines(t *testing.T) {
	t.Helper()
	if err := os.Remove(f.release); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func asNonEmptyLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// execLines returns the fake codex's log lines (empty when the file is absent).
func (f *asFixture) execLines(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(f.execLog)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	return asNonEmptyLines(string(data))
}

// waitExecLines polls for at least want lines instead of sleeping.
func (f *asFixture) waitExecLines(t *testing.T, want int, timeout time.Duration) []string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var lines []string
	for time.Now().Before(deadline) {
		lines = f.execLines(t)
		if len(lines) >= want {
			return lines
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d exec log lines; got %v", want, lines)
	return nil
}
