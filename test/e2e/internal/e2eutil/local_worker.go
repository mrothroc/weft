package e2eutil

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	_ "modernc.org/sqlite"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/internal/testutil/processfixture"

	"wefthq.dev/weft/internal/executor/executortest"
)

const WorkerTerminalTimeout = 45 * time.Second

// workerBootTimeout bounds the wait for a worker's runtime-registry entry.
const workerBootTimeout = 10 * time.Second

// stderrCapture is the stderr sink the local-worker helper captures its child's
// diagnostics into. os/exec's copier goroutine writes it while the boot wait may
// read a snapshot at any moment, so an implementation MUST synchronize Write and
// String. newWorkerStderr returns the synchronized sink below; the boot-wait test
// exists to keep that requirement visible.
type stderrCapture interface {
	io.Writer
	fmt.Stringer
}

// syncStderrBuffer is a mutex-guarded sink: Write (the os/exec copier
// goroutine) and String (a boot-wait snapshot) both hold mu, so the timeout path
// can read the child's stderr while the child is still running and writing
// without racing it.
type syncStderrBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncStderrBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncStderrBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// newWorkerStderr returns the stderr sink StartWorker hands to the child and
// the boot wait. Tests obtain the sink through this constructor so a change to
// the implementation is exercised on the production path, not only in a test.
func newWorkerStderr() stderrCapture {
	return &syncStderrBuffer{}
}

// reapInBackground waits for cmd (already started) on its own goroutine. exited
// is CLOSED when Wait returns, so the boot wait and the caller's cleanup can both
// observe the exit; a one-value channel would be drained by whichever read first
// and leave the other blocked forever. waitErr is safe to call after <-exited.
func reapInBackground(cmd *exec.Cmd) (exited <-chan struct{}, waitErr func() error) {
	done := make(chan struct{})
	var err error
	go func() {
		err = cmd.Wait()
		close(done)
	}()
	return done, func() error { <-done; return err }
}

// waitForWorkerBoot blocks until a runtime-registry entry appears under
// <root>/.weft/runtime/workers, the worker's boot signal, or the wait expires.
// On success it returns an empty diagnostic; on failure it returns a snapshot of
// the child's stderr taken at that moment plus the error, leaving reporting to
// the caller. It needs no built weft binary: the running child's wait channel and
// stderr sink are supplied by the caller.
func waitForWorkerBoot(workersDir string, exited <-chan struct{}, waitErr func() error, stderr stderrCapture, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if entries, err := os.ReadDir(workersDir); err == nil {
			for _, ent := range entries {
				if strings.HasSuffix(ent.Name(), ".json") {
					return "", nil
				}
			}
		}
		select {
		case <-exited:
			return stderr.String(), fmt.Errorf("worker exited before startup: %w", waitErr())
		default:
		}
		time.Sleep(25 * time.Millisecond)
	}
	return stderr.String(), errors.New("timed out waiting for worker runtime registry entry")
}

type LocalWorkerEnv struct {
	Root       string
	Home       string
	DBPath     string
	MCP        *MCPSession
	DB         *sql.DB
	PathEnv    string
	ExecLog    string
	SleepValue string
}

func NewLocalWorkerEnv(t *testing.T, sleep time.Duration) *LocalWorkerEnv {
	t.Helper()

	return NewLocalWorkerEnvWithDaemonConfig(t, sleep, WorkerConfigYAML())
}

// newLocalWorkerEnvWithDaemonConfig is newLocalWorkerEnv with the pre-boot
// daemon.yaml content supplied by the caller. The config is written BEFORE the
// MCP session starts, which is exactly what makes a boot-time read observable
// (a stale boot gate cannot be distinguished from a correct per-event read if
// the file changes after the session is already up).
func NewLocalWorkerEnvWithDaemonConfig(t *testing.T, sleep time.Duration, daemonYAML string, extraEnv ...string) *LocalWorkerEnv {
	t.Helper()
	return NewLocalWorkerEnvWithBinary(t, selectedBinary(), sleep, daemonYAML, extraEnv...)
}

// NewLocalWorkerEnvWithBinary boots the fixture's MCP session with the caller's host.
func NewLocalWorkerEnvWithBinary(t *testing.T, binary string, sleep time.Duration, daemonYAML string, extraEnv ...string) *LocalWorkerEnv {
	t.Helper()
	return newLocalWorkerEnvWithDaemonConfig(t, binary, sleep, daemonYAML, nil, extraEnv...)
}

