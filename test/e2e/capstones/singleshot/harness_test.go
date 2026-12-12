//go:build darwin || linux

package singleshot

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// fixtureWorkflow exercises two transitions with their own gates: one bound to
// the first work-state edge, one bound to the terminal edge. Gate bodies are
// empty because implementations are plugin-owned; the two names below are the
// bundled weft-local inventory's deterministic gates. The persisted work
// status also declares its legal completion edge to delivered.
const fixtureWorkflow = e2eutil.TwoStateGateWorkflow

// unavailableGateWorkflow binds a gate name that no bundled component declares.
// allow_unresolved tolerates the ABSENCE of a declaration; the check itself is
// still evaluated, and no route exists at runtime, so the gate is unavailable.
// The policy is supplied per scenario so the fail and allow_if_unresolved arms
// are both exercisable.
func unavailableGateWorkflow(policy string) string {
	return `process: {name: single-shot-capstone-unavailable}
initial: working
states:
 - {name: working, executor_action: implement}
 - {name: gate_check, executor_action: implement}
 - {name: in_progress}
 - {name: delivered, terminal: true, terminal_kind: success}
 - {name: blocked, terminal: true, terminal_kind: failure}
transitions:
 - {from: working, to: [gate_check]}
 - {from: gate_check, to: [delivered, blocked]}
 - {from: delivered, to: [in_progress]}
 - {from: in_progress, to: [delivered]}
gate_bindings:
 - {transition: {from: working, to: gate_check}, gate: acceptance_check, auto: true}
 - {transition: {from: gate_check, to: delivered}, gate: fixture_unroutable, auto: true, allow_unresolved: "fixture intentionally has no callable provider", on_unavailable: ` + policy + `}
gates: {acceptance_check: {}, fixture_unroutable: {}}
`
}

// templateEngine is the scripted offline executor. It is written to the
// scenario's private bin directory and resolved through PATH, exactly like a
// real executor CLI would be. Behaviour is selected by SS_MODE in the child
// environment; every mode prints a distinguishable line on stdout.
// Witnesses store one complete value per line, including paths with spaces.
var templateEngine = `#!/bin/sh
set -eu
: "${SS_EVIDENCE:?}"
printf '%s\n' "$(pwd -P)" >> "$SS_EVIDENCE/roots"
printf '%s\n' "$SS_MODE" >> "$SS_EVIDENCE/modes"
printf '%s\n' "${HOME:-}" >> "$SS_EVIDENCE/home"
printf 'api=%s\nworker=%s\n' "${WEFT_API_URL+present}" "${WEFT_WORKER_API_URL+present}" >> "$SS_EVIDENCE/api-urls"
case "$SS_MODE" in
 commit)
  result_path=${SS_RESULT_PATH:-result.txt}
  mkdir -p "$(dirname "$result_path")"
  printf '%s\n' "fixture result" >> "$result_path"
  git add -- "$result_path"
  git -c maintenance.auto=false -c commit.gpgsign=false -c user.name=Fixture -c user.email=fixture@example.invalid commit -qm "fixture result"
` + executortest.PiStreamScript(executortest.PiSuccess("ss-commit")) + `
  ;;
 no-op)
` + executortest.PiStreamScript(executortest.PiSuccess("ss-noop")) + `
  ;;
 no-change)
` + executortest.PiStreamScript(executortest.PiSuccess("<weft-no-change>\n"+fixtureNoChangePayload+"\n</weft-no-change>\n")) + `
  ;;
esac
`

// fixtureNoChangePayload is the closed v1 no-change contract the bundled
// weft-local gates accept (version, a bounded reason, and at least one named
// check). The scenario asserts these exact values survive into the run output.
const fixtureNoChangePayload = `{"version":1,"reason":"Investigation found result.txt already correct.","checks":[{"name":"Inspect result.txt","result":"The committed content already records the fixture result."}]}`

type singleShotFixture struct {
	binary     string
	root       string // scenario checkout root (copy of the template)
	home       string // isolated HOME (the run's real HOME)
	runtime    string // WEFT_RUNTIME_DIR, mode 0700
	bin        string // private PATH dir holding the scripted engine
	evidence   string // observation dir
	cache      string // bundled plugin cache
	processes  string // process census observation dir
	db         string
	env        []string
	task       string
	project    string
	engine     string // absolute path of the scripted engine
	mode       string
	repoBefore string
}

