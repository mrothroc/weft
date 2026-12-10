package cliexec

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/gitcompat"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/engineenv"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/testutil/enginelaunch"
)

type launchGitFixture struct {
	root, realGit, engine string
	parentEnv             []string
}

func newLaunchGitFixture(t *testing.T, mode string) *launchGitFixture {
	t.Helper()
	root := repositoryFixture(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(os.Getenv("HOME"), ".gitconfig"))
	f := &launchGitFixture{root: root, realGit: realGit, parentEnv: os.Environ(), engine: filepath.Join(t.TempDir(), "engine")}
	f.git(t, "remote", "add", "origin", "file:///fetch-fixture")
	executortest.WriteFakeEngine(t, f.engine, "#!/bin/sh\nprintf engine-completed\n")
	installLaunchGitMetadata(t, mode, realGit)
	return f
}

func installLaunchGitMetadata(t *testing.T, mode, realGit string) {
	t.Helper()
	self := gitMetadataHelper
	if self == "" {
		t.Fatal("Git fixture was not prepared by TestMain")
	}
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
	bin := t.TempDir()
	controls := filepath.Join(bin, "controls")
	if err := os.Mkdir(controls, 0700); err != nil {
		t.Fatal(err)
	}
	executortest.WriteFakeExecutable(t, filepath.Join(bin, "git"), "#!/bin/sh\nexec "+quote(self)+" "+quote(deniedPushURL)+" "+fmt.Sprint(launchGitOutputLimit)+" "+quote(controls)+" -- \"$@\"\n")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	setGitFixtureControl(t, "MODE", mode)
	setGitFixtureControl(t, "REAL", realGit)
	setGitFixtureControl(t, "VERSION", "git version 2.39.5\n")
}

func setGitFixtureControl(t *testing.T, name, value string) {
	t.Helper()
	binary, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(binary), "controls", name), []byte(value), 0600); err != nil {
		t.Fatal(err)
	}
}

func gitFixtureBaseline() []string {
	parent := os.Environ()
	return engineenv.Overlay(engineenv.RuntimeEnv(parent), engineenv.Project(parent, gitConfigInputs))
}

func (f *launchGitFixture) git(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), f.realGit, append([]string{"-C", f.root}, args...)...)
	cmd.Env = f.parentEnv
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fixture Git command failed: %v %s", err, out)
	}
	return strings.TrimSpace(string(out))
}
func (f *launchGitFixture) trace(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.root, ".git", "git-fixture.trace"))
	if err != nil {
		t.Fatal(err)
	}
	// This fixture's trace describes discovery, fallback and conditional diagnosis.
	// The new unconditional minimum probe is covered by raw fake-Git argv tests.
	return strings.TrimPrefix(string(data), "version\n")
}
func (f *launchGitFixture) run(t *testing.T) execproc.Result {
	t.Helper()
	return Run(t.Context(), Invocation{Binary: f.engine, Dir: f.root, Timeout: executortest.Timeout()})
}

func TestLaunchLegacyGitCompletion(t *testing.T) {
	f := newLaunchGitFixture(t, "legacy")
	r := f.run(t)
	if r.Class != execproc.Success || r.Stdout != "engine-completed" {
		t.Fatalf("legacy no-pushurl repository did not complete: %+v", r)
	}
	if trace := f.trace(t); trace != "discover\nprobe\nremotes\nB:origin\nA:origin\n" {
		t.Fatalf("unexpected verification order: %q", trace)
	}
}

