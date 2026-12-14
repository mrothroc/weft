package reviewchain

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	codegate "wefthq.dev/weft/plugins/weft-local/gates/code"
	"wefthq.dev/weft/plugins/weft-local/reviewer"
	"wefthq.dev/weft/plugins/weft-local/scriptrun"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.Abs(filepath.Join(wd, "..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func buildPackage(t *testing.T, pkg, out string) {
	t.Helper()
	cmd := exec.Command("go", "build", "-o", out, pkg)
	cmd.Dir = repoRoot(t)
	cmd.Env = os.Environ()
	if combined, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build %s: %v\n%s", pkg, err, combined)
	}
}

func buildExample(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "command_review")
	buildPackage(t, "./examples/command-reviewer", out)
	return out
}

func buildFakeCLI(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "fake-cli")
	buildPackage(t, "./examples/command-reviewer/testdata/fake-cli", out)
	return out
}

func writeFileMode(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, data, mode); err != nil { //nolint:gosec // G703: path is a fixture path under this test's t.TempDir(), never external input.
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func installBinary(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	writeFileMode(t, dst, data, 0o755)
}

// commandFixture creates a gate-script root with the provider executable at
// <root>/user/command-reviewer/command_review and the real codex-review script
// at <root>/codex-review.
func commandFixture(t *testing.T, executable string) (root, execPath, scriptPath string) {
	t.Helper()
	root = t.TempDir()
	execPath = filepath.Join(root, "user", "command-reviewer", "command_review")
	if err := os.MkdirAll(filepath.Dir(execPath), 0o755); err != nil {
		t.Fatal(err)
	}
	installBinary(t, executable, execPath)
	script, err := os.ReadFile(filepath.Join(repoRoot(t), "examples", "command-reviewer", "codex-review"))
	if err != nil {
		t.Fatal(err)
	}
	scriptPath = filepath.Join(root, "codex-review")
	writeFileMode(t, scriptPath, script, 0o700)
	return root, execPath, scriptPath
}

func commandRequest(t *testing.T, spec ReviewerSpec) reviewer.Request {
	t.Helper()
	scope := testScope(t)
	identity := reviewer.Reviewer{
		ID: spec.ID, TrustKind: "external",
		Owner:          testProvider("code"),
		Provider:       reviewer.Provider{PluginID: spec.Provider.PluginID, DiscoverySource: spec.Provider.DiscoverySource, Component: spec.Provider.Component},
		AdapterVersion: "1",
		ConfigSHA256:   repeat("a", 64),
		ReviewerID:     spec.ReviewerID,
		Model:          spec.Model,
	}
	request, err := BuildRequest(scope, identity)
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func TestCommandPortInvokesConfiguredExecutable(t *testing.T) {
	fake := buildFakeCLI(t)
	root, _, _ := commandFixture(t, fake)
	t.Setenv(scriptrun.RootEnv, root)
	spec := commandSpec("codex")
	request := commandRequest(t, spec)
	out := CommandPort{Timeout: 10 * time.Second, Env: []string{"COMMAND_REVIEWER_MODE=ok", "COMMAND_REVIEWER_CLI=" + fake}}.
		Review(context.Background(), spec, request, nil)
	if out.Verdict == nil || out.Verdict.Disposition != reviewer.Approved {
		t.Fatalf("outcome = %+v", out)
	}
}

func TestCommandPortRefusals(t *testing.T) {
	fake := buildFakeCLI(t)
	for _, tc := range []struct {
		name    string
		mode    string
		timeout time.Duration
		mutate  func(t *testing.T, root, execPath, scriptPath string, spec *ReviewerSpec)
	}{
		{"timeout", "hang", 300 * time.Millisecond, nil},
		{"crash", "crash", 5 * time.Second, nil},
		{"malformed output", "malformed", 5 * time.Second, nil},
		{"oversized output", "oversized", 5 * time.Second, nil},
		{"input_id mismatch", "wrong-input", 5 * time.Second, nil},
		{"nonzero exit", "nonzero", 5 * time.Second, nil},
		{"empty output", "empty", 5 * time.Second, nil},
		{"script outside root", "ok", 5 * time.Second, func(_ *testing.T, _, _, _ string, spec *ReviewerSpec) {
			spec.ScriptPath = "../escape"
		}},
		{"absolute script outside root", "ok", 5 * time.Second, func(_ *testing.T, _, _, _ string, spec *ReviewerSpec) {
			spec.ScriptPath = "/etc/passwd"
		}},
		{"group-writable script", "ok", 5 * time.Second, func(t *testing.T, _, _, scriptPath string, _ *ReviewerSpec) {
			if err := os.Chmod(scriptPath, 0o777); err != nil {
				t.Fatal(err)
			}
		}},
		{"symlink script", "ok", 5 * time.Second, func(t *testing.T, root, _, scriptPath string, _ *ReviewerSpec) {
			if err := os.Remove(scriptPath); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(root, "real-review"), scriptPath); err != nil {
				t.Fatal(err)
			}
		}},
		{"not executable script", "ok", 5 * time.Second, func(t *testing.T, _, _, scriptPath string, _ *ReviewerSpec) {
			if err := os.Chmod(scriptPath, 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"group-writable executable", "ok", 5 * time.Second, func(t *testing.T, _, execPath, _ string, _ *ReviewerSpec) {
			if err := os.Chmod(execPath, 0o777); err != nil {
				t.Fatal(err)
			}
		}},
		{"not executable executable", "ok", 5 * time.Second, func(t *testing.T, _, execPath, _ string, _ *ReviewerSpec) {
			if err := os.Chmod(execPath, 0o644); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, execPath, scriptPath := commandFixture(t, fake)
			t.Setenv(scriptrun.RootEnv, root)
			spec := commandSpec("codex")
			if tc.mutate != nil {
				tc.mutate(t, root, execPath, scriptPath, &spec)
			}
			request := commandRequest(t, spec)
			port := CommandPort{Timeout: tc.timeout, Env: []string{"COMMAND_REVIEWER_MODE=" + tc.mode, "COMMAND_REVIEWER_CLI=" + fake}}
			out := port.Review(context.Background(), spec, request, nil)
			if out.Verdict != nil || !out.Retryable() || out.Reason == "" {
				t.Fatalf("expected retryable no-verdict, got %+v", out)
			}
		})
	}
}

func TestCommandPortRefusesRequestProviderMismatch(t *testing.T) {
	fake := buildFakeCLI(t)
	root, _, _ := commandFixture(t, fake)
	t.Setenv(scriptrun.RootEnv, root)
	spec := commandSpec("codex")
	request := commandRequest(t, spec)
	request.Reviewer.Provider.Component = "other_component"
	out := CommandPort{Timeout: 5 * time.Second, Env: []string{"COMMAND_REVIEWER_MODE=ok", "COMMAND_REVIEWER_CLI=" + fake}}.
		Review(context.Background(), spec, request, nil)
	if out.Verdict != nil || !out.Retryable() || out.Reason == "" {
		t.Fatalf("provider mismatch accepted: %+v", out)
	}
}

func TestRunnerStaticFailureNeverInvokesCommand(t *testing.T) {
	example := buildExample(t)
	fake := buildFakeCLI(t)
	root, _, _ := commandFixture(t, example)
	t.Setenv(scriptrun.RootEnv, root)
	count := filepath.Join(root, "count")
	port := CommandPort{Timeout: 15 * time.Second, Env: []string{"COMMAND_REVIEWER_CLI=" + fake, "COMMAND_REVIEWER_COUNT=" + count}}
	policy := chainPolicy(ReviewerSpec{ID: "static", Kind: KindStatic}, commandSpec("codex"))
	runner := &Runner{Bind: testBinder, Ports: map[string]Port{KindStatic: StaticAdapter{}, KindCommand: port}}
	scope := testScope(t)
	scope.Files = []reviewer.File{{Path: "a.go", Status: "M", Bytes: 1, SHA256: repeat("a", 64)}}
	files := []codegate.CodeFile{{Path: "a.go", Content: "package a\n\nvar key = \"AKIAIOSFODNN7EXAMPLE\"\n"}}
	got, err := runner.Run(context.Background(), policy, scope, files)
	if err != nil {
		t.Fatal(err)
	}
	if got.Stop != StopVeto {
		t.Fatalf("stop = %q, want veto (%+v)", got.Stop, got.Steps)
	}
	if lines := countLines(t, count); lines != 0 {
		t.Fatalf("command invoked %d times after static failure, want 0", lines)
	}
}

func TestRunnerPassingChangeInvokesCommandOnce(t *testing.T) {
	example := buildExample(t)
	fake := buildFakeCLI(t)
	root, _, _ := commandFixture(t, example)
	t.Setenv(scriptrun.RootEnv, root)
	count := filepath.Join(root, "count")
	port := CommandPort{Timeout: 15 * time.Second, Env: []string{"COMMAND_REVIEWER_CLI=" + fake, "COMMAND_REVIEWER_COUNT=" + count}}
	policy := chainPolicy(ReviewerSpec{ID: "static", Kind: KindStatic}, commandSpec("codex"))
	runner := &Runner{Bind: testBinder, Ports: map[string]Port{KindStatic: StaticAdapter{}, KindCommand: port}}
	scope := testScope(t)
	scope.Files = cleanRoster()
	got, err := runner.Run(context.Background(), policy, scope, cleanFiles())
	if err != nil {
		t.Fatal(err)
	}
	if got.Stop != StopCompleted || len(got.Steps) != 2 {
		t.Fatalf("result = %+v", got)
	}
	command := got.Steps[1]
	if command.Outcome.Verdict == nil || command.Outcome.Verdict.Disposition != reviewer.Approved {
		t.Fatalf("command outcome = %+v", command.Outcome)
	}
	if lines := countLines(t, count); lines != 1 {
		t.Fatalf("command invoked %d times, want 1", lines)
	}
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "\n")
}
