package worker

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

type questionHook struct {
	artifactHookFixture
	refusal error
}

func (h *questionHook) Invoke(ctx context.Context, r executor.ArtifactRequest) (executor.ArtifactAck, error) {
	if r.Phase == "publish" {
		h.published++
		return executor.ArtifactAck{}, h.refusal
	}
	return h.artifactHookFixture.Invoke(ctx, r)
}

func TestArtifactEscalationTerminalChoice(t *testing.T) {
	if !executor.ArtifactPlatformSupported {
		t.Skip("requires artifact collection")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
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

	request := &executor.ArtifactReviewRequest{Question: "Proceed?", Options: []string{"Yes", "No"}, SessionID: "review-42"}
	refusal := executor.ArtifactFailure("ARTIFACT_HOOK_FAILED", request)
	for _, tc := range []struct {
		name, placement string
		err             error
		want            int
	}{
		{"review", "adhoc", refusal, 1},
		{"pool", "pool", refusal, 0},
		{"recovery", "adhoc", &executor.ArtifactRecoveryError{Err: refusal}, 0},
		{"text", "adhoc", executor.ArtifactFailure("ARTIFACT_HOOK_FAILED", nil), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			placement := tc.placement
			root := t.TempDir()
			returned := false
			engine := &artifactRunEngine{write: true, returned: &returned}
			run := executor.RunBinding{RunID: "opaque-run", Attempt: 1, DispatchedAt: time.Now().UTC(), Placement: placement, Lease: executor.LeaseRef{Token: "token", Generation: "generation"}}
			lease := &executor.TaskLease{Run: run, TaskID: "task", TaskSpec: json.RawMessage(`{"task":{"title":"opaque payload","description":"preserve me"},"custom":"retained"}`), ExecutionID: "executor", LeaseToken: "token", LeaseGeneration: "generation", RequiredEngine: "fixture", Workflow: &executor.WorkflowSpec{ProcessYAML: raw}, Contract: executor.TaskContract{ExecutionSettingsVersion: 1, ExecutorDefaults: executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "fixture"}}}}
			state := &artifactRunState{c: executor.RunStateContext{Run: run, ExecutionID: "executor", AuthorRef: "executor", Subject: executor.RunStateSubject{TaskRef: "task"}, Workflow: executor.RunStateWorkflow{SHA256: "sha"}}}
			backend := &wfMockBackend{}
			w := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &wfMockProvisioner{rootDir: root}, nil)
			w.executionSettingsVersion = 1
			w.runStates = state

			h := &questionHook{refusal: tc.err}
			w.artifactHooks = h
			err := w.RunWorkflow(t.Context(), lease)
			if err == nil || h.published != 1 || len(backend.completeCalls) != 0 || len(backend.escalateCalls) != tc.want {
				t.Fatalf("published=%d escalations=%d err=%v", h.published, len(backend.escalateCalls), err)
			}
			if tc.want == 1 {
				e := backend.escalateCalls[0].event
				if e.Reason != executor.EscalationReasonHumanReviewRequest || e.Metadata["review_session_id"] != request.SessionID || e.Question != request.Question || e.RevisionCount != 0 || e.Metadata[executor.ParkEvidenceKey] != "" {
					t.Fatal("incorrect review event")
				}
			}
		})
	}
}