func TestLaunchUnsafePushURLRefused(t *testing.T) {
	for _, scope := range []string{"local", "global", "include", "worktree", "duplicate-denied", "live-only"} {
		t.Run(scope, func(t *testing.T) {
			f := newLaunchGitFixture(t, "legacy")
			switch scope {
			case "global":
				f.git(t, "config", "--global", "remote.origin.pushurl", "file:///secret")
			case "include":
				include := filepath.Join(t.TempDir(), "included")
				f.git(t, "config", "--file", include, "remote.origin.pushurl", "file:///secret")
				f.git(t, "config", "include.path", include)
			case "worktree":
				f.git(t, "config", "extensions.worktreeConfig", "true")
				f.git(t, "config", "--worktree", "remote.origin.pushurl", "file:///secret")
			case "duplicate-denied":
				f.git(t, "config", "remote.origin.pushurl", deniedPushURL)
			case "live-only":
				setGitFixtureControl(t, "MODE", "live-only")
			default:
				f.git(t, "config", "remote.origin.pushurl", "file:///secret")
			}
			before := f.git(t, "config", "--local", "--list")
			r := f.run(t)
			if r.Class == execproc.Success || !errors.Is(r.Err, errLaunchGit) || strings.Contains(r.Stdout, "engine-completed") {
				t.Fatalf("unsafe push list admitted: %+v", r)
			}
			if trace := f.trace(t); !strings.Contains(trace, "B:origin\nA:origin\nversion\n") {
				t.Fatalf("unsafe list did not fail both complete candidates: %q", trace)
			}
			if f.git(t, "config", "--local", "--list") != before {
				t.Fatal("refusal changed repository configuration")
			}
		})
	}
}

func TestLaunchFallbackRechecksFullRoster(t *testing.T) {
	f := newLaunchGitFixture(t, "mixed")
	f.git(t, "remote", "remove", "origin")
	for _, name := range []string{"alpha", "zeta"} {
		f.git(t, "remote", "add", name, "file:///fetch-fixture")
	}
	r := f.run(t)
	if r.Class == execproc.Success {
		t.Fatal("fallback admitted an unsafe earlier remote")
	}
	trace := f.trace(t)
	if !strings.Contains(trace, "B:alpha\nB:zeta\nA:alpha\n") {
		t.Fatalf("fallback did not recheck from the first remote: %q", trace)
	}
}

func TestLaunchModernResetSurvivesMutation(t *testing.T) {
	f := newLaunchGitFixture(t, "modern")
	executortest.WriteFakeEngine(t, f.engine, "#!/bin/sh\ngit config --add remote.origin.pushurl file:///late\ngit remote get-url --push --all origin\n")
	r := f.run(t)
	if r.Class != execproc.Success || r.Stdout != deniedPushURL+"\n" {
		t.Fatalf("modern reset protection lost: %+v", r)
	}
	if trace := f.trace(t); strings.Contains(trace, "A:") || strings.Contains(trace, "version") {
		t.Fatalf("modern Git did not retain B: %q", trace)
	}
	// Prove that the mutation is real and a deny-only environment preserves it.
	base := gitPushConfigEnv(gitFixtureBaseline(), []string{"origin"}, false)
	cmd := exec.CommandContext(t.Context(), "git", "remote", "get-url", "--push", "--all", "origin")
	cmd.Dir = f.root
	cmd.Env = base
	out, err := cmd.CombinedOutput()
	if err != nil || string(out) != "file:///late\n"+deniedPushURL+"\n" {
		t.Fatalf("mutation control failed: %q %v", out, err)
	}
}

