//go:build darwin || linux

package cli_singleshot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/testutil/bundledcache"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

const singleShotWorkflow = `process: {name: single-shot-fixture}
initial: work_a
states:
 - {name: work_a, executor_action: implement}
 - {name: work_b, executor_action: implement}
 - {name: in_progress}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: work_a, to: [work_b]}
 - {from: work_b, to: [done]}
 - {from: done, to: [in_progress]}
 - {from: in_progress, to: [done]}
gate_bindings:
 - {transition: {from: work_a, to: work_b}, gate: acceptance_check, auto: true}
 - {transition: {from: work_b, to: done}, gate: acceptance_check, auto: true}
gates: {acceptance_check: {}}
`

type singleShotFixture struct {
	root, home, runtime, bin, db, evidence, cache string
	env                                           []string
	task                                          string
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
func singleShotGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "commit.gpgsign=false", "-c", "maintenance.auto=false", "-C", root}, args...)...)
	cmd.Env = singleShotEnv(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, raw)
	}
	return strings.TrimSpace(string(raw))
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

func singleShotPrivateDir(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func newSingleShotFixture(t *testing.T, domain bool) *singleShotFixture {
	t.Helper()
	f := &singleShotFixture{
		root: t.TempDir(), home: singleShotPrivateDir(t, "home"), runtime: singleShotPrivateDir(t, "runtime"),
		bin: t.TempDir(), evidence: t.TempDir(), cache: t.TempDir(),
	}
	f.root = singleShotGitRoot(t, f.root)
	f.db = filepath.Join(f.root, ".weft", "sdlc.db")
	config := "{}"
	if !domain {
		config = `{"plugins_disabled":["weft-local"]}`
	}
	singleShotWrite(t, filepath.Join(f.root, ".weft", "config.json"), config, 0600)
	singleShotWrite(t, filepath.Join(f.root, ".gitignore"), ".weft/*.db*\n", 0600)
	singleShotWrite(t, filepath.Join(f.root, "result.txt"), "base\n", 0600)
	if domain {
		singleShotWrite(t, filepath.Join(f.root, ".weft", "process.yaml"), singleShotWorkflow, 0600)
	}
	singleShotWrite(t, filepath.Join(f.bin, "pi"), `#!/bin/sh
set -eu
cat > "$SS_EVIDENCE/prompt"
printf '%s\n' "$PWD" >> "$SS_EVIDENCE/roots"
printf '%s\n' "$*" >> "$SS_EVIDENCE/args"
printf 'api=%s\nworker=%s\n' "${WEFT_API_URL+present}" "${WEFT_WORKER_API_URL+present}" >> "$SS_EVIDENCE/api-urls"
if [ "${SS_SIGNAL:-}" = yes ]; then
 printf '%s\n' "$$" > "$SS_EVIDENCE/leader"
 printf dirty > dirty-fixture
 /bin/sh -c 'printf "%s\n" "$$" > "$SS_EVIDENCE/child"; sleep 60 & printf "%s\n" "$!" > "$SS_EVIDENCE/grandchild"; wait' &
 wait
else
 printf 'fixture stage\n' >> result.txt
 git add result.txt
 git -c maintenance.auto=false -c commit.gpgsign=false -c user.name=Fixture -c user.email=fixture@example.invalid commit -qm fixture
`+executortest.PiStreamScript(executortest.PiSuccess("fixture complete"))+`fi
`, 0700)
	for _, name := range []string{"osascript", "notify-send", "security"} {
		singleShotWrite(t, filepath.Join(f.bin, name), "#!/bin/sh\nprintf '%s\\n' \"$0 $*\" >> \"$SS_EVIDENCE/credential-or-notifier\"\nexit 1\n", 0700)
	}
	e2eutil.WriteDaemonConfig(t, f.root, "executors: [{name: pi, adapter: pi, max_concurrent: 1, env_allowlist: [PATH, TMPDIR, LANG, LC_ALL, TERM, SS_EVIDENCE, SS_SIGNAL]}]\n")
	f.env = e2eutil.BuildTestEnv(f.home, "", "WEFT_HOME="+filepath.Join(f.home, ".weft"), "WEFT_RUNTIME_DIR="+f.runtime, "WEFT_BUNDLED_PLUGIN_CACHE="+f.cache, "PATH="+f.bin+string(os.PathListSeparator)+os.Getenv("PATH"), "SS_EVIDENCE="+f.evidence, "WEFT_WORKER_CREDENTIAL=", "WEFT_API_KEY=", "WEFT_API_TOKEN=", "WEFT_AUTH_TOKEN=", "WEFT_REFRESH_TOKEN=", "WEFT_PROJECT_ROOT=", "WEFT_WORKSPACE=", "WEFT_LOG_LEVEL=ERROR")
	f.env = singleShotEnv(f.env, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "WEFT_API_URL=http://127.0.0.1:1", "WEFT_WORKER_API_URL=http://127.0.0.1:1")
	singleShotGit(t, f.root, "init", "-q", "-b", "main")
	singleShotGit(t, f.root, "add", ".")
	singleShotGit(t, f.root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "base")
	if domain {
		raw := f.must(t, "plugin", "list", "-o", "json")
		if !strings.Contains(raw, `"name": "weft-local"`) || !strings.Contains(raw, `"source": "bundled"`) {
			t.Fatalf("fixture does not select bundled provider: %s", raw)
		}
		project := f.object(t, "projects", "create", "--name", "single-shot-fixture")
		task := f.object(t, "tasks", "create", "--project-id", project["id"].(string), "--name", "fixture work", "--description", "Two-stage local fixture", "--acceptance-criteria", "result.txt contains fixture stage")
		f.task = task["id"].(string)
	}
	return f
}
func singleShotShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func singleShotGitRoot(t *testing.T, path string) string {
	t.Helper()
	p, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func (f *singleShotFixture) command(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), e2eutil.HeadBinary(t, "singleShotFixture.command"), args...)
	cmd.Dir = f.root
	cmd.Env = f.env
	cmd.WaitDelay = time.Second
	return cmd
}
func (f *singleShotFixture) run(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, e2eutil.HeadBinary(t, "singleShotFixture.run"), args...)
	cmd.Dir = f.root
	cmd.Env = f.env
	cmd.WaitDelay = time.Second
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("CLI %v: %v", args, err)
		}
		code = exit.ExitCode()
	}
	return out.String(), stderr.String(), code
}
func (f *singleShotFixture) must(t *testing.T, args ...string) string {
	t.Helper()
	out, stderr, code := f.run(t, args...)
	if code != 0 {
		t.Fatalf("CLI %v exit=%d:\n%s\n%s", args, code, out, stderr)
	}
	return out
}
func (f *singleShotFixture) object(t *testing.T, args ...string) map[string]any {
	t.Helper()
	var value map[string]any
	if err := json.Unmarshal([]byte(f.must(t, args...)), &value); err != nil {
		t.Fatal(err)
	}
	return value
}
func (f *singleShotFixture) dispatchArgs() []string {
	return []string{"tasks", "dispatch", f.task, "--placement", "adhoc", "--executor", "pi", "--model", "fixture-model", "--root", f.root}
}
func singleShotTerminal(t *testing.T, out string, code int, outcome string) {
	t.Helper()
	count := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "outcome=") {
			count++
			if !strings.Contains(line, fmt.Sprintf("outcome=%s exit_code=%d", outcome, code)) {
				t.Errorf("terminal mismatch: %s", line)
			}
		}
	}
	if count != 1 {
		t.Errorf("terminal count=%d output=%s", count, out)
	}
}
func (f *singleShotFixture) assertResult(t *testing.T, out, before string, calls int) {
	t.Helper()
	singleShotTerminal(t, out, 0, "completed")
	raw, err := os.ReadFile(filepath.Join(f.evidence, "roots"))
	if err != nil {
		t.Fatal(err)
	}
	roots := strings.Fields(string(raw))
	if len(roots) != calls {
		t.Fatalf("engine invocations=%v", roots)
	}
	for _, root := range roots {
		if root == f.root {
			t.Fatal("engine ran in source checkout")
		}
		runtimeRoot, err := os.OpenRoot(f.runtime)
		if err != nil {
			t.Fatal(err)
		}
		rel, err := filepath.Rel(singleShotGitRoot(t, f.runtime), root)
		if err != nil {
			_ = runtimeRoot.Close()
			t.Fatal(err)
		}
		_, statErr := runtimeRoot.Stat(rel)
		_ = runtimeRoot.Close()
		if !os.IsNotExist(statErr) {
			t.Fatalf("completed worktree not removed or outside owned runtime: %s %v", root, statErr)
		}
	}
	if singleShotGit(t, f.root, "rev-parse", "HEAD") != before {
		t.Fatal("source HEAD changed")
	}
	args, err := os.ReadFile(filepath.Join(f.evidence, "args"))
	if err != nil || !strings.Contains(string(args), "fixture-model") {
		t.Fatalf("model not forwarded: %s %v", args, err)
	}
	for _, field := range []string{"result=validated", "repository=", "ref=", "base=", "head="} {
		if !strings.Contains(out, field) {
			t.Errorf("missing %s: %s", field, out)
		}
	}
	refs := singleShotGit(t, f.root, "for-each-ref", "--format=%(refname)", "refs/heads")
	if len(strings.Fields(refs)) < 2 {
		t.Fatalf("no retained result branch: %s", refs)
	}
	for _, ref := range strings.Fields(refs) {
		if ref != "refs/heads/master" && ref != "refs/heads/main" {
			if !strings.Contains(singleShotGit(t, f.root, "show", ref+":result.txt"), "fixture stage") {
				t.Fatalf("result branch lost content: %s", ref)
			}
		}
	}
}

