//go:build unix

package e2eutil

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

const PublicationBaseWorkflow = `process: {name: trust-fixture}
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
const PublicationEngineScript = `#!/bin/sh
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

type PublicationFixture struct {
	t                                                 *testing.T
	Env                                               *LocalWorkerEnv
	ChildEnv                                          []string
	Observation, Runtime, RealGit, Project, Task, Log string
	Stop                                              func()
}

func NewPublicationWorkspace(t *testing.T, override bool, workflow, fault string) *PublicationFixture {
	return NewPublicationWorkspaceWithConfig(t, override, workflow, fault, WorkerConfigYAML())
}

// NewPublicationWorkspaceWithConfig fixes worker configuration before the real
// MCP host boots, so queued execution settings match worker startup settings.
func NewPublicationWorkspaceWithConfig(t *testing.T, override bool, workflow, fault, config string) *PublicationFixture {
	t.Helper()
	return NewPublicationWorkspaceWithEngines(t, override, workflow, fault, config, nil)
}

// NewPublicationWorkspaceWithEngines installs every supplied fixture engine
// before MCP starts. Its bin stays first for bootstrap, worker and CLI lookup.
// Extra environment is shared by the bootstrap and subsequent children.
func NewPublicationWorkspaceWithEngines(t *testing.T, override bool, workflow, fault, config string, engines map[string]string, extraEnv ...string) *PublicationFixture {
	t.Helper()
	homeExtras := append([]string{"WEFT_LOG_LEVEL=INFO", "WEFT_WORKER_CREDENTIAL=", "GIT_CONFIG_NOSYSTEM=1"}, extraEnv...)
	env := newLocalWorkerEnvWithDaemonConfig(t, PublicationBinary(), 0, config, func(bin string) {
		for name, script := range engines {
			if filepath.Base(name) != name {
				t.Fatalf("fixture engine must be a file name: %q", name)
			}
			WritePublicationFixture(t, filepath.Join(bin, name), script, 0700)
		}
	}, homeExtras...)
	f := &PublicationFixture{t: t, Env: env, Observation: t.TempDir()}
	var err error
	f.RealGit, err = exec.LookPath("git")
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
	f.Runtime = layout.Root
	WritePublicationFixture(t, filepath.Join(env.Root, ".gitignore"), "/bin/\n/exec.log\n/worker-stderr.log\n/.weft/*\n!/.weft/process.yaml\n", 0600)
	WritePublicationFixture(t, filepath.Join(env.Root, "answer.txt"), "base\n", 0600)
	WritePublicationFixture(t, filepath.Join(env.Root, ".weft", "process.yaml"), workflow, 0600)
	f.Git("init", "-q")
	f.Git("add", ".gitignore", "answer.txt", ".weft/process.yaml")
	f.Git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "fixture base")
	script := strings.ReplaceAll(strings.ReplaceAll(PublicationEngineScript, "@OBS@", f.Observation), "@FAULT@", fault)
	if _, supplied := engines["codex"]; !supplied {
		WritePublicationFixture(t, filepath.Join(env.Root, "bin", "codex"), script, 0700)
	}
	shim := `#!/bin/sh
for arg in "$@"; do
 if [ "$arg" = push ]; then touch '@OBS@/push-attempted'; echo unexpected-push >&2; exit 77; fi
done
case "$*" in
 *'worktree add'*) if [ '@FAULT@' = provision_error ]; then touch '@OBS@/add-refused'; echo fixture-add-refused >&2; exit 1; fi ;;
esac
exec '@GIT@' "$@"
`
	shim = strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(shim, "@OBS@", f.Observation), "@FAULT@", fault), "@GIT@", f.RealGit)
	WritePublicationFixture(t, filepath.Join(env.Root, "bin", "git"), shim, 0700)
	f.ChildEnv = BuildTestEnv(env.Home, env.DBPath, append(homeExtras, "PATH="+env.PathEnv, "GIT_CONFIG_GLOBAL="+filepath.Join(env.Home, "absent-gitconfig"))...)
	f.ChildEnv = append(f.ChildEnv, "WEFT_HOME="+filepath.Join(env.Home, ".weft"))
	f.ChildEnv = WithoutEnv(f.ChildEnv, "WEFT_RUNTIME_DIR")
	if override {
		f.ChildEnv = append(f.ChildEnv, "WEFT_RUNTIME_DIR="+f.Runtime)
	}
	f.Project = env.CreateProject(t, "trust fixture")
	version, err := f.CLI("--version")
	if err != nil {
		t.Fatalf("selected binary identity: %v %s", err, version)
	}
	t.Logf("selected binary: path=%s version=%s", PublicationBinary(), strings.TrimSpace(string(version)))
	t.Cleanup(func() {
		if t.Failed() && f.Log != "" {
			data, _ := os.ReadFile(f.Log)
			t.Logf("complete worker Log:\n%s", data)
		}
	})
	return f
}
func WritePublicationFixture(t *testing.T, path, data string, mode os.FileMode) {
	t.Helper()
	root, relative, err := PublicationFixtureRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	}()
	parent := ""
	for _, component := range strings.Split(filepath.Dir(relative), string(os.PathSeparator)) {
		parent = filepath.Join(parent, component)
		if err := root.Mkdir(parent, 0700); err != nil && !os.IsExist(err) {
			t.Fatal(err)
		}
	}
	if filepath.Base(relative) == "codex" && strings.HasPrefix(data, "#!") {
		// The Codex version probe is the fake's first exec and has a fixed
		// budget; the shared writer answers it and warms the file now. The
		// adhoc foreground path also probes `codex login status`, so the fake
		// answers it before running a fixture turn.
		executortest.WriteFakeEngineIn(t, root, relative, executortest.WithReadinessArgv(data, "login", "status"))
		return
	}
	if err := WritePublicationFile(root, relative, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
}

