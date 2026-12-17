//go:build darwin || linux

package runcomposition

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/config"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/executor/stdio"
)

func TestPoolFailedLeaseBranchDisposition(t *testing.T) {
	runPoolBranchFixture(t, false)
}

func TestPoolStdioCommitIdentity(t *testing.T) {
	runPoolBranchFixture(t, true)
}

func runPoolBranchFixture(t *testing.T, commit bool) {
	t.Helper()
	git := func(root string, args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", root, "--no-optional-locks"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s / %v", args, out, err)
		}
		return strings.TrimSpace(string(out))
	}
	head := git(".", "rev-parse", "HEAD")
	status := git(".", "status", "--porcelain=v1", "--untracked-files=all")
	t.Cleanup(func() {
		if git(".", "rev-parse", "HEAD") != head || git(".", "status", "--porcelain=v1", "--untracked-files=all") != status {
			t.Error("source checkout changed during pool fixture")
		}
	})
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	repo, scratch := t.TempDir(), t.TempDir()
	git(repo, "init", "-q")
	git(repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@invalid", "commit", "--allow-empty", "-qm", "base")
	binary := filepath.Join(scratch, "engine")
	script := "#!/bin/sh\nexit 42\n"
	if commit {
		script = `#!/bin/sh
set -eu
read -r request
echo answer > result
git add result
git commit -qm result
echo '{"action":"complete","task_id":"pool","evidence":[]}'
`
	}
	executortest.WriteFakeEngine(t, binary, script)
	registry := iexecutor.NewExecutorRegistry()
	registry.RegisterAdapter("fixture", stdio.NewFactory())
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "fixture", Adapter: "fixture", BinaryPath: binary, MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	ref := executor.LeaseRef{Token: "pool-fixture", Generation: "generation-a"}
	backend := &terminationLoopBackend{complete: make(chan struct{}), leases: []executor.TaskLease{{
		TaskID: "pool", ExecutionID: "pool-exec", LeaseToken: ref.Token, LeaseGeneration: ref.Generation,
		LeaseTimeout: time.Minute, RequiredEngine: "fixture", TaskSpec: []byte(`{"task":{"id":"pool"}}`),
		Run: executor.RunBinding{RunID: "pool-run", Attempt: 1, DispatchedAt: time.Now().UTC(), Placement: "pool", Lease: ref},
	}}}
	provider, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: filepath.Join(scratch, "worktrees"), SourceRoot: repo})
	if err != nil {
		t.Fatal(err)
	}
	cleaned := make(chan error, 1)
	loop := worker.NewWorkerLoop(backend, backend, backend, EngineFactoryFromRegistry(registry),
		branchTestPoolProvisioner{provider.(executor.LeaseWorkspaceProvisioner), cleaned},
		terminationLoopGates{}, worker.WorkerIdentity{WorkerID: "pool-fixture"}, 1, time.Millisecond, time.Millisecond)
	parent, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ctx := execproc.WithProcessIdentityProbe(parent, branchTestPoolProbe{})
	const identity = "Pool Worker <pool@example.invalid>"
	if commit {
		id, err := config.ParseCommitIdentity(identity)
		if err != nil {
			t.Fatal(err)
		}
		ctx = cliexec.WithRunCommitIdentity(ctx, id)
	}
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx) }()
	select {
	case err := <-cleaned:
		cancel()
		<-done
		if err != nil {
			t.Fatalf("pool cleanup: %v", err)
		}
	case err := <-done:
		t.Fatalf("pool loop exited before cleanup: %v", err)
	case <-ctx.Done():
		t.Fatalf("pool loop did not clean up: %v / %v", ctx.Err(), <-done)
	}
	if commit {
		if len(backend.reports) != 1 || backend.reports[0] != "complete" {
			t.Fatalf("wanted one pool completion, got %v", backend.reports)
		}
		branch := git(repo, "for-each-ref", "--format=%(refname)", "refs/heads/weft/lease")
		if branch == "" || git(repo, "show", "-s", "--format=%an <%ae>%n%cn <%ce>", branch) != identity+"\n"+identity {
			t.Fatalf("expected pool author and committer on retained branch %q", branch)
		}
		return
	}
	if len(backend.reports) != 1 || backend.reports[0] == "complete" {
		t.Fatalf("wanted one pool Fail, got %v", backend.reports)
	}
	if got := git(repo, "for-each-ref", "--format=%(refname)", "refs/heads/weft/lease"); got != "" {
		t.Fatalf("pool failure left unmoved lease ref %q", got)
	}
}

type branchTestPoolProvisioner struct {
	executor.LeaseWorkspaceProvisioner
	cleaned chan error
}

func (p branchTestPoolProvisioner) ScopeManagedLease(ref executor.LeaseRef, heartbeat time.Duration, now time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	scoped, err := p.LeaseWorkspaceProvisioner.ScopeManagedLease(ref, heartbeat, now)
	if err != nil {
		return nil, err
	}
	return branchTestPoolProvisioner{scoped, p.cleaned}, nil
}

func (p branchTestPoolProvisioner) Cleanup(ctx context.Context, ws *executor.Workspace) error {
	err := p.LeaseWorkspaceProvisioner.Cleanup(ctx, ws)
	p.cleaned <- err
	return err
}

type branchTestPoolProbe struct{}

func (branchTestPoolProbe) Capture(_ context.Context, pid int) (execproc.ProcessIdentity, error) {
	return execproc.ProcessIdentity{PID: pid, Group: pid, Birth: "pool branch fixture"}, nil
}

func (branchTestPoolProbe) Census(ctx context.Context) ([]execproc.ProcessIdentity, error) {
	scope, ok := execproc.CensusScopeFromContext(ctx)
	if !ok {
		return nil, errors.New("fixture census lacks leader")
	}
	err := syscall.Kill(scope.Leader.PID, 0)
	if errors.Is(err, syscall.ESRCH) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return []execproc.ProcessIdentity{scope.Leader}, nil
}
