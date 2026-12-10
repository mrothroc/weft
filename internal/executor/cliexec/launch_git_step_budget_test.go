package cliexec

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/executor/executortest"
)

func TestLaunchGitStepBudget(t *testing.T) {
	// Every step is bounded by the ceiling; the version subprocess bound is the
	// fixed ceiling so overlapping launches can share one probe.
	const wantStep = launchGitBudget
	t.Run("fresh_steps_within_total", func(t *testing.T) {
		started := time.Now().Add(-time.Second)
		v, cancel := newLaunchGitVerification(t.Context(), 0, started, launchGitHooks{})
		defer cancel()
		var previous context.Context
		for range 2 {
			err := v.checkVersion("/fixture", "", nil, func(ctx context.Context, _, _ string, _ []string, bound time.Duration) error {
				if bound != wantStep {
					t.Errorf("version subprocess bound = %s, want %s", bound, wantStep)
				}
				if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(started.Add(launchGitBudget)) {
					t.Errorf("version step deadline = %v, want the verification ceiling", deadline)
				}
				if ctx == previous {
					t.Error("next step reused the previous step context")
				}
				previous = ctx
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		if !v.deadline.Equal(started.Add(5 * time.Second)) {
			t.Error("steps changed the verification ceiling")
		}
	})
	t.Run("remaining_total_caps_step", func(t *testing.T) {
		started := time.Now().Add(-4 * time.Second)
		v, cancel := newLaunchGitVerification(t.Context(), 0, started, launchGitHooks{})
		defer cancel()
		deadline := started.Add(launchGitBudget)
		err := v.checkVersion("/fixture", "", nil, func(ctx context.Context, _, _ string, _ []string, bound time.Duration) error {
			if actual, ok := ctx.Deadline(); !ok || !actual.Equal(deadline) || bound != wantStep {
				t.Errorf("deadline = %v, subprocess bound = %s, want %v and %s", actual, bound, deadline, wantStep)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		assertGitStepLimit(t, v.interruption(launchGitVersion, deadline), "verification", launchGitBudget)
	})
	t.Run("total_expires_between_steps", func(t *testing.T) {
		fired := make(chan struct{})
		ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
		defer stop()
		v, cancel := newLaunchGitVerification(ctx, 0, time.Now(), launchGitHooks{
			timeoutSource: func(time.Duration) <-chan struct{} { return fired },
		})
		defer cancel()
		check := func(_ context.Context, _, _ string, _ []string, _ time.Duration) error { return nil }
		if err := v.checkVersion("/fixture", "", nil, check); err != nil {
			t.Fatal(err)
		}
		close(fired)
		select {
		case <-v.ctx.Done():
		case <-ctx.Done():
			t.Fatal("verification timer did not fire")
		}
		err := v.checkVersion("/fixture", "", nil, func(context.Context, string, string, []string, time.Duration) error {
			t.Error("next probe started after the total expired")
			return nil
		})
		assertGitStepLimit(t, err, "verification", 5*time.Second)
	})
	for _, kind := range []string{"invocation", "parent deadline"} {
		t.Run(kind+"_wins", func(t *testing.T) {
			start := time.Now()
			parent := t.Context()
			invocation := time.Second
			fired := make(chan struct{})
			if kind == "parent deadline" {
				// The parent expires through its own signal at its advertised deadline.
				timed, cancel := execproc.TimeoutContext(parent, time.Second, func(time.Duration) <-chan struct{} { return fired })
				defer cancel()
				parent = advertisedDeadlineContext{Context: timed, deadline: start.Add(time.Second)}
				invocation = 0
			}
			v, cancel := newLaunchGitVerification(parent, invocation, start, launchGitHooks{})
			defer cancel()
			err := v.checkVersion("/fixture", "", nil, func(ctx context.Context, _, _ string, _ []string, bound time.Duration) error {
				if bound != wantStep {
					t.Errorf("version subprocess bound = %s, want fixed %s", bound, wantStep)
				}
				if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(start.Add(time.Second)) {
					t.Error("step context did not inherit earlier deadline")
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if kind == "parent deadline" {
				close(fired)
				<-parent.Done()
			}
			assertGitStepLimit(t, v.interruption(launchGitVersion, start.Add(time.Second)), kind, time.Second)
		})
	}
	t.Run("advertised_parent_deadline_is_not_expiry", func(t *testing.T) {
		// A source-driven attempt timer advertises a wall deadline before it
		// fires. Only the parent's own expiry is a parent-deadline timeout.
		start := time.Now()
		parent := advertisedDeadlineContext{Context: t.Context(), deadline: start.Add(time.Second)}
		v, cancel := newLaunchGitVerification(parent, 0, start, launchGitHooks{})
		defer cancel()
		if err := v.interruption(launchGitVersion, start.Add(time.Second)); err != nil {
			t.Fatalf("live parent past its advertised deadline refused: %v", err)
		}
	})
}

// TestLaunchGitScratchPreparationHasNoStepAllowance pins that preparing the ad
// hoc scratch, which runs no Git child and cannot be interrupted, is bounded by
// the verification ceiling alone, like every other step. A filesystem stall
// there once discarded a completed preparation and refused the launch.
func TestLaunchGitScratchPreparationHasNoStepAllowance(t *testing.T) {
	const bound = time.Millisecond
	outlast := func() (struct{}, error) {
		time.Sleep(5 * bound)
		return struct{}{}, nil
	}
	limit := func(t *testing.T, err error, step launchGitStep, kind string, budget time.Duration) {
		t.Helper()
		var timeout *LaunchGitTimeoutError
		if !errors.As(err, &timeout) || timeout.BudgetKind != kind || timeout.Budget != budget || timeout.Step != string(step) {
			t.Fatalf("timeout = %v, want %s %s during %s", err, budget, kind, step)
		}
	}
	t.Run("slow_scratch_within_ceiling_launches", func(t *testing.T) {
		v, cancel := newLaunchGitVerification(t.Context(), 0, time.Now(), launchGitHooks{})
		defer cancel()
		if _, err := runLaunchGitStep(v, launchGitScopedConfig, outlast, nil); err != nil {
			t.Fatalf("completed scratch preparation refused: %v", err)
		}
		// verifyLaunchGit rechecks the last step once preparation returns.
		if err := v.interruption(v.step, time.Now()); err != nil {
			t.Fatalf("launch refused after a completed scratch preparation: %v", err)
		}
	})
	t.Run("ceiling_still_refuses_scratch", func(t *testing.T) {
		started := time.Now().Add(bound - launchGitBudget)
		v, cancel := newLaunchGitVerification(t.Context(), 0, started, launchGitHooks{})
		defer cancel()
		_, err := runLaunchGitStep(v, launchGitScopedConfig, outlast, nil)
		limit(t, err, launchGitScopedConfig, "verification", launchGitBudget)
	})
}

// advertisedDeadlineContext reports a deadline that only its embedded context's
// own signal enforces, like an armed attempt timer driven by a TimeoutSource.
type advertisedDeadlineContext struct {
	context.Context
	deadline time.Time
}

func (c advertisedDeadlineContext) Deadline() (time.Time, bool) { return c.deadline, true }

func assertGitStepLimit(t *testing.T, err error, kind string, budget time.Duration) {
	t.Helper()
	var timeout *LaunchGitTimeoutError
	if !errors.As(err, &timeout) || timeout.BudgetKind != kind || timeout.Budget != budget ||
		timeout.Step != string(launchGitVersion) || timeout.Command != "git --version" {
		t.Fatalf("timeout = %v, want %s %s for git --version", err, budget, kind)
	}
}

// TestLaunchGitStepStallWithinCeilingLaunches pins that a single Git step is
// bounded by the verification ceiling alone. A shared host once stalled one
// `git remote` exec past 2s at a load average of 31 and the launch was refused,
// although every other step of that verification finishes in well under a
// second (vmq 20261206T043030-36844-t8656-measure-m4: per-step max 182ms,
// total max 534ms over 720 loaded samples).
func TestLaunchGitStepStallWithinCeilingLaunches(t *testing.T) {
	t.Run("deadline_is_the_ceiling", func(t *testing.T) {
		started := time.Now()
		v, cancel := newLaunchGitVerification(t.Context(), 0, started, launchGitHooks{})
		defer cancel()
		stepStarted := time.Now()
		stop, err := v.startStep(launchGitRemotes, stepStarted)
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		if deadline, ok := v.stepCtx.Deadline(); !ok || !deadline.Equal(v.deadline) {
			t.Fatalf("step deadline = %v, want the verification ceiling %v", deadline, v.deadline)
		}
		if err := v.interruption(launchGitRemotes, stepStarted.Add(2500*time.Millisecond)); err != nil {
			t.Fatalf("a step stalled past 2s within the ceiling refused: %v", err)
		}
		err = v.interruption(launchGitRemotes, started.Add(launchGitBudget))
		var timeout *LaunchGitTimeoutError
		if !errors.As(err, &timeout) || timeout.BudgetKind != "verification" || timeout.Budget != launchGitBudget ||
			timeout.Step != string(launchGitRemotes) || timeout.Command != "git remote" || !errors.Is(err, errLaunchGit) {
			t.Fatalf("past the ceiling = %v, want a %s verification timeout naming remote listing", err, launchGitBudget)
		}
	})
	t.Run("stalled_remote_listing_launches", func(t *testing.T) {
		if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
			t.Skip("Git metadata fixture")
		}
		f := newLaunchGitFixture(t, "modern")
		marker := filepath.Join(f.root, "engine-started")
		executortest.WriteFakeEngine(t, f.engine, "#!/bin/sh\nprintf started > engine-started\n")
		setGitFixtureControl(t, "STALL_REMOTES", "2200ms")
		r := Run(t.Context(), Invocation{Binary: f.engine, Dir: f.root})
		if r.Class != execproc.Success {
			t.Fatalf("launch with a 2.2s remote listing refused: %v %s", r.Err, r.Stderr)
		}
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("engine did not start: %v", err)
		}
		trace, _ := os.ReadFile(filepath.Join(f.root, ".git", "git-fixture.trace"))
		if !strings.Contains(string(trace), "remotes\n") {
			t.Fatalf("fixture never listed remotes: %q", trace)
		}
	})
}
