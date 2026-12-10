//go:build unix

package trust

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// This child package owns its measured workload; it must not grow runtime's budget.
func TestMain(m *testing.M) { e2eutil.RunTests(m) }

const baseWorkflow = `process: {name: trust-fixture}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: in_progress}
 - {name: delivered, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [delivered]}
 - {from: delivered, to: [in_progress]}
 - {from: in_progress, to: [delivered]}
`
const fixtureEngine = `#!/bin/sh
set -eu
cat > '@OBS@/input'
pwd > '@OBS@/cwd'
git rev-parse --show-toplevel > '@OBS@/top'
git symbolic-ref HEAD > '@OBS@/branch'
git rev-parse HEAD > '@OBS@/base'
git rev-parse --path-format=absolute --git-common-dir > '@OBS@/common'
test "$(cat answer.txt)" = base
printf 'delivered\n' > answer.txt
git add answer.txt
git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false commit -qm 'fixture result'
git rev-parse HEAD > '@OBS@/head'
case '@FAULT@' in
 branch_missing) git update-ref -d "$(cat '@OBS@/branch')" ;;
 head_unreachable)
  ref="$(cat '@OBS@/common')/$(cat '@OBS@/branch')"
  printf '1111111111111111111111111111111111111111\n' > "$ref" ;;
esac
touch '@OBS@/engine-finished'
echo 'fixture success'
`

type trustFixture struct {
	t                                                 *testing.T
	env                                               *e2eutil.LocalWorkerEnv
	childEnv                                          []string
	observation, runtime, realGit, project, task, log string
	stop                                              func()
}