func newLocalWorkerEnvWithDaemonConfig(t *testing.T, binary string, sleep time.Duration, daemonYAML string, prepareBin func(string), extraEnv ...string) *LocalWorkerEnv {
	t.Helper()
	if !filepath.IsAbs(binary) {
		t.Fatalf("local worker fixture requires an absolute binary path, got %q", binary)
	}

	root := t.TempDir()
	home := t.TempDir()
	// The daemon worker spawns the weft-local plugin with only WEFT_PROJECT_ROOT
	// (no WEFT_DB), so the plugin resolves its store via resolveDBPath's default:
	// <root>/.weft/sdlc.db. The MCP enqueue side must open that same file, so this
	// dbPath must match the plugin default or the worker reads an empty DB and the
	// enqueued task stays pending (split-brain).
	dbPath := filepath.Join(root, ".weft", "sdlc.db")
	// Registered before the later worker-stop cleanup, so LIFO runs the stop
	// first and the worker no longer holds a retained workspace when it is
	// removed.
	RemoveRetainedWorkspaces(t, dbPath)
	execLog := filepath.Join(root, "exec.log")
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0o755); err != nil {
		t.Fatalf("mkdir .weft: %v", err)
	}
	MarkProjectInitialized(t, root)

	WriteDaemonConfig(t, root, WorkerFixtureEnvConfig(t, daemonYAML))
	WriteFakeCodex(t, filepath.Join(binDir, "codex"))
	for _, name := range []string{"osascript", "notify-send"} {
		WriteNotifyShim(t, filepath.Join(binDir, name), filepath.Join(root, "notifier-shim.log"))
	}

	// Complete the fixture executables before MCP can initialize any profiles.
	if prepareBin != nil {
		prepareBin(binDir)
	}

	pathEnv := binDir + string(os.PathListSeparator) + os.Getenv("PATH")
	sleepValue := fmt.Sprintf("%.3f", sleep.Seconds())

	bootEnv := append([]string{"PATH=" + pathEnv, "E2E_ENGINE_EXEC_LOG=" + execLog, "E2E_ENGINE_SLEEP_SECS=" + sleepValue}, extraEnv...)
	mcp := StartMCPWithBinary(t, binary, dbPath, root, BuildTestEnv(home, dbPath, bootEnv...)...)

	// A live `weft mcp` (started just above) and, later, `weft worker` both hold
	// this sdlc.db, so read through the shared opener to carry the weft-local
	// store's pinned-connection + busy_timeout=5000 contract instead of racing
	// the worker's write transaction with a bare sql.Open.
	db := OpenCapstoneDB(t, dbPath)

	return &LocalWorkerEnv{
		Root:       root,
		Home:       home,
		DBPath:     dbPath,
		MCP:        mcp,
		DB:         db,
		PathEnv:    pathEnv,
		ExecLog:    execLog,
		SleepValue: sleepValue,
	}
}

// WriteSingleStageWorkflow gives a worker fixture one executable stage and no gates.
func (e *LocalWorkerEnv) WriteSingleStageWorkflow(t *testing.T) {
	t.Helper()
	WorkerConcurrencyWrite(t, filepath.Join(e.Root, ".weft", "process.yaml"), []byte(processfixture.SingleStageProcessYAML), 0600)
}

func (e *LocalWorkerEnv) StartWorker(t *testing.T) {
	t.Helper()

	binary := HeadBinary(t, "LocalWorkerEnv.StartWorker")
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, binary, "worker", "start", "--silent", "--quiet")
	cmd.Dir = e.Root
	cmd.Env = BuildTestEnv(e.Home, e.DBPath,
		"PATH="+e.PathEnv,
		"E2E_ENGINE_EXEC_LOG="+e.ExecLog,
		"E2E_ENGINE_SLEEP_SECS="+e.SleepValue,
	)

	stderr := newWorkerStderr()
	cmd.Stdout = &bytes.Buffer{}
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start worker: %v", err)
	}

	exited, waitErr := reapInBackground(cmd)

	t.Cleanup(func() {
		cancel()
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-exited
		}
	})

	// `weft worker start` publishes a runtime-registry entry under
	// $HOME/.weft/runtime/workers (HOME is e.Home) once the worker has
	// finished setup and is about to run. Its appearance is the boot signal (the
	// legacy .weft/worker.pid file was retired in favour of this per-worker
	// registry).
	diag, err := waitForWorkerBoot(WorkerRuntime(t, e.Home, cmd.Env).Workers(), exited, waitErr, stderr, workerBootTimeout)
	if err != nil {
		t.Fatalf("%v\nstderr:\n%s", err, diag)
	}
}

