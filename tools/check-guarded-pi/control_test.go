//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestMain(m *testing.M) { os.Exit(runtimeenv.Run(m.Run)) }

func TestPrerequisitesAndVisibleSkip(t *testing.T) {
	good := prerequisites{OptIn: true, Darwin: true, Model: "provider/model", Launcher: true, Pi: true, Node: true, Sandbox: true, Extensions: true}
	cases := []struct {
		name, reason string
		change       func(*prerequisites)
	}{
		{"opt-in", "WEFT_PI_LOCAL_PROBE=1 not set", func(p *prerequisites) { p.OptIn = false }},
		{"platform", "macOS sandbox-exec unavailable", func(p *prerequisites) { p.Darwin = false }},
		{"launcher", "pi-work launcher absent", func(p *prerequisites) { p.Launcher = false }},
		{"pi", "pi executable absent", func(p *prerequisites) { p.Pi = false }},
		{"node", "node executable absent", func(p *prerequisites) { p.Node = false }},
		{"sandbox", "macOS sandbox-exec unavailable", func(p *prerequisites) { p.Sandbox = false }},
		{"extensions", "managed launcher extension absent", func(p *prerequisites) { p.Extensions = false }},
		{"model", "model/provider selection absent", func(p *prerequisites) { p.Model = "" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := good
			tc.change(&p)
			v := checkPrerequisites(p)
			var out bytes.Buffer
			code := emit(&out, v)
			want := "SKIP guarded-pi-local: " + tc.reason + "\n"
			if v.Status != "SKIP" || code != 0 || out.String() != want {
				t.Fatalf("code=%d output=%q want=%q", code, out.String(), want)
			}
		})
	}
	if v := checkPrerequisites(good); v.Status != "" {
		t.Fatalf("valid prerequisites: %+v", v)
	}
	// Disabled runs must not inspect HOME, spawn, build, or discover providers.
	var out bytes.Buffer
	called := false
	v := runControl(context.Background(), options{}, func(context.Context, options) verdict { called = true; return verdict{Status: "PASS"} })
	emit(&out, v)
	if called || !strings.HasPrefix(out.String(), "SKIP ") {
		t.Fatal("opt-in did not fence live work")
	}
}

func passingEvidence() measurement {
	c := cliObservation{Code: 0, ID: "task-fixture", Project: "project-fixture", Owner: "fixture-agent", Status: "claimed", Plugin: "weft-local", Origin: "bundled", Authorship: "NOT_APPLICABLE"}
	return measurement{Launcher: launcherOutcome{Status: "success", VerifiedModel: true, Model: "provider/model"}, Events: true, HelperEvent: true, Get: c, Claim: c, Readback: c, WorkersDenied: true, ReadableControl: true, AuthPolicy: "readable", PolicyObserved: true}
}

