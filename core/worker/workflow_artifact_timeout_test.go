package worker

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
)

type lateArtifactEngine struct{}

func (lateArtifactEngine) Execute(ctx context.Context, _ executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	<-ctx.Done()
	// A misleading successful return cannot overrule the runner's timeout.
	if err := os.WriteFile(filepath.Join(ws.RootDir, ".weft/artifacts/output.md"), []byte("late output"), 0600); err != nil {
		return gate.StageOutput{}, err
	}
	return gate.StageOutput{}, nil
}
func TestArtifactTimedOutSuccessCannotPublish(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	if !executor.ArtifactPlatformSupported {
		t.Skip("collector platform unsupported")
	}
	root := t.TempDir()
	hook := &artifactHookFixture{}
	lease := &executor.TaskLease{RequiredEngine: "fixture", TaskID: "task", ExecutionID: "executor", Contract: executor.TaskContract{ExecutionTimeout: time.Millisecond, ExecutorDefaults: executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "fixture"}}}}
	lease.Run = executor.RunBinding{RunID: "run", Attempt: 1, Lease: executor.LeaseRef{Generation: "generation"}}
	store := &artifactRunState{c: executor.RunStateContext{Run: lease.Run, ExecutionID: "executor", AuthorRef: "executor", Subject: executor.RunStateSubject{TaskRef: "task"}, Workflow: executor.RunStateWorkflow{SHA256: "sha"}}}
	backend := &wfMockBackend{}
	w := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return lateArtifactEngine{}, nil }, &wfMockProvisioner{rootDir: root}, nil)
	w.runStates = store
	w.stageBaseline = lease
	w.artifactHooks = hook
	w.finalizer = w.newFinalizer(context.Background(), lease)
	def := &process.ProcessDefinition{States: map[string]process.State{"alpha": {ExecutorAction: "compose", Outputs: []process.OutputArtifact{{Name: "opaque", Path: ".weft/artifacts/output.md"}}, ArtifactHook: &process.ArtifactHook{Version: 1, Handler: "opaque"}}}}
	_, err := w.executeWorkAttempt(context.Background(), lateArtifactEngine{}, lease, &executor.Workspace{RootDir: root}, def, "alpha", "", 0)
	if err == nil || hook.published != 0 {
		t.Fatalf("late nil completion published artifacts: err=%v publications=%d", err, hook.published)
	}
}