func (e *LocalWorkerEnv) CreateProject(t *testing.T, name string) string {
	t.Helper()
	raw := e.MCP.CallTool("projects", map[string]any{
		"action": "create",
		"name":   name,
	})
	project := ToolObject(t, raw)
	return StringField(t, project, "id")
}

func (e *LocalWorkerEnv) CreateTask(t *testing.T, projectID, title, description string) string {
	t.Helper()
	raw := e.MCP.CallTool("tasks", map[string]any{
		"action":      "create",
		"project_id":  projectID,
		"name":        title,
		"description": description,
	})
	task := ToolObject(t, raw)
	return StringField(t, task, "id")
}

func (e *LocalWorkerEnv) EnqueueTask(t *testing.T, taskID, executor string) {
	t.Helper()
	e.EnqueueTaskModel(t, taskID, executor, "")
}

// EnqueueTaskModel enqueues with an explicit model; an empty model is omitted.
// A stock-workflow codex dispatch needs one (ADR 0022 section 4).
func (e *LocalWorkerEnv) EnqueueTaskModel(t *testing.T, taskID, executor, model string) {
	t.Helper()
	args := map[string]any{
		"action":   "enqueue",
		"task_id":  taskID,
		"executor": executor,
	}
	if model != "" {
		args["model"] = model
	}
	raw := e.MCP.CallTool("daemon", args)
	result := ToolObject(t, raw)
	if result["status"] != "enqueued" {
		t.Fatalf("enqueue status = %v, want enqueued", result["status"])
	}
}

