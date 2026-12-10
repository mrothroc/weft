//go:build unix

package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type capacityEffectEngine func(context.Context, *executor.Workspace) (gate.StageOutput, error)

func (e capacityEffectEngine) Execute(ctx context.Context, _ executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	return e(ctx, ws)
}
func TestWorkflowAttemptDrainExternalEffectWinnerKeepsTimeoutFact(t *testing.T) {
	f := newTrustWorkspace(t, false)
	remote := filepath.Join(t.TempDir(), "remote.git")
	trustGit(t, f.repo, "init", "--bare", "-q", remote)
	trustGit(t, f.repo, "remote", "add", "origin", remote)
	fired := make(chan struct{})
	f.lease.Contract.ExecutionTimeout = time.Hour
	original := &execproc.ProcessObservationError{Reason: "PROCESS_DRAIN_UNCONFIRMED", Err: errors.New("workflow-effect-secret-canary")}
	engine := capacityEffectEngine(func(ctx context.Context, ws *executor.Workspace) (gate.StageOutput, error) {
		if err := os.WriteFile(filepath.Join(ws.RootDir, "answer.txt"), []byte("changed"), 0600); err != nil {
			t.Fatal(err)
		}
		trustGit(t, ws.RootDir, "add", "answer.txt")
		trustCommit(t, ws.RootDir, "answer")
		trustGit(t, ws.RootDir, "push", "origin", "HEAD:refs/heads/forced")
		close(fired)
		<-ctx.Done()
		return gate.StageOutput{}, original
	})
	backend := new(wfMockBackend)
	store := newCPMockCheckpointStore()
	store.checkpoints[f.lease.TaskID] = &executor.GateCheckpoint{TaskID: f.lease.TaskID}
	runner := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, f.provider, nil)
	runner.SetCheckpointStore(store)
	err := runner.RunWorkflow(execproc.WithTimeoutSource(withTrustFixtureGrant(t.Context(), f.lease), func(time.Duration) <-chan struct{} { return fired }), f.lease)
	var violation *executor.ExternalEffectViolationError
	var retained *execproc.ProcessObservationError
	if !errors.As(err, &violation) || !errors.As(err, &retained) || retained != original || errors.Is(err, executor.ErrExecutionTimeout) {
		t.Fatalf("workflow precedence/causes changed: %v", err)
	}
	if len(backend.escalateCalls) != 1 || len(backend.failCalls) != 0 || len(backend.completeCalls) != 0 || store.checkpoints[f.lease.TaskID] == nil {
		t.Fatal("workflow lost sole escalation/checkpoint")
	}
	if strings.Contains(err.Error(), "workflow-effect-secret-canary") || !strings.Contains(err.Error(), "coincident_attempt_timeout=true") {
		t.Fatalf("unsafe/missing timeout fact: %v", err)
	}
}
