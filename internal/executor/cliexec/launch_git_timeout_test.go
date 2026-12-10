package cliexec

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/gitcompat"
	"wefthq.dev/weft/core/testutil/gitfake"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

func requireLaunchTimeout(t *testing.T, err error) {
	t.Helper()
	var timeout *LaunchGitTimeoutError
	var unavailable *LaunchGitUnavailableError
	wrapped := fmt.Errorf("preparation: %w", err)
	if !errors.As(wrapped, &timeout) || !errors.Is(wrapped, context.DeadlineExceeded) || !errors.Is(wrapped, errLaunchGit) || errors.As(wrapped, &unavailable) {
		t.Errorf("expected distinct typed launch timeout, got %T: %v", err, err)
	}
	if err == nil || strings.Contains(err.Error(), "Git is required") || !strings.Contains(err.Error(), "Push protection remains enabled.") {
		t.Errorf("expected neutral fail-closed timeout message: %v", err)
	}
}

func TestLaunchGitSlowPushTimeout(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("FIFO readiness fixture")
	}
	f := newLaunchGitFixture(t, "modern")
	marker := filepath.Join(f.root, "engine-started")
	executortest.WriteFakeEngine(t, f.engine, "#!/bin/sh\nprintf started > engine-started\n")
	inv := Invocation{Binary: f.engine, Dir: f.root}
	fifo := filepath.Join(t.TempDir(), "block-git")
	if out, err := exec.CommandContext(t.Context(), "mkfifo", fifo).CombinedOutput(); err != nil {
		t.Fatalf("create fixture FIFO: %v: %s", err, out)
	}
	setGitFixtureControl(t, "BLOCK_PUSH", fifo)
	fired := make(chan struct{})
	// Use an expiry signal independent of process scheduling, with a watchdog.
	parent, stop := context.WithTimeout(t.Context(), executortest.Timeout())
	defer stop()
	ctx, cancel := execproc.TimeoutContext(parent, launchGitBudget, func(time.Duration) <-chan struct{} { return fired })
	defer cancel()
	result := make(chan execproc.Result, 1)
	go func() { result <- Run(ctx, inv) }()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	var refused execproc.Result
wait:
	for {
		select {
		case refused = <-result:
			t.Fatalf("launch completed before injected expiry: %v", refused.Err)
		case <-parent.Done():
			t.Fatal("blocked Git did not reach push URL verification")
		case <-tick.C:
			trace, _ := os.ReadFile(filepath.Join(f.root, ".git", "git-fixture.trace"))
			if strings.Contains(string(trace), "B:origin\n") {
				close(fired)
				select {
				case refused = <-result:
				case <-parent.Done():
					t.Fatal("blocked Git did not return after injected expiry")
				}
				break wait
			}
		}
	}
	requireLaunchTimeout(t, refused.Err)
	var timeout *LaunchGitTimeoutError
	errors.As(refused.Err, &timeout)
	if timeout == nil || timeout.Budget <= 0 || timeout.BudgetKind != "parent deadline" {
		t.Errorf("wrong parent timeout budget: %+v", timeout)
	}
	if timeout == nil || timeout.Command != "git remote get-url --push --all <remote>" {
		t.Errorf("wrong timeout command: %+v", timeout)
	}
	for _, want := range []string{"parent deadline", "reset push URL verification", "git remote get-url --push --all <remote>"} {
		if !strings.Contains(refused.Stderr, want) {
			t.Errorf("timeout missing %q: %s", want, refused.Stderr)
		}
	}
	if refused.Class == execproc.Success || strings.Contains(refused.Stderr, "private-metadata") {
		t.Errorf("unsafe refusal: %+v", refused)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("engine start marker after expiry: %v", err)
	}
	setGitFixtureControl(t, "BLOCK_PUSH", "")
	if r := Run(t.Context(), inv); r.Class != execproc.Success {
		t.Fatalf("responsive control refused: %+v", r)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("responsive control did not start the engine: %v", err)
	}
}

func TestLaunchGitExpiredBeforePathValidation(t *testing.T) {
	t.Setenv("PATH", "")
	ctx, cancel := context.WithDeadline(t.Context(), time.Unix(0, 0))
	defer cancel()
	r := Run(ctx, Invocation{Dir: t.TempDir()})
	requireLaunchTimeout(t, r.Err)
}