func TestLaunchCompatibilityDiagnosis(t *testing.T) {
	for _, mode := range []string{"legacy", "rewritten", "probe-ignored"} {
		t.Run(mode, func(t *testing.T) {
			f := newLaunchGitFixture(t, mode)
			f.git(t, "config", "remote.origin.pushurl", "file:///secret")
			if mode == "probe-ignored" {
				setGitFixtureControl(t, "VERSION", "git version 2.30.9.vendor-private-metadata\n")
			}
			r := f.run(t)
			if mode == "probe-ignored" {
				requireLaunchMinimumRefusal(t, f, r, "2.30.9")
				return
			}
			var diagnosis *LaunchGitCompatibilityError
			wrapped := fmt.Errorf("launch preparation: %w", r.Err)
			if !errors.As(wrapped, &diagnosis) || !errors.Is(wrapped, errLaunchGit) {
				t.Fatalf("missing typed conditional diagnosis: %+v", r)
			}
			expectedVersion, minimum, capability, reason := "2.39.5", "2.46.0", "empty_value_push_url_reset", "push_url_verification_failed_on_older_git"
			if diagnosis.DetectedVersion != expectedVersion || diagnosis.UpstreamFeatureVersion != minimum || diagnosis.RequiredCapability != capability || diagnosis.Reason != reason {
				t.Fatalf("incorrect diagnosis fields: %+v", diagnosis)
			}
			if !strings.Contains(r.Err.Error(), "may lack") || !strings.Contains(r.Err.Error(), "Upgrading alone may not") {
				t.Fatalf("diagnosis overclaims remediation: %v", r.Err)
			}
			for _, secret := range []string{f.root, "file:///secret", "vendor-private-metadata"} {
				if strings.Contains(r.Err.Error()+r.Stderr, secret) {
					t.Fatal("diagnosis leaked Git metadata")
				}
			}
		})
	}
}