func singleShotWrite(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func singleShotEnv(base []string, replacements ...string) []string {
	keys := make(map[string]bool, len(replacements))
	for _, entry := range replacements {
		key, _, _ := strings.Cut(entry, "=")
		keys[key] = true
	}
	env := make([]string, 0, len(base)+len(replacements))
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		if !keys[key] {
			env = append(env, entry)
		}
	}
	return append(env, replacements...)
}

func singleShotGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", root}, args...)...)
	cmd.Env = singleShotEnv(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_COUNT=0", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// templateGitCommand constructs the template's Git invocation.
func templateGitCommand(ctx context.Context, root string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
	cmd.Env = singleShotEnv(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_COUNT=0", "GIT_TERMINAL_PROMPT=0")
	return cmd
}

// The template is initialized once and shared by all scenario copies.
var (
	templateOnce sync.Once
	templatePath string
	templateErr  error
)

// templateRepo creates a committed, buildable Go module and workflow on main.
// Scenarios copy it; their engines create changes in provisioned workspaces.
func templateRepo(t *testing.T) string {
	t.Helper()
	templateOnce.Do(func() {
		dir, err := os.MkdirTemp("", "ss-template-*")
		if err != nil {
			templateErr = err
			return
		}
		// The template lives in the system temp tree (never a fixed path, never the
		// operator's checkout or runtime) and is left for the OS to reclaim: the
		// harness owns TestMain through e2eutil.RunTests, which exits the process
		// itself, so a scenario-local t.Cleanup would delete the source while other
		// tests still copy from it.
		git := func(args ...string) error {
			deadline := time.Now().Add(30 * time.Second)
			if testDeadline, ok := t.Deadline(); ok && testDeadline.Before(deadline) {
				deadline = testDeadline
			}
			ctx, cancel := context.WithDeadline(t.Context(), deadline)
			defer cancel()
			cmd := templateGitCommand(ctx, dir, args...)
			out, err := cmd.CombinedOutput()
			if err != nil {
				return fmt.Errorf("template git %v: %w\n%s", args, err, out)
			}
			return nil
		}
		if err := os.WriteFile(filepath.Join(dir, "result.txt"), []byte("base\n"), 0600); err != nil {
			templateErr = err
			return
		}
		// A real Go module: the bundled verification gate runs the local build/test
		// policy in the provisioned checkout, so the fixture must be buildable.
		files := e2eutil.TwoStateFixtureFiles()
		for name, body := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
				templateErr = err
				return
			}
		}
		if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(".weft/*.db*\n.weft/*.db-*\n.weft/project-store.lock\n"), 0600); err != nil {
			templateErr = err
			return
		}
		if err := os.MkdirAll(filepath.Join(dir, ".weft"), 0700); err != nil {
			templateErr = err
			return
		}
		if err := os.WriteFile(filepath.Join(dir, ".weft", "process.yaml"), []byte(fixtureWorkflow), 0600); err != nil {
			templateErr = err
			return
		}
		daemonConfig := "executors: [{name: pi, adapter: pi, max_concurrent: 1, env_allowlist: [PATH, TMPDIR, LANG, LC_ALL, TERM, SS_EVIDENCE, SS_MODE, SS_RESULT_PATH]}]\n"
		if err := os.WriteFile(filepath.Join(dir, ".weft", "daemon.yaml"), []byte(daemonConfig), 0600); err != nil {
			templateErr = err
			return
		}
		for _, step := range [][]string{
			{"init", "-q", "-b", "main"},
			{"add", "."},
			{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "fixture base"},
		} {
			if err := git(step...); err != nil {
				templateErr = err
				return
			}
		}
		templatePath = dir
	})
	if templateErr != nil {
		t.Fatalf("template repository: %v", templateErr)
	}
	return templatePath
}

// newSingleShotFixture uses the template workflow for an isolated scenario.
func newSingleShotFixture(t *testing.T, mode string) *singleShotFixture {
	return newSingleShotScenario(t, mode, "")
}

