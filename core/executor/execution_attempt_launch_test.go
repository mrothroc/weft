//go:build darwin || linux

package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/gate"
)

// gatedGit puts a git wrapper first on PATH. Every `ls-remote`, which is how the
// external-effect baseline and post-attempt observation read remote refs,
// records that it started and then waits until the gate is open. Every other git
// command runs straight through. The wrapper hard-codes its gate directory
// because the effect reader does not pass the test's environment to git.
type gatedGit struct{ dir string }

func newGatedGit(t *testing.T) *gatedGit {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	g := &gatedGit{dir: t.TempDir()}
	bin := filepath.Join(g.dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("#!/bin/sh\nfor a in \"$@\"; do\n  if [ \"$a\" = ls-remote ]; then\n    : > '%s/read.'$$\n    while [ ! -e '%s/open' ]; do sleep 0.01; done\n    break\n  fi\ndone\nexec '%s' \"$@\"\n", g.dir, g.dir, real)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return g
}

func (g *gatedGit) open(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(g.dir, "open"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (g *gatedGit) shut(t *testing.T) {
	t.Helper()
	if err := os.Remove(filepath.Join(g.dir, "open")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func (g *gatedGit) reads(t *testing.T) int {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(g.dir, "read.*"))
	if err != nil {
		t.Fatal(err)
	}
	return len(matches)
}

func (g *gatedGit) waitReads(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for g.reads(t) < n {
		if time.Now().After(deadline) {
			t.Fatalf("remote-ref reads=%d, want >= %d", g.reads(t), n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// launchClock is a TimeoutSource that records each time an execution timer is
// armed, with the number of remote-ref reads that had started by then, and lets
// the test fire any armed timer.
type launchClock struct {
	t     *testing.T
	g     *gatedGit
	mu    sync.Mutex
	armed []int
	fire  []chan struct{}
}

func (c *launchClock) source(time.Duration) <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.armed = append(c.armed, c.g.reads(c.t))
	ch := make(chan struct{})
	c.fire = append(c.fire, ch)
	return ch
}

func (c *launchClock) arms() []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]int(nil), c.armed...)
}

func (c *launchClock) fireAt(i int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	close(c.fire[i])
}

func managedEffectProbe(t *testing.T) (TaskLease, *flatProbeProvisioner, *flatProbeSource, *gatedGit) {
	t.Helper()
	g := newGatedGit(t)
	lease, p, source, repo := newFlatManagedProbe(t)
	remote := filepath.Join(t.TempDir(), "remote.git")
	worktreeCharacterizationGit(t, repo, "init", "--bare", "-q", remote)
	worktreeCharacterizationGit(t, repo, "remote", "add", "origin", remote)
	lease.Contract.ExecutionTimeout = time.Hour
	return lease, p, source, g
}

// The execution_timeout caps the engine attempt, so its timer starts when the
// engine is launched. The external-effect baseline that precedes the launch is
// bounded by the external-effect check options, not by the engine's budget.
func TestExecutionTimeoutStartsAtEngineLaunch(t *testing.T) {
	lease, p, source, g := managedEffectProbe(t)
	clock := &launchClock{t: t, g: g}
	launched := 0
	engine := attemptEffectEngine(func(context.Context, *Workspace) (gate.StageOutput, error) {
		launched++
		if n := len(clock.arms()); n != 1 {
			t.Errorf("engine launched with %d armed execution timers, want 1", n)
		}
		return gate.StageOutput{Data: "done"}, nil
	})
	rt := NewRunnerRuntime(lease, p, engine, flatProbeGates{flatProbeAccept}, source)
	done := make(chan error, 1)
	go func() {
		done <- rt.Run(withEffectFixtureGrant(execproc.WithTimeoutSource(t.Context(), clock.source), lease))
	}()
	g.waitReads(t, 1)
	if arms := clock.arms(); len(arms) != 0 {
		t.Fatalf("execution timer armed while the external-effect baseline was still reading remote refs: %v", arms)
	}
	g.open(t)
	if err := <-done; err != nil {
		t.Fatalf("run: %v", err)
	}
	if arms := clock.arms(); launched != 1 || len(arms) != 1 || arms[0] < 1 {
		t.Fatalf("launched=%d arms=%v, want one timer armed after the baseline read", launched, arms)
	}
}

// Moving the baseline out of the engine's budget leaves it bounded by its own
// check timeout: a hung remote read ends with the typed check refusal, the
// engine is never launched and no execution timer is armed.
func TestHungExternalEffectBaselineEndsWithinItsOwnBound(t *testing.T) {
	lease, p, source, g := managedEffectProbe(t)
	clock := &launchClock{t: t, g: g}
	engine := attemptEffectEngine(func(context.Context, *Workspace) (gate.StageOutput, error) {
		t.Error("engine launched after a hung baseline")
		return gate.StageOutput{}, nil
	})
	rt := NewRunnerRuntime(lease, p, engine, flatProbeGates{flatProbeAccept}, source)
	ctx := WithExternalEffectCheckOptions(execproc.WithTimeoutSource(t.Context(), clock.source), ExternalEffectCheckOptions{Timeout: 500 * time.Millisecond, EndpointTimeout: 500 * time.Millisecond})
	start := time.Now()
	err := rt.Run(withEffectFixtureGrant(ctx, lease))
	elapsed := time.Since(start)
	var check *ExternalEffectCheckError
	if !errors.As(err, &check) {
		t.Fatalf("hung baseline = %v, want ExternalEffectCheckError", err)
	}
	if g.reads(t) == 0 {
		t.Fatal("instrument failure: the baseline never reached the remote read")
	}
	if arms := clock.arms(); len(arms) != 0 {
		t.Fatalf("execution timer armed for an engine that never launched: %v", arms)
	}
	if elapsed > 15*time.Second {
		t.Fatalf("hung baseline took %s, want it ended by its own 500ms check bound", elapsed)
	}
}

// A slow engine still times out at execution_timeout, and a transient retry
// arms its own timer at its own engine launch, after that attempt's baseline.
func TestSlowEngineTimesOutAtExecutionTimeoutOnEachLaunch(t *testing.T) {
	lease, p, source, g := managedEffectProbe(t)
	g.open(t)
	clock := &launchClock{t: t, g: g}
	calls := 0
	var atLaunch []int
	engine := attemptEffectEngine(func(ctx context.Context, _ *Workspace) (gate.StageOutput, error) {
		calls++
		atLaunch = append(atLaunch, g.reads(t))
		if calls == 1 {
			return gate.StageOutput{}, errors.New("529 overloaded")
		}
		clock.fireAt(len(clock.arms()) - 1)
		<-ctx.Done()
		return gate.StageOutput{Data: "late"}, nil
	})
	rt := NewRunnerRuntime(lease, p, engine, flatProbeGates{flatProbeAccept}, source)
	rt.transientRetryMax = 1
	rt.retryWaitFunc = func(context.Context, time.Duration) error { return nil }
	err := rt.Run(withEffectFixtureGrant(execproc.WithTimeoutSource(t.Context(), clock.source), lease))
	if !errors.Is(err, ErrExecutionTimeout) || source.fails != 1 || len(source.results) != 0 {
		t.Fatalf("slow retried engine: err=%v fails=%d completes=%d, want one execution timeout", err, source.fails, len(source.results))
	}
	arms := clock.arms()
	if calls != 2 || len(arms) != 2 {
		t.Fatalf("calls=%d arms=%v, want one timer per engine launch", calls, arms)
	}
	for i := range arms {
		if arms[i] < 1 || arms[i] != atLaunch[i] {
			t.Fatalf("remote-ref reads at timer start=%v, at engine launch=%v: each timer must start after its own attempt's baseline, at its launch", arms, atLaunch)
		}
	}
}

// The post-attempt observation also sits outside the engine's budget: a timer
// that would have expired while it reads remote refs, after the engine has
// returned, is not an execution timeout.
func TestPostAttemptObservationIsNotAnExecutionTimeout(t *testing.T) {
	lease, p, source, g := managedEffectProbe(t)
	g.open(t)
	clock := &launchClock{t: t, g: g}
	ran := make(chan int, 1)
	engine := attemptEffectEngine(func(context.Context, *Workspace) (gate.StageOutput, error) {
		g.shut(t)
		ran <- g.reads(t)
		return gate.StageOutput{Data: "done"}, nil
	})
	rt := NewRunnerRuntime(lease, p, engine, flatProbeGates{flatProbeAccept}, source)
	done := make(chan error, 1)
	go func() {
		done <- rt.Run(withEffectFixtureGrant(execproc.WithTimeoutSource(t.Context(), clock.source), lease))
	}()
	g.waitReads(t, <-ran+1)
	// The engine has returned and the observation is blocked on its remote read.
	clock.fireAt(0)
	g.open(t)
	if err := <-done; err != nil || errors.Is(err, ErrExecutionTimeout) || source.fails != 0 || len(source.results) != 1 {
		t.Fatalf("expiry during the post-attempt observation: err=%v fails=%d completes=%d", err, source.fails, len(source.results))
	}
}
