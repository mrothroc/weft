//go:build darwin || linux

package runcomposition

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/procidentity"
)

func TestWedgedProcessDrainGaugeReturnsToBaseline(t *testing.T) {
	baseline := executor.EngineDrainerCount()
	for range 3 {
		ready, source := terminationReadiness(t)
		binary := filepath.Join(t.TempDir(), "engine")
		executortest.WriteFakeEngine(t, binary, "#!/bin/sh\ntrap '' TERM\n"+ready)
		registry := iexecutor.NewExecutorRegistry()
		registry.RegisterAdapter("fixture", func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) {
			return &cliexec.CLIExecutor{Binary: binary, Stdin: true, PrepareArgs: func(ctx context.Context, _ string, args []string) ([]string, error) {
				b, _ := executor.LeaseBindingFromContext(ctx)
				return append(args, b.TaskID), nil
			}}, nil
		})
		if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "fixture", Adapter: "fixture"}}); err != nil {
			t.Fatal(err)
		}
		engine, err := EngineFactoryFromRegistry(registry)("fixture")
		if err != nil {
			t.Fatal(err)
		}
		parent := executor.WithAttemptDrain(t.Context())
		ctx, release := executor.ExecutionAttemptContext(execproc.WithTimeoutSource(parent, source), time.Hour)
		done := make(chan error, 1)
		go func() {
			_, err := executor.ExecuteObserved(parent, ctx, engine, executor.TaskLease{TaskID: "wedged", TaskSpec: []byte(`{"task":{"id":"wedged"}}`)}, &executor.Workspace{RootDir: t.TempDir()}, executor.ExternalEffectInvocation{})
			done <- err
		}()
		select {
		case err := <-done:
			if err == nil || ctx.Err() != context.DeadlineExceeded {
				t.Errorf("wedged invocation did not reach timeout: ctx=%v err=%v", ctx.Err(), err)
			}
		case <-time.After(execproc.EngineTerminationGrace + 3*time.Second):
			t.Errorf("drain barrier exceeded TERM/grace/KILL budget; active=%d baseline=%d", executor.EngineDrainerCount(), baseline)
			select {
			case <-done:
			case <-time.After(20 * time.Second):
				t.Fatal("fixture did not finish cleanup")
			}
		}
		release()
		if executor.EngineDrainerCount() != baseline {
			t.Fatalf("drain count=%d baseline=%d", executor.EngineDrainerCount(), baseline)
		}
		if executor.AttemptDrainFromContext(parent).Unknown() {
			t.Fatal("real joined/censused child remained unknown")
		}
	}
}

type terminationLoopBackend struct {
	mu       sync.Mutex
	leases   []executor.TaskLease
	reports  []string
	complete chan struct{}
}

func (b *terminationLoopBackend) LeaseTask(context.Context) (*executor.TaskLease, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.leases) == 0 {
		return nil, executor.ErrNoTasks
	}
	l := b.leases[0]
	b.leases = b.leases[1:]
	return &l, nil
}
func (*terminationLoopBackend) RenewLease(_ context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	now := time.Now().UTC()
	return worker.LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}, nil
}
func (*terminationLoopBackend) Register(context.Context, worker.WorkerIdentity) (worker.RegisterResponse, error) {
	return worker.RegisterResponse{Accepted: true, HeartbeatInterval: 30 * time.Second}, nil
}
func (*terminationLoopBackend) Heartbeat(context.Context) (worker.HeartbeatResponse, error) {
	return worker.HeartbeatResponse{OK: true}, nil
}
func (*terminationLoopBackend) Close() error                                        { return nil }
func (*terminationLoopBackend) AckTask(context.Context, string) error               { return nil }
func (*terminationLoopBackend) Progress(context.Context, string, int, string) error { return nil }
func (b *terminationLoopBackend) Fail(_ context.Context, _ string, reason string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reports = append(b.reports, reason)
	return nil
}
func (b *terminationLoopBackend) Complete(context.Context, string, executor.RunResult) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reports = append(b.reports, "complete")
	close(b.complete)
	return nil
}
func (*terminationLoopBackend) Escalate(context.Context, string, executor.EscalationEvent) error {
	return errors.New("unexpected escalation")
}

type terminationLoopGates struct{}

func (terminationLoopGates) RunGates(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
	return &gate.RunResult{Accepted: true}, nil
}