// newSingleShotScenario builds one isolated scenario from the shared template
// copy. workflowOverride, when non-empty, replaces the template process file.
func newSingleShotScenario(t *testing.T, mode, workflowOverride string) *singleShotFixture {
	t.Helper()
	f := &singleShotFixture{
		binary:    e2eutil.ResolveCapstoneBinary(t).Binary,
		home:      t.TempDir(),
		runtime:   t.TempDir(),
		bin:       t.TempDir(),
		evidence:  t.TempDir(),
		cache:     t.TempDir(),
		processes: t.TempDir(),
	}
	for _, dir := range []string{f.home, f.runtime} {
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := copyTree(templateRepo(t), root); err != nil {
		t.Fatalf("copy template repository: %v", err)
	}
	f.root = root
	f.db = filepath.Join(f.root, ".weft", "sdlc.db")
	f.mode = mode
	if workflowOverride != "" {
		singleShotWrite(t, filepath.Join(root, ".weft", "process.yaml"), workflowOverride, 0600)
		singleShotGit(t, root, "add", ".weft/process.yaml")
		singleShotGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "fixture workflow")
	}
	f.engine = filepath.Join(f.bin, "pi")
	singleShotWrite(t, f.engine, templateEngine, 0700)
	// A deterministic absence: no credential helper and no cloud notifier can
	// succeed, so a credential read is observable rather than silent.
	for _, name := range []string{"osascript", "notify-send", "security", "gh", "aws"} {
		singleShotWrite(t, filepath.Join(f.bin, name), "#!/bin/sh\nexit 1\n", 0700)
	}
	f.env = e2eutil.BuildTestEnv(f.home, f.db,
		"WEFT_HOME="+filepath.Join(f.home, ".weft"),
		"WEFT_RUNTIME_DIR="+f.runtime,
		"WEFT_BUNDLED_PLUGIN_CACHE="+f.cache,
		"PATH="+f.bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"SS_EVIDENCE="+f.evidence,
		"SS_MODE="+mode,
		"WEFT_API_URL=http://127.0.0.1:1",
		"WEFT_WORKER_API_URL=http://127.0.0.1:1",
		"WEFT_WORKER_CREDENTIAL=",
		"WEFT_API_KEY=",
		"WEFT_API_TOKEN=",
		"WEFT_AUTH_TOKEN=",
		"WEFT_REFRESH_TOKEN=",
		"WEFT_PROJECT_ROOT=",
		"WEFT_WORKSPACE=",
		"WEFT_LOG_LEVEL=ERROR",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_COUNT=0",
	)
	f.assertEngineResolves(t)
	f.prepareStore(t)
	f.seed(t)
	f.repoBefore = f.snapshotSource(t)
	return f
}

// assertEngineResolves proves the fixture engine is the one a dispatch will
// find on PATH. exec.LookPath must be evaluated against the fixture's own PATH
// (the parent process PATH may hold an unrelated binary of the same name), so
// this scans the fixture PATH directly and refuses a shadowed fixture.
func (f *singleShotFixture) assertEngineResolves(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(f.engine); err != nil {
		t.Fatalf("fixture engine missing: %v", err)
	}
	pathValue := ""
	for _, entry := range f.env {
		if key, value, ok := strings.Cut(entry, "="); ok && key == "PATH" {
			pathValue = value
		}
	}
	for _, dir := range strings.Split(pathValue, string(os.PathListSeparator)) {
		candidate := filepath.Join(dir, "pi")
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() || info.Mode()&0100 == 0 {
			continue
		}
		if candidate != f.engine {
			t.Fatalf("fixture engine shadowed by %s", candidate)
		}
		return
	}
	t.Fatalf("fixture engine %s is not on the fixture PATH", f.engine)
}

func (f *singleShotFixture) snapshotSource(t *testing.T) string {
	t.Helper()
	head := singleShotGit(t, f.root, "rev-parse", "HEAD")
	status := singleShotGit(t, f.root, "status", "--porcelain")
	return head + "\x00" + status
}

// touchSourceMutation is the positive control for assertSourceUntouched: it
// proves the comparison can detect a changed HEAD or a dirty worktree, so a
// green assertion is not vacuous.
func (f *singleShotFixture) touchSourceMutation(t *testing.T) {
	t.Helper()
	probe := filepath.Join(f.root, "ss-mutation-probe")
	singleShotWrite(t, probe, "dirty\n", 0600)
	if got := f.snapshotSource(t); got == f.repoBefore {
		t.Fatal("source-untouched comparison missed a dirty operator checkout")
	}
	if err := os.Remove(probe); err != nil {
		t.Fatal(err)
	}
	if got := f.snapshotSource(t); got != f.repoBefore {
		t.Fatalf("source-untouched comparison did not recover: %q", got)
	}
}

