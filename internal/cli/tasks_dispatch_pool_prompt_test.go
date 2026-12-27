//go:build darwin || linux

package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreworker "wefthq.dev/weft/core/worker"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/builtins"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/testutil/clifixture"
)

const poolPromptCommitRule = "Commit your changes locally on the current branch; do not push."

const poolPromptLocalRunPreamble = "Keep this run local. Do not push, create remote references, or publish through external services. The coordinator or operator handles integration.\n" +
	"Never stage or force-add new paths under the repository's .weft/ directory. Edits and deletions of tracked files there are allowed.\n" +
	"Leave declared outputs on disk for the runner to publish and finish an artifact-only turn without a commit. The commit instructions below apply only to deliverable changes.\n" +
	"Write a full commit message: a conventional-commit subject (type(scope): summary), a blank line, then a body explaining what changed and why. Follow any commit conventions the repository documents."

type poolPromptBackend struct {
	mu       sync.Mutex
	results  []executor.RunResult
	failures []string
}

func (*poolPromptBackend) LeaseTask(context.Context) (*executor.TaskLease, error) {
	return nil, executor.ErrNoTasks
}

func (*poolPromptBackend) AckTask(context.Context, string) error { return nil }

func (*poolPromptBackend) Progress(context.Context, string, int, string) error { return nil }

func (*poolPromptBackend) EnterWorkflowState(context.Context, string, string, string) error {
	return nil
}

func (b *poolPromptBackend) Complete(_ context.Context, _ string, result executor.RunResult) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.results = append(b.results, result)
	return nil
}

func (b *poolPromptBackend) Fail(_ context.Context, _ string, reason string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failures = append(b.failures, reason)
	return nil
}

func (*poolPromptBackend) Escalate(context.Context, string, executor.EscalationEvent) error {
	return nil
}

func (*poolPromptBackend) RenewLease(_ context.Context, ref executor.LeaseRef) (coreworker.LeaseRenewal, error) {
	now := time.Now().UTC()
	return coreworker.LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(5 * time.Minute)}, nil
}

func (*poolPromptBackend) DeclineLease(context.Context, executor.LeaseRef) error { return nil }

type poolPromptGates struct{ calls int }

func (g *poolPromptGates) RunGates(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
	g.calls++
	return &gate.RunResult{Accepted: true}, nil
}

// TestPoolNoWorkflowPromptIncludesLocalCommitRule pins the pool placement's
// no-workflow engine prompt through the daemon worker's shared engine factory.
// The ad hoc pin cannot catch a refactor that injects the commit rule only on
// the ad hoc seam; this pool lease with no workflow must still carry it exactly
// once, along with the local-run preamble, in a managed Git workspace.
func TestPoolNoWorkflowPromptIncludesLocalCommitRule(t *testing.T) {
	clifixture.IsolateRuntime(t)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	source, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cliFixtureGit(t, source, "init", "-q", "-b", "main")
	settingsWrite(t, filepath.Join(source, ".gitignore"), ".weft/daemon.db*\n")
	cliFixtureGit(t, source, "add", ".")
	cliFixtureGit(t, source, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "initial")

	engineDir := t.TempDir()
	binary := filepath.Join(engineDir, "fixture-pi")
	capture := filepath.Join(engineDir, "prompt.txt")
	executortest.WriteFakeEngine(t, binary, `#!/bin/sh
set -eu
last=
for arg in "$@"; do last=$arg; done
printf '%s' "$last" > "${0%/*}/prompt.txt"
printf 'fixture result\n' > result.txt
git add result.txt
git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false \
    -c maintenance.auto=false commit -qm fixture
`+executortest.PiStreamScript(executortest.PiSuccess("fixture complete")))

	registry := iexecutor.NewExecutorRegistry()
	builtins.Register(registry, builtins.Options{
		Surface:     builtins.SurfaceWorker,
		ProjectRoot: source,
		Verbosity:   executor.VerbosityQuiet,
		LookPath:    func(string) (string, error) { return binary, nil },
	})
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "fixture", Adapter: "pi", BinaryPath: binary, MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}

	ref := executor.LeaseRef{Token: "pool-prompt-token", Generation: "1"}
	lease := executor.TaskLease{
		Run: executor.RunBinding{
			RunID:        "pool-prompt-run",
			Attempt:      1,
			DispatchedAt: time.Now().UTC(),
			Placement:    "pool",
			Lease:        ref,
		},
		TaskID:          "pool-prompt-task",
		LeaseToken:      ref.Token,
		LeaseGeneration: ref.Generation,
		RequiredEngine:  "fixture",
		LeaseTimeout:    5 * time.Minute,
		TaskSpec:        []byte(`{"task":{"id":"pool-prompt-task","title":"Pool Prompt Fixture","description":"Write the fixture result."}}`),
		Contract:        executor.TaskContract{RepoURL: source, WorkspaceMode: string(executor.ModeWorktree)},
	}

	base := t.TempDir()
	if err := os.Chmod(base, 0700); err != nil {
		t.Fatal(err)
	}
	provider, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{
		BaseDir:    base,
		SourceRoot: source,
		Lease: &executor.ManagedWorktreeLease{
			Ref:               ref,
			HeartbeatInterval: time.Second,
			ServerTime:        time.Now().UTC(),
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	backend := &poolPromptBackend{}
	gates := &poolPromptGates{}
	factory := buildEngineFactoryFromRegistry(registry)
	runner := coreworker.NewRunOnceExecutor(coreworker.RunOnceConfig{
		Reporter:      backend,
		Provisioner:   provider,
		EngineFactory: factory,
		Gates:         gates,
		Workflow:      coreworker.NewWorkflowRunner(backend, factory, provider, gates),
	})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if _, err := runner.RunOnce(ctx, coreworker.RunInput{
		Lease:          lease,
		Authority:      backend,
		RenewalCadence: 30 * time.Second,
		NextSequence:   1,
	}); err != nil {
		t.Fatalf("pool RunOnce failed: %v", err)
	}
	if len(backend.results) != 1 || len(backend.failures) != 0 {
		t.Fatalf("pool RunOnce results=%d failures=%v", len(backend.results), backend.failures)
	}

	prompt, err := os.ReadFile(capture)
	if err != nil {
		t.Fatalf("read fake engine prompt: %v", err)
	}
	got := string(prompt)
	if !strings.Contains(got, "Write the fixture result.") {
		t.Fatalf("fake engine prompt omitted the no-workflow task description:\n%s", got)
	}
	if count := strings.Count(got, poolPromptCommitRule); count != 1 {
		t.Fatalf("fake engine prompt contains %d copies of %q, want one:\n%s", count, poolPromptCommitRule, got)
	}
	if count := strings.Count(got, poolPromptLocalRunPreamble); count != 1 {
		t.Fatalf("fake engine prompt contains %d copies of the local-run preamble, want one:\n%s", count, got)
	}
}