// A runner's armed attempt timer can advertise a wall deadline that only its
// TimeoutSource enforces. Verification that outlasts the advertised deadline
// while the parent is live launches, so the parent's own expiry stays the
// run's typed execution timeout.
func TestLaunchGitAdvertisedParentDeadlineLaunches(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("fixture engine")
	}
	f := newLaunchGitFixture(t, "modern")
	marker := filepath.Join(f.root, "engine-started")
	executortest.WriteFakeEngine(t, f.engine, "#!/bin/sh\nprintf started > engine-started\n")
	ctx := advertisedDeadlineContext{Context: t.Context(), deadline: time.Now().Add(-time.Second)}
	if r := Run(ctx, Invocation{Binary: f.engine, Dir: f.root}); r.Class != execproc.Success {
		t.Fatalf("live parent past its advertised deadline refused launch: %+v", r)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("engine did not start: %v", err)
	}
}

func testLaunchGitVerification(t *testing.T, parent context.Context, remaining time.Duration, source execproc.TimeoutSource) *launchGitVerification {
	t.Helper()
	started := time.Now()
	if remaining <= 0 {
		started = started.Add(-launchGitBudget)
	}
	v, cancel := newLaunchGitVerification(parent, remaining, started, launchGitHooks{timeoutSource: source})
	t.Cleanup(cancel)
	return v
}

type launchGitReady struct {
	once  sync.Once
	ready chan struct{}
}

func (w *launchGitReady) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "ready") {
		w.once.Do(func() { close(w.ready) })
	}
	return len(p), nil
}

func TestLaunchGitKilledProbeDiagnosis(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("shell readiness fixture")
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	defer func() { _ = writer.Close() }()
	binary := filepath.Join(t.TempDir(), "probe")
	executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nprintf ready\nread -r held\n")
	fired := make(chan struct{})
	ready := &launchGitReady{ready: make(chan struct{})}
	results := make(chan execproc.Result, 1)
	v := testLaunchGitVerification(t, t.Context(), launchGitBudget, nil)
	go func() {
		result, admission := v.probe(launchGitDiscovery, execproc.Spec{Binary: binary, Stdin: reader, StdoutTee: ready, Timeout: launchGitBudget, TimeoutSource: func(time.Duration) <-chan struct{} { return fired }, WaitDelay: 100 * time.Millisecond})
		if admission != nil {
			result.Err = admission
		}
		results <- result
	}()
	select {
	case <-ready.ready:
		close(fired)
	case result := <-results:
		t.Fatalf("probe exited before readiness: %+v", result)
	}
	result := <-results
	if result.Class != execproc.Timeout || result.ExitCode != -1 || !errors.Is(result.Err, context.DeadlineExceeded) {
		t.Fatalf("budget kill contract: %+v", result)
	}
	requireLaunchTimeout(t, result.Err)
}

func TestLaunchGitTimeoutRendering(t *testing.T) {
	const message = "engine launch refused: Git push-protection verification timed out during repository discovery (git rev-parse --absolute-git-dir), exceeding the 5s verification budget. Push protection remains enabled."
	err := timedOutGit(launchGitDiscovery, launchGitLimit{kind: "verification", budget: launchGitBudget})
	requireLaunchTimeout(t, err)
	if err.Error() != message {
		t.Fatal(err)
	}
	for _, cause := range err.(interface{ Unwrap() []error }).Unwrap() {
		if cause != errLaunchGit && cause != context.DeadlineExceeded {
			t.Fatalf("unsafe cause: %v", cause)
		}
	}
	for _, class := range []execproc.Class{execproc.StartError, execproc.Timeout} {
		ch := make(chan iexecutor.Event, 2)
		(&CLIExecutor{Binary: "fixture"}).emitTerminal(t.Context(), ch, "task", execproc.Result{Class: class, ExitCode: -1, Err: err})
		if len(ch) != 1 {
			t.Fatalf("terminal event count=%d", len(ch))
		}
		event := <-ch
		failed, ok := event.(iexecutor.FailedEvent)
		if !ok || !strings.Contains(failed.Reason, message) || strings.Contains(failed.Reason, "Git is required") || strings.Contains(failed.Reason, "private-metadata") {
			t.Fatalf("unsafe terminal: %+v", event)
		}
	}
}

