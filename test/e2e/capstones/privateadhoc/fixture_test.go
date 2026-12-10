//go:build darwin || linux

package privateadhoc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

const workflow = `process: {name: private-remote-fixture}
initial: working
states:
 - {name: working, executor_action: implement, execution: {engine: fixture, model: fixture-model}}
 - {name: in_progress}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [done]}
 - {from: done, to: [in_progress]}
 - {from: in_progress, to: [done]}
`

func TestMain(m *testing.M) {
	flag.Parse()
	if flag.Lookup("test.run").Value.String() == "^$" {
		os.Exit(m.Run())
	}
	e2eutil.RunTests(m)
}

type fixture struct {
	root, home, runtime, evidence, binary, project string
	env                                            []string
	secrets                                        []string
}

func canonicalFixtureRoot(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for ancestor := dir; ; ancestor = filepath.Dir(ancestor) {
		for _, entry := range []string{".git", storepaths.DirName} {
			path := filepath.Join(ancestor, entry)
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("temporary root has an existing or indeterminate project ancestor at %s: %v", path, err)
			}
		}
		if filepath.Dir(ancestor) == ancestor {
			break
		}
	}
	return dir
}

func newCommandFixture(t *testing.T, binary string) *fixture {
	t.Helper()
	dir := canonicalFixtureRoot(t)
	f := &fixture{
		root: filepath.Join(dir, "source"), home: filepath.Join(dir, "home"),
		runtime: filepath.Join(dir, "runtime"), evidence: filepath.Join(dir, "evidence"), binary: binary,
	}
	for _, path := range []string{f.home, f.runtime, f.evidence} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	f.env = e2eutil.BuildTestEnv(f.home, "",
		"WEFT_HOME="+filepath.Join(f.home, storepaths.DirName), "WEFT_RUNTIME_DIR="+f.runtime,
		"WEFT_BUNDLED_PLUGIN_CACHE="+filepath.Join(dir, "cache"),
		"WEFT_PROJECT_ROOT=", "WEFT_WORKSPACE=", "WEFT_WORKER_CREDENTIAL=",
		"WEFT_API_KEY=", "WEFT_API_TOKEN=", "WEFT_AUTH_TOKEN=", "WEFT_REFRESH_TOKEN=", "WEFT_LOG_LEVEL=DEBUG",
		"XDG_CONFIG_HOME="+filepath.Join(f.home, ".config"), "XDG_CACHE_HOME="+filepath.Join(f.home, ".cache"),
		"GIT_CONFIG_GLOBAL="+filepath.Join(f.home, ".gitconfig"), "GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "SSH_ASKPASS=",
		"HTTPS_PROXY=", "https_proxy=", "HTTP_PROXY=", "http_proxy=", "ALL_PROXY=", "all_proxy=",
	)
	for _, key := range []string{"GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS", "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE"} {
		f.env = e2eutil.WithoutEnv(f.env, key)
	}
	return f
}

func newFixture(t *testing.T, binary string) *fixture {
	t.Helper()
	f := newCommandFixture(t, binary)
	if err := os.Mkdir(f.root, 0700); err != nil {
		t.Fatal(err)
	}
	f.git(t, f.root, "init", "-q", "-b", "main")
	meta := filepath.Join(f.root, storepaths.DirName)
	if err := os.Mkdir(meta, 0700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(meta, "config.json"), "{}", 0600)
	write(t, filepath.Join(meta, "process.yaml"), workflow, 0600)
	write(t, filepath.Join(f.root, ".gitignore"), fmt.Sprintf("/%s/*\n!/%s/process.yaml\n", storepaths.DirName, storepaths.DirName), 0600)
	write(t, filepath.Join(f.root, "result.txt"), "base\n", 0600)
	var config struct{ Executors []daemon.ExecutorDefinition }
	if err := yaml.Unmarshal([]byte(e2eutil.WorkerConfigYAML()), &config); err != nil || len(config.Executors) != 1 {
		t.Fatalf("shared fixture adapter configuration: %v", err)
	}
	engine := filepath.Join(filepath.Dir(f.root), "engine")
	write(t, filepath.Join(meta, "daemon.yaml"), fmt.Sprintf("default_executor: fixture\nexecutors:\n - {name: fixture, adapter: %s, model: fixture-model, binary_path: %q, max_concurrent: 1}\n", config.Executors[0].Adapter, engine), 0600)
	executortest.WriteFakeEngine(t, engine, executortest.WithReadinessArgv(engineScript(f.evidence), "login", "status"))
	f.git(t, f.root, "add", ".")
	f.git(t, f.root, "commit", "-qm", "fixture base")
	f.project = f.create(t, "projects", "create", "--name", "private remote fixture")
	return f
}

func write(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), mode); err != nil { // #nosec G703 -- fixture paths are beneath the test's own temporary directories.
		t.Fatal(err)
	}
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }

func (f *fixture) git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{ // #nosec G702 -- git with test-controlled arguments in the fixture checkout.
		"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false",
		"-c", "core.hooksPath=" + os.DevNull, "-c", "maintenance.auto=false", "-C", dir,
	}, args...)...)
	cmd.Env = f.env
	raw, err := cmd.CombinedOutput()
	f.checkSecret(t, "fixture Git output", raw)
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, raw)
	}
	return strings.TrimSpace(string(raw))
}

