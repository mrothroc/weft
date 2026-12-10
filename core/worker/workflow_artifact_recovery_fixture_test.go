//go:build unix

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type recoveryTrackingProvider struct {
	executor.LeaseWorkspaceProvisioner
	workspace    *executor.Workspace
	cleanupCalls int
	dispositions []string
}

func (p *recoveryTrackingProvider) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	ws, err := p.LeaseWorkspaceProvisioner.Provision(ctx, opts)
	p.workspace = ws
	return ws, err
}

func (p *recoveryTrackingProvider) Cleanup(ctx context.Context, ws *executor.Workspace) error {
	p.cleanupCalls++
	return p.LeaseWorkspaceProvisioner.Cleanup(ctx, ws)
}

func (p *recoveryTrackingProvider) RecordWorkspaceDisposition(ctx context.Context, ws *executor.Workspace, value string) error {
	p.dispositions = append(p.dispositions, value)
	return p.LeaseWorkspaceProvisioner.RecordWorkspaceDisposition(ctx, ws, value)
}

type recoveryFailingEngine struct {
	t       *testing.T
	files   map[string]string
	cause   error
	timeout bool
	calls   int
}

func (e *recoveryFailingEngine) Execute(ctx context.Context, _ executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	e.calls++
	for path, content := range e.files {
		full := filepath.Join(ws.RootDir, path)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			return gate.StageOutput{}, err
		}
		if err := os.WriteFile(full, []byte(content), 0600); err != nil {
			return gate.StageOutput{}, err
		}
	}
	if status := trustGit(e.t, ws.RootDir, "status", "--porcelain", "--untracked-files=all"); status != "" {
		e.t.Fatalf("fixture output must be ignored and uncommitted: %s", status)
	}
	if e.timeout {
		<-ctx.Done()
		// A nil engine return cannot turn the expired attempt into success.
		return gate.StageOutput{}, nil
	}
	return gate.StageOutput{}, e.cause
}

type artifactRecoveryRun struct {
	provider *recoveryTrackingProvider
	backend  *trustBackend
	hooks    *artifactHookFixture
	state    *artifactRunState
	engine   *recoveryFailingEngine
	repo     string
	err      error
}

// This enters RunOnce's shared body through the existing fixture seam. In
// particular, it includes the caller Fail after RunWorkflow returns an error;
// calling executeWorkAttempt alone would miss destructive finalization.
func runArtifactRecoveryFixture(t *testing.T, declarations bool, files map[string]string, cause error, timeout bool) artifactRecoveryRun {
	t.Helper()
	if !executor.ArtifactPlatformSupported {
		t.Skip("artifact collection requires Linux or Darwin")
	}
	f := newTrustWorkspace(t, true)
	if err := os.WriteFile(filepath.Join(f.repo, ".gitignore"), []byte(".weft/artifacts/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	trustGit(t, f.repo, "add", ".gitignore")
	trustCommit(t, f.repo, "ignore fixture output")
	var raw strings.Builder
	raw.WriteString("process: {name: recovery}\ninitial: compose\nstates:\n - name: compose\n   executor_action: compose\n")
	if declarations {
		raw.WriteString("   outputs:\n")
		for _, name := range recoveryOutputNames() {
			fmt.Fprintf(&raw, "    - {name: %s, path: .weft/artifacts/%s.md}\n", name, name)
		}
		raw.WriteString("   artifact_hook: {version: 1, handler: opaque}\n")
	}
	raw.WriteString(" - {name: delivered, terminal: true, terminal_kind: success}\ntransitions:\n - {from: compose, to: [delivered]}\n")
	lease := f.lease
	lease.Run.Placement = "adhoc"
	lease.ExecutionID = "recovery-executor"
	lease.TaskSpec = json.RawMessage(`{"task":{"title":"opaque recovery fixture"}}`)
	lease.Workflow.ProcessYAML = raw.String()
	lease.Contract.ExecutionSettingsVersion = executor.ExecutionSettingsVersion
	lease.Contract.ExecutorDefaults = executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "fixture"}}
	if timeout {
		lease.Contract.ExecutionTimeout = 10 * time.Millisecond
	}
	state := &artifactRunState{c: executor.RunStateContext{Run: lease.Run, ExecutionID: lease.ExecutionID, AuthorRef: lease.ExecutionID, Subject: executor.RunStateSubject{TaskRef: lease.TaskID}, Workflow: executor.RunStateWorkflow{SHA256: "recovery-workflow"}}}
	backend := &trustBackend{}
	hooks := &artifactHookFixture{}
	provider := &recoveryTrackingProvider{LeaseWorkspaceProvisioner: f.provider}
	engine := &recoveryFailingEngine{t: t, files: files, cause: cause, timeout: timeout}
	factory := func(string) (executor.RuntimeEngine, error) { return engine, nil }
	runner := NewWorkflowRunner(backend, factory, provider, approvingGates())
	runner.executionSettingsVersion = executor.ExecutionSettingsVersion
	runner.runStates, runner.artifactHooks = state, hooks
	loop := &WorkerLoop{reporter: backend, provisioner: provider, engineFactory: factory, workflowRunner: runner}
	err := loop.runTaskBody(withTrustFixtureGrant(t.Context(), lease), lease)
	var handled *executor.HandledRunError
	if !errors.As(err, &handled) && !errors.Is(err, executor.ErrExecutionTimeout) {
		t.Fatalf("fixture did not reach a confirmed failure: %v", err)
	}
	if engine.calls != 1 || provider.workspace == nil || len(backend.reasons) != 1 {
		t.Fatalf("fixture missed engine/caller Fail: calls=%d workspace=%v failures=%v", engine.calls, provider.workspace, backend.reasons)
	}
	return artifactRecoveryRun{provider, backend, hooks, state, engine, f.repo, err}
}

func recoveryOutputNames() []string {
	return []string{"alpha", "beta", "gamma", "delta", "epsilon", "zeta"}
}

func recoveryOutputFiles() map[string]string {
	files := make(map[string]string)
	for _, name := range recoveryOutputNames() {
		files[".weft/artifacts/"+name+".md"] = "completed engine output: " + name + "\n"
	}
	return files
}

func assertRecoveryNotSuccessful(t *testing.T, f artifactRecoveryRun) {
	t.Helper()
	if f.hooks.published != 0 {
		t.Errorf("failed execution published %d bundles", f.hooks.published)
	}
	if len(f.backend.results) != 0 || len(f.backend.escalateCalls) != 0 || trustHasState(f.backend.states, "delivered") {
		t.Errorf("failed execution advanced success or reported twice: results=%v escalations=%v states=%v", f.backend.results, f.backend.escalateCalls, f.backend.states)
	}
	for _, visit := range f.state.s.StageVisits {
		if visit.Status == "complete" || visit.Output.Content != "" {
			t.Errorf("failed visit became successful output: %+v", visit)
		}
	}
}