func TestLaunchGitProbeAdmission(t *testing.T) {
	for _, remaining := range []time.Duration{0, -time.Nanosecond, launchGitBudget} {
		t.Run(remaining.String(), func(t *testing.T) {
			dir := t.TempDir()
			marker := filepath.Join(dir, "started")
			binary := filepath.Join(dir, "probe")
			executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nprintf started > '"+marker+"'\nprintf completed\n")
			v := testLaunchGitVerification(t, t.Context(), remaining, nil)
			result, err := v.probe(launchGitDiscovery, execproc.Spec{Binary: binary, WaitDelay: 100 * time.Millisecond})
			_, statErr := os.Stat(marker)
			if remaining > 0 {
				if err != nil || result.Class != execproc.Success || result.Stdout != "completed" || statErr != nil {
					t.Fatalf("positive child-start control failed: %+v err=%v marker=%v", result, err, statErr)
				}
				return
			}
			if !os.IsNotExist(statErr) || result.Stdout != "" {
				t.Errorf("probe child started with exhausted budget: marker=%v stdout=%q", statErr, result.Stdout)
			}
			requireLaunchTimeout(t, err)
			if t.Context().Err() != nil {
				t.Fatal("admission changed live parent context")
			}
		})
	}
}

func TestLaunchGitVersionAdmission(t *testing.T) {
	for _, hot := range []bool{false, true} {
		for _, remaining := range []time.Duration{0, -time.Nanosecond} {
			t.Run(fmt.Sprintf("hot=%t/%s", hot, remaining), func(t *testing.T) {
				g := gitfake.New(t, gitfake.Version("2.39.5"), "exit 99")
				if hot {
					if err := gitcompat.Check(t.Context(), g.Path, "", nil); err != nil {
						t.Fatal(err)
					}
				}
				before := len(g.Args(t))
				calls := 0
				sourceCalls := 0
				source := func(time.Duration) <-chan struct{} { sourceCalls++; return nil }
				err := testLaunchGitVerification(t, t.Context(), remaining, source).checkVersion(g.Path, "", nil, func(ctx context.Context, path, dir string, env []string, timeout time.Duration) error {
					calls++
					return gitcompat.CheckWithTimeout(ctx, path, dir, env, timeout)
				})
				if calls != 0 || len(g.Args(t)) != before {
					t.Errorf("version backend admitted exhausted budget: calls=%d before=%d after=%d", calls, before, len(g.Args(t)))
				}
				if sourceCalls != 0 {
					t.Errorf("version timer armed with exhausted budget: %d", sourceCalls)
				}
				requireLaunchTimeout(t, err)
			})
		}
	}
	t.Run("positive", func(t *testing.T) {
		g := gitfake.New(t, gitfake.Version("2.39.5"), "exit 99")
		if err := testLaunchGitVerification(t, t.Context(), launchGitBudget, nil).checkVersion(g.Path, "", nil, gitcompat.CheckWithTimeout); err != nil || len(g.Args(t)) != 1 {
			t.Fatalf("positive version child control: err=%v args=%v", err, g.Args(t))
		}
	})
}

func TestLaunchGitcompatNonpositiveDoesNotSpawn(t *testing.T) {
	for _, remaining := range []time.Duration{0, -time.Nanosecond} {
		g := gitfake.New(t, gitfake.Version("2.39.5"), "exit 99")
		err := gitcompat.CheckWithTimeout(t.Context(), g.Path, "", nil, remaining)
		var requirement *gitcompat.RequirementError
		if !errors.As(err, &requirement) || requirement.Reason != "version_probe_failed" || len(g.Args(t)) != 0 {
			t.Fatalf("cold core probe admitted %s: %v args=%v", remaining, err, g.Args(t))
		}
	}
}