func (e *LocalWorkerEnv) WaitForQueueStatus(t *testing.T, taskID, want string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		status, ok := e.QueueStatus(t, taskID)
		if ok && status == want {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	status, _ := e.QueueStatus(t, taskID)
	t.Fatalf("queue status for %s = %q, want %q", taskID, status, want)
}

// waitForQueueStatusIn blocks until the queue row for taskID reaches any of the
// acceptable statuses, or fails the test on timeout. Use this instead of
// waitForQueueStatus when the target is a transient state (e.g. "leased") that
// the worker may pass through faster than the poll interval: include the
// transient state and every sticky state reachable from it, so a fast
// transition cannot slip between polls and produce a spurious failure.
func (e *LocalWorkerEnv) WaitForQueueStatusIn(t *testing.T, taskID string, timeout time.Duration, acceptable ...string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		status, ok := e.QueueStatus(t, taskID)
		if ok {
			for _, want := range acceptable {
				if status == want {
					return
				}
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	status, _ := e.QueueStatus(t, taskID)
	t.Fatalf("queue status for %s = %q, want one of %v", taskID, status, acceptable)
}

func (e *LocalWorkerEnv) QueueStatus(t *testing.T, taskID string) (string, bool) {
	t.Helper()
	var status string
	err := e.DB.QueryRow(`SELECT status FROM task_queue WHERE task_id = ?`, taskID).Scan(&status)
	if err == sql.ErrNoRows {
		return "", false
	}
	if err != nil {
		t.Fatalf("query queue status: %v", err)
	}
	return status, true
}

type DBTask struct {
	Status    string
	ClaimedBy string
}

func (e *LocalWorkerEnv) WaitForTask(t *testing.T, taskID string, pred func(DBTask) bool, timeout time.Duration) DBTask {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last DBTask
	for time.Now().Before(deadline) {
		task := e.GetTask(t, taskID)
		last = task
		if pred(task) {
			return task
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("task %s did not reach desired state; last status=%q claimed_by=%q", taskID, last.Status, last.ClaimedBy)
	return DBTask{}
}

func (e *LocalWorkerEnv) GetTask(t *testing.T, taskID string) DBTask {
	t.Helper()
	var task DBTask
	if err := e.DB.QueryRow(`SELECT status, claimed_by FROM tasks WHERE id = ?`, taskID).Scan(&task.Status, &task.ClaimedBy); err != nil {
		t.Fatalf("query task: %v", err)
	}
	return task
}

func (e *LocalWorkerEnv) WaitForExecLogLines(t *testing.T, want int, timeout time.Duration) []string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(e.ExecLog)
		if err == nil {
			lines := NonEmptyLines(string(data))
			if len(lines) >= want {
				return lines
			}
		} else if !os.IsNotExist(err) {
			t.Fatalf("read exec log: %v", err)
		}
		time.Sleep(25 * time.Millisecond)
	}
	data, _ := os.ReadFile(e.ExecLog)
	t.Fatalf("timed out waiting for %d exec log lines; got:\n%s", want, string(data))
	return nil
}

func NonEmptyLines(s string) []string {
	raw := strings.Split(strings.TrimSpace(s), "\n")
	var lines []string
	for _, line := range raw {
		line = strings.TrimSpace(line)
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// workerConfigYAML is the base daemon.yaml every local-worker harness boots
// with (executors + worker keys, no notifications). Callers that need extra
// pre-boot config build on this instead of re-typing it, so a change here
// reaches every harness.
func WorkerConfigYAML() string {
	return `executors:
  - name: codex
    adapter: codex
    max_concurrent: 1
    env_allowlist: [PATH, TMPDIR, LANG, LC_ALL, TERM, E2E_ENGINE_EXEC_LOG, E2E_ENGINE_SLEEP_SECS, E2E_ENGINE_BARRIER, E2E_ENGINE_WORKTREE_MARKER]
worker:
  poll_interval: 50ms
  backoff_max: 100ms
`
}

func WriteWorkerConfig(t *testing.T, root string) {
	t.Helper()
	WriteDaemonConfig(t, root, WorkerConfigYAML())
}

// writeDaemonConfig writes root/.weft/daemon.yaml verbatim.
func WriteDaemonConfig(t *testing.T, root, cfg string) {
	t.Helper()
	path := filepath.Join(root, ".weft", "daemon.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o644); err != nil {
		t.Fatalf("write daemon.yaml: %v", err)
	}
}

func WriteFakeCodex(t *testing.T, path string) {
	t.Helper()
	script := `#!/bin/sh
set -eu
input=$(cat)
task_id=$(printf '%s' "$input" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p' | head -n 1)
if [ -z "$task_id" ]; then
  task_id=unknown
fi
if [ -n "${E2E_ENGINE_EXEC_LOG:-}" ]; then
  printf 'start %s\n' "$task_id" >> "$E2E_ENGINE_EXEC_LOG"
fi
sleep "${E2E_ENGINE_SLEEP_SECS:-0}"
if printf '%s' "$input" | grep -q 'LOCAL_WORKER_FAIL'; then
  if [ -n "${E2E_ENGINE_EXEC_LOG:-}" ]; then
    printf 'end %s fail\n' "$task_id" >> "$E2E_ENGINE_EXEC_LOG"
  fi
  echo "simulated failure for $task_id" >&2
  exit 7
fi
thread="fake-thread-$task_id"
message="simulated success for $task_id"
` + NativeCodexStream("message", "thread") + `
if [ -n "${E2E_ENGINE_EXEC_LOG:-}" ]; then
  printf 'end %s success\n' "$task_id" >> "$E2E_ENGINE_EXEC_LOG"
fi
`
	executortest.WriteFakeEngine(t, path, script)
}

// GatePolicyWorkflowWithVerification adds a check after the waived review.
// The verification gate loads verification.commands from the execution root's
// tier-1 workflow file, so the fake must seed that file alongside the output.
func GatePolicyWorkflowWithVerification(t *testing.T, root, workflow string) string {
	t.Helper()
	workflow += ` - transition: {from: working, to: checked}
   gate: verification
gates:
  llm_review: {}
  verification: {}
verification:
  commands: [[/bin/test, -s, policy-output.txt]]
`
	script := `#!/bin/sh
set -eu
cat >/dev/null
mkdir -p .weft
cat > .weft/process.yaml <<'FIXTURE_WORKFLOW'
` + workflow + `FIXTURE_WORKFLOW
printf 'fixture output\n' > policy-output.txt
thread=gate-policy-fixture
message=done
` + NativeCodexStream("message", "thread") + "\n"
	executortest.WriteFakeEngine(t, filepath.Join(root, "bin", "codex"), script)
	return workflow
}
