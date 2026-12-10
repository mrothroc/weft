//go:build unix

package worker

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/executor"
)

func TestWorkflowExternalEffectBeforeArtifacts(t *testing.T) {
	f := newTrustWorkspace(t, false)
	remote := filepath.Join(t.TempDir(), "remote.git")
	trustGit(t, f.repo, "init", "--bare", "-q", remote)
	trustGit(t, f.repo, "remote", "add", "origin", remote)
	raw := `process: {name: opaque}
initial: alpha
states:
 - name: alpha
   executor_action: compose
   outputs: [{name: opaque, path: .weft/artifacts/output.md}]
   artifact_hook: {version: 1, handler: opaque}
 - {name: omega, terminal: true, terminal_kind: success}
transitions:
 - {from: alpha, to: [omega]}
`
	f.lease.Run.Placement = "adhoc"
	f.lease.ExecutionID = "executor"
	f.lease.TaskSpec = json.RawMessage(`{"task":{"description":"fixture"}}`)
	f.lease.Workflow.ProcessYAML = raw
	f.lease.Contract.ExecutionSettingsVersion = 1
	f.lease.Contract.ExecutorDefaults = executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "fixture"}}
	state := &artifactRunState{c: executor.RunStateContext{Run: f.lease.Run, ExecutionID: "executor", AuthorRef: "executor", Subject: executor.RunStateSubject{TaskRef: f.lease.TaskID}, Workflow: executor.RunStateWorkflow{SHA256: "sha"}}}
	hooks := &artifactHookFixture{}
	engine := &trustEngine{run: func(ws *executor.Workspace) {
		if err := os.WriteFile(filepath.Join(ws.RootDir, ".weft/artifacts/output.md"), []byte("engine output"), 0600); err != nil {
			t.Fatal(err)
		}
		trustGit(t, ws.RootDir, "push", "origin", "HEAD:refs/heads/forced")
	}}
	backend := &wfMockBackend{}
	w := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, f.provider, nil)
	w.executionSettingsVersion = 1
	w.runStates = state
	w.artifactHooks = hooks
	err := w.RunWorkflow(withTrustFixtureGrant(t.Context(), f.lease), f.lease)
	var violation *executor.ExternalEffectViolationError
	if !errors.As(err, &violation) || engine.calls != 1 {
		t.Fatalf("fixture did not reach observed turn: calls=%d err=%v", engine.calls, err)
	}
	if hooks.published != 0 || len(backend.completeCalls) != 0 {
		t.Fatal("violation published artifacts or completed")
	}
	if len(state.s.StageVisits) != 1 || state.s.StageVisits[0].Status == "complete" {
		t.Fatalf("violation completed stage: %+v", state.s.StageVisits)
	}
}
