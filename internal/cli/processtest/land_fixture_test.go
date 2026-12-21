//go:build darwin || linux

package processtest

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/landqueue"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

const landRef = "refs/heads/main"

const landProcess = `process:
  name: fixture
  version: "1.0"
states:
  - name: todo
  - name: claimed
  - name: in_progress
  - name: completed
    terminal: true
    terminal_kind: success
initial: todo
transitions:
  - from: todo
    to: [claimed]
  - from: claimed
    to: [in_progress]
  - from: in_progress
    to: [completed]
gate_bindings:
  - transition: {from: in_progress, to: completed}
    gate: verification
    auto: true
gates:
  verification: {}
verification:
  commands:
    - ["/bin/sh", "./check.sh"]
`

type landFixture struct {
	budgetStop                                       bool
	reviewStop                                       bool
	inbox                                            string
	deliveries                                       map[string]string
	t                                                *testing.T
	dir, root, target, home, initial, base, manifest string
	items                                            []landqueue.Item
}

func newLandFixture(t *testing.T, scenario string) *landFixture {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &landFixture{t: t, dir: dir, root: filepath.Join(dir, "source"), target: filepath.Join(dir, "target"),
		home: filepath.Join(dir, "home"), manifest: filepath.Join(dir, "queue.json"), items: make([]landqueue.Item, 0)}
	f.write("source/.weft/process.yaml", landProcess, 0600)
	// Match the initialized project's treatment of the store files and permanent lock.
	f.write("source/.gitignore", ".weft/*.db*\n/.weft/project-store.lock\n", 0600)
	f.budgetStop = scenario == "budget-stop"
	f.reviewStop = scenario == "review-stop" || f.budgetStop
	if scenario == "attested" || f.reviewStop {
		f.deliveries = make(map[string]string)
		f.write("source/check.sh", `set -eu
test "$(cat target-only)" = seed
test "$(cat alpha)" = alpha
if test -e beta; then test "$(cat beta)" = beta; fi
`, 0600)
	} else {
		f.write("source/check.sh", "exit 0\n", 0600)
	}
	f.write("home/.gitconfig", "", 0600)
	cliFixtureGit(t, f.root, "init", "-q", "-b", "operator")
	cliFixtureGit(t, f.targetDir(), "init", "-q", "--bare")
	f.git("config", "user.email", "land-test@example.invalid")
	f.git("config", "user.name", "Land Fixture")
	f.commit("base")
	f.base = f.git("rev-parse", "HEAD")
	addResult := func(name string) {
		branch := "result-" + name
		f.git("checkout", "-qb", branch, f.base)
		f.write("source/"+name, name+"\n", 0600)
		f.commit(name)
		f.items = append(f.items, landqueue.Item{Key: name, Source: daemonproto.GitLandSource{
			Repository: filepath.Join(f.root, ".git"), Ref: "refs/heads/" + branch, BaseOID: f.base, HeadOID: f.git("rev-parse", "HEAD"),
		}})
	}
	if scenario != "empty" {
		addResult("alpha")
	}
	if scenario == "attested" {
		addResult("beta")
	}
	f.git("checkout", "-qb", "seed", f.base)
	f.write("source/target-only", "seed\n", 0600)
	f.commit("initial target")
	f.initial = f.git("rev-parse", "HEAD")
	cliFixtureGit(t, f.target, "fetch", "-q", "--no-tags", f.root, "HEAD:"+landRef)
	f.git("checkout", "-q", "operator")
	switch scenario {
	case "manual":
		f.items[0].Manual = &landqueue.ManualReference{Engine: "fixture", SessionRef: "manual-fixture-session"}
		f.items[0].ReviewRef = "manual-fixture-review"
	case "empty":
	default:
		f.recordEvidence()
	}
	f.writeManifest()
	return f
}

func (f *landFixture) writeManifest() {
	f.t.Helper()
	raw, err := json.Marshal(map[string]any{"version": 1,
		"scope":        daemonproto.GitLandScope{Project: f.root, Repository: f.target, TargetRef: landRef},
		"git_provider": "weft-local", "verification_provider": "weft-local", "items": f.items})
	if err != nil {
		f.t.Fatal(err)
	}
	f.write("queue.json", string(raw), 0600)
}

