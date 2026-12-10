package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type processRevisionHooks struct {
	artifactHookFixture
	next string
}

func (h *processRevisionHooks) Invoke(ctx context.Context, r executor.ArtifactRequest) (executor.ArtifactAck, error) {
	ack, err := h.artifactHookFixture.Invoke(ctx, r)
	if r.Phase == "publish" {
		ack.Review = "revision_required"
		ack.NextState = h.next
	}
	return ack, err
}

func TestWorkflowProcessObservationArtifactRevision(t *testing.T) {
	for _, projected := range []bool{false, true} {
		for _, next := range []string{"", "beta"} {
			t.Run(fmt.Sprintf("projected=%v/next=%s", projected, next), func(t *testing.T) {
				raw := &execproc.ProcessObservationError{Reason: "PROCESS_DRAIN_UNCONFIRMED", Err: context.Canceled}
				var proof error = raw
				if projected {
					proof = executor.ProcessObservationFailure(raw)
				}
				returned := false
				first := &artifactRunEngine{write: true, returned: &returned}
				calls := 0
				eng := processObservationEngineFunc(func(ctx context.Context, l executor.TaskLease, w *executor.Workspace) (gate.StageOutput, error) {
					calls++
					if calls == 1 {
						return first.Execute(ctx, l, w)
					}
					return gate.StageOutput{}, proof
				})
				hooks := &processRevisionHooks{next: next}
				backend := &wfMockBackend{}
				prov := &wfMockProvisioner{rootDir: t.TempDir()}
				run := executor.RunBinding{RunID: "proof-run", Attempt: 1, DispatchedAt: time.Now().UTC(), Placement: "adhoc", Lease: executor.LeaseRef{Token: "token", Generation: "1"}}
				lease := &executor.TaskLease{Run: run, TaskID: "task", TaskSpec: json.RawMessage(`{"task":{"title":"proof fixture"}}`), ExecutionID: "fixture", LeaseToken: "token", LeaseGeneration: "1", RequiredEngine: "fixture", Contract: executor.TaskContract{RevisionBudget: 2, ExecutionSettingsVersion: 1, ExecutorDefaults: executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "fixture"}}}, Workflow: &executor.WorkflowSpec{ProcessYAML: `
process: {name: proof}
initial: alpha
states:
 - name: alpha
   executor_action: compose
   outputs: [{name: opaque, path: .weft/artifacts/output.md}]
   artifact_hook: {version: 1, handler: opaque}
 - name: beta
   executor_action: compose
   outputs: [{name: opaque, path: .weft/artifacts/output.md}]
   artifact_hook: {version: 1, handler: opaque}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: alpha, to: [beta, done]}
 - {from: beta, to: [done]}
`}}
				state := &artifactRunState{c: executor.RunStateContext{Run: run, ExecutionID: "fixture", AuthorRef: "fixture", Subject: executor.RunStateSubject{TaskRef: "task"}, Workflow: executor.RunStateWorkflow{SHA256: "sha"}}}
				w := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return eng, nil }, prov, nil)
				w.executionSettingsVersion = 1
				w.runStates = state
				w.artifactHooks = hooks
				err := w.RunWorkflow(t.Context(), lease)
				if calls != 2 || hooks.published != 1 || len(backend.escalateCalls) != 1 || len(backend.failCalls) != 0 || len(backend.completeCalls) != 0 || prov.cleanedUp != 0 || !errors.Is(err, raw) {
					t.Fatalf("calls=%d publish=%d escalate=%d cleanup=%d err=%v", calls, hooks.published, len(backend.escalateCalls), prov.cleanedUp, err)
				}
			})
		}
	}
}