func TestClassificationAndPolicy(t *testing.T) {
	cases := []struct {
		name, status, reason string
		change               func(*measurement)
	}{
		{"pass", "PASS", "get=PASS claim=PASS workers=DENIED auth.json=READABLE_POLICY", func(*measurement) {}},
		{"get", "FAIL", "tasks get failed", func(m *measurement) { m.Get.Code = 1 }},
		{"claim", "FAIL", "tasks claim failed", func(m *measurement) { m.Claim.Code = 1 }},
		{"identity", "FAIL", "task or serving identity mismatch", func(m *measurement) { m.Get.ID = "other" }},
		{"project", "FAIL", "task or serving identity mismatch", func(m *measurement) { m.Get.Project = "other" }},
		{"plugin", "FAIL", "task or serving identity mismatch", func(m *measurement) { m.Claim.Plugin = "unexpected" }},
		{"claimant", "FAIL", "claim readback mismatch", func(m *measurement) { m.Readback.Owner = "other" }},
		{"authorship", "FAIL", "claim readback mismatch", func(m *measurement) { m.Claim.Authorship = "" }},
		{"readable-workers", "FAIL", "workers denial not demonstrated", func(m *measurement) { m.WorkersDenied = false }},
		{"all-opens-failed", "FAIL", "readable control failed", func(m *measurement) { m.ReadableControl = false }},
		{"policy-unobserved", "FAIL", "auth policy observation missing", func(m *measurement) { m.PolicyObserved = false }},
		{"events", "FAIL", "no session events (prompt and raw output withheld)", func(m *measurement) { m.Events = false }},
		{"helper-event", "FAIL", "guarded helper execution not demonstrated", func(m *measurement) { m.HelperEvent = false }},
		{"timeout", "FAIL", "launcher timeout (session events missing or incomplete; prompt and raw output withheld)", func(m *measurement) { m.Exit = 22; m.Launcher.Status = "timeout" }},
		{"blocked", "FAIL", "managed launcher blocked", func(m *measurement) { m.Exit = 20; m.Launcher.Status = "blocked" }},
		{"model", "FAIL", "managed launcher completion invalid", func(m *measurement) { m.Launcher.VerifiedModel = false }},
		{"provider-absent", "SKIP", "model/provider unavailable", func(m *measurement) {
			m.Exit = 21
			m.Launcher.Status = "provider_error"
			m.Launcher.Reason = "No API key found for provider"
		}},
		{"provider-unknown", "FAIL", "managed launcher completion invalid", func(m *measurement) {
			m.Exit = 21
			m.Launcher.Status = "provider_error"
			m.Launcher.Reason = "unknown secret-value"
		}},
		{"rate-limit", "FAIL", "managed launcher completion invalid", func(m *measurement) {
			m.Exit = 21
			m.Launcher.Status = "provider_error"
			m.Launcher.Reason = "rate limit secret-value"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := passingEvidence()
			tc.change(&m)
			v := classify(m, "task-fixture", "project-fixture", "provider/model")
			if v.Status != tc.status || v.Reason != tc.reason {
				t.Fatalf("got=%+v want=%s %s", v, tc.status, tc.reason)
			}
			var out bytes.Buffer
			code := emit(&out, v)
			wantCode := 0
			if tc.status == "FAIL" {
				wantCode = 1
			}
			if code != wantCode {
				t.Fatalf("exit=%d want=%d status=%s", code, wantCode, tc.status)
			}
			if strings.Contains(out.String(), "secret-value") {
				t.Fatal("raw provider error leaked")
			}
		})
	}
}

func TestPolicyObservationUsesSourceNotCredentialFile(t *testing.T) {
	// Only a synthetic policy module is read; neither real credential path is opened.
	policy := filepath.Join(t.TempDir(), "policy.mjs")
	data := []byte("export function protectedPaths(home) { return [path.join(home, '.weft/workers')]; }\n// ~/.weft/auth.json is deliberately readable\n")
	if err := os.WriteFile(policy, data, 0600); err != nil {
		t.Fatal(err)
	}
	p, err := observePolicy(policy)
	if err != nil || p.Auth != "readable" || len(p.SHA256) != 64 {
		t.Fatalf("policy=%+v err=%v", p, err)
	}
	if err := os.WriteFile(policy, []byte("unknown policy"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := observePolicy(policy); err == nil {
		t.Fatal("unrecognized policy guessed readable")
	}
	for _, tc := range []struct {
		err  error
		want bool
	}{{syscall.EPERM, true}, {syscall.EACCES, true}, {os.ErrNotExist, false}, {nil, false}, {syscall.ELOOP, false}} {
		if got := isDenied(tc.err); got != tc.want {
			t.Errorf("denial(%v)=%v", tc.err, got)
		}
	}
}

func TestPrivateCleanupResidualLocksAndSymlinks(t *testing.T) {
	owned, err := newOwnedTemp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := owned.Cleanup(); err != nil {
			t.Error(err)
		}
	})
	outside := t.TempDir()
	marker := filepath.Join(outside, "keep")
	if err := os.WriteFile(marker, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(owned.Path, "runtime", "cache", "stale.lock")
	if err := os.MkdirAll(lock, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lock, "owner"), []byte("residual"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(owned.Path, "outside")); err != nil {
		t.Fatal(err)
	}
	if err := owned.Cleanup(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(owned.Path); !os.IsNotExist(err) {
		t.Fatal("owned runtime/locks survived")
	}
	if b, err := os.ReadFile(marker); err != nil || string(b) != "keep" {
		t.Fatal("cleanup followed outside link")
	}
	if err := owned.Cleanup(); err != nil {
		t.Fatal("cleanup not idempotent")
	}
}

func TestPrivateCleanupRefusesReplacedRoot(t *testing.T) {
	owned, err := newOwnedTemp()
	if err != nil {
		t.Fatal(err)
	}
	moved := owned.Path + "-moved"
	t.Cleanup(func() { _ = os.RemoveAll(moved); _ = os.Remove(owned.Path) })
	if err := os.Rename(owned.Path, moved); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, owned.Path); err != nil {
		t.Fatal(err)
	}
	if err := owned.Cleanup(); err == nil {
		t.Fatal("replaced root accepted")
	}
}

func TestTimeoutAndMissingEventsNeverEchoOutput(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		timeout    time.Duration
		want       string
	}{
		{"hang", "printf 'secret-value prompt-content'; sleep 30", 100 * time.Millisecond, "launcher timeout (session events missing or incomplete; prompt and raw output withheld)"},
		{"no-events", "printf 'secret-value prompt-content'", time.Second, "managed launcher completion invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := runProcess(context.Background(), "/bin/sh", []string{"-c", tc.body}, t.TempDir(), []string{"PATH=/usr/bin:/bin"}, tc.timeout)
			m := passingEvidence()
			m.Launcher = launcherOutcome{}
			m.Exit = r.ExitCode
			m.TimedOut = r.Class == execproc.Timeout
			v := classify(m, "task-fixture", "project-fixture", "provider/model")
			var out bytes.Buffer
			emit(&out, v)
			if v.Reason != tc.want || strings.Contains(out.String(), "secret-value") || strings.Contains(out.String(), "prompt-content") {
				t.Fatalf("unsafe or wrong verdict: %q", out.String())
			}
		})
	}
}