func TestLaunchGitTimeoutDiagnosis(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		_, err := prepareLaunchEnvStarted(t.Context(), Invocation{Dir: t.TempDir()}, os.Environ(), time.Now())
		var missing *LaunchGitUnavailableError
		var timeout *LaunchGitTimeoutError
		if !errors.As(err, &missing) || missing.Reason != "lookup_failed" || errors.As(err, &timeout) || errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "Git is required") {
			t.Fatalf("missing Git changed diagnosis: %v", err)
		}
	})
	t.Run("spent", func(t *testing.T) {
		g := gitfake.New(t, gitfake.Version("2.39.5"), "exit 99")
		t.Setenv("PATH", filepath.Dir(g.Path))
		_, err := prepareLaunchEnvStarted(t.Context(), Invocation{Dir: t.TempDir()}, os.Environ(), time.Now().Add(-launchGitBudget))
		requireLaunchTimeout(t, err)
		if len(g.Args(t)) != 0 {
			t.Fatal("spent preparation started Git")
		}
	})
	t.Run("expired_parent", func(t *testing.T) {
		ctx, cancel := context.WithDeadline(t.Context(), time.Unix(0, 0))
		defer cancel()
		_, err := prepareLaunchEnvStarted(ctx, Invocation{Dir: t.TempDir()}, os.Environ(), time.Now())
		requireLaunchTimeout(t, err)
	})
	for _, mode := range []string{"truncated", "modern"} {
		t.Run("expiry_at_handoff/"+mode, func(t *testing.T) {
			f := newLaunchGitFixture(t, mode)
			fired := make(chan struct{})
			ctx, cancel := execproc.TimeoutContext(t.Context(), launchGitBudget, func(time.Duration) <-chan struct{} { return fired })
			defer cancel()
			reached := false
			hooks := launchGitHooks{observe: func(step launchGitStep, _, _ time.Time, _ string) {
				if step == launchGitReset {
					reached = true
					close(fired)
					<-ctx.Done()
				}
			}}
			prepared, err := prepareEngineLaunch(ctx, Invocation{Dir: f.root}, os.Environ(), time.Now(), hooks)
			prepared.Close(ctx, false, nil)
			env := prepared.Env
			if !reached || env != nil {
				t.Fatalf("expected push URL observation followed by refusal: %v", err)
			}
			if mode == "truncated" {
				var unavailable *LaunchGitUnavailableError
				if !errors.As(err, &unavailable) || unavailable.Reason != "truncated_output" || errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("deadline overwrote live truncation refusal: %v", err)
				}
			} else {
				requireLaunchTimeout(t, err)
			}
		})
	}
}

func TestLaunchGitVersionContext(t *testing.T) {
	remaining := launchGitBudget / 2
	for _, deadline := range []bool{false, true} {
		t.Run(fmt.Sprint(deadline), func(t *testing.T) {
			fired := make(chan struct{})
			parent, release := execproc.TimeoutContext(context.Background(), launchGitBudget, func(time.Duration) <-chan struct{} { return fired })
			defer release()
			err := testLaunchGitVerification(t, parent, remaining, nil).checkVersion("/fixture", "", nil, func(ctx context.Context, _, _ string, _ []string, _ time.Duration) error {
				bound, ok := ctx.Deadline()
				if !ok || time.Until(bound) > remaining {
					t.Error("version backend lacks bounded whole-call context")
				}
				if deadline {
					close(fired)
				} else {
					release()
				}
				<-ctx.Done()
				return ctx.Err()
			})
			if deadline {
				requireLaunchTimeout(t, err)
			} else {
				var unavailable *LaunchGitUnavailableError
				if !errors.As(err, &unavailable) || !errors.Is(err, context.Canceled) {
					t.Errorf("parent cancellation lost: %v", err)
				}
			}
		})
	}
	t.Run("injected_probe_budget", func(t *testing.T) {
		fired := make(chan struct{})
		calls, engineCalls := 0, 0
		parent := execproc.WithTimeoutSource(t.Context(), func(time.Duration) <-chan struct{} { engineCalls++; return nil })
		source := func(timeout time.Duration) <-chan struct{} {
			calls++
			if timeout <= 0 || timeout > remaining {
				t.Errorf("probe source allowance = %s", timeout)
			}
			return fired
		}
		err := testLaunchGitVerification(t, parent, remaining, source).checkVersion("/fixture", "", nil, func(ctx context.Context, _, _ string, _ []string, bound time.Duration) error {
			if bound != launchGitBudget {
				t.Errorf("version subprocess allowance = %s, want fixed %s", bound, launchGitBudget)
			}
			if calls != 1 {
				t.Error("version context ignored injected probe timeout source")
				return context.Canceled // A missing timer must fail promptly, never hang.
			}
			if execproc.TimeoutSourceFromContext(ctx) != nil {
				t.Error("engine timer source reached Git checker")
			}
			close(fired)
			<-ctx.Done()
			return ctx.Err()
		})
		requireLaunchTimeout(t, err)
		if parent.Err() != nil || engineCalls != 0 {
			t.Errorf("probe changed engine timer/parent: calls=%d err=%v", engineCalls, parent.Err())
		}
	})
}