func TestPoolEngineKeepsTemporaryPushDisabled(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	repo, scratch := t.TempDir(), t.TempDir()
	for _, args := range [][]string{{"-C", repo, "init", "-q"}, {"-C", repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@invalid", "commit", "--allow-empty", "-qm", "base"}} {
		if out, err := exec.CommandContext(t.Context(), "git", args...).CombinedOutput(); err != nil {
			t.Fatalf("fixture git: %v: %s", err, out)
		}
	}
	binary := filepath.Join(scratch, "engine")
	executortest.WriteFakeEngine(t, binary, `#!/bin/sh
set -eu
temp=${TMPDIR:-/tmp}
fixture=$(mktemp -d "${temp%/}/weft-pool-push.XXXXXX")
trap 'rm -rf -- "$fixture"' EXIT
git init -q --bare "$fixture/bare.git"
status=0
git push "$fixture/bare.git" HEAD:refs/heads/fixture >"${0%/*}/push.log" 2>&1 || status=$?
git --git-dir="$fixture/bare.git" for-each-ref >"${0%/*}/refs"
test "$status" -eq 128
`)
	registry := iexecutor.NewExecutorRegistry()
	registry.RegisterAdapter("fixture", func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) {
		return &cliexec.CLIExecutor{Binary: binary}, nil
	})
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "fixture", Adapter: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	ref := executor.LeaseRef{Token: "pool-fixture", Generation: "generation-a"}
	backend := &terminationLoopBackend{complete: make(chan struct{}), leases: []executor.TaskLease{{
		TaskID: "pool", ExecutionID: "pool-exec", LeaseToken: ref.Token, LeaseGeneration: ref.Generation, LeaseTimeout: time.Minute, RequiredEngine: "fixture", TaskSpec: []byte(`{"task":{"id":"pool"}}`),
		Run: executor.RunBinding{RunID: "pool-run", Attempt: 1, DispatchedAt: time.Now().UTC(), Placement: "pool", Lease: ref},
	}}}
	provisioner, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: filepath.Join(scratch, "workspaces"), SourceRoot: repo})
	if err != nil {
		t.Fatal(err)
	}
	loop := worker.NewWorkerLoop(backend, backend, backend, EngineFactoryFromRegistry(registry), provisioner, terminationLoopGates{}, worker.WorkerIdentity{WorkerID: "pool-fixture"}, 1, time.Millisecond, time.Millisecond)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx) }()
	select {
	case <-backend.complete:
		cancel()
		<-done
	case err := <-done:
		t.Fatalf("pool worker exited before completing the fixture: %v", err)
	}
	output, err := os.ReadFile(filepath.Join(scratch, "push.log"))
	if err != nil || !strings.Contains(string(output), "fatal: transport 'weft-disabled-push' not allowed") {
		t.Fatalf("pool fixture push: %v: %s", err, output)
	}
	refs, err := os.ReadFile(filepath.Join(scratch, "refs"))
	if err != nil || len(refs) != 0 {
		t.Fatalf("pool destination refs: %v: %s", err, refs)
	}
}