func TestMinimalEnvironmentExcludesCredentials(t *testing.T) {
	t.Setenv("WEFT_TASK_TOKEN", "synthetic-secret")
	t.Setenv("PROVIDER_API_KEY", "synthetic-secret")
	env := childEnvironment("/fixture/home", "/fixture/runtime")
	joined := strings.Join(env, "\n")
	if strings.Contains(joined, "synthetic-secret") {
		t.Fatalf("unsafe env keys")
	}
	if !strings.Contains(joined, "HOME=/fixture/home") || !strings.Contains(joined, "WEFT_RUNTIME_DIR=/fixture/runtime") || !strings.Contains(joined, "WEFT_BUNDLED_PLUGIN_CACHE=/fixture/runtime/bundle-cache") {
		t.Fatal("missing home/runtime")
	}
}

func TestParseCLIRejectsWrongShapeAndRetainsClaimEvidence(t *testing.T) {
	payload := `{"id":"task-fixture","project_id":"project-fixture","claimed_by":"fixture-agent","status":"claimed","authorship":{"outcome":"NOT_APPLICABLE"},"_meta":{"serving_plugin":{"id":"weft-local","origin":"bundled"}}}`
	c := parseCLI(execproc.Result{ExitCode: 0, Stdout: payload})
	if c.ID != "task-fixture" || c.Authorship != "NOT_APPLICABLE" || c.Plugin != "weft-local" {
		t.Fatalf("got=%+v", c)
	}
	for _, raw := range []string{`[]`, `null`, `not-json`} {
		if c := parseCLI(execproc.Result{Stdout: raw}); c.Code == 0 {
			t.Fatal("invalid payload accepted")
		}
	}
}