// Observe the real bundled runtime through a byte-preserving launcher. Its
// executable bytes and protocol implementation are unchanged.
func (f *singleShotFixture) captureProvider(t *testing.T) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(bundledcache.OverrideRoot(f.cache), "weft-local", "*", "plugin.yaml"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("materialized runtime: %v %v", matches, err)
	}
	dest := filepath.Join(f.home, ".weft", "plugins", "weft-local")
	if err := os.CopyFS(dest, os.DirFS(filepath.Dir(matches[0]))); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dest, "bin", "weft-local")
	bytesBefore, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	real := binary + ".real"
	if err := os.Rename(binary, real); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(real, 0700); err != nil {
		t.Fatal(err)
	}
	singleShotWrite(t, binary, "#!/bin/sh\ntee "+singleShotShellQuote(filepath.Join(f.evidence, "requests"))+" | \"$(dirname \"$0\")/weft-local.real\"\n", 0700)
	bytesAfter, err := os.ReadFile(real)
	if err != nil || sha256.Sum256(bytesBefore) != sha256.Sum256(bytesAfter) {
		t.Fatal("bundled runtime bytes changed")
	}
	t.Logf("observed bundled runtime sha256=%x", sha256.Sum256(bytesAfter))
}
func (f *singleShotFixture) assertNoPool(t *testing.T) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.evidence, "requests"))
	if err != nil {
		t.Fatal(err)
	}
	methods := map[string]int{}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var req struct {
			Method string `json:"method"`
		}
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			t.Fatal(err)
		}
		methods[req.Method]++
	}
	if methods["task_adhoc_reserve"] == 0 {
		t.Fatalf("RPC absence oracle has no positive ad hoc control: %v", methods)
	}
	for _, method := range []string{"worker_register", "worker_lease", "worker_mint_credential", "worker_acquire", "worker_poll", "enqueue", "lease_acquire"} {
		if methods[method] != 0 {
			t.Errorf("worker-pool call %s=%d", method, methods[method])
		}
	}
	for _, dir := range []string{filepath.Join(f.runtime, "workers"), filepath.Join(f.home, ".weft", "workers")} {
		entries, err := os.ReadDir(dir)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if entry.Type()&os.ModeNamedPipe == 0 {
				t.Errorf("worker registration artifact: %s", entry.Name())
			}
		}
	}
}
func TestCLISingleShotDispatch(t *testing.T) {
	t.Run("stdout-dev-null", func(t *testing.T) {
		f := newSingleShotFixture(t, true)
		null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = null.Close() }()
		cmd := f.command(t, f.dispatchArgs()...)
		var stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = null, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("dispatch with stdout redirected to /dev/null: %v; stderr=%s", err, stderr.String())
		}
		if want := strings.Repeat("fixture complete\n", 2); stderr.String() != want {
			t.Errorf("completed dispatch stderr=%q; want engine output %q", stderr.String(), want)
		}
		if status := f.object(t, "tasks", "get", "--task-id", f.task)["status"]; status != "done" {
			t.Fatalf("redirected task status=%v want done", status)
		}
	})
	for _, observe := range []bool{false, true} {
		name := "bundled"
		if observe {
			name = "observed"
		}
		t.Run(name, func(t *testing.T) {
			f := newSingleShotFixture(t, true)
			if observe {
				f.captureProvider(t)
			}
			before := singleShotGit(t, f.root, "rev-parse", "HEAD")
			out, stderr, code := f.run(t, f.dispatchArgs()...)
			if code != 0 {
				t.Fatalf("dispatch exit=%d:\n%s\n%s", code, out, stderr)
			}
			f.assertResult(t, out, before, 2)
			if observe {
				f.assertNoPool(t)
			}
			for _, state := range []string{"work_a", "work_b", "done"} {
				if !strings.Contains(out, "state=\""+state+"\"") {
					t.Errorf("missing state %s: %s", state, out)
				}
			}
			if strings.Count(out, `gate="acceptance_check"`) != 2 || strings.Count(out, "outcome=passed") != 2 {
				t.Errorf("gate stream mismatch: %s", out)
			}
			// Completion needs an evaluated pass: the criteria name result.txt.
			if strings.Contains(out, "acceptance_paths_not_evaluated") {
				t.Errorf("acceptance check compared no named path: %s", out)
			}
			if status := f.object(t, "tasks", "get", "--task-id", f.task)["status"]; status != "done" {
				t.Fatalf("process completion status=%v want done", status)
			}

			queue := f.object(t, "tasks", "list_queue", "--task-id", f.task, "--all-projects")
			if items, ok := queue["items"].([]any); !ok || len(items) != 0 {
				t.Fatalf("ad hoc created queue rows: %v", queue)
			}
		})
	}
}