func TestSameWorkerSlotCompletesAfterKilledAttemptAndKeepsDirtyWork(t *testing.T) {
	ready, source := terminationReadiness(t)
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(t.TempDir(), "engine")
	executortest.WriteFakeEngine(t, binary, "#!/bin/sh\ncase \"$1\" in first)\ntrap '' TERM\nprintf dirty > uncommitted.txt\n"+ready+";;\n*) printf done;;\nesac\n")
	registry := iexecutor.NewExecutorRegistry()
	registry.RegisterAdapter("fixture", func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) {
		return &cliexec.CLIExecutor{Binary: binary, Stdin: true, PrepareArgs: func(ctx context.Context, _ string, args []string) ([]string, error) {
			b, _ := executor.LeaseBindingFromContext(ctx)
			return append(args, b.TaskID), nil
		}}, nil
	})
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "fixture", Adapter: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	b := &terminationLoopBackend{complete: make(chan struct{})}
	for _, id := range []string{"first", "second"} {
		ref := executor.LeaseRef{Token: id + "-private-token", Generation: "generation-a"}
		b.leases = append(b.leases, executor.TaskLease{TaskID: id, ExecutionID: id + "-exec", LeaseToken: ref.Token, LeaseGeneration: ref.Generation, LeaseTimeout: time.Minute, RequiredEngine: "fixture", TaskSpec: []byte(fmt.Sprintf(`{"task":{"id":%q}}`, id)), Run: executor.RunBinding{RunID: id + "-run", Attempt: 1, DispatchedAt: time.Now().UTC(), Placement: "pool", Lease: ref}, Contract: executor.TaskContract{ExecutionTimeout: time.Hour}})
	}
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=fixture", "-c", "user.email=fixture@invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "base"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("fixture git: %v %s", err, out)
		}
	}
	p, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: root, SourceRoot: repo})
	if err != nil {
		t.Fatal(err)
	}
	loop := worker.NewWorkerLoop(b, b, b, EngineFactoryFromRegistry(registry), p, terminationLoopGates{}, worker.WorkerIdentity{WorkerID: "same-worker"}, 1, time.Millisecond, time.Millisecond)
	var armed atomic.Int32
	gatedSource := func(d time.Duration) <-chan struct{} {
		if armed.Add(1) == 1 {
			return source(d)
		}
		return nil
	}
	ctx, cancel := context.WithCancel(execproc.WithTimeoutSource(t.Context(), gatedSource))
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx) }()
	select {
	case <-b.complete:
	case <-time.After(20 * time.Second):
		t.Fatal("same worker slot did not complete second task")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("worker did not join")
	}
	b.mu.Lock()
	reports := append([]string(nil), b.reports...)
	b.mu.Unlock()
	if len(reports) != 2 || reports[0] != executor.ExecutionTimeoutReason || reports[1] != "complete" {
		t.Fatalf("terminal reports=%v", reports)
	}
	heldRoot, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = heldRoot.Close() }()
	found := false
	if err := fs.WalkDir(heldRoot.FS(), ".", func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && d.Name() == "uncommitted.txt" {
			data, err := fs.ReadFile(heldRoot.FS(), path)
			if err != nil {
				return err
			}
			found = string(data) == "dirty"
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("dirty managed workspace lost")
	}

}

func terminationReadiness(t *testing.T) (string, func(time.Duration) <-chan struct{}) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ready")
	done := make(chan struct{})
	fired := make(chan struct{})
	stop := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				if _, err := os.Stat(path); err == nil {
					close(fired)
					return
				}
			}
		}
	}()
	t.Cleanup(func() { close(stop); <-done })
	return fmt.Sprintf("printf ready > %q\nwhile :; do sleep 1; done\n", path), func(time.Duration) <-chan struct{} { return fired }
}

type terminationUnavailableCensus struct{}

func (terminationUnavailableCensus) Capture(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
	return (procidentity.ExecutionProbe{}).Capture(ctx, pid)
}

func (terminationUnavailableCensus) Census(context.Context) ([]execproc.ProcessIdentity, error) {
	return nil, errors.New("census-secret-canary")
}
func TestCancelledStreamKeepsTypedUnknownCauseOutsideEvents(t *testing.T) {
	ready, source := terminationReadiness(t)
	binary := filepath.Join(t.TempDir(), "engine")
	executortest.WriteFakeEngine(t, binary, "#!/bin/sh\ntrap '' TERM\n"+ready)
	registry := iexecutor.NewExecutorRegistry()
	registry.RegisterAdapter("fixture", func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) {
		return &cliexec.CLIExecutor{Binary: binary, Stdin: true}, nil
	})
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "fixture", Adapter: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	engine, err := EngineFactoryFromRegistry(registry)("fixture")
	if err != nil {
		t.Fatal(err)
	}
	parent := executor.WithAttemptDrain(execproc.WithProcessIdentityProbe(t.Context(), terminationUnavailableCensus{}))
	ctx, release := executor.ExecutionAttemptContext(execproc.WithTimeoutSource(parent, source), time.Hour)
	defer release()
	_, err = executor.ExecuteObserved(parent, ctx, engine, executor.TaskLease{TaskID: "unknown", TaskSpec: []byte(`{"task":{"id":"unknown"}}`)}, &executor.Workspace{RootDir: t.TempDir()}, executor.ExternalEffectInvocation{})
	var observation *execproc.ProcessObservationError
	if !errors.As(err, &observation) || observation.Evidence == nil || observation.Evidence.DrainKnown || !executor.AttemptDrainFromContext(parent).Unknown() {
		t.Fatalf("cancelled stream lost trusted typed completion: %v", err)
	}
	if strings.Contains(err.Error(), "census-secret-canary") {
		t.Fatalf("raw completion cause escaped safe renderer: %v", err)
	}
}