func (f *fixture) command(ctx context.Context, r *cliResult, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, f.binary, args...) // #nosec G702 -- the test-built or developer-selected weft binary with test-controlled arguments.
	cmd.Dir, cmd.Env, cmd.WaitDelay = f.root, f.env, time.Second
	cmd.Stdout, cmd.Stderr = &r.out, &r.stderr
	return cmd
}

type cliResult struct {
	out, stderr bytes.Buffer
	err         error
}

func (f *fixture) run(t *testing.T, args ...string) *cliResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	r := &cliResult{}
	r.err = f.command(ctx, r, args...).Run()
	f.checkSecret(t, "CLI stdout", r.out.Bytes())
	f.checkSecret(t, "CLI stderr", r.stderr.Bytes())
	return r
}

func (r *cliResult) diagnostic() string {
	return fmt.Sprintf("%v\nstdout:\n%s\nstderr:\n%s", r.err, &r.out, &r.stderr)
}

func (f *fixture) json(t *testing.T, dst any, args ...string) {
	t.Helper()
	r := f.run(t, args...)
	if r.err != nil {
		t.Fatalf("%v: %s", args, r.diagnostic())
	}
	if err := json.Unmarshal(r.out.Bytes(), dst); err != nil {
		t.Fatalf("%v: decode response: %v\n%s", args, err, &r.out)
	}
}

func (f *fixture) create(t *testing.T, args ...string) string {
	t.Helper()
	var value struct{ ID string }
	f.json(t, &value, args...)
	if value.ID == "" {
		t.Fatalf("%v returned no ID", args[:2])
	}
	return value.ID
}

func (f *fixture) task(t *testing.T, title string) string {
	t.Helper()
	return f.create(t, "tasks", "create", "--project-id", f.project, "--name", title,
		"--description", "Commit the local fixture result", "--acceptance-criteria", "The result contains the fixture stage")
}

type taskPolicy struct {
	Status    string `json:"status"`
	ClaimedBy string `json:"claimed_by"`
}

func (f *fixture) policy(t *testing.T, task string) taskPolicy {
	t.Helper()
	var policy taskPolicy
	f.json(t, &policy, "tasks", "get", "--task-id", task)
	if policy.Status == "" {
		t.Fatal("task read returned no status")
	}
	return policy
}

func (f *fixture) dispatch(task string) []string {
	return []string{"tasks", "dispatch", task, "--placement", "adhoc", "--executor", "fixture", "--root", f.root}
}

func (f *fixture) daemonDB() string {
	return filepath.Join(f.root, storepaths.DirName, storepaths.DaemonDBFileName)
}

func (r *cliResult) terminal(t *testing.T, outcome string, code int, provider, kind string) string {
	t.Helper()
	var exitErr *exec.ExitError
	if (code == 0 && r.err != nil) || (code != 0 && (!errors.As(r.err, &exitErr) || exitErr.ExitCode() != code)) {
		t.Fatalf("want dispatch exit %d: %s", code, r.diagnostic())
	}
	var run string
	for line := range strings.SplitSeq(r.out.String(), "\n") {
		if !strings.HasPrefix(line, "outcome=") {
			continue
		}
		var actual, id, terminal, report string
		var exit int
		n, err := fmt.Sscanf(line, "outcome=%s exit_code=%d run=%q placement=adhoc provider_terminal=%s report_kind=%q",
			&actual, &exit, &id, &terminal, &report)
		if err != nil || n != 5 || run != "" || id == "" || actual != outcome || exit != code || terminal != provider || report != kind {
			t.Fatalf("want one %s/%d terminal (%s, %q), got %q\n%s", outcome, code, provider, kind, line, r.diagnostic())
		}
		run = id
	}
	if run == "" {
		t.Fatalf("missing %s terminal: %s", outcome, r.diagnostic())
	}
	return run
}

func (f *fixture) complete(t *testing.T, task string, result *cliResult) string {
	t.Helper()
	run := result.terminal(t, "completed", 0, "confirmed", "complete")
	// The stage is a codex native session, so the launch must carry --json and
	// the run can only reach completed/confirmed after the adapter parsed the
	// generated JSONL stream. A missing or plain-text fake fails its session
	// contract and cannot report this terminal, not merely a different one.
	if argv := read(t, filepath.Join(f.evidence, "engine-argv")); !strings.Contains(string(argv), "--json") {
		t.Fatalf("engine launch did not request the native JSON stream: %q", argv)
	}
	if policy := f.policy(t, task); policy.Status != "done" {
		t.Fatalf("completed task has policy %+v", policy)
	}
	var ref, head string
	for line := range strings.SplitSeq(result.out.String(), "\n") {
		if strings.HasPrefix(line, "result=validated ") {
			var repository, base string
			if _, err := fmt.Sscanf(line, "result=validated repository=%q ref=%q base=%q head=%q", &repository, &ref, &base, &head); err != nil {
				t.Fatal(err)
			}
		}
	}
	if ref == "" || head == "" || f.git(t, f.root, "rev-parse", "--verify", ref) != head ||
		f.git(t, f.root, "show", head+":result.txt") != "base\nfixture stage" {
		t.Fatal("completed dispatch did not retain the committed fixture result")
	}
	return run
}
