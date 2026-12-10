//go:build darwin || linux

package processtest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

const landRef = "refs/heads/main"

const landProcess = `process:
  name: fixture
  version: "1.0"
states:
  - name: open
  - name: closed
    terminal: true
    terminal_kind: success
initial: open
transitions:
  - from: open
    to: [closed]
gate_bindings:
  - transition: {from: open, to: closed}
    gate: verification
    auto: true
gates:
  verification: {}
verification:
  commands:
    - ["/bin/sh", "./check.sh"]
`

type landFixtureItem struct {
	Key       string                    `json:"key"`
	Source    daemonproto.GitLandSource `json:"source"`
	Manual    map[string]string         `json:"manual"`
	ReviewRef string                    `json:"review_ref"`
}

type landFixture struct {
	t                                                                 *testing.T
	dir, root, target, home, initial, competing, base, manifest, path string
	items                                                             []landFixtureItem
}

func newLandFixture(t *testing.T, scenario string) *landFixture {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &landFixture{t: t, dir: dir, root: filepath.Join(dir, "source"), target: filepath.Join(dir, "target"),
		home: filepath.Join(dir, "home"), manifest: filepath.Join(dir, "queue.json"), path: os.Getenv("PATH"), items: make([]landFixtureItem, 0)}
	f.write("source/.weft/process.yaml", landProcess, 0600)
	f.write("source/check.sh", "test ! -f incompatible || test ! -f alpha\n", 0600)
	f.write("source/shared", "base\n", 0600)
	f.write("home/.gitconfig", "", 0600)
	cliFixtureGit(t, f.root, "init", "-q", "-b", "operator")
	cliFixtureGit(t, f.targetDir(), "init", "-q", "--bare")
	f.git("config", "user.email", "land-test@example.invalid")
	f.git("config", "user.name", "Land Fixture")
	f.commit("base")
	f.base = f.git("rev-parse", "HEAD")
	for _, name := range []string{"alpha", "beta", "gamma"} {
		if scenario == "empty" {
			break
		}
		ref := "result-" + name
		f.git("checkout", "-qb", ref, f.base)
		f.write("source/"+name, name+"\n", 0600)
		if scenario == "conflict" && name != "gamma" {
			f.write("source/shared", name+"\n", 0600)
		}
		f.commit(name)
		f.items = append(f.items, landFixtureItem{name, daemonproto.GitLandSource{
			Repository: f.root, Ref: "refs/heads/" + ref, BaseOID: f.base, HeadOID: f.git("rev-parse", "HEAD"),
		}, map[string]string{"engine": "fixture", "session_ref": "session-" + name}, "review-" + name})
	}
	f.git("checkout", "-qb", "seed", f.base)
	f.write("source/target-only", "seed\n", 0600)
	if scenario == "red" {
		f.write("source/incompatible", "new input\n", 0600)
	}
	f.commit("initial target")
	f.initial = f.git("rev-parse", "HEAD")
	f.git("push", "-q", f.target, "HEAD:"+landRef)
	f.write("source/concurrent", "other writer\n", 0600)
	f.commit("concurrent update")
	f.competing = f.git("rev-parse", "HEAD")
	f.git("push", "-q", f.target, "HEAD:refs/heads/competing")
	f.git("checkout", "-q", "operator")
	raw, err := json.Marshal(map[string]any{"version": 1,
		"scope":        daemonproto.GitLandScope{Project: f.root, Repository: f.target, TargetRef: landRef},
		"git_provider": "weft-local", "verification_provider": "weft-local", "items": f.items})
	if err != nil {
		t.Fatal(err)
	}
	f.write("queue.json", string(raw), 0600)
	if scenario == "move" || scenario == "mismatch" {
		f.installGitWitness(scenario)
	}
	return f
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

func (f *landFixture) installGitWitness(scenario string) {
	f.t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		f.t.Fatal(err)
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	setup := fmt.Sprintf("#!/bin/sh\nset -eu\nreal=%s\ntarget=%s\ninitial=%s\ncompeting=%s\nref=%s\n", quote(git), quote(f.target), quote(f.initial), quote(f.competing), quote(landRef))
	var fault string
	switch scenario {
	case "move":
		fault = `
if [ "$PWD" = "$target" ]; then
  case " $* " in
    *" update-ref --stdin "*) "$real" -C "$target" update-ref "$ref" "$competing" ;;
  esac
fi
`
	case "mismatch":
		fault = `
case " $* " in
  *" rev-parse --verify "*"^{tree} "*)
    live=$("$real" -C "$target" rev-parse "$ref")
    if [ "$live" != "$initial" ]; then
      for arg do
        if [ "$arg" = "$live^{tree}" ]; then
          exec "$real" -C "$target" rev-parse "$initial^{tree}"
        fi
      done
    fi
    ;;
esac
`
	}
	f.write("bin/git", setup+fault+"exec \"$real\" \"$@\"\n", 0700)
	f.path = filepath.Join(f.dir, "bin") + string(os.PathListSeparator) + f.path
}

func landCLIHost(t *testing.T) string {
	t.Helper()
	return cliartifact.SharedHost(t)
}

func (f *landFixture) cli(args ...string) execproc.Result {
	f.t.Helper()
	var env []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "WEFT_") || strings.HasPrefix(key, "GIT_") || key == "HOME" || key == "PATH" {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, "HOME="+f.home, "PATH="+f.path, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"WEFT_NO_KEYCHAIN=1", "WEFT_BUNDLED_PLUGIN_CACHE="+filepath.Join(f.dir, "bundled"))
	// The fixture starts only this foreground host. execproc bounds and joins
	// it, and the host joins its stdio providers before returning.
	return execproc.Run(f.t.Context(), execproc.Spec{
		Binary: landCLIHost(f.t), Dir: f.dir, Args: args, Env: runtimeenv.WorkerEnv(env), ReplaceEnv: true,
		Timeout: 90 * time.Second, WaitDelay: 2 * time.Second,
	})
}

type landFixtureReport struct {
	QueueID string `json:"queue_id"`
	Outcome string `json:"outcome"`
	Exit    int    `json:"exit_code"`
	Reason  string `json:"reason"`
	Items   []struct {
		Key           string `json:"key"`
		State         string `json:"state"`
		Reason        string `json:"reason"`
		VerifiedTree  string `json:"verified_tree_oid"`
		ObservedTree  string `json:"observed_tree_oid"`
		AppliedCommit string `json:"applied_commit_oid"`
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
	if strings.Count(entries, "worktree ") != 1 || f.git("for-each-ref", "refs/weft/land") != "" ||
		f.git("status", "--porcelain") != "" || f.git("rev-parse", "HEAD") != f.base {
		f.t.Fatalf("landing left changes or scratch worktrees: %s", entries)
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