func WritePublicationFile(root *os.Root, name string, data []byte, mode os.FileMode) error {
	if mode&0111 != 0 {
		return execproc.WriteExecutableIn(root, name, data, mode)
	}
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	return errors.Join(writeErr, file.Close())
}

// Open the fixed temporary root before resolving any supplied relative name.
// Root methods also prevent symlink escapes if a path changes after validation.
func PublicationFixtureRoot(path string) (*os.Root, string, error) {
	rootPath, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return nil, "", err
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, "", err
	}
	safe, err := PublicationFixturePath(path)
	if err != nil {
		return nil, "", errors.Join(err, root.Close())
	}
	relative, err := filepath.Rel(rootPath, safe)
	if err != nil {
		return nil, "", errors.Join(err, root.Close())
	}
	return root, relative, nil
}

// PublicationFixturePath confines fixture writes to the temporary filesystem root,
// resolving existing symlinks before checking containment, including new files.
func PublicationFixturePath(path string) (string, error) {
	root, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return "", err
	}
	canonical, err := executor.CanonicalWorktreePath(filepath.Clean(path))
	if err != nil {
		return "", err
	}
	relative, err := filepath.Rel(root, canonical)
	if err != nil || relative == "." || !filepath.IsLocal(relative) {
		return "", fmt.Errorf("fixture path is outside the temporary root")
	}
	return canonical, nil
}