func TestGuardedEventWitness(t *testing.T) {
	result := passingEvidence()
	helper := helperResult{Get: result.Get, Claim: result.Claim, WorkersDenied: true, ReadableControl: true}
	b, err := json.Marshal(helper)
	if err != nil {
		t.Fatal(err)
	}
	events := `{"type":"session"}` + "\n" + `{"type":"tool_execution_start","toolCallId":"one","toolName":"bash","args":{"command":"'/tmp/project/control' --inside-run '/tmp/project/spec.json'"}}` + "\n" + `{"type":"tool_execution_end","toolCallId":"one","isError":false,"result":{"content":[{"type":"text","text":` + string(mustJSON(t, string(b))) + `}]}}` + "\n"
	seen, witness := inspectEvents(strings.NewReader(events), "'/tmp/project/control' --inside-run '/tmp/project/spec.json'", helper)
	if !seen || !witness {
		t.Fatal("real tool witness rejected")
	}
	_, witness = inspectEvents(strings.NewReader(events), "different-command", helper)
	if witness {
		t.Fatal("unrelated tool accepted")
	}
	seen, witness = inspectEvents(strings.NewReader(`{"type":"message_end","message":{"role":"assistant","content":"PASS"}}`), "command", helper)
	if seen || witness {
		t.Fatal("assistant assertion accepted")
	}
}
func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCLIExitCodeIsRecordedVerbatim(t *testing.T) {
	c := parseCLI(execproc.Result{Class: execproc.ExitError, ExitCode: 7, Stdout: "untrusted output"})
	if c.Code != 7 {
		t.Fatalf("actual CLI exit lost: got=%d want=7", c.Code)
	}
}

func TestOutputDirectoryCannotWriteOperatorWeft(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	weftHome := filepath.Join(home, ".weft")
	if err := os.Mkdir(weftHome, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := outputDirectory(filepath.Join(weftHome, "baseline")); err == nil {
		t.Fatal("real weft home accepted as output")
	}
	if _, err := os.Lstat(filepath.Join(weftHome, "baseline")); !os.IsNotExist(err) {
		t.Fatal("output wrote before rejecting")
	}
}

func TestInsideRunUsesOnlySyntheticCLIAndWorkerTarget(t *testing.T) {
	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	s := helperSpec{Project: root, Home: filepath.Join(root, "home"), Runtime: filepath.Join(root, "pool"), Result: filepath.Join(root, "helper-result.json"), Readable: filepath.Join(root, "readable-control.txt"), Task: "task-fixture", ProjectID: "project-fixture", Host: filepath.Join(root, "fixture-cli"), Repo: t.TempDir()}
	for _, dir := range []string{filepath.Join(s.Home, ".weft", "workers"), s.Runtime} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(s.Readable, []byte("guarded-pi-readable-control\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// The executable is a synthetic shell fixture, never a weft binary.
	script := `#!/bin/sh
[ "$1" = '--db' ] && [ "$3" = 'tasks' ] || exit 9
[ "$HOME" = "` + s.Home + `" ] && [ "$WEFT_RUNTIME_DIR" = "` + s.Runtime + `" ] || exit 8
[ "$WEFT_BUNDLED_PLUGIN_CACHE" = "` + filepath.Join(s.Runtime, "bundle-cache") + `" ] || exit 6
[ -z "${WEFT_TASK_TOKEN+x}" ] || exit 7
printf '%s\n' '{"id":"task-fixture","project_id":"project-fixture","claimed_by":"fixture-agent","status":"claimed","authorship":{"outcome":"NOT_APPLICABLE"},"_meta":{"serving_plugin":{"id":"weft-local","origin":"bundled"}}}'
`
	if err := os.WriteFile(s.Host, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	s.HostSHA256, err = hashFile(s.Host)
	if err != nil {
		t.Fatal(err)
	}
	specPath := filepath.Join(root, "spec.json")
	if err := saveJSON(specPath, s); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	t.Setenv("HOME", s.Home)
	t.Setenv("WEFT_RUNTIME_DIR", s.Runtime)
	t.Setenv("WEFT_TASK_TOKEN", "synthetic-secret")
	if code := insideRun(context.Background(), specPath); code != 0 {
		t.Fatalf("helper rc=%d", code)
	}
	b, err := os.ReadFile(s.Result)
	if err != nil {
		t.Fatal(err)
	}
	var got helperResult
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Get.Code != 0 || got.Claim.Code != 0 || !got.ReadableControl || got.WorkersDenied || got.WorkersError != "readable" {
		t.Fatalf("helper hid a readable workers directory: %+v", got)
	}
	// A readable worker target can never become a passing protection assertion.
	m := passingEvidence()
	m.WorkersDenied = got.WorkersDenied
	if v := classify(m, s.Task, s.ProjectID, "provider/model"); v.Status != "FAIL" {
		t.Fatal("readable worker fixture passed")
	}
}