func newFixture(t *testing.T, override bool, workflow, fault string) *trustFixture {
	t.Helper()
	homeExtras := []string{"WEFT_LOG_LEVEL=INFO", "WEFT_WORKER_CREDENTIAL=", "GIT_CONFIG_NOSYSTEM=1"}
	env := e2eutil.NewLocalWorkerEnvWithDaemonConfig(t, 0, e2eutil.WorkerConfigYAML(), homeExtras...)
	f := &trustFixture{t: t, env: env, observation: t.TempDir()}
	var err error
	f.realGit, err = exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	overrideRoot := ""
	if override {
		overrideRoot = t.TempDir()
		if err := os.Chmod(overrideRoot, 0700); err != nil {
			t.Fatal(err)
		}
	}
	layout, err := runtimepath.Resolve(overrideRoot, env.Home)
	if err != nil {
		t.Fatal(err)
	}
	f.runtime = layout.Root
	writeFixture(t, filepath.Join(env.Root, ".gitignore"), "/bin/\n/exec.log\n/worker-stderr.log\n/.weft/*\n!/.weft/process.yaml\n", 0600)
	writeFixture(t, filepath.Join(env.Root, "answer.txt"), "base\n", 0600)
	writeFixture(t, filepath.Join(env.Root, ".weft", "process.yaml"), workflow, 0600)
	f.git("init", "-q")
	f.git("add", ".gitignore", "answer.txt", ".weft/process.yaml")
	f.git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "fixture base")
	script := strings.ReplaceAll(strings.ReplaceAll(fixtureEngine, "@OBS@", f.observation), "@FAULT@", fault)
	if err := os.MkdirAll(filepath.Join(env.Root, "bin"), 0700); err != nil {
		t.Fatal(err)
	}
	executortest.WriteFakeEngine(t, filepath.Join(env.Root, "bin", "codex"), script)
	shim := `#!/bin/sh
for arg in "$@"; do
 if [ "$arg" = push ]; then touch '@OBS@/push-attempted'; echo unexpected-push >&2; exit 77; fi
done
case "$*" in
 *'worktree add'*) if [ '@FAULT@' = provision_error ]; then touch '@OBS@/add-refused'; echo fixture-add-refused >&2; exit 1; fi ;;
esac
exec '@GIT@' "$@"
`
	shim = strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(shim, "@OBS@", f.observation), "@FAULT@", fault), "@GIT@", f.realGit)
	writeFixture(t, filepath.Join(env.Root, "bin", "git"), shim, 0700)
	f.childEnv = e2eutil.BuildTestEnv(env.Home, env.DBPath, append(homeExtras, "PATH="+env.PathEnv, "GIT_CONFIG_GLOBAL="+filepath.Join(env.Home, "absent-gitconfig"))...)
	f.childEnv = e2eutil.WithoutEnv(f.childEnv, "WEFT_RUNTIME_DIR")
	if override {
		f.childEnv = append(f.childEnv, "WEFT_RUNTIME_DIR="+f.runtime)
	}
	f.project = env.CreateProject(t, "trust fixture")
	version, err := f.cli("--version")
	if err != nil {
		t.Fatalf("selected binary identity: %v %s", err, version)
	}
	t.Logf("selected binary: %s", strings.TrimSpace(string(version)))
	t.Cleanup(func() {
		if t.Failed() && f.log != "" {
			data, _ := os.ReadFile(f.log)
			t.Logf("complete worker log:\n%s", data)
		}
	})
	return f
}
func writeFixture(t *testing.T, path, data string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
}
func (f *trustFixture) git(args ...string) string {
	f.t.Helper()
	cmd := exec.Command(f.realGit, append([]string{"-C", f.env.Root}, args...)...)
	cmd.Env = e2eutil.BuildTestEnv(f.env.Home, f.env.DBPath, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+filepath.Join(f.env.Home, "absent-gitconfig"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("fixture git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}
func (f *trustFixture) cli(args ...string) ([]byte, error) {
	cmd := exec.Command(e2eutil.HeadBinary(f.t, "trustFixture.cli"), args...)
	cmd.Dir = f.env.Root
	cmd.Env = f.childEnv
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("%w; stderr: %s", err, stderr.String())
	}
	return out, nil
}
func (f *trustFixture) dispatch() {
	f.t.Helper()
	f.log = filepath.Join(f.observation, "worker.log")
	stderr, err := os.Create(f.log)
	if err != nil {
		f.t.Fatal(err)
	}
	cmd := exec.Command(e2eutil.HeadBinary(f.t, "trustFixture.dispatch"), "worker", "start", "--silent", "--quiet")
	cmd.Dir, cmd.Env, cmd.Stderr = f.env.Root, f.childEnv, stderr
	exited, waitErr, err := e2eutil.StartInProcessGroup(cmd)
	if err != nil {
		f.t.Fatal(err)
	}
	var once sync.Once
	f.stop = func() {
		once.Do(func() {
			// Join the worker before stopping descendants, as WorkerConcurrencyEpoch does.
			_ = cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-exited:
			case <-time.After(8 * time.Second):
			}
			e2eutil.StopProcessGroup(f.t, cmd, exited)
			_ = stderr.Close()
		})
	}
	f.t.Cleanup(f.stop)
	e2eutil.WorkerConcurrencyWait(f.t, "worker registration missing", func() bool {
		select {
		case <-exited:
			f.t.Fatalf("worker exited before registration: %v", waitErr())
		default:
		}
		data, _ := os.ReadFile(f.log)
		return strings.Contains(string(data), "worker registered")
	})
	f.task = f.env.CreateTask(f.t, f.project, "commit fixture result", "Change answer.txt and commit the result.")
	out, err := f.cli("tasks", "dispatch", f.task, "--executor", "codex")
	if err != nil {
		f.t.Fatalf("real CLI dispatch failed: %v\n%s", err, out)
	}
	var dispatched map[string]any
	if err := json.Unmarshal(out, &dispatched); err != nil {
		f.t.Fatalf("dispatch envelope: %v\n%s", err, out)
	}
	if dispatched["status"] != "enqueued" {
		f.t.Fatalf("dispatch did not enqueue: %s", out)
	}
	if workflow, ok := dispatched["workflow"].(string); ok && workflow == "" {
		f.t.Fatalf("dispatch omitted active workflow: %s", out)
	}
	f.t.Logf("real CLI dispatch: %s", strings.TrimSpace(string(out)))
}
func (f *trustFixture) taskObject() map[string]any {
	return e2eutil.ToolObject(f.t, f.env.MCP.CallTool("tasks", map[string]any{"action": "get", "task_id": f.task}))
}

// waitSettled waits for one of the caller's expected terminal statuses and
// returns which one was observed, or "" when the run settled on the documented
// nonterminal recovery diagnostic instead. Callers pass the exact cause they
// accept rather than treating any terminal as success.
func (f *trustFixture) waitSettled(want ...string) string {
	f.t.Helper()
	allowed := make(map[string]bool, len(want))
	for _, status := range want {
		allowed[status] = true
	}
	observed := ""
	e2eutil.WorkerConcurrencyWait(f.t, "dispatched fixture did not reach a reported outcome", func() bool {
		obj := f.taskObject()
		status := fmt.Sprint(obj["status"])
		if allowed[status] {
			observed = status
			return true
		}
		log, _ := os.ReadFile(f.log)
		// Recovery is intentionally nonterminal; its named delivery diagnostic is the positive barrier.
		return strings.Contains(string(log), "workspace result") && strings.Contains(string(log), "level=ERROR")
	})
	f.stop()
	if log, _ := os.ReadFile(f.log); !strings.Contains(string(log), "workflow starting") {
		// Provision failure occurs before workflow starting; executing-task is its positive control.
		if !strings.Contains(string(log), "executing task") {
			f.t.Fatalf("worker log could not show this run: %s", log)
		}
	}
	return observed
}
func (f *trustFixture) history() []map[string]any {
	f.t.Helper()
	obj := e2eutil.ToolObject(f.t, f.env.MCP.CallTool("tasks", map[string]any{"action": "list_status_history", "task_id": f.task, "limit": 200}))
	raw, err := json.Marshal(obj["history"])
	if err != nil {
		f.t.Fatal(err)
	}
	var entries []map[string]any
	if err := json.Unmarshal(raw, &entries); err != nil {
		f.t.Fatal(err)
	}
	return entries
}
func (f *trustFixture) terminalReason(status string) string {
	for _, entry := range f.history() {
		if entry["new_status"] == status {
			return fmt.Sprint(entry["change_reason"])
		}
	}
	f.t.Errorf("missing %s terminal history for task %s", status, f.task)
	return ""
}
func (f *trustFixture) observed(name string) string {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.observation, name))
	if err != nil {
		f.t.Fatalf("executor observation %s: %v", name, err)
	}
	return strings.TrimSpace(string(data))
}
func (f *trustFixture) assertGitExecution() {
	f.t.Helper()
	// Cleanup can remove the tree before this assertion; resolve its surviving ancestor.
	cwd, err := executor.CanonicalWorktreePath(f.observed("cwd"))
	if err != nil {
		f.t.Fatal(err)
	}
	top, err := executor.CanonicalWorktreePath(f.observed("top"))
	if err != nil {
		f.t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(f.runtime)
	if err != nil {
		f.t.Fatal(err)
	}
	if cwd != top || !strings.HasPrefix(cwd, filepath.Join(canonical, "workspaces")+string(os.PathSeparator)) {
		f.t.Errorf("executor did not run in selected managed Git checkout: cwd=%s top=%s runtime=%s", cwd, top, canonical)
	}
	if base := f.observed("base"); base != f.git("rev-parse", "HEAD") {
		f.t.Errorf("run base differs from fixture source: %s", base)
	}
	if f.observed("common") != f.git("rev-parse", "--path-format=absolute", "--git-common-dir") {
		f.t.Error("executor Git checkout belongs to a different repository")
	}
	if _, err := os.Stat(filepath.Join(f.observation, "push-attempted")); !os.IsNotExist(err) {
		f.t.Errorf("run attempted remote push: %v", err)
	}
}
func (f *trustFixture) assertNotDelivered(name string) {
	f.t.Helper()
	obj := f.taskObject()
	if obj["status"] == "completed" || obj["status"] == "delivered" {
		f.t.Errorf("gate/result %s admitted completion", name)
	}
	log, _ := os.ReadFile(f.log)
	if strings.Contains(string(log), "final_state=delivered") {
		f.t.Errorf("gate/result %s traversed forbidden success edge", name)
	}
}