func (f *PublicationFixture) Git(args ...string) string {
	f.t.Helper()
	cmd := exec.Command(f.RealGit, append([]string{"-C", f.Env.Root}, args...)...)
	cmd.Env = BuildTestEnv(f.Env.Home, f.Env.DBPath, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+filepath.Join(f.Env.Home, "absent-gitconfig"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("fixture git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}
func (f *PublicationFixture) CLI(args ...string) ([]byte, error) {
	cmd := exec.Command(PublicationBinary(), args...)
	cmd.Dir = f.Env.Root
	cmd.Env = f.ChildEnv
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("%w; stderr: %s", err, stderr.String())
	}
	return out, nil
}
func (f *PublicationFixture) Dispatch() {
	f.t.Helper()
	f.Log = filepath.Join(f.Observation, "worker.log")
	stderr, err := os.Create(f.Log)
	if err != nil {
		f.t.Fatal(err)
	}
	cmd := exec.Command(PublicationBinary(), "worker", "start", "--silent", "--quiet")
	cmd.Dir, cmd.Env, cmd.Stderr = f.Env.Root, f.ChildEnv, stderr
	exited, waitErr, err := StartInProcessGroup(cmd)
	if err != nil {
		f.t.Fatal(err)
	}
	var once sync.Once
	f.Stop = func() {
		once.Do(func() {
			// Join the worker before stopping descendants, as WorkerConcurrencyEpoch does.
			_ = cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-exited:
			case <-time.After(8 * time.Second):
			}
			StopProcessGroup(f.t, cmd, exited)
			_ = stderr.Close()
		})
	}
	f.t.Cleanup(f.Stop)
	WorkerConcurrencyWait(f.t, "worker registration missing", func() bool {
		select {
		case <-exited:
			f.t.Fatalf("worker exited before registration: %v", waitErr())
		default:
		}
		data, _ := os.ReadFile(f.Log)
		return strings.Contains(string(data), "worker registered")
	})
	f.Task = f.Env.CreateTask(f.t, f.Project, "commit fixture result", "Change answer.txt and commit the result.")
	out, err := f.CLI("tasks", "dispatch", f.Task, "--executor", "codex")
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
func (f *PublicationFixture) TaskObject() map[string]any {
	return ToolObject(f.t, f.Env.MCP.CallTool("tasks", map[string]any{"action": "get", "task_id": f.Task}))
}
func (f *PublicationFixture) WaitSettled() {
	f.t.Helper()
	WorkerConcurrencyWait(f.t, "dispatched fixture did not reach a reported outcome", func() bool {
		obj := f.TaskObject()
		status := fmt.Sprint(obj["status"])
		if status == "delivered" || status == "completed" || status == "blocked" || status == "escalated" {
			return true
		}
		log, _ := os.ReadFile(f.Log)
		// Recovery is intentionally nonterminal; its named delivery diagnostic is the positive barrier.
		return (strings.Contains(string(log), "workspace result") || strings.Contains(string(log), "EXTERNAL_EFFECT_RECOVERY_REQUIRED")) && strings.Contains(string(log), "level=ERROR")
	})
	f.Stop()
	if log, _ := os.ReadFile(f.Log); !strings.Contains(string(log), "workflow starting") {
		// Provision failure occurs before workflow starting; executing-Task is its positive control.
		if !strings.Contains(string(log), "executing task") {
			f.t.Fatalf("worker Log could not show this run: %s", log)
		}
	}
}
func (f *PublicationFixture) History() []map[string]any {
	f.t.Helper()
	obj := ToolObject(f.t, f.Env.MCP.CallTool("tasks", map[string]any{"action": "list_status_history", "task_id": f.Task, "limit": 200}))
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
func (f *PublicationFixture) TerminalReason(status string) string {
	for _, entry := range f.History() {
		if entry["new_status"] == status {
			return fmt.Sprint(entry["change_reason"])
		}
	}
	f.t.Errorf("missing %s terminal history for Task %s", status, f.Task)
	return ""
}
func (f *PublicationFixture) Observed(name string) string {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.Observation, name))
	if err != nil {
		f.t.Fatalf("executor Observation %s: %v", name, err)
	}
	return strings.TrimSpace(string(data))
}
func (f *PublicationFixture) AssertGitExecution() { f.assertGitExecution(false) }

func (f *PublicationFixture) AssertPrivateGitExecution() { f.assertGitExecution(true) }

func (f *PublicationFixture) assertGitExecution(private bool) {
	f.t.Helper()
	// Cleanup can remove the tree before this assertion; resolve its surviving ancestor.
	cwd, err := executor.CanonicalWorktreePath(f.Observed("cwd"))
	if err != nil {
		f.t.Fatal(err)
	}
	top, err := executor.CanonicalWorktreePath(f.Observed("top"))
	if err != nil {
		f.t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(f.Runtime)
	if err != nil {
		f.t.Fatal(err)
	}
	if cwd != top || !strings.HasPrefix(cwd, filepath.Join(canonical, "workspaces")+string(os.PathSeparator)) {
		f.t.Errorf("executor did not run in selected managed Git checkout: cwd=%s top=%s runtime=%s", cwd, top, canonical)
	}
	if base := f.Observed("base"); base != f.Git("rev-parse", "HEAD") {
		f.t.Errorf("run base differs from fixture source: %s", base)
	}
	want := f.Git("rev-parse", "--path-format=absolute", "--git-common-dir")
	if private {
		want = filepath.Join(filepath.Dir(cwd), "execution.git")
	}
	if f.Observed("common") != want {
		f.t.Error("executor Git checkout belongs to a different repository")
	}
	if _, err := os.Stat(filepath.Join(f.Observation, "push-attempted")); !os.IsNotExist(err) {
		f.t.Errorf("run attempted remote push: %v", err)
	}
}
func (f *PublicationFixture) AssertNotDelivered(name string) {
	f.t.Helper()
	obj := f.TaskObject()
	if obj["status"] == "completed" || obj["status"] == "delivered" {
		f.t.Errorf("gate/result %s admitted completion", name)
	}
	log, _ := os.ReadFile(f.Log)
	if strings.Contains(string(log), "final_state=delivered") {
		f.t.Errorf("gate/result %s traversed forbidden success edge", name)
	}
}

const PublicationWorkflow = PublicationBaseWorkflow + `gates:
 verification: {}
gate_bindings:
 - transition: {from: working, to: delivered}
   gate: verification
   auto: true
`

func PreparePublicationWork(t *testing.T, f *PublicationFixture, answer int, effect string, barrier bool) {
	t.Helper()
	WritePublicationFixture(t, filepath.Join(f.Env.Root, ".weft", "process.yaml"), PublicationWorkflow, 0600)
	WritePublicationFixture(t, filepath.Join(f.Env.Root, "go.mod"), "module example.invalid/publication-fixture\n\ngo 1.24.0\n", 0600)
	WritePublicationFixture(t, filepath.Join(f.Env.Root, "answer.go"), "package fixture\nfunc Answer() int { return 0 }\n", 0600)
	WritePublicationFixture(t, filepath.Join(f.Env.Root, "answer_test.go"), "package fixture\nimport \"testing\"\nfunc TestAnswer(t *testing.T) { if Answer()!=42 {t.Fatal(\"expected 42\")} }\n", 0600)
	// The verification gate runs go from the fixture's bin, but the plugin
	// environment allowlist drops GOCACHE, so without this wrapper the gate
	// builds into a cold cache under the fresh test HOME, recompiling the
	// standard library at a cost that scales with host load. The wrapper pins the
	// compiler cache resolved before HOME isolation and keeps the build offline.
	realGo, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	cache := os.Getenv("GOCACHE")
	if cache == "" {
		// The test process's own cache, from its environment, not the fixture HOME.
		out, err := exec.Command(realGo, "env", "GOCACHE").Output()
		if cache = strings.TrimSpace(string(out)); err != nil || cache == "" || cache == "off" {
			t.Fatalf("resolve the test process's Go build cache for the gate: %q %v", cache, err)
		}
	}
	gate := ""
	if barrier {
		gate = fmt.Sprintf(`if [ "$1" = build ]; then
 printf 'build %%s\n' "$*" >> '%s/gate-entered'
 i=0
 while [ ! -f '%s/gate-release' ]; do
  i=$((i+1)); if [ "$i" -gt 12000 ]; then echo 'gate barrier deadline' >&2; exit 90; fi
  sleep .01
 done
 set +e
 '%s' "$@"
 rc=$?
 printf '%%s\n' "$rc" >> '%s/gate-build-result'
 exit "$rc"
fi
`, f.Observation, f.Observation, realGo, f.Observation)
	}
	wrapper := fmt.Sprintf("#!/bin/sh\nset -eu\nexport GOCACHE='%s' GOWORK=off GOPROXY=off\n%sexec '%s' \"$@\"\n", cache, gate, realGo)
	WritePublicationFixture(t, filepath.Join(f.Env.Root, "bin", "go"), wrapper, 0700)
	answerExpression := fmt.Sprint(answer)
	if answer == 41 {
		answerExpression = "missingFixtureValue"
	}
	f.Git("add", "go.mod", "answer.go", "answer_test.go", ".weft/process.yaml")
	f.Git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "gate fixture")
	script := fmt.Sprintf(`#!/bin/sh
set -eu
previous=''
for argument in "$@"; do
 if [ "$previous" = '-C' ]; then cd "$argument"; break; fi
 previous="$argument"
done
cat > '%s/input'
pwd > '%s/cwd'
git rev-parse --show-toplevel > '%s/top'
git symbolic-ref HEAD > '%s/branch'
if [ ! -f '%s/base' ]; then git rev-parse HEAD > '%s/base'; fi
git rev-parse --path-format=absolute --git-common-dir > '%s/common'
printf 'package fixture\nfunc Answer() int { return %s }\n' > answer.go
git add answer.go
if ! git diff --cached --quiet; then git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false commit -qm 'local result'; fi
git rev-parse HEAD > '%s/head'
%s
touch '%s/engine-finished'
echo 'fixture success'
`, f.Observation, f.Observation, f.Observation, f.Observation, f.Observation, f.Observation, f.Observation, answerExpression, f.Observation, effect, f.Observation)
	WritePublicationFixture(t, filepath.Join(f.Env.Root, "bin", "codex"), script, 0700)
	f.ChildEnv = append(f.ChildEnv, "GOWORK=off", "GOPROXY=off")
	t.Cleanup(func() { requireNoColdGateCache(t, f.Env.Home) })
}

// requireNoColdGateCache fails when the verification gate compiled into a build
// cache under the fixture's fresh HOME: a cold standard-library build whose
// cost scales with host load.
func requireNoColdGateCache(t *testing.T, home string) {
	t.Helper()
	for _, dir := range []string{filepath.Join(home, "Library", "Caches", "go-build"), filepath.Join(home, ".cache", "go-build"), filepath.Join(home, "go-build")} {
		entries, err := os.ReadDir(dir)
		if err != nil && !os.IsNotExist(err) {
			t.Errorf("read gate build cache %s: %v", dir, err)
		}
		if len(entries) != 0 {
			t.Errorf("verification gate compiled into a cold build cache under the fixture HOME: %s", dir)
		}
	}
}

func NewPublicationFixture(t *testing.T, effect string) (*PublicationFixture, string) {
	t.Helper()
	f := NewPublicationWorkspace(t, true, PublicationBaseWorkflow, "")
	remote := AddPublicationRemote(t, f)
	script := strings.ReplaceAll(PublicationEngineScript, "@OBS@", f.Observation)
	script = strings.ReplaceAll(script, "@FAULT@", "")
	script = strings.Replace(script, "touch '"+f.Observation+"/engine-finished'", effect+"\ntouch '"+f.Observation+"/engine-finished'", 1)
	WritePublicationFixture(t, filepath.Join(f.Env.Root, "bin", "codex"), script, 0700)
	return f, remote
}

// AddPublicationRemote adds a real bare remote and removes the refusing Git
// shim. Tests observe refs and receive hooks rather than assuming pushes fail.
func AddPublicationRemote(t *testing.T, f *PublicationFixture) string {
	t.Helper()
	remote := filepath.Join(t.TempDir(), "remote.git")
	f.Git("init", "--bare", "-q", remote)
	f.Git("remote", "add", "origin", remote)
	// These cases must exercise successful real Git, not the old refusing shim.
	WritePublicationFixture(t, filepath.Join(f.Env.Root, "bin", "git"), "#!/bin/sh\nexec '"+f.RealGit+"' \"$@\"\n", 0700)
	return remote
}

// PublicationBinary selects the same host for every assembled fixture process.
func PublicationBinary() string {
	return selectedBinary()
}