func (f *singleShotFixture) assertSourceUntouched(t *testing.T) {
	t.Helper()
	if got := f.snapshotSource(t); got != f.repoBefore {
		t.Fatalf("operator checkout changed:\nbefore=%q\nafter=%q", f.repoBefore, got)
	}
}

// prepareStore runs weft-local's fresh schema and migrations before the first
// CLI mutation starts its command timer. The opener cannot cancel fresh DDL,
// so run it in a child we can stop and reap before fixture cleanup.
func (f *singleShotFixture) prepareStore(t *testing.T) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	budget := cliIdleLimit
	if deadline, ok := t.Deadline(); ok {
		// Reserve at least half the remaining test time for the scenario.
		budget = min(budget, time.Until(deadline)/2)
	}
	ctx, cancel := context.WithTimeout(t.Context(), budget)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, initStoreArg, f.db, f.root)
	cmd.Dir, cmd.Env = f.root, f.env
	if out, err := cmd.CombinedOutput(); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		t.Fatalf("prepare weft-local store (budget %s): %v\n%s", budget, err, out)
	}
}

func (f *singleShotFixture) seed(t *testing.T) {
	t.Helper()
	projectRaw := f.must(t, "projects", "create", "--name", "single-shot capstone")
	var project map[string]any
	if err := json.Unmarshal([]byte(projectRaw), &project); err != nil {
		t.Fatalf("project create JSON: %v\n%s", err, projectRaw)
	}
	var ok bool
	f.project, ok = project["id"].(string)
	if !ok || f.project == "" {
		t.Fatalf("project create returned no nonempty string id: %s", projectRaw)
	}
	description := "Edit result.txt and commit the change on the current branch."
	// Path-free on purpose: the happy path asserts a path-free acceptance check
	// (its evaluated pass comes from verification). Naming any file here,
	// root-level included, makes the check compare it; the arm that needs a
	// compared path sets its own criteria.
	criteria := "The fixture result is recorded and committed"
	if f.mode == "no-change" {
		description = "Investigate result.txt and report whether the committed content already satisfies the request."
		criteria = "A structured no-change report naming the reason and the checks performed"
	}
	taskRaw := f.must(t, "tasks", "create",
		"--project-id", f.project,
		"--name", "single-shot fixture work",
		"--description", description,
		"--acceptance-criteria", criteria)
	var task map[string]any
	if err := json.Unmarshal([]byte(taskRaw), &task); err != nil {
		t.Fatalf("task create JSON: %v\n%s", err, taskRaw)
	}
	f.task, ok = task["id"].(string)
	if !ok || f.task == "" {
		t.Fatalf("task create returned no nonempty string id: %s", taskRaw)
	}
}

func (f *singleShotFixture) run(t assertionContext, args ...string) (string, string, int) {
	t.Helper()
	cmd, stop := f.command(t.Context(), args...)
	err := cmd.Run()
	stop()
	return cmd.result(t, err)
}

func (f *singleShotFixture) dispatchArgs() []string {
	return []string{"tasks", "dispatch", f.task, "--placement", "adhoc",
		"--executor", "pi", "--model", "fixture-model", "--root", f.root}
}

func (f *singleShotFixture) must(t assertionContext, args ...string) string {
	t.Helper()
	out, stderr, code := f.run(t, args...)
	if code != 0 {
		t.Fatalf("CLI %v exit=%d:\n%s\n%s", args, code, out, stderr)
	}
	return out
}

func (f *singleShotFixture) object(t assertionContext, args ...string) map[string]any {
	t.Helper()
	raw := f.must(t, args...)
	var value map[string]any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		t.Fatalf("CLI %v JSON: %v\n%s", args, err, raw)
	}
	return value
}

// copyTree is a plain recursive copy: the provisioned checkout must be a real
// working tree built from the template, never a directory symlink.
func copyTree(src, dst string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0700); err != nil {
		return err
	}
	for _, entry := range entries {
		s := filepath.Join(src, entry.Name())
		d := filepath.Join(dst, entry.Name())
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if err := copyTree(s, d); err != nil {
				return err
			}
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(s)
			if err != nil {
				return err
			}
			if err := os.Symlink(target, d); err != nil {
				return err
			}
			continue
		}
		data, err := os.ReadFile(s)
		if err != nil {
			return err
		}
		if err := os.WriteFile(d, data, info.Mode().Perm()); err != nil { // #nosec G703 -- source and destination are both t.TempDir roots.
			return err
		}
	}
	return nil
}