func TestLaunchLegacyGitFixtureOperations(t *testing.T) {
	fixture := enginelaunch.NewLaunchFixture(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	installLaunchGitMetadata(t, "legacy", realGit)
	fixture.Run(t, func(cfg iexecutor.ExecutorConfig) (iexecutor.Executor, error) {
		return &CLIExecutor{Binary: fixture.Binary, Timeout: cfg.ExecutionTimeout, Stdin: true, EnvAllowlist: cfg.EnvAllowlist}, nil
	})
}

func TestLaunchGitOutputFixtureControls(t *testing.T) {
	for _, mode := range []string{"legacy", "modern"} {
		t.Run(mode, func(t *testing.T) {
			f := newLaunchGitFixture(t, mode)
			baseline := gitFixtureBaseline()
			for _, existing := range []bool{false, true} {
				if existing {
					f.git(t, "config", "remote.origin.pushurl", "file:///secret")
				}
				env := gitConfigEnv(baseline, []string{"origin"})
				cmd := exec.CommandContext(t.Context(), "git", "remote", "get-url", "--push", "--all", "origin")
				cmd.Dir = f.root
				cmd.Env = env
				out, err := cmd.Output()
				if err != nil {
					t.Fatal(err)
				}
				expected := deniedPushURL + "\n"
				if mode == "legacy" {
					expected = "\n" + expected
					if existing {
						expected = "file:///secret\n" + expected
					}
				}
				if string(out) != expected {
					t.Fatalf("fixture differs from recorded get-url bytes: %q want %q", out, expected)
				}
			}
		})
	}
}

func TestLaunchFallbackCommandErrorsDoNotRetry(t *testing.T) {
	for _, mode := range []string{"error", "truncated", "stderr-truncated", "partial-error", "invalid-remote"} {
		t.Run(mode, func(t *testing.T) {
			f := newLaunchGitFixture(t, mode)
			if mode == "partial-error" {
				f.git(t, "remote", "remove", "origin")
				for _, name := range []string{"alpha", "zeta"} {
					f.git(t, "remote", "add", name, "file:///fixture")
				}
			}
			r := f.run(t)
			if r.Class == execproc.Success || !errors.Is(r.Err, errLaunchGit) {
				t.Fatalf("unverified command admitted launch: %+v", r)
			}
			trace := f.trace(t)
			if strings.Contains(trace, "A:") || strings.Contains(trace, "version") {
				t.Fatalf("command failure permitted fallback or diagnosis: %q", trace)
			}
		})
	}
}

func TestLaunchCompatibilityVersionMatrix(t *testing.T) {
	for _, tc := range []struct{ label, output, version string }{
		{"old", "git version 2.39.5\n", "2.39.5"},
		{"vendor", "git version 2.39.5.vendor-private-metadata\n", "2.39.5"},
		{"major-one", "git version 1.99.9\n", ""},
		{"boundary", "git version 2.46.0\n", ""},
		{"new", "git version 3.0.0\n", ""},
		{"malformed", "not a version private-metadata\n", ""},
		{"multiline", "git version 2.39.5\nprivate-metadata\n", ""},
		{"oversized", "git version 2.39.5." + strings.Repeat("x", 40000) + "\n", ""},
	} {
		t.Run(tc.label, func(t *testing.T) {
			f := newLaunchGitFixture(t, "legacy")
			f.git(t, "config", "remote.origin.pushurl", "file:///secret")
			setGitFixtureControl(t, "VERSION", tc.output)
			r := f.run(t)
			if tc.label == "major-one" {
				requireLaunchMinimumRefusal(t, f, r, "1.99.9")
				return
			}
			if r.Class == execproc.Success || !errors.Is(r.Err, errLaunchGit) {
				t.Fatal("version observation authorized launch")
			}
			var diagnosis *LaunchGitCompatibilityError
			if errors.As(fmt.Errorf("preparation: %w", r.Err), &diagnosis) != (tc.version != "") {
				t.Fatalf("unexpected diagnosis: %v", r.Err)
			}
			if diagnosis != nil && diagnosis.DetectedVersion != tc.version {
				t.Fatalf("version not normalized: %+v", diagnosis)
			}
			for _, value := range []string{f.root, "file:///secret", "private-metadata"} {
				if strings.Contains(r.Err.Error()+r.Stderr, value) {
					t.Fatal("version diagnostic leaked private metadata")
				}
			}
		})
	}
}

func TestLaunchResetBackportDoesNotNeedVersionGate(t *testing.T) {
	f := newLaunchGitFixture(t, "modern")
	setGitFixtureControl(t, "VERSION", "git version 2.39.5.backport\n")
	r := f.run(t)
	if r.Class != execproc.Success {
		t.Fatalf("working backport rejected: %+v", r)
	}
	if trace := f.trace(t); !strings.Contains(trace, "B:origin\n") || strings.Contains(trace, "A:") || strings.Contains(trace, "version") {
		t.Fatalf("working reset did not retain B without fallback or diagnosis: %q", trace)
	}
}

func TestLaunchCompatibilityDiagnosisFailure(t *testing.T) {
	for _, mode := range []string{"error", "stderr"} {
		t.Run(mode, func(t *testing.T) {
			f := newLaunchGitFixture(t, "legacy")
			f.git(t, "config", "remote.origin.pushurl", "file:///secret")
			setGitFixtureControl(t, "VERSION_MODE", mode)
			r := f.run(t)
			if r.Class == execproc.Success || !errors.Is(r.Err, errLaunchGit) {
				t.Fatal("failed diagnosis authorized launch")
			}
			var diagnosis *LaunchGitCompatibilityError
			if errors.As(r.Err, &diagnosis) {
				t.Fatal("failed diagnostic manufactured a version")
			}
			if strings.Contains(r.Err.Error()+r.Stderr, "private-metadata") || strings.Contains(r.Err.Error()+r.Stderr, "file:///secret") {
				t.Fatal("failed diagnosis leaked metadata")
			}
		})
	}
}

func TestLaunchCompatibilityDiagnosisSharesCancellation(t *testing.T) {
	f := newLaunchGitFixture(t, "legacy")
	f.git(t, "config", "remote.origin.pushurl", "file:///secret")
	setGitFixtureControl(t, "VERSION_MODE", "blocked")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reached := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				data, _ := os.ReadFile(filepath.Join(f.root, ".git", "git-fixture.trace"))
				if strings.Contains(string(data), "version\n") {
					close(reached)
					cancel()
					return
				}
			}
		}
	}()
	r := Run(ctx, Invocation{Binary: f.engine, Dir: f.root})
	cancel()
	<-done
	select {
	case <-reached:
	default:
		t.Fatal("diagnosis readiness was not reached")
	}
	var unavailable *LaunchGitUnavailableError
	if r.Class != execproc.Cancelled || !errors.Is(r.Err, context.Canceled) || !errors.Is(r.Err, errLaunchGit) || !errors.As(r.Err, &unavailable) {
		t.Fatalf("late diagnostic escaped shared cancellation: %+v", r)
	}
}