func TestCLISingleShotOutcomes(t *testing.T) {
	for _, tc := range []struct {
		policy, outcome string
		code            int
	}{{"fail", "gate_refused", 1}, {"escalate", "escalated", 3}} {
		t.Run(tc.policy, func(t *testing.T) {
			f := newSingleShotFixture(t, true)
			workflow := strings.ReplaceAll(singleShotWorkflow, "gate: acceptance_check, auto: true", "gate: fixture_unavailable, auto: true, allow_unresolved: fixture intentionally has no callable provider, on_unavailable: "+tc.policy)
			workflow = strings.ReplaceAll(workflow, "gates: {acceptance_check: {}}", "gates: {fixture_unavailable: {}}")
			singleShotWrite(t, filepath.Join(f.root, ".weft", "process.yaml"), workflow, 0600)
			singleShotGit(t, f.root, "add", ".")
			singleShotGit(t, f.root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "fixture gate policy")
			out, stderr, code := f.run(t, f.dispatchArgs()...)
			if code != tc.code {
				t.Fatalf("outcome exit=%d want=%d:\n%s\n%s", code, tc.code, out, stderr)
			}
			singleShotTerminal(t, out, tc.code, tc.outcome)
			if !strings.Contains(out, "policy="+tc.policy) || !strings.Contains(out, "no_verdict=true") {
				t.Fatalf("gate refusal/escalation hidden: %s", out)
			}
		})
	}
}
func TestCLISingleShotOfflineDisabledCloud(t *testing.T) {
	for _, disabled := range []bool{false, true} {
		t.Run(fmt.Sprint(disabled), func(t *testing.T) {
			f := newSingleShotFixture(t, true)
			f.captureProvider(t)
			var calls atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				http.Error(w, "fixture control plane unavailable", http.StatusServiceUnavailable)
			}))
			defer server.Close()
			response, err := http.Get(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			if calls.Swap(0) != 1 {
				t.Fatal("network witness positive control failed")
			}
			if disabled {
				cloud := filepath.Join(f.home, ".weft", "plugins", "fixture-cloud")
				singleShotWrite(t, filepath.Join(cloud, "plugin.yaml"), "name: fixture-cloud\nversion: 1.0.0\ntransport: stdio\nbinary: bin/cloud\nconsumes_credentials: true\ncomponents:\n  daemon:\n    enabled: true\n    capabilities:\n      - name: daemon:worker-operator\n        category: worker\n        trust: cloud\n", 0600)
				singleShotWrite(t, filepath.Join(cloud, "bin", "cloud"), "#!/bin/sh\necho invoked >> "+singleShotShellQuote(filepath.Join(f.evidence, "cloud-start"))+"\nexit 1\n", 0700)
				singleShotWrite(t, filepath.Join(f.root, ".weft", "config.json"), `{"plugins_disabled":["fixture-cloud"]}`, 0600)
				probe := exec.CommandContext(t.Context(), filepath.Join(cloud, "bin", "cloud"))
				if _, err := probe.CombinedOutput(); err == nil {
					t.Fatal("cloud startup tripwire did not refuse")
				}
				if _, err := os.Stat(filepath.Join(f.evidence, "cloud-start")); err != nil {
					t.Fatal("cloud startup witness positive control missing")
				}
				if err := os.Remove(filepath.Join(f.evidence, "cloud-start")); err != nil {
					t.Fatal(err)
				}
				inventory := f.must(t, "plugin", "list", "-o", "json")
				var entries []struct{ Name, Status string }
				if err := json.Unmarshal([]byte(inventory), &entries); err != nil {
					t.Fatal(err)
				}
				found := false
				for _, entry := range entries {
					if entry.Name == "fixture-cloud" && entry.Status == "disabled" {
						found = true
					}
				}
				if !found {
					t.Fatalf("installed cloud fixture is not disabled: %s", inventory)
				}
				singleShotGit(t, f.root, "add", ".")
				singleShotGit(t, f.root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "disabled cloud fixture")
			}
			second := f.object(t, "tasks", "create", "--project-id", f.object(t, "tasks", "get", "--task-id", f.task)["project_id"].(string), "--name", "second fixture", "--acceptance-criteria", "result.txt contains fixture stage")["id"].(string)
			credentialReads := f.credentialWitness(t)
			before := singleShotGit(t, f.root, "rev-parse", "HEAD")
			for _, url := range []string{"http://127.0.0.1:1", server.URL} {
				iteration := *f
				iteration.env = singleShotEnv(f.env, "WEFT_API_URL="+url, "WEFT_WORKER_API_URL="+url)
				if url == server.URL {
					iteration.task = second
				}
				out, stderr, code := iteration.run(t, iteration.dispatchArgs()...)
				if code != 0 {
					t.Fatalf("offline dispatch exit=%d: %s\n%s", code, out, stderr)
				}
				if strings.Contains(out, "acceptance_paths_not_evaluated") {
					t.Fatalf("offline dispatch acceptance check compared no named path: %s", out)
				}
				// The evidence file accumulates both invocations of each completed workflow.
				expected := 2
				if url == server.URL {
					expected = 4
				}
				f.assertResult(t, out, before, expected)
				f.assertNoPool(t)
				observed, err := os.ReadFile(filepath.Join(f.evidence, "api-urls"))
				if err != nil || string(observed) != strings.Repeat("api=\nworker=\n", 2) {
					t.Fatalf("engine URL witness=%q error=%v; want both routing variables absent in both workflow states", observed, err)
				}
				if err := os.Remove(filepath.Join(f.evidence, "api-urls")); err != nil {
					t.Fatal(err)
				}
			}
			if credentialReads.Load() != 0 {
				t.Errorf("foreground credential file reads=%d", credentialReads.Load())
			}
			if calls.Load() != 0 {
				t.Errorf("foreground called control plane %d times", calls.Load())
			}
			for _, name := range []string{"cloud-start", "credential-or-notifier"} {
				if raw, err := os.ReadFile(filepath.Join(f.evidence, name)); err == nil {
					t.Errorf("unexpected %s: %s", name, raw)
				} else if !os.IsNotExist(err) {
					t.Fatal(err)
				}
			}
		})
	}
}