func (f *landFixture) targetDir() string {
	f.t.Helper()
	if err := os.MkdirAll(f.target, 0700); err != nil {
		f.t.Fatal(err)
	}
	return f.target
}

func (f *landFixture) write(path, contents string, mode os.FileMode) {
	f.t.Helper()
	path = filepath.Join(f.dir, path)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), mode); err != nil {
		f.t.Fatal(err)
	}
}

func (f *landFixture) git(args ...string) string {
	f.t.Helper()
	return cliFixtureGit(f.t, f.root, args...)
}

func (f *landFixture) commit(message string) {
	f.t.Helper()
	f.git("add", "-A")
	f.git("commit", "-qm", message)
}

func landCLIHost(t *testing.T) string {
	t.Helper()
	return cliartifact.SharedHost(t)
}

func (f *landFixture) environment() []string {
	var env []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "WEFT_") || strings.HasPrefix(key, "GIT_") || key == "HOME" {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, "HOME="+f.home, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"WEFT_NO_KEYCHAIN=1", "WEFT_BUNDLED_PLUGIN_CACHE="+filepath.Join(f.dir, "bundled"))
	return runtimeenv.WorkerEnv(env)
}

func (f *landFixture) cli(args ...string) execproc.Result {
	f.t.Helper()
	return f.cliFrom(f.dir, args...)
}

func (f *landFixture) cliFrom(dir string, args ...string) execproc.Result {
	f.t.Helper()
	// The fixture starts only this foreground host. execproc bounds and joins
	// it, and the host joins its stdio providers before returning.
	return execproc.Run(f.t.Context(), execproc.Spec{
		Binary: landCLIHost(f.t), Dir: dir, Args: args, Env: f.environment(), ReplaceEnv: true,
		Timeout: 90 * time.Second, WaitDelay: 2 * time.Second,
	})
}

type landFixtureReport struct {
	QueueID      string             `json:"queue_id"`
	Outcome      string             `json:"outcome"`
	Exit         int                `json:"exit_code"`
	Reason       string             `json:"reason"`
	BlockingItem string             `json:"blocking_item"`
	Failure      *landqueue.Failure `json:"failure"`
	Items        []struct {
		Key    string `json:"key"`
		State  string `json:"state"`
		Reason string `json:"reason"`
	} `json:"items"`
}

func (f *landFixture) run(wantExit int, outcome, reason string) landFixtureReport {
	f.t.Helper()
	result := f.cli("land", "--root", f.root, "--queue", f.manifest)
	var report landFixtureReport
	if err := json.Unmarshal(bytes.TrimSpace([]byte(result.Stdout)), &report); err != nil {
		f.t.Fatalf("land must issue one JSON report: %v (exit %d, stderr %s, stdout %s)", err, result.ExitCode, result.Stderr, result.Stdout)
	}
	if result.ExitCode != wantExit || report.Exit != wantExit || report.Outcome != outcome || report.Reason != reason || report.QueueID == "" {
		f.t.Fatalf("land outcome: want %s/%d/%s, got process %d, %s (stderr %s)", outcome, wantExit, reason, result.ExitCode, result.Stdout, result.Stderr)
	}
	return report
}

func (f *landFixture) assertClean() {
	f.t.Helper()
	entries := f.git("worktree", "list", "--porcelain")
	if strings.Count(entries, "worktree ") != 1 {
		f.t.Errorf("expected only the source worktree, got:\n%s", entries)
	}
	if refs := f.git("for-each-ref", "refs/weft/land"); refs != "" {
		f.t.Errorf("landing left scratch refs:\n%s", refs)
	}
	if status := f.git("status", "--porcelain", "--untracked-files=all"); status != "" {
		f.t.Errorf("source checkout is dirty:\n%s", status)
	}
	if head := f.git("rev-parse", "HEAD"); head != f.base {
		f.t.Errorf("source HEAD = %s, want base %s", head, f.base)
	}
	for _, item := range f.items {
		if got := f.git("rev-parse", item.Source.Ref); got != item.Source.HeadOID {
			f.t.Fatalf("source %s moved: %s", item.Key, got)
		}
	}
}

func (f *landFixture) targetOID() string {
	f.t.Helper()
	return cliFixtureGit(f.t, f.target, "rev-parse", landRef)
}