func TestLaunchCompatibilityDoesNotRenewPreparationBudget(t *testing.T) {
	f := newLaunchGitFixture(t, "legacy")
	_, err := prepareLaunchEnvStarted(t.Context(), Invocation{Dir: f.root}, os.Environ(), time.Now().Add(-launchGitBudget))
	requireLaunchTimeout(t, err)
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, errLaunchGit) {
		t.Fatalf("exhausted preparation budget renewed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.root, ".git", "git-fixture.trace")); !os.IsNotExist(err) {
		t.Fatal("Git ran after preparation budget was spent")
	}
}

func TestLaunchNamedOverrideAndEqualLengthRewriteResidue(t *testing.T) {
	f := newLaunchGitFixture(t, "legacy")
	f.git(t, "config", "--add", "remote.origin.url", "file:///second-fetch")
	f.git(t, "config", "--global", "url.file:///custom/.pushInsteadOf", "")
	env, err := prepareLaunchEnv(t.Context(), Invocation{Dir: f.root}, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	query := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), f.realGit, args...)
		cmd.Dir = f.root
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("read-only rewrite control %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	if got := query("remote", "get-url", "--push", "--all", "origin"); got != deniedPushURL+"\n" {
		t.Fatalf("explicit A override lost to fetch URLs/pushInsteadOf: %q", got)
	}
	// Without the named override, the earlier equal-length rule wins the catch-all.
	env = gitConfigEnv(gitFixtureBaseline(), nil)
	if got := query("remote", "get-url", "--push", "--all", "origin"); got != "file:///custom/file:///fetch-fixture\nfile:///custom/file:///second-fetch\n" {
		t.Fatalf("equal-length earlier rewrite residue changed: %q", got)
	}
}

// Both older labels must be rejected before discovery or counted config delivery.
func requireLaunchMinimumRefusal(t *testing.T, f *launchGitFixture, result execproc.Result, found string) {
	t.Helper()
	var requirement *gitcompat.RequirementError
	if result.Class == execproc.Success || !errors.As(fmt.Errorf("preparation: %w", result.Err), &requirement) || requirement.FoundVersion != found || requirement.RequiredVersion != "2.36.0" || requirement.Reason != "too_old" {
		t.Fatalf("missing early minimum refusal: %+v (%#v)", result, requirement)
	}
	trace, err := os.ReadFile(filepath.Join(f.root, ".git", "git-fixture.trace"))
	if err != nil {
		t.Fatal(err)
	}
	if string(trace) != "version\n" {
		t.Fatalf("operational Git ran after version refusal: %q", trace)
	}
}

func TestLaunchSupportedGitCountedConfigRefusal(t *testing.T) {
	for _, mode := range []string{"probe-ignored", "probe-mismatch"} {
		t.Run(mode, func(t *testing.T) {
			f := newLaunchGitFixture(t, mode) // reports supported Git 2.39.5
			result := f.run(t)
			var unavailable *LaunchGitUnavailableError
			var compatibility *LaunchGitCompatibilityError
			if result.Class == execproc.Success || !errors.As(result.Err, &unavailable) || errors.As(result.Err, &compatibility) {
				t.Fatalf("counted config failed to refuse directly: %+v", result)
			}
			if trace := f.trace(t); trace != "discover\nprobe\n" {
				t.Fatalf("counted config failure performed diagnosis or later metadata: %q", trace)
			}
		})
	}
}
